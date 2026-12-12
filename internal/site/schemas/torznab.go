package schemas

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// TorznabDriver 实现通用 Torznab XML 协议模板。
type TorznabDriver struct{}

var _ service.Driver = (*TorznabDriver)(nil)

func (d *TorznabDriver) ResolverKind(ms site.MergedSite) string { return "torznab" }

type torznabRSS struct {
	Channel struct {
		Items []torznabItem `xml:"item"`
	} `xml:"channel"`
}

type torznabItem struct {
	Title       string        `xml:"title"`
	GUID        string        `xml:"guid"`
	Link        string        `xml:"link"`
	Comments    string        `xml:"comments"`
	PubDate     string        `xml:"pubDate"`
	Size        int64         `xml:"size"`
	Description string        `xml:"description"`
	Category    string        `xml:"category"`
	Enclosure   torznabEnc    `xml:"enclosure"`
	Attrs       []torznabAttr `xml:"attr"`
}

type torznabEnc struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
}

type torznabAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

func (d *TorznabDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	q := url.Values{}
	q.Set("t", "search")
	if imdb := strings.TrimSpace(imdbID); imdb != "" {
		q.Set("imdbid", strings.TrimPrefix(strings.ToLower(imdb), "tt"))
	} else if kw := strings.TrimSpace(keyword); kw != "" {
		q.Set("q", kw)
	}
	if ms.Setting.APIKey != "" {
		q.Set("apikey", ms.Setting.APIKey)
	}
	if len(categories) > 0 {
		q.Set("cat", strings.Join(resolveCategoryIDs(ms.Def, categories), ","))
	}
	if page > 0 {
		q.Set("offset", strconv.Itoa(page*100))
	}
	path := "/api"
	if ms.Def.Search != nil && strings.TrimSpace(ms.Def.Search.Path) != "" {
		path = ms.Def.Search.Path
	}
	req := BaseRequest(ms, path)
	req.Query = q
	req.Headers = http.Header{"Accept": []string{"application/rss+xml, application/xml, text/xml"}}
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	var feed torznabRSS
	if err := xml.Unmarshal(resp.Body, &feed); err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: "解析 Torznab XML 失败"}, err
	}
	resources := make([]site.Resource, 0, len(feed.Channel.Items))
	for _, item := range feed.Channel.Items {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
		}
		dlURL := strings.TrimSpace(item.Enclosure.URL)
		if dlURL == "" {
			dlURL = strings.TrimSpace(item.Link)
		}
		detailURL := strings.TrimSpace(item.Comments)
		if detailURL == "" {
			detailURL = strings.TrimSpace(item.GUID)
		}
		sizeBytes := item.Size
		if sizeBytes <= 0 {
			sizeBytes = item.Enclosure.Length
		}
		seeders, peers, grabs := 0, 0, 0
		downFactor, upFactor := 1.0, 1.0
		imdb := ""
		for _, a := range item.Attrs {
			switch strings.ToLower(strings.TrimSpace(a.Name)) {
			case "size":
				if sizeBytes <= 0 {
					sizeBytes = engine.ParseSize(a.Value)
				}
			case "seeders":
				seeders = engine.ParseInt(a.Value)
			case "peers":
				peers = engine.ParseInt(a.Value)
			case "grabs":
				grabs = engine.ParseInt(a.Value)
			case "downloadvolumefactor":
				if v, err := strconv.ParseFloat(a.Value, 64); err == nil {
					downFactor = v
				}
			case "uploadvolumefactor":
				if v, err := strconv.ParseFloat(a.Value, 64); err == nil {
					upFactor = v
				}
			case "imdb", "imdbid":
				imdb = engine.ExtractIMDbID(a.Value)
				if imdb == "" && a.Value != "" {
					imdb = "tt" + strings.TrimPrefix(a.Value, "tt")
				}
			}
		}
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(item.Description),
			DetailURL:            detailURL,
			DownloadURL:          dlURL,
			SizeBytes:            sizeBytes,
			Seeders:              seeders,
			Peers:                peers,
			Grabs:                grabs,
			PublishedAt:          engine.ParseTime(item.PubDate),
			IMDBID:               imdb,
			Category:             strings.TrimSpace(item.Category),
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

func (d *TorznabDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *TorznabDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return service.DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}

func (d *TorznabDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	return data, nil
}

func (d *TorznabDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "Torznab 无需签到"}, nil
}

func (d *TorznabDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "", errors.New("Torznab 使用 API Key，无需刷新 Cookie")
}

func (d *TorznabDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	q := url.Values{"t": {"caps"}}
	if ms.Setting.APIKey != "" {
		q.Set("apikey", ms.Setting.APIKey)
	}
	path := "/api"
	if ms.Def.Search != nil && strings.TrimSpace(ms.Def.Search.Path) != "" {
		path = ms.Def.Search.Path
	}
	req := BaseRequest(ms, path)
	req.Query = q
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message, Recordable: true}, resp.Err
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *TorznabDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	if cred.APIKey != "" {
		ms.Setting.APIKey = cred.APIKey
	}
	return d.Test(ctx, tr, ms)
}
