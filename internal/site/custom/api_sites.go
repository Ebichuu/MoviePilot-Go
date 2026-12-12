package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// ---------------------------------------------------------------------------
// Rousi (86) - Bearer Passkey API v1
// ---------------------------------------------------------------------------

type RousiDriver struct {
	schemas.GenericHTMLDriver
}

func (d *RousiDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "rousipro")
}

func rousiAuthKey(ms site.MergedSite) string {
	if s := strings.TrimSpace(ms.Setting.APIKey); s != "" {
		return s
	}
	return strings.TrimSpace(ms.Setting.Passkey)
}

func (d *RousiDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	key := rousiAuthKey(ms)
	if key == "" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "Rousi 未配置 Passkey/API Key"}, errors.New("未配置 Passkey")
	}
	q := url.Values{
		"page":      {strconv.Itoa(page + 1)},
		"page_size": {"100"},
	}
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		kw = strings.TrimSpace(imdbID)
	}
	if kw != "" {
		q.Set("keyword", kw)
	}
	req := schemas.BaseRequest(ms, "/api/v1/torrents")
	req.Query = q
	req.Headers = http.Header{"Authorization": []string{"Bearer " + key}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	if engine.ValueString(engine.LookupJSON(doc, "code")) != "0" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "Rousi API 鉴权失败"}, errors.New("Rousi API 返回失败")
	}
	items, _ := engine.LookupJSON(doc, "data.torrents").([]any)
	var resources []site.Resource
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(item["title"]))
		if rid == "" || title == "" {
			continue
		}
		downFactor, upFactor := 1.0, 1.0
		var freeDate = engine.ParseTime("")
		if promo, ok := item["promotion"].(map[string]any); ok && engine.ValueBool(promo["is_active"]) {
			downFactor = engine.ValueFloat(promo["down_multiplier"], 1)
			upFactor = engine.ValueFloat(promo["up_multiplier"], 1)
			freeDate = engine.ParseTime(engine.ValueString(promo["until"]))
		}
		uuid := strings.TrimSpace(engine.ValueString(item["uuid"]))
		detail := ""
		if uuid != "" {
			detail = schemas.ResolveAbsoluteURL(ms.EffectiveURL(), "/torrent/"+url.PathEscape(uuid))
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["subtitle"])),
			DetailURL:            detail,
			DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, rid),
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(item["seeders"]),
			Peers:                engine.ValueInt(item["leechers"]),
			Grabs:                engine.ValueInt(item["downloads"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["created_at"])),
			FreeDate:             freeDate,
			DownloadVolumeFactor: schemas.FloatPtr(downFactor),
			UploadVolumeFactor:   schemas.FloatPtr(upFactor),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *RousiDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	rid := strings.TrimSpace(ref.DownloadID)
	if rid == "" {
		return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
	}
	key := rousiAuthKey(ms)
	req := schemas.BaseRequest(ms, "/api/v1/torrents/"+url.PathEscape(rid))
	req.Headers = http.Header{"Authorization": []string{"Bearer " + key}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(resp.Message)
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.TorrentFile{}, err
	}
	dlURL := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "data.download_url")))
	if dlURL == "" {
		return site.TorrentFile{}, errors.New("Rousi 下载地址为空")
	}
	dlReq := schemas.BaseRequest(ms, dlURL)
	dlReq.Headers = http.Header{"Authorization": []string{"Bearer " + key}}
	dlReq.APIKey = ""
	dlReq.BypassAuthCheck = true
	dlResp := tr.Do(ctx, dlReq)
	if dlResp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(dlResp.Message)
	}
	return site.TorrentFile{Body: dlResp.Body, ContentType: "application/x-bittorrent", Filename: rid + ".torrent"}, nil
}

func (d *RousiDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	key := rousiAuthKey(ms)
	if key == "" {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "缺少 Passkey"}, errors.New("缺少 Passkey")
	}
	req := schemas.BaseRequest(ms, "/api/v1/profile")
	req.Headers = http.Header{"Authorization": []string{"Bearer " + key}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error(), Recordable: true}, err
	}
	if engine.ValueString(engine.LookupJSON(doc, "code")) != "0" {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "Passkey 无效", Recordable: true}, errors.New("Passkey 无效")
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *RousiDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if cred.Passkey != "" {
		ms.Setting.Passkey = cred.Passkey
	}
	if cred.APIKey != "" {
		ms.Setting.APIKey = cred.APIKey
	}
	return d.Test(ctx, tr, ms)
}

// ---------------------------------------------------------------------------
// YemaPT (97) - OpenAPI AuthKey
// ---------------------------------------------------------------------------

type YemaDriver struct {
	schemas.GenericHTMLDriver
}

func (d *YemaDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "yemapt")
}

func (d *YemaDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "YemaPT 未配置 API AuthKey"}, errors.New("未配置 API AuthKey")
	}
	bodyMap := map[string]any{
		"pageParam": map[string]any{"current": page + 1, "pageSize": 40},
		"sorter":    map[string]any{},
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		bodyMap["keyword"] = kw
	} else if imdb := strings.TrimSpace(imdbID); imdb != "" {
		bodyMap["keyword"] = imdb
	}
	rawBody, _ := json.Marshal(bodyMap)
	req := schemas.BaseRequest(ms, "/openApi/torrent/fetchOpenTorrentList.json")
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = rawBody
	req.Headers = http.Header{"Authorization": []string{ms.Setting.APIKey}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	if !engine.ValueBool(engine.LookupJSON(doc, "success")) {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "YemaPT API 返回失败"}, errors.New("YemaPT API 返回失败")
	}
	items, _ := engine.LookupJSON(doc, "data").([]any)
	var resources []site.Resource
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(item["showName"]))
		if rid == "" || title == "" {
			continue
		}
		downFactor := 1.0
		switch strings.ToUpper(engine.ValueString(item["downloadPromotion"])) {
		case "FREE":
			downFactor = 0
		case "HALF":
			downFactor = 0.5
		case "THIRTY_PERCENT":
			downFactor = 0.3
		}
		upFactor := 1.0
		if strings.EqualFold(engine.ValueString(item["uploadPromotion"]), "DOUBLE") {
			upFactor = 2
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["shortDesc"])),
			DetailURL:            schemas.ResolveAbsoluteURL(ms.EffectiveURL(), "/#/torrent/detail/"+url.PathEscape(rid)+"/"),
			DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, url.PathEscape(rid)),
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(item["fileSize"]),
			Seeders:              engine.ValueInt(item["seedNum"]),
			Peers:                engine.ValueInt(item["leechNum"]),
			Grabs:                engine.ValueInt(item["completedNum"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["listingTime"])),
			FreeDate:             engine.ParseTime(engine.ValueString(item["downloadPromotionEndTime"])),
			HitAndRun:            engine.ValueBool(item["hrPunishEnable"]),
			DownloadVolumeFactor: schemas.FloatPtr(downFactor),
			UploadVolumeFactor:   schemas.FloatPtr(upFactor),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *YemaDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	rid := strings.TrimSpace(ref.DownloadID)
	if rid == "" {
		return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
	}
	idNum, err := strconv.ParseInt(rid, 10, 64)
	if err != nil {
		return site.TorrentFile{}, errors.New("YemaPT 种子 ID 无效")
	}
	payload, _ := json.Marshal(map[string]any{"id": idNum})
	req := schemas.BaseRequest(ms, "/openApi/torrent/generateDownloadKey.json")
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = payload
	req.Headers = http.Header{"Authorization": []string{ms.Setting.APIKey}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(resp.Message)
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.TorrentFile{}, err
	}
	token := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "data")))
	if token == "" {
		return site.TorrentFile{}, errors.New("YemaPT 下载凭证无效")
	}
	dlReq := schemas.BaseRequest(ms, "/api/torrent/download1?token="+url.QueryEscape(token))
	dlReq.Headers = http.Header{"Authorization": []string{ms.Setting.APIKey}}
	dlReq.APIKey = ""
	dlReq.BypassAuthCheck = true
	dlResp := tr.Do(ctx, dlReq)
	if dlResp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(dlResp.Message)
	}
	return site.TorrentFile{Body: dlResp.Body, ContentType: "application/x-bittorrent", Filename: rid + ".torrent"}, nil
}

func (d *YemaDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := schemas.BaseRequest(ms, "/openApi/user/fetchBasicInfo.json")
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = []byte(`{}`)
	req.Headers = http.Header{"Authorization": []string{ms.Setting.APIKey}, "Accept": []string{"application/json"}}
	req.APIKey = ""
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil || !engine.ValueBool(engine.LookupJSON(doc, "success")) {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "YemaPT API AuthKey 无效", Recordable: true}, errors.New("API AuthKey 无效")
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

// ---------------------------------------------------------------------------
// SunnyPT (102) - MoviePilot API
// ---------------------------------------------------------------------------

type SunnyPTDriver struct {
	schemas.GenericHTMLDriver
}

func (d *SunnyPTDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "sunnypt")
}

func sunnyAPIURL(ms site.MergedSite) string {
	if strings.TrimSpace(ms.Def.APIURL) != "" {
		return strings.TrimRight(strings.TrimSpace(ms.Def.APIURL), "/")
	}
	return "https://api.sunnypt.top/api/v1/mp"
}

func (d *SunnyPTDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "SunnyPT 未配置 API Key"}, errors.New("未配置 API Key")
	}
	q := url.Values{
		"page":      {strconv.Itoa(page + 1)},
		"page_size": {"100"},
		"sort":      {"created_at"},
		"order":     {"desc"},
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("keyword", kw)
	} else if imdb := strings.TrimSpace(imdbID); imdb != "" {
		q.Set("keyword", imdb)
	}
	req := schemas.BaseRequest(ms, sunnyAPIURL(ms)+"/torrents")
	req.Query = q
	req.APIKeyHeader = "X-API-Key"
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	if engine.ValueString(engine.LookupJSON(doc, "code")) != "0" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "SunnyPT API 返回失败"}, errors.New("SunnyPT API 返回失败")
	}
	items, _ := engine.LookupJSON(doc, "data.items").([]any)
	var resources []site.Resource
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(item["title"]))
		if rid == "" || title == "" {
			continue
		}
		downFactor, upFactor := 1.0, 1.0
		var freeDate = engine.ParseTime("")
		if promo, ok := item["promotion"].(map[string]any); ok && engine.ValueBool(promo["is_active"]) {
			downFactor = engine.ValueFloat(promo["down_multiplier"], 1)
			upFactor = engine.ValueFloat(promo["up_multiplier"], 1)
			freeDate = engine.ParseTime(engine.ValueString(promo["until"]))
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["subtitle"])),
			DetailURL:            schemas.ResolveAbsoluteURL(ms.EffectiveURL(), engine.ValueString(item["details_url"])),
			DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, rid),
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(item["seeders"]),
			Peers:                engine.ValueInt(item["leechers"]),
			Grabs:                engine.ValueInt(item["completed"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["created_at"])),
			FreeDate:             freeDate,
			IMDBID:               strings.TrimSpace(engine.ValueString(item["imdb_id"])),
			HitAndRun:            engine.ValueBool(item["hit_and_run"]),
			DownloadVolumeFactor: schemas.FloatPtr(downFactor),
			UploadVolumeFactor:   schemas.FloatPtr(upFactor),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *SunnyPTDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	rid := strings.TrimSpace(ref.DownloadID)
	if rid == "" {
		return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
	}
	req := schemas.BaseRequest(ms, sunnyAPIURL(ms)+"/torrents/"+url.PathEscape(rid)+"/download-token")
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = []byte(`{}`)
	req.APIKeyHeader = "X-API-Key"
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(resp.Message)
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.TorrentFile{}, err
	}
	dlURL := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "data.download_url")))
	if dlURL == "" {
		return site.TorrentFile{}, errors.New("SunnyPT 下载地址为空")
	}
	dlResp := tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         sunnyAPIURL(ms),
		PathOrURL:       dlURL,
		Method:          http.MethodGet,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		BypassAuthCheck: true,
	})
	if dlResp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(dlResp.Message)
	}
	return site.TorrentFile{Body: dlResp.Body, ContentType: "application/x-bittorrent", Filename: rid + ".torrent"}, nil
}

func (d *SunnyPTDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := schemas.BaseRequest(ms, sunnyAPIURL(ms)+"/profile")
	req.APIKeyHeader = "X-API-Key"
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil || engine.ValueString(engine.LookupJSON(doc, "code")) != "0" {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: "SunnyPT API Key 无效", Recordable: true}, errors.New("API Key 无效")
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

// ---------------------------------------------------------------------------
// Zhuque (78) - TNode CSRF API
// ---------------------------------------------------------------------------

type ZhuqueDriver struct {
	schemas.GenericHTMLDriver
}

func (d *ZhuqueDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "tnode")
}

func (d *ZhuqueDriver) fetchCSRF(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (string, error) {
	req := schemas.BaseRequest(ms, "/")
	req.SkipPauseCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return "", resp.Err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(doc.Find(`meta[name="x-csrf-token"], meta[name="csrf-token"]`).First().AttrOr("content", ""))
	if token == "" {
		return "", errors.New("未获取到朱雀 CSRF Token，Cookie 可能已失效")
	}
	return token, nil
}

func (d *ZhuqueDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	token, err := d.fetchCSRF(ctx, tr, ms)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: err.Error()}, err
	}
	q := url.Values{
		"page": {strconv.Itoa(page + 1)},
		"size": {"50"},
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("keyword", kw)
	} else if imdb := strings.TrimSpace(imdbID); imdb != "" {
		q.Set("keyword", imdb)
	}
	req := schemas.BaseRequest(ms, "/api/torrent/advancedSearch")
	req.Query = q
	req.Headers = http.Header{"x-csrf-token": []string{token}, "Accept": []string{"application/json"}}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	items, _ := engine.LookupJSON(doc, "data.torrents").([]any)
	var resources []site.Resource
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(item["title"]))
		if rid == "" || title == "" {
			continue
		}
		dlPath := fmt.Sprintf("/api/torrent/download/%s", url.PathEscape(rid))
		if ms.Setting.Passkey != "" {
			dlPath += "/" + url.PathEscape(ms.Setting.Passkey)
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["subtitle"])),
			DetailURL:            schemas.ResolveAbsoluteURL(ms.EffectiveURL(), "/torrent/info/"+url.PathEscape(rid)),
			DownloadURL:          schemas.ResolveAbsoluteURL(ms.EffectiveURL(), dlPath),
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(item["seeding"]),
			Peers:                engine.ValueInt(item["leeching"]),
			Grabs:                engine.ValueInt(item["complete"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["upload_time"])),
			DownloadVolumeFactor: schemas.FloatPtr(engine.ValueFloat(item["download_state"], 1.0)),
			UploadVolumeFactor:   schemas.FloatPtr(engine.ValueFloat(item["upload_state"], 1.0)),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *ZhuqueDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	token, err := d.fetchCSRF(ctx, tr, ms)
	if err != nil {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: err.Error()}, err
	}
	req := schemas.BaseRequest(ms, "/api/gaming/fireGenshinCharacterMagic")
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = []byte(`{}`)
	req.Headers = http.Header{"x-csrf-token": []string{token}}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "朱雀签到成功"}, nil
}

func (d *ZhuqueDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := schemas.NewUserDataResult(ms)
	token, err := d.fetchCSRF(ctx, tr, ms)
	if err != nil {
		data.Status = site.StatusNeedLogin
		data.ErrMsg = schemas.StrPtr(err.Error())
		return data, err
	}
	req := schemas.BaseRequest(ms, "/api/user/getInfo")
	req.Headers = http.Header{"x-csrf-token": []string{token}, "Accept": []string{"application/json"}}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		data.Status = resp.Status
		data.ErrMsg = schemas.StrPtr(resp.Message)
		return data, resp.Err
	}
	if doc, err := engine.DecodeJSON(resp.Body); err == nil {
		if info, ok := engine.LookupJSON(doc, "data").(map[string]any); ok {
			if name := strings.TrimSpace(engine.ValueString(info["username"])); name != "" {
				data.Username = schemas.StrPtr(name)
			}
			data.UserID = engine.ValueInt64(info["id"])
			data.Upload = engine.ValueInt64(info["upload"])
			data.Download = engine.ValueInt64(info["download"])
			data.Bonus = engine.ValueFloat(info["bonus"], 0)
			if data.Download > 0 {
				data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
			}
		}
	}
	return data, nil
}

// ---------------------------------------------------------------------------
// TorrentLeech (2) - JSON Browse API
// ---------------------------------------------------------------------------

type TorrentLeechDriver struct {
	schemas.GenericHTMLDriver
}

func (d *TorrentLeechDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "torrentleech")
}

func (d *TorrentLeechDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		kw = strings.TrimSpace(imdbID)
	}
	path := fmt.Sprintf("/torrents/browse/list/page/%d", page+1)
	if kw != "" {
		path = fmt.Sprintf("/torrents/browse/list/query/%s/page/%d", url.PathEscape(kw), page+1)
	}
	req := schemas.BaseRequest(ms, path)
	req.Headers = http.Header{"Accept": []string{"application/json"}}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	items, _ := engine.LookupJSON(doc, "torrentList").([]any)
	var resources []site.Resource
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		fid := strings.TrimSpace(engine.ValueString(item["fid"]))
		name := strings.TrimSpace(engine.ValueString(item["name"]))
		filename := strings.TrimSpace(engine.ValueString(item["filename"]))
		if fid == "" || name == "" {
			continue
		}
		downFactor := 1.0
		if engine.ValueFloat(item["download_multiplier"], 1.0) == 0 {
			downFactor = 0
		}
		dlPath := fmt.Sprintf("/download/%s/%s", url.PathEscape(fid), url.PathEscape(filename))
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                name,
			DetailURL:            schemas.ResolveAbsoluteURL(ms.EffectiveURL(), "/torrent/"+url.PathEscape(fid)),
			DownloadURL:          schemas.ResolveAbsoluteURL(ms.EffectiveURL(), dlPath),
			TorrentID:            fid,
			DownloadID:           fid,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(item["seeders"]),
			Peers:                engine.ValueInt(item["leechers"]),
			Grabs:                engine.ValueInt(item["completed"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["addedTimestamp"])),
			IMDBID:               engine.ExtractIMDbID(engine.ValueString(item["imdbID"])),
			DownloadVolumeFactor: schemas.FloatPtr(downFactor),
			UploadVolumeFactor:   schemas.FloatPtr(1.0),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

// ---------------------------------------------------------------------------
// Mikan (公开番剧站，供自动订阅助手经由站点服务访问)
// ---------------------------------------------------------------------------

type MikanDriver struct {
	schemas.GenericHTMLDriver
}

func (d *MikanDriver) ResolverKind(ms site.MergedSite) string { return "mikan" }

func (d *MikanDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword, imdbID string, categories []string, page int) (site.SiteResult, error) {
	path := "/"
	if strings.TrimSpace(keyword) != "" {
		path = "/Home/Search?searchstr=" + url.QueryEscape(strings.TrimSpace(keyword))
	}
	req := schemas.BaseRequest(ms, path)
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	var resources []site.Resource
	doc.Find("a.an-text[href^='/Home/Bangumi/'], a[href^='/Home/Episode/']").Each(func(_ int, a *goquery.Selection) {
		title := strings.TrimSpace(a.AttrOr("title", ""))
		if title == "" {
			title = strings.TrimSpace(a.Text())
		}
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if title == "" || href == "" {
			return
		}
		resources = append(resources, site.Resource{
			SiteID:      ms.Setting.SiteID,
			Site:        ms.EffectiveName(),
			Title:       title,
			DetailURL:   schemas.ResolveAbsoluteURL(ms.EffectiveURL(), href),
			DownloadURL: schemas.ResolveAbsoluteURL(ms.EffectiveURL(), href),
		})
	})
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}
