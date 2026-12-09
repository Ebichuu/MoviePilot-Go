package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	userSiteAuthParamsSettingKey = "UserSiteAuthParams"
	userSiteAuthStatusSettingKey = "UserSiteAuthStatus"
	defaultIYUUAuthAPIURL        = "https://api.iyuu.cn/index.php?s=App.User.Login"
	maxSiteAuthBodyBytes         = 512 << 10
)

// SiteAuthVerifier 承载 V2 `/api/v1/site/auth` 在线凭据校验的 HTTP 客户端与可注入测试地址。
type SiteAuthVerifier struct {
	mu         sync.RWMutex
	HTTPClient *http.Client
	IYUUAPIURL string
	SiteURLs   map[string]string
}

// NewSiteAuthVerifier 创建带默认超时的站点用户认证校验器。
func NewSiteAuthVerifier() *SiteAuthVerifier {
	return &SiteAuthVerifier{
		HTTPClient: &http.Client{Timeout: 12 * time.Second},
		IYUUAPIURL: defaultIYUUAuthAPIURL,
	}
}

// SetProxy 更新站点用户认证请求的出口代理。
func (v *SiteAuthVerifier) SetProxy(rawProxy string) error {
	if v == nil {
		return nil
	}
	trimmed := strings.TrimSpace(rawProxy)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if trimmed != "" {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return err
		}
		transport.Proxy = http.ProxyURL(parsed)
	}
	v.mu.Lock()
	v.HTTPClient = &http.Client{
		Timeout:   12 * time.Second,
		Transport: transport,
	}
	v.mu.Unlock()
	return nil
}

func (v *SiteAuthVerifier) client() *http.Client {
	if v != nil {
		v.mu.RLock()
		cl := v.HTTPClient
		v.mu.RUnlock()
		if cl != nil {
			return cl
		}
	}
	return &http.Client{Timeout: 12 * time.Second}
}

func (v *SiteAuthVerifier) iyuuURL() string {
	if v != nil && strings.TrimSpace(v.IYUUAPIURL) != "" {
		return strings.TrimSpace(v.IYUUAPIURL)
	}
	return defaultIYUUAuthAPIURL
}

func (v *SiteAuthVerifier) resolveBaseURL(siteKey, defaultURL string) string {
	if v != nil && len(v.SiteURLs) > 0 {
		if custom := strings.TrimSpace(v.SiteURLs[strings.ToLower(siteKey)]); custom != "" {
			return strings.TrimRight(custom, "/")
		}
	}
	return strings.TrimRight(defaultURL, "/")
}

type authSiteParamDef struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Placeholder string `json:"placeholder,omitempty"`
	Tooltip     string `json:"tooltip,omitempty"`
}

type authSiteDef struct {
	Name    string                      `json:"name"`
	Icon    string                      `json:"icon,omitempty"`
	Params  map[string]authSiteParamDef `json:"params"`
	baseURL string
	domain  string
	userKey string
	kind    string // "iyuu" | "nexusphp" | "mteam" | "rousi" | "local"
}

func builtinAuthSiteCatalog() (order []string, defs map[string]authSiteDef) {
	nexusParams := func(userKey, userLabel string) map[string]authSiteParamDef {
		return map[string]authSiteParamDef{
			userKey: {
				Name:        userLabel,
				Type:        "text",
				Placeholder: "请输入站点" + userLabel,
				Tooltip:     "个人资料页中显示的" + userLabel,
			},
			"passkey": {
				Name:        "Passkey密钥",
				Type:        "password",
				Placeholder: "请输入32位Passkey密钥",
				Tooltip:     "站点控制面板中的Passkey密钥",
			},
		}
	}

	list := []struct {
		key string
		def authSiteDef
	}{
		{
			key: "iyuu",
			def: authSiteDef{
				Name: "IYUU (爱语飞飞)",
				Params: map[string]authSiteParamDef{
					"sign": {
						Name:        "IYUU令牌",
						Type:        "password",
						Placeholder: "IYUU...",
						Tooltip:     "请输入 iyuu.cn 个人中心获取的 IYUU Token",
					},
				},
				kind: "iyuu",
			},
		},
		{
			key: "hhclub",
			def: authSiteDef{
				Name:    "憨憨 (HHClub)",
				Params:  nexusParams("username", "用户名"),
				baseURL: "https://hhanclub.top",
				domain:  "hhanclub.top",
				userKey: "username",
				kind:    "nexusphp",
			},
		},
		{
			key: "audiences",
			def: authSiteDef{
				Name:    "观众 (Audiences)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://audiences.me",
				domain:  "audiences.me",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "hddolby",
			def: authSiteDef{
				Name:    "HD杜比 (HDDolby)",
				Params:  nexusParams("id", "用户ID"),
				baseURL: "https://www.hddolby.com",
				domain:  "hddolby.com",
				userKey: "id",
				kind:    "nexusphp",
			},
		},
		{
			key: "zmpt",
			def: authSiteDef{
				Name:    "织梦 (ZMPT)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://zmpt.cc",
				domain:  "zmpt.cc",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "freefarm",
			def: authSiteDef{
				Name:    "自由农场 (FreeFarm)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://pt.0ff.cc",
				domain:  "0ff.cc",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "hdfans",
			def: authSiteDef{
				Name:    "红豆饭 (HDFans)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://hdfans.org",
				domain:  "hdfans.org",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "wintersakura",
			def: authSiteDef{
				Name:    "冬樱 (WinterSakura)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://wintersakura.net",
				domain:  "wintersakura.net",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "leaves",
			def: authSiteDef{
				Name:    "红叶 (Leaves)",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://leaves.red",
				domain:  "leaves.red",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "1ptba",
			def: authSiteDef{
				Name:    "1PTBA",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://1ptba.com",
				domain:  "1ptba.com",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "icc2022",
			def: authSiteDef{
				Name:    "ICC2022",
				Params:  nexusParams("uid", "用户ID"),
				baseURL: "https://www.icc2022.com",
				domain:  "icc2022.com",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "mteam",
			def: authSiteDef{
				Name: "馒头 (M-Team)",
				Params: map[string]authSiteParamDef{
					"apikey": {
						Name:        "API密钥",
						Type:        "password",
						Placeholder: "请输入 M-Team 控制台生成的 x-api-key",
						Tooltip:     "实验室 → 存取令牌生成的 API Key",
					},
				},
				baseURL: "https://api.m-team.cc",
				domain:  "m-team.cc",
				kind:    "mteam",
			},
		},
		{
			key: "rousi",
			def: authSiteDef{
				Name: "RousiPro",
				Params: map[string]authSiteParamDef{
					"passkey": {
						Name:        "Passkey密钥",
						Type:        "password",
						Placeholder: "请输入 RousiPro Passkey",
						Tooltip:     "RousiPro 个人设置中的 Passkey",
					},
				},
				baseURL: "https://rousi.zip",
				domain:  "rousi.zip",
				kind:    "rousi",
			},
		},
		{
			key: "local",
			def: authSiteDef{
				Name: "已添加站点辅助认证",
				Params: map[string]authSiteParamDef{
					"domain": {
						Name:        "站点域名或名称",
						Type:        "text",
						Placeholder: "例如：m-team.cc 或已添加的站点名",
						Tooltip:     "对站点管理中已录入且连通的 PT 站点执行实测认证",
					},
				},
				kind: "local",
			},
		},
	}

	order = make([]string, 0, len(list))
	defs = make(map[string]authSiteDef, len(list))
	for _, item := range list {
		order = append(order, item.key)
		defs[item.key] = item.def
	}
	return order, defs
}

// listSiteAuth 对应 V2 `GET /api/v1/site/auth`：返回前端 UserAuthDialog / 设置向导使用的可认证站点字典。
func (d Dependencies) listSiteAuth(w http.ResponseWriter, _ *http.Request) {
	order, defs := builtinAuthSiteCatalog()
	out := make(map[string]any, len(order))
	for _, key := range order {
		def := defs[key]
		out[key] = map[string]any{
			"name":   def.Name,
			"icon":   def.Icon,
			"params": def.Params,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type siteAuthRequest struct {
	Site   string            `json:"site"`
	Params map[string]string `json:"params"`
}

type persistedSiteAuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	Site          string `json:"site"`
	VerifiedAt    string `json:"verified_at"`
}

// updateSiteAuth 对应 V2 `POST /api/v1/site/auth`：校验用户站点凭据并持久化 UserSiteAuthParams。
func (d Dependencies) updateSiteAuth(w http.ResponseWriter, r *http.Request) {
	var req siteAuthRequest
	if r.Body != nil {
		var raw struct {
			Site   string         `json:"site"`
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&raw); err == nil {
			req.Site = strings.ToLower(strings.TrimSpace(raw.Site))
			if len(raw.Params) > 0 {
				req.Params = make(map[string]string, len(raw.Params))
				for k, v := range raw.Params {
					if v == nil {
						continue
					}
					req.Params[strings.TrimSpace(k)] = strings.TrimSpace(fmt.Sprint(v))
				}
			}
		}
	}
	if req.Site == "" || len(req.Params) == 0 {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: "请输入认证站点和认证参数",
		})
		return
	}

	_, defs := builtinAuthSiteCatalog()
	def, exists := defs[req.Site]
	if !exists {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: fmt.Sprintf("不支持的认证站点：%s", req.Site),
		})
		return
	}

	if store := d.siteAuthSettingStore(); store != nil {
		_ = store.SetSetting(r.Context(), userSiteAuthParamsSettingKey, map[string]any{
			"site":   req.Site,
			"params": req.Params,
		}, false)
	}

	ok, msg := d.verifySiteUserAuth(r.Context(), req.Site, def, req.Params)
	if store := d.siteAuthSettingStore(); store != nil {
		_ = store.SetSetting(r.Context(), userSiteAuthStatusSettingKey, persistedSiteAuthStatus{
			Authenticated: ok,
			Site:          req.Site,
			VerifiedAt:    time.Now().UTC().Format(time.RFC3339),
		}, false)
	}
	writeJSON(w, http.StatusOK, Response{
		Success: ok,
		Message: msg,
	})
}

func (d Dependencies) siteAuthSettingStore() UserConfigStore {
	return d.userConfigStore()
}

func readAuthParam(params map[string]string, siteKey string, suffixes ...string) string {
	upperSite := strings.ToUpper(strings.TrimSpace(siteKey))
	for _, suffix := range suffixes {
		candidates := []string{
			upperSite + "_" + strings.ToUpper(suffix),
			strings.ToLower(siteKey) + "_" + strings.ToLower(suffix),
			strings.ToUpper(suffix),
			strings.ToLower(suffix),
		}
		for _, k := range candidates {
			for pk, pv := range params {
				if strings.EqualFold(strings.TrimSpace(pk), k) && strings.TrimSpace(pv) != "" {
					return strings.TrimSpace(pv)
				}
			}
		}
	}
	return ""
}

func (d Dependencies) verifySiteUserAuth(ctx context.Context, siteKey string, def authSiteDef, params map[string]string) (bool, string) {
	verifier := d.SiteAuth
	if verifier == nil {
		verifier = NewSiteAuthVerifier()
	}

	switch def.kind {
	case "iyuu":
		sign := readAuthParam(params, siteKey, "sign", "token")
		if sign == "" {
			return false, "请输入 IYUU 令牌"
		}
		return verifyIYUUToken(ctx, verifier, sign)

	case "nexusphp":
		userVal := readAuthParam(params, siteKey, def.userKey, "uid", "username", "id")
		passkey := readAuthParam(params, siteKey, "passkey")
		if userVal == "" || passkey == "" {
			return false, fmt.Sprintf("请完整填写 %s 的认证参数", def.Name)
		}
		baseURL := verifier.resolveBaseURL(siteKey, def.baseURL)
		if custom := d.configuredSiteURLByDomain(ctx, def.domain); custom != "" && (verifier.SiteURLs == nil || verifier.SiteURLs[siteKey] == "") {
			baseURL = strings.TrimRight(custom, "/")
		}
		return verifyNexusPHPPasskey(ctx, verifier.client(), baseURL, def.Name, userVal, passkey)

	case "mteam":
		apiKey := readAuthParam(params, siteKey, "apikey", "key", "token")
		if apiKey == "" {
			return false, "请输入 M-Team API 密钥"
		}
		baseURL := verifier.resolveBaseURL(siteKey, def.baseURL)
		return verifyMTeamAPIKey(ctx, verifier.client(), baseURL, apiKey)

	case "rousi":
		passkey := readAuthParam(params, siteKey, "passkey", "apikey", "token")
		if passkey == "" {
			return false, "请输入 RousiPro Passkey"
		}
		baseURL := verifier.resolveBaseURL(siteKey, def.baseURL)
		return verifyRousiPasskey(ctx, verifier.client(), baseURL, passkey)

	case "local":
		target := readAuthParam(params, siteKey, "domain", "site", "name")
		if target == "" {
			return false, "请输入已添加的站点域名或名称"
		}
		return d.verifyLocalConfiguredSiteAuth(ctx, target)

	default:
		return false, "未知认证类型"
	}
}

func verifyIYUUToken(ctx context.Context, verifier *SiteAuthVerifier, token string) (bool, string) {
	endpoint := verifier.iyuuURL()
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return false, "IYUU 认证地址配置无效"
	}
	q := parsed.Query()
	q.Set("token", token)
	q.Set("sign", token)
	parsed.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return false, "构造 IYUU 认证请求失败"
	}
	req.Header.Set("Token", token)
	resp, err := verifier.client().Do(req)
	if err != nil {
		return false, "连接 IYUU 认证服务失败：" + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxSiteAuthBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Sprintf("IYUU 认证服务返回 HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Ret     int    `json:"ret"`
		Errcode *int   `json:"errcode"`
		Code    *int   `json:"code"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		if payload.Ret == 200 || (payload.Errcode != nil && *payload.Errcode == 0) || (payload.Code != nil && (*payload.Code == 0 || *payload.Code == 200)) {
			return true, "IYUU 用户认证成功"
		}
		reason := strings.TrimSpace(payload.Msg)
		if reason == "" {
			reason = strings.TrimSpace(payload.Message)
		}
		if reason == "" {
			reason = "IYUU 令牌校验未通过"
		}
		return false, reason
	}
	return false, "IYUU 认证响应格式无效"
}

func verifyNexusPHPPasskey(ctx context.Context, client *http.Client, baseURL, siteName, uidOrUser, passkey string) (bool, string) {
	rssURL := fmt.Sprintf("%s/torrentrss.php?rows=1&passkey=%s&uid=%s",
		strings.TrimRight(baseURL, "/"),
		url.QueryEscape(passkey),
		url.QueryEscape(uidOrUser),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rssURL, nil)
	if err != nil {
		return false, "构造站点认证请求失败"
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Sprintf("连接站点 %s 失败：%v", siteName, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxSiteAuthBodyBytes))
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("%s 返回 HTTP %d，请检查网络或代理设置", siteName, resp.StatusCode)
	}
	lower := strings.ToLower(string(bytes.TrimSpace(body)))
	if strings.Contains(lower, "invalid passkey") || strings.Contains(lower, "passkey err") || strings.Contains(lower, "unauthorized") {
		return false, fmt.Sprintf("%s Passkey 校验未通过", siteName)
	}
	if strings.Contains(lower, "<rss") || strings.Contains(lower, "<feed") || strings.Contains(lower, "<channel>") {
		return true, fmt.Sprintf("%s 用户认证成功", siteName)
	}
	return false, fmt.Sprintf("%s 未返回有效 RSS 认证数据，请检查用户ID与 Passkey", siteName)
}

func verifyMTeamAPIKey(ctx context.Context, client *http.Client, baseURL, apiKey string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/member/profile", nil)
	if err != nil {
		return false, "构造 M-Team 认证请求失败"
	}
	req.Header.Set("x-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return false, "连接 M-Team API 失败：" + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxSiteAuthBodyBytes))
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("M-Team API 返回 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		if fmt.Sprint(payload.Code) == "0" {
			return true, "M-Team 用户认证成功"
		}
		if strings.TrimSpace(payload.Message) != "" {
			return false, payload.Message
		}
	}
	return false, "M-Team API 密钥校验未通过"
}

func verifyRousiPasskey(ctx context.Context, client *http.Client, baseURL, passkey string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/v1/profile", nil)
	if err != nil {
		return false, "构造 RousiPro 认证请求失败"
	}
	req.Header.Set("Authorization", "Bearer "+passkey)
	resp, err := client.Do(req)
	if err != nil {
		return false, "连接 RousiPro 失败：" + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true, "RousiPro 用户认证成功"
	}
	return false, fmt.Sprintf("RousiPro Passkey 校验未通过（HTTP %d）", resp.StatusCode)
}

func (d Dependencies) configuredSiteURLByDomain(ctx context.Context, wantedDomain string) string {
	store := d.siteStore()
	if store == nil || wantedDomain == "" {
		return ""
	}
	sites, err := store.ListSites(ctx)
	if err != nil {
		return ""
	}
	for _, s := range sites {
		dom := siteStatisticDomain(s)
		if strings.EqualFold(dom, wantedDomain) || strings.HasSuffix(dom, "."+wantedDomain) {
			return strings.TrimSpace(s.URL)
		}
	}
	return ""
}

func (d Dependencies) verifyLocalConfiguredSiteAuth(ctx context.Context, target string) (bool, string) {
	store := d.siteStore()
	if store == nil {
		return false, "站点存储未初始化"
	}
	sites, err := store.ListSites(ctx)
	if err != nil {
		return false, "查询已配置站点失败"
	}
	wanted := strings.ToLower(strings.TrimSpace(target))
	if parsed, err := url.Parse(wanted); err == nil && parsed.Hostname() != "" {
		wanted = strings.ToLower(parsed.Hostname())
	}
	for _, s := range sites {
		dom := siteStatisticDomain(s)
		if !strings.EqualFold(s.Name, target) && !strings.EqualFold(dom, wanted) && !strings.HasSuffix(dom, "."+wanted) {
			continue
		}
		runtimeSite, rErr := store.RuntimeSiteByID(ctx, s.ID)
		if rErr != nil {
			runtimeSite = s
		}
		if d.BuildSiteAdapter != nil && d.Search != nil {
			adapter, buildErr := d.BuildSiteAdapter(runtimeSite)
			if buildErr == nil && adapter != nil {
				testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				res := d.Search.TestSite(testCtx, adapter)
				cancel()
				if res.Success {
					return true, fmt.Sprintf("已通过本地站点【%s】连通性认证", s.Name)
				}
				return false, fmt.Sprintf("站点【%s】连通性测试未通过：%s", s.Name, res.Message)
			}
		}
		for _, secretKey := range []string{"cookie", "apikey", "passkey", "token"} {
			if v, ok := runtimeSite.Config[secretKey].(string); ok && strings.TrimSpace(v) != "" {
				return true, fmt.Sprintf("已通过本地站点【%s】凭据认证", s.Name)
			}
		}
		return false, fmt.Sprintf("站点【%s】未配置有效 Cookie / Passkey / APIKey", s.Name)
	}
	return false, fmt.Sprintf("未在已添加站点中找到：%s", target)
}

// resolveUserAuthLevel 计算登录响应中的 V2 用户认证等级（1=未认证，2=已通过站点认证）。
func (d Dependencies) resolveUserAuthLevel(ctx context.Context) int {
	if store := d.siteAuthSettingStore(); store != nil {
		var status persistedSiteAuthStatus
		if found, err := store.GetSetting(ctx, userSiteAuthStatusSettingKey, &status); err == nil && found && status.Authenticated {
			return 2
		}
	}

	if d.isEnvSiteAuthConfigured() {
		return 2
	}

	auxEnabled := d.Config.AuxiliaryAuthEnable
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["AUXILIARY_AUTH_ENABLE"]; ok {
			switch v := raw.(type) {
			case bool:
				auxEnabled = v
			case string:
				auxEnabled = strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
			}
		}
	}
	if auxEnabled {
		if store := d.siteStore(); store != nil {
			if sites, err := store.ListSites(ctx); err == nil {
				for _, s := range sites {
					if s.Enabled {
						return 2
					}
				}
			}
		}
	}
	return 1
}

func (d Dependencies) isEnvSiteAuthConfigured() bool {
	authSite := strings.TrimSpace(d.Config.AuthSite)
	var snap map[string]any
	if d.EnvironmentSettings != nil {
		snap = d.EnvironmentSettings.Snapshot()
		if raw, ok := snap["AUTH_SITE"].(string); ok && strings.TrimSpace(raw) != "" {
			authSite = strings.TrimSpace(raw)
		}
	}
	if authSite == "" {
		return false
	}
	lookupEnv := func(key string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		if snap != nil {
			if raw, exists := snap[key]; exists && raw != nil {
				if s := strings.TrimSpace(fmt.Sprint(raw)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	_, defs := builtinAuthSiteCatalog()
	for _, part := range strings.Split(authSite, ",") {
		siteKey := strings.ToLower(strings.TrimSpace(part))
		if siteKey == "" {
			continue
		}
		def, ok := defs[siteKey]
		if !ok {
			continue
		}
		allPresent := true
		for paramKey := range def.Params {
			envKey := strings.ToUpper(siteKey) + "_" + strings.ToUpper(paramKey)
			if lookupEnv(envKey) == "" {
				allPresent = false
				break
			}
		}
		if allPresent {
			return true
		}
	}
	return false
}

// supportingSites 对应 V2 `GET /api/v1/site/supporting`（前端「关于 → 支持的站点」展示）。
func (d Dependencies) supportingSites(w http.ResponseWriter, r *http.Request) {
	result := map[string]any{
		"m-team.cc":        map[string]any{"name": "馒头 (M-Team)", "url": "https://kp.m-team.cc/", "public": false},
		"hddolby.com":      map[string]any{"name": "HD杜比 (HDDolby)", "url": "https://www.hddolby.com/", "public": false},
		"haidan.video":     map[string]any{"name": "海胆之家 (HaiDan)", "url": "https://www.haidan.video/", "public": false},
		"rousi.zip":        map[string]any{"name": "RousiPro", "url": "https://rousi.zip/", "public": false},
		"sunnypt.top":      map[string]any{"name": "SunnyPT", "url": "https://sunnypt.top/", "public": false},
		"yemapt.org":       map[string]any{"name": "YemaPT", "url": "https://www.yemapt.org/", "public": false},
		"torrentleech.org": map[string]any{"name": "TorrentLeech", "url": "https://www.torrentleech.org/", "public": false},
		"totheglory.im":    map[string]any{"name": "TTG (ToTheGlory)", "url": "https://totheglory.im/", "public": false},
		"hhanclub.top":     map[string]any{"name": "憨憨 (HHClub)", "url": "https://hhanclub.top/", "public": false},
		"audiences.me":     map[string]any{"name": "观众 (Audiences)", "url": "https://audiences.me/", "public": false},
		"zmpt.cc":          map[string]any{"name": "织梦 (ZMPT)", "url": "https://zmpt.cc/", "public": false},
		"0ff.cc":           map[string]any{"name": "自由农场 (FreeFarm)", "url": "https://pt.0ff.cc/", "public": false},
		"hdfans.org":       map[string]any{"name": "红豆饭 (HDFans)", "url": "https://hdfans.org/", "public": false},
		"wintersakura.net": map[string]any{"name": "冬樱 (WinterSakura)", "url": "https://wintersakura.net/", "public": false},
		"leaves.red":       map[string]any{"name": "红叶 (Leaves)", "url": "https://leaves.red/", "public": false},
		"1ptba.com":        map[string]any{"name": "1PTBA", "url": "https://1ptba.com/", "public": false},
		"icc2022.com":      map[string]any{"name": "ICC2022", "url": "https://www.icc2022.com/", "public": false},
		"pterclub.com":     map[string]any{"name": "猫站 (PTerClub)", "url": "https://pterclub.com/", "public": false},
		"ourbits.club":     map[string]any{"name": "我堡 (OurBits)", "url": "https://ourbits.club/", "public": false},
		"springsunday.net": map[string]any{"name": "春天 (SpringSunday)", "url": "https://springsunday.net/", "public": false},
		"hdsky.me":         map[string]any{"name": "天空 (HDSky)", "url": "https://hdsky.me/", "public": false},
		"chdbits.co":       map[string]any{"name": "彩虹岛 (CHDBits)", "url": "https://ptchdbits.co/", "public": false},
		"keepfrds.com":     map[string]any{"name": "朋友 (FRDS)", "url": "https://pt.keepfrds.com/", "public": false},
		"hdhome.org":       map[string]any{"name": "家园 (HDHome)", "url": "https://hdhome.org/", "public": false},
		"btschool.club":    map[string]any{"name": "学校 (BTSCHOOL)", "url": "https://pt.btschool.club/", "public": false},
		"hdarea.club":      map[string]any{"name": "好大 (HDArea)", "url": "https://hdarea.club/", "public": false},
		"hdtime.org":       map[string]any{"name": "时间 (HDTime)", "url": "https://hdtime.org/", "public": false},
		"pttime.org":       map[string]any{"name": "PT时间 (PTTime)", "url": "https://www.pttime.org/", "public": false},
		"soulvoice.club":   map[string]any{"name": "聆音 (SoulVoice)", "url": "https://pt.soulvoice.club/", "public": false},
	}

	if store := d.siteStore(); store != nil {
		if sites, err := store.ListSites(r.Context()); err == nil {
			for _, site := range sites {
				dom := siteStatisticDomain(site)
				if dom == "" {
					continue
				}
				if _, exists := result[dom]; !exists {
					u := strings.TrimSpace(site.URL)
					if u == "" {
						u = "https://" + dom + "/"
					}
					result[dom] = map[string]any{
						"name":   site.Name,
						"url":    u,
						"public": configInt(site.Config, "public", 0) != 0,
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, result)
}
