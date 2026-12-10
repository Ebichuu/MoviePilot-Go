package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

// mfaRecord 是用户 MFA 的持久化状态（存放在 settings 表，按用户名区分）。
// PendingSecret 仅在绑定校验前暂存，避免调用 generate 覆盖或解除已启用的 Secret。
type mfaRecord struct {
	Secret          string `json:"secret"`
	PendingSecret   string `json:"pending_secret,omitempty"`
	Enabled         bool   `json:"enabled"`
	LastUsedCounter int64  `json:"last_used_counter,omitempty"`
}

func mfaSettingKey(username string) string { return "UserMFA:" + strings.TrimSpace(username) }

func (d Dependencies) mfaSettingStore() UserConfigStore {
	if d.Store != nil {
		return d.Store
	}
	return d.UserConfigs
}

func (d Dependencies) authorizeMFASelf(w http.ResponseWriter, r *http.Request, requestedUsername string) (auth.User, bool) {
	caller, err := d.currentAuthUser(r)
	if err != nil || strings.TrimSpace(caller.Username) == "" {
		writeError(w, http.StatusUnauthorized, "Not authenticated")
		return auth.User{}, false
	}
	if reqUser := strings.TrimSpace(requestedUsername); reqUser != "" && !strings.EqualFold(reqUser, caller.Username) {
		writeError(w, http.StatusBadRequest, "用户权限不足")
		return auth.User{}, false
	}
	return caller, true
}

// mfaOTPGenerate 对应 V2 `POST /mfa/otp/generate`：仅允许当前登录用户生成待绑定的 TOTP 密钥并返回 uri/otpauth_url。
func (d Dependencies) mfaOTPGenerate(w http.ResponseWriter, r *http.Request) {
	in := readMFAInput(r)
	caller, ok := d.authorizeMFASelf(w, r, in.Username)
	if !ok {
		return
	}
	existing, found, err := d.getMFARecord(r, caller.Username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取 MFA 状态失败"})
		return
	}
	if found && existing.Enabled && strings.TrimSpace(existing.Secret) != "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "二次验证已启用，请先关闭后再重新生成"})
		return
	}
	secret, err := mfaNewSecret()
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "生成密钥失败"})
		return
	}
	existing.PendingSecret = secret
	existing.Enabled = false
	existing.Secret = ""
	if err := d.setMFARecord(r, caller.Username, existing); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存密钥失败"})
		return
	}
	uri := fmt.Sprintf("otpauth://totp/MoviePilot:%s?secret=%s&issuer=MoviePilot", url.PathEscape(caller.Username), secret)
	writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{
		"secret": secret, "uri": uri, "otpauth_url": uri, "enabled": false,
	}})
}

// mfaOTPVerify 对应 V2 `POST /mfa/otp/verify`：校验当前用户动态码并正式开启 OTP。
func (d Dependencies) mfaOTPVerify(w http.ResponseWriter, r *http.Request) {
	in := readMFAInput(r)
	caller, ok := d.authorizeMFASelf(w, r, in.Username)
	if !ok {
		return
	}
	clientIP := clientIPFromRequest(r)
	if wait, locked := d.LoginThrottle.blocked(caller.Username, clientIP); locked {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}
	record, found, err := d.getMFARecord(r, caller.Username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取 MFA 状态失败"})
		return
	}
	if found && record.Enabled && strings.TrimSpace(record.Secret) != "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "二次验证已启用"})
		return
	}
	candidateSecret := strings.TrimSpace(record.PendingSecret)
	if candidateSecret == "" && !record.Enabled {
		candidateSecret = strings.TrimSpace(record.Secret)
	}
	if !found || candidateSecret == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请先生成 MFA 密钥"})
		return
	}
	if in.URI != "" {
		uriSecret := extractOTPSecretFromURI(in.URI)
		if uriSecret == "" || !strings.EqualFold(uriSecret, candidateSecret) {
			d.LoginThrottle.fail(caller.Username, clientIP)
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "MFA 绑定密钥不匹配，请重新生成"})
			return
		}
	}
	matchedCounter, valid := mfaValidateCodeCounter(candidateSecret, in.Code, time.Now())
	if !valid || (record.LastUsedCounter > 0 && matchedCounter <= record.LastUsedCounter) {
		d.LoginThrottle.fail(caller.Username, clientIP)
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "验证码错误"})
		return
	}
	d.LoginThrottle.reset(caller.Username, clientIP)
	record = mfaRecord{
		Secret:          candidateSecret,
		Enabled:         true,
		LastUsedCounter: matchedCounter,
	}
	if err := d.setMFARecord(r, caller.Username, record); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存 MFA 状态失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{"enabled": true}})
}

// mfaOTPDisable 对应 V2 `POST /mfa/otp/disable`：校验当前用户登录密码（或未重放的动态码）后关闭 OTP。
func (d Dependencies) mfaOTPDisable(w http.ResponseWriter, r *http.Request) {
	in := readMFAInput(r)
	caller, ok := d.authorizeMFASelf(w, r, in.Username)
	if !ok {
		return
	}
	clientIP := clientIPFromRequest(r)
	if wait, locked := d.LoginThrottle.blocked(caller.Username, clientIP); locked {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}
	record, found, err := d.getMFARecord(r, caller.Username)
	if err != nil || !found || !record.Enabled || strings.TrimSpace(record.Secret) == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未启用 MFA"})
		return
	}
	switch {
	case in.Password != "":
		if d.Auth == nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "鉴权服务不可用"})
			return
		}
		if _, authErr := d.Auth.Authenticate(r.Context(), caller.Username, in.Password); authErr != nil {
			d.LoginThrottle.fail(caller.Username, clientIP)
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "密码错误"})
			return
		}
	case in.Code != "":
		matchedCounter, valid := mfaValidateCodeCounter(record.Secret, in.Code, time.Now())
		if !valid || (record.LastUsedCounter > 0 && matchedCounter <= record.LastUsedCounter) {
			d.LoginThrottle.fail(caller.Username, clientIP)
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "验证码错误"})
			return
		}
	default:
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "密码错误"})
		return
	}
	d.LoginThrottle.reset(caller.Username, clientIP)
	if err := d.setMFARecord(r, caller.Username, mfaRecord{}); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存 MFA 状态失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{"enabled": false}})
}

// mfaStatus 对应 V2 `GET /mfa/status/{username}`：仅允许本人或超级管理员读取。
func (d Dependencies) mfaStatus(w http.ResponseWriter, r *http.Request) {
	caller, err := d.currentAuthUser(r)
	if err != nil || strings.TrimSpace(caller.Username) == "" {
		writeError(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	username := strings.TrimSpace(chi.URLParam(r, "username"))
	if username == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户名不能为空"})
		return
	}
	if !caller.SuperUser && !strings.EqualFold(caller.Username, username) {
		writeError(w, http.StatusBadRequest, "用户权限不足")
		return
	}
	record, found, err := d.getMFARecord(r, username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取 MFA 状态失败"})
		return
	}
	passkeys, err := d.loadUserPasskeys(r.Context(), username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取 MFA 状态失败"})
		return
	}
	otpEnabled := found && record.Enabled
	passkeyCount := len(passkeys.Keys)
	writeJSON(w, http.StatusOK, Response{Success: otpEnabled, Data: map[string]any{
		"otp":     map[string]any{"enabled": otpEnabled},
		"passkey": map[string]any{"enabled": passkeyCount > 0, "count": passkeyCount},
	}})
}

func (d Dependencies) getMFARecord(r *http.Request, username string) (mfaRecord, bool, error) {
	record := mfaRecord{}
	store := d.mfaSettingStore()
	if store == nil || strings.TrimSpace(username) == "" {
		return record, false, nil
	}
	found, err := store.GetSetting(r.Context(), mfaSettingKey(username), &record)
	return record, found, err
}

func (d Dependencies) setMFARecord(r *http.Request, username string, record mfaRecord) error {
	store := d.mfaSettingStore()
	if store == nil {
		return nil
	}
	return store.SetSetting(r.Context(), mfaSettingKey(username), record, true)
}

// readMFAInput 一次性读取 query 与 JSON body（兼容 V2 的 uri / otpPassword / password 以及旧版 username / code）。
func readMFAInput(r *http.Request) mfaInput {
	input := mfaInput{
		Username: strings.TrimSpace(r.URL.Query().Get("username")),
		Code:     strings.TrimSpace(r.URL.Query().Get("code")),
		URI:      strings.TrimSpace(r.URL.Query().Get("uri")),
	}
	if input.Code == "" {
		input.Code = strings.TrimSpace(r.URL.Query().Get("otpPassword"))
	}
	if r.Body != nil {
		var body struct {
			Username    string `json:"username"`
			Code        string `json:"code"`
			OTPPassword string `json:"otpPassword"`
			URI         string `json:"uri"`
			Password    string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			if input.Username == "" {
				input.Username = strings.TrimSpace(body.Username)
			}
			if input.Code == "" {
				if strings.TrimSpace(body.OTPPassword) != "" {
					input.Code = strings.TrimSpace(body.OTPPassword)
				} else {
					input.Code = strings.TrimSpace(body.Code)
				}
			}
			if input.URI == "" {
				input.URI = strings.TrimSpace(body.URI)
			}
			input.Password = body.Password
		}
	}
	return input
}

type mfaInput struct {
	Username string
	Code     string
	URI      string
	Password string
}

func extractOTPSecretFromURI(rawURI string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.Query().Get("secret"))
}

func mfaNewSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf), nil
}

func mfaValidateCode(secret, code string, now time.Time) bool {
	_, ok := mfaValidateCodeCounter(secret, code, now)
	return ok
}

func mfaValidateCodeCounter(secret, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return 0, false
		}
	}
	baseCounter := now.Unix() / 30
	for _, delta := range []int64{-1, 0, 1} {
		counter := baseCounter + delta
		expected := mfaCodeAt(secret, counter)
		if len(expected) == 6 && subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return counter, true
		}
	}
	return 0, false
}

func mfaCodeAt(secret string, counter int64) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	// 空种子解出来是长度为 0 的 key，HMAC 仍会算出一个「看起来正常」的口令。
	// 那意味着一旦某条 MFA 记录里的种子为空，任何人都能算出通过校验的口令，
	// 所以这里必须显式拒绝，而不是让它退化成空 key 的 HMAC。
	if err != nil || len(key) == 0 {
		return ""
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[offset]&0x7f) << 24) | (uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) | uint32(sum[offset+3])
	return fmt.Sprintf("%06d", value%1000000)
}
