package indexer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const mTorrentPageSize = 100

var imdbIDPattern = regexp.MustCompile(`tt\d+`)

// MTorrentAdapter 实现 mTorrent API 搜索、促销解析和临时下载地址兑换。
type MTorrentAdapter struct {
	client   *HTTPClient
	id       int
	name     string
	site     *url.URL
	api      *url.URL
	headers  http.Header
	useProxy bool
}

func NewMTorrentAdapter(client *HTTPClient, id int, name, baseURL string, config map[string]any) (*MTorrentAdapter, error) {
	if client == nil {
		return nil, errors.New("站点 HTTP 客户端不能为空")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "mTorrent"
	}
	site, err := validateBaseURL(baseURL, client.allowPrivate)
	if err != nil {
		return nil, err
	}
	apiURL := configString(config, "api_url")
	if apiURL == "" {
		apiURL = deriveMTorrentAPIURL(site)
	}
	api, err := validateBaseURL(apiURL, client.allowPrivate)
	if err != nil {
		return nil, fmt.Errorf("mTorrent API 地址无效: %w", err)
	}
	apiKey := configString(config, "apikey", "api_key")
	if apiKey == "" {
		return nil, errors.New("mTorrent 未配置 API Key")
	}
	if len(apiKey) > 4096 || strings.ContainsAny(apiKey, "\r\n") {
		return nil, errors.New("mTorrent API Key 无效")
	}
	headers := make(http.Header)
	headers.Set("x-api-key", apiKey)
	headers.Set("Accept", "application/json, text/plain, */*")
	if userAgent := configString(config, "ua", "user_agent"); userAgent != "" {
		if len(userAgent) > 1024 || strings.ContainsAny(userAgent, "\r\n") {
			return nil, errors.New("mTorrent User-Agent 无效")
		}
		headers.Set("User-Agent", userAgent)
	} else {
		headers.Set("User-Agent", defaultSiteUserAgent)
	}
	return &MTorrentAdapter{
		client:   client,
		id:       id,
		name:     name,
		site:     site,
		api:      api,
		headers:  headers,
		useProxy: nexusPHPConfigBool(config, "proxy"),
	}, nil
}

func (a *MTorrentAdapter) withProxy(ctx context.Context) context.Context {
	if a != nil && a.useProxy {
		return WithSiteProxy(ctx, true)
	}
	return ctx
}

func (a *MTorrentAdapter) Name() string           { return a.name }
func (a *MTorrentAdapter) SiteID() int            { return a.id }
func (a *MTorrentAdapter) UseSiteProxy() bool     { return a != nil && a.useProxy }
func (a *MTorrentAdapter) ResolverKind() string   { return "mtorrent" }
func (a *MTorrentAdapter) ResolverVersion() int16 { return downloadResolverVersionV1 }
func (a *MTorrentAdapter) RSSNoCache() bool       { return rssDomainUsesNoCacheKey(a.site) }

func deriveMTorrentAPIURL(site *url.URL) string {
	if site == nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(site.Hostname())), ".")
	if host == "" {
		return ""
	}
	if net.ParseIP(host) != nil {
		return site.Scheme + "://" + site.Host
	}
	if strings.HasPrefix(host, "api.") {
		return site.Scheme + "://" + host
	}
	root := rootDomainHost(host)
	if root == "" {
		root = strings.TrimPrefix(host, "www.")
	}
	return site.Scheme + "://api." + root
}

func rootDomainHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || net.ParseIP(host) != nil {
		return host
	}
	labels := strings.Split(host, ".")
	if len(labels) <= 2 {
		return host
	}
	lastTwo := labels[len(labels)-2] + "." + labels[len(labels)-1]
	switch lastTwo {
	case "co.uk", "org.uk", "ac.uk", "com.cn", "net.cn", "org.cn", "gov.cn", "edu.cn",
		"com.tw", "org.tw", "com.hk", "org.hk", "co.jp", "ne.jp", "or.jp", "com.au", "com.sg":
		if len(labels) >= 3 {
			return strings.Join(labels[len(labels)-3:], ".")
		}
	}
	return lastTwo
}

func mTorrentRequestCategories(categories []string) []any {
	if len(categories) == 0 {
		return []any{}
	}
	seen := make(map[string]struct{}, len(categories))
	out := make([]any, 0, len(categories))
	add := func(id string) {
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, raw := range categories {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" {
			continue
		}
		if validNumericID(tok) {
			add(tok)
			continue
		}
		switch tok {
		case "movie", "movies", "电影":
			for _, id := range []string{"401", "419", "420", "421", "439"} {
				add(id)
			}
		case "tv", "电视剧":
			for _, id := range []string{"402", "403", "435", "438"} {
				add(id)
			}
		case "anime", "动漫", "动画":
			add("405")
		case "doc", "documentary", "纪录片":
			add("404")
		}
	}
	return out
}

func (a *MTorrentAdapter) Search(ctx context.Context, query Query) ([]Resource, error) {
	if query.Page < 0 {
		query.Page = 0
	}
	limit := min(max(query.Limit, 1), mTorrentPageSize)
	keyword := strings.TrimSpace(query.Keyword)
	if strings.HasPrefix(strings.ToLower(keyword), "tt") {
		keyword = "https://www.imdb.com/title/" + keyword
	}
	endpoint, err := resolveSiteURL(a.api, "/api/torrent/search")
	if err != nil {
		return nil, err
	}
	body, err := a.client.postJSON(a.withProxy(ctx), endpoint, a.headers.Clone(), map[string]any{
		"keyword": keyword, "categories": mTorrentRequestCategories(query.Categories), "pageNumber": query.Page + 1, "pageSize": limit, "visible": 1,
	})
	if err != nil {
		return nil, err
	}
	document, err := decodeJSONObject(body)
	if err != nil {
		return nil, err
	}
	// 对齐 Neo ae68bf7d：兼容整数 0（Cola）与字符串 "0"（M-Team），业务失败不能被当作空结果。
	if code, hasCode := document["code"]; hasCode && !probeZero(code) {
		msg := strings.TrimSpace(valueString(document["message"]))
		if msg == "" {
			msg = "mTorrent 搜索接口未返回成功状态"
		}
		return nil, errors.New(msg)
	}
	items, ok := lookupJSON(document, "data.data").([]any)
	if !ok {
		return nil, errors.New("mTorrent 搜索结果不是数组")
	}
	resources := make([]Resource, 0, min(limit, len(items)))
	for _, raw := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		resourceID := strings.TrimSpace(valueString(item["id"]))
		title := strings.TrimSpace(valueString(item["name"]))
		if title == "" || !validNumericID(resourceID) {
			continue
		}
		status, _ := item["status"].(map[string]any)
		downFactor, upFactor := mTorrentFactors(valueString(status["discount"]))
		freeDate := parseTime(valueString(status["discountEndTime"]))
		if promotion, ok := status["promotionRule"].(map[string]any); ok {
			downFactor, _ = mTorrentFactors(valueString(promotion["discount"]))
			if parsed := parseTime(valueString(promotion["endTime"])); !parsed.IsZero() {
				freeDate = parsed
			}
		}
		if mall, ok := status["mallSingleFree"].(map[string]any); ok && strings.EqualFold(valueString(mall["status"]), "ONGOING") {
			downFactor = 0
			if parsed := parseTime(valueString(mall["endDate"])); !parsed.IsZero() {
				freeDate = parsed
			}
		}
		detail, _ := resolveSiteURL(a.site, "/detail/"+url.PathEscape(resourceID))
		rawCatID := strings.TrimSpace(valueString(item["category"]))
		resources = append(resources, Resource{
			SiteID: a.id, Title: title, Description: strings.TrimSpace(valueString(item["smallDescr"])),
			DetailURL: detail, TorrentID: resourceID, DownloadID: resourceID,
			DownloadURL: fmt.Sprintf("/api/v1/resource/download/%d/%s", a.id, resourceID),
			SizeBytes:   valueInt64(item["size"]), Seeders: valueInt(status["seeders"]), Peers: valueInt(status["leechers"]),
			Grabs: valueInt(status["timesCompleted"]), PublishedAt: parseTime(valueString(item["createdDate"])),
			FreeDate: freeDate, IMDBID: imdbIDPattern.FindString(valueString(item["imdb"])), Labels: stringList(item["labelsNew"], 64),
			Category: mTorrentCategory(rawCatID), CategoryID: rawCatID, DownloadVolumeFactor: &downFactor, UploadVolumeFactor: &upFactor,
		})
		if len(resources) == limit {
			break
		}
	}
	return resources, nil
}

func (a *MTorrentAdapter) ResolveDownload(ctx context.Context, resourceID string) (ResolvedDownload, error) {
	if !validNumericID(resourceID) {
		return ResolvedDownload{}, errors.New("mTorrent 种子 ID 无效")
	}
	endpoint, err := resolveSiteURL(a.api, "/api/torrent/genDlToken?id="+url.QueryEscape(resourceID))
	if err != nil {
		return ResolvedDownload{}, err
	}
	reqCtx := a.withProxy(ctx)
	body, err := a.client.postJSON(reqCtx, endpoint, a.headers.Clone(), map[string]any{"id": resourceID})
	if err != nil {
		return ResolvedDownload{}, err
	}
	document, err := decodeJSONObject(body)
	if err != nil {
		return ResolvedDownload{}, err
	}
	if code, hasCode := document["code"]; hasCode && !probeZero(code) {
		msg := strings.TrimSpace(valueString(document["message"]))
		if msg == "" {
			msg = "mTorrent 获取下载链接失败"
		}
		return ResolvedDownload{}, errors.New(msg)
	}
	downloadURL := strings.TrimSpace(valueString(document["data"]))
	if downloadURL == "" || len(downloadURL) > 8192 {
		return ResolvedDownload{}, errors.New("mTorrent 下载地址无效")
	}
	resolved, err := resolveSiteURL(a.api, downloadURL)
	if err != nil {
		return ResolvedDownload{}, errors.New("mTorrent 下载地址不受信任")
	}
	// 对齐 V2/Neo 及 Cola 契约：第二阶段下载临时凭据 URL 仅凭票访问，不携带 x-api-key / Cookie / Authorization，
	// 避免站点将非兼容面下载路径上的 x-api-key 判为 403 api_key_scope_denied。
	downloadHeaders := make(http.Header)
	if ua := a.headers.Get("User-Agent"); ua != "" {
		downloadHeaders.Set("User-Agent", ua)
	}
	torrent, err := a.client.get(reqCtx, resolved, downloadHeaders)
	if err != nil {
		return ResolvedDownload{}, err
	}
	return ResolvedDownload{Body: torrent, ContentType: "application/x-bittorrent", Filename: resourceID + ".torrent"}, nil
}

func mTorrentFactors(discount string) (float64, float64) {
	down, up := 1.0, 1.0
	switch strings.ToUpper(discount) {
	case "FREE", "_2X_FREE":
		down = 0
	case "PERCENT_50", "_2X_PERCENT_50":
		down = 0.5
	case "PERCENT_70":
		down = 0.3
	}
	switch strings.ToUpper(discount) {
	case "_2X", "_2X_FREE", "_2X_PERCENT_50":
		up = 2
	}
	return down, up
}

func mTorrentCategory(value string) string {
	for _, category := range []string{"401", "419", "420", "421", "439", "405", "404"} {
		if value == category {
			return "电影"
		}
	}
	for _, category := range []string{"403", "402", "435", "438"} {
		if value == category {
			return "电视剧"
		}
	}
	return "未知"
}

func stringList(value any, limit int) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, min(limit, len(items)))
	for _, item := range items {
		text := strings.TrimSpace(valueString(item))
		if text != "" && len(result) < limit {
			result = append(result, text)
		}
	}
	return result
}
