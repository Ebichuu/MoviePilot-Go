package custom

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// HDDolbyDriver 实现杜比 (52) 的独立 API 域搜索和带 downhash 的 Cookie 二阶段下载。
type HDDolbyDriver struct {
	schemas.NexusPHPDriver
}

func (d *HDDolbyDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "nexusphp")
}

func hddolbyAPIURL(ms site.MergedSite) string {
	if ms.Setting.Custom != nil {
		if raw, ok := ms.Setting.Custom["api_url"]; ok && strings.TrimSpace(fmt.Sprint(raw)) != "" {
			return strings.TrimSpace(fmt.Sprint(raw))
		}
	}
	u, err := url.Parse(ms.EffectiveURL())
	if err != nil || u.Host == "" {
		return ms.EffectiveURL()
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == "uhddolby.com" {
		return u.Scheme + "://www.uhddolby.com"
	}
	return u.Scheme + "://api." + host
}

func (d *HDDolbyDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	// 如果没有配置 APIKey，自动回退到标准 NexusPHP HTML 搜索
	if strings.TrimSpace(ms.Setting.APIKey) == "" {
		return d.NexusPHPDriver.SearchPage(ctx, tr, ms, keyword, imdbID, categories, page)
	}
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		kw = strings.TrimSpace(imdbID)
	}
	cats := []any{401, 402, 403, 404, 405}
	if len(categories) > 0 {
		var parsed []any
		for _, c := range categories {
			if n, err := strconv.Atoi(strings.TrimSpace(c)); err == nil && n > 0 {
				parsed = append(parsed, n)
			}
		}
		if len(parsed) > 0 {
			cats = parsed
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"keyword":     kw,
		"page_number": page,
		"page_size":   100,
		"categories":  cats,
		"visible":     1,
	})
	req := schemas.BaseRequest(ms, "/api/v1/torrent/search")
	req.BaseURL = hddolbyAPIURL(ms)
	req.Method = http.MethodPost
	req.ContentType = "application/json"
	req.Body = payload
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	doc, err := engine.DecodeJSON(resp.Body)
	if err != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusParseError, Message: err.Error()}, err
	}
	if engine.LookupJSON(doc, "error") != nil {
		return site.SiteResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusNetworkError, Message: "HDDolby API 返回错误"}, errors.New("HDDolby API 返回错误")
	}
	items, _ := engine.LookupJSON(doc, "data").([]any)
	resources := make([]site.Resource, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rid := strings.TrimSpace(engine.ValueString(item["id"]))
		downhash := strings.TrimSpace(engine.ValueString(item["downhash"]))
		title := strings.TrimSpace(engine.ValueString(item["name"]))
		if rid == "" || downhash == "" || title == "" {
			continue
		}
		dlID := base64.RawURLEncoding.EncodeToString([]byte(rid + "\n" + downhash))
		downFactor, upFactor := hddolbyPromo(engine.ValueInt(item["promotion_time_type"]))
		resources = append(resources, site.Resource{
			SiteID:               ms.Setting.SiteID,
			Site:                 ms.EffectiveName(),
			Title:                title,
			Description:          strings.TrimSpace(engine.ValueString(item["small_descr"])),
			DetailURL:            schemas.ResolveAbsoluteURL(ms.EffectiveURL(), "/details.php?id="+url.QueryEscape(rid)+"&hit=1"),
			DownloadURL:          fmt.Sprintf("/api/v1/resource/download/%d/%s", ms.Setting.SiteID, dlID),
			TorrentID:            rid,
			DownloadID:           dlID,
			SizeBytes:            engine.ValueInt64(item["size"]),
			Seeders:              engine.ValueInt(item["seeders"]),
			Peers:                engine.ValueInt(item["leechers"]),
			Grabs:                engine.ValueInt(item["times_completed"]),
			PublishedAt:          engine.ParseTime(engine.ValueString(item["added"])),
			FreeDate:             engine.ParseTime(engine.ValueString(item["promotion_until"])),
			CategoryID:           strings.TrimSpace(engine.ValueString(item["category"])),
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

func (d *HDDolbyDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	if rawID := strings.TrimSpace(ref.DownloadID); rawID != "" {
		if decoded, err := base64.RawURLEncoding.DecodeString(rawID); err == nil {
			parts := strings.SplitN(string(decoded), "\n", 2)
			if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
				dlPath := "/download.php?id=" + url.QueryEscape(parts[0]) + "&downhash=" + url.QueryEscape(parts[1])
				return service.DirectDownloadTorrent(ctx, tr, ms, dlPath)
			}
		}
	}
	return d.NexusPHPDriver.Download(ctx, tr, ms, ref)
}

func hddolbyPromo(v int) (float64, float64) {
	switch v {
	case 2:
		return 0, 1
	case 3, 4, 6:
		return 1, 2
	case 5:
		return 0.5, 1
	case 7:
		return 0.3, 1
	default:
		return 1, 1
	}
}
