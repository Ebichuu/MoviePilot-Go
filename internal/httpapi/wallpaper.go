package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultBingWallpaperAPIURL = "https://cn.bing.com/HPImageArchive.aspx?format=js&idx=0&n=8"
	defaultBingBaseURL         = "https://cn.bing.com"
	defaultWallpaperCacheTTL   = 60 * time.Minute
	maxWallpaperResponseBytes  = 2 << 20
	maxWallpapersReturned      = 16
)

// WallpaperCache 缓存登录壁纸 URL 列表并封装外部壁纸源（Bing / 自定义 API）HTTP 请求。
type WallpaperCache struct {
	mu      sync.RWMutex
	key     string
	urls    []string
	expires time.Time

	HTTPClient  *http.Client
	BingAPIURL  string
	BingBaseURL string
	TTL         time.Duration
	Now         func() time.Time
}

// NewWallpaperCache 构造带默认超时与 60 分钟缓存的登录壁纸服务（对齐 V2 WallpaperHelper ttl=3600）。
func NewWallpaperCache() *WallpaperCache {
	return &WallpaperCache{
		HTTPClient: &http.Client{
			Timeout: 8 * time.Second,
		},
		BingAPIURL:  defaultBingWallpaperAPIURL,
		BingBaseURL: defaultBingBaseURL,
		TTL:         defaultWallpaperCacheTTL,
		Now:         time.Now,
	}
}

// SetProxy 更新外部壁纸请求（Bing / 自定义壁纸 API）的 HTTP 代理；空字符串恢复环境默认代理。
func (c *WallpaperCache) SetProxy(rawProxy string) error {
	if c == nil {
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
	c.mu.Lock()
	c.HTTPClient = &http.Client{
		Timeout:   8 * time.Second,
		Transport: transport,
	}
	c.mu.Unlock()
	return nil
}

func (c *WallpaperCache) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *WallpaperCache) ttl() time.Duration {
	if c != nil && c.TTL > 0 {
		return c.TTL
	}
	return defaultWallpaperCacheTTL
}

func (c *WallpaperCache) client() *http.Client {
	if c != nil {
		c.mu.RLock()
		cl := c.HTTPClient
		c.mu.RUnlock()
		if cl != nil {
			return cl
		}
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (c *WallpaperCache) get(key string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	now := c.now()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.key != key || now.After(c.expires) || len(c.urls) == 0 {
		return nil, false
	}
	out := make([]string, len(c.urls))
	copy(out, c.urls)
	return out, true
}

func (c *WallpaperCache) set(key string, urls []string) {
	if c == nil || len(urls) == 0 {
		return
	}
	copied := make([]string, len(urls))
	copy(copied, urls)
	c.mu.Lock()
	c.key = key
	c.urls = copied
	c.expires = c.now().Add(c.ttl())
	c.mu.Unlock()
}

// loginWallpaper 对应 V2 `GET /api/v1/login/wallpaper`（返回单张壁纸 URL）。
func (d Dependencies) loginWallpaper(w http.ResponseWriter, r *http.Request) {
	urls := d.resolveLoginWallpapers(r.Context())
	if len(urls) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Data: map[string]any{}})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: urls[0],
		Data:    urls[0],
	})
}

// loginWallpapersV1 对应 V2 `GET /api/v1/login/wallpapers`（返回裸字符串数组）。
func (d Dependencies) loginWallpapersV1(w http.ResponseWriter, r *http.Request) {
	urls := d.resolveLoginWallpapers(r.Context())
	if urls == nil {
		urls = []string{}
	}
	writeJSON(w, http.StatusOK, urls)
}

// loginWallpapersV2 对应 V2 `GET /api/v2/login/wallpapers`（Response 包装字符串数组）。
func (d Dependencies) loginWallpapersV2(w http.ResponseWriter, r *http.Request) {
	urls := d.resolveLoginWallpapers(r.Context())
	if urls == nil {
		urls = []string{}
	}
	writeSuccess(w, urls)
}

func (d Dependencies) wallpaperConfig() (mode string, customURL string, tmdbImageDomain string) {
	tmdbImageDomain = strings.TrimSpace(d.Config.TMDBImageDomain)
	if tmdbImageDomain == "" {
		tmdbImageDomain = "image.tmdb.org"
	}
	mode = strings.ToLower(strings.TrimSpace(d.Config.Wallpaper))
	customURL = strings.TrimSpace(d.Config.CustomizeWallpaperAPIURL)
	modeExplicit := d.Config.Wallpaper != ""

	if d.EnvironmentSettings != nil {
		snap := d.EnvironmentSettings.Snapshot()
		if rawMode, exists := snap["WALLPAPER"]; exists {
			modeExplicit = true
			if s, ok := rawMode.(string); ok {
				mode = strings.ToLower(strings.TrimSpace(s))
			} else if rawMode == nil {
				mode = ""
			}
		}
		if rawCustom, exists := snap["CUSTOMIZE_WALLPAPER_API_URL"]; exists {
			if s, ok := rawCustom.(string); ok {
				customURL = strings.TrimSpace(s)
			}
		}
		if rawDomain, exists := snap["TMDB_IMAGE_DOMAIN"]; exists {
			if s, ok := rawDomain.(string); ok && strings.TrimSpace(s) != "" {
				tmdbImageDomain = strings.TrimSpace(s)
			}
		}
	}
	if !modeExplicit && mode == "" {
		mode = "tmdb"
	}
	if mode == "none" || mode == "off" || mode == "false" {
		mode = ""
	}
	return mode, customURL, tmdbImageDomain
}

func (d Dependencies) resolveLoginWallpapers(ctx context.Context) []string {
	mode, customURL, tmdbDomain := d.wallpaperConfig()
	if mode == "" {
		return []string{}
	}
	cacheKey := mode + "|" + customURL + "|" + tmdbDomain
	if cached, ok := d.Wallpapers.get(cacheKey); ok {
		return cached
	}

	var urls []string
	switch mode {
	case "tmdb":
		urls = d.fetchTMDBWallpapers(ctx, tmdbDomain)
	case "bing":
		urls = d.fetchBingWallpapers(ctx)
	case "mediaserver":
		urls = d.fetchMediaServerWallpapers(ctx)
	case "customize":
		urls = d.fetchCustomWallpapers(ctx, customURL)
	default:
		urls = d.fetchTMDBWallpapers(ctx, tmdbDomain)
	}
	if len(urls) > maxWallpapersReturned {
		urls = urls[:maxWallpapersReturned]
	}
	if len(urls) > 0 {
		d.Wallpapers.set(cacheKey, urls)
	}
	if urls == nil {
		return []string{}
	}
	return urls
}

func (d Dependencies) fetchTMDBWallpapers(ctx context.Context, imageDomain string) []string {
	if d.Discover == nil {
		return nil
	}
	items, err := d.Discover.TMDBTrending(ctx, 1)
	if err != nil || len(items) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		candidate := upgradeTMDBWallpaperURL(strings.TrimSpace(item.BackdropURL), imageDomain)
		if candidate == "" {
			candidate = upgradeTMDBWallpaperURL(strings.TrimSpace(item.PosterURL), imageDomain)
		}
		if candidate == "" {
			continue
		}
		if _, dup := seen[candidate]; dup {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
	}
	return out
}

func upgradeTMDBWallpaperURL(raw string, imageDomain string) string {
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "/") {
		return "https://" + imageDomain + "/t/p/original" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	for _, seg := range []string{"/t/p/w500/", "/t/p/w780/", "/t/p/w1280/", "/t/p/w300/"} {
		if strings.Contains(parsed.Path, seg) {
			parsed.Path = strings.Replace(parsed.Path, seg, "/t/p/original/", 1)
			break
		}
	}
	if imageDomain != "" && strings.EqualFold(parsed.Hostname(), "image.tmdb.org") && !strings.EqualFold(imageDomain, "image.tmdb.org") {
		parsed.Host = imageDomain
	}
	return parsed.String()
}

func (d Dependencies) fetchMediaServerWallpapers(ctx context.Context) []string {
	if d.MediaServerLibraries == nil {
		return nil
	}
	items, err := d.MediaServerLibraries.ListMediaServerLatest(ctx, "", maxWallpapersReturned)
	if (err != nil || len(items) == 0) && ctx.Err() == nil {
		items, _ = d.MediaServerLibraries.ListMediaServerPlaying(ctx, "", maxWallpapersReturned)
	}
	var out []string
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		img := strings.TrimSpace(item.Image)
		if img == "" {
			continue
		}
		if _, dup := seen[img]; dup {
			continue
		}
		seen[img] = struct{}{}
		out = append(out, img)
	}
	return out
}

func (d Dependencies) fetchBingWallpapers(ctx context.Context) []string {
	apiURL := defaultBingWallpaperAPIURL
	baseURL := defaultBingBaseURL
	if d.Wallpapers != nil {
		if strings.TrimSpace(d.Wallpapers.BingAPIURL) != "" {
			apiURL = strings.TrimSpace(d.Wallpapers.BingAPIURL)
		}
		if strings.TrimSpace(d.Wallpapers.BingBaseURL) != "" {
			baseURL = strings.TrimRight(strings.TrimSpace(d.Wallpapers.BingBaseURL), "/")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil
	}
	resp, err := d.Wallpapers.client().Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWallpaperResponseBytes))
	if err != nil {
		return nil
	}
	var payload struct {
		Images []struct {
			URL string `json:"url"`
		} `json:"images"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{}, len(payload.Images))
	for _, img := range payload.Images {
		u := strings.TrimSpace(img.URL)
		if u == "" {
			continue
		}
		if strings.HasPrefix(u, "/") {
			u = baseURL + u
		}
		if !isSafeExternalHTTPURL(u, true) {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out
}

func (d Dependencies) fetchCustomWallpapers(ctx context.Context, customURL string) []string {
	customURL = strings.TrimSpace(customURL)
	if !isSafeExternalHTTPURL(customURL, d.Config.AllowPrivateSiteHosts) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, customURL, nil)
	if err != nil {
		return nil
	}
	resp, err := d.Wallpapers.client().Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "image/") {
		finalURL := customURL
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
		}
		if isSafeExternalHTTPURL(finalURL, d.Config.AllowPrivateSiteHosts) {
			return []string{finalURL}
		}
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWallpaperResponseBytes))
	if err != nil || len(body) == 0 {
		return nil
	}

	var decoded any
	if err := json.Unmarshal(body, &decoded); err == nil {
		var found []string
		seen := make(map[string]struct{})
		collectWallpaperURLsFromJSON(decoded, d.Config.AllowPrivateSiteHosts, seen, &found)
		if len(found) > 0 {
			return found
		}
	}

	var lines []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(string(body), "\n") {
		candidate := strings.TrimSpace(line)
		if isSafeExternalHTTPURL(candidate, d.Config.AllowPrivateSiteHosts) {
			if _, dup := seen[candidate]; !dup {
				seen[candidate] = struct{}{}
				lines = append(lines, candidate)
			}
		}
	}
	return lines
}

func collectWallpaperURLsFromJSON(node any, allowPrivate bool, seen map[string]struct{}, out *[]string) {
	if len(*out) >= maxWallpapersReturned || node == nil {
		return
	}
	switch v := node.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if isSafeExternalHTTPURL(trimmed, allowPrivate) {
			if _, dup := seen[trimmed]; !dup {
				seen[trimmed] = struct{}{}
				*out = append(*out, trimmed)
			}
		}
	case []any:
		for _, elem := range v {
			collectWallpaperURLsFromJSON(elem, allowPrivate, seen, out)
		}
	case map[string]any:
		for _, preferred := range []string{"urls", "url", "images", "image", "img", "pic", "wallpaper", "data"} {
			if child, exists := v[preferred]; exists {
				collectWallpaperURLsFromJSON(child, allowPrivate, seen, out)
			}
		}
	}
}

func isSafeExternalHTTPURL(raw string, allowPrivate bool) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return false
	}
	if allowPrivate {
		return true
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}
