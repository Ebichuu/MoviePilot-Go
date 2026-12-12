package schemas

import (
	"context"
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
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// GazelleDriver 实现 Gazelle 与 GazelleJSONAPI 架构模板（RED/OPS/GPW/DIC/ANT/BTN/PTP 等）。
type GazelleDriver struct{}

var _ service.Driver = (*GazelleDriver)(nil)

func (d *GazelleDriver) ResolverKind(ms site.MergedSite) string { return "gazelle" }

func (d *GazelleDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	if strings.EqualFold(ms.Def.Schema, "GazelleJSONAPI") || strings.TrimSpace(ms.Setting.APIKey) != "" {
		return d.searchJSONAPI(ctx, tr, ms, keyword, imdbID, page)
	}
	return d.searchHTML(ctx, tr, ms, keyword, imdbID, page)
}

func (d *GazelleDriver) searchJSONAPI(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	q.Set("action", "browse")
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("searchstr", kw)
	} else if imdb := strings.TrimSpace(imdbID); imdb != "" {
		q.Set("searchstr", imdb)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page+1))
	}
	req := BaseRequest(ms, "/ajax.php")
	req.Query = q
	req.Headers = http.Header{"Accept": []string{"application/json"}}
	if ms.Setting.APIKey != "" {
		req.Headers.Set("Authorization", ms.Setting.APIKey)
	}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	if !strings.EqualFold(engine.ValueString(engine.LookupJSON(doc, "status")), "success") {
		msg := strings.TrimSpace(engine.ValueString(engine.LookupJSON(doc, "error")))
		if msg == "" {
			msg = "Gazelle API 返回失败"
		}
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNeedLogin, Message: msg}, errors.New(msg)
	}
	groups, _ := engine.LookupJSON(doc, "response.results").([]any)
	var resources []site.Resource
	for _, rawGroup := range groups {
		group, ok := rawGroup.(map[string]any)
		if !ok {
			continue
		}
		groupName := strings.TrimSpace(engine.ValueString(group["groupName"]))
		groupID := strings.TrimSpace(engine.ValueString(group["groupId"]))
		torrents, _ := group["torrents"].([]any)
		if len(torrents) == 0 {
			tid := strings.TrimSpace(engine.ValueString(group["torrentId"]))
			if groupName == "" || tid == "" {
				continue
			}
			resources = append(resources, site.Resource{
				SiteID:               ms.Setting.SiteID,
				Site:                 ms.EffectiveName(),
				Title:                groupName,
				DetailURL:            ResolveAbsoluteURL(ms.EffectiveURL(), fmt.Sprintf("/torrents.php?id=%s&torrentid=%s", groupID, tid)),
				DownloadURL:          ResolveAbsoluteURL(ms.EffectiveURL(), fmt.Sprintf("/torrents.php?action=download&id=%s", tid)),
				TorrentID:            tid,
				DownloadID:           tid,
				SizeBytes:            engine.ValueInt64(group["size"]),
				Seeders:              engine.ValueInt(group["seeders"]),
				Peers:                engine.ValueInt(group["leechers"]),
				Grabs:                engine.ValueInt(group["snatches"]),
				DownloadVolumeFactor: FloatPtr(1.0),
				UploadVolumeFactor:   FloatPtr(1.0),
			})
			continue
		}
		for _, rawT := range torrents {
			tObj, ok := rawT.(map[string]any)
			if !ok {
				continue
			}
			tid := strings.TrimSpace(engine.ValueString(tObj["torrentId"]))
			if tid == "" {
				continue
			}
			title := groupName
			if format := strings.TrimSpace(engine.ValueString(tObj["format"])); format != "" {
				title += " [" + format + "]"
			}
			if enc := strings.TrimSpace(engine.ValueString(tObj["encoding"])); enc != "" {
				title += " " + enc
			}
			downFactor := 1.0
			if engine.ValueBool(tObj["isFreeleech"]) || engine.ValueBool(tObj["isNeutralLeech"]) {
				downFactor = 0
			}
			resources = append(resources, site.Resource{
				SiteID:               ms.Setting.SiteID,
				Site:                 ms.EffectiveName(),
				Title:                strings.TrimSpace(title),
				DetailURL:            ResolveAbsoluteURL(ms.EffectiveURL(), fmt.Sprintf("/torrents.php?id=%s&torrentid=%s", groupID, tid)),
				DownloadURL:          ResolveAbsoluteURL(ms.EffectiveURL(), fmt.Sprintf("/torrents.php?action=download&id=%s", tid)),
				TorrentID:            tid,
				DownloadID:           tid,
				SizeBytes:            engine.ValueInt64(tObj["size"]),
				Seeders:              engine.ValueInt(tObj["seeders"]),
				Peers:                engine.ValueInt(tObj["leechers"]),
				Grabs:                engine.ValueInt(tObj["snatches"]),
				PublishedAt:          engine.ParseTime(engine.ValueString(tObj["time"])),
				DownloadVolumeFactor: FloatPtr(downFactor),
				UploadVolumeFactor:   FloatPtr(1.0),
			})
		}
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *GazelleDriver) searchHTML(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("searchstr", kw)
	} else if imdb := strings.TrimSpace(imdbID); imdb != "" {
		q.Set("searchstr", imdb)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page+1))
	}
	req := BaseRequest(ms, "/torrents.php")
	req.Query = q
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	var resources []site.Resource
	doc.Find("table.torrent_table tr.torrent, table.torrent_table tr.group_torrent").Each(func(_ int, row *goquery.Selection) {
		dlLink := row.Find("a[href*='action=download']").First()
		dlHref := strings.TrimSpace(dlLink.AttrOr("href", ""))
		titleLink := row.Find("a[href*='torrents.php?id=']").First()
		title := strings.TrimSpace(titleLink.Text())
		if title == "" {
			return
		}
		tid := engine.ExtractQueryParam(dlHref, "id")
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			DetailURL:            ResolveAbsoluteURL(ms.EffectiveURL(), titleLink.AttrOr("href", "")),
			DownloadURL:          ResolveAbsoluteURL(ms.EffectiveURL(), dlHref),
			TorrentID:            tid,
			DownloadID:           tid,
			DownloadVolumeFactor: FloatPtr(1.0),
			UploadVolumeFactor:   FloatPtr(1.0),
		})
	})
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *GazelleDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *GazelleDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}

func (d *GazelleDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	req := BaseRequest(ms, "/ajax.php?action=index")
	req.Headers = http.Header{"Accept": []string{"application/json"}}
	if ms.Setting.APIKey != "" {
		req.Headers.Set("Authorization", ms.Setting.APIKey)
	}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if !resp.Status.IsFailure() {
		if doc, err := engine.DecodeJSON(resp.Body); err == nil && strings.EqualFold(engine.ValueString(engine.LookupJSON(doc, "status")), "success") {
			if r, ok := engine.LookupJSON(doc, "response").(map[string]any); ok {
				if name := strings.TrimSpace(engine.ValueString(r["username"])); name != "" {
					data.Username = StrPtr(name)
				}
				if uid := engine.ValueInt64(r["id"]); uid > 0 {
					data.UserID = uid
				}
				if stats, ok := r["userstats"].(map[string]any); ok {
					data.Upload = engine.ValueInt64(stats["uploaded"])
					data.Download = engine.ValueInt64(stats["downloaded"])
					data.Ratio = engine.ValueFloat(stats["ratio"], 0)
					if cls := strings.TrimSpace(engine.ValueString(stats["class"])); cls != "" {
						data.UserLevel = StrPtr(cls)
					}
				}
				if notif, ok := r["notifications"].(map[string]any); ok {
					data.MessageUnread = engine.ValueInt(notif["messages"])
				}
				if data.Ratio == 0 && data.Download > 0 {
					data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
				}
				return data, nil
			}
		}
	}
	// 回退 HTML 解析
	homeResp := tr.Do(ctx, BaseRequest(ms, "/index.php"))
	if homeResp.Status.IsFailure() {
		data.Status = homeResp.Status
		data.ErrMsg = StrPtr(homeResp.Message)
		return data, homeResp.Err
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(homeResp.Body))); err == nil {
		extractNexusUserMetrics(&data, string(homeResp.Body), doc)
		applyCustomUserSelectors(&data, doc, ms.Def.UserInfo)
	}
	return data, nil
}

func (d *GazelleDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	resp := tr.Do(ctx, BaseRequest(ms, "/index.php"))
	if resp.Status.IsFailure() {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "Gazelle 保活成功"}, nil
}

func (d *GazelleDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("Gazelle 站点请使用 API Key 或 CookieCloud 同步")
}

func (d *GazelleDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := BaseRequest(ms, "/ajax.php?action=index")
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	if ms.Setting.APIKey != "" {
		req.Headers = http.Header{"Authorization": []string{ms.Setting.APIKey}}
	}
	resp := tr.Do(ctx, req)
	if !resp.Status.IsFailure() {
		if doc, err := engine.DecodeJSON(resp.Body); err == nil && strings.EqualFold(engine.ValueString(engine.LookupJSON(doc, "status")), "success") {
			return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
		}
	}
	homeReq := BaseRequest(ms, "/index.php")
	homeReq.SkipPauseCheck = true
	homeResp := tr.Do(ctx, homeReq)
	if homeResp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: homeResp.Status, Message: homeResp.Message, Recordable: true}, homeResp.Err
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *GazelleDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if cred.APIKey != "" {
		ms.Setting.APIKey = cred.APIKey
	}
	return d.Test(ctx, tr, ms)
}
