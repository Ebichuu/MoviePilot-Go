package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	imageProxyMaxBytes   = 10 << 20
	imageProxyTimeout    = 15 * time.Second
	imageProxyMaxAgeSpan = 24 * time.Hour

	// imageProxyUserAgent 对齐 V2 的 `settings.NORMAL_USER_AGENT`：图床认浏览器 UA，
	// 自定义标识（原来的 MoviePilot-Go-ImageProxy/1.0）会被豆瓣直接回 418。
	imageProxyUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
)

// systemImageProxy 对应 V2 `GET /system/img/{proxy}?imgurl=...`：由后端代理并缓存图片，
// 避免前端直连图床被防盗链或跨域策略拦掉。`proxy` 路径或查询参数为 1/true（或命中海外媒体图床）时自动走 `PROXY_HOST`。
func (d Dependencies) systemImageProxy(w http.ResponseWriter, r *http.Request) {
	imageURL := strings.TrimSpace(r.URL.Query().Get("imgurl"))
	useCache := true
	if raw := strings.TrimSpace(r.URL.Query().Get("cache")); raw != "" {
		useCache = raw == "1" || strings.EqualFold(raw, "true")
	}
	wantProxy := isTruthyFlag(strings.Trim(chi.URLParam(r, "*"), "/")) || isTruthyFlag(r.URL.Query().Get("proxy"))
	d.serveProxiedImage(w, r, imageURL, useCache, wantProxy)
}

// systemCacheImage 对应 V2 `GET /system/cache/image?url=...`：本地缓存 + 海外媒体图床自动走 `PROXY_HOST`。
func (d Dependencies) systemCacheImage(w http.ResponseWriter, r *http.Request) {
	imageURL := strings.TrimSpace(r.URL.Query().Get("url"))
	d.serveProxiedImage(w, r, imageURL, true, false)
}

func isTruthyFlag(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return trimmed == "1" || strings.EqualFold(trimmed, "true")
}

func (d Dependencies) isImageCacheExpired(modTime time.Time) bool {
	days := 7
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["GLOBAL_IMAGE_CACHE_DAYS"]; ok {
			switch v := raw.(type) {
			case int64:
				if v > 0 {
					days = int(v)
				}
			case int:
				if v > 0 {
					days = v
				}
			case float64:
				if v > 0 {
					days = int(v)
				}
			}
		}
	}
	if days <= 0 {
		return false
	}
	return time.Since(modTime) > time.Duration(days)*24*time.Hour
}

func (d Dependencies) isAllowedImageSuffix(urlPath string) bool {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(urlPath)))
	if ext == "" || len(ext) > 10 {
		return true
	}
	if d.EnvironmentSettings == nil {
		return true
	}
	raw, ok := d.EnvironmentSettings.Snapshot()["SECURITY_IMAGE_SUFFIXES"]
	if !ok || raw == nil {
		return true
	}
	var allowed []string
	switch v := raw.(type) {
	case []string:
		allowed = v
	case string:
		for _, p := range strings.Split(v, ",") {
			if s := strings.TrimSpace(p); s != "" {
				allowed = append(allowed, s)
			}
		}
	}
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		norm := strings.ToLower(strings.TrimSpace(a))
		if norm != "" && !strings.HasPrefix(norm, ".") {
			norm = "." + norm
		}
		if norm == ext {
			return true
		}
	}
	return false
}

func (d Dependencies) serveProxiedImage(w http.ResponseWriter, r *http.Request, rawURL string, useCache bool, explicitProxy bool) {
	rawURL = rewriteTMDBImageHost(rawURL, d.effectiveTMDBImageDomain(r.Context()))
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		writeError(w, http.StatusBadRequest, "图片地址不合法")
		return
	}

	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	isConfiguredMediaServer := d.isConfiguredMediaServerImageURL(r.Context(), parsed)
	proxyHost := d.effectiveProxyHost(r.Context())
	useOutboundProxy := !isConfiguredMediaServer && proxyHost != "" && (explicitProxy || shouldProxyMediaImageHost(host)) && !isDomesticDirectImageHost(host)

	// 当走外部代理访问已知公共媒体图床（如 image.tmdb.org）时，交由代理远端解析 DNS，
	// 避免宿主本地 DNS 污染（返回 127.0.0.1 / 0.0.0.0 / 解析失败）误触发 403；
	// 已启用并由管理员显式配置的媒体服务器（如内网 Emby/Jellyfin/Plex）按精确协议与主机端口白名单放行；
	// 若配置了 SECURITY_IMAGE_DOMAINS，对齐 V2 `SecurityUtils._check_url_allowlist` 执行域名白名单校验；
	// 其余域名与所有字面量 IP 强制执行公网校验（同时支持 V2 `IMAGE_PROXY_ALLOWED_PRIVATE_RANGES` 私网放行网段）。
	if !isConfiguredMediaServer {
		if allowedDomains := d.allowedImageDomains(); len(allowedDomains) > 0 && !isAllowedImageDomain(parsed, allowedDomains) {
			writeError(w, http.StatusForbidden, "图片地址不允许访问")
			return
		}
		if !(useOutboundProxy && isTrustedMediaImageDomain(host)) {
			if err := ensureAllowedImageHost(host, d.allowedImagePrivateRanges()); err != nil {
				writeError(w, http.StatusForbidden, "图片地址不允许访问")
				return
			}
		}
	}

	if !d.isAllowedImageSuffix(parsed.Path) {
		writeError(w, http.StatusForbidden, "图片后缀不允许访问")
		return
	}

	etag := imageProxyETag(rawURL)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match != "" &&
		strings.TrimPrefix(match, "W/") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if useCache {
		if path, ok := d.imageCachePath(rawURL); ok {
			if info, statErr := os.Stat(path); statErr == nil && !d.isImageCacheExpired(info.ModTime()) {
				if content, err := os.ReadFile(path); err == nil && len(content) > 0 {
					writeImageResponse(w, content, etag)
					return
				}
			}
		}
	}

	content, contentType, err := d.fetchImageWithProxy(r, rawURL, useOutboundProxy)
	if err != nil && isConfiguredMediaServer {
		if fallbackURL := d.fallbackMediaServerPosterURL(r.Context(), parsed); fallbackURL != "" {
			fbURL := rewriteTMDBImageHost(fallbackURL, d.effectiveTMDBImageDomain(r.Context()))
			if fbParsed, fbErr := url.Parse(fbURL); fbErr == nil && fbParsed.Host != "" {
				fbHost := strings.ToLower(strings.TrimSpace(fbParsed.Hostname()))
				fbUseProxy := proxyHost != "" && shouldProxyMediaImageHost(fbHost) && !isDomesticDirectImageHost(fbHost)
				if (fbUseProxy && isTrustedMediaImageDomain(fbHost)) || ensurePublicImageHost(fbHost) == nil {
					content, contentType, err = d.fetchImageWithProxy(r, fbURL, fbUseProxy)
				}
			}
		}
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "图片下载失败")
		return
	}
	if useCache {
		if path, ok := d.imageCachePath(rawURL); ok {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
				_ = os.WriteFile(path, content, 0o644)
			}
		}
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	writeImageResponse(w, content, etag)
}

func shouldProxyMediaImageHost(host string) bool {
	return isTrustedMediaImageDomain(host) || strings.HasSuffix(host, ".githubusercontent.com")
}

func isTrustedMediaImageDomain(host string) bool {
	if net.ParseIP(host) != nil {
		return false
	}
	for _, suffix := range []string{
		"tmdb.org",
		"themoviedb.org",
		"fanart.tv",
		"thetvdb.com",
		"anilist.co",
		"bgm.tv",
	} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func isDomesticDirectImageHost(host string) bool {
	for _, suffix := range []string{
		"doubanio.com",
		"douban.com",
		"meituan.net",
		"maoyan.com",
	} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func writeImageResponse(w http.ResponseWriter, content []byte, etag string) {
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", http.DetectContentType(content))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

// imageProxyHeaders 复刻 V2 `ImageHelper._get_request_params` 的请求头：
//
//	ua      = settings.NORMAL_USER_AGENT
//	accept  = image/avif,image/webp,image/apng,image/*,*/*;q=0.8
//	referer = doubanio.com 固定 https://movie.douban.com/
//
// 豆瓣/猫眼图床校验 Referer，缺了直接回 418/403，代理再把它翻成 502——
// 前端看到的就是「海报和演员头像全都不显示」。
func imageProxyHeaders(rawURL string) http.Header {
	headers := http.Header{}
	headers.Set("User-Agent", imageProxyUserAgent)
	headers.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	if parsed, err := url.Parse(rawURL); err == nil {
		lowerHost := strings.ToLower(parsed.Host)
		switch {
		case strings.Contains(lowerHost, "doubanio.com"):
			headers.Set("Referer", "https://movie.douban.com/")
		case strings.Contains(lowerHost, "meituan.net"), strings.Contains(lowerHost, "maoyan.com"):
			headers.Set("Referer", "https://piaofang.maoyan.com/")
		}
	}
	return headers
}

func fetchImage(r *http.Request, rawURL string) ([]byte, string, error) {
	return (Dependencies{}).fetchImageWithProxy(r, rawURL, false)
}

func (d Dependencies) fetchImageWithProxy(r *http.Request, rawURL string, useProxy bool) ([]byte, string, error) {
	ctx := r.Context()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	request.Header = imageProxyHeaders(rawURL)

	client := &http.Client{Timeout: imageProxyTimeout}
	if useProxy {
		if proxyRaw := d.effectiveProxyHost(ctx); proxyRaw != "" {
			if proxyURL, pErr := url.Parse(proxyRaw); pErr == nil && proxyURL.Scheme != "" && proxyURL.Host != "" {
				var transport *http.Transport
				if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
					transport = base.Clone()
				} else {
					transport = &http.Transport{}
				}
				transport.Proxy = http.ProxyURL(proxyURL)
				client = &http.Client{
					Transport: transport,
					Timeout:   imageProxyTimeout,
				}
			}
		}
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, "", errors.New("图片源返回非 200")
	}
	contentType := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Type")))
	if contentType != "" && (!strings.HasPrefix(contentType, "image/") || strings.HasPrefix(contentType, "image/svg")) {
		return nil, "", errors.New("响应不是图片")
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, imageProxyMaxBytes))
	if err != nil {
		return nil, "", err
	}
	if len(content) == 0 {
		return nil, "", errors.New("图片内容为空")
	}
	return content, contentType, nil
}

// ensurePublicImageHost 拒绝回环、内网与链路本地地址，避免图片代理变成 SSRF 跳板。
func ensurePublicImageHost(host string) error {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errors.New("回环地址")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ensurePublicIP(ip)
	}
	addresses, err := net.LookupIP(host)
	if err != nil {
		return err
	}
	for _, address := range addresses {
		if err := ensurePublicIP(address); err != nil {
			return err
		}
	}
	return nil
}

func ensurePublicIP(ip net.IP) error {
	switch {
	case ip.IsLoopback(), ip.IsPrivate(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsUnspecified(), ip.IsMulticast():
		return errors.New("非公网地址")
	}
	return nil
}

func (d Dependencies) envStringList(key string) []string {
	if d.EnvironmentSettings == nil {
		return nil
	}
	raw, ok := d.EnvironmentSettings.Snapshot()[key]
	if !ok || raw == nil {
		return nil
	}
	var out []string
	switch v := raw.(type) {
	case []string:
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func (d Dependencies) allowedImageDomains() []string {
	return d.envStringList("SECURITY_IMAGE_DOMAINS")
}

func (d Dependencies) allowedImagePrivateRanges() []string {
	return d.envStringList("IMAGE_PROXY_ALLOWED_PRIVATE_RANGES")
}

func isAllowedImageDomain(parsed *url.URL, allowed []string) bool {
	if parsed == nil || parsed.Host == "" {
		return false
	}
	netloc := strings.ToLower(strings.TrimSpace(parsed.Host))
	hostname := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	for _, entry := range allowed {
		raw := strings.ToLower(strings.TrimSpace(entry))
		if raw == "" {
			continue
		}
		allowedNetloc := raw
		if strings.Contains(raw, "://") {
			if u, err := url.Parse(raw); err == nil && u.Host != "" {
				allowedNetloc = strings.ToLower(u.Host)
			}
		} else if u, err := url.Parse("http://" + raw); err == nil && u.Host != "" {
			allowedNetloc = strings.ToLower(u.Host)
		}
		if netloc == allowedNetloc || strings.HasSuffix(netloc, "."+allowedNetloc) {
			return true
		}
		if !strings.Contains(allowedNetloc, ":") && (hostname == allowedNetloc || strings.HasSuffix(hostname, "."+allowedNetloc)) {
			return true
		}
	}
	return false
}

func parseAllowedPrivateNetworks(ranges []string) []*net.IPNet {
	var nets []*net.IPNet
	for _, raw := range ranges {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, ipNet, err := net.ParseCIDR(trimmed); err == nil && ipNet != nil {
			nets = append(nets, ipNet)
			continue
		}
		if ip := net.ParseIP(trimmed); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				nets = append(nets, &net.IPNet{IP: ip4, Mask: net.CIDRMask(32, 32)})
			} else {
				nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)})
			}
		}
	}
	return nets
}

func ensureAllowedImageHost(host string, allowedPrivateRanges []string) error {
	nets := parseAllowedPrivateNetworks(allowedPrivateRanges)
	if len(nets) == 0 {
		return ensurePublicImageHost(host)
	}
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return errors.New("空地址")
	}
	var addresses []net.IP
	if ip := net.ParseIP(host); ip != nil {
		addresses = []net.IP{ip}
	} else {
		var err error
		addresses, err = net.LookupIP(host)
		if err != nil || len(addresses) == 0 {
			return errors.New("域名解析失败")
		}
	}
	for _, ip := range addresses {
		if ensurePublicIP(ip) == nil {
			continue
		}
		matched := false
		for _, ipNet := range nets {
			if ipNet.Contains(ip) {
				matched = true
				break
			}
		}
		if !matched {
			return errors.New("非公网地址")
		}
	}
	return nil
}

func imageProxyETag(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// imageCachePath 返回缓存文件的绝对路径；没有配置 CONFIG_DIR 时不落盘。
func (d Dependencies) imageCachePath(rawURL string) (string, bool) {
	dir := strings.TrimSpace(d.Config.ConfigDir)
	if dir == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(rawURL))
	name := hex.EncodeToString(sum[:]) + ".img"
	return filepath.Join(dir, "cache", "images", name), true
}

func (d Dependencies) isConfiguredMediaServerImageURL(ctx context.Context, target *url.URL) bool {
	if target == nil || target.Host == "" {
		return false
	}
	store, err := d.mediaServerSettingStore()
	if err != nil || store == nil {
		return false
	}
	snapshot, ok, err := store.LoadMediaServers(ctx)
	if err != nil || !ok {
		return false
	}
	for _, srv := range snapshot.Servers {
		if !srv.Enabled {
			continue
		}
		for _, candidate := range []string{srv.Config.Host, srv.Config.PlayHost} {
			raw := strings.TrimSpace(candidate)
			if raw == "" {
				continue
			}
			if !strings.Contains(raw, "://") {
				raw = "http://" + raw
			}
			srvURL, parseErr := url.Parse(raw)
			if parseErr != nil || srvURL.Host == "" {
				continue
			}
			if strings.EqualFold(srvURL.Scheme, target.Scheme) && strings.EqualFold(srvURL.Host, target.Host) {
				return true
			}
		}
	}
	return false
}

func (d Dependencies) fallbackMediaServerPosterURL(ctx context.Context, target *url.URL) string {
	if d.Store == nil || target == nil {
		return ""
	}
	parts := strings.Split(strings.Trim(target.Path, "/"), "/")
	for i := 0; i+2 < len(parts); i++ {
		if strings.EqualFold(parts[i], "Items") && strings.EqualFold(parts[i+2], "Images") {
			itemID := strings.TrimSpace(parts[i+1])
			if itemID != "" {
				return d.Store.MediaServerPosterFallback(ctx, itemID)
			}
		}
	}
	return ""
}
