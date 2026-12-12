package schemas

import (
	"context"
	"errors"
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

// Unit3DDriver 实现 Unit3D 架构模板（支持 JSON API /api/torrents/filter 与 HTML /torrents）。
type Unit3DDriver struct{}

var _ service.Driver = (*Unit3DDriver)(nil)

func (d *Unit3DDriver) ResolverKind(ms site.MergedSite) string { return "unit3d" }

func (d *Unit3DDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) != "" || strings.TrimSpace(ms.Setting.Token) != "" {
		return d.searchAPI(ctx, tr, ms, keyword, imdbID, categories, page)
	}
	return d.searchHTML(ctx, tr, ms, keyword, imdbID, categories, page)
}

func (d *Unit3DDriver) searchAPI(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("name", kw)
	}
	if imdb := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(imdbID)), "tt"); imdb != "" {
		q.Set("imdbId", imdb)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page+1))
	}
	for _, id := range resolveCategoryIDs(ms.Def, categories) {
		q.Add("categories[]", id)
	}
	token := strings.TrimSpace(ms.Setting.APIKey)
	if token == "" {
		token = strings.TrimSpace(ms.Setting.Token)
	}
	q.Set("api_token", token)

	req := BaseRequest(ms, "/api/torrents/filter")
	req.Query = q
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
	items, _ := engine.LookupJSON(doc, "data").([]any)
	resources := make([]site.Resource, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		attrs, _ := item["attributes"].(map[string]any)
		if attrs == nil {
			attrs = item
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		title := strings.TrimSpace(engine.ValueString(attrs["name"]))
		if title == "" {
			continue
		}
		dlURL := ResolveAbsoluteURL(ms.EffectiveURL(), engine.ValueString(attrs["download_link"]))
		detailURL := ResolveAbsoluteURL(ms.EffectiveURL(), engine.ValueString(attrs["details_link"]))
		if detailURL == "" && rid != "" {
			detailURL = ResolveAbsoluteURL(ms.EffectiveURL(), "/torrents/"+rid)
		}
		downFactor := 1.0
		if engine.ValueBool(attrs["freeleech"]) || strings.Contains(strings.ToLower(engine.ValueString(attrs["freeleech"])), "100") {
			downFactor = 0
		}
		upFactor := 1.0
		if engine.ValueBool(attrs["double_upload"]) {
			upFactor = 2
		}
		imdb := strings.TrimSpace(engine.ValueString(attrs["imdb_id"]))
		if imdb != "" && !strings.HasPrefix(imdb, "tt") {
			imdb = "tt" + imdb
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			DetailURL:            detailURL,
			DownloadURL:          dlURL,
			TorrentID:            rid,
			DownloadID:           rid,
			SizeBytes:            engine.ValueInt64(attrs["size"]),
			Seeders:              engine.ValueInt(attrs["seeders"]),
			Peers:                engine.ValueInt(attrs["leechers"]),
			Grabs:                engine.ValueInt(attrs["times_completed"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(attrs["created_at"])),
			IMDBID:               imdb,
			Category:             strings.TrimSpace(engine.ValueString(attrs["category"])),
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

func (d *Unit3DDriver) searchHTML(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("name", kw)
	}
	if imdb := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(imdbID)), "tt"); imdb != "" {
		q.Set("imdbId", imdb)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page+1))
	}
	req := BaseRequest(ms, "/torrents")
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
	doc.Find("table.torrent-search--list__table tbody tr, table.table tbody tr").Each(func(_ int, row *goquery.Selection) {
		titleLink := row.Find("a.torrent-search--list__name, a[href*='/torrents/']").First()
		title := strings.TrimSpace(titleLink.Text())
		if title == "" {
			return
		}
		detailHref := strings.TrimSpace(titleLink.AttrOr("href", ""))
		dlHref := strings.TrimSpace(row.Find("a[href*='/download/']").First().AttrOr("href", ""))
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			DetailURL:            ResolveAbsoluteURL(ms.EffectiveURL(), detailHref),
			DownloadURL:          ResolveAbsoluteURL(ms.EffectiveURL(), dlHref),
			SizeBytes:            engine.ParseSize(row.Find("td.torrent-search--list__size, td:nth-child(5)").First().Text()),
			Seeders:              engine.ParseInt(row.Find("td.torrent-search--list__seeders").First().Text()),
			Peers:                engine.ParseInt(row.Find("td.torrent-search--list__leechers").First().Text()),
			Grabs:                engine.ParseInt(row.Find("td.torrent-search--list__completed").First().Text()),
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

func (d *Unit3DDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *Unit3DDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}

func (d *Unit3DDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	resp := tr.Do(ctx, BaseRequest(ms, "/"))
	if resp.Status.IsFailure() {
		data.Status = resp.Status
		data.ErrMsg = StrPtr(resp.Message)
		return data, resp.Err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if err != nil {
		data.Status = site.StatusParseError
		return data, err
	}
	if name := strings.TrimSpace(doc.Find("a[href*='/users/']").First().Text()); name != "" {
		data.Username = StrPtr(name)
	}
	extractNexusUserMetrics(&data, string(resp.Body), doc)
	applyCustomUserSelectors(&data, doc, ms.Def.UserInfo)
	if data.Ratio == 0 && data.Download > 0 {
		data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
	}
	return data, nil
}

func (d *Unit3DDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	resp := tr.Do(ctx, BaseRequest(ms, "/"))
	if resp.Status.IsFailure() {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "Unit3D 保活成功"}, nil
}

func (d *Unit3DDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("Unit3D 站点建议使用 API Key 或 CookieCloud 同步 Cookie")
}

func (d *Unit3DDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	if strings.TrimSpace(ms.Setting.APIKey) != "" || strings.TrimSpace(ms.Setting.Token) != "" {
		res, err := d.searchAPI(ctx, tr, ms, "", "", nil, 0)
		if err != nil || res.Status.IsFailure() {
			return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: res.Status, Message: res.Message, Recordable: true}, err
		}
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
	}
	req := BaseRequest(ms, "/")
	req.SkipPauseCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *Unit3DDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if cred.APIKey != "" {
		ms.Setting.APIKey = cred.APIKey
	}
	return d.Test(ctx, tr, ms)
}
