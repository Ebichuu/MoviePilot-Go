package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
)

const (
	// DefaultTorrentTag matches MoviePilot V2 settings.TORRENT_TAG.
	DefaultTorrentTag = downloader.DefaultTorrentTag
	// TransferredTorrentTag matches MoviePilot V2 transferred marker tag ("已整理").
	TransferredTorrentTag = downloader.TransferredTorrentTag
)

// DownloadTransferTorrent represents a torrent inspected from a downloader.
type DownloadTransferTorrent struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	SavePath    string  `json:"save_path"`
	ContentPath string  `json:"content_path"`
	Tags        string  `json:"tags"`
	State       string  `json:"state"`
	Progress    float64 `json:"progress"` // 0..100
	Downloader  string  `json:"downloader"`
}

// DownloadTransferTorrentFile represents one file inside a torrent.
type DownloadTransferTorrentFile struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Priority int    `json:"priority"`
}

// TransferHistoryRecord represents a persisted transfer history entry used by delete linkage.
type TransferHistoryRecord struct {
	ID           int64    `json:"id"`
	Src          string   `json:"src"`
	Dest         string   `json:"dest"`
	Mode         string   `json:"mode"`
	Type         string   `json:"type"`
	Title        string   `json:"title"`
	Year         string   `json:"year"`
	Seasons      string   `json:"seasons"`
	Episodes     string   `json:"episodes"`
	TMDBID       int      `json:"tmdbid"`
	DownloadHash string   `json:"download_hash"`
	Status       bool     `json:"status"`
	ErrMsg       string   `json:"errmsg"`
	Files        []string `json:"files,omitempty"`
}

// DownloadFileRecord mirrors V2 DownloadFiles table row (state: 1=normal, 0=deleted).
type DownloadFileRecord struct {
	ID           int64  `json:"id"`
	Downloader   string `json:"downloader"`
	DownloadHash string `json:"download_hash"`
	FullPath     string `json:"fullpath"`
	SavePath     string `json:"savepath"`
	FilePath     string `json:"filepath"`
	TorrentName  string `json:"torrentname"`
	State        int    `json:"state"`
}

// DownloadDeleteLinkageStore abstracts TransferHistory and DownloadFiles mutations
// needed by V2-parity delete linkage.
type DownloadDeleteLinkageStore interface {
	ListDirectories(ctx context.Context) ([]downloadconfig.Directory, error)
	GetTransferHistoryByID(ctx context.Context, id int64) (TransferHistoryRecord, bool, error)
	DeleteTransferHistoryByID(ctx context.Context, id int64) error
	MarkDownloadFileDeletedByPath(ctx context.Context, fullPath string) error
}

// DownloadDeleteLinkageClient abstracts torrent lookup and removal for
// V2-parity delete linkage. Both DownloaderTransferAdapter (wrapping
// *downloader.QBittorrent or *downloader.Transmission) and *downloadRuntime
// satisfy this interface.
type DownloadDeleteLinkageClient interface {
	GetTorrent(ctx context.Context, hash string, requiredTag string) (DownloadTransferTorrent, bool, error)
	RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error
}

// NamedDownloadDeleteLinkageClient extends DownloadDeleteLinkageClient with
// downloader-name dispatch across multiple active downloaders (qBittorrent,
// Transmission, etc.).
type NamedDownloadDeleteLinkageClient interface {
	DownloadDeleteLinkageClient
	GetTorrentInDownloader(ctx context.Context, downloaderName, hash, requiredTag string) (DownloadTransferTorrent, bool, error)
	RemoveTorrentInDownloader(ctx context.Context, downloaderName, hash string, deleteFiles bool) error
}

// DownloadDeleteLinkage mirrors V2 DownloadChain.download_file_deleted
// (app/chain/download.py:1808-1829) and history delete_transfer_history
// (app/api/endpoints/history.py:221-257) + StorageChain.delete_media_file.
type DownloadDeleteLinkage struct {
	client      DownloadDeleteLinkageClient
	store       DownloadDeleteLinkageStore
	bus         *events.Bus
	torrentTag  string
	tagProvider func() string
	tmpExts     []string

	mu            sync.Mutex
	deletedEvents []map[string]any
}

// NewDownloadDeleteLinkage builds a V2-parity delete linkage coordinator.
func NewDownloadDeleteLinkage(
	client DownloadDeleteLinkageClient,
	store DownloadDeleteLinkageStore,
	bus *events.Bus,
	torrentTag string,
) (*DownloadDeleteLinkage, error) {
	if client == nil || store == nil {
		return nil, errors.New("删除联动处理器依赖不完整")
	}
	tag := strings.TrimSpace(torrentTag)
	if tag == "" {
		tag = DefaultTorrentTag
	}
	return &DownloadDeleteLinkage{
		client:     client,
		store:      store,
		bus:        bus,
		torrentTag: tag,
		tmpExts:    []string{".!qB", ".part", ".mp"},
	}, nil
}

// SetTorrentTagProvider configures a dynamic TORRENT_TAG lookup (such as
// live EnvironmentSettings) evaluated on each delete-linkage event.
func (l *DownloadDeleteLinkage) SetTorrentTagProvider(fn func() string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.tagProvider = fn
	l.mu.Unlock()
}

func (l *DownloadDeleteLinkage) effectiveTorrentTag() string {
	if l == nil {
		return DefaultTorrentTag
	}
	l.mu.Lock()
	provider := l.tagProvider
	fallback := l.torrentTag
	l.mu.Unlock()
	if provider != nil {
		if tag := strings.TrimSpace(provider()); tag != "" {
			return tag
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	return DefaultTorrentTag
}

// WireDownloadDeleteLinkage constructs DownloadDeleteLinkage over the live
// multi-downloader runtime, store, and event bus and registers its event handler.
func WireDownloadDeleteLinkage(
	client DownloadDeleteLinkageClient,
	store DownloadDeleteLinkageStore,
	bus *events.Bus,
	tagProvider func() string,
) (*DownloadDeleteLinkage, error) {
	initialTag := DefaultTorrentTag
	if tagProvider != nil {
		if tag := strings.TrimSpace(tagProvider()); tag != "" {
			initialTag = tag
		}
	}
	linkage, err := NewDownloadDeleteLinkage(client, store, bus, initialTag)
	if err != nil {
		return nil, err
	}
	if tagProvider != nil {
		linkage.SetTorrentTagProvider(tagProvider)
	}
	linkage.RegisterEventHandlers()
	return linkage, nil
}

func wireDownloadDeleteLinkage(
	client DownloadDeleteLinkageClient,
	store DownloadDeleteLinkageStore,
	bus *events.Bus,
	tagProvider func() string,
) (*DownloadDeleteLinkage, error) {
	return WireDownloadDeleteLinkage(client, store, bus, tagProvider)
}

type databaseDeleteLinkageStore struct {
	store *database.Store
}

func newDatabaseDeleteLinkageStore(store *database.Store) DownloadDeleteLinkageStore {
	return &databaseDeleteLinkageStore{store: store}
}

func (s *databaseDeleteLinkageStore) ListDirectories(ctx context.Context) ([]downloadconfig.Directory, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	var dirs []downloadconfig.Directory
	found, err := s.store.GetSetting(ctx, "Directories", &dirs)
	if err != nil || !found {
		return nil, err
	}
	return dirs, nil
}

func (s *databaseDeleteLinkageStore) GetTransferHistoryByID(ctx context.Context, id int64) (TransferHistoryRecord, bool, error) {
	if s == nil || s.store == nil || id <= 0 {
		return TransferHistoryRecord{}, false, nil
	}
	entries, err := s.store.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 500})
	if err != nil {
		return TransferHistoryRecord{}, false, err
	}
	for _, entry := range entries {
		if entry.FileID != id {
			continue
		}
		return TransferHistoryRecord{
			ID:           entry.FileID,
			Src:          entry.SourcePath,
			Dest:         entry.TargetPath,
			Mode:         entry.Mode,
			Type:         entry.MediaType,
			Title:        entry.TitleYear,
			DownloadHash: entry.DownloadHash,
			Status:       !entry.Failed,
			ErrMsg:       entry.ErrMsg,
		}, true, nil
	}
	return TransferHistoryRecord{}, false, nil
}

func (s *databaseDeleteLinkageStore) DeleteTransferHistoryByID(ctx context.Context, id int64) error {
	if s == nil || s.store == nil || id <= 0 {
		return nil
	}
	_, err := s.store.DeleteFailedTransferHistory(ctx, id)
	return err
}

func (s *databaseDeleteLinkageStore) MarkDownloadFileDeletedByPath(ctx context.Context, fullPath string) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.DeleteDownloadFileByPath(ctx, fullPath)
}

// RegisterEventHandlers wires events.TypeDownloadFileDeleted onto the event bus
// matching V2 @eventmanager.register(EventType.DownloadFileDeleted).
func (l *DownloadDeleteLinkage) RegisterEventHandlers() {
	if l == nil || l.bus == nil {
		return
	}
	l.bus.Subscribe("download-delete-linkage", func(ctx context.Context, ev events.Event) {
		if ev.Type != events.TypeDownloadFileDeleted {
			return
		}
		l.HandleDownloadFileDeleted(ctx, ev)
	})
}

// HandleDownloadFileDeleted mirrors V2 DownloadChain.download_file_deleted:
// When a downloaded source file is deleted, query the downloader for the torrent
// by hash (respecting TORRENT_TAG); if present, remove the torrent WITHOUT
// deleting files (deleteFiles=false) so sibling files remain intact, and publish
// events.TypeDownloadDeleted.
func (l *DownloadDeleteLinkage) HandleDownloadFileDeleted(ctx context.Context, ev events.Event) {
	if l == nil || l.client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	hashStr, _ := ev.Payload["hash"].(string)
	hashStr = strings.ToLower(strings.TrimSpace(hashStr))
	if hashStr == "" {
		return
	}
	downloaderName, _ := ev.Payload["downloader"].(string)
	downloaderName = strings.TrimSpace(downloaderName)
	requiredTag := l.effectiveTorrentTag()

	var (
		torrent DownloadTransferTorrent
		found   bool
		err     error
	)
	if named, ok := l.client.(NamedDownloadDeleteLinkageClient); ok {
		torrent, found, err = named.GetTorrentInDownloader(ctx, downloaderName, hashStr, requiredTag)
		if err != nil || !found {
			return
		}
		targetDownloader := strings.TrimSpace(torrent.Downloader)
		if targetDownloader == "" {
			targetDownloader = downloaderName
		}
		if err := named.RemoveTorrentInDownloader(ctx, targetDownloader, hashStr, false); err != nil {
			return
		}
	} else {
		torrent, found, err = l.client.GetTorrent(ctx, hashStr, requiredTag)
		if err != nil || !found {
			return
		}
		if err := l.client.RemoveTorrent(ctx, hashStr, false); err != nil {
			return
		}
	}
	payload := map[string]any{
		"hash":     hashStr,
		"torrents": []DownloadTransferTorrent{torrent},
	}
	if strings.TrimSpace(torrent.Downloader) != "" {
		payload["downloader"] = torrent.Downloader
	}
	l.mu.Lock()
	l.deletedEvents = append(l.deletedEvents, payload)
	l.mu.Unlock()
	if l.bus != nil {
		l.bus.Publish(events.Event{
			Type:     events.TypeDownloadDeleted,
			Username: ev.Username,
			Payload:  payload,
		})
	}
}

// DownloadDeletedEvents returns a snapshot of download.deleted payloads emitted.
func (l *DownloadDeleteLinkage) DownloadDeletedEvents() []map[string]any {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := make([]map[string]any, len(l.deletedEvents))
	copy(cp, l.deletedEvents)
	return cp
}

// DeleteTransferHistory mirrors V2 DELETE /api/v1/history/transfer?deletesrc=&deletedest=.
func (l *DownloadDeleteLinkage) DeleteTransferHistory(
	ctx context.Context,
	historyID int64,
	deleteSrc bool,
	deleteDest bool,
) (bool, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if l == nil || l.store == nil {
		return false, "存储不可用", errors.New("delete linkage store unavailable")
	}
	hist, found, err := l.store.GetTransferHistoryByID(ctx, historyID)
	if err != nil {
		return false, err.Error(), err
	}
	if !found {
		return false, "记录不存在", nil
	}

	dirs, _ := l.store.ListDirectories(ctx)

	if deleteDest && strings.TrimSpace(hist.Dest) != "" {
		_ = l.DeleteMediaFile(hist.Dest, dirs)
	}

	if deleteSrc && strings.TrimSpace(hist.Src) != "" {
		if !l.DeleteMediaFile(hist.Src, dirs) {
			return false, hist.Src + " 删除失败", nil
		}
		posixSrc := filepath.ToSlash(filepath.Clean(filepath.FromSlash(hist.Src)))
		if err := l.store.MarkDownloadFileDeletedByPath(ctx, posixSrc); err != nil {
			return false, err.Error(), err
		}
		ev := events.Event{
			Type: events.TypeDownloadFileDeleted,
			Payload: map[string]any{
				"src":  hist.Src,
				"hash": hist.DownloadHash,
			},
		}
		if l.bus != nil {
			l.bus.Publish(ev)
		} else {
			l.HandleDownloadFileDeleted(ctx, ev)
		}
	}

	if err := l.store.DeleteTransferHistoryByID(ctx, historyID); err != nil {
		return false, err.Error(), err
	}
	return true, "", nil
}

// RemoveDownloadingTask mirrors V2 DownloadChain.remove_downloading (delete_file=True).
func (l *DownloadDeleteLinkage) RemoveDownloadingTask(ctx context.Context, hash string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if l == nil || l.client == nil {
		return errors.New("下载器不可用")
	}
	return l.client.RemoveTorrent(ctx, hash, true)
}

// DeleteMediaFile mirrors V2 StorageChain.delete_media_file (app/chain/storage.py:171-234):
//  1. Rejects shallow root/first-level paths (<= 2 path parts);
//  2. Removes the target file (or Blu-ray folder);
//  3. Walks parent directories upward, deleting empty directories that contain
//     NO remaining media/subtitle/audio/tmp files, stopping before configured
//     download_path / library_path roots (or stopping when a sibling file exists).
func (l *DownloadDeleteLinkage) DeleteMediaFile(rawPath string, dirs []downloadconfig.Directory) bool {
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rawPath)))
	if cleaned == "" || cleaned == "." || pathPartsCount(cleaned) <= 2 {
		return false
	}

	info, err := os.Stat(cleaned)
	if err != nil {
		return false
	}
	if info.IsDir() {
		if organization.IsBluRayDir(cleaned) {
			if err := os.RemoveAll(cleaned); err != nil {
				return false
			}
		}
	} else {
		if err := os.Remove(cleaned); err != nil {
			return false
		}
	}

	// Determine the deepest associated configured download/library root.
	var associatedRoot string
	associatedParts := -1
	for _, d := range dirs {
		for _, candidate := range []string{derefDirStr(d.DownloadPath), derefDirStr(d.LibraryPath)} {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			rootClean := filepath.Clean(filepath.FromSlash(candidate))
			if isLocalSubPath(rootClean, cleaned) {
				parts := pathPartsCount(rootClean)
				if parts > associatedParts {
					associatedRoot = rootClean
					associatedParts = parts
				}
			}
		}
	}

	dirPath := cleaned
	if !info.IsDir() {
		dirPath = filepath.Dir(cleaned)
	}

	for dirPath != "" && pathPartsCount(dirPath) > 2 {
		if associatedRoot != "" && isLocalSubPath(dirPath, associatedRoot) {
			// dirPath is the configured root itself or an ancestor of it: stop.
			break
		}
		if associatedRoot == "" {
			entries, readErr := os.ReadDir(dirPath)
			if readErr != nil || len(entries) > 0 {
				break
			}
		}
		if l.dirHasAnyMediaFiles(dirPath) {
			break
		}
		if err := os.RemoveAll(dirPath); err != nil {
			return false
		}
		parent := filepath.Dir(dirPath)
		if parent == dirPath {
			break
		}
		dirPath = parent
	}
	return true
}

func (l *DownloadDeleteLinkage) dirHasAnyMediaFiles(dirPath string) bool {
	found := false
	_ = filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if organization.IsAllowedTransferFile(p) {
			found = true
			return filepath.SkipAll
		}
		ext := strings.ToLower(path.Ext(strings.ReplaceAll(p, `\`, "/")))
		for _, tmp := range l.tmpExts {
			if strings.EqualFold(ext, tmp) {
				found = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found
}

func pathPartsCount(p string) int {
	posix := filepath.ToSlash(filepath.Clean(p))
	trimmed := strings.Trim(posix, "/")
	if trimmed == "" {
		return 0
	}
	parts := strings.Split(trimmed, "/")
	// On POSIX absolute paths ("/a/b"), Path("/a/b").parts has 3 elements: ('/', 'a', 'b').
	// On Windows ("C:/a/b"), Path("C:/a/b").parts has 3 elements: ('C:/', 'a', 'b').
	if strings.HasPrefix(posix, "/") {
		return len(parts) + 1
	}
	return len(parts)
}

func isLocalSubPath(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func derefDirStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
