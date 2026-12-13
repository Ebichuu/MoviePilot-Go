package schemas

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

// Registry 管理所有架构模板与专门站点驱动的分派。
type Registry struct {
	mu       sync.RWMutex
	schemas  map[string]service.Driver
	custom   map[string]service.Driver
	bySiteID map[int]service.Driver
}

var _ service.DriverResolver = (*Registry)(nil)

// NewRegistry 创建注册了内置全部架构模板的驱动注册表。
func NewRegistry() *Registry {
	r := &Registry{
		schemas:  make(map[string]service.Driver),
		custom:   make(map[string]service.Driver),
		bySiteID: make(map[int]service.Driver),
	}
	nexus := &NexusPHPDriver{}
	mt := &MTorrentDriver{}
	u3d := &Unit3DDriver{}
	gz := &GazelleDriver{}
	tz := &TorznabDriver{}
	rss := &RSSDriver{}
	gen := &GenericHTMLDriver{}

	r.RegisterSchema("nexusphp", nexus)
	r.RegisterSchema("mtorrent", mt)
	r.RegisterSchema("unit3d", u3d)
	r.RegisterSchema("gazelle", gz)
	r.RegisterSchema("gazellejsonapi", gz)
	r.RegisterSchema("torznab", tz)
	r.RegisterSchema("rss", rss)

	// 通用声明式模板承接其余架构（AvistazNetwork、Luminance、TBSource、DiscuzX、FileList、IPTorrents 等）
	for _, name := range []string{
		"generic", "html", "abstractbittorrentsite", "abstractprivatesite",
		"avistaznetwork", "luminance", "tbsource", "rartracker", "tcg",
		"fluxtorrent", "discuzx", "filelist", "iptorrents", "mikan",
		"rousipro", "yemapt", "sunnypt", "tnode", "torrentleech", "smallhorse",
	} {
		r.RegisterSchema(name, gen)
	}
	return r
}

// RegisterSchema 注册架构模板驱动。
func (r *Registry) RegisterSchema(name string, drv service.Driver) {
	if r == nil || drv == nil {
		return
	}
	r.mu.Lock()
	r.schemas[strings.ToLower(strings.TrimSpace(name))] = drv
	r.mu.Unlock()
}

// RegisterCustom 按名称与可选站点编号注册专门代码驱动。
func (r *Registry) RegisterCustom(name string, siteID int, drv service.Driver) {
	if r == nil || drv == nil {
		return
	}
	r.mu.Lock()
	if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
		r.custom[key] = drv
	}
	if siteID > 0 {
		r.bySiteID[siteID] = drv
	}
	r.mu.Unlock()
}

// HasSchema 检查架构名是否已注册（供静态检查与加载期校验使用）。
func (r *Registry) HasSchema(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.schemas[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// HasCustomHandler 检查专门驱动名或站点编号是否已注册（供加载期校验使用）。
func (r *Registry) HasCustomHandler(name string, siteID int) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
		if _, ok := r.custom[key]; ok {
			return true
		}
	}
	if siteID > 0 {
		if _, ok := r.bySiteID[siteID]; ok {
			return true
		}
	}
	return false
}

// SchemaNames 返回所有已注册架构模板名（升序），用于错误提示。
func (r *Registry) SchemaNames() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.schemas))
	for k := range r.schemas {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Resolve 按专门驱动（CustomHandler / SiteID）优先、架构模板其次的顺序返回驱动。
func (r *Registry) Resolve(def site.Definition) (service.Driver, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if handler := strings.ToLower(strings.TrimSpace(def.CustomHandler)); handler != "" {
		if drv, ok := r.custom[handler]; ok {
			return drv, true
		}
	}
	if def.ID > 0 {
		if drv, ok := r.bySiteID[def.ID]; ok {
			return drv, true
		}
	}
	if schema := strings.ToLower(strings.TrimSpace(def.Schema)); schema != "" {
		if drv, ok := r.schemas[schema]; ok {
			return drv, true
		}
	}
	return nil, false
}

// CustomResolverKind 按计划第七节规则生成专门站点的 resolver_kind：架构-站点编号。
func CustomResolverKind(ms site.MergedSite, fallbackSchema string) string {
	schema := strings.ToLower(strings.TrimSpace(ms.Def.Schema))
	if schema == "" {
		schema = strings.ToLower(strings.TrimSpace(fallbackSchema))
	}
	if schema == "" {
		schema = "custom"
	}
	id := ms.Setting.SiteID
	if id <= 0 {
		id = ms.Def.ID
	}
	if id > 0 {
		return fmt.Sprintf("%s-%d", schema, id)
	}
	return schema
}
