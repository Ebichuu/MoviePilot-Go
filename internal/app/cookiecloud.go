package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// cookieCloudSyncer 把 V2 CookieCloud 同步接到 Go 站点存储与统一站点服务。
type cookieCloudSyncer struct {
	helper      *cookiecloud.Helper
	store       *database.Store
	blacklist   []string
	envSettings *config.EnvironmentSettings
	siteSvc     *siteservice.DefaultService
	reloadSites func(context.Context) error
}

func (s *cookieCloudSyncer) SetEnvSettings(env *config.EnvironmentSettings) {
	if s != nil {
		s.envSettings = env
	}
}

func newCookieCloudSyncer(
	cfg config.Config,
	store *database.Store,
	cloudClient *http.Client,
	siteSvc *siteservice.DefaultService,
	reloadSites func(context.Context) error,
) *cookieCloudSyncer {
	if store == nil ||
		strings.TrimSpace(cfg.CookieCloudKey) == "" ||
		strings.TrimSpace(cfg.CookieCloudPassword) == "" {
		return nil
	}
	helper := cookiecloud.NewHelper(cookiecloud.Config{
		Server:      cfg.CookieCloudHost,
		Key:         cfg.CookieCloudKey,
		Password:    cfg.CookieCloudPassword,
		EnableLocal: cfg.CookieCloudEnableLocal,
		LocalDir:    cfg.CookieCloudCookiePath,
	}, cloudClient)
	return &cookieCloudSyncer{
		helper:      helper,
		store:       store,
		blacklist:   cfg.CookieCloudBlacklist,
		siteSvc:     siteSvc,
		reloadSites: reloadSites,
	}
}

// SyncCookieCloud 复刻 V2 `SiteChain.remote_sync`，返回 V2 结果消息。
func (s *cookieCloudSyncer) SyncCookieCloud(ctx context.Context) (string, error) {
	if s == nil || s.helper == nil || s.store == nil {
		return "", errors.New("CookieCloud 未配置")
	}
	siteStore := &cookieCloudSiteStore{store: s.store, siteSvc: s.siteSvc}
	directory := &cookieCloudSiteDirectory{store: s.store, siteSvc: s.siteSvc}
	svc, err := cookiecloud.NewSyncService(
		s.helper,
		siteStore,
		&cookieCloudConnectivityTester{siteSvc: s.siteSvc},
		directory,
		cookieCloudRSSResolver{siteSvc: s.siteSvc},
		nil,
	)
	if err != nil {
		return "", err
	}
	blacklist := s.blacklist
	if s.envSettings != nil {
		if dynamic := s.envSettings.GetStringSlice("COOKIECLOUD_BLACKLIST", nil); len(dynamic) > 0 {
			blacklist = append(append([]string(nil), blacklist...), dynamic...)
		}
	}
	result, syncErr := svc.Sync(ctx, cookiecloud.SyncOptions{Blacklist: blacklist})
	reloadErr := siteStore.reloadIfChanged(ctx, s.reloadSites)
	if syncErr != nil || reloadErr != nil {
		return "", errors.Join(syncErr, reloadErr)
	}
	return result.Message, nil
}

type cookieCloudSiteDirectory struct {
	store   *database.Store
	siteSvc *siteservice.DefaultService
}

func (d *cookieCloudSiteDirectory) catalog() sitesvc.Catalog {
	if d != nil && d.siteSvc != nil && d.siteSvc.Catalog() != nil {
		return d.siteSvc.Catalog()
	}
	if loaded, err := defs.Load("", nil); err == nil {
		return loaded
	}
	return nil
}

func (d *cookieCloudSiteDirectory) SiteCategories(
	ctx context.Context,
	domain string,
) ([]map[string]any, bool, error) {
	cat := d.catalog()
	if cat == nil {
		return nil, false, errors.New("站点目录未初始化")
	}
	def, ok := cat.ByDomain(domain)
	if !ok {
		return nil, false, nil
	}
	flat := def.FlatCategories()
	out := make([]map[string]any, 0, len(flat))
	for _, opt := range flat {
		out = append(out, map[string]any{
			"id":   opt.ID,
			"cat":  opt.Name,
			"desc": opt.Name,
		})
	}
	return out, true, nil
}

func (d *cookieCloudSiteDirectory) IndexerByDomain(
	ctx context.Context,
	domain string,
) (cookiecloud.Indexer, bool, error) {
	cat := d.catalog()
	if cat != nil {
		if def, ok := cat.ByDomain(domain); ok {
			var extDomains []string
			for _, u := range append(append([]string(nil), def.URLs...), def.LegacyURLs...) {
				if h := defs.NormalizeHost(u); h != "" {
					extDomains = append(extDomains, h)
				}
			}
			primaryHost := defs.NormalizeHost(def.PrimaryURL())
			return cookiecloud.Indexer{
				Name:       def.DisplayName(),
				Domain:     primaryHost,
				Adapter:    def.Schema,
				ExtDomains: extDomains,
				Public:     def.Public,
				Config:     map[string]any{"site_id": def.ID},
			}, true, nil
		}
	}
	if d != nil && d.store != nil {
		if sites, err := d.store.ListSites(ctx); err == nil {
			for _, rec := range sites {
				if siteMatchesCookieDomain(rec, domain, cat) {
					return cookiecloud.Indexer{
						Name:    rec.Name,
						Domain:  rec.Domain,
						Adapter: rec.Adapter,
						Public:  configBoolValue(rec.Config, "public"),
						Config:  cloneCookieCloudConfig(rec.Config),
					}, true, nil
				}
			}
		}
	}
	return cookiecloud.Indexer{}, false, nil
}

type cookieCloudConnectivityTester struct {
	siteSvc *siteservice.DefaultService
}

func (t *cookieCloudConnectivityTester) Test(
	ctx context.Context,
	target cookiecloud.Site,
) (bool, string, error) {
	if t == nil || ctx == nil || t.siteSvc == nil {
		return false, "站点连通性测试未初始化", errors.New("站点连通性测试未初始化")
	}
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if target.ID > 0 {
		if res, err := t.siteSvc.Test(ctx, target.ID); err == nil && res.Success {
			return true, res.Message, nil
		}
	}
	tr := t.siteSvc.Transport()
	if tr == nil {
		return false, "站点出口未初始化", errors.New("站点出口未初始化")
	}
	resp := tr.Do(ctx, transport.Request{
		SiteName:        target.Name,
		BaseURL:         target.URL,
		Method:          http.MethodGet,
		Cookie:          target.Cookie,
		UserAgent:       target.UA,
		Proxy:           target.Proxy,
		Timeout:         15 * time.Second,
		SkipPauseCheck:  true,
		BypassAuthCheck: target.Public,
	})
	if resp.Status.IsFailure() {
		msg := resp.Message
		if msg == "" {
			msg = "站点连接或登录验证失败"
		}
		err := resp.Err
		if err == nil {
			err = errors.New(msg)
		}
		return false, msg, err
	}
	return true, "连接成功", nil
}

type cookieCloudRSSResolver struct {
	siteSvc *siteservice.DefaultService
}

func (r cookieCloudRSSResolver) RSSLink(ctx context.Context, target cookiecloud.Site, cookie string) (string, string) {
	if r.siteSvc == nil {
		return "", "站点服务未初始化"
	}
	if target.ID > 0 {
		if feedURL, err := r.siteSvc.DiscoverRSS(ctx, target.ID); err == nil && feedURL != "" {
			return feedURL, ""
		}
	}
	tr := r.siteSvc.Transport()
	if tr == nil || strings.TrimSpace(target.URL) == "" {
		return "", ""
	}
	base, err := url.Parse(strings.TrimSpace(target.URL))
	if err != nil {
		return "", ""
	}
	resp := tr.Do(ctx, transport.Request{
		SiteName:        target.Name,
		BaseURL:         target.URL,
		Method:          http.MethodGet,
		Cookie:          cookie,
		UserAgent:       target.UA,
		Proxy:           target.Proxy,
		Timeout:         12 * time.Second,
		SkipPauseCheck:  true,
		BypassAuthCheck: true,
	})
	if resp.Status.IsFailure() {
		return "", "读取站点 RSS 声明失败"
	}
	if len(resp.Body) == 0 {
		return "", ""
	}
	doc, parseErr := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if parseErr != nil {
		return "", ""
	}
	var feedURL string
	doc.Find("head link[rel]").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		rel := strings.ToLower(sel.AttrOr("rel", ""))
		mediaType := strings.ToLower(sel.AttrOr("type", ""))
		if !strings.Contains(rel, "alternate") || (!strings.Contains(mediaType, "rss") && !strings.Contains(mediaType, "atom") && !strings.Contains(mediaType, "xml")) {
			return true
		}
		if href := strings.TrimSpace(sel.AttrOr("href", "")); href != "" {
			if u, uerr := url.Parse(href); uerr == nil {
				feedURL = base.ResolveReference(u).String()
				return false
			}
		}
		return true
	})
	return feedURL, ""
}

type cookieCloudSiteStore struct {
	store   *database.Store
	siteSvc *siteservice.DefaultService
	mu      sync.Mutex
	dirty   bool
}

func (a *cookieCloudSiteStore) catalog() sitesvc.Catalog {
	if a != nil && a.siteSvc != nil {
		return a.siteSvc.Catalog()
	}
	return nil
}

func (a *cookieCloudSiteStore) SiteByDomain(
	ctx context.Context,
	domain string,
) (cookiecloud.Site, bool, error) {
	sites, err := a.store.ListSites(ctx)
	if err != nil {
		return cookiecloud.Site{}, false, err
	}
	cat := a.catalog()
	for _, rec := range sites {
		if !siteMatchesCookieDomain(rec, domain, cat) {
			continue
		}
		runtimeSite, err := a.store.RuntimeSiteByID(ctx, rec.ID)
		if err != nil {
			return cookiecloud.Site{}, false, err
		}
		return cookieCloudSiteFromDatabase(runtimeSite), true, nil
	}
	return cookiecloud.Site{}, false, nil
}

func (a *cookieCloudSiteStore) UpdateCookie(ctx context.Context, domain, cookie string) error {
	return a.updateConfig(ctx, domain, "cookie", cookie, true)
}

func (a *cookieCloudSiteStore) UpdateRSS(ctx context.Context, domain, rss string) error {
	return a.updateConfig(ctx, domain, "rss", rss, false)
}

func (a *cookieCloudSiteStore) AddSite(ctx context.Context, target cookiecloud.Site) error {
	if a == nil || a.store == nil || strings.TrimSpace(target.Adapter) == "" {
		return errors.New("新增站点定义不完整")
	}
	cfg := cloneCookieCloudConfig(target.Config)
	if cfg == nil {
		cfg = make(map[string]any)
	}
	cfg["cookie"] = target.Cookie
	cfg["public"] = target.Public
	if _, hasInterval := cfg["rss_interval"]; !hasInterval {
		cfg["rss_interval"] = 30
	}
	if target.RSS != "" {
		cfg["rss"] = target.RSS
	}
	siteID := target.ID
	if siteID <= 0 {
		if cat := a.catalog(); cat != nil {
			if def, ok := cat.ByDomain(target.Domain); ok {
				siteID = def.ID
			} else if def, ok := cat.ByDomain(target.URL); ok {
				siteID = def.ID
			}
		}
	}
	if iconURL, iconB64 := a.fetchIconViaTransport(ctx, target.URL, target.Cookie, target.UA, target.Proxy); iconURL != "" || iconB64 != "" {
		cfg["_site_icon"] = map[string]any{"url": iconURL, "base64": iconB64}
	}
	_, err := a.store.UpsertSite(ctx, database.Site{
		ID:      siteID,
		Name:    target.Name,
		Domain:  target.Domain,
		URL:     target.URL,
		Adapter: target.Adapter,
		Enabled: true,
		Config:  cfg,
	})
	if err != nil {
		return err
	}
	a.markDirty()
	return nil
}

func (a *cookieCloudSiteStore) updateConfig(
	ctx context.Context,
	domain string,
	key string,
	value string,
	refreshIcon bool,
) error {
	if a == nil || a.store == nil {
		return errors.New("站点存储未初始化")
	}
	sites, err := a.store.ListSites(ctx)
	if err != nil {
		return err
	}
	cat := a.catalog()
	for _, rec := range sites {
		if !siteMatchesCookieDomain(rec, domain, cat) {
			continue
		}
		runtimeSite, err := a.store.RuntimeSiteByID(ctx, rec.ID)
		if err != nil {
			return err
		}
		if runtimeSite.Config == nil {
			runtimeSite.Config = make(map[string]any)
		}
		deleteCookieCloudConfigKey(runtimeSite.Config, key)
		runtimeSite.Config[key] = value
		if err := a.store.UpdateSite(ctx, runtimeSite); err != nil {
			return err
		}
		a.markDirty()
		if refreshIcon {
			if iconURL, iconB64 := a.fetchIconViaTransport(
				ctx, runtimeSite.URL, stringConfigValue(runtimeSite.Config, "cookie"),
				stringConfigValue(runtimeSite.Config, "ua"), configBoolValue(runtimeSite.Config, "proxy"),
			); iconURL != "" || iconB64 != "" {
				_ = a.store.UpdateSiteIcon(ctx, runtimeSite.Domain, iconURL, iconB64)
			}
		}
		return nil
	}
	return nil
}

func (a *cookieCloudSiteStore) fetchIconViaTransport(ctx context.Context, baseURL, cookie, ua string, proxy bool) (string, string) {
	if a == nil || a.siteSvc == nil || a.siteSvc.Transport() == nil || strings.TrimSpace(baseURL) == "" {
		return "", ""
	}
	resp := a.siteSvc.Transport().Do(ctx, transport.Request{
		BaseURL:         baseURL,
		PathOrURL:       "/favicon.ico",
		Method:          http.MethodGet,
		Cookie:          cookie,
		UserAgent:       ua,
		Proxy:           proxy,
		Timeout:         8 * time.Second,
		MaxBodyBytes:    128 << 10,
		SkipPauseCheck:  true,
		BypassAuthCheck: true,
	})
	if resp.Status.IsFailure() || len(resp.Body) == 0 {
		return "", ""
	}
	return resp.FinalURL, base64.StdEncoding.EncodeToString(resp.Body)
}

func (a *cookieCloudSiteStore) markDirty() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.dirty = true
	a.mu.Unlock()
}

func (a *cookieCloudSiteStore) reloadIfChanged(ctx context.Context, reload func(context.Context) error) error {
	if a == nil || reload == nil {
		return nil
	}
	a.mu.Lock()
	dirty := a.dirty
	a.mu.Unlock()
	if !dirty {
		return nil
	}
	if ctx == nil {
		return errors.New("站点重载上下文无效")
	}
	if err := reload(ctx); err != nil {
		a.mu.Lock()
		a.dirty = true
		a.mu.Unlock()
		return err
	}
	a.mu.Lock()
	a.dirty = false
	a.mu.Unlock()
	return nil
}

func cookieCloudSiteFromDatabase(rec database.Site) cookiecloud.Site {
	return cookiecloud.Site{
		ID: rec.ID, Name: rec.Name, URL: rec.URL, Domain: rec.Domain, Adapter: rec.Adapter,
		Config: cloneCookieCloudConfig(rec.Config), Cookie: stringConfigValue(rec.Config, "cookie"),
		RSS: stringConfigValue(rec.Config, "rss"), Public: configBoolValue(rec.Config, "public"),
		Active: rec.Enabled, UA: stringConfigValue(rec.Config, "ua"),
		Proxy: configBoolValue(rec.Config, "proxy"), Timeout: configIntValue(rec.Config, "timeout", 15),
	}
}

func siteMatchesCookieDomain(rec database.Site, domain string, cat sitesvc.Catalog) bool {
	if cookiecloud.URLDomain(rec.Domain) == domain || cookiecloud.URLDomain(rec.URL) == domain {
		return true
	}
	if cat != nil {
		if def, ok := cat.ByID(rec.ID); ok {
			for _, u := range append(append([]string(nil), def.URLs...), def.LegacyURLs...) {
				if cookiecloud.URLDomain(u) == domain {
					return true
				}
			}
		}
	}
	return false
}

func cloneCookieCloudConfig(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

func deleteCookieCloudConfigKey(config map[string]any, key string) {
	for existing := range config {
		if strings.EqualFold(strings.TrimSpace(existing), key) {
			delete(config, existing)
		}
	}
}

func stringConfigValue(config map[string]any, key string) string {
	for existing, value := range config {
		if !strings.EqualFold(strings.TrimSpace(existing), key) {
			continue
		}
		if text, ok := value.(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func configBoolValue(config map[string]any, key string) bool {
	for existing, value := range config {
		if !strings.EqualFold(strings.TrimSpace(existing), key) {
			continue
		}
		switch typed := value.(type) {
		case bool:
			return typed
		case int:
			return typed != 0
		case int64:
			return typed != 0
		case float64:
			return typed != 0
		case string:
			return typed == "1" || strings.EqualFold(strings.TrimSpace(typed), "true")
		}
	}
	return false
}

func configIntValue(config map[string]any, key string, fallback int) int {
	for existing, value := range config {
		if !strings.EqualFold(strings.TrimSpace(existing), key) {
			continue
		}
		switch typed := value.(type) {
		case int:
			return typed
		case int64:
			return int(typed)
		case float64:
			return int(typed)
		case string:
			var parsed int
			if _, err := fmt.Sscan(strings.TrimSpace(typed), &parsed); err == nil {
				return parsed
			}
		}
	}
	return fallback
}

var _ httpapi.SiteCategoryCatalog = (*cookieCloudSiteDirectory)(nil)
var _ cookiecloud.SiteStore = (*cookieCloudSiteStore)(nil)
var _ cookiecloud.ConnectivityTester = (*cookieCloudConnectivityTester)(nil)
var _ cookiecloud.IndexerResolver = (*cookieCloudSiteDirectory)(nil)
var _ cookiecloud.RSSResolver = cookieCloudRSSResolver{}
