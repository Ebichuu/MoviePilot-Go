package indexer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
)

const (
	colaDefaultPageSize = 50
	colaMaxPageSize     = 100
	colaSeedingPageSize = 100
	colaMaxSeedingPages = 200
)

// ColaAdapter 实现 ColaPT Open API（Contract 40.20.1，/api/v1/*）的搜索、两阶段下载、
// 连通性测试、用户数据刷新与可选 RSS 拉取。
type ColaAdapter struct {
	client   *HTTPClient
	id       int
	name     string
	base     *url.URL
	headers  http.Header
	rssPath  string
	useProxy bool
}

var (
	_ Adapter                   = (*ColaAdapter)(nil)
	_ SiteIDAdapter             = (*ColaAdapter)(nil)
	_ VersionedDownloadResolver = (*ColaAdapter)(nil)
	_ SiteTester                = (*ColaAdapter)(nil)
	_ SiteUserDataFetcher       = (*ColaAdapter)(nil)
)

// NewColaAdapter 创建基于 ColaPT Open API（X-API-Key）的站点适配器。
func NewColaAdapter(client *HTTPClient, id int, name, baseURL string, config map[string]any) (*ColaAdapter, error) {
	if client == nil {
		return nil, errors.New("站点 HTTP 客户端不能为空")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Cola"
	}
	base, err := validateBaseURL(baseURL, client.allowPrivate)
	if err != nil {
		return nil, err
	}
	// 如果误填了 api.colapt.com，自动规范到主站 www.colapt.com 以访问 /api/v1/*。
	if strings.EqualFold(base.Hostname(), "api.colapt.com") {
		normalized := *base
		normalized.Host = "www.colapt.com"
		base = &normalized
	}
	apiKey := configString(config, "apikey", "api_key")
	if apiKey == "" {
		return nil, errors.New("Cola 未配置 API Key")
	}
	if len(apiKey) > 4096 || strings.ContainsAny(apiKey, "\r\n") {
		return nil, errors.New("Cola API Key 无效")
	}
	headers := make(http.Header)
	headers.Set("X-API-Key", apiKey)
	headers.Set("Accept", "application/json")
	if userAgent := configString(config, "ua", "user_agent"); userAgent != "" {
		if len(userAgent) > 1024 || strings.ContainsAny(userAgent, "\r\n") {
			return nil, errors.New("Cola User-Agent 无效")
		}
		headers.Set("User-Agent", userAgent)
	} else {
		headers.Set("User-Agent", defaultSiteUserAgent)
	}
	return &ColaAdapter{
		client:   client,
		id:       id,
		name:     name,
		base:     base,
		headers:  headers,
		rssPath:  configString(config, "rss", "rss_path"),
		useProxy: nexusPHPConfigBool(config, "proxy"),
	}, nil
}

func isColaHost(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	return host == "colapt.com" || strings.HasSuffix(host, ".colapt.com")
}

func (a *ColaAdapter) Name() string           { return a.name }
func (a *ColaAdapter) SiteID() int            { return a.id }
func (a *ColaAdapter) UseSiteProxy() bool     { return a != nil && a.useProxy }
func (a *ColaAdapter) ResolverKind() string   { return "cola" }
func (a *ColaAdapter) ResolverVersion() int16 { return downloadResolverVersionV1 }
func (a *ColaAdapter) RSSNoCache() bool       { return rssDomainUsesNoCacheKey(a.base) }

func (a *ColaAdapter) withProxy(ctx context.Context) context.Context {
	if a != nil && a.useProxy {
		return WithSiteProxy(ctx, true)
	}
	return ctx
}

func (a *ColaAdapter) downloadHeaders() http.Header {
	headers := make(http.Header)
	if a != nil && a.headers != nil {
		if ua := a.headers.Get("User-Agent"); ua != "" {
			headers.Set("User-Agent", ua)
		}
	}
	if headers.Get("User-Agent") == "" {
		headers.Set("User-Agent", defaultSiteUserAgent)
	}
	return headers
}

// resolveColaTrustedURL 允许同源及同一可乐主域（colapt.com / *.colapt.com）的签名下载与 RSS 地址。
func resolveColaTrustedURL(base *url.URL, raw string) (string, error) {
	if resolved, err := resolveSiteURL(base, raw); err == nil && resolved != "" {
		return resolved, nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("Cola 链接为空")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.User != nil {
		return "", errors.New("Cola 链接无效")
	}
	if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return "", errors.New("Cola 链接协议不受支持")
	}
	baseRoot := colaRootHost(base.Hostname())
	targetRoot := colaRootHost(parsed.Hostname())
	if baseRoot == "" || baseRoot != targetRoot {
		return "", errors.New("Cola 链接跳转到不同主域被拒绝")
	}
	return parsed.String(), nil
}

func colaRootHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return ""
	}
	if host == "colapt.com" || strings.HasSuffix(host, ".colapt.com") {
		return "colapt.com"
	}
	return strings.TrimPrefix(host, "www.")
}

// TestSite 通过 GET /api/v1/me/stats（Scope: read）验证 ColaPT API Key 与连通性。
func (a *ColaAdapter) TestSite(ctx context.Context) error {
	endpoint, err := resolveSiteURL(a.base, "/api/v1/me/stats")
	if err != nil {
		return err
	}
	resp, err := a.client.doResponseLimited(
		a.withProxy(ctx), http.MethodGet, endpoint, a.headers.Clone(), nil, maxProbeBodyBytes, true,
	)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if failure, ok := colaAPIErrorFailure(resp.StatusCode, resp.Body); ok {
			return failure
		}
		return &HTTPStatusError{StatusCode: resp.StatusCode}
	}
	document, err := decodeProbeJSON(resp.Body)
	if err != nil {
		return err
	}
	if !probeDataObject(document["user"]) {
		return siteTestFailure("Cola 返回的用户数据格式异常")
	}
	return nil
}

func colaAPIErrorFailure(statusCode int, body []byte) (siteTestFailure, bool) {
	if document, err := decodeProbeJSON(body); err == nil {
		if nested, ok := document["error"].(map[string]any); ok {
			code := strings.ToLower(strings.TrimSpace(valueString(nested["code"])))
			msg := sanitizeProbeDetail(valueString(nested["message"]))
			switch code {
			case "invalid_credentials":
				return siteTestFailure("API Key 无效或已吊销，请在可乐「Key 管理 → API Key」重新生成"), true
			case "authentication_required":
				return siteTestFailure("API Key 未生效（authentication_required）"), true
			case "api_key_scope_denied":
				return siteTestFailure("API Key 缺少「读取（read）」或「下载（download）」权限，请在可乐 Key 设置中勾选"), true
			case "permission_denied":
				return siteTestFailure("当前账号缺少访问权限（permission_denied）"), true
			case "origin_denied":
				return siteTestFailure("站点拒绝请求来源（origin_denied）"), true
			case "rate_limited":
				return siteTestFailure("触发可乐接口频率限制（HTTP 429），请稍后再试"), true
			}
			if msg != "" {
				return siteTestFailure("可乐接口错误：" + msg), true
			}
			if code != "" {
				return siteTestFailure("可乐接口错误（" + sanitizeProbeDetail(code) + "）"), true
			}
		}
	}
	if statusCode == http.StatusForbidden {
		lower := strings.ToLower(string(body))
		if strings.Contains(lower, "just a moment") ||
			strings.Contains(lower, "_cf_chl_opt") ||
			strings.Contains(lower, "cf-browser-verification") ||
			strings.Contains(lower, "challenge-platform") ||
			strings.Contains(lower, "attention required! | cloudflare") {
			return siteTestFailure("站点被 Cloudflare 拦截（HTTP 403），请开启站点代理或配置浏览器 UA"), true
		}
	}
	return "", false
}

// Search 调用 GET /api/v1/media?view=torrents&sort=latest 搜索或浏览最新资源。
func (a *ColaAdapter) Search(ctx context.Context, query Query) ([]Resource, error) {
	if query.Page < 0 {
		query.Page = 0
	}
	limit := query.Limit
	if limit <= 0 {
		limit = colaDefaultPageSize
	}
	if limit > colaMaxPageSize {
		limit = colaMaxPageSize
	}
	params := url.Values{}
	params.Set("view", "torrents")
	params.Set("sort", "latest")
	params.Set("page", strconv.Itoa(query.Page+1))
	params.Set("page_size", strconv.Itoa(limit))
	keyword := strings.TrimSpace(query.Keyword)
	if keyword != "" {
		if imdb := imdbIDPattern.FindString(strings.ToLower(keyword)); imdb != "" && strings.EqualFold(keyword, imdb) {
			params.Set("imdb_id", imdb)
		} else {
			params.Set("q", keyword)
		}
	}
	endpoint, err := resolveSiteURL(a.base, "/api/v1/media?"+params.Encode())
	if err != nil {
		return nil, err
	}
	body, err := a.client.get(a.withProxy(ctx), endpoint, a.headers.Clone())
	if err != nil {
		return nil, err
	}
	document, err := decodeJSONObject(body)
	if err != nil {
		return nil, err
	}
	items, ok := document["items"].([]any)
	if !ok {
		return nil, errors.New("Cola 搜索结果不是数组")
	}
	resources := make([]Resource, 0, min(limit, len(items)))
	for _, rawGroup := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		group, ok := rawGroup.(map[string]any)
		if !ok {
			continue
		}
		mediaObj, _ := group["media"].(map[string]any)
		bestPromo, _ := group["best_promotion"].(map[string]any)
		versions, _ := group["versions"].([]any)
		for _, rawVersion := range versions {
			ver, ok := rawVersion.(map[string]any)
			if !ok {
				continue
			}
			resourceID := strings.TrimSpace(valueString(ver["id"]))
			title := strings.TrimSpace(valueString(ver["release_name"]))
			if title == "" || !validNumericID(resourceID) {
				continue
			}
			desc := strings.TrimSpace(valueString(ver["subtitle"]))
			if desc == "" && mediaObj != nil {
				mediaTitle := strings.TrimSpace(valueString(mediaObj["title"]))
				mediaYear := strings.TrimSpace(valueString(mediaObj["year"]))
				if mediaTitle != "" && mediaYear != "" {
					desc = fmt.Sprintf("%s (%s)", mediaTitle, mediaYear)
				} else {
					desc = mediaTitle
				}
			}
			promo, _ := ver["promotion"].(map[string]any)
			if promo == nil {
				promo = bestPromo
			}
			downFactor, upFactor, freeDate := colaPromotionFactors(promo)
			detailURL, _ := resolveSiteURL(a.base, "/torrents/"+url.PathEscape(resourceID))
			imdbID := ""
			category := ""
			categoryID := ""
			if mediaObj != nil {
				imdbID = imdbIDPattern.FindString(valueString(mediaObj["imdb_id"]))
				categoryID = strings.TrimSpace(valueString(mediaObj["category"]))
				category = colaCategory(categoryID)
			}
			resources = append(resources, Resource{
				SiteID:               a.id,
				Title:                title,
				Description:          desc,
				DetailURL:            detailURL,
				TorrentID:            resourceID,
				DownloadID:           resourceID,
				DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", a.id, resourceID),
				SizeBytes:            valueInt64(ver["size_bytes"]),
				Seeders:              valueInt(ver["seeders"]),
				Peers:                valueInt(ver["leechers"]),
				Grabs:                valueInt(ver["completions"]),
				PublishedAt:          parseTime(valueString(ver["published_at"])),
				FreeDate:             freeDate,
				IMDBID:               imdbID,
				Labels:               stringList(ver["tags"], 64),
				Category:             category,
				CategoryID:           categoryID,
				DownloadVolumeFactor: &downFactor,
				UploadVolumeFactor:   &upFactor,
			})
			if len(resources) == limit {
				return resources, nil
			}
		}
	}
	return resources, nil
}

// ResolveDownload 对数字种子 ID 调用 POST /api/v1/torrents/{id}/download-links 获取签名地址，
// 再在不携带 X-API-Key 的情况下下载 .torrent；若传入的是 RSS 条目直链则直接下载。
func (a *ColaAdapter) ResolveDownload(ctx context.Context, resourceID string) (ResolvedDownload, error) {
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return ResolvedDownload{}, errors.New("Cola 种子标识为空")
	}
	reqCtx := a.withProxy(ctx)
	if !validNumericID(resourceID) {
		resolved, err := resolveColaTrustedURL(a.base, resourceID)
		if err != nil {
			return ResolvedDownload{}, errors.New("Cola 种子下载地址无效")
		}
		torrent, err := a.client.get(reqCtx, resolved, a.downloadHeaders())
		if err != nil {
			return ResolvedDownload{}, err
		}
		return ResolvedDownload{Body: torrent, ContentType: "application/x-bittorrent", Filename: "cola.torrent"}, nil
	}
	endpoint, err := resolveSiteURL(a.base, "/api/v1/torrents/"+url.PathEscape(resourceID)+"/download-links")
	if err != nil {
		return ResolvedDownload{}, err
	}
	body, err := a.client.do(reqCtx, http.MethodPost, endpoint, a.headers.Clone(), nil)
	if err != nil {
		return ResolvedDownload{}, err
	}
	document, err := decodeJSONObject(body)
	if err != nil {
		return ResolvedDownload{}, err
	}
	downloadURL := strings.TrimSpace(valueString(document["download_url"]))
	if downloadURL == "" || len(downloadURL) > 8192 {
		return ResolvedDownload{}, errors.New("Cola 下载地址无效")
	}
	resolved, err := resolveColaTrustedURL(a.base, downloadURL)
	if err != nil {
		return ResolvedDownload{}, errors.New("Cola 下载地址不受信任")
	}
	// 签名下载 URL 独立鉴权，不携带 X-API-Key / Cookie / Authorization。
	torrent, err := a.client.get(reqCtx, resolved, a.downloadHeaders())
	if err != nil {
		return ResolvedDownload{}, err
	}
	return ResolvedDownload{Body: torrent, ContentType: "application/x-bittorrent", Filename: resourceID + ".torrent"}, nil
}

// FetchSiteUserData 通过 /api/v1/me/stats、/api/v1/me/seeding 与 /api/v1/me/conversations
// 获取精确的计费流量、分享率、做种详情与未读站内信。
func (a *ColaAdapter) FetchSiteUserData(ctx context.Context) (SiteUserData, error) {
	reqCtx := a.withProxy(ctx)
	result := newSiteUserData(a.base)
	statsEndpoint, err := resolveSiteURL(a.base, "/api/v1/me/stats")
	if err != nil {
		return result, err
	}
	statsBody, err := a.client.get(reqCtx, statsEndpoint, a.headers.Clone())
	if err != nil {
		return result, err
	}
	stats, err := decodeJSONObject(statsBody)
	if err != nil {
		return result, err
	}
	if user, ok := stats["user"].(map[string]any); ok {
		result.UserID = userDataID(user["id"])
		result.Username = userDataString(user["username"])
	}
	result.UserLevel = userDataString(stats["class_name"])
	result.JoinAt = userDataDateTime(stats["joined_at"])
	result.Upload = userDataInt64(stats["billed_uploaded_bytes"])
	if result.Upload == 0 && stats["raw_uploaded_bytes"] != nil {
		result.Upload = userDataInt64(stats["raw_uploaded_bytes"])
	}
	result.Download = userDataInt64(stats["billed_downloaded_bytes"])
	rawRatio, hasRatio := stats["ratio"]
	if !hasRatio || rawRatio == nil || strings.TrimSpace(valueString(rawRatio)) == "" {
		result.Ratio = 0
		result.RatioNull = true
	} else {
		result.Ratio = userDataFloat(rawRatio)
	}
	result.Bonus = userDataFloat(stats["points_balance"])
	result.Seeding = userDataInt64(stats["seeding"])
	result.SeedingSize = userDataInt64(stats["seeding_bytes"])
	result.Leeching = userDataInt64(stats["leeching"])
	result.MessageUnread = int(userDataInt64(stats["unread_messages"]))

	if err := a.fetchColaSeeding(reqCtx, &result); err != nil {
		if ctx.Err() != nil {
			return result, err
		}
	}
	if siteUserDataMessagesEnabled(ctx) {
		if err := a.fetchColaUnreadConversations(reqCtx, &result); err != nil {
			if ctx.Err() != nil {
				return result, err
			}
		}
	}
	return result, nil
}

func (a *ColaAdapter) fetchColaSeeding(ctx context.Context, result *SiteUserData) error {
	var collected [][]int64
	var totalSize int64
	for page := 1; page <= colaMaxSeedingPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		endpoint, err := resolveSiteURL(a.base, fmt.Sprintf("/api/v1/me/seeding?page=%d&page_size=%d", page, colaSeedingPageSize))
		if err != nil {
			return err
		}
		body, err := a.client.get(ctx, endpoint, a.headers.Clone())
		if err != nil {
			return err
		}
		doc, err := decodeJSONObject(body)
		if err != nil {
			return err
		}
		items, _ := doc["items"].([]any)
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			size := userDataInt64(item["size_bytes"])
			seeders := userDataInt64(item["seeders"])
			collected = append(collected, []int64{seeders, size})
			totalSize += size
		}
		totalPages := int(userDataInt64(doc["total_pages"]))
		if len(items) == 0 || page >= totalPages {
			break
		}
	}
	if len(collected) > 0 {
		result.SeedingInfo = collected
		if result.Seeding == 0 {
			result.Seeding = int64(len(collected))
		}
		if result.SeedingSize == 0 {
			result.SeedingSize = totalSize
		}
	}
	return nil
}

func (a *ColaAdapter) fetchColaUnreadConversations(ctx context.Context, result *SiteUserData) error {
	for _, tab := range []string{"personal", "system"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		endpoint, err := resolveSiteURL(a.base, "/api/v1/me/conversations?unread=true&page=1&page_size=50&tab="+tab)
		if err != nil {
			return err
		}
		body, err := a.client.get(ctx, endpoint, a.headers.Clone())
		if err != nil {
			return err
		}
		doc, err := decodeJSONObject(body)
		if err != nil {
			return err
		}
		items, _ := doc["items"].([]any)
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			title := strings.TrimSpace(valueString(item["title"]))
			date := strings.TrimSpace(valueString(item["last_message_at"]))
			excerpt := ""
			if lastMsg, ok := item["last_message"].(map[string]any); ok {
				if msgDate := strings.TrimSpace(valueString(lastMsg["created_at"])); msgDate != "" {
					date = msgDate
				}
				excerpt = strings.TrimSpace(valueString(lastMsg["excerpt"]))
			}
			if title == "" && excerpt == "" {
				continue
			}
			if title == "" {
				title = "站内消息"
			}
			result.MessageUnreadContents = append(result.MessageUnreadContents, []any{title, date, excerpt})
		}
	}
	if result.MessageUnread == 0 && len(result.MessageUnreadContents) > 0 {
		result.MessageUnread = len(result.MessageUnreadContents)
	}
	return nil
}

// RSSCursorKey 返回不暴露凭据的 RSS 游标键；未配置 RSS 时返回空串。
func (a *ColaAdapter) RSSCursorKey() string {
	if a == nil || strings.TrimSpace(a.rssPath) == "" {
		return ""
	}
	digest := sha256.Sum256([]byte("moviepilot:cola-rss:v1\x00" + a.base.String() + "\x00" + a.rssPath))
	return "sha256:" + hex.EncodeToString(digest[:])
}

// FetchRSS 拉取 Cola 站点的 RSS 订阅流（不携带 X-API-Key）。
func (a *ColaAdapter) FetchRSS(ctx context.Context, request RSSRequest) (RSSResponse, error) {
	reqCtx := a.withProxy(ctx)
	if strings.TrimSpace(a.rssPath) == "" {
		return RSSResponse{}, errors.New("Cola 未配置 RSS 地址")
	}
	endpoint, err := resolveColaTrustedURL(a.base, a.rssPath)
	if err != nil {
		return RSSResponse{}, err
	}
	headers := a.downloadHeaders()
	if strings.TrimSpace(request.ETag) != "" {
		headers.Set("If-None-Match", strings.TrimSpace(request.ETag))
	}
	if strings.TrimSpace(request.LastModified) != "" {
		headers.Set("If-Modified-Since", strings.TrimSpace(request.LastModified))
	}
	resp, err := a.client.getResponseLimited(reqCtx, endpoint, headers, a.client.maxBodyBytes)
	if err != nil {
		return RSSResponse{}, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return RSSResponse{
			NotModified:  true,
			ETag:         resp.ETag,
			LastModified: resp.LastModified,
		}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RSSResponse{}, &HTTPStatusError{StatusCode: resp.StatusCode}
	}
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(resp.Body))
	if err != nil {
		return RSSResponse{}, fmt.Errorf("解析 Cola RSS 失败: %w", err)
	}
	limit := request.Limit
	if limit <= 0 || limit > nexusPHPMaxLimit {
		limit = nexusPHPMaxLimit
	}
	items := make([]RSSItem, 0, min(limit, len(feed.Items)))
	for _, entry := range feed.Items {
		if len(items) >= limit {
			break
		}
		if entry == nil {
			continue
		}
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			continue
		}
		downloadURL := ""
		var sizeBytes int64
		for _, enc := range entry.Enclosures {
			if enc != nil && strings.TrimSpace(enc.URL) != "" {
				downloadURL = strings.TrimSpace(enc.URL)
				sizeBytes = valueInt64(enc.Length)
				break
			}
		}
		if downloadURL == "" {
			downloadURL = strings.TrimSpace(entry.Link)
		}
		if downloadURL == "" {
			continue
		}
		if _, err := resolveColaTrustedURL(a.base, downloadURL); err != nil {
			continue
		}
		detailURL := strings.TrimSpace(entry.Link)
		var publishedAt time.Time
		if entry.PublishedParsed != nil {
			publishedAt = entry.PublishedParsed.UTC()
		} else if entry.UpdatedParsed != nil {
			publishedAt = entry.UpdatedParsed.UTC()
		}
		itemKey := RSSItemKey(a.id, entry.GUID, detailURL, downloadURL, title, publishedAt, sizeBytes)
		items = append(items, RSSItem{
			ItemKey: itemKey,
			GUID:    strings.TrimSpace(entry.GUID),
			Resource: Resource{
				SiteID:      a.id,
				Site:        a.name,
				ItemKey:     itemKey,
				Title:       title,
				Description: strings.TrimSpace(entry.Description),
				DetailURL:   detailURL,
				DownloadID:  downloadURL,
				DownloadURL: downloadURL,
				SizeBytes:   sizeBytes,
				PublishedAt: publishedAt,
			},
		})
	}
	return RSSResponse{
		Items:        items,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
	}, nil
}

func colaCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie":
		return "电影"
	case "tv", "variety", "documentary":
		return "电视剧"
	case "anime":
		return "动漫"
	default:
		return ""
	}
}

func colaPromotionFactors(promo map[string]any) (down float64, up float64, freeDate time.Time) {
	down, up = 1.0, 1.0
	if promo == nil {
		return down, up, freeDate
	}
	if rawDown, exists := promo["download_factor"]; exists && rawDown != nil {
		down = userDataFloat(rawDown)
	} else if rawDown, exists := promo["download_ratio"]; exists && rawDown != nil {
		down = userDataFloat(rawDown)
	} else if kind := strings.ToUpper(strings.TrimSpace(valueString(promo["type"]))); kind != "" {
		d, u := colaPromotionKindFactors(kind)
		down, up = d, u
	} else if kind := strings.ToUpper(strings.TrimSpace(valueString(promo["discount"]))); kind != "" {
		d, u := colaPromotionKindFactors(kind)
		down, up = d, u
	}
	if rawUp, exists := promo["upload_factor"]; exists && rawUp != nil {
		up = userDataFloat(rawUp)
	} else if rawUp, exists := promo["upload_ratio"]; exists && rawUp != nil {
		up = userDataFloat(rawUp)
	}
	for _, key := range []string{"ends_at", "end_time", "endTime", "expires_at"} {
		if parsed := parseTime(valueString(promo[key])); !parsed.IsZero() {
			freeDate = parsed
			break
		}
	}
	return down, up, freeDate
}

func colaPromotionKindFactors(kind string) (float64, float64) {
	switch kind {
	case "FREE":
		return 0, 1
	case "2XFREE", "2X_FREE", "_2X_FREE":
		return 0, 2
	case "50%", "HALF", "PERCENT_50":
		return 0.5, 1
	case "2X50%", "2X_PERCENT_50", "_2X_PERCENT_50":
		return 0.5, 2
	case "30%", "PERCENT_70":
		return 0.3, 1
	case "2X", "_2X":
		return 1, 2
	default:
		return 1, 1
	}
}
