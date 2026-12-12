package app

import (
	"context"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

type siteReloader struct {
	mu      sync.Mutex
	service *siteservice.DefaultService
}

func newSiteReloader(svc *siteservice.DefaultService) *siteReloader {
	return &siteReloader{service: svc}
}

func (r *siteReloader) Reload(ctx context.Context) error {
	if r == nil || r.service == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.service.Reload(ctx)
}

func loadUserSiteSettings(ctx context.Context, store *database.Store) ([]sitesvc.UserSetting, error) {
	if store == nil {
		return nil, nil
	}
	records, err := store.ListRuntimeSites(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sitesvc.UserSetting, 0, len(records))
	for _, rec := range records {
		out = append(out, databaseSiteToUserSetting(rec))
	}
	return out, nil
}

func databaseSiteToUserSetting(rec database.Site) sitesvc.UserSetting {
	cfg := rec.Config
	ua := stringConfigValue(cfg, "ua")
	if ua == "" {
		ua = stringConfigValue(cfg, "user_agent")
	}
	apiKey := stringConfigValue(cfg, "apikey")
	if apiKey == "" {
		apiKey = stringConfigValue(cfg, "api_key")
	}
	rssInterval := intConfigValue(cfg, "rss_interval", 30)
	if rssInterval < 1 {
		rssInterval = 1
	}
	priority := intConfigValue(cfg, "pri", 1)
	if priority <= 0 {
		priority = 1
	}
	searchable := true
	if _, exists := cfg["searchable"]; exists {
		searchable = configBoolValue(cfg, "searchable")
	}
	rssURL := stringConfigValue(cfg, "rss")
	rssEnabled := strings.TrimSpace(rssURL) != ""
	if _, exists := cfg["rss_enabled"]; exists {
		rssEnabled = configBoolValue(cfg, "rss_enabled")
	}
	return sitesvc.UserSetting{
		SiteID:      rec.ID,
		Name:        rec.Name,
		Domain:      rec.Domain,
		URL:         rec.URL,
		Cookie:      stringConfigValue(cfg, "cookie"),
		APIKey:      apiKey,
		Token:       stringConfigValue(cfg, "token"),
		Passkey:     stringConfigValue(cfg, "passkey"),
		UserAgent:   ua,
		Proxy:       configBoolValue(cfg, "proxy"),
		Timeout:     intConfigValue(cfg, "timeout", 0),
		RateLimit: sitesvc.RateLimit{
			IntervalSeconds: intConfigValue(cfg, "limit_interval", 0),
			Count:           intConfigValue(cfg, "limit_count", 0),
			QPS:             intConfigValue(cfg, "limit_seconds", 0),
		},
		RSSURL:      rssURL,
		RSSInterval: rssInterval,
		Priority:    priority,
		Enabled:     rec.Enabled,
		Searchable:  searchable,
		RSSEnabled:  rssEnabled,
		Note:        stringConfigValue(cfg, "note"),
		Custom:      cfg,
	}
}

func intConfigValue(cfg map[string]any, key string, fallback int) int {
	if cfg == nil {
		return fallback
	}
	for k, v := range cfg {
		if !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		if n, ok := anyToInt(v); ok {
			return n
		}
	}
	return fallback
}
