package subscriptionflow

import (
	"context"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

// SearchQuery 是订阅搜索传给站点服务的查询参数。
type SearchQuery struct {
	Keyword    string
	Categories []string
	Page       int
	Limit      int
}

// SearchEvent 是单个站点搜索完成的事件。
type SearchEvent struct {
	Site      string
	SiteID    int
	Status    site.Status
	Resources []site.Resource
	Error     string
}

// SiteAdapter 是订阅搜索和 RSS 流程对单个已启用站点的最小抽象。
type SiteAdapter interface {
	Name() string
}

// SiteIDAdapter 暴露站点的全局稳定编号。
type SiteIDAdapter interface {
	SiteID() int
}

// RSSFetcher 暴露单站点 RSS 拉取能力。
type RSSFetcher interface {
	FetchRSS(ctx context.Context, req site.RSSRequest) (site.RSSResult, error)
}

// RSSCursorSource 暴露站点 RSS 游标键与拉取能力。
type RSSCursorSource interface {
	RSSFetcher
	RSSCursorKey() string
}

// RSSNoCacheSource 标记站点是否启用无缓存覆盖语义（NO_CACHE_SITE_KEY）。
type RSSNoCacheSource interface {
	RSSNoCache() bool
}

// RSSIntervalSource 暴露站点单独配置的 RSS 刷新间隔（默认 30 分钟，最短 1 分钟）。
type RSSIntervalSource interface {
	RSSInterval() time.Duration
}

// SiteServiceBridge 将统一的 site/service.DefaultService 桥接为订阅与 RSS 流程所需的 Searcher 与 AdapterProvider。
type SiteServiceBridge struct {
	svc *service.DefaultService
}

// NewSiteServiceBridge 创建基于统一站点服务的订阅桥接器。
func NewSiteServiceBridge(svc *service.DefaultService) *SiteServiceBridge {
	return &SiteServiceBridge{svc: svc}
}

// Snapshot 返回当前全部启用站点的轻量句柄（所有操作统一经 site.Service 发出）。
func (b *SiteServiceBridge) Snapshot() []SiteAdapter {
	if b == nil || b.svc == nil {
		return nil
	}
	settings := b.svc.EnabledSiteSettings()
	out := make([]SiteAdapter, 0, len(settings))
	for _, st := range settings {
		ms, ok := b.svc.MergedSite(st.SiteID)
		if !ok {
			continue
		}
		kind, ver := b.svc.ResolverMeta(st.SiteID)
		out = append(out, &bridgedSiteHandle{
			svc:             b.svc,
			ms:              ms,
			resolverKind:    kind,
			resolverVersion: ver,
		})
	}
	return out
}

// Search 通过统一站点服务并发搜索指定站点列表。
func (b *SiteServiceBridge) Search(
	ctx context.Context,
	adapters []SiteAdapter,
	query SearchQuery,
	onEvent func(SearchEvent),
) ([]site.Resource, error) {
	if b == nil || b.svc == nil || len(adapters) == 0 {
		return []site.Resource{}, nil
	}
	siteIDs := make([]int, 0, len(adapters))
	for _, a := range adapters {
		if identified, ok := a.(SiteIDAdapter); ok && identified.SiteID() > 0 {
			siteIDs = append(siteIDs, identified.SiteID())
		}
	}
	results, err := b.svc.Search(ctx, site.SearchRequest{
		Keyword:    query.Keyword,
		Categories: query.Categories,
		SiteIDs:    siteIDs,
		Page:       query.Page,
		Limit:      query.Limit,
	}, func(sr site.SiteResult) {
		if onEvent != nil {
			errMsg := ""
			if sr.Status.IsFailure() {
				errMsg = sr.Message
				if errMsg == "" {
					errMsg = sr.Status.Label()
				}
			}
			onEvent(SearchEvent{
				Site:      sr.Site,
				SiteID:    sr.SiteID,
				Status:    sr.Status,
				Resources: sr.Resources,
				Error:     errMsg,
			})
		}
	})
	all := make([]site.Resource, 0)
	for _, sr := range results {
		if !sr.Status.IsFailure() {
			all = append(all, sr.Resources...)
		}
	}
	return all, err
}

type bridgedSiteHandle struct {
	svc             *service.DefaultService
	ms              site.MergedSite
	resolverKind    string
	resolverVersion int16
}

func (h *bridgedSiteHandle) Name() string           { return h.ms.EffectiveName() }
func (h *bridgedSiteHandle) SiteID() int            { return h.ms.Setting.SiteID }
func (h *bridgedSiteHandle) ResolverKind() string   { return h.resolverKind }
func (h *bridgedSiteHandle) ResolverVersion() int16 { return h.resolverVersion }

func (h *bridgedSiteHandle) ResolveDownload(ctx context.Context, resourceID string) (site.TorrentFile, error) {
	resolver, err := h.svc.ResolveDownloadResolver(h.ms.Setting.SiteID, h.resolverKind, h.resolverVersion)
	if err != nil {
		return site.TorrentFile{}, err
	}
	return resolver.ResolveDownload(ctx, resourceID)
}

func (h *bridgedSiteHandle) RSSCursorKey() string {
	rssURL := strings.TrimSpace(h.ms.Setting.RSSURL)
	if rssURL == "" || !h.ms.Setting.RSSEnabled {
		return ""
	}
	return service.RSSCursorKey(h.ms.Setting.SiteID, rssURL)
}

func (h *bridgedSiteHandle) RSSNoCache() bool {
	if h.svc == nil || h.svc.Transport() == nil {
		return false
	}
	tr := h.svc.Transport()
	return tr.IsNoCacheSite(h.ms.EffectiveName()) || tr.IsNoCacheSite(h.ms.EffectiveURL()) || tr.IsNoCacheSite(h.ms.Def.Key)
}

func (h *bridgedSiteHandle) RSSInterval() time.Duration {
	minutes := h.ms.EffectiveRSSInterval()
	if minutes < 1 {
		minutes = 1
	}
	return time.Duration(minutes) * time.Minute
}

func (h *bridgedSiteHandle) FetchRSS(ctx context.Context, req site.RSSRequest) (site.RSSResult, error) {
	return h.svc.FetchRSS(ctx, h.ms.Setting.SiteID, req)
}

func rssItemKeyCompat(siteID int, guid, detailURL, downloadURL, title string, publishedAt time.Time, sizeBytes int64) string {
	return service.RSSItemKey(siteID, guid, detailURL, downloadURL, title, publishedAt, sizeBytes)
}
