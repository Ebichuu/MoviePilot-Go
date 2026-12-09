package app

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
)

const (
	siteIconFetchTimeout    = 8 * time.Second
	siteIconMissTTL         = 1 * time.Minute
	siteIconDefaultBrowserU = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type siteIconService struct {
	store    *database.Store
	siteHTTP *indexer.HTTPClient

	mu       sync.Mutex
	misses   map[string]time.Time
	inFlight map[string]chan struct{}
}

func newSiteIconService(store *database.Store, siteHTTP *indexer.HTTPClient) *siteIconService {
	return &siteIconService{
		store:    store,
		siteHTTP: siteHTTP,
		misses:   make(map[string]time.Time),
		inFlight: make(map[string]chan struct{}),
	}
}

func (s *siteIconService) SiteIconByDomain(ctx context.Context, domain string) (string, string, bool, error) {
	if s == nil || s.store == nil {
		return "", "", false, nil
	}
	return s.store.SiteIconByDomain(ctx, domain)
}

// InvalidateSiteIconMiss 清除该域名的负向缓存，确保新增或更新站点 Cookie/代理后立即重新抓取图标。
func (s *siteIconService) InvalidateSiteIconMiss(domain string) {
	if s == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(domain))
	if key == "" {
		return
	}
	s.mu.Lock()
	delete(s.misses, key)
	s.mu.Unlock()
}

// DiscoverAndCacheSiteIcon fetches and persists a site's favicon on demand,
// deduplicating concurrent requests and caching negative misses briefly.
func (s *siteIconService) DiscoverAndCacheSiteIcon(ctx context.Context, site database.Site) (string, string, bool) {
	if s == nil || s.store == nil || s.siteHTTP == nil {
		return "", "", false
	}
	domain := strings.ToLower(strings.TrimSpace(site.Domain))
	if domain == "" || strings.TrimSpace(site.URL) == "" {
		return "", "", false
	}

	s.mu.Lock()
	if until, ok := s.misses[domain]; ok && time.Now().Before(until) {
		s.mu.Unlock()
		return "", "", false
	}
	if ch, busy := s.inFlight[domain]; busy {
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return "", "", false
		}
		b64, url, found, err := s.store.SiteIconByDomain(ctx, domain)
		if err != nil || !found {
			return "", "", false
		}
		return b64, url, true
	}
	done := make(chan struct{})
	s.inFlight[domain] = done
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inFlight, domain)
		close(done)
		s.mu.Unlock()
	}()

	// Re-check DB in case another goroutine just populated it.
	if b64, url, found, err := s.store.SiteIconByDomain(ctx, domain); err == nil && found {
		return b64, url, true
	}

	cookie := stringConfigValue(site.Config, "cookie")
	ua := stringConfigValue(site.Config, "ua")
	if ua == "" {
		ua = stringConfigValue(site.Config, "user_agent")
	}
	if ua == "" {
		ua = siteIconDefaultBrowserU
	}
	useProxy := configBoolValue(site.Config, "proxy")

	discoverCtx, discoverCancel := context.WithTimeout(indexer.WithSiteProxy(ctx, useProxy), siteIconFetchTimeout)
	iconURL, iconBase64, err := s.siteHTTP.DiscoverSiteFavicon(discoverCtx, site.URL, cookie, ua)
	discoverCancel()

	// 首页解析失败或缺少 base64 时，使用独立超时直接抓取 /favicon.ico（避免前一步超时连带拖垮兜底）。
	if err != nil || strings.TrimSpace(iconBase64) == "" {
		directCtx, directCancel := context.WithTimeout(indexer.WithSiteProxy(ctx, useProxy), siteIconFetchTimeout)
		if directURL, directB64, derr := s.siteHTTP.FetchSiteFaviconDirect(directCtx, site.URL, cookie, ua); derr == nil && strings.TrimSpace(directB64) != "" {
			iconURL, iconBase64 = directURL, directB64
		}
		directCancel()
	}

	// 若未开启站点代理且直连抓不到 /favicon.ico，但系统配置了出口代理，则无 Cookie 通过代理再兜底拉一次静态图标。
	if strings.TrimSpace(iconBase64) == "" && !useProxy && s.siteHTTP.HasProxy() {
		proxyCtx, proxyCancel := context.WithTimeout(indexer.WithSiteProxy(ctx, true), siteIconFetchTimeout)
		if proxyURL, proxyB64, perr := s.siteHTTP.FetchSiteFaviconDirect(proxyCtx, site.URL, "", ua); perr == nil && strings.TrimSpace(proxyB64) != "" {
			iconURL, iconBase64 = proxyURL, proxyB64
		}
		proxyCancel()
	}

	if strings.TrimSpace(iconURL) == "" && strings.TrimSpace(iconBase64) == "" {
		s.mu.Lock()
		s.misses[domain] = time.Now().Add(siteIconMissTTL)
		s.mu.Unlock()
		return "", "", false
	}

	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer saveCancel()
	_ = s.store.UpdateSiteIcon(saveCtx, domain, iconURL, iconBase64)
	s.mu.Lock()
	delete(s.misses, domain)
	s.mu.Unlock()
	return iconBase64, iconURL, true
}
