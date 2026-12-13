package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
)

type SiteStore interface {
	ListSites(context.Context) ([]database.Site, error)
	SiteByID(context.Context, int) (database.Site, error)
	RuntimeSiteByID(context.Context, int) (database.Site, error)
	UpsertSite(context.Context, database.Site) (int, error)
	UpdateSite(context.Context, database.Site) error
	DeleteSite(context.Context, int) (bool, error)
}

type siteRequest struct {
	ID            siteOptionalInt  `json:"id"`
	Name          string           `json:"name"`
	Domain        string           `json:"domain"`
	URL           string           `json:"url"`
	Adapter       string           `json:"adapter"`
	Parser        string           `json:"parser"`
	Pri           siteOptionalInt  `json:"pri"`
	RSS           *string          `json:"rss"`
	RSSInterval   siteOptionalInt  `json:"rss_interval"`
	Cookie        *string          `json:"cookie"`
	UA            *string          `json:"ua"`
	APIKey        *string          `json:"apikey"`
	Token         *string          `json:"token"`
	Proxy         siteFlag         `json:"proxy"`
	Filter        *string          `json:"filter"`
	Render        siteFlag         `json:"render"`
	Public        siteFlag         `json:"public"`
	Note          any              `json:"note"`
	Timeout       siteOptionalInt  `json:"timeout"`
	LimitInterval siteOptionalInt  `json:"limit_interval"`
	LimitCount    siteOptionalInt  `json:"limit_count"`
	LimitSeconds  siteOptionalInt  `json:"limit_seconds"`
	IsActive      siteOptionalBool `json:"is_active"`
	Enabled       siteOptionalBool `json:"enabled"`
	Downloader    *string          `json:"downloader"`
	Config        map[string]any   `json:"config"`
}

func (d Dependencies) siteStore() SiteStore {
	if d.Sites != nil {
		return d.Sites
	}
	// 避免把类型化 nil 指针（*database.Store）装进接口后逃过 `store == nil` 检查。
	if d.Store == nil {
		return nil
	}
	return d.Store
}

func listSitesWithSecrets(ctx context.Context, store SiteStore) ([]database.Site, error) {
	if runtimeLister, ok := store.(interface {
		ListRuntimeSites(context.Context) ([]database.Site, error)
	}); ok {
		return runtimeLister.ListRuntimeSites(ctx)
	}
	return store.ListSites(ctx)
}

func (d Dependencies) listSites(w http.ResponseWriter, r *http.Request) {
	store := d.siteStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "站点存储未初始化")
		return
	}
	sites, err := listSitesWithSecrets(r.Context(), store)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询站点失败")
		return
	}
	result := make([]map[string]any, 0, len(sites))
	for _, site := range sites {
		result = append(result, d.readableSiteView(r, site))
	}
	writeJSON(w, http.StatusOK, result)
}

func (d Dependencies) getSite(w http.ResponseWriter, r *http.Request) {
	store := d.siteStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "站点存储未初始化")
		return
	}
	id, err := parseSiteID(chi.URLParam(r, "siteid"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	site, err := store.RuntimeSiteByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "站点不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询站点失败")
		return
	}
	writeJSON(w, http.StatusOK, d.readableSiteView(r, site))
}

func (d Dependencies) createSite(w http.ResponseWriter, r *http.Request) {
	input, err := decodeSiteRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(input.URL) == "" {
		// 对齐 V2 app/api/endpoints/site.py:60-61：站点地址为空时返回 200 + success:false。
		writeUnsupportedSite(w, "站点地址不能为空")
		return
	}
	site, err := input.toSite(true, database.Site{}, d.siteCatalog())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := d.validateSite(site); err != nil {
		writeError(w, http.StatusBadRequest, "站点适配器配置无效")
		return
	}
	store := d.siteStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "站点存储未初始化")
		return
	}
	id, err := store.UpsertSite(r.Context(), site)
	if err != nil {
		if errors.Is(err, database.ErrSiteConflict) {
			if reloadErr := d.reloadSites(r.Context()); reloadErr != nil {
				writeSiteReloadFailure(w, 0)
				return
			}
			writeUnsupportedSite(w, "站点已存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "保存站点失败")
		return
	}
	if err := d.reloadSites(r.Context()); err != nil {
		writeSiteReloadFailure(w, id)
		return
	}
	if d.SiteIcons != nil {
		if refresher, ok := d.SiteIcons.(interface {
			InvalidateSiteIconMiss(domain string)
		}); ok {
			refresher.InvalidateSiteIconMiss(site.Domain)
		}
		if discoverer, ok := d.SiteIcons.(siteIconDiscoverer); ok {
			siteCopy := site
			siteCopy.ID = id
			go func(ctx context.Context) {
				discoverer.DiscoverAndCacheSiteIcon(ctx, siteCopy)
			}(context.WithoutCancel(r.Context()))
		}
	}
	if d.Scheduler != nil {
		if _, err := d.Scheduler.RunScheduler(r.Context(), "site_userdata"); err != nil && d.Logger != nil {
			d.Logger.Warn("新增站点后触发站点数据刷新失败", "site_id", id, "error", err)
		}
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("site.updated", claims.Username, map[string]any{"site_id": id, "name": site.Name, "domain": site.Domain, "action": "created"})
	}
	writeSuccess(w, map[string]any{"id": id})
}

func (d Dependencies) updateSite(w http.ResponseWriter, r *http.Request) {
	input, err := decodeSiteRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id := input.ID.Value
	routeID := strings.TrimSpace(chi.URLParam(r, "siteid"))
	if routeID != "" {
		parsedRouteID, routeErr := parseSiteID(routeID)
		if routeErr != nil {
			writeError(w, http.StatusBadRequest, "站点 ID 无效")
			return
		}
		if id > 0 && id != parsedRouteID {
			writeError(w, http.StatusBadRequest, "请求体站点 ID 与路径不一致")
			return
		}
		id = parsedRouteID
	}
	if id <= 0 {
		id, err = parseSiteID(routeID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "站点 ID 无效")
			return
		}
	}
	store := d.siteStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "站点存储未初始化")
		return
	}
	current, err := store.RuntimeSiteByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		// 对齐 V2 app/api/endpoints/site.py:99-101：更新不存在的站点时返回 200 + success:false。
		writeUnsupportedSite(w, "站点不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询站点失败")
		return
	}
	site, err := input.toSite(false, current, d.siteCatalog())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := d.validateSite(site); err != nil {
		writeError(w, http.StatusBadRequest, "站点适配器配置无效")
		return
	}
	if err := store.UpdateSite(r.Context(), site); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeUnsupportedSite(w, "站点不存在")
			return
		}
		if errors.Is(err, database.ErrSiteConflict) {
			writeUnsupportedSite(w, "站点名称或域名已存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "更新站点失败")
		return
	}
	if err := d.reloadSites(r.Context()); err != nil {
		writeSiteReloadFailure(w, id)
		return
	}
	if d.SiteIcons != nil {
		if refresher, ok := d.SiteIcons.(interface {
			InvalidateSiteIconMiss(domain string)
		}); ok {
			refresher.InvalidateSiteIconMiss(site.Domain)
		}
		if discoverer, ok := d.SiteIcons.(siteIconDiscoverer); ok {
			siteCopy := site
			siteCopy.ID = id
			go func(ctx context.Context) {
				discoverer.DiscoverAndCacheSiteIcon(ctx, siteCopy)
			}(context.WithoutCancel(r.Context()))
		}
	}
	if d.Scheduler != nil {
		if _, err := d.Scheduler.RunScheduler(r.Context(), "site_userdata"); err != nil && d.Logger != nil {
			d.Logger.Warn("更新站点后触发站点数据刷新失败", "site_id", id, "error", err)
		}
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("site.updated", claims.Username, map[string]any{"site_id": id, "name": site.Name, "domain": site.Domain, "action": "updated"})
	}
	writeSuccess(w, nil)
}

func (d Dependencies) deleteSite(w http.ResponseWriter, r *http.Request) {
	id, err := parseSiteID(chi.URLParam(r, "siteid"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	store := d.siteStore()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "站点存储未初始化")
		return
	}
	deleted, err := store.DeleteSite(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "删除站点失败")
		return
	}
	if err := d.reloadSites(r.Context()); err != nil {
		writeSiteReloadFailure(w, id)
		return
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("site.deleted", claims.Username, map[string]any{"site_id": id, "deleted": deleted})
	}
	// 对齐 V2 app/api/endpoints/site.py:571-574：删除站点为幂等操作，不存在时同样返回 200 + success:true。
	writeSuccess(w, nil)
}

func decodeSiteRequest(r *http.Request) (siteRequest, error) {
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	var input siteRequest
	if err := decoder.Decode(&input); err != nil {
		return siteRequest{}, errors.New("站点请求体必须是有效 JSON")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return siteRequest{}, errors.New("站点请求体包含多余内容")
	}
	return input, nil
}

func (d Dependencies) siteCatalog() sitesvc.Catalog {
	if d.SiteService != nil && d.SiteService.Catalog() != nil {
		return d.SiteService.Catalog()
	}
	if loaded, err := defs.Load("", nil); err == nil {
		return loaded
	}
	return nil
}

func (input siteRequest) toSite(create bool, current database.Site, cat sitesvc.Catalog) (database.Site, error) {
	site := current
	if !create && input.ID.Value > 0 {
		site.ID = input.ID.Value
	}
	if input.Name != "" {
		site.Name = strings.TrimSpace(input.Name)
	}
	if input.URL != "" {
		site.URL = strings.TrimSpace(input.URL)
	}
	targetURL := input.URL
	if strings.TrimSpace(targetURL) == "" {
		targetURL = site.URL
	}
	var matchedDef sitesvc.Definition
	hasDef := false
	if cat != nil {
		if strings.TrimSpace(targetURL) != "" {
			matchedDef, hasDef = cat.ByDomain(targetURL)
		}
		if !hasDef && strings.TrimSpace(input.Domain) != "" {
			matchedDef, hasDef = cat.ByDomain(input.Domain)
		}
		if !hasDef && site.ID > 0 {
			matchedDef, hasDef = cat.ByID(site.ID)
		}
	}
	if create && hasDef && matchedDef.ID > 0 {
		// 按计划第四节：数据库 sites 表的站点编号直接等于内置目录编号（如 M-Team = 23）。
		site.ID = matchedDef.ID
		if site.Name == "" {
			site.Name = matchedDef.DisplayName()
		}
	}
	adapter := strings.TrimSpace(input.Adapter)
	if adapter == "" {
		adapter = strings.TrimSpace(input.Parser)
	}
	if adapter == "" {
		adapter = configString(input.Config, "adapter")
	}
	if adapter == "" && (create || strings.TrimSpace(site.Adapter) == "") {
		if hasDef && strings.TrimSpace(matchedDef.Schema) != "" {
			adapter = matchedDef.Schema
		} else if normalizedSiteDomain(targetURL) != "" {
			adapter = "NexusPHP"
		}
	} else if !create && hasDef && strings.TrimSpace(matchedDef.Schema) != "" &&
		!strings.EqualFold(matchedDef.Schema, "nexusphp") &&
		(adapter == "" || strings.EqualFold(adapter, "nexusphp")) &&
		strings.EqualFold(strings.TrimSpace(site.Adapter), "nexusphp") {
		adapter = matchedDef.Schema
	}
	if adapter != "" {
		site.Adapter = adapter
	}
	if input.IsActive.Set {
		site.Enabled = input.IsActive.Value
	} else if input.Enabled.Set {
		site.Enabled = input.Enabled.Value
	} else if create {
		site.Enabled = true
	}
	if input.Config != nil {
		site.Config = make(map[string]any, len(input.Config))
		for key, value := range input.Config {
			site.Config[key] = value
		}
		for key, value := range current.Config {
			if sensitiveSiteInputKey(key) {
				if _, supplied := site.Config[key]; !supplied {
					site.Config[key] = value
				}
			}
		}
	} else if site.Config == nil {
		site.Config = make(map[string]any)
	}
	applySiteConfigFields(site.Config, input)
	if create {
		if _, hasInterval := configValue(site.Config, "rss_interval"); !hasInterval {
			site.Config["rss_interval"] = 30
		}
	}
	if site.Name == "" {
		site.Name = inferSiteName(site.URL)
	}
	site.Domain = normalizedSiteDomain(site.URL)
	if site.Domain == "" {
		return database.Site{}, errors.New("站点地址必须是有效的 HTTP 或 HTTPS URL")
	}
	if site.Name == "" || site.URL == "" || site.Adapter == "" {
		return database.Site{}, errors.New("站点名称、地址和适配器不能为空")
	}
	return site, nil
}

func siteView(site database.Site) map[string]any {
	domain := site.Domain
	if domain == "" {
		domain = normalizedSiteDomain(site.URL)
	}
	publicConfig := make(map[string]any, len(site.Config))
	for key, value := range site.Config {
		if sensitiveSiteInputKey(key) {
			continue
		}
		publicConfig[key] = value
	}
	ua, _ := configValue(site.Config, "ua")
	if uaStr, ok := ua.(string); !ok || strings.TrimSpace(uaStr) == "" {
		if legacyUA := configString(site.Config, "user_agent"); legacyUA != "" {
			ua = legacyUA
		}
	}
	apiKey := configOrNil(site.Config, "apikey")
	if apiKeyStr, ok := apiKey.(string); !ok || strings.TrimSpace(apiKeyStr) == "" {
		if legacyAPIKey := configString(site.Config, "api_key"); legacyAPIKey != "" {
			apiKey = legacyAPIKey
		}
	}
	pri := configInt(site.Config, "pri", 1)
	if pri <= 0 {
		pri = 1
	}
	rssInterval := configInt(site.Config, "rss_interval", 30)
	if rssInterval < 1 {
		rssInterval = 1
	}
	return map[string]any{
		"id": site.ID, "name": site.Name, "url": site.URL, "domain": domain,
		"adapter": site.Adapter, "parser": site.Adapter, "enabled": site.Enabled, "is_active": site.Enabled,
		"pri": pri, "rss": configOrNil(site.Config, "rss"), "rss_interval": rssInterval,
		"cookie": configOrNil(site.Config, "cookie"), "ua": ua,
		"apikey": apiKey, "token": configOrNil(site.Config, "token"),
		"proxy": configInt(site.Config, "proxy", 0), "filter": configOrNil(site.Config, "filter"),
		"render": configInt(site.Config, "render", 0), "public": configInt(site.Config, "public", 0),
		"note": configOrNil(site.Config, "note"), "timeout": configInt(site.Config, "timeout", 15),
		"limit_interval": configInt(site.Config, "limit_interval", 0),
		"limit_count":    configInt(site.Config, "limit_count", 0),
		"limit_seconds":  configInt(site.Config, "limit_seconds", 0),
		"downloader":     configOrNil(site.Config, "downloader"), "config": publicConfig,
	}
}

// sanitizedSiteView 对齐 V3 3bdf09dc6：非超级管理员通过 /site/rss 或 /site/domain 读取站点时，
// 剔除 cookie/apikey/token/rss 等认证凭据字段，保留站点选择和前端展示所需的非敏感字段。
func sanitizedSiteView(site database.Site) map[string]any {
	view := siteView(site)
	delete(view, "cookie")
	delete(view, "apikey")
	delete(view, "token")
	delete(view, "rss")
	if cfg, ok := view["config"].(map[string]any); ok {
		cleaned := make(map[string]any, len(cfg))
		for k, v := range cfg {
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "rss", "cookie", "apikey", "api_key", "token", "passkey", "password", "authkey":
				continue
			}
			cleaned[k] = v
		}
		view["config"] = cleaned
	}
	return view
}

func (d Dependencies) readableSiteView(r *http.Request, site database.Site) map[string]any {
	var view map[string]any
	if d.isRequestSuperuser(r) {
		view = siteView(site)
	} else {
		view = sanitizedSiteView(site)
	}
	if d.SiteService != nil {
		st := d.SiteService.SiteState(site.ID)
		view["status"] = string(st.Status)
		view["status_label"] = st.Status.Label()
		if st.Reason != "" {
			view["status_message"] = st.Reason
		}
		if !st.PausedUntil.IsZero() {
			view["paused_until"] = st.PausedUntil.Format("2006-01-02 15:04:05")
		}
	}
	return view
}

func applySiteConfigFields(config map[string]any, input siteRequest) {
	if input.Pri.Set {
		config["pri"] = input.Pri.Value
	}
	applySiteString(config, "rss", input.RSS)
	if input.RSSInterval.Set {
		interval := input.RSSInterval.Value
		if interval < 1 {
			interval = 1
		}
		config["rss_interval"] = interval
	}
	applySiteString(config, "ua", input.UA)
	if input.UA != nil {
		if *input.UA == "" {
			deleteSiteConfigKey(config, "user_agent")
		} else if _, hasLegacy := configValue(config, "user_agent"); hasLegacy {
			applySiteString(config, "user_agent", input.UA)
		}
	}
	applySiteString(config, "cookie", input.Cookie)
	applySiteString(config, "apikey", input.APIKey)
	applySiteString(config, "token", input.Token)
	if input.Proxy.Set {
		config["proxy"] = input.Proxy.Value
	}
	applySiteString(config, "filter", input.Filter)
	if input.Render.Set {
		config["render"] = input.Render.Value
	}
	if input.Public.Set {
		config["public"] = input.Public.Value
	}
	if input.Note != nil {
		config["note"] = input.Note
	}
	if input.Timeout.Set {
		config["timeout"] = input.Timeout.Value
	}
	if input.LimitInterval.Set {
		config["limit_interval"] = input.LimitInterval.Value
	}
	if input.LimitCount.Set {
		config["limit_count"] = input.LimitCount.Value
	}
	if input.LimitSeconds.Set {
		config["limit_seconds"] = input.LimitSeconds.Value
	}
	applySiteString(config, "downloader", input.Downloader)
}

func applySiteString(config map[string]any, key string, value *string) {
	if value == nil {
		return
	}
	deleteSiteConfigKey(config, key)
	if *value != "" {
		config[key] = *value
	}
}

func deleteSiteConfigKey(config map[string]any, key string) {
	for existing := range config {
		if strings.EqualFold(strings.TrimSpace(existing), key) {
			delete(config, existing)
		}
	}
}

func parseSiteID(value string) (int, error) {
	id, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || id <= 0 {
		return 0, errors.New("invalid site ID")
	}
	return id, nil
}

func (d Dependencies) validateSite(site database.Site) error {
	if d.SiteValidator == nil {
		return nil
	}
	if err := d.SiteValidator(site); err != nil {
		if isMissingSiteCredentialError(err) {
			return nil
		}
		return err
	}
	return nil
}

// isMissingSiteCredentialError 允许先保存尚未填写 Cookie/APIKey 的站点（以便后续通过 CookieCloud 或账号密码登录补全凭据），
// 同时保留 URL、SSRF、协议格式及凭据格式等全部安全校验。
func isMissingSiteCredentialError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, token := range []string{
		"未配置 Cookie",
		"未配置 API Key",
		"未配置 API AuthKey",
		"未配置 Passkey",
		"未配置 apikey",
		"未配置 Token",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func (d Dependencies) reloadSites(ctx context.Context) error {
	if d.ReloadSites == nil {
		return nil
	}
	return d.ReloadSites(ctx)
}

func writeSiteReloadFailure(w http.ResponseWriter, id int) {
	writeJSON(w, http.StatusServiceUnavailable, Response{
		Success: false,
		Message: "站点已持久化，但运行态重载失败，请稍后重试",
		Data:    map[string]any{"id": id, "reload": false},
	})
}
