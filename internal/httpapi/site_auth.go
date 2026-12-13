package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
)

const (
	userSiteAuthParamsSettingKey = "UserSiteAuthParams"
	userSiteAuthStatusSettingKey = "UserSiteAuthStatus"
	defaultIYUUAuthAPIURL        = "https://api.iyuu.cn/index.php?s=App.User.Login"
	maxSiteAuthBodyBytes         = 512 << 10
)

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
	siteID  int
	baseURL string
	domain  string
	userKey string
	kind    string // "iyuu" | "nexusphp" | "mteam" | "rousi" | "local"
}

func builtinAuthSiteCatalog() (order []string, catalog map[string]authSiteDef) {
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
				siteID:  73,
				baseURL: "https://hhanclub.net",
				domain:  "hhanclub.net",
				userKey: "username",
				kind:    "nexusphp",
			},
		},
		{
			key: "audiences",
			def: authSiteDef{
				Name:    "观众 (Audiences)",
				Params:  nexusParams("uid", "用户ID"),
				siteID:  62,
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
				siteID:  52,
				baseURL: "https://www.uhddolby.com",
				domain:  "uhddolby.com",
				userKey: "id",
				kind:    "nexusphp",
			},
		},
		{
			key: "zmpt",
			def: authSiteDef{
				Name:    "织梦 (ZMPT)",
				Params:  nexusParams("uid", "用户ID"),
				siteID:  75,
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
				siteID:  66,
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
				siteID:  56,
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
				siteID:  70,
				baseURL: "https://wintersakura.net",
				domain:  "wintersakura.net",
				userKey: "uid",
				kind:    "nexusphp",
			},
		},
		{
			key: "1ptba",
			def: authSiteDef{
				Name:    "1PTBA",
				Params:  nexusParams("uid", "用户ID"),
				siteID:  51,
				baseURL: "https://1ptba.com",
				domain:  "1ptba.com",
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
				siteID:  23,
				baseURL: "https://kp.m-team.cc",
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
				siteID:  86,
				baseURL: "https://rousi.pro",
				domain:  "rousi.pro",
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
	catalog = make(map[string]authSiteDef, len(list))
	for _, item := range list {
		order = append(order, item.key)
		catalog[item.key] = item.def
	}
	return order, catalog
}

// listSiteAuth 对应 V2 `GET /api/v1/site/auth`：返回前端 UserAuthDialog / 设置向导使用的可认证站点字典。
func (d Dependencies) listSiteAuth(w http.ResponseWriter, _ *http.Request) {
	order, catalog := builtinAuthSiteCatalog()
	out := make(map[string]any, len(order))
	for _, key := range order {
		def := catalog[key]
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

	_, catalog := builtinAuthSiteCatalog()
	def, exists := catalog[req.Site]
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
	switch def.kind {
	case "iyuu":
		sign := readAuthParam(params, siteKey, "sign", "token")
		if sign == "" {
			return false, "请输入 IYUU 令牌"
		}
		return d.verifyIYUUToken(ctx, sign)

	case "nexusphp":
		userVal := readAuthParam(params, siteKey, def.userKey, "uid", "username", "id")
		passkey := readAuthParam(params, siteKey, "passkey")
		if userVal == "" || passkey == "" {
			return false, fmt.Sprintf("请完整填写 %s 的认证参数", def.Name)
		}
		if d.SiteService == nil {
			return false, "站点服务未初始化"
		}
		siteURL := d.configuredSiteURLByDomain(ctx, def.domain)
		if siteURL == "" {
			siteURL = def.baseURL
		}
		res, err := d.SiteService.VerifyCredential(ctx, def.siteID, sitesvc.Credentials{
			UID:      userVal,
			Username: userVal,
			Passkey:  passkey,
			SiteURL:  siteURL,
		})
		if err != nil || !res.Success {
			msg := res.Message
			if msg == "" && err != nil {
				msg = err.Error()
			}
			return false, fmt.Sprintf("%s 认证未通过：%s", def.Name, msg)
		}
		return true, fmt.Sprintf("%s 用户认证成功", def.Name)

	case "mteam":
		apiKey := readAuthParam(params, siteKey, "apikey", "key", "token")
		if apiKey == "" {
			return false, "请输入 M-Team API 密钥"
		}
		if d.SiteService == nil {
			return false, "站点服务未初始化"
		}
		res, err := d.SiteService.VerifyCredential(ctx, def.siteID, sitesvc.Credentials{
			APIKey:  apiKey,
			SiteURL: def.baseURL,
		})
		if err != nil || !res.Success {
			msg := res.Message
			if msg == "" && err != nil {
				msg = err.Error()
			}
			return false, "M-Team API 密钥校验未通过：" + msg
		}
		return true, "M-Team 用户认证成功"

	case "rousi":
		passkey := readAuthParam(params, siteKey, "passkey", "apikey", "token")
		if passkey == "" {
			return false, "请输入 RousiPro Passkey"
		}
		if d.SiteService == nil {
			return false, "站点服务未初始化"
		}
		res, err := d.SiteService.VerifyCredential(ctx, def.siteID, sitesvc.Credentials{
			Passkey: passkey,
			APIKey:  passkey,
			SiteURL: def.baseURL,
		})
		if err != nil || !res.Success {
			msg := res.Message
			if msg == "" && err != nil {
				msg = err.Error()
			}
			return false, "RousiPro Passkey 校验未通过：" + msg
		}
		return true, "RousiPro 用户认证成功"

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

// verifyIYUUToken 校验第三方 IYUU 令牌（不属于 PT 站点，按计划 9.2 保留）。
func (d Dependencies) verifyIYUUToken(ctx context.Context, token string) (bool, string) {
	endpoint := strings.TrimSpace(d.IYUUAuthAPIURL)
	if endpoint == "" {
		endpoint = defaultIYUUAuthAPIURL
	}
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
	client := d.IYUUHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	resp, err := client.Do(req)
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
		if d.SiteService != nil {
			testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			res, _ := d.SiteService.Test(testCtx, s.ID)
			cancel()
			if res.Success {
				return true, fmt.Sprintf("已通过本地站点【%s】连通性认证", s.Name)
			}
			return false, fmt.Sprintf("站点【%s】连通性测试未通过：%s", s.Name, res.Message)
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

	if d.isAuxiliaryAuthEnabled() {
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
	_, catalog := builtinAuthSiteCatalog()
	for _, part := range strings.Split(authSite, ",") {
		siteKey := strings.ToLower(strings.TrimSpace(part))
		if siteKey == "" {
			continue
		}
		def, ok := catalog[siteKey]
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

// supportingSites 对应 V2 `GET /api/v1/site/supporting`：动态从站点定义目录输出全部可添加站点（含外部覆盖目录）。
func (d Dependencies) supportingSites(w http.ResponseWriter, r *http.Request) {
	result := make(map[string]any)
	var cat sitesvc.Catalog
	if d.SiteService != nil {
		cat = d.SiteService.Catalog()
	}
	if cat == nil {
		if loaded, err := defs.Load("", nil); err == nil {
			cat = loaded
		}
	}
	if cat != nil {
		for _, def := range cat.Available() {
			dom := defs.NormalizeHost(def.PrimaryURL())
			if dom == "" {
				continue
			}
			dom = strings.TrimPrefix(dom, "www.")
			displayName := def.Name
			if def.ChineseName != "" && def.ChineseName != def.Name {
				displayName = fmt.Sprintf("%s (%s)", def.ChineseName, def.Name)
			}
			if _, exists := result[dom]; !exists {
				result[dom] = map[string]any{
					"id":     def.ID,
					"name":   displayName,
					"url":    def.PrimaryURL(),
					"public": def.Public,
					"schema": def.Schema,
				}
			}
		}
	}

	if store := d.siteStore(); store != nil {
		if sites, err := store.ListSites(r.Context()); err == nil {
			for _, s := range sites {
				dom := siteStatisticDomain(s)
				if dom == "" {
					continue
				}
				if _, exists := result[dom]; !exists {
					u := strings.TrimSpace(s.URL)
					if u == "" {
						u = "https://" + dom + "/"
					}
					result[dom] = map[string]any{
						"id":     s.ID,
						"name":   s.Name,
						"url":    u,
						"public": configInt(s.Config, "public", 0) != 0,
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, result)
}
