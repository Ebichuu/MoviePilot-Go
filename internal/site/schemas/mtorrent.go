package schemas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// MTorrentDriver 实现 mTorrent 架构模板（M-Team / Cola 等）。
type MTorrentDriver struct{}

var _ service.Driver = (*MTorrentDriver)(nil)

func (d *MTorrentDriver) ResolverKind(ms site.MergedSite) string { return "mtorrent" }

// DeriveMTorrentAPIURL 从站点根地址派生标准 mTorrent API 域（如 kp.m-team.cc → api.m-team.cc、zp.m-team.io → api.m-team.io）。
func DeriveMTorrentAPIURL(ms site.MergedSite) string {
	if ms.Setting.Custom != nil {
		if raw, ok := ms.Setting.Custom["api_url"]; ok {
			if s := strings.TrimSpace(fmt.Sprint(raw)); s != "" {
				return s
			}
		}
	}
	// 用户显式填写了站点地址时，优先按用户所选域名派生 api.<root_domain>（支持 .cc / .io 等镜像切换）。
	targetURL := strings.TrimSpace(ms.Setting.URL)
	if targetURL == "" && strings.TrimSpace(ms.Def.APIURL) != "" {
		return strings.TrimSpace(ms.Def.APIURL)
	}
	if targetURL == "" {
		targetURL = ms.EffectiveURL()
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		if strings.TrimSpace(ms.Def.APIURL) != "" {
			return strings.TrimSpace(ms.Def.APIURL)
		}
		return ms.EffectiveURL()
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if net.ParseIP(host) != nil {
		return u.Scheme + "://" + u.Host
	}
	if strings.HasPrefix(host, "api.") {
		return u.Scheme + "://" + host
	}
	labels := strings.Split(strings.TrimPrefix(host, "www."), ".")
	root := host
	if len(labels) >= 2 {
		root = labels[len(labels)-2] + "." + labels[len(labels)-1]
	}
	return u.Scheme + "://api." + root
}

func (d *MTorrentDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "mTorrent 未配置 API Key"}, errors.New("未配置 API Key")
	}
	kw := strings.TrimSpace(keyword)
	if imdb := strings.TrimSpace(imdbID); imdb != "" {
		kw = "https://www.imdb.com/title/" + imdb
	} else if strings.HasPrefix(strings.ToLower(kw), "tt") && engine.ExtractIMDbID(kw) != "" {
		kw = "https://www.imdb.com/title/" + engine.ExtractIMDbID(kw)
	}

	payload, _ := json.Marshal(map[string]any{
		"keyword":    kw,
		"categories": mTorrentCategories(categories),
		"pageNumber": page + 1,
		"pageSize":   100,
		"visible":    1,
	})
	req := BaseRequest(ms, "/api/torrent/search")
	req.BaseURL = DeriveMTorrentAPIURL(ms)
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = payload
	req.Headers = http.Header{"Accept": []string{"application/json, text/plain, */*"}}
	req.BypassAuthCheck = true

	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}

	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	code := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "code")))
	if code != "" && code != "0" {
		msg := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "message")))
		if msg == "" {
			msg = "mTorrent 搜索接口返回错误: " + code
		}
		if strings.Contains(strings.ToLower(msg), "unauth") || strings.Contains(strings.ToLower(msg), "token") || code == "401" {
			tr.RecordOutcome(ms.Setting.SiteID, site.StatusNeedLogin, msg)
			return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: msg}, errors.New(msg)
		}
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNetworkError, Message: msg}, errors.New(msg)
	}

	items, _ := engine.LookupJSON(doc, "data.data").([]any)
	resources := make([]site.Resource, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(item["name"]))
		if rid == "" || title == "" {
			continue
		}
		statusObj, _ := item["status"].(map[string]any)
		downFactor, upFactor := mTorrentDiscount(engine.ValueString(statusObj["discount"]))
		freeDate := engine.ParseTime(engine.ValueString(statusObj["discountEndTime"]))
		if promo, ok := statusObj["promotionRule"].(map[string]any); ok {
			downFactor, _ = mTorrentDiscount(engine.ValueString(promo["discount"]))
			if parsed := engine.ParseTime(engine.ValueString(promo["endTime"])); !parsed.IsZero() {
				freeDate = parsed
			}
		}
		if mall, ok := statusObj["mallSingleFree"].(map[string]any); ok && strings.EqualFold(engine.ValueString(mall["status"]), "ONGOING") {
			downFactor = 0
			if parsed := engine.ParseTime(engine.ValueString(mall["endDate"])); !parsed.IsZero() {
				freeDate = parsed
			}
		}
		catID := strings.TrimSpace(engine.ValueString(item["category"]))
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["smallDescr"])),
			DetailURL:            ResolveAbsoluteURL(ms.EffectiveURL(), "/detail/"+url.PathEscape(rid)),
			DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, rid),
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(statusObj["seeders"]),
			Peers:                engine.ValueInt(statusObj["leechers"]),
			Grabs:                engine.ValueInt(statusObj["timesCompleted"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["createdDate"])),
			FreeDate:             freeDate,
			IMDBID:               engine.ExtractIMDbID(engine.ValueString(item["imdb"])),
			Labels:               engine.StringList(item["labelsNew"], 64),
			Category:             mTorrentCategoryName(catID),
			CategoryID:           catID,
			DownloadVolumeFactor: FloatPtr(downFactor),
			UploadVolumeFactor:   FloatPtr(upFactor),
		})
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *MTorrentDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	res, err := FetchStandardRSS(ctx, tr, ms, req)
	res.NoCache = true
	return res, err
}

func (d *MTorrentDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	rid := strings.TrimSpace(ref.DownloadID)
	if rid == "" {
		rid = strings.TrimSpace(ref.TorrentID)
	}
	if rid == "" {
		return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
	}
	payload, _ := json.Marshal(map[string]any{"id": rid})
	req := BaseRequest(ms, "/api/torrent/genDlToken?id="+url.QueryEscape(rid))
	req.BaseURL = DeriveMTorrentAPIURL(ms)
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = payload
	req.BypassAuthCheck = true

	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(resp.Message)
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.TorrentFile{}, err
	}
	if code := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "code"))); code != "" && code != "0" {
		msg := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "message")))
		if msg == "" {
			msg = "mTorrent 获取下载链接失败"
		}
		return site.TorrentFile{}, errors.New(msg)
	}
	dlURL := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "data")))
	if dlURL == "" {
		return site.TorrentFile{}, errors.New("mTorrent 返回空下载地址")
	}
	// 第二阶段临时凭据下载不携带 x-api-key / Cookie / Authorization，防止触发 api_key_scope_denied
	dlResp := tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         DeriveMTorrentAPIURL(ms),
		PathOrURL:       dlURL,
		Method:          http.MethodGet,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		RateLimit:       ms.EffectiveRateLimit(),
		BypassAuthCheck: true,
	})
	if dlResp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(dlResp.Message)
	}
	return site.TorrentFile{
		Body:        dlResp.Body,
		ContentType: "application/x-bittorrent",
		Filename:    rid + ".torrent",
	}, nil
}

func (d *MTorrentDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	req := BaseRequest(ms, "/api/member/profile")
	req.BaseURL = DeriveMTorrentAPIURL(ms)
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = []byte(`{}`)
	req.BypassAuthCheck = true

	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		data.Status = resp.Status
		data.ErrMsg = StrPtr(resp.Message)
		return data, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		data.Status = site.StatusParseError
		data.ErrMsg = StrPtr(err.Error())
		return data, err
	}
	if code := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "code"))); code != "" && code != "0" {
		msg := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "message")))
		if msg == "" {
			msg = "API Key 无效"
		}
		data.Status = site.StatusNeedLogin
		data.ErrMsg = StrPtr(msg)
		return data, errors.New(msg)
	}
	profile, _ := engine.LookupJSON(doc, "data").(map[string]any)
	if profile != nil {
		if name := strings.TrimSpace(engine.ValueString(profile["username"])); name != "" {
			data.Username = StrPtr(name)
		}
		if uid := strings.TrimSpace(engine.ValueString(profile["id"])); uid != "" {
			data.UserID = uid
		}
		if created := strings.TrimSpace(engine.ValueString(profile["createdDate"])); created != "" {
			data.JoinAt = StrPtr(created)
		}
		if count, ok := profile["memberCount"].(map[string]any); ok {
			data.Upload = engine.ValueInt64(count["uploaded"])
			data.Download = engine.ValueInt64(count["downloaded"])
			data.Bonus = engine.ValueFloat(count["bonus"], 0)
			data.Ratio = engine.ValueFloat(count["shareRate"], 0)
		}
		if data.Ratio == 0 && data.Download > 0 {
			data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
		}
	}
	return data, nil
}

func (d *MTorrentDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	res, err := d.Test(ctx, tr, ms)
	if err != nil || !res.Success {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: res.Status, Message: res.Message}, err
	}
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "mTorrent 保活签到成功"}, nil
}

func (d *MTorrentDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("mTorrent 架构使用 API Key 认证，无需刷新 Cookie")
}

func (d *MTorrentDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := BaseRequest(ms, "/api/member/profile")
	req.BaseURL = DeriveMTorrentAPIURL(ms)
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = []byte(`{}`)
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
	code := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "code")))
	if code != "0" || engine.LookupJSON(doc, "data") == nil {
		msg := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "message")))
		if msg == "" {
			msg = "API Key 已失效"
		}
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: msg, Recordable: true}, errors.New(msg)
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *MTorrentDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if cred.APIKey != "" {
		ms.Setting.APIKey = cred.APIKey
	}
	return d.Test(ctx, tr, ms)
}

func mTorrentDiscount(discount string) (down, up float64) {
	switch strings.ToUpper(strings.TrimSpace(discount)) {
	case "FREE":
		return 0, 1
	case "_2X_FREE":
		return 0, 2
	case "PERCENT_50":
		return 0.5, 1
	case "_2X_PERCENT_50":
		return 0.5, 2
	case "PERCENT_30":
		return 0.3, 1
	case "PERCENT_70":
		return 0.7, 1
	case "_2X":
		return 1, 2
	default:
		return 1, 1
	}
}

func mTorrentCategories(cats []string) []any {
	if len(cats) == 0 {
		return []any{}
	}
	out := make([]any, 0, len(cats))
	seen := make(map[string]struct{})
	add := func(id string) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, raw := range cats {
		tok := strings.ToLower(strings.TrimSpace(raw))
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
		default:
			if tok != "" {
				add(tok)
			}
		}
	}
	return out
}

func mTorrentCategoryName(catID string) string {
	switch catID {
	case "401", "419", "420", "421", "439":
		return "电影"
	case "402", "403", "435", "438":
		return "电视剧"
	case "404":
		return "纪录片"
	case "405":
		return "动漫"
	default:
		return catID
	}
}
