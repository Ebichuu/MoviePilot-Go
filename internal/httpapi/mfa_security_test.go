package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

type multiUserStoreStub struct {
	users map[int64]auth.User
}

func (s multiUserStoreStub) UserByID(_ context.Context, id int64) (auth.User, error) {
	if u, ok := s.users[id]; ok {
		return u, nil
	}
	return auth.User{}, errors.New("not found")
}

func (s multiUserStoreStub) UserByName(_ context.Context, username string) (auth.User, error) {
	for _, u := range s.users {
		if strings.EqualFold(u.Username, strings.TrimSpace(username)) {
			return u, nil
		}
	}
	return auth.User{}, errors.New("not found")
}

func TestTwoFactorAuthLoginEnforcementAndCrossUserIsolation(t *testing.T) {
	t.Parallel()

	aliceHash, err := auth.HashPassword("AlicePass123!")
	if err != nil {
		t.Fatal(err)
	}
	bobHash, err := auth.HashPassword("BobPass123!")
	if err != nil {
		t.Fatal(err)
	}
	users := multiUserStoreStub{
		users: map[int64]auth.User{
			1: {ID: 1, Username: "alice", Password: aliceHash, SuperUser: true},
			2: {ID: 2, Username: "bob", Password: bobHash, SuperUser: false},
		},
	}
	authService := auth.NewService(users, "mfa-unit-jwt-secret", "mfa-unit-resource-secret", time.Hour)
	store := &memoryUserConfigStore{values: make(map[string]any)}
	handler := NewRouter(Dependencies{
		Config:        config.Config{MaxRequestBody: 1 << 20},
		Auth:          authService,
		Users:         users,
		UserConfigs:   store,
		LoginThrottle: NewLoginThrottle(LoginThrottleConfig{MaxUserFailures: 5, MaxIPFailures: 20, IPWindow: time.Minute, LockBase: time.Minute, LockMax: 5 * time.Minute}, time.Now),
	})

	aliceToken := accessTokenForTest(t, authService, users.users[1])
	bobToken := accessTokenForTest(t, authService, users.users[2])

	postJSON := func(path, bearer string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var body *bytes.Reader
		if payload == nil {
			body = bytes.NewReader(nil)
		} else {
			raw, mErr := json.Marshal(payload)
			if mErr != nil {
				t.Fatal(mErr)
			}
			body = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(http.MethodPost, path, body)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	loginForm := func(apiPrefix, username, password, otp string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{
			"username": {username},
			"password": {password},
		}
		if otp != "" {
			form.Set("otp_password", otp)
		}
		req := httptest.NewRequest(http.MethodPost, apiPrefix+"/login/access-token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Alice 绑定前可仅凭密码登录；Bob 越权调用 generate 指定 alice 必须返回 400（用户权限不足）。
	if rec := loginForm("/api/v1", "alice", "AlicePass123!", ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-MFA login failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := postJSON("/api/v1/mfa/otp/generate", bobToken, map[string]any{"username": "alice"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bob cross-user generate expected 400, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. Alice 正常生成 OTP（无 username 参数，前端默认请求格式），返回 uri 与 secret。
	genRec := postJSON("/api/v1/mfa/otp/generate", aliceToken, nil)
	if genRec.Code != http.StatusOK {
		t.Fatalf("alice generate code=%d body=%s", genRec.Code, genRec.Body.String())
	}
	var genResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(genRec.Body.Bytes(), &genResp); err != nil || !genResp.Success {
		t.Fatalf("alice generate parse: %v / %s", err, genRec.Body.String())
	}
	secret, _ := genResp.Data["secret"].(string)
	uri, _ := genResp.Data["uri"].(string)
	if secret == "" || uri == "" {
		t.Fatalf("missing secret or uri in %+v", genResp.Data)
	}

	// 3. 篡改 uri 中的 secret 试图自带任意种子绑定必须被拒绝。
	attackerSecret, _ := mfaNewSecret()
	attackerCode := mfaCodeAt(attackerSecret, time.Now().Unix()/30-1)
	tamperedURI := "otpauth://totp/MoviePilot:alice?secret=" + attackerSecret + "&issuer=MoviePilot"
	tamperedRec := postJSON("/api/v1/mfa/otp/verify", aliceToken, map[string]any{"uri": tamperedURI, "otpPassword": attackerCode})
	var tamperedBody Response
	_ = json.Unmarshal(tamperedRec.Body.Bytes(), &tamperedBody)
	if tamperedBody.Success {
		t.Fatalf("tampered URI secret must not succeed: %s", tamperedRec.Body.String())
	}

	// 4. Alice 用服务端签发的 secret 计算 TOTP（使用 -1 窗口，留出 0/+1 窗口测试后续登录与防重放）完成绑定。
	nowCounter := time.Now().Unix() / 30
	bindCode := mfaCodeAt(secret, nowCounter-1)
	verifyRec := postJSON("/api/v1/mfa/otp/verify", aliceToken, map[string]any{"uri": uri, "otpPassword": bindCode})
	var verifyBody Response
	if err := json.Unmarshal(verifyRec.Body.Bytes(), &verifyBody); err != nil || !verifyBody.Success {
		t.Fatalf("alice verify failed: %s", verifyRec.Body.String())
	}

	// 5. 绑定生效后：
	//    a) 再次调用 generate（无论是 Bob 还是 Alice 本人）均不能解除或覆盖已启用 MFA；
	//    b) 不带 otp_password 登录 /api/v1 和 /api/v2 必须返回 401 + X-MFA-Required: true + mfa_methods=["otp"]；
	//    c) 错误密码即使账号开了 MFA 也不能泄露 X-MFA-Required；
	//    d) 重放刚绑定用过的 bindCode 或错误 OTP 必须返回 401；
	//    e) 正确新窗口 OTP 登录成功，且同一 OTP 再次重放登录必须被拒绝！
	reGenRec := postJSON("/api/v1/mfa/otp/generate", aliceToken, nil)
	var reGenBody Response
	_ = json.Unmarshal(reGenRec.Body.Bytes(), &reGenBody)
	if reGenBody.Success {
		t.Fatalf("generate while MFA enabled must fail: %s", reGenRec.Body.String())
	}

	wrongPwRec := loginForm("/api/v1", "alice", "WrongPass!", "")
	if wrongPwRec.Code != http.StatusUnauthorized || wrongPwRec.Header().Get("X-MFA-Required") != "" {
		t.Fatalf("wrong password must not leak MFA header: code=%d headers=%v body=%s", wrongPwRec.Code, wrongPwRec.Header(), wrongPwRec.Body.String())
	}

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		noOTPRec := loginForm(prefix, "alice", "AlicePass123!", "")
		if noOTPRec.Code != http.StatusUnauthorized || noOTPRec.Header().Get("X-MFA-Required") != "true" {
			t.Fatalf("%s login without OTP expected 401 + X-MFA-Required, got code=%d header=%q body=%s",
				prefix, noOTPRec.Code, noOTPRec.Header().Get("X-MFA-Required"), noOTPRec.Body.String())
		}
		if !strings.Contains(noOTPRec.Body.String(), `"mfa_methods":["otp"]`) {
			t.Fatalf("%s login without OTP body=%s", prefix, noOTPRec.Body.String())
		}
	}

	if replayBind := loginForm("/api/v1", "alice", "AlicePass123!", bindCode); replayBind.Code != http.StatusUnauthorized {
		t.Fatalf("replaying bind OTP must fail, got %d", replayBind.Code)
	}

	loginCode := mfaCodeAt(secret, nowCounter)
	okLogin := loginForm("/api/v1", "alice", "AlicePass123!", loginCode)
	if okLogin.Code != http.StatusOK || !strings.Contains(okLogin.Body.String(), "access_token") {
		t.Fatalf("valid 2FA login failed: code=%d body=%s", okLogin.Code, okLogin.Body.String())
	}
	if replayLogin := loginForm("/api/v1", "alice", "AlicePass123!", loginCode); replayLogin.Code != http.StatusUnauthorized {
		t.Fatalf("replaying same 30s TOTP code must be rejected, got %d (%s)", replayLogin.Code, replayLogin.Body.String())
	}

	// 6. Bob 越权 disable Alice 必须返回 400（用户权限不足）；Alice 错误密码 disable 失败；正确密码 disable 后恢复纯密码登录。
	if bobDis := postJSON("/api/v1/mfa/otp/disable", bobToken, map[string]any{"username": "alice", "password": "AlicePass123!"}); bobDis.Code != http.StatusBadRequest {
		t.Fatalf("bob cross-user disable expected 400, got %d", bobDis.Code)
	}
	badDis := postJSON("/api/v1/mfa/otp/disable", aliceToken, map[string]any{"password": "WrongPass!"})
	var badDisBody Response
	_ = json.Unmarshal(badDis.Body.Bytes(), &badDisBody)
	if badDisBody.Success {
		t.Fatalf("disable with wrong password must fail: %s", badDis.Body.String())
	}
	okDis := postJSON("/api/v1/mfa/otp/disable", aliceToken, map[string]any{"password": "AlicePass123!"})
	var okDisBody Response
	if err := json.Unmarshal(okDis.Body.Bytes(), &okDisBody); err != nil || !okDisBody.Success {
		t.Fatalf("disable with valid password failed: %s", okDis.Body.String())
	}
	if afterDis := loginForm("/api/v1", "alice", "AlicePass123!", ""); afterDis.Code != http.StatusOK {
		t.Fatalf("post-disable password login failed: code=%d body=%s", afterDis.Code, afterDis.Body.String())
	}
}
