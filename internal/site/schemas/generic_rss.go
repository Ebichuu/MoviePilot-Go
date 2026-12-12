package schemas

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// RSSDriver 实现纯 RSS 站点模板（搜索通过拉取 RSS 并按关键词过滤）。
type RSSDriver struct{}

var _ service.Driver = (*RSSDriver)(nil)

func (d *RSSDriver) ResolverKind(ms site.MergedSite) string { return "rss" }

func (d *RSSDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	rssURL := strings.TrimSpace(ms.Setting.RSSURL)
	if rssURL == "" {
		rssURL = ms.EffectiveURL()
	}
	res, err := FetchStandardRSS(ctx, tr, ms, site.RSSRequest{RSSURL: rssURL, Limit: 200})
	if err != nil || res.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: res.Status, Message: res.Message}, err
	}
	kw := strings.ToLower(strings.TrimSpace(keyword))
	imdb := strings.ToLower(strings.TrimSpace(imdbID))
	var resources []site.Resource
	for _, item := range res.Items {
		text := strings.ToLower(item.Resource.Title + " " + item.Resource.Description + " " + item.Resource.IMDBID)
		if kw != "" && !strings.Contains(text, kw) {
			continue
		}
		if imdb != "" && !strings.Contains(text, imdb) {
			continue
		}
		resources = append(resources, item.Resource)
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func (d *RSSDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *RSSDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}

func (d *RSSDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	return NewUserDataResult(ms), nil
}

func (d *RSSDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "RSS 站点无需签到"}, nil
}

func (d *RSSDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("RSS 站点不支持账密换 Cookie")
}

func (d *RSSDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	rssURL := strings.TrimSpace(ms.Setting.RSSURL)
	if rssURL == "" {
		rssURL = ms.EffectiveURL()
	}
	req := BaseRequest(ms, rssURL)
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *RSSDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	return d.Test(ctx, tr, ms)
}

// GenericHTMLDriver 是声明式 HTML/JSON 通用模板，驱动 AvistazNetwork、Luminance、TBSource、FileList、IPTorrents 等全部纯数据定义站点。
type GenericHTMLDriver struct{}

var _ service.Driver = (*GenericHTMLDriver)(nil)

func (d *GenericHTMLDriver) ResolverKind(ms site.MergedSite) string {
	schema := strings.ToLower(strings.TrimSpace(ms.Def.Schema))
	if schema == "" {
		return "generic"
	}
	return schema
}

func (d *GenericHTMLDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	searchPath := "/torrents.php"
	kwParam := "search"
	pageParam := "page"
	params := url.Values{}
	respType := "html"
	if ms.Def.Search != nil {
		if p := strings.TrimSpace(ms.Def.Search.Path); p != "" {
			searchPath = p
		}
		if k := strings.TrimSpace(ms.Def.Search.KeywordParam); k != "" {
			kwParam = k
		}
		if p := strings.TrimSpace(ms.Def.Search.PageParam); p != "" {
			pageParam = p
		}
		if rt := strings.ToLower(strings.TrimSpace(ms.Def.Search.ResponseType)); rt != "" {
			respType = rt
		}
		for k, v := range ms.Def.Search.Params {
			params.Set(k, v)
		}
	}

	kw := strings.TrimSpace(keyword)
	if kw == "" && strings.TrimSpace(imdbID) != "" {
		kw = strings.TrimSpace(imdbID)
	}
	if kw != "" {
		params.Set(kwParam, kw)
	}
	if page > 0 {
		start := 0
		if ms.Def.Search != nil {
			start = ms.Def.Search.PageStart
		}
		params.Set(pageParam, strconv.Itoa(page+start))
	}
	applyNexusCategories(params, ms.Def, categories)

	req := BaseRequest(ms, searchPath)
	req.Query = params
	if ms.Def.Search != nil && strings.TrimSpace(ms.Def.Search.Method) != "" {
		req.Method = strings.ToUpper(strings.TrimSpace(ms.Def.Search.Method))
	}
	if respType == "json" {
		req.BypassAuthCheck = true
	}
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}

	var resources []site.Resource
	var parseErr error
	if respType == "json" {
		resources, parseErr = parseGenericJSONList(ms, resp.Body)
	} else {
		resources, parseErr = parseGenericHTMLList(ms, resp.Body)
	}
	if parseErr != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: parseErr.Error()}, parseErr
	}
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

func parseGenericHTMLList(ms site.MergedSite, body []byte) ([]site.Resource, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	rowsSel := "table tbody tr"
	var selectors map[string]site.FieldSelector
	var tags []site.TagSelector
	if ms.Def.Search != nil {
		if strings.TrimSpace(ms.Def.Search.RowsSelector) != "" {
			rowsSel = ms.Def.Search.RowsSelector
		}
		selectors = ms.Def.Search.Selectors
		tags = ms.Def.Search.Tags
	}
	baseURL := ms.EffectiveURL()
	var resources []site.Resource
	doc.Find(rowsSel).Each(func(_ int, row *goquery.Selection) {
		title := ""
		if sel, ok := selectors["title"]; ok {
			title = engine.ExtractField(row, sel)
		}
		if title == "" {
			title = strings.TrimSpace(row.Find("a[href*='torrent'], a[href*='details']").First().Text())
		}
		if title == "" {
			return
		}
		subTitle := ""
		if sel, ok := selectors["subTitle"]; ok {
			subTitle = engine.ExtractField(row, sel)
		}
		detailHref := ""
		if sel, ok := selectors["url"]; ok {
			detailHref = engine.ExtractField(row, sel)
		}
		if detailHref == "" {
			detailHref = row.Find("a[href*='details'], a[href*='torrent']").First().AttrOr("href", "")
		}
		dlHref := ""
		if sel, ok := selectors["link"]; ok {
			dlHref = engine.ExtractField(row, sel)
		}
		if dlHref == "" {
			dlHref = row.Find("a[href*='download'], a[href$='.torrent'], a[href^='magnet:']").First().AttrOr("href", "")
		}
		tid := ""
		if sel, ok := selectors["id"]; ok {
			tid = engine.ExtractField(row, sel)
		}
		var sizeBytes int64
		if sel, ok := selectors["size"]; ok {
			sizeBytes = engine.ParseSize(engine.ExtractField(row, sel))
		}
		seeders, leechers, grabs := 0, 0, 0
		if sel, ok := selectors["seeders"]; ok {
			seeders = engine.ParseInt(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["leechers"]; ok {
			leechers = engine.ParseInt(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["completed"]; ok {
			grabs = engine.ParseInt(engine.ExtractField(row, sel))
		}
		pubStr := ""
		if sel, ok := selectors["time"]; ok {
			pubStr = engine.ExtractField(row, sel)
		}
		cat := ""
		if sel, ok := selectors["category"]; ok {
			cat = engine.ExtractField(row, sel)
		}
		var labels []string
		for _, tag := range tags {
			if engine.MatchTag(row, tag) {
				labels = append(labels, tag.Name)
			}
		}
		downFactor, upFactor := ApplyPromotionFromTags(labels)
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          subTitle,
			DetailURL:            ResolveAbsoluteURL(baseURL, detailHref),
			DownloadURL:          ResolveAbsoluteURL(baseURL, dlHref),
			TorrentID:            tid,
			DownloadID:           tid,
			SizeBytes:            sizeBytes,
			Seeders:              seeders,
			Peers:                leechers,
			Grabs:                grabs,
			PublishedAt:          engine.ParseTime(pubStr),
			IMDBID:               engine.ExtractIMDbID(row.Text()),
			Labels:               labels,
			Category:             cat,
			DownloadVolumeFactor: FloatPtr(downFactor),
			UploadVolumeFactor:   FloatPtr(upFactor),
		})
	})
	return resources, nil
}

func parseGenericJSONList(ms site.MergedSite, body []byte) ([]site.Resource, error) {
	doc, err := engine.DecodeJSON(body)
	if err != nil {
		return nil, err
	}
	rowsPath := "data"
	var selectors map[string]site.FieldSelector
	if ms.Def.Search != nil {
		if ms.Def.Search.RowsJSONPath != "" {
			rowsPath = ms.Def.Search.RowsJSONPath
		}
		selectors = ms.Def.Search.Selectors
	}
	items, _ := engine.LookupJSON(doc, rowsPath).([]any)
	baseURL := ms.EffectiveURL()
	resources := make([]site.Resource, 0, len(items))
	for _, raw := range items {
		title := engine.ExtractJSONField(raw, selectors["title"])
		if title == "" {
			continue
		}
		tid := engine.ExtractJSONField(raw, selectors["id"])
		detail := ResolveAbsoluteURL(baseURL, engine.ExtractJSONField(raw, selectors["url"]))
		dl := ResolveAbsoluteURL(baseURL, engine.ExtractJSONField(raw, selectors["link"]))
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          engine.ExtractJSONField(raw, selectors["subTitle"]),
			DetailURL:            detail,
			DownloadURL:          dl,
			TorrentID:            tid,
			DownloadID:           tid,
			SizeBytes:            engine.ParseSize(engine.ExtractJSONField(raw, selectors["size"])),
			Seeders:              engine.ParseInt(engine.ExtractJSONField(raw, selectors["seeders"])),
			Peers:                engine.ParseInt(engine.ExtractJSONField(raw, selectors["leechers"])),
			Grabs:                engine.ParseInt(engine.ExtractJSONField(raw, selectors["completed"])),
			PublishedAt:          engine.ParseTime(engine.ExtractJSONField(raw, selectors["time"])),
			Category:             engine.ExtractJSONField(raw, selectors["category"]),
			DownloadVolumeFactor: FloatPtr(1.0),
			UploadVolumeFactor:   FloatPtr(1.0),
		})
	}
	return resources, nil
}

func (d *GenericHTMLDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *GenericHTMLDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}

func (d *GenericHTMLDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	resp := tr.Do(ctx, BaseRequest(ms, "/"))
	if resp.Status.IsFailure() {
		data.Status = resp.Status
		data.ErrMsg = StrPtr(resp.Message)
		return data, resp.Err
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body))); err == nil {
		extractNexusUserMetrics(&data, string(resp.Body), doc)
		applyCustomUserSelectors(&data, doc, ms.Def.UserInfo)
	}
	return data, nil
}

func (d *GenericHTMLDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	path := "/"
	if ms.Def.CheckIn != nil && strings.TrimSpace(ms.Def.CheckIn.Path) != "" {
		path = ms.Def.CheckIn.Path
	}
	resp := tr.Do(ctx, BaseRequest(ms, path))
	if resp.Status.IsFailure() {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	return ClassifySignInHTML(ms.Setting.SiteID, ms.EffectiveName(), string(resp.Body), ms.Def.CheckIn), nil
}

func (d *GenericHTMLDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("该站点架构不支持自动账密登录换 Cookie，请使用 CookieCloud 同步")
}

func (d *GenericHTMLDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := BaseRequest(ms, "/")
	req.SkipPauseCheck = true
	if ms.Def.Public {
		req.BypassAuthCheck = true
	}
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *GenericHTMLDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	return d.Test(ctx, tr, ms)
}
