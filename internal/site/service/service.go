package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

const (
	DefaultMaxConcurrency   = 20
	DefaultSiteTimeout      = 30 * time.Second
	DefaultSearchLimit      = 100
	DefaultResolverVersion  = int16(1)
	maxIconBytes            = 128 << 10
	maxDiscoveryHTMLBytes   = 2 << 20
	maxTorrentDownloadBytes = 8 << 20
)

// ErrAllSitesFailed 表示参与本次搜索的全部站点均失败。
var ErrAllSitesFailed = errors.New("所有站点搜索失败")

// ErrSiteNotFound 表示请求的站点未在用户已添加站点中找到。
var ErrSiteNotFound = errors.New("站点不存在或未添加")

// Driver 是架构模板与专门站点代码共同实现的执行接口。
type Driver interface {
	// ResolverKind 返回写入下载计划的解析器标识，例如 nexusphp、mtorrent-23。
	ResolverKind(ms site.MergedSite) string
	// SearchPage 搜索单个关键词的单页结果。
	SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, keyword string, imdbID string, categories []string, page int) (site.SiteResult, error)
	// FetchRSS 拉取站点 RSS（可选，默认由通用 RSS 解析处理）。
	FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error)
	// Download 下载种子文件。
	Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error)
	// UserData 读取用户数据。
	UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error)
	// CheckIn 站点签到。
	CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error)
	// RenewCookie 使用账号密码换取 Cookie。
	RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error)
	// Test 只读连通性与鉴权测试。
	Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error)
	// VerifyCredential 验证 passkey / API Key（用于站点认证）。
	VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error)
}

// DriverResolver 根据站点定义选择对应的专门代码驱动或架构模板驱动。
type DriverResolver interface {
	Resolve(def site.Definition) (Driver, bool)
}

// SettingsLoader 从数据库加载用户已添加的站点配置。
type SettingsLoader func(ctx context.Context) ([]site.UserSetting, error)

// CatalogLoader 重新加载内置与外部覆盖站点定义目录。
type CatalogLoader func(ctx context.Context) (site.Catalog, error)

// Config 描述站点服务初始化参数。
type Config struct {
	Transport      *transport.Transport
	Catalog        site.Catalog
	CatalogLoader  CatalogLoader
	SettingsLoader SettingsLoader
	Drivers        DriverResolver
	MaxConcurrency int
	DefaultTimeout time.Duration
	Logger         *slog.Logger
}

// DefaultService 实现 site.Service，是程序其他部分访问站点的唯一入口。
type DefaultService struct {
	tr             *transport.Transport
	catalogLoader  CatalogLoader
	settingsLoader SettingsLoader
	drivers        DriverResolver
	logger         *slog.Logger
	defaultTimeout time.Duration

	mu             sync.RWMutex
	maxConcurrency int
	catalog        site.Catalog
	settings       map[int]site.UserSetting
	orderedIDs     []int

	lastMu      sync.RWMutex
	lastResults []site.Resource
	lastRequest site.SearchRequest
}

var _ site.Service = (*DefaultService)(nil)

// New 创建站点服务实例。
func New(cfg Config) (*DefaultService, error) {
	if cfg.Transport == nil {
		return nil, errors.New("站点出口 transport 不能为空")
	}
	maxConc := cfg.MaxConcurrency
	if maxConc < 1 || maxConc > 128 {
		maxConc = DefaultMaxConcurrency
	}
	timeout := cfg.DefaultTimeout
	if timeout <= 0 {
		timeout = DefaultSiteTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &DefaultService{
		tr:             cfg.Transport,
		catalogLoader:  cfg.CatalogLoader,
		settingsLoader: cfg.SettingsLoader,
		drivers:        cfg.Drivers,
		logger:         logger,
		defaultTimeout: timeout,
		maxConcurrency: maxConc,
		catalog:        cfg.Catalog,
		settings:       make(map[int]site.UserSetting),
	}
	return s, nil
}

// Transport 返回底层唯一出口（供运行时配置代理、FlareSolverr、私网开关等）。
func (s *DefaultService) Transport() *transport.Transport {
	return s.tr
}

// SetMaxConcurrency 动态调整跨站同时搜索数（默认 20）。
func (s *DefaultService) SetMaxConcurrency(n int) {
	if s == nil || n < 1 || n > 128 {
		return
	}
	s.mu.Lock()
	s.maxConcurrency = n
	s.mu.Unlock()
}

// MaxConcurrency 返回当前跨站同时搜索上限。
func (s *DefaultService) MaxConcurrency() int {
	if s == nil {
		return DefaultMaxConcurrency
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.maxConcurrency
}

// SetSettings 直接替换内存中的用户站点设置（用于测试或直接注入）。
func (s *DefaultService) SetSettings(list []site.UserSetting) {
	if s == nil {
		return
	}
	m := make(map[int]site.UserSetting, len(list))
	ordered := make([]int, 0, len(list))
	sorted := append([]site.UserSetting(nil), list...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority < sorted[j].Priority
		}
		return sorted[i].SiteID < sorted[j].SiteID
	})
	for _, item := range sorted {
		if item.SiteID <= 0 {
			continue
		}
		m[item.SiteID] = item
		ordered = append(ordered, item.SiteID)
	}
	s.mu.Lock()
	s.settings = m
	s.orderedIDs = ordered
	s.mu.Unlock()
}

// Catalog 返回当前站点定义目录。
func (s *DefaultService) Catalog() site.Catalog {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.catalog
}

// Reload 重新加载站点定义覆盖目录和用户已添加的站点设置。
func (s *DefaultService) Reload(ctx context.Context) error {
	if s == nil {
		return errors.New("站点服务未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.catalogLoader != nil {
		cat, err := s.catalogLoader(ctx)
		if err != nil {
			return fmt.Errorf("重新加载站点定义目录失败: %w", err)
		}
		s.mu.Lock()
		s.catalog = cat
		s.mu.Unlock()
	}
	if s.settingsLoader != nil {
		list, err := s.settingsLoader(ctx)
		if err != nil {
			return fmt.Errorf("重新加载用户站点设置失败: %w", err)
		}
		s.SetSettings(list)
		for _, item := range list {
			s.tr.ResetSiteState(item.SiteID)
		}
	}
	return nil
}

// SiteState 返回单个站点的运行态（未验证/正常/暂停/失败原因）。
func (s *DefaultService) SiteState(siteID int) site.SiteRuntimeState {
	if s == nil || s.tr == nil {
		return site.SiteRuntimeState{SiteID: siteID, Status: site.StatusUnknown}
	}
	return s.tr.SiteState(siteID)
}

// AllSiteStates 返回全部站点运行态。
func (s *DefaultService) AllSiteStates() map[int]site.SiteRuntimeState {
	if s == nil || s.tr == nil {
		return map[int]site.SiteRuntimeState{}
	}
	return s.tr.AllSiteStates()
}

// ClearLastSearch 清空上次搜索缓存。
func (s *DefaultService) ClearLastSearch() {
	if s == nil {
		return
	}
	s.lastMu.Lock()
	s.lastResults = nil
	s.lastRequest = site.SearchRequest{}
	s.lastMu.Unlock()
}

// LastSearchResults 返回最近一次成功搜索结果的副本。
func (s *DefaultService) LastSearchResults() []site.Resource {
	if s == nil {
		return nil
	}
	s.lastMu.RLock()
	defer s.lastMu.RUnlock()
	return append([]site.Resource(nil), s.lastResults...)
}

// LastSearchRequest 返回最近一次成功搜索的请求参数。
func (s *DefaultService) LastSearchRequest() site.SearchRequest {
	if s == nil {
		return site.SearchRequest{}
	}
	s.lastMu.RLock()
	defer s.lastMu.RUnlock()
	return s.lastRequest
}

// ResolverMeta 返回写入下载计划的解析器种类和版本号（从 1 开始）。
func (s *DefaultService) ResolverMeta(siteID int) (string, int16) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return "", 0
	}
	if s.drivers != nil {
		if drv, found := s.drivers.Resolve(ms.Def); found {
			if kind := strings.TrimSpace(drv.ResolverKind(ms)); kind != "" {
				return kind, DefaultResolverVersion
			}
		}
	}
	return defaultResolverKind(ms.Def), DefaultResolverVersion
}

type serviceDownloadResolver struct {
	svc     *DefaultService
	siteID  int
	kind    string
	version int16
}

func (r serviceDownloadResolver) ResolverKind() string   { return r.kind }
func (r serviceDownloadResolver) ResolverVersion() int16 { return r.version }
func (r serviceDownloadResolver) ResolveDownload(ctx context.Context, resourceID string) (site.TorrentFile, error) {
	ref := site.DownloadRef{
		SiteID:          r.siteID,
		ResolverKind:    r.kind,
		ResolverVersion: r.version,
	}
	trimmed := strings.TrimSpace(resourceID)
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") || strings.HasPrefix(strings.ToLower(trimmed), "https://") || strings.HasPrefix(trimmed, "/") {
		ref.DownloadURL = trimmed
	} else {
		ref.DownloadID = trimmed
		ref.TorrentID = trimmed
	}
	return r.svc.Download(ctx, ref)
}

// DownloadResolverForSite 返回绑定指定站点的版本化下载解析器（底层经 Service.Download 走唯一出口）。
func (s *DefaultService) DownloadResolverForSite(siteID int) (site.VersionedDownloadResolver, bool) {
	if s == nil || siteID <= 0 {
		return nil, false
	}
	kind, version := s.ResolverMeta(siteID)
	if kind == "" || version < 1 {
		return nil, false
	}
	return serviceDownloadResolver{svc: s, siteID: siteID, kind: kind, version: version}, true
}

// ResolveDownloadResolver 按持久化的 siteID、resolver_kind 和版本返回下载解析器。
func (s *DefaultService) ResolveDownloadResolver(siteID int, kind string, version int16) (site.VersionedDownloadResolver, error) {
	if s == nil || siteID <= 0 {
		return nil, ErrSiteNotFound
	}
	currentKind, currentVer := s.ResolverMeta(siteID)
	if currentKind == "" {
		return nil, ErrSiteNotFound
	}
	if strings.TrimSpace(kind) != "" && !strings.EqualFold(strings.TrimSpace(kind), currentKind) {
		return nil, fmt.Errorf("站点 %d 下载解析器类型已变更（期望 %s，当前 %s）", siteID, kind, currentKind)
	}
	if version > 0 && version != currentVer {
		return nil, fmt.Errorf("站点 %d 下载解析器版本不匹配（期望 %d，当前 %d）", siteID, version, currentVer)
	}
	return serviceDownloadResolver{svc: s, siteID: siteID, kind: currentKind, version: currentVer}, nil
}

// MergedSite 返回某个已添加站点合并定义和设置后的只读副本。
func (s *DefaultService) MergedSite(siteID int) (site.MergedSite, bool) {
	return s.resolveMergedSite(siteID)
}

// EnabledSiteSettings 返回所有已启用站点的用户设置副本（按优先级和编号排序）。
func (s *DefaultService) EnabledSiteSettings() []site.UserSetting {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]site.UserSetting, 0, len(s.orderedIDs))
	for _, id := range s.orderedIDs {
		st := s.settings[id]
		if st.Enabled {
			out = append(out, st)
		}
	}
	return out
}

// AllSiteSettings 返回所有已添加站点的用户设置副本（含停用，按优先级和编号排序）。
func (s *DefaultService) AllSiteSettings() []site.UserSetting {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]site.UserSetting, 0, len(s.orderedIDs))
	for _, id := range s.orderedIDs {
		out = append(out, s.settings[id])
	}
	return out
}

// Search 按计划第七节规则并发搜索多个已添加站点。
func (s *DefaultService) Search(ctx context.Context, req site.SearchRequest, onSite func(site.SiteResult)) ([]site.SiteResult, error) {
	if s == nil {
		return nil, errors.New("站点服务未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targets := s.selectSearchSites(req.SiteIDs)
	if len(targets) == 0 {
		return []site.SiteResult{}, nil
	}

	limit := req.Limit
	if limit < 1 || limit > 200 {
		limit = DefaultSearchLimit
	}
	req.Limit = limit
	if req.Page < 0 {
		req.Page = 0
	}
	if req.MaxPages < 1 {
		req.MaxPages = 1
	}

	maxConc := s.MaxConcurrency()
	if maxConc > len(targets) {
		maxConc = len(targets)
	}
	sem := make(chan struct{}, maxConc)
	resultCh := make(chan site.SiteResult, len(targets))

	var wg sync.WaitGroup
	for idx, ms := range targets {
		wg.Add(1)
		go func(order int, merged site.MergedSite) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				resultCh <- site.SiteResult{
					SiteID:  merged.Setting.SiteID,
					Site:    merged.EffectiveName(),
					Status:  site.StatusNetworkError,
					Message: ctx.Err().Error(),
				}
				return
			}
			res := s.searchOneSite(ctx, merged, req, order+1)
			resultCh <- res
		}(idx, ms)
	}

	go func() {
		wg.Wait()
		close(resultCh)
	}()

	siteResults := make([]site.SiteResult, 0, len(targets))
	allResources := make([]site.Resource, 0, len(targets)*4)
	failedCount := 0
	var errMessages []string

	for res := range resultCh {
		siteResults = append(siteResults, res)
		if res.Status.IsFailure() {
			failedCount++
			if res.Message != "" {
				errMessages = append(errMessages, fmt.Sprintf("%s: %s", res.Site, res.Message))
			} else {
				errMessages = append(errMessages, fmt.Sprintf("%s: %s", res.Site, res.Status.Label()))
			}
		} else {
			allResources = append(allResources, res.Resources...)
		}
		if onSite != nil {
			onSite(res)
		}
	}

	if err := ctx.Err(); err != nil {
		return siteResults, err
	}

	if len(targets) > 0 && failedCount == len(targets) && len(errMessages) > 0 {
		return siteResults, fmt.Errorf("%w: %s", ErrAllSitesFailed, strings.Join(errMessages, "; "))
	}

	allResources = DeduplicateResources(allResources)
	sort.SliceStable(allResources, func(i, j int) bool {
		if allResources[i].Seeders == allResources[j].Seeders {
			return allResources[i].PublishedAt.After(allResources[j].PublishedAt)
		}
		return allResources[i].Seeders > allResources[j].Seeders
	})

	s.lastMu.Lock()
	s.lastResults = append([]site.Resource(nil), allResources...)
	s.lastRequest = req
	s.lastMu.Unlock()

	return siteResults, nil
}

func (s *DefaultService) searchOneSite(ctx context.Context, ms site.MergedSite, req site.SearchRequest, siteOrder int) site.SiteResult {
	start := time.Now()
	siteID := ms.Setting.SiteID
	siteName := ms.EffectiveName()

	// 检查定义是否有误
	if ms.Def.Schema == "" && ms.Def.CustomHandler == "" {
		return site.SiteResult{
			SiteID:    siteID,
			Site:      siteName,
			Status:    site.StatusInvalidDef,
			Message:   "站点定义缺少架构配置，暂不可用",
			ElapsedMs: time.Since(start).Milliseconds(),
		}
	}

	// 检查暂停状态（暂停中的站直接跳过）
	if st := s.tr.SiteState(siteID); st.Status == site.StatusPaused {
		msg := "站点已暂停"
		if st.Reason != "" {
			msg = fmt.Sprintf("站点已暂停（%s）", st.Reason)
		}
		return site.SiteResult{
			SiteID:    siteID,
			Site:      siteName,
			Status:    site.StatusPaused,
			Message:   msg,
			ElapsedMs: time.Since(start).Milliseconds(),
		}
	}

	// 检查必填设置是否已填
	if missing := missingRequiredInputs(ms); len(missing) > 0 {
		return site.SiteResult{
			SiteID:    siteID,
			Site:      siteName,
			Status:    site.StatusMissingConfig,
			Message:   "必填设置未填写：" + strings.Join(missing, "、"),
			ElapsedMs: time.Since(start).Milliseconds(),
		}
	}

	drv, ok := s.resolveDriver(ms.Def)
	if !ok {
		return site.SiteResult{
			SiteID:    siteID,
			Site:      siteName,
			Status:    site.StatusInvalidDef,
			Message:   fmt.Sprintf("不支持的站点架构：%s", ms.Def.Schema),
			ElapsedMs: time.Since(start).Milliseconds(),
		}
	}

	// 单站独立超时，超时只影响当前站。
	timeout := s.siteTimeout(ms)
	siteCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	keywords := buildKeywordList(req)
	stopWhenMatched := true
	if req.StopWhenMatched != nil {
		stopWhenMatched = *req.StopWhenMatched
	}

	var collected []site.Resource
	lastStatus := site.StatusEmpty
	lastMsg := ""

	for _, kw := range keywords {
		var kwResources []site.Resource
		for p := 0; p < req.MaxPages; p++ {
			pageNum := req.Page + p
			res, err := drv.SearchPage(siteCtx, s.tr, ms, kw, req.IMDBID, req.Categories, pageNum)
			if err != nil && !res.Status.IsFailure() {
				res.Status = site.StatusNetworkError
				res.Message = err.Error()
			}
			if res.Status.IsFailure() {
				lastStatus = res.Status
				lastMsg = res.Message
				// 任何失败状态中止该站后续关键词与页码尝试
				return site.SiteResult{
					SiteID:    siteID,
					Site:      siteName,
					Status:    lastStatus,
					Message:   lastMsg,
					ElapsedMs: time.Since(start).Milliseconds(),
				}
			}
			if len(res.Resources) == 0 {
				break
			}
			kwResources = append(kwResources, res.Resources...)
			if len(kwResources) >= req.Limit {
				break
			}
		}
		if len(kwResources) > 0 {
			collected = append(collected, kwResources...)
			if stopWhenMatched {
				break
			}
		}
	}

	for i := range collected {
		collected[i].Site = siteName
		if collected[i].SiteID == 0 {
			collected[i].SiteID = siteID
		}
		if collected[i].PriOrder == 0 {
			collected[i].PriOrder = ms.Setting.Priority
		}
		if collected[i].SiteOrder == 0 {
			collected[i].SiteOrder = siteOrder
		}
	}
	collected = DeduplicateResources(collected)
	if len(collected) > req.Limit {
		collected = collected[:req.Limit]
	}

	status := site.StatusOK
	if len(collected) == 0 {
		status = site.StatusEmpty
		s.tr.RecordOutcome(siteID, site.StatusEmpty, "")
	} else {
		s.tr.RecordOutcome(siteID, site.StatusOK, "")
	}
	return site.SiteResult{
		SiteID:    siteID,
		Site:      siteName,
		Status:    status,
		Message:   lastMsg,
		Resources: collected,
		ElapsedMs: time.Since(start).Milliseconds(),
	}
}

// Browse 浏览单个站点的资源列表页。
func (s *DefaultService) Browse(ctx context.Context, siteID int, req site.BrowseRequest) (site.SiteResult, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.SiteResult{SiteID: siteID, Status: site.StatusMissingConfig, Message: ErrSiteNotFound.Error()}, ErrSiteNotFound
	}
	limit := req.Limit
	if limit < 1 || limit > 200 {
		limit = DefaultSearchLimit
	}
	searchReq := site.SearchRequest{
		Keyword:    req.Keyword,
		Categories: req.Categories,
		Page:       req.Page,
		MaxPages:   1,
		Limit:      limit,
	}
	res := s.searchOneSite(ctx, ms, searchReq, 1)
	if res.Status.IsFailure() {
		return res, errors.New(res.Message)
	}
	return res, nil
}

// FetchRSS 拉取单个站点的 RSS 增量条目。
func (s *DefaultService) FetchRSS(ctx context.Context, siteID int, req site.RSSRequest) (site.RSSResult, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.RSSResult{SiteID: siteID, Status: site.StatusMissingConfig, Message: ErrSiteNotFound.Error()}, ErrSiteNotFound
	}
	if strings.TrimSpace(req.RSSURL) == "" {
		req.RSSURL = strings.TrimSpace(ms.Setting.RSSURL)
	}
	if req.Limit < 1 || req.Limit > 500 {
		req.Limit = 200
	}
	if drv, found := s.resolveDriver(ms.Def); found {
		siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
		defer cancel()
		res, err := drv.FetchRSS(siteCtx, s.tr, ms, req)
		if res.SiteID == 0 {
			res.SiteID = siteID
		}
		if res.Site == "" {
			res.Site = ms.EffectiveName()
		}
		if res.CursorKey == "" && req.RSSURL != "" {
			res.CursorKey = RSSCursorKey(siteID, req.RSSURL)
		}
		if s.tr.IsNoCacheSite(ms.EffectiveName()) || s.tr.IsNoCacheSite(ms.EffectiveURL()) || s.tr.IsNoCacheSite(ms.Def.Key) {
			res.NoCache = true
		}
		return res, err
	}
	return site.RSSResult{
		SiteID:  siteID,
		Site:    ms.EffectiveName(),
		Status:  site.StatusInvalidDef,
		Message: "站点不支持 RSS 拉取",
	}, errors.New("站点不支持 RSS 拉取")
}

// Download 下载种子文件（全部经唯一出口 transport）。
func (s *DefaultService) Download(ctx context.Context, ref site.DownloadRef) (site.TorrentFile, error) {
	ms, ok := s.resolveMergedSite(ref.SiteID)
	if !ok {
		// 即使站点未在设置中（如外部公开链接），若给出明确 URL 也不绕过 transport，必须由已添加站点或公开定义执行。
		return site.TorrentFile{}, ErrSiteNotFound
	}
	if drv, found := s.resolveDriver(ms.Def); found {
		siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
		defer cancel()
		return drv.Download(siteCtx, s.tr, ms, ref)
	}
	return DirectDownloadTorrent(ctx, s.tr, ms, ref.DownloadURL)
}

// DirectDownloadTorrent 是通用的通过 transport 直接下载种子文件的辅助方法。
func DirectDownloadTorrent(ctx context.Context, tr *transport.Transport, ms site.MergedSite, downloadURL string) (site.TorrentFile, error) {
	target := strings.TrimSpace(downloadURL)
	if target == "" {
		return site.TorrentFile{}, errors.New("种子下载地址为空")
	}
	resp := tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         ms.EffectiveURL(),
		PathOrURL:       target,
		Method:          http.MethodGet,
		Cookie:          ms.Setting.Cookie,
		APIKey:          ms.Setting.APIKey,
		Token:           ms.Setting.Token,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         time.Duration(ms.Setting.Timeout) * time.Second,
		MaxBodyBytes:    maxTorrentDownloadBytes,
		RateLimit:       ms.EffectiveRateLimit(),
		BypassAuthCheck: true,
	})
	if resp.Status.IsFailure() {
		return site.TorrentFile{}, errors.New(resp.Message)
	}
	if len(resp.Body) == 0 {
		return site.TorrentFile{}, errors.New("下载的种子内容为空")
	}
	ct := resp.Headers.Get("Content-Type")
	if strings.Contains(strings.ToLower(ct), "text/html") && resp.Body[0] != 'd' {
		return site.TorrentFile{}, errors.New("站点返回了网页而非种子文件，请检查 Cookie 或权限")
	}
	filename := parseFilenameFromDisposition(resp.Headers.Get("Content-Disposition"))
	if filename == "" {
		filename = fmt.Sprintf("site-%d.torrent", ms.Setting.SiteID)
	}
	if ct == "" {
		ct = "application/x-bittorrent"
	}
	return site.TorrentFile{
		Body:        resp.Body,
		ContentType: ct,
		Filename:    filename,
	}, nil
}

// UserData 读取单个站点的用户数据。
func (s *DefaultService) UserData(ctx context.Context, siteID int) (site.UserDataResult, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.UserDataResult{SiteID: siteID, Status: site.StatusMissingConfig}, ErrSiteNotFound
	}
	if missing := missingRequiredInputs(ms); len(missing) > 0 {
		msg := "必填设置未填写：" + strings.Join(missing, "、")
		return site.UserDataResult{
			SiteID: siteID,
			Domain: ms.Setting.Domain,
			Status: site.StatusMissingConfig,
			ErrMsg: &msg,
		}, errors.New(msg)
	}
	drv, found := s.resolveDriver(ms.Def)
	if !found {
		msg := fmt.Sprintf("不支持的站点架构：%s", ms.Def.Schema)
		return site.UserDataResult{
			SiteID: siteID,
			Domain: ms.Setting.Domain,
			Status: site.StatusInvalidDef,
			ErrMsg: &msg,
		}, errors.New(msg)
	}
	siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
	defer cancel()
	res, err := drv.UserData(siteCtx, s.tr, ms)
	res.SiteID = siteID
	if res.Domain == "" {
		res.Domain = ms.Setting.Domain
	}
	return res, err
}

// CheckIn 执行站点签到。
func (s *DefaultService) CheckIn(ctx context.Context, siteID int) (site.CheckInResult, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.CheckInResult{SiteID: siteID, Status: site.StatusMissingConfig, Message: ErrSiteNotFound.Error()}, ErrSiteNotFound
	}
	drv, found := s.resolveDriver(ms.Def)
	if !found {
		return site.CheckInResult{SiteID: siteID, Site: ms.EffectiveName(), Status: site.StatusInvalidDef, Message: "不支持的站点架构"}, errors.New("不支持的站点架构")
	}
	siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
	defer cancel()
	res, err := drv.CheckIn(siteCtx, s.tr, ms)
	res.SiteID = siteID
	if res.Site == "" {
		res.Site = ms.EffectiveName()
	}
	return res, err
}

// RenewCookie 使用账号密码向站点重新登录换取 Cookie。
func (s *DefaultService) RenewCookie(ctx context.Context, siteID int, cred site.Credentials) (string, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return "", ErrSiteNotFound
	}
	drv, found := s.resolveDriver(ms.Def)
	if !found {
		return "", errors.New("不支持的站点架构")
	}
	siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
	defer cancel()
	cookie, err := drv.RenewCookie(siteCtx, s.tr, ms, cred)
	if err == nil && cookie != "" {
		s.tr.ResetSiteState(siteID)
	}
	return cookie, err
}

// Test 测试单个站点连通性与凭据是否有效。
func (s *DefaultService) Test(ctx context.Context, siteID int) (site.TestResult, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.TestResult{SiteID: siteID, Status: site.StatusMissingConfig, Message: ErrSiteNotFound.Error()}, ErrSiteNotFound
	}
	if missing := missingRequiredInputs(ms); len(missing) > 0 {
		msg := "必填设置未填写：" + strings.Join(missing, "、")
		return site.TestResult{
			SiteID:     siteID,
			Site:       ms.EffectiveName(),
			Success:    false,
			Status:     site.StatusMissingConfig,
			Message:    msg,
			Recordable: false,
		}, errors.New(msg)
	}
	drv, found := s.resolveDriver(ms.Def)
	if !found {
		return site.TestResult{SiteID: siteID, Site: ms.EffectiveName(), Status: site.StatusInvalidDef, Message: "不支持的站点架构"}, errors.New("不支持的站点架构")
	}
	siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
	defer cancel()
	res, err := drv.Test(siteCtx, s.tr, ms)
	res.SiteID = siteID
	if res.Site == "" {
		res.Site = ms.EffectiveName()
	}
	if res.Success {
		s.tr.RecordOutcome(siteID, site.StatusOK, "")
	}
	return res, err
}

// VerifyCredential 验证指定站点的 passkey 或 API Key（供用户认证 `/api/v1/site/auth` 使用）。
func (s *DefaultService) VerifyCredential(ctx context.Context, siteID int, cred site.Credentials) (site.TestResult, error) {
	var def site.Definition
	var setting site.UserSetting
	if ms, ok := s.resolveMergedSite(siteID); ok {
		def = ms.Def
		setting = ms.Setting
	} else if cat := s.Catalog(); cat != nil {
		if d, ok := cat.ByID(siteID); ok {
			def = d
		} else if cred.SiteURL != "" {
			if d, ok := cat.ByDomain(cred.SiteURL); ok {
				def = d
			}
		}
	}
	if def.ID == 0 && strings.TrimSpace(cred.SiteURL) == "" {
		return site.TestResult{SiteID: siteID, Status: site.StatusMissingConfig, Message: "未找到对应的认证站点定义"}, ErrSiteNotFound
	}
	if setting.SiteID == 0 {
		setting.SiteID = def.ID
	}
	if strings.TrimSpace(cred.SiteURL) != "" {
		setting.URL = strings.TrimSpace(cred.SiteURL)
	}
	if setting.URL == "" {
		setting.URL = def.PrimaryURL()
	}
	if cred.APIKey != "" {
		setting.APIKey = cred.APIKey
	}
	if cred.Passkey != "" {
		setting.Passkey = cred.Passkey
	}
	if cred.Token != "" {
		setting.Token = cred.Token
	}
	if cred.Cookie != "" {
		setting.Cookie = cred.Cookie
	}
	ms := site.MergedSite{Def: def, Setting: setting}
	drv, found := s.resolveDriver(def)
	if !found {
		return site.TestResult{SiteID: def.ID, Site: ms.EffectiveName(), Status: site.StatusInvalidDef, Message: "不支持的站点架构"}, errors.New("不支持的站点架构")
	}
	siteCtx, cancel := context.WithTimeout(ctx, s.siteTimeout(ms))
	defer cancel()
	res, err := drv.VerifyCredential(siteCtx, s.tr, ms, cred)
	res.SiteID = def.ID
	if res.Site == "" {
		res.Site = ms.EffectiveName()
	}
	return res, err
}

// Icon 获取站点图标（先读首页 link[rel*=icon]，失败或被鉴权拦截时直接尝试 /favicon.ico）。
func (s *DefaultService) Icon(ctx context.Context, siteID int) (site.Icon, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return site.Icon{}, ErrSiteNotFound
	}
	baseURL := ms.EffectiveURL()
	if baseURL == "" {
		return site.Icon{}, errors.New("站点地址为空")
	}
	iconPath := "/favicon.ico"
	homeResp := s.tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         baseURL,
		Method:          http.MethodGet,
		Cookie:          ms.Setting.Cookie,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         s.siteTimeout(ms),
		MaxBodyBytes:    maxDiscoveryHTMLBytes,
		RateLimit:       ms.EffectiveRateLimit(),
		SkipPauseCheck:  true,
		BypassAuthCheck: true,
	})
	if !homeResp.Status.IsFailure() && len(homeResp.Body) > 0 {
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(homeResp.Body))); err == nil {
			doc.Find("head link[rel]").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
				rel := strings.ToLower(sel.AttrOr("rel", ""))
				if !isIconRel(rel) {
					return true
				}
				if href := strings.TrimSpace(sel.AttrOr("href", "")); href != "" {
					iconPath = href
					return false
				}
				return true
			})
		}
	}
	iconResp := s.tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         baseURL,
		PathOrURL:       iconPath,
		Method:          http.MethodGet,
		Cookie:          ms.Setting.Cookie,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         s.siteTimeout(ms),
		MaxBodyBytes:    maxIconBytes,
		RateLimit:       ms.EffectiveRateLimit(),
		SkipPauseCheck:  true,
		BypassAuthCheck: true,
	})
	if iconResp.Status.IsFailure() || len(iconResp.Body) == 0 {
		if iconPath != "/favicon.ico" {
			iconResp = s.tr.Do(ctx, transport.Request{
				SiteID:          ms.Setting.SiteID,
				SiteName:        ms.EffectiveName(),
				BaseURL:         baseURL,
				PathOrURL:       "/favicon.ico",
				Method:          http.MethodGet,
				Cookie:          ms.Setting.Cookie,
				UserAgent:       ms.Setting.UserAgent,
				Proxy:           ms.Setting.Proxy,
				Timeout:         s.siteTimeout(ms),
				MaxBodyBytes:    maxIconBytes,
				RateLimit:       ms.EffectiveRateLimit(),
				SkipPauseCheck:  true,
				BypassAuthCheck: true,
			})
		}
	}
	if iconResp.Status.IsFailure() || len(iconResp.Body) == 0 {
		return site.Icon{URL: iconResp.FinalURL}, iconResp.Err
	}
	return site.Icon{
		URL:    iconResp.FinalURL,
		Base64: base64.StdEncoding.EncodeToString(iconResp.Body),
	}, nil
}

// DiscoverRSS 从站点页面或已知生成端点发现 RSS 地址。
func (s *DefaultService) DiscoverRSS(ctx context.Context, siteID int) (string, error) {
	ms, ok := s.resolveMergedSite(siteID)
	if !ok {
		return "", ErrSiteNotFound
	}
	baseURL := ms.EffectiveURL()
	if baseURL == "" {
		return "", errors.New("站点地址为空")
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	homeResp := s.tr.Do(ctx, transport.Request{
		SiteID:          ms.Setting.SiteID,
		SiteName:        ms.EffectiveName(),
		BaseURL:         baseURL,
		Method:          http.MethodGet,
		Cookie:          ms.Setting.Cookie,
		UserAgent:       ms.Setting.UserAgent,
		Proxy:           ms.Setting.Proxy,
		Timeout:         s.siteTimeout(ms),
		MaxBodyBytes:    maxDiscoveryHTMLBytes,
		RateLimit:       ms.EffectiveRateLimit(),
		SkipPauseCheck:  true,
		BypassAuthCheck: true,
	})
	if !homeResp.Status.IsFailure() && len(homeResp.Body) > 0 {
		if doc, parseErr := goquery.NewDocumentFromReader(strings.NewReader(string(homeResp.Body))); parseErr == nil {
			var found string
			doc.Find("head link[rel]").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
				rel := strings.ToLower(sel.AttrOr("rel", ""))
				mediaType := strings.ToLower(sel.AttrOr("type", ""))
				if !strings.Contains(rel, "alternate") || (!strings.Contains(mediaType, "rss") && !strings.Contains(mediaType, "atom") && !strings.Contains(mediaType, "xml")) {
					return true
				}
				href := strings.TrimSpace(sel.AttrOr("href", ""))
				if href == "" {
					return true
				}
				if u, uerr := url.Parse(href); uerr == nil {
					found = base.ResolveReference(u).String()
					return false
				}
				return true
			})
			if found != "" {
				return found, nil
			}
		}
	}
	return s.discoverRSSSpecialRecipe(ctx, ms, base)
}

func (s *DefaultService) discoverRSSSpecialRecipe(ctx context.Context, ms site.MergedSite, base *url.URL) (string, error) {
	host := strings.TrimPrefix(strings.ToLower(base.Hostname()), "www.")
	switch host {
	case "star-space.net":
		resp := s.tr.Do(ctx, transport.Request{
			SiteID:         ms.Setting.SiteID,
			SiteName:       ms.EffectiveName(),
			BaseURL:        base.String(),
			PathOrURL:      "/p_rss/rss_create.php",
			Method:         http.MethodGet,
			Cookie:         ms.Setting.Cookie,
			UserAgent:      ms.Setting.UserAgent,
			Proxy:          ms.Setting.Proxy,
			Timeout:        s.siteTimeout(ms),
			MaxBodyBytes:   maxDiscoveryHTMLBytes,
			SkipPauseCheck: true,
		})
		if resp.Status.IsFailure() {
			return "", nil
		}
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body))); err == nil {
			if href := strings.TrimSpace(doc.Find(`a[href*="rss.php?key="]`).First().AttrOr("href", "")); href != "" {
				if u, err := url.Parse(href); err == nil {
					return base.ResolveReference(u).String(), nil
				}
			}
		}
	case "hdwing.org", "hdchina.org":
		form := url.Values{
			"inclbookmarked": {"0"},
			"items_per_page": {"50"},
			"showrows":       {"50"},
			"ismalldescr":    {"1"},
			"isize":          {"1"},
			"iuplder":        {"1"},
			"trackerssl":     {"1"},
			"linktype":       {"dl"},
			"exp":            {"180"},
		}
		resp := s.tr.Do(ctx, transport.Request{
			SiteID:         ms.Setting.SiteID,
			SiteName:       ms.EffectiveName(),
			BaseURL:        base.String(),
			PathOrURL:      "/getrss.php",
			Method:         http.MethodPost,
			ContentType:    "application/x-www-form-urlencoded",
			Body:           []byte(form.Encode()),
			Cookie:         ms.Setting.Cookie,
			UserAgent:      ms.Setting.UserAgent,
			Proxy:          ms.Setting.Proxy,
			Timeout:        s.siteTimeout(ms),
			MaxBodyBytes:   maxDiscoveryHTMLBytes,
			SkipPauseCheck: true,
		})
		if resp.Status.IsFailure() {
			return "", nil
		}
		if doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(resp.Body))); err == nil {
			if href := strings.TrimSpace(doc.Find("a.faqlink[href]").First().AttrOr("href", "")); href != "" {
				if u, err := url.Parse(href); err == nil {
					return base.ResolveReference(u).String(), nil
				}
			}
		}
	}
	return "", nil
}

func (s *DefaultService) resolveMergedSite(siteID int) (site.MergedSite, bool) {
	s.mu.RLock()
	setting, exists := s.settings[siteID]
	cat := s.catalog
	s.mu.RUnlock()
	if !exists {
		return site.MergedSite{}, false
	}
	var def site.Definition
	if cat != nil {
		if d, ok := cat.ByID(siteID); ok {
			def = d
		} else if setting.Domain != "" {
			if d, ok := cat.ByDomain(setting.Domain); ok {
				def = d
			}
		} else if setting.URL != "" {
			if d, ok := cat.ByDomain(setting.URL); ok {
				def = d
			}
		}
	}
	// 复制副本，确保不修改内置定义本身。
	return site.MergedSite{Def: def, Setting: setting}, true
}

func (s *DefaultService) selectSearchSites(filterIDs []int) []site.MergedSite {
	s.mu.RLock()
	ordered := append([]int(nil), s.orderedIDs...)
	settingsCopy := make(map[int]site.UserSetting, len(s.settings))
	for k, v := range s.settings {
		settingsCopy[k] = v
	}
	cat := s.catalog
	s.mu.RUnlock()

	var allow map[int]struct{}
	if len(filterIDs) > 0 {
		allow = make(map[int]struct{}, len(filterIDs))
		for _, id := range filterIDs {
			allow[id] = struct{}{}
		}
	}

	out := make([]site.MergedSite, 0, len(ordered))
	for _, id := range ordered {
		setting := settingsCopy[id]
		if !setting.Enabled {
			continue
		}
		if allow != nil {
			if _, ok := allow[id]; !ok {
				continue
			}
		} else if !setting.Searchable {
			continue
		}
		var def site.Definition
		if cat != nil {
			if d, ok := cat.ByID(id); ok {
				def = d
			} else if setting.URL != "" {
				if d, ok := cat.ByDomain(setting.URL); ok {
					def = d
				}
			}
		}
		out = append(out, site.MergedSite{Def: def, Setting: setting})
	}
	return out
}

func (s *DefaultService) resolveDriver(def site.Definition) (Driver, bool) {
	if s.drivers == nil {
		return nil, false
	}
	return s.drivers.Resolve(def)
}

func (s *DefaultService) siteTimeout(ms site.MergedSite) time.Duration {
	if ms.Setting.Timeout > 0 {
		return time.Duration(ms.Setting.Timeout) * time.Second
	}
	return s.defaultTimeout
}

func defaultResolverKind(def site.Definition) string {
	schema := strings.ToLower(strings.TrimSpace(def.Schema))
	if schema == "" {
		schema = "generic"
	}
	if strings.TrimSpace(def.CustomHandler) != "" && def.ID > 0 {
		return fmt.Sprintf("%s-%d", schema, def.ID)
	}
	return schema
}

func missingRequiredInputs(ms site.MergedSite) []string {
	var missing []string
	for _, field := range ms.Def.UserInputs {
		if !field.Required {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(field.Name))
		var val string
		switch name {
		case "apikey", "api_key":
			val = ms.Setting.APIKey
		case "cookie":
			val = ms.Setting.Cookie
		case "token":
			val = ms.Setting.Token
		case "passkey":
			val = ms.Setting.Passkey
			if strings.TrimSpace(val) == "" {
				val = ms.Setting.APIKey
			}
			if strings.TrimSpace(val) == "" {
				val = ms.Setting.Token
			}
		case "ua", "user_agent":
			val = ms.Setting.UserAgent
		default:
			if ms.Setting.Custom != nil {
				if raw, ok := ms.Setting.Custom[field.Name]; ok && raw != nil {
					val = strings.TrimSpace(fmt.Sprint(raw))
				}
			}
		}
		if strings.TrimSpace(val) == "" {
			label := field.Label
			if label == "" {
				label = field.Name
			}
			missing = append(missing, label)
		}
	}
	return missing
}

func buildKeywordList(req site.SearchRequest) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(req.Keywords)+1)
	add := func(raw string) {
		k := strings.TrimSpace(raw)
		if k == "" {
			return
		}
		lk := strings.ToLower(k)
		if _, ok := seen[lk]; ok {
			return
		}
		seen[lk] = struct{}{}
		out = append(out, k)
	}
	if len(req.Keywords) > 0 {
		for _, k := range req.Keywords {
			add(k)
		}
	}
	add(req.Keyword)
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

// DeduplicateResources 按站点与下载链接/ItemKey 去重。
func DeduplicateResources(resources []site.Resource) []site.Resource {
	seen := make(map[string]struct{}, len(resources))
	out := make([]site.Resource, 0, len(resources))
	for _, r := range resources {
		key := r.Site + "\x00" + r.DownloadURL
		if r.ItemKey != "" {
			key = strconv.Itoa(r.SiteID) + "\x00" + r.ItemKey
		} else if r.DownloadURL == "" {
			key = r.Site + "\x00" + r.DetailURL + "\x00" + r.Title
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, r)
	}
	return out
}

// RSSCursorKey 生成不暴露 URL/passkey 的 RSS 游标键。
func RSSCursorKey(siteID int, rssURL string) string {
	digest := sha256.Sum256([]byte("moviepilot:rss-cursor:v2\x00" + strconv.Itoa(siteID) + "\x00" + strings.TrimSpace(rssURL)))
	return "sha256:" + hex.EncodeToString(digest[:])
}

// RSSItemKey 生成不暴露凭据的 RSS 条目唯一键。
func RSSItemKey(siteID int, guid, detailURL, downloadURL, title string, publishedAt time.Time, sizeBytes int64) string {
	identity := strings.TrimSpace(guid)
	if identity != "" {
		identity = "guid\x00" + identity
	} else if u := strings.TrimSpace(detailURL); u != "" {
		identity = "detail\x00" + normalizeKeyURL(u)
	} else if u := strings.TrimSpace(downloadURL); u != "" {
		identity = "download\x00" + normalizeKeyURL(u)
	} else {
		identity = "tuple\x00" + strings.ToLower(strings.Join(strings.Fields(title), " ")) + "\x00" + publishedAt.UTC().Format(time.RFC3339Nano) + "\x00" + strconv.FormatInt(sizeBytes, 10)
	}
	if siteID < 1 || identity == "" {
		return ""
	}
	digest := sha256.Sum256([]byte("moviepilot:rss-item:v1\x00" + strconv.Itoa(siteID) + "\x00" + identity))
	return "sha256:" + hex.EncodeToString(digest[:])
}

func normalizeKeyURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return strings.TrimSpace(raw)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	return parsed.String()
}

func isIconRel(rel string) bool {
	for _, token := range strings.Fields(rel) {
		if token == "icon" || token == "shortcut" || token == "apple-touch-icon" {
			return true
		}
	}
	return false
}

func parseFilenameFromDisposition(disposition string) string {
	if disposition == "" {
		return ""
	}
	for _, part := range strings.Split(disposition, ";") {
		part = strings.TrimSpace(part)
		lower := strings.ToLower(part)
		if strings.HasPrefix(lower, "filename*=") {
			val := strings.TrimSpace(part[len("filename*="):])
			if idx := strings.Index(val, "''"); idx >= 0 {
				if decoded, err := url.QueryUnescape(val[idx+2:]); err == nil && decoded != "" {
					return strings.Trim(decoded, `"`)
				}
			}
		}
		if strings.HasPrefix(lower, "filename=") {
			return strings.Trim(strings.TrimSpace(part[len("filename="):]), `"`)
		}
	}
	return ""
}
