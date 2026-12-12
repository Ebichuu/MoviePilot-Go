package custom

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// TTGDriver 实现 ToTheGlory (11) 的专门搜索解析（/browse.php + 标题 <br> 拆副标题 + 做种/下载斜杠列）。
type TTGDriver struct {
	schemas.NexusPHPDriver
}

func (d *TTGDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "tbsource")
}

func (d *TTGDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	q.Set("c", "M")
	searchField := strings.TrimSpace(keyword)
	if imdb := strings.TrimSpace(imdbID); imdb != "" {
		searchField = strings.Replace(strings.ToLower(imdb), "tt", "IMDB", 1)
	} else if strings.HasPrefix(strings.ToLower(searchField), "tt") && engine.ExtractIMDbID(searchField) != "" {
		searchField = strings.Replace(strings.ToLower(engine.ExtractIMDbID(searchField)), "tt", "IMDB", 1)
	}
	q.Set("search_field", searchField)
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	req := schemas.BaseRequest(ms, "/browse.php")
	req.Query = q
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body)))
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	baseURL := ms.EffectiveURL()
	var resources []site.Resource
	doc.Find("table#torrent_table > tbody > tr[id], table#torrent_table > tr[id]").Each(func(_ int, row *goquery.Selection) {
		tid := strings.TrimSpace(row.AttrOr("id", ""))
		nameNode := row.Find("div.name_left > a > b > font, div.name_left > a > b").First()
		if nameNode.Length() == 0 {
			return
		}
		rawHTML, _ := nameNode.Html()
		parts := strings.Split(rawHTML, "<br")
		title := stripHTMLTags(parts[0])
		if title == "" {
			return
		}
		subTitle := ""
		if len(parts) > 1 {
			sub := parts[1]
			if gt := strings.Index(sub, ">"); gt >= 0 {
				sub = sub[gt+1:]
			}
			subTitle = stripHTMLTags(sub)
		}
		detailHref := row.Find("div.name_left > a").First().AttrOr("href", "")
		dlHref := row.Find("a.dl_a").First().AttrOr("href", "")
		seedLeech := strings.Split(strings.TrimSpace(row.Find("td:nth-child(9)").Text()), "/")
		seeders, leechers := 0, 0
		if len(seedLeech) >= 1 {
			seeders = engine.ParseInt(seedLeech[0])
		}
		if len(seedLeech) >= 2 {
			leechers = engine.ParseInt(seedLeech[1])
		}
		downFactor, upFactor := 1.0, 1.0
		var labels []string
		if row.Find("img[alt='free']").Length() > 0 {
			downFactor = 0
			labels = append(labels, "Free")
		} else if row.Find("img[alt='30%']").Length() > 0 {
			downFactor = 0.3
			labels = append(labels, "30%")
		} else if row.Find("img[alt='50%']").Length() > 0 {
			downFactor = 0.5
			labels = append(labels, "50%")
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          subTitle,
			DetailURL:            schemas.ResolveAbsoluteURL(baseURL, detailHref),
			DownloadURL:          schemas.ResolveAbsoluteURL(baseURL, dlHref),
			TorrentID:            tid,
			DownloadID:           tid,
			SizeBytes:            engine.ParseSize(row.Find("td:nth-child(7)").Text()),
			Seeders:              seeders,
			Peers:                leechers,
			Grabs:                engine.ParseInt(row.Find("td:nth-child(8)").Text()),
			PublishedAt:          engine.ParseTime(strings.TrimSpace(row.Find("td:nth-child(5)").Text()), "yyyy-MM-ddHH:mm:ss"),
			Category:             strings.TrimSpace(row.Find("td:nth-child(1) > a > img").AttrOr("alt", "")),
			IMDBID:               engine.ExtractIMDbID(row.Text()),
			Labels:               labels,
			DownloadVolumeFactor: schemas.FloatPtr(downFactor),
			UploadVolumeFactor:   schemas.FloatPtr(upFactor),
		})
	})
	st := site.StatusOK
	if len(resources) == 0 {
		st = site.StatusEmpty
	}
	return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: st, Resources: resources}, nil
}

// HHanClubDriver 实现憨憨 (73) 的新版 DIV 列表结构搜索与用户面板解析。
type HHanClubDriver struct {
	schemas.NexusPHPDriver
}

func (d *HHanClubDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "nexusphp")
}

func (d *HHanClubDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	cp := ms
	if cp.Def.Search == nil {
		cp.Def.Search = &site.SearchRule{}
	} else {
		s := *cp.Def.Search
		cp.Def.Search = &s
	}
	if cp.Def.Search.RowsSelector == "" {
		cp.Def.Search.RowsSelector = ".torrent-table-sub-info"
	}
	if cp.Def.Search.Selectors == nil {
		cp.Def.Search.Selectors = map[string]site.FieldSelector{
			"title":     {Selector: []string{".torrent-title a[href^='details.php']", "a[href*='details.php']"}},
			"subTitle":  {Selector: []string{".torrent-title .torrent-info-text-small_name"}},
			"link":      {Selector: []string{"a[href*='download.php?id=']"}, Attr: "href"},
			"size":      {Selector: []string{".torrent-info-text-size"}},
			"seeders":   {Selector: []string{".torrent-info-text-seeders"}},
			"leechers":  {Selector: []string{".torrent-info-text-leechers"}},
			"completed": {Selector: []string{".torrent-info-text-finished"}},
			"time":      {Selector: []string{".torrent-info-text-added span[title]"}, Attr: "title"},
		}
	}
	return d.NexusPHPDriver.SearchPage(ctx, tr, cp, keyword, imdbID, categories, page)
}

func stripHTMLTags(raw string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(fmt.Sprintf("<div>%s</div>", raw)))
	if err != nil {
		return strings.TrimSpace(raw)
	}
	return strings.TrimSpace(doc.Text())
}
