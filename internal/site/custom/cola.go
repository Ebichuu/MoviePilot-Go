package custom

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

const (
	colaDefaultPageSize = 50
	colaMaxPageSize     = 100
	colaSeedingPageSize = 100
	colaMaxSeedingPages = 200
)

// ColaDriver 实现 ColaPT（可乐，站点 138）原生 Open API（/api/v1/*，X-API-Key 认证）：
// 搜索、两阶段签名下载、连通性测试、用户数据（含做种详情与未读站内信）及可选 RSS 拉取。
type ColaDriver struct{}

var _ service.Driver = (*ColaDriver)(nil)

func (d *ColaDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "colapt")
}

// colaBaseURL 规范化可乐主站地址：若用户误填 api.colapt.com，自动规范到 www.colapt.com 以访问 /api/v1/*。
func colaBaseURL(ms site.MergedSite) string {
	raw := strings.TrimSpace(ms.EffectiveURL())
	if raw == "" {
		return "https://www.colapt.com/"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	if strings.EqualFold(parsed.Hostname(), "api.colapt.com") {
		normalized := *parsed
		normalized.Host = "www.colapt.com"
		return normalized.String()
	}
	return raw
}

// colaAPIRequest 构造携带 X-API-Key 的可乐 Open API 请求，不携带 Cookie / Authorization / Origin。
func colaAPIRequest(ms site.MergedSite, method, pathOrURL string, query url.Values) transport.Request {
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	return transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         colaBaseURL(ms),
		PathOrURL:       pathOrURL,
		Method:          method,
		Query:           query,
		Headers:         headers,
		APIKey:          ms.Setting.APIKey,
		APIKeyHeader:    "X-API-Key",
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         time.Duration(ms.Setting.Timeout) * time.Second,
		RateLimit:       ms.EffectiveRateLimit(),
		BypassAuthCheck: true,
	}
}

// colaAnonymousRequest 构造不携带任何凭据的下载/RSS 请求（供签名下载链接与 RSS 订阅流使用）。
func colaAnonymousRequest(ms site.MergedSite, targetURL string, extraHeaders http.Header) transport.Request {
	headers := make(http.Header)
	for k, vals := range extraHeaders {
		for _, v := range vals {
			headers.Add(k, v)
		}
	}
	return transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         colaBaseURL(ms),
		PathOrURL:       targetURL,
		Method:          http.MethodGet,
		Headers:         headers,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         time.Duration(ms.Setting.Timeout) * time.Second,
		RateLimit:       ms.EffectiveRateLimit(),
		BypassAuthCheck: true,
	}
}

func (d *ColaDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusMissingConfig,
			Message: "ColaPT 未配置 API Key",
		}, errors.New("未配置 API Key")
	}
	if page < 0 {
		page = 0
	}
	params := url.Values{}
	params.Set("view", "torrents")
	params.Set("sort", "latest")
	params.Set("page", strconv.Itoa(page+1))
	params.Set("page_size", strconv.Itoa(colaDefaultPageSize))

	kw := strings.TrimSpace(keyword)
	imdb := engine.ExtractIMDbID(strings.TrimSpace(imdbID))
	if imdb == "" && kw != "" {
		if extracted := engine.ExtractIMDbID(kw); extracted != "" && strings.EqualFold(kw, extracted) {
			imdb = extracted
		}
	}
	if imdb != "" {
		params.Set("imdb_id", imdb)
	} else if kw != "" {
		params.Set("q", kw)
	}

	req := colaAPIRequest(ms, http.MethodGet, "/api/v1/media", params)
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		st, msg := colaClassifyError(resp, ms.Setting.APIKey)
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  st,
			Message: msg,
		}, errors.New(msg)
	}

	doc, err := decodeColaJSONObject(resp.Body)
	if err != nil {
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusParseError,
			Message: err.Error(),
		}, err
	}
	items, ok := doc["items"].([]any)
	if !ok {
		err := errors.New("ColaPT 搜索结果不是数组")
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusParseError,
			Message: err.Error(),
		}, err
	}

	baseURL := colaBaseURL(ms)
	resources := make([]site.Resource, 0, len(items))
	for _, rawGroup := range items {
		if err := ctx.Err(); err != nil {
			return site.SiteResult{
				SiteID:  ms.Setting.SiteID,
				Site:    ms.EffectiveName(),
				Status:  site.StatusNetworkError,
				Message: err.Error(),
			}, err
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
			resourceID := strings.TrimSpace(engine.ValueString(ver["id"]))
			title := strings.TrimSpace(engine.ValueString(ver["release_name"]))
			if title == "" || !colaValidNumericID(resourceID) {
				continue
			}
			desc := strings.TrimSpace(engine.ValueString(ver["subtitle"]))
			if desc == "" && mediaObj != nil {
				mediaTitle := strings.TrimSpace(engine.ValueString(mediaObj["title"]))
				mediaYear := strings.TrimSpace(engine.ValueString(mediaObj["year"]))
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
			detailURL := schemas.ResolveAbsoluteURL(baseURL, "/torrents/"+url.PathEscape(resourceID))
			itemIMDb := ""
			category := ""
			categoryID := ""
			if mediaObj != nil {
				itemIMDb = engine.ExtractIMDbID(engine.ValueString(mediaObj["imdb_id"]))
				categoryID = strings.TrimSpace(engine.ValueString(mediaObj["category"]))
				category = colaCategory(categoryID)
			}
			resources = append(resources, site.Resource{
				SiteID:               ms.Setting.SiteID,
				Site:                 ms.EffectiveName(),
				Title:                title,
				Description:          desc,
				DetailURL:            detailURL,
				TorrentID:            resourceID,
				DownloadID:           resourceID,
				DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, resourceID),
				SizeBytes:            engine.ValueInt64(ver["size_bytes"]),
				Seeders:              engine.ValueInt(ver["seeders"]),
				Peers:                engine.ValueInt(ver["leechers"]),
				Grabs:                engine.ValueInt(ver["completions"]),
				PublishedAt:          engine.ParseTime(engine.ValueString(ver["published_at"])),
				FreeDate:             freeDate,
				IMDBID:               itemIMDb,
				Labels:               engine.StringList(ver["tags"], 64),
				Category:             category,
				CategoryID:           categoryID,
				DownloadVolumeFactor: schemas.FloatPtr(downFactor),
				UploadVolumeFactor:   schemas.FloatPtr(upFactor),
			})
		}
	}

	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{
		SiteID:    ms.Setting.SiteID,
		Site:      ms.EffectiveName(),
		Status:    st,
		Resources: resources,
	}, nil
}

// FetchRSS 拉取 ColaPT 的 RSS 订阅流（不携带 X-API-Key / Cookie / Authorization）。
func (d *ColaDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	rssURL := strings.TrimSpace(req.RSSURL)
	if rssURL == "" {
		rssURL = strings.TrimSpace(ms.Setting.RSSURL)
	}
	if rssURL == "" {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusMissingConfig,
			Message: "ColaPT 未配置 RSS 地址",
		}, errors.New("ColaPT 未配置 RSS 地址")
	}
	endpoint, err := resolveColaTrustedURL(colaBaseURL(ms), rssURL)
	if err != nil {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusNetworkError,
			Message: err.Error(),
		}, err
	}
	headers := make(http.Header)
	headers.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml, */*")
	if strings.TrimSpace(req.ETag) != "" {
		headers.Set("If-None-Match", strings.TrimSpace(req.ETag))
	}
	if strings.TrimSpace(req.LastModified) != "" {
		headers.Set("If-Modified-Since", strings.TrimSpace(req.LastModified))
	}

	resp := tr.Do(ctx, colaAnonymousRequest(ms, endpoint, headers))
	if resp.StatusCode == http.StatusNotModified {
		return site.RSSResult{
			SiteID:       ms.Setting.SiteID,
			Site:         ms.EffectiveName(),
			Status:       site.StatusOK,
			NotModified:  true,
			NoCache:      true,
			ETag:         resp.ETag,
			LastModified: resp.LastModified,
			CursorKey:    service.RSSCursorKey(ms.Setting.SiteID, rssURL),
		}, nil
	}
	if resp.Status.IsFailure() {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  resp.Status,
			Message: resp.Message,
		}, resp.Err
	}
	rawItems, err := engine.ParseRSSFeed(ms.Setting.SiteID, ms.EffectiveName(), resp.Body, req.Limit)
	if err != nil {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusParseError,
			Message: err.Error(),
		}, err
	}
	baseURL := colaBaseURL(ms)
	items := make([]site.RSSItem, 0, len(rawItems))
	for _, it := range rawItems {
		dlURL := strings.TrimSpace(it.Resource.DownloadURL)
		if dlURL == "" {
			continue
		}
		if _, trustErr := resolveColaTrustedURL(baseURL, dlURL); trustErr != nil {
			continue
		}
		if it.Resource.DownloadID == "" {
			it.Resource.DownloadID = dlURL
		}
		items = append(items, it)
	}
	st := site.StatusOK
	if len(items) == 0 {
		st = site.StatusEmpty
	}
	return site.RSSResult{
		SiteID:       ms.Setting.SiteID,
		Site:         ms.EffectiveName(),
		Status:       st,
		NoCache:      true,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		CursorKey:    service.RSSCursorKey(ms.Setting.SiteID, rssURL),
		Items:        items,
	}, nil
}

// Download 对数字种子 ID 执行两阶段签名下载（POST /api/v1/torrents/{id}/download-links → 无凭据下载 .torrent）；
// 若传入的是 RSS 签名直链则校验主域后无凭据直接下载。
func (d *ColaDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	rid := strings.TrimSpace(ref.DownloadID)
	if rid == "" {
		rid = strings.TrimSpace(ref.TorrentID)
	}
	if rid == "" {
		rid = strings.TrimSpace(ref.DownloadURL)
	}
	if rid == "" {
		return site.TorrentFile{}, errors.New("ColaPT 种子标识为空")
	}
	baseURL := colaBaseURL(ms)
	if !colaValidNumericID(rid) {
		resolved, err := resolveColaTrustedURL(baseURL, rid)
		if err != nil {
			return site.TorrentFile{}, errors.New("ColaPT 种子下载地址无效")
		}
		dlResp := tr.Do(ctx, colaAnonymousRequest(ms, resolved, nil))
		if dlResp.Status.IsFailure() {
			return site.TorrentFile{}, errors.New(dlResp.Message)
		}
		return site.TorrentFile{
			Body:        dlResp.Body,
			ContentType: "application/x-bittorrent",
			Filename:    "cola.torrent",
		}, nil
	}

	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return site.TorrentFile{}, errors.New("ColaPT 未配置 API Key")
	}
	req := colaAPIRequest(ms, http.MethodPost, "/api/v1/torrents/"+url.PathEscape(rid)+"/download-links", nil)
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		_, msg := colaClassifyError(resp, ms.Setting.APIKey)
		return site.TorrentFile{}, errors.New(msg)
	}
	doc, err := decodeColaJSONObject(resp.Body)
	if err != nil {
		return site.TorrentFile{}, err
	}
	downloadURL := strings.TrimSpace(engine.ValueString(doc["download_url"]))
	if downloadURL == "" || len(downloadURL) > 8192 {
		return site.TorrentFile{}, errors.New("ColaPT 下载地址无效")
	}
	resolved, err := resolveColaTrustedURL(baseURL, downloadURL)
	if err != nil {
		return site.TorrentFile{}, errors.New("ColaPT 下载地址不受信任")
	}
	// 第二阶段签名下载 URL 独立鉴权，绝不携带 X-API-Key / Cookie / Authorization。
	dlResp := tr.Do(ctx, colaAnonymousRequest(ms, resolved, nil))
	if dlResp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(dlResp.Message)
	}
	return site.TorrentFile{
		Body:        dlResp.Body,
		ContentType: "application/x-bittorrent",
		Filename:    rid + ".torrent",
	}, nil
}

// UserData 通过 /api/v1/me/stats、/api/v1/me/seeding 与 /api/v1/me/conversations
// 获取精确的计费流量、分享率、做种详情与未读站内信。
func (d *ColaDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := schemas.NewUserDataResult(ms)
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		data.Status = site.StatusMissingConfig
		data.ErrMsg = schemas.StrPtr("ColaPT 未配置 API Key")
		return data, errors.New("未配置 API Key")
	}

	resp := tr.Do(ctx, colaAPIRequest(ms, http.MethodGet, "/api/v1/me/stats", nil))
	if resp.Status.IsFailure() {
		st, msg := colaClassifyError(resp, ms.Setting.APIKey)
		data.Status = st
		data.ErrMsg = schemas.StrPtr(msg)
		return data, errors.New(msg)
	}
	stats, err := decodeColaJSONObject(resp.Body)
	if err != nil {
		data.Status = site.StatusParseError
		data.ErrMsg = schemas.StrPtr(err.Error())
		return data, err
	}

	if user, ok := stats["user"].(map[string]any); ok {
		if uid := strings.TrimSpace(engine.ValueString(user["id"])); uid != "" {
			data.UserID = uid
		}
		if uname := strings.TrimSpace(engine.ValueString(user["username"])); uname != "" {
			data.Username = schemas.StrPtr(uname)
		}
	}
	if level := strings.TrimSpace(engine.ValueString(stats["class_name"])); level != "" {
		data.UserLevel = schemas.StrPtr(level)
	}
	if joined := strings.TrimSpace(engine.ValueString(stats["joined_at"])); joined != "" {
		if parsed := engine.ParseTime(joined); !parsed.IsZero() {
			data.JoinAt = schemas.StrPtr(parsed.In(schemas.UserDataLocation()).Format("2006-01-02 15:04:05"))
		} else {
			data.JoinAt = schemas.StrPtr(joined)
		}
	}
	data.Upload = engine.ValueInt64(stats["billed_uploaded_bytes"])
	if data.Upload == 0 && stats["raw_uploaded_bytes"] != nil {
		data.Upload = engine.ValueInt64(stats["raw_uploaded_bytes"])
	}
	data.Download = engine.ValueInt64(stats["billed_downloaded_bytes"])

	rawRatio, hasRatio := stats["ratio"]
	if !hasRatio || rawRatio == nil || strings.TrimSpace(engine.ValueString(rawRatio)) == "" {
		data.Ratio = 0
		data.RatioNull = true
	} else {
		data.Ratio = engine.ValueFloat(rawRatio, 0)
	}
	data.Bonus = engine.ValueFloat(stats["points_balance"], 0)
	data.Seeding = engine.ValueInt64(stats["seeding"])
	data.SeedingSize = engine.ValueInt64(stats["seeding_bytes"])
	data.Leeching = engine.ValueInt64(stats["leeching"])
	data.MessageUnread = engine.ValueInt(stats["unread_messages"])

	if err := d.fetchColaSeeding(ctx, tr, ms, &data); err != nil && ctx.Err() != nil {
		return data, err
	}
	if data.MessageUnread > 0 {
		if err := d.fetchColaUnreadConversations(ctx, tr, ms, &data); err != nil && ctx.Err() != nil {
			return data, err
		}
	}
	return data, nil
}

func (d *ColaDriver) fetchColaSeeding(ctx context.Context, tr *transport.Transport, ms site.MergedSite, result *site.UserDataResult) error {
	var collected [][]int64
	var totalSize int64
	for page := 1; page <= colaMaxSeedingPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		params := url.Values{}
		params.Set("page", strconv.Itoa(page))
		params.Set("page_size", strconv.Itoa(colaSeedingPageSize))
		resp := tr.Do(ctx, colaAPIRequest(ms, http.MethodGet, "/api/v1/me/seeding", params))
		if resp.Status.IsFailure() {
			return resp.Err
		}
		doc, err := decodeColaJSONObject(resp.Body)
		if err != nil {
			return err
		}
		items, _ := doc["items"].([]any)
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			size := engine.ValueInt64(item["size_bytes"])
			seeders := engine.ValueInt64(item["seeders"])
			collected = append(collected, []int64{seeders, size})
			totalSize += size
		}
		totalPages := engine.ValueInt(doc["total_pages"])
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

func (d *ColaDriver) fetchColaUnreadConversations(ctx context.Context, tr *transport.Transport, ms site.MergedSite, result *site.UserDataResult) error {
	for _, tab := range []string{"personal", "system"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		params := url.Values{}
		params.Set("unread", "true")
		params.Set("page", "1")
		params.Set("page_size", "50")
		params.Set("tab", tab)
		resp := tr.Do(ctx, colaAPIRequest(ms, http.MethodGet, "/api/v1/me/conversations", params))
		if resp.Status.IsFailure() {
			return resp.Err
		}
		doc, err := decodeColaJSONObject(resp.Body)
		if err != nil {
			return err
		}
		items, _ := doc["items"].([]any)
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			title := strings.TrimSpace(engine.ValueString(item["title"]))
			date := strings.TrimSpace(engine.ValueString(item["last_message_at"]))
			excerpt := ""
			if lastMsg, ok := item["last_message"].(map[string]any); ok {
				if msgDate := strings.TrimSpace(engine.ValueString(lastMsg["created_at"])); msgDate != "" {
					date = msgDate
				}
				excerpt = strings.TrimSpace(engine.ValueString(lastMsg["excerpt"]))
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

// Test 通过 GET /api/v1/me/stats（Scope: read）验证 ColaPT API Key 与连通性。
func (d *ColaDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		msg := "ColaPT 未配置 API Key"
		return site.TestResult{
			SiteID:     ms.Setting.SiteID,
			Site:       ms.EffectiveName(),
			Status:     site.StatusMissingConfig,
			Message:    msg,
			Recordable: false,
		}, errors.New(msg)
	}
	req := colaAPIRequest(ms, http.MethodGet, "/api/v1/me/stats", nil)
	req.SkipPauseCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		st, msg := colaClassifyError(resp, ms.Setting.APIKey)
		return site.TestResult{
			SiteID:     ms.Setting.SiteID,
			Site:       ms.EffectiveName(),
			Status:     st,
			Message:    msg,
			Recordable: true,
		}, errors.New(msg)
	}
	doc, err := decodeColaJSONObject(resp.Body)
	if err != nil {
		return site.TestResult{
			SiteID:     ms.Setting.SiteID,
			Site:       ms.EffectiveName(),
			Status:     site.StatusParseError,
			Message:    err.Error(),
			Recordable: true,
		}, err
	}
	if _, ok := doc["user"].(map[string]any); !ok {
		msg := "ColaPT 返回的用户数据格式异常"
		return site.TestResult{
			SiteID:     ms.Setting.SiteID,
			Site:       ms.EffectiveName(),
			Status:     site.StatusParseError,
			Message:    msg,
			Recordable: true,
		}, errors.New(msg)
	}
	return site.TestResult{
		SiteID:     ms.Setting.SiteID,
		Site:       ms.EffectiveName(),
		Success:    true,
		Status:     site.StatusOK,
		Message:    "连接成功",
		Recordable: true,
	}, nil
}

func (d *ColaDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	res, err := d.Test(ctx, tr, ms)
	if err != nil || !res.Success {
		return site.CheckInResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  res.Status,
			Message: res.Message,
		}, err
	}
	return site.CheckInResult{
		SiteID:  ms.Setting.SiteID,
		Site:    ms.EffectiveName(),
		Signed:  true,
		Status:  site.StatusOK,
		Message: "ColaPT 保活签到成功",
	}, nil
}

func (d *ColaDriver) RenewCookie(_ context.Context, _ *transport.Transport, _ site.MergedSite, _ site.Credentials) (string, error) {
	return "", errors.New("ColaPT 使用 API Key 认证，无需刷新 Cookie")
}

func (d *ColaDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if strings.TrimSpace(cred.APIKey) != "" {
		ms.Setting.APIKey = strings.TrimSpace(cred.APIKey)
	}
	return d.Test(ctx, tr, ms)
}

func decodeColaJSONObject(body []byte) (map[string]any, error) {
	raw, err := engine.DecodeJSON(body)
	if err != nil {
		return nil, err
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("ColaPT 返回的 JSON 不是对象")
	}
	return obj, nil
}

func colaClassifyError(resp transport.Response, apiKey string) (site.Status, string) {
	if resp.Status == site.StatusCloudflare {
		return site.StatusCloudflare, "站点被 Cloudflare 拦截（HTTP 403），请开启站点代理或配置浏览器 UA"
	}
	if doc, err := decodeColaJSONObject(resp.Body); err == nil {
		if nested, ok := doc["error"].(map[string]any); ok {
			code := strings.ToLower(strings.TrimSpace(engine.ValueString(nested["code"])))
			msg := strings.TrimSpace(transport.RedactString(engine.ValueString(nested["message"]), apiKey))
			switch code {
			case "invalid_credentials":
				return site.StatusNeedLogin, "API Key 无效或已吊销，请在可乐「Key 管理 → API Key」重新生成"
			case "authentication_required":
				return site.StatusNeedLogin, "API Key 未生效（authentication_required）"
			case "api_key_scope_denied":
				return site.StatusNeedLogin, "API Key 缺少「读取（read）」或「下载（download）」权限，请在可乐 Key 设置中勾选"
			case "permission_denied":
				return site.StatusNeedLogin, "当前账号缺少访问权限（permission_denied）"
			case "origin_denied":
				return site.StatusNeedLogin, "站点拒绝请求来源（origin_denied）"
			case "rate_limited":
				return site.StatusRateLimited, "触发可乐接口频率限制（HTTP 429），请稍后再试"
			}
			if msg != "" {
				return resp.Status, "可乐接口错误：" + msg
			}
			if code != "" {
				return resp.Status, "可乐接口错误（" + code + "）"
			}
		}
	}
	if resp.Message != "" {
		return resp.Status, resp.Message
	}
	if resp.Err != nil {
		return resp.Status, transport.RedactString(resp.Err.Error(), apiKey)
	}
	return resp.Status, fmt.Sprintf("ColaPT 请求失败（HTTP %d）", resp.StatusCode)
}

func colaValidNumericID(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// resolveColaTrustedURL 允许同源及同一可乐主域（colapt.com / *.colapt.com）的签名下载与 RSS 地址。
func resolveColaTrustedURL(baseURL, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("ColaPT 链接为空")
	}
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.Host == "" {
		return "", errors.New("ColaPT 站点地址无效")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return "", errors.New("ColaPT 链接无效")
	}
	if !parsed.IsAbs() {
		return base.ResolveReference(parsed).String(), nil
	}
	if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return "", errors.New("ColaPT 链接协议不受支持")
	}
	baseRoot := colaRootHost(base.Hostname())
	targetRoot := colaRootHost(parsed.Hostname())
	if baseRoot == "" || baseRoot != targetRoot {
		return "", errors.New("ColaPT 链接跳转到不同主域被拒绝")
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
		down = engine.ValueFloat(rawDown, 1.0)
	} else if rawDown, exists := promo["download_ratio"]; exists && rawDown != nil {
		down = engine.ValueFloat(rawDown, 1.0)
	} else if kind := strings.ToUpper(strings.TrimSpace(engine.ValueString(promo["type"]))); kind != "" {
		down, up = colaPromotionKindFactors(kind)
	} else if kind := strings.ToUpper(strings.TrimSpace(engine.ValueString(promo["discount"]))); kind != "" {
		down, up = colaPromotionKindFactors(kind)
	}
	if rawUp, exists := promo["upload_factor"]; exists && rawUp != nil {
		up = engine.ValueFloat(rawUp, up)
	} else if rawUp, exists := promo["upload_ratio"]; exists && rawUp != nil {
		up = engine.ValueFloat(rawUp, up)
	}
	for _, key := range []string{"ends_at", "end_time", "endTime", "expires_at"} {
		if parsed := engine.ParseTime(engine.ValueString(promo[key])); !parsed.IsZero() {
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
