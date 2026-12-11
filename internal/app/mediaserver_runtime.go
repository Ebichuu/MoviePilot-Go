package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/emby"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/plex"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/trimemedia"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/ugreen"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/zspace"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

type mediaServerRuntimeStore interface {
	LoadMediaServers(context.Context) (mediaconfig.Snapshot, bool, error)
}

const (
	existingEpisodePageSize = 200
	existingEpisodeMaxItems = 10_000
)

type mediaServerEntry struct {
	setting     mediaconfig.Server
	client      mediaServerClient
	trime       *trimemedia.Client
	ugreen      *ugreen.Client
	zspace      *zspace.Client
	fingerprint string

	userMu       sync.Mutex
	userID       string
	userResolved bool
}

func (e *mediaServerEntry) hasClient() bool {
	return e != nil && (e.client != nil || e.trime != nil || e.ugreen != nil || e.zspace != nil)
}

type mediaServerRuntime struct {
	reloadMu sync.Mutex
	mu       sync.RWMutex
	snapshot mediaconfig.Snapshot
	entries  []*mediaServerEntry
	byID     map[string]*mediaServerEntry

	logger            *slog.Logger
	itemStore         mediaserver.ItemStore
	itemLookup        mediaserver.ItemLookup
	bootstrapUsername string
	syncMu            sync.Mutex
	now               func() time.Time
}

func loadMediaServerRuntime(
	ctx context.Context,
	store mediaServerRuntimeStore,
	timeout time.Duration,
	logger *slog.Logger,
) (*mediaServerRuntime, error) {
	if store == nil {
		return nil, errors.New("媒体服务器设置存储不可用")
	}
	snapshot, found, err := store.LoadMediaServers(ctx)
	if err != nil {
		return nil, errors.New("加载媒体服务器设置失败")
	}
	if !found {
		snapshot = mediaconfig.Snapshot{Servers: []mediaconfig.Server{}}
	}
	return buildMediaServerRuntime(snapshot, timeout, logger)
}

func buildMediaServerRuntime(
	snapshot mediaconfig.Snapshot,
	timeout time.Duration,
	logger *slog.Logger,
) (*mediaServerRuntime, error) {
	if logger == nil {
		logger = slog.Default()
	}
	runtime := &mediaServerRuntime{
		snapshot: snapshot.Clone(),
		entries:  make([]*mediaServerEntry, 0, len(snapshot.Servers)),
		byID:     make(map[string]*mediaServerEntry, len(snapshot.Servers)),
		logger:   logger,
		now:      time.Now,
	}
	keepClients := false
	defer func() {
		if !keepClients {
			runtime.closeEntries(runtime.entries)
		}
	}()
	embyTimeout := timeout
	if embyTimeout <= 0 {
		embyTimeout = 20 * time.Second
	}
	plexTimeout := timeout
	if plexTimeout <= 0 {
		plexTimeout = 30 * time.Second
	}
	otherTimeout := timeout
	if otherTimeout <= 0 {
		otherTimeout = 30 * time.Second
	}
	for _, setting := range snapshot.Servers {
		if !setting.Enabled {
			continue
		}
		entry := &mediaServerEntry{
			setting:     setting.Clone(),
			fingerprint: mediaServerEndpointFingerprint(setting),
		}
		switch setting.Type {
		case "plex":
			plexClient, err := plex.NewClient(plex.Config{
				BaseURL:  setting.Config.Host,
				PlayHost: setting.Config.PlayHost,
				Token:    setting.Config.EffectiveToken(),
				Timeout:  plexTimeout,
			})
			if err != nil {
				return nil, errors.New("Plex 运行时配置无效")
			}
			entry.client = &plexMediaServerAdapter{client: plexClient}
		case "emby", "jellyfin":
			token := setting.Config.EffectiveToken()
			embyClient, err := emby.NewClient(emby.Config{
				ServerType:    setting.Type,
				BaseURL:       setting.Config.Host,
				PlayHost:      setting.Config.PlayHost,
				Token:         token,
				Authorization: mediaServerAuthorization(setting.Type, setting.ID, token),
				Timeout:       embyTimeout,
			})
			if err != nil {
				if setting.Type == "jellyfin" {
					return nil, errors.New("Jellyfin 运行时配置无效")
				}
				return nil, errors.New("Emby 运行时配置无效")
			}
			entry.client = embyClient
		case "trimemedia":
			trimeClient, err := trimemedia.NewClient(trimemedia.Config{
				BaseURL:    setting.Config.Host,
				PlayHost:   setting.Config.PlayHost,
				Username:   setting.Config.Username,
				Password:   setting.Config.Password,
				AccessCode: setting.Config.AccessCode,
				Timeout:    otherTimeout,
			})
			if err != nil {
				return nil, errors.New("飞牛影视运行时配置无效")
			}
			entry.trime = trimeClient
		case "ugreen":
			verifySSL := true
			if setting.Config.VerifySSL != nil {
				verifySSL = *setting.Config.VerifySSL
			}
			ugClient, err := ugreen.NewClient(ugreen.Config{
				BaseURL:   setting.Config.Host,
				PlayHost:  setting.Config.PlayHost,
				Username:  setting.Config.Username,
				Password:  setting.Config.Password,
				Mode:      setting.Config.Mode,
				ScanType:  setting.Config.ScanType,
				VerifySSL: verifySSL,
				Timeout:   otherTimeout,
			})
			if err != nil {
				return nil, errors.New("绿联影视运行时配置无效")
			}
			entry.ugreen = ugClient
		case "zspace":
			zsClient, err := zspace.NewClient(zspace.Config{
				BaseURL:  setting.Config.Host,
				PlayHost: setting.Config.PlayHost,
				Username: setting.Config.Username,
				Password: setting.Config.Password,
				Timeout:  otherTimeout,
			})
			if err != nil {
				return nil, errors.New("极影视运行时配置无效")
			}
			entry.zspace = zsClient
		default:
			return nil, errors.New("媒体服务器类型当前不受支持")
		}
		runtime.entries = append(runtime.entries, entry)
		runtime.byID[setting.ID] = entry
		logger.Info("已装载媒体服务器", "server_id", setting.ID, "server", setting.Name, "type", setting.Type)
	}
	keepClients = true
	return runtime, nil
}

func (r *mediaServerRuntime) Reload(
	ctx context.Context,
	store mediaServerRuntimeStore,
	timeout time.Duration,
	logger *slog.Logger,
) error {
	if r == nil {
		return errors.New("媒体服务器运行时不可用")
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	next, err := loadMediaServerRuntime(ctx, store, timeout, logger)
	if err != nil {
		return err
	}
	r.mu.Lock()
	previous := r.entries
	r.snapshot = next.snapshot
	r.entries = next.entries
	r.byID = next.byID
	next.entries = nil
	r.mu.Unlock()
	r.closeEntries(previous)
	return nil
}

// SetItemCache wires the durable V2 `mediaserveritem` cache that the movie
// fast path reads and the sync task writes. Composition calls it once before
// the scheduled sync can run; Reload keeps the same cache because the cache is
// server-name keyed rather than entry pointer keyed.
func (r *mediaServerRuntime) SetItemCache(
	store mediaserver.ItemStore,
	lookup mediaserver.ItemLookup,
	bootstrapUsername string,
) error {
	if r == nil || store == nil || lookup == nil {
		return errMediaServerItemSyncUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.itemStore = store
	r.itemLookup = lookup
	r.bootstrapUsername = strings.TrimSpace(bootstrapUsername)
	return nil
}

func (r *mediaServerRuntime) itemCache() (mediaserver.ItemStore, mediaserver.ItemLookup) {
	if r == nil {
		return nil, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.itemStore, r.itemLookup
}

func (r *mediaServerRuntime) CloseIdleConnections() {
	if r == nil {
		return
	}
	r.mu.Lock()
	entries := r.entries
	r.entries = nil
	r.byID = map[string]*mediaServerEntry{}
	r.mu.Unlock()
	r.closeEntries(entries)
}

func (r *mediaServerRuntime) closeEntries(entries []*mediaServerEntry) {
	for _, entry := range entries {
		if entry != nil && entry.client != nil {
			entry.client.CloseIdleConnections()
		}
	}
}

func (r *mediaServerRuntime) Resolve(ref mediaindex.ServerRef) (mediaindex.Server, bool) {
	if r == nil || !ref.Valid() {
		return nil, false
	}
	r.mu.RLock()
	entry, found := r.byID[strings.TrimSpace(ref.ID)]
	r.mu.RUnlock()
	if !found || entry == nil || !entry.hasClient() ||
		!strings.EqualFold(strings.TrimSpace(ref.Type), entry.setting.Type) ||
		ref.Fingerprint != entry.fingerprint {
		return nil, false
	}
	if entry.trime != nil {
		return mediaIndexTrimeServer{client: entry.trime}, true
	}
	if entry.ugreen != nil {
		return mediaIndexUgreenServer{client: entry.ugreen}, true
	}
	if entry.zspace != nil {
		return mediaIndexZSpaceServer{client: entry.zspace}, true
	}
	return mediaIndexEmbyServer{client: entry.client}, true
}

// MediaIndexCompletionPlan maps only video targets for the required server.
// A configured required server without an explicit matching path mapping is a
// retryable configuration error; the batch is not falsely completed.
func (r *mediaServerRuntime) MediaIndexCompletionPlan(
	ctx context.Context,
	plan organizer.Plan,
) (mediaindex.CompletionPlan, error) {
	if ctx == nil || r == nil {
		return mediaindex.CompletionPlan{}, errors.New("媒体入库确认规划不可用")
	}
	if err := ctx.Err(); err != nil {
		return mediaindex.CompletionPlan{}, err
	}
	r.mu.RLock()
	requiredID := r.snapshot.RequiredID
	entry := r.byID[requiredID]
	r.mu.RUnlock()
	if requiredID == "" {
		return mediaindex.CompletionPlan{}, nil
	}
	if entry == nil || !entry.hasClient() {
		return mediaindex.CompletionPlan{}, mediaindex.ErrRequiredServerUnavailable
	}
	server := mediaindex.ServerRef{
		ID: entry.setting.ID, Name: entry.setting.Name, Type: entry.setting.Type,
		Fingerprint: entry.fingerprint,
	}
	targets := make([]mediaindex.TargetFile, 0, len(plan.Operations))
	for _, operation := range plan.Operations {
		if err := ctx.Err(); err != nil {
			return mediaindex.CompletionPlan{}, err
		}
		if !isVideoTarget(operation.Target) {
			continue
		}
		mapped, found, err := mediaconfig.ResolvePath(entry.setting.PathMapping, operation.Target)
		if err != nil || !found {
			return mediaindex.CompletionPlan{}, mediaindex.ErrRequiredServerPathMapping
		}
		targets = append(targets, mediaindex.TargetFile{
			LocalPath: operation.Target, RemotePath: mapped.Path,
			PathStyle: string(mapped.Style), CaseSensitive: mapped.CasePolicy == mediaconfig.CasePolicySensitive,
			ExpectedSize: operation.ExpectedSize, ExpectedSHA256: operation.ExpectedSHA256,
			MediaType: "video",
		})
	}
	if len(targets) == 0 {
		return mediaindex.CompletionPlan{}, errors.New("整理计划没有可确认的视频文件")
	}
	return mediaindex.CompletionPlan{RequiredServer: &server, Files: targets}, nil
}

func (r *mediaServerRuntime) ListMediaServerClients(context.Context) []httpapi.MediaServerClient {
	entries := r.entriesSnapshot("")
	result := make([]httpapi.MediaServerClient, 0, len(entries))
	for _, entry := range entries {
		result = append(result, httpapi.MediaServerClient{Name: entry.setting.Name, Type: entry.setting.Type})
	}
	return result
}

func (r *mediaServerRuntime) PlayMediaServerItem(
	ctx context.Context,
	itemID string,
) (httpapi.MediaServerPlayback, bool, error) {
	if ctx == nil || strings.TrimSpace(itemID) == "" {
		return httpapi.MediaServerPlayback{}, false, nil
	}
	for _, entry := range r.entriesSnapshot("") {
		if err := ctx.Err(); err != nil {
			return httpapi.MediaServerPlayback{}, false, err
		}
		if entry.trime != nil || entry.ugreen != nil || entry.zspace != nil {
			if playURL, ok := playURLDomesticEntry(entry, itemID); ok {
				return httpapi.MediaServerPlayback{
					URL: playURL, ItemID: itemID, ServerID: entry.setting.ID, ServerType: entry.setting.Type,
				}, true, nil
			}
			continue
		}
		playURL, err := entry.client.PlayURL(itemID)
		if err != nil {
			continue
		}
		return httpapi.MediaServerPlayback{
			URL: playURL, ItemID: itemID, ServerID: entry.setting.ID, ServerType: entry.setting.Type,
		}, true, nil
	}
	return httpapi.MediaServerPlayback{}, false, nil
}

func (r *mediaServerRuntime) ListMediaServerLibraries(
	ctx context.Context,
	selector string,
	hidden bool,
) ([]httpapi.MediaServerLibrary, error) {
	entries := r.entriesSnapshot(selector)
	result := make([]httpapi.MediaServerLibrary, 0)
	for _, entry := range entries {
		if entry.trime != nil || entry.ugreen != nil || entry.zspace != nil {
			domLibs, err := listDomesticLibraries(ctx, entry)
			if err != nil {
				if r.logger != nil {
					r.logger.Warn("读取媒体服务器媒体库失败",
						"server", entry.setting.Name, "type", entry.setting.Type, "error", err)
				}
				return nil, errors.New("媒体服务器请求失败")
			}
			result = append(result, domLibs...)
			continue
		}
		if php, isPlex := entry.client.(plexHomepageClient); isPlex {
			plexLibs, err := php.ListPlexLibraries(ctx)
			if err != nil {
				if r.logger != nil {
					r.logger.Warn("读取媒体服务器媒体库失败",
						"server", entry.setting.Name, "type", entry.setting.Type, "error", err)
				}
				return nil, errors.New("媒体服务器请求失败")
			}
			for _, library := range plexLibs {
				if hidden && !libraryAllowedBySyncConfig(entry.setting.SyncLibraries, library.Key) {
					continue
				}
				locs := append([]string(nil), library.Locations...)
				item := httpapi.MediaServerLibrary{
					ID:         library.Key,
					ItemID:     library.Key,
					Name:       library.Title,
					Server:     entry.setting.Name,
					Type:       entry.setting.Type,
					ServerType: entry.setting.Type,
					Collection: plexCollectionType(library.Type),
					Path:       locs,
					Locations:  locs,
					Image:      php.ImageURL(library.Composite),
					Link:       php.LibraryURL(library.Key),
				}
				result = append(result, item)
			}
			continue
		}
		libraries, err := entry.client.ListLibraries(ctx)
		if err != nil {
			if r.logger != nil {
				r.logger.Warn("读取媒体服务器媒体库失败",
					"server", entry.setting.Name, "type", entry.setting.Type, "error", err)
			}
			return nil, errors.New("媒体服务器请求失败")
		}
		hp, hasHomepage := entry.client.(embyHomepageClient)
		for _, library := range libraries {
			if hidden && !libraryAllowedBySyncConfig(entry.setting.SyncLibraries, library.ItemID) {
				continue
			}
			locs := append([]string(nil), library.Locations...)
			item := httpapi.MediaServerLibrary{
				ID:         library.ItemID,
				ItemID:     library.ItemID,
				Name:       library.Name,
				Server:     entry.setting.Name,
				Type:       entry.setting.Type,
				ServerType: entry.setting.Type,
				Collection: library.CollectionType,
				Path:       locs,
				Locations:  locs,
			}
			if hasHomepage && library.ItemID != "" {
				item.Image = hp.PrimaryImageURL(library.ItemID)
				item.Link = hp.LibraryURL(library.ItemID, "")
			}
			result = append(result, item)
		}
	}
	return result, nil
}

func (r *mediaServerRuntime) ExistingEpisodes(ctx context.Context, input httpapi.RemoteMediaInfo) (map[int][]int, error) {
	if strings.TrimSpace(input.Path) == "" {
		return map[int][]int{}, nil
	}
	found := make(map[int]map[int]struct{})
	for _, entry := range r.entriesSnapshot("") {
		if entry == nil || entry.client == nil {
			continue
		}
		for start := 0; start < existingEpisodeMaxItems; {
			response, err := entry.client.FindItems(ctx, emby.FindItemsOptions{
				Path: input.Path, AnyProviderIDEquals: tmdbProviderID(input.TMDBID),
				Recursive: true, Fields: []string{"Path", "ProviderIds"},
				StartIndex: start, Limit: existingEpisodePageSize,
			})
			if err != nil {
				return nil, errors.New("媒体服务器请求失败")
			}
			if response.StartIndex != start || len(response.Items) > existingEpisodePageSize ||
				response.TotalRecordCount < start+len(response.Items) {
				return nil, errors.New("媒体服务器返回了无效分页")
			}
			for _, item := range response.Items {
				if item.Type != "Episode" || item.ParentIndexNumber == nil || item.IndexNumber == nil ||
					*item.ParentIndexNumber < 0 || *item.IndexNumber < 1 {
					continue
				}
				if found[*item.ParentIndexNumber] == nil {
					found[*item.ParentIndexNumber] = make(map[int]struct{})
				}
				found[*item.ParentIndexNumber][*item.IndexNumber] = struct{}{}
			}
			next := start + len(response.Items)
			if next >= response.TotalRecordCount {
				break
			}
			if len(response.Items) == 0 || next >= existingEpisodeMaxItems {
				return nil, errors.New("媒体服务器结果超过有界分页限制")
			}
			start = next
		}
	}
	result := make(map[int][]int, len(found))
	for season, episodes := range found {
		result[season] = make([]int, 0, len(episodes))
		for episode := range episodes {
			result[season] = append(result[season], episode)
		}
		slices.Sort(result[season])
	}
	return result, nil
}

func (*mediaServerRuntime) MissingEpisodes(context.Context, httpapi.RemoteMediaInfo) ([]map[string]any, error) {
	return []map[string]any{}, nil
}

func (r *mediaServerRuntime) entriesSnapshot(selector string) []*mediaServerEntry {
	if r == nil {
		return nil
	}
	selector = strings.TrimSpace(selector)
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]*mediaServerEntry, 0, len(r.entries))
	for _, entry := range r.entries {
		if !entry.hasClient() {
			continue
		}
		if selector != "" && selector != entry.setting.ID && !strings.EqualFold(selector, entry.setting.Name) {
			continue
		}
		result = append(result, entry)
	}
	return result
}

type mediaIndexEmbyServer struct{ client mediaServerClient }

func (s mediaIndexEmbyServer) RefreshAll(ctx context.Context) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshAll(ctx); err != nil {
		return translateMediaServerError(err)
	}
	return nil
}

func (s mediaIndexEmbyServer) RefreshPaths(ctx context.Context, paths []string) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if pr, ok := s.client.(interface {
		RefreshPaths(context.Context, []string) error
	}); ok {
		if err := pr.RefreshPaths(ctx, paths); err != nil {
			return translateMediaServerError(err)
		}
		return nil
	}
	return s.RefreshAll(ctx)
}

func (s mediaIndexEmbyServer) FindItems(ctx context.Context, query mediaindex.Query) ([]mediaindex.Item, error) {
	if s.client == nil {
		return nil, mediaindex.ErrServerUnavailable
	}
	response, err := s.client.FindItems(ctx, emby.FindItemsOptions{
		Path: query.Path, AnyProviderIDEquals: query.ProviderID,
		Recursive: true, Fields: []string{"Path", "ProviderIds"}, Limit: 2,
	})
	if err != nil {
		return nil, translateMediaServerError(err)
	}
	items := make([]mediaindex.Item, 0, len(response.Items))
	for _, item := range response.Items {
		items = append(items, mediaindex.Item{
			ID: item.ID, Type: item.Type, Path: item.Path, ProviderIDs: cloneStringMap(item.ProviderIDs),
		})
	}
	return items, nil
}

func translateEmbyError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, emby.ErrOutcomeUnknown) {
		return mediaindex.ErrOutcomeUnknown
	}
	var upstream *emby.Error
	if errors.As(err, &upstream) {
		return &mediaindex.ServerError{Cause: upstream, Retryable: upstream.Code != emby.ErrorCodeInvalidConfig}
	}
	return mediaindex.ErrServerUnavailable
}

func embyAuthorization(deviceID string) string {
	return fmt.Sprintf(`Emby Client="MoviePilot-Go", Device="MoviePilot-Go", DeviceId="%s", Version="0.1"`, deviceID)
}

func mediaServerAuthorization(serverType, deviceID, token string) string {
	if strings.EqualFold(strings.TrimSpace(serverType), "jellyfin") {
		return fmt.Sprintf(`MediaBrowser Token="%s", Client="MoviePilot-Go", Device="MoviePilot-Go", DeviceId="%s", Version="0.1"`, token, deviceID)
	}
	return embyAuthorization(deviceID)
}

func tmdbProviderID(id int64) string {
	if id <= 0 {
		return ""
	}
	return fmt.Sprintf("tmdb.%d", id)
}

func mediaServerEndpointFingerprint(server mediaconfig.Server) string {
	identity := strings.ToLower(strings.TrimSpace(server.Type)) + "\x00" + strings.TrimSpace(server.Config.Host)
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

func isVideoTarget(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".ts", ".m2ts", ".wmv", ".flv", ".webm", ".iso":
		return true
	default:
		return false
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

var _ mediaindex.Registry = (*mediaServerRuntime)(nil)
var _ httpapi.MediaServerClientSource = (*mediaServerRuntime)(nil)
var _ httpapi.MediaServerPlaybackSource = (*mediaServerRuntime)(nil)
var _ httpapi.MediaServerLibrarySource = (*mediaServerRuntime)(nil)
var _ httpapi.RemoteMediaSource = (*mediaServerRuntime)(nil)

// EnabledServerNames 返回所有当前已启用的媒体服务器名称（供调度器手动触发同步）。
func (r *mediaServerRuntime) EnabledServerNames() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.entries))
	for _, entry := range r.entries {
		if entry != nil && strings.TrimSpace(entry.setting.Name) != "" {
			names = append(names, entry.setting.Name)
		}
	}
	return names
}

// RefreshAllMediaServers 通知所有已启用的媒体服务器（含 Emby/Jellyfin/Plex 与飞牛/绿联/极空间）执行全库刷新。
func (r *mediaServerRuntime) RefreshAllMediaServers(ctx context.Context) error {
	return r.RefreshMediaServersByPaths(ctx, nil)
}

// RefreshMediaServersByPaths 按整理后的目标文件路径通知已启用的媒体服务器刷新：
// Plex 按映射后的目标父目录局部刷新，Emby/Jellyfin/飞牛/绿联/极空间按映射后所属媒体库逐库刷新，
// 任一路径未命中时自动回落为全库刷新。
func (r *mediaServerRuntime) RefreshMediaServersByPaths(ctx context.Context, localPaths []string) error {
	if r == nil {
		return nil
	}
	entries := r.entriesSnapshot("")
	var errs []error
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		mappedPaths := mapLocalPathsForMediaServer(entry.setting.PathMapping, localPaths)
		switch {
		case entry.client != nil:
			if pr, ok := entry.client.(interface {
				RefreshPaths(context.Context, []string) error
			}); ok && len(mappedPaths) > 0 {
				if err := pr.RefreshPaths(ctx, mappedPaths); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := entry.client.RefreshAll(ctx); err != nil {
				errs = append(errs, err)
			}
		case entry.trime != nil:
			if len(mappedPaths) > 0 {
				if err := entry.trime.RefreshPaths(ctx, mappedPaths); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := entry.trime.RefreshAll(ctx); err != nil {
				errs = append(errs, err)
			}
		case entry.ugreen != nil:
			if len(mappedPaths) > 0 {
				if err := entry.ugreen.RefreshPaths(ctx, mappedPaths); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := entry.ugreen.RefreshAll(ctx); err != nil {
				errs = append(errs, err)
			}
		case entry.zspace != nil:
			if len(mappedPaths) > 0 {
				if err := entry.zspace.RefreshPaths(ctx, mappedPaths); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := entry.zspace.RefreshAll(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func mapLocalPathsForMediaServer(mappings []mediaconfig.PathMapping, localPaths []string) []string {
	out := make([]string, 0, len(localPaths))
	for _, raw := range localPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if len(mappings) > 0 {
			if mapped, found, err := mediaconfig.ResolvePath(mappings, trimmed); err == nil && found && strings.TrimSpace(mapped.Path) != "" {
				out = append(out, mapped.Path)
				continue
			}
		}
		out = append(out, trimmed)
	}
	return out
}

var _ httpapi.MediaServerPathRefresher = (*mediaServerRuntime)(nil)
