package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

const (
	authProvidersSettingKey = "AuthProviders"
	ssoRemoteModuleID       = "mp_oidc_sso"
	ssoRemoteEntryRelURL    = "/auth/sso/remoteEntry.js"
	ssoStateTTL             = 10 * time.Minute
	ssoTicketTTL            = 60 * time.Second
	maxSSOPendingEntries    = 512
	maxSSOBodyBytes         = 512 << 10
)

// SSOProviderConfig 描述一个外部 OIDC / OAuth2 单点登录提供方配置。
type SSOProviderConfig struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Icon            string            `json:"icon,omitempty"`
	Enabled         *bool             `json:"enabled,omitempty"`
	IssuerURL       string            `json:"issuer_url,omitempty"`
	AuthorizeURL    string            `json:"authorize_url,omitempty"`
	TokenURL        string            `json:"token_url,omitempty"`
	UserInfoURL     string            `json:"userinfo_url,omitempty"`
	ClientID        string            `json:"client_id"`
	ClientSecret    string            `json:"client_secret,omitempty"`
	Scopes          []string          `json:"scopes,omitempty"`
	UsernameClaim   string            `json:"username_claim,omitempty"`
	UserMapping     map[string]string `json:"user_mapping,omitempty"`
	DefaultUsername string            `json:"default_username,omitempty"`
	AutoCreateUser  bool              `json:"auto_create_user,omitempty"`
	UseProxy        bool              `json:"use_proxy,omitempty"`
}

func (p SSOProviderConfig) isEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

type ssoPendingState struct {
	providerID   string
	codeVerifier string
	redirectURI  string
	expiresAt    time.Time
}

type ssoIssuedTicket struct {
	userID    int64
	username  string
	expiresAt time.Time
}

type oidcDiscoveryDoc struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	fetchedAt             time.Time
}

// SSOService 管理外部 OIDC / OAuth2 登录状态（state + PKCE）、一次性兑换票据（ticket）与 OIDC Discovery 缓存。
type SSOService struct {
	mu         sync.Mutex
	states     map[string]ssoPendingState
	tickets    map[string]ssoIssuedTicket
	discovery  map[string]oidcDiscoveryDoc
	HTTPClient *http.Client
	Now        func() time.Time
}

// NewSSOService 创建单点登录运行时状态管理器。
func NewSSOService() *SSOService {
	return &SSOService{
		states:    make(map[string]ssoPendingState),
		tickets:   make(map[string]ssoIssuedTicket),
		discovery: make(map[string]oidcDiscoveryDoc),
		HTTPClient: &http.Client{
			Timeout: 12 * time.Second,
		},
		Now: time.Now,
	}
}

func (s *SSOService) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SSOService) saveState(state string, entry ssoPendingState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.states {
		if !now.Before(v.expiresAt) {
			delete(s.states, k)
		}
	}
	if len(s.states) >= maxSSOPendingEntries {
		for k := range s.states {
			delete(s.states, k)
			break
		}
	}
	s.states[state] = entry
}

func (s *SSOService) consumeState(state, providerID string) (ssoPendingState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.states[state]
	if !ok {
		return ssoPendingState{}, false
	}
	delete(s.states, state)
	if !s.now().Before(entry.expiresAt) || !strings.EqualFold(entry.providerID, providerID) {
		return ssoPendingState{}, false
	}
	return entry, true
}

// IssueTicket 签发一张单次有效、60 秒过期的登录兑换票据（供 OAuth 回调完成后交由前端 POST /auth/exchange 兑换 JWT）。
func (s *SSOService) IssueTicket(userID int64, username string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tickets {
		if !now.Before(v.expiresAt) {
			delete(s.tickets, k)
		}
	}
	if len(s.tickets) >= maxSSOPendingEntries {
		for k := range s.tickets {
			delete(s.tickets, k)
			break
		}
	}
	s.tickets[ticket] = ssoIssuedTicket{
		userID:    userID,
		username:  username,
		expiresAt: now.Add(ssoTicketTTL),
	}
	return ticket, nil
}

func (s *SSOService) consumeTicket(ticket string) (ssoIssuedTicket, bool) {
	trimmed := strings.TrimSpace(ticket)
	if trimmed == "" {
		return ssoIssuedTicket{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.tickets[trimmed]
	if !ok {
		return ssoIssuedTicket{}, false
	}
	delete(s.tickets, trimmed)
	if !s.now().Before(entry.expiresAt) {
		return ssoIssuedTicket{}, false
	}
	return entry, true
}

func (d Dependencies) ssoService() *SSOService {
	if d.SSO != nil {
		return d.SSO
	}
	return defaultSSOService
}

var defaultSSOService = NewSSOService()

// listAuthProvidersV1 对应 V2 `GET /api/v1/auth/providers`：
// 1. 当存在已注册的 Passkey 时，返回 `type="system", method="passkey"` 激活登录页“使用通行密钥登录”按钮；
// 2. 当配置了外部 OIDC / OAuth2 提供方时，返回 `type="plugin", remote={...}` 激活登录页第三方单点登录入口；
// 3. 均未配置时返回空数组 `[]`。
func (d Dependencies) listAuthProvidersV1(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, d.collectAuthProviders(r.Context()))
}

func (d Dependencies) listAuthProvidersV2(w http.ResponseWriter, r *http.Request) {
	writeSuccess(w, d.collectAuthProviders(r.Context()))
}

func (d Dependencies) collectAuthProviders(ctx context.Context) []map[string]any {
	providers := make([]map[string]any, 0, 2)

	if index, err := d.loadPasskeyIndex(ctx); err == nil && len(index) > 0 {
		providers = append(providers, map[string]any{
			"id":      "system:passkey",
			"type":    "system",
			"method":  "passkey",
			"name":    "通行密钥",
			"icon":    "material-symbols:passkey",
			"enabled": true,
		})
	}

	for _, cfg := range d.loadSSOProviderConfigs(ctx) {
		if !cfg.isEnabled() || strings.TrimSpace(cfg.ID) == "" || strings.TrimSpace(cfg.ClientID) == "" {
			continue
		}
		name := strings.TrimSpace(cfg.Name)
		if name == "" {
			name = strings.ToUpper(strings.TrimSpace(cfg.ID))
		}
		icon := strings.TrimSpace(cfg.Icon)
		if icon == "" {
			icon = "mdi-shield-account-outline"
		}
		providers = append(providers, map[string]any{
			"id":        strings.TrimSpace(cfg.ID),
			"name":      name,
			"icon":      icon,
			"type":      "plugin",
			"plugin_id": ssoRemoteModuleID,
			"component": "AuthPage",
			"enabled":   true,
			"remote": map[string]any{
				"id":  ssoRemoteModuleID,
				"url": ssoRemoteEntryRelURL,
			},
		})
	}
	return providers
}

func (d Dependencies) loadSSOProviderConfigs(ctx context.Context) []SSOProviderConfig {
	var list []SSOProviderConfig
	seen := make(map[string]struct{})

	if store := d.userConfigStore(); store != nil {
		var saved []SSOProviderConfig
		if found, err := store.GetSetting(ctx, authProvidersSettingKey, &saved); err == nil && found {
			for _, item := range saved {
				id := strings.ToLower(strings.TrimSpace(item.ID))
				if id == "" {
					continue
				}
				item.ID = id
				seen[id] = struct{}{}
				list = append(list, item)
			}
		}
	}

	if envCfg, ok := loadEnvSSOProviderConfig(); ok {
		if _, exists := seen[envCfg.ID]; !exists {
			list = append(list, envCfg)
		}
	}
	return list
}

func loadEnvSSOProviderConfig() (SSOProviderConfig, bool) {
	firstEnv := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v
			}
		}
		return ""
	}
	clientID := firstEnv("OIDC_CLIENT_ID", "MOVIEPILOT_SSO_CLIENT_ID")
	issuerURL := firstEnv("OIDC_ISSUER_URL", "MOVIEPILOT_SSO_ISSUER_URL")
	authorizeURL := firstEnv("OIDC_AUTHORIZE_URL", "MOVIEPILOT_SSO_AUTHORIZE_URL")
	tokenURL := firstEnv("OIDC_TOKEN_URL", "MOVIEPILOT_SSO_TOKEN_URL")
	if clientID == "" || (issuerURL == "" && (authorizeURL == "" || tokenURL == "")) {
		return SSOProviderConfig{}, false
	}
	id := strings.ToLower(firstEnv("OIDC_PROVIDER_ID", "MOVIEPILOT_SSO_PROVIDER_ID"))
	if id == "" {
		id = "oidc"
	}
	name := firstEnv("OIDC_PROVIDER_NAME", "MOVIEPILOT_SSO_PROVIDER_NAME")
	if name == "" {
		name = "SSO 单点登录"
	}
	var scopes []string
	if rawScopes := firstEnv("OIDC_SCOPES", "MOVIEPILOT_SSO_SCOPES"); rawScopes != "" {
		for _, part := range strings.FieldsFunc(rawScopes, func(r rune) bool { return r == ',' || r == ' ' }) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				scopes = append(scopes, trimmed)
			}
		}
	}
	autoCreate := strings.EqualFold(firstEnv("OIDC_AUTO_CREATE_USER", "MOVIEPILOT_SSO_AUTO_CREATE_USER"), "true") ||
		firstEnv("OIDC_AUTO_CREATE_USER", "MOVIEPILOT_SSO_AUTO_CREATE_USER") == "1"
	useProxy := strings.EqualFold(firstEnv("OIDC_USE_PROXY", "MOVIEPILOT_SSO_USE_PROXY"), "true") ||
		firstEnv("OIDC_USE_PROXY", "MOVIEPILOT_SSO_USE_PROXY") == "1"

	return SSOProviderConfig{
		ID:              id,
		Name:            name,
		Icon:            firstEnv("OIDC_PROVIDER_ICON", "MOVIEPILOT_SSO_PROVIDER_ICON"),
		IssuerURL:       issuerURL,
		AuthorizeURL:    authorizeURL,
		TokenURL:        tokenURL,
		UserInfoURL:     firstEnv("OIDC_USERINFO_URL", "MOVIEPILOT_SSO_USERINFO_URL"),
		ClientID:        clientID,
		ClientSecret:    firstEnv("OIDC_CLIENT_SECRET", "MOVIEPILOT_SSO_CLIENT_SECRET"),
		Scopes:          scopes,
		UsernameClaim:   firstEnv("OIDC_USERNAME_CLAIM", "MOVIEPILOT_SSO_USERNAME_CLAIM"),
		DefaultUsername: firstEnv("OIDC_DEFAULT_USER", "MOVIEPILOT_SSO_DEFAULT_USER"),
		AutoCreateUser:  autoCreate,
		UseProxy:        useProxy,
	}, true
}

func (d Dependencies) findSSOProvider(ctx context.Context, providerID string) (SSOProviderConfig, bool) {
	wanted := strings.ToLower(strings.TrimSpace(providerID))
	if wanted == "" {
		return SSOProviderConfig{}, false
	}
	for _, item := range d.loadSSOProviderConfigs(ctx) {
		if strings.EqualFold(item.ID, wanted) && item.isEnabled() {
			return item, true
		}
	}
	return SSOProviderConfig{}, false
}

// ssoAuthorize 对应 `GET /api/v1/auth/sso/{provider_id}/authorize`：生成 CSRF state + PKCE 并重定向至外部 IdP。
func (d Dependencies) ssoAuthorize(w http.ResponseWriter, r *http.Request) {
	providerID := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider_id")))
	cfg, found := d.findSSOProvider(r.Context(), providerID)
	if !found {
		writeError(w, http.StatusNotFound, "未找到启用的单点登录提供方")
		return
	}

	endpoints, err := d.resolveSSOEndpoints(r.Context(), cfg)
	if err != nil || strings.TrimSpace(endpoints.AuthorizationEndpoint) == "" {
		msg := "单点登录授权地址不可用"
		if err != nil {
			msg += "：" + err.Error()
		}
		writeError(w, http.StatusBadGateway, msg)
		return
	}

	state, err := randomURLToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成单点登录状态失败")
		return
	}
	codeVerifier, err := randomURLToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成 PKCE 校验码失败")
		return
	}
	sum := sha256.Sum256([]byte(codeVerifier))
	codeChallenge := base64.RawURLEncoding.EncodeToString(sum[:])

	redirectURI := d.buildSSOCallbackURL(r, cfg.ID)
	svc := d.ssoService()
	svc.saveState(state, ssoPendingState{
		providerID:   cfg.ID,
		codeVerifier: codeVerifier,
		redirectURI:  redirectURI,
		expiresAt:    svc.now().Add(ssoStateTTL),
	})

	authURL, err := url.Parse(endpoints.AuthorizationEndpoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, "单点登录授权地址格式无效")
		return
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

// ssoCallback 对应 `GET /api/v1/auth/sso/{provider_id}/callback`：
// 校验 state + PKCE，向 IdP 兑换令牌、映射本地用户、签发一次性 ticket 并通过 postMessage 回传登录窗口。
func (d Dependencies) ssoCallback(w http.ResponseWriter, r *http.Request) {
	providerID := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider_id")))
	if idpErr := strings.TrimSpace(r.URL.Query().Get("error")); idpErr != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		if desc == "" {
			desc = idpErr
		}
		writeSSOPopupResult(w, r, "", "单点登录被拒绝："+desc)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if code == "" || state == "" {
		writeSSOPopupResult(w, r, "", "单点登录回调缺少授权码或状态参数")
		return
	}

	pending, ok := d.ssoService().consumeState(state, providerID)
	if !ok {
		writeSSOPopupResult(w, r, "", "单点登录会话已过期或状态校验失败，请重试")
		return
	}

	cfg, found := d.findSSOProvider(r.Context(), providerID)
	if !found {
		writeSSOPopupResult(w, r, "", "单点登录提供方不存在或已停用")
		return
	}

	endpoints, err := d.resolveSSOEndpoints(r.Context(), cfg)
	if err != nil || strings.TrimSpace(endpoints.TokenEndpoint) == "" {
		writeSSOPopupResult(w, r, "", "单点登录令牌端点不可用")
		return
	}

	claims, err := d.exchangeSSOCodeForClaims(r.Context(), cfg, endpoints, code, pending)
	if err != nil {
		writeSSOPopupResult(w, r, "", "单点登录身份验证失败："+err.Error())
		return
	}

	user, err := d.resolveSSOUser(r.Context(), cfg, claims)
	if err != nil {
		writeSSOPopupResult(w, r, "", err.Error())
		return
	}

	ticket, err := d.ssoService().IssueTicket(user.ID, user.Username)
	if err != nil {
		writeSSOPopupResult(w, r, "", "签发登录兑换票据失败")
		return
	}
	writeSSOPopupResult(w, r, ticket, "")
}

type ssoExchangeRequest struct {
	Ticket string `json:"ticket"`
}

// authExchangeV1 对应 V2 `POST /api/v1/auth/exchange`：用一次性 SSO ticket 换取正式 JWT 与资源 Cookie。
func (d Dependencies) authExchangeV1(w http.ResponseWriter, r *http.Request) {
	payload, status, msg := d.exchangeSSOTicket(w, r)
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// authExchangeV2 对应 V2 `POST /api/v2/auth/exchange`：以 `{success:true, data:{...}}` 信封返回。
func (d Dependencies) authExchangeV2(w http.ResponseWriter, r *http.Request) {
	payload, status, msg := d.exchangeSSOTicket(w, r)
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}
	writeSuccess(w, payload)
}

func (d Dependencies) exchangeSSOTicket(w http.ResponseWriter, r *http.Request) (map[string]any, int, string) {
	if d.Auth == nil {
		return nil, http.StatusServiceUnavailable, "鉴权服务未初始化"
	}
	var req ssoExchangeRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
	}
	if strings.TrimSpace(req.Ticket) == "" {
		return nil, http.StatusUnauthorized, "认证票据无效或已过期"
	}
	issued, ok := d.ssoService().consumeTicket(req.Ticket)
	if !ok {
		return nil, http.StatusUnauthorized, "认证票据无效或已过期"
	}

	user, err := d.lookupSSOUserRecord(r.Context(), issued.userID, issued.username)
	if err != nil {
		return nil, http.StatusForbidden, "用户不存在或已禁用"
	}
	if meta := d.loadUserProfileMeta(r.Context(), user.ID); meta.IsActive != nil && !*meta.IsActive {
		return nil, http.StatusForbidden, "用户不存在或已禁用"
	}

	accessToken, err := d.Auth.AccessToken(user)
	if err != nil {
		return nil, http.StatusInternalServerError, "生成访问令牌失败"
	}
	resourceToken, err := d.Auth.ResourceToken(user, resourceTokenLifetime)
	if err != nil {
		return nil, http.StatusInternalServerError, "生成资源令牌失败"
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     resourceCookieName,
		Value:    resourceToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	perms := user.Permissions
	if perms == nil {
		perms = map[string]any{}
	}
	return map[string]any{
		"access_token": accessToken,
		"token_type":   "bearer",
		"super_user":   user.SuperUser,
		"user_id":      user.ID,
		"user_name":    user.Username,
		"avatar":       user.Avatar,
		"level":        d.resolveUserAuthLevel(r.Context()),
		"permissions":  perms,
		"wizard":       false,
	}, http.StatusOK, ""
}

func (d Dependencies) lookupSSOUserRecord(ctx context.Context, userID int64, username string) (auth.User, error) {
	if strings.TrimSpace(username) != "" {
		if u, err := d.lookupUserByName(ctx, username); err == nil {
			return u, nil
		}
	}
	if userID > 0 {
		if d.Users != nil {
			if u, err := d.Users.UserByID(ctx, userID); err == nil {
				return u, nil
			}
		}
		if d.Store != nil {
			if u, err := d.Store.UserByID(ctx, userID); err == nil {
				return u, nil
			}
		}
	}
	return auth.User{}, errors.New("user not found")
}

func (d Dependencies) ssoHTTPClient(ctx context.Context, useProxy bool) *http.Client {
	if useProxy {
		if cl, err := d.nettestHTTPClient(ctx, true); err == nil && cl != nil {
			return cl
		}
	}
	svc := d.ssoService()
	if svc.HTTPClient != nil {
		return svc.HTTPClient
	}
	return &http.Client{Timeout: 12 * time.Second}
}

func (d Dependencies) resolveSSOEndpoints(ctx context.Context, cfg SSOProviderConfig) (oidcDiscoveryDoc, error) {
	out := oidcDiscoveryDoc{
		AuthorizationEndpoint: strings.TrimSpace(cfg.AuthorizeURL),
		TokenEndpoint:         strings.TrimSpace(cfg.TokenURL),
		UserinfoEndpoint:      strings.TrimSpace(cfg.UserInfoURL),
	}
	issuer := strings.TrimRight(strings.TrimSpace(cfg.IssuerURL), "/")
	if issuer == "" || (out.AuthorizationEndpoint != "" && out.TokenEndpoint != "") {
		return out, nil
	}

	svc := d.ssoService()
	svc.mu.Lock()
	cached, hasCached := svc.discovery[issuer]
	svc.mu.Unlock()
	if hasCached && svc.now().Sub(cached.fetchedAt) < 30*time.Minute {
		if out.AuthorizationEndpoint == "" {
			out.AuthorizationEndpoint = cached.AuthorizationEndpoint
		}
		if out.TokenEndpoint == "" {
			out.TokenEndpoint = cached.TokenEndpoint
		}
		if out.UserinfoEndpoint == "" {
			out.UserinfoEndpoint = cached.UserinfoEndpoint
		}
		return out, nil
	}

	wellKnownURL := issuer + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnownURL, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.ssoHTTPClient(ctx, cfg.UseProxy).Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("OIDC 发现端点返回 HTTP %d", resp.StatusCode)
	}
	var discovered oidcDiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSSOBodyBytes)).Decode(&discovered); err != nil {
		return out, fmt.Errorf("解析 OIDC 发现配置失败")
	}
	discovered.fetchedAt = svc.now()
	svc.mu.Lock()
	svc.discovery[issuer] = discovered
	svc.mu.Unlock()

	if out.AuthorizationEndpoint == "" {
		out.AuthorizationEndpoint = strings.TrimSpace(discovered.AuthorizationEndpoint)
	}
	if out.TokenEndpoint == "" {
		out.TokenEndpoint = strings.TrimSpace(discovered.TokenEndpoint)
	}
	if out.UserinfoEndpoint == "" {
		out.UserinfoEndpoint = strings.TrimSpace(discovered.UserinfoEndpoint)
	}
	return out, nil
}

func (d Dependencies) exchangeSSOCodeForClaims(
	ctx context.Context,
	cfg SSOProviderConfig,
	endpoints oidcDiscoveryDoc,
	code string,
	pending ssoPendingState,
) (map[string]any, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", pending.redirectURI)
	form.Set("client_id", cfg.ClientID)
	if strings.TrimSpace(cfg.ClientSecret) != "" {
		form.Set("client_secret", cfg.ClientSecret)
	}
	if pending.codeVerifier != "" {
		form.Set("code_verifier", pending.codeVerifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoints.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("构造令牌交换请求失败")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := d.ssoHTTPClient(ctx, cfg.UseProxy)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求令牌端点失败：%w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxSSOBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("令牌端点返回 HTTP %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		// 兼容极少数如旧版 GitHub OAuth 返回 query-encoded 响应
		if parsedVals, qErr := url.ParseQuery(string(body)); qErr == nil && parsedVals.Get("access_token") != "" {
			tokenResp.AccessToken = parsedVals.Get("access_token")
			tokenResp.IDToken = parsedVals.Get("id_token")
		} else {
			return nil, errors.New("解析令牌响应失败")
		}
	}
	if tokenResp.Error != "" {
		if tokenResp.ErrorDesc != "" {
			return nil, errors.New(tokenResp.ErrorDesc)
		}
		return nil, errors.New(tokenResp.Error)
	}

	claims := make(map[string]any)
	// 从 TLS 直连 Token Endpoint 返回的 id_token 提取标准 OIDC 声明（OIDC Core §3.1.3.7）
	if idClaims, ok := decodeJWTClaimsPayload(tokenResp.IDToken); ok {
		for k, v := range idClaims {
			claims[k] = v
		}
	}

	if strings.TrimSpace(endpoints.UserinfoEndpoint) != "" && strings.TrimSpace(tokenResp.AccessToken) != "" {
		uReq, uErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoints.UserinfoEndpoint, nil)
		if uErr == nil {
			uReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tokenResp.AccessToken))
			uReq.Header.Set("Accept", "application/json")
			if uResp, doErr := client.Do(uReq); doErr == nil {
				uBody, _ := io.ReadAll(io.LimitReader(uResp.Body, maxSSOBodyBytes))
				_ = uResp.Body.Close()
				if uResp.StatusCode >= 200 && uResp.StatusCode < 300 {
					var uClaims map[string]any
					if json.Unmarshal(uBody, &uClaims) == nil {
						for k, v := range uClaims {
							claims[k] = v
						}
					}
				}
			}
		}
	}

	if len(claims) == 0 {
		return nil, errors.New("未从身份提供方获取到用户身份声明")
	}
	return claims, nil
}

func decodeJWTClaimsPayload(rawJWT string) (map[string]any, bool) {
	parts := strings.Split(strings.TrimSpace(rawJWT), ".")
	if len(parts) != 3 {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if err := json.Unmarshal(decoded, &claims); err != nil || len(claims) == 0 {
		return nil, false
	}
	return claims, true
}

func (d Dependencies) resolveSSOUser(ctx context.Context, cfg SSOProviderConfig, claims map[string]any) (auth.User, error) {
	candidates := extractSSOIdentityCandidates(cfg.UsernameClaim, claims)

	// 1. 显式映射优先（支持外部用户名、邮箱或 sub 映射到本地 MoviePilot 用户名）
	if len(cfg.UserMapping) > 0 {
		for _, cand := range candidates {
			for extKey, localName := range cfg.UserMapping {
				if strings.EqualFold(strings.TrimSpace(extKey), cand) && strings.TrimSpace(localName) != "" {
					if u, err := d.lookupUserByName(ctx, strings.TrimSpace(localName)); err == nil {
						return u, nil
					}
				}
			}
		}
	}

	// 2. 同名本地用户匹配
	for _, cand := range candidates {
		if u, err := d.lookupUserByName(ctx, cand); err == nil {
			return u, nil
		}
		if at := strings.Index(cand, "@"); at > 0 {
			if u, err := d.lookupUserByName(ctx, cand[:at]); err == nil {
				return u, nil
			}
		}
	}

	// 3. 配置了默认映射账号（如家庭自建单管理员环境）
	if defUser := strings.TrimSpace(cfg.DefaultUsername); defUser != "" {
		if u, err := d.lookupUserByName(ctx, defUser); err == nil {
			return u, nil
		}
	}

	// 4. 开启自动建号时为新 SSO 用户自动初始化普通账号
	if cfg.AutoCreateUser && d.Store != nil && len(candidates) > 0 {
		newUsername := sanitizeSSOUsername(candidates[0])
		if newUsername != "" {
			randomPW, pwErr := randomURLToken(24)
			if pwErr == nil {
				if hash, hErr := auth.HashPassword(randomPW + "Aa1!"); hErr == nil {
					if createdUser, cErr := d.Store.CreateUser(ctx, newUsername, hash, false, map[string]any{}); cErr == nil {
						return createdUser, nil
					}
				}
			}
		}
	}

	return auth.User{}, errors.New("未找到匹配的 MoviePilot 本地用户，请先在用户管理中创建同名账号或配置用户映射")
}

func extractSSOIdentityCandidates(preferredClaim string, claims map[string]any) []string {
	keys := make([]string, 0, 7)
	if trimmed := strings.TrimSpace(preferredClaim); trimmed != "" {
		keys = append(keys, trimmed)
	}
	keys = append(keys, "preferred_username", "login", "username", "email", "name", "sub")
	seen := make(map[string]struct{})
	var out []string
	for _, k := range keys {
		raw, ok := claims[k]
		if !ok || raw == nil {
			continue
		}
		val := strings.TrimSpace(fmt.Sprint(raw))
		if val == "" {
			continue
		}
		lower := strings.ToLower(val)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, val)
	}
	return out
}

func sanitizeSSOUsername(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if at := strings.Index(trimmed, "@"); at > 0 {
		trimmed = trimmed[:at]
	}
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (d Dependencies) buildSSOCallbackURL(r *http.Request, providerID string) string {
	base := strings.TrimRight(strings.TrimSpace(d.Config.AppDomain), "/")
	if base == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if host == "" {
			host = "localhost:3001"
		}
		base = scheme + "://" + host
	}
	return fmt.Sprintf("%s/api/v1/auth/sso/%s/callback", base, url.PathEscape(providerID))
}

func randomURLToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func writeSSOPopupResult(w http.ResponseWriter, r *http.Request, ticket, errMsg string) {
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "json") {
		if errMsg != "" {
			writeJSON(w, http.StatusUnauthorized, Response{Success: false, Message: errMsg})
			return
		}
		writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{"ticket": ticket}})
		return
	}

	payload := map[string]any{"type": "mp-sso-ticket", "ticket": ticket}
	statusTitle := "单点登录成功，正在返回 MoviePilot..."
	if errMsg != "" {
		payload = map[string]any{"type": "mp-sso-error", "error": errMsg}
		statusTitle = errMsg
	}
	encodedPayload, _ := json.Marshal(payload)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="zh-CN">
<head><meta charset="utf-8"><title>MoviePilot SSO</title></head>
<body style="font-family:system-ui,-apple-system,sans-serif;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;background:#121212;color:#e4e4e7;">
<div style="text-align:center;padding:24px;max-width:420px;">
  <p style="font-size:15px;line-height:1.6;">%s</p>
</div>
<script>
(function() {
  var msg = %s;
  if (window.opener && !window.opener.closed) {
    try { window.opener.postMessage(msg, window.location.origin); } catch (e) {}
    setTimeout(function() { window.close(); }, 150);
  }
})();
</script>
</body>
</html>`, html.EscapeString(statusTitle), string(encodedPayload))
}

// ssoRemoteEntryJS 对应 `GET /api/v1/auth/sso/remoteEntry.js`：
// 向官方前端 `login-D6jum6k-.js` 的 `loadRemoteComponentFromModule` 提供零外部构建依赖的
// Vite ESM Module Federation `AuthPage` 组件，自动拉起 OAuth2/OIDC 授权弹窗并把一次性 ticket 交回宿主完成 `/auth/exchange`。
func (d Dependencies) ssoRemoteEntryJS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ssoFederationRemoteEntryScript)
}

const ssoFederationRemoteEntryScript = `let sharedScope = {};

export function init(scope) {
  sharedScope = scope || {};
}

async function loadVue() {
  const vueVersions = sharedScope && sharedScope.vue;
  if (vueVersions) {
    const firstVer = Object.keys(vueVersions)[0];
    if (firstVer && typeof vueVersions[firstVer].get === "function") {
      const factory = await vueVersions[firstVer].get();
      return typeof factory === "function" ? factory() : factory;
    }
  }
  throw new Error("Shared Vue runtime unavailable");
}

export async function get(moduleName) {
  if (moduleName !== "./AuthPage" && moduleName !== "AuthPage") {
    throw new Error("Unknown module: " + moduleName);
  }
  const Vue = await loadVue();
  const { defineComponent, h, ref, onMounted, onBeforeUnmount } = Vue;

  const AuthPage = defineComponent({
    name: "MoviePilotSSOAuthPage",
    props: {
      api: { type: Object, default: null },
      provider: { type: Object, required: true },
      pluginId: { type: String, default: "" }
    },
    emits: ["authenticated", "error", "close"],
    setup(props, { emit }) {
      const statusText = ref("正在打开单点登录授权窗口...");
      let popupWin = null;
      let checkTimer = null;
      let finished = false;

      const authURL = () => {
        const id = encodeURIComponent((props.provider && props.provider.id) || "oidc");
        return new URL("api/v1/auth/sso/" + id + "/authorize", document.baseURI).href;
      };

      const openPopup = () => {
        const w = 520, hPx = 640;
        const left = Math.max(0, Math.round(window.screenX + (window.outerWidth - w) / 2));
        const top = Math.max(0, Math.round(window.screenY + (window.outerHeight - hPx) / 2));
        popupWin = window.open(
          authURL(),
          "mp_sso_login",
          "width=" + w + ",height=" + hPx + ",left=" + left + ",top=" + top + ",resizable=yes,scrollbars=yes"
        );
        if (!popupWin) {
          statusText.value = "浏览器拦截了弹出窗口，请点击下方按钮继续完成单点登录。";
          return;
        }
        statusText.value = "请在弹出的身份认证窗口中完成登录...";
        if (checkTimer) clearInterval(checkTimer);
        checkTimer = setInterval(() => {
          if (!finished && popupWin && popupWin.closed) {
            clearInterval(checkTimer);
            checkTimer = null;
            statusText.value = "登录窗口已关闭，如需重试请点击下方按钮。";
          }
        }, 600);
      };

      const onMessage = (event) => {
        if (event.origin !== window.location.origin) return;
        const data = event.data;
        if (!data || typeof data !== "object") return;
        if (data.type === "mp-sso-ticket" && data.ticket) {
          finished = true;
          if (checkTimer) clearInterval(checkTimer);
          emit("authenticated", { ticket: data.ticket });
        } else if (data.type === "mp-sso-error") {
          finished = true;
          if (checkTimer) clearInterval(checkTimer);
          emit("error", data.error || "单点登录失败");
        }
      };

      onMounted(() => {
        window.addEventListener("message", onMessage);
        openPopup();
      });

      onBeforeUnmount(() => {
        window.removeEventListener("message", onMessage);
        if (checkTimer) clearInterval(checkTimer);
      });

      return () => h("div", { style: "padding: 16px 8px; text-align: center;" }, [
        h("p", { style: "margin-bottom: 18px; font-size: 14px; opacity: 0.88;" }, statusText.value),
        h("div", { style: "display: flex; gap: 12px; justify-content: center;" }, [
          h("button", {
            type: "button",
            onClick: openPopup,
            style: "padding: 8px 18px; border-radius: 8px; background: rgb(var(--v-theme-primary, 25,118,210)); color: #fff; font-weight: 500; cursor: pointer; border: none;"
          }, "打开授权窗口"),
          h("button", {
            type: "button",
            onClick: () => emit("close"),
            style: "padding: 8px 16px; border-radius: 8px; background: transparent; border: 1px solid rgba(128,128,128,0.35); color: inherit; cursor: pointer;"
          }, "取消")
        ])
      ]);
    }
  });

  return () => AuthPage;
}
`
