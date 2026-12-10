package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

func TestSSOAuthProvidersOIDCPKCECallbackAndSingleUseTicketExchange(t *testing.T) {
	var (
		mu                sync.Mutex
		savedChallenge    string
		pkceVerifiedCount int
	)

	var idpURL string
	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_endpoint": idpURL + "/oauth/authorize",
				"token_endpoint":         idpURL + "/oauth/token",
				"userinfo_endpoint":      idpURL + "/oauth/userinfo",
			})
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("code") != "valid-oidc-code" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			computed := base64.RawURLEncoding.EncodeToString(sum[:])
			mu.Lock()
			wantChallenge := savedChallenge
			if verifier != "" && computed == wantChallenge {
				pkceVerifiedCount++
			}
			mu.Unlock()
			if verifier == "" || computed != wantChallenge {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"pkce_mismatch"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"idp-access-token-xyz","token_type":"Bearer"}`))
		case "/oauth/userinfo":
			if r.Header.Get("Authorization") != "Bearer idp-access-token-xyz" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"ext-user-001","preferred_username":"authelia_alice","email":"alice@example.org"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(idpSrv.Close)
	idpURL = idpSrv.URL

	hash, err := auth.HashPassword("StrongPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	localAdmin := auth.User{
		ID:          1,
		Username:    "admin",
		Password:    hash,
		SuperUser:   true,
		Permissions: map[string]any{"manage": true},
	}
	userStore := &memoryPasskeyUserStore{users: map[string]auth.User{"admin": localAdmin}}
	authSvc := auth.NewService(userStore, "sso-test-jwt-secret-key-32-bytes!", "sso-test-res-secret-key-32-bytes!", time.Hour)
	kv := &memorySettingsKV{}

	// 注册一条 Passkey 索引 + 一条 Authelia OIDC 提供方（把 authelia_alice 映射到本地 admin）
	_ = kv.SetSetting(context.Background(), passkeyIndexSettingKey, map[string]string{"cred-1": "admin"}, true)
	_ = kv.SetSetting(context.Background(), authProvidersSettingKey, []SSOProviderConfig{
		{
			ID:           "authelia",
			Name:         "Authelia SSO",
			Icon:         "mdi-shield-key-outline",
			IssuerURL:    idpSrv.URL,
			ClientID:     "moviepilot-web",
			ClientSecret: "super-secret",
			UserMapping: map[string]string{
				"authelia_alice": "admin",
			},
		},
	}, false)

	ssoSvc := NewSSOService()
	ssoSvc.HTTPClient = idpSrv.Client()

	router := NewRouter(Dependencies{
		Config:      config.Config{AppDomain: "https://mp.example.com", MaxRequestBody: 1 << 20},
		Auth:        authSvc,
		Users:       userStore,
		UserConfigs: kv,
		SSO:         ssoSvc,
	})

	// 1. GET /api/v1/auth/providers 同时返回 system passkey 与 plugin Authelia SSO
	provRec := httptest.NewRecorder()
	router.ServeHTTP(provRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	if provRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/providers status = %d body = %s", provRec.Code, provRec.Body.String())
	}
	var providers []map[string]any
	if err := json.Unmarshal(provRec.Body.Bytes(), &providers); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	if len(providers) != 2 {
		t.Fatalf("providers count = %d, want 2 (%#v)", len(providers), providers)
	}
	if providers[0]["id"] != "system:passkey" || providers[0]["name"] != "通行密钥" || providers[0]["icon"] != "material-symbols:passkey" ||
		providers[0]["type"] != "system" || providers[0]["method"] != "passkey" || providers[0]["enabled"] != true {
		t.Fatalf("expected V2 system passkey provider first, got %#v", providers[0])
	}
	if providers[1]["id"] != "authelia" || providers[1]["type"] != "plugin" {
		t.Fatalf("expected plugin authelia provider second, got %#v", providers[1])
	}

	// 2. GET /api/v1/auth/sso/remoteEntry.js 提供合法的 ESM 联邦模块
	jsRec := httptest.NewRecorder()
	router.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/sso/remoteEntry.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("remoteEntry.js status=%d ct=%s", jsRec.Code, jsRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(jsRec.Body.String(), "export function init") || !strings.Contains(jsRec.Body.String(), "export async function get") {
		t.Fatalf("remoteEntry.js missing federation exports")
	}

	// 3. GET /api/v1/auth/sso/authelia/authorize 发起 OIDC Discovery 并生成 state + PKCE S256 重定向
	authzRec := httptest.NewRecorder()
	router.ServeHTTP(authzRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/sso/authelia/authorize", nil))
	if authzRec.Code != http.StatusFound {
		t.Fatalf("authorize status = %d body = %s", authzRec.Code, authzRec.Body.String())
	}
	loc, err := url.Parse(authzRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse authorize redirect Location: %v", err)
	}
	state := loc.Query().Get("state")
	challenge := loc.Query().Get("code_challenge")
	if state == "" || challenge == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing state or S256 PKCE parameters in redirect %s", loc.String())
	}
	if gotRedirect := loc.Query().Get("redirect_uri"); gotRedirect != "https://mp.example.com/api/v1/auth/sso/authelia/callback" {
		t.Fatalf("redirect_uri = %q", gotRedirect)
	}
	mu.Lock()
	savedChallenge = challenge
	mu.Unlock()

	// 4. GET /api/v1/auth/sso/authelia/callback 校验 state + PKCE 并输出包含一次性 ticket 的 HTML
	cbURL := "/api/v1/auth/sso/authelia/callback?code=valid-oidc-code&state=" + url.QueryEscape(state)
	cbRec := httptest.NewRecorder()
	router.ServeHTTP(cbRec, httptest.NewRequest(http.MethodGet, cbURL, nil))
	if cbRec.Code != http.StatusOK {
		t.Fatalf("callback status = %d body = %s", cbRec.Code, cbRec.Body.String())
	}
	mu.Lock()
	verified := pkceVerifiedCount
	mu.Unlock()
	if verified != 1 {
		t.Fatalf("expected IdP token endpoint to verify PKCE S256 once, got %d", verified)
	}
	re := regexp.MustCompile(`"ticket":"([A-Za-z0-9_-]+)"`)
	matches := re.FindStringSubmatch(cbRec.Body.String())
	if len(matches) != 2 {
		t.Fatalf("failed to extract SSO ticket from callback HTML: %s", cbRec.Body.String())
	}
	ticket := matches[1]

	// 重放同一 state 应被拒绝
	cbReplayRec := httptest.NewRecorder()
	router.ServeHTTP(cbReplayRec, httptest.NewRequest(http.MethodGet, cbURL+"&format=json", nil))
	if cbReplayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected state replay to return 401, got %d", cbReplayRec.Code)
	}

	// 5. 未登录状态下调用 POST /api/v1/auth/exchange 兑换正式 JWT 与资源 Cookie
	exBody := `{"ticket":"` + ticket + `"}`
	exReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/exchange", strings.NewReader(exBody))
	exReq.Header.Set("Content-Type", "application/json")
	exRec := httptest.NewRecorder()
	router.ServeHTTP(exRec, exReq)
	if exRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/exchange status = %d body = %s", exRec.Code, exRec.Body.String())
	}
	var tokenPayload struct {
		AccessToken string `json:"access_token"`
		UserName    string `json:"user_name"`
		SuperUser   bool   `json:"super_user"`
		Level       int    `json:"level"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &tokenPayload); err != nil {
		t.Fatalf("decode exchange token: %v", err)
	}
	if tokenPayload.AccessToken == "" || tokenPayload.UserName != "admin" || !tokenPayload.SuperUser {
		t.Fatalf("unexpected exchanged token payload = %+v", tokenPayload)
	}
	hasResourceCookie := false
	for _, c := range exRec.Result().Cookies() {
		if c.Name == resourceCookieName && c.Value != "" && c.HttpOnly {
			hasResourceCookie = true
		}
	}
	if !hasResourceCookie {
		t.Fatalf("expected HttpOnly %s cookie on /auth/exchange", resourceCookieName)
	}

	// 6. 同一张 ticket 二次重放必须返回 401 Unauthorized（前端 Axios 据此进入 catch 分支提示错误）
	exReplayReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/exchange", strings.NewReader(exBody))
	exReplayReq.Header.Set("Content-Type", "application/json")
	exReplayRec := httptest.NewRecorder()
	router.ServeHTTP(exReplayRec, exReplayReq)
	if exReplayRec.Code != http.StatusUnauthorized || !strings.Contains(exReplayRec.Body.String(), "认证票据无效或已过期") {
		t.Fatalf("expected ticket replay to return 401 V2 message, got %d (%s)", exReplayRec.Code, exReplayRec.Body.String())
	}

	// 7. 空 ticket 对齐 V2 返回 401 "认证票据无效或已过期"
	emptyReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/exchange", strings.NewReader(`{"ticket":""}`))
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyRec := httptest.NewRecorder()
	router.ServeHTTP(emptyRec, emptyReq)
	if emptyRec.Code != http.StatusUnauthorized || !strings.Contains(emptyRec.Body.String(), "认证票据无效或已过期") {
		t.Fatalf("expected empty ticket to return 401 V2 message, got %d (%s)", emptyRec.Code, emptyRec.Body.String())
	}

	// 8. 指向禁用用户的 ticket 对齐 V2 返回 403 "用户不存在或已禁用"
	disabled := false
	_ = kv.SetSetting(context.Background(), userProfileMetaKeyPrefix+"1", userProfileMeta{IsActive: &disabled}, false)
	inactiveTicket, err := ssoSvc.IssueTicket(localAdmin.ID, localAdmin.Username)
	if err != nil {
		t.Fatalf("IssueTicket for disabled user: %v", err)
	}
	inactReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/exchange", strings.NewReader(`{"ticket":"`+inactiveTicket+`"}`))
	inactReq.Header.Set("Content-Type", "application/json")
	inactRec := httptest.NewRecorder()
	router.ServeHTTP(inactRec, inactReq)
	if inactRec.Code != http.StatusForbidden || !strings.Contains(inactRec.Body.String(), "用户不存在或已禁用") {
		t.Fatalf("expected disabled user ticket to return 403 V2 message, got %d (%s)", inactRec.Code, inactRec.Body.String())
	}
}
