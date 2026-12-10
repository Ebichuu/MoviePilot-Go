package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
)

// DownloaderTransferAdapter adapts any internal/downloader.TransferClient
// (such as *downloader.QBittorrent or *downloader.Transmission) into the
// transfer and delete-linkage contracts without duplicating HTTP clients.
type DownloaderTransferAdapter struct {
	name   string
	client downloader.TransferClient
}

var (
	_ DownloadDeleteLinkageClient      = (*DownloaderTransferAdapter)(nil)
	_ NamedDownloadDeleteLinkageClient = (*downloadRuntime)(nil)
)

// staticDownloaderRuntimeStore adapts a static downloader slice into loadDownloadRuntime.
type staticDownloaderRuntimeStore struct {
	settings []downloadconfig.Downloader
}

func (s staticDownloaderRuntimeStore) LoadDownloaders(context.Context) ([]downloadconfig.Downloader, bool, error) {
	return append([]downloadconfig.Downloader(nil), s.settings...), len(s.settings) > 0, nil
}

// DownloadDeleteLinkageRuntime wraps the production multi-downloader runtime
// constructed via loadDownloadRuntime (qBittorrent + Transmission + rTorrent).
type DownloadDeleteLinkageRuntime struct {
	*downloadRuntime
}

// NewDownloadDeleteLinkageRuntime constructs the production multi-downloader
// runtime from configured downloadconfig.Downloader entries (the exact same
// loadDownloadRuntime path wired in internal/app/app.go).
func NewDownloadDeleteLinkageRuntime(
	ctx context.Context,
	settings []downloadconfig.Downloader,
	requestTimeout time.Duration,
	logger *slog.Logger,
) (*DownloadDeleteLinkageRuntime, error) {
	rt, err := loadDownloadRuntime(ctx, staticDownloaderRuntimeStore{settings: settings}, requestTimeout, logger)
	if err != nil {
		return nil, err
	}
	return &DownloadDeleteLinkageRuntime{downloadRuntime: rt}, nil
}

// SubmitterProvider returns the underlying downloadflow.SubmitterProvider
// (identical to downloadRuntime.submitters wired into ReconciliationHandler,
// PlanningService, and OrganizationHandler in internal/app/app.go).
func (r *DownloadDeleteLinkageRuntime) SubmitterProvider() downloadflow.SubmitterProvider {
	if r == nil || r.downloadRuntime == nil {
		return nil
	}
	return r.downloadRuntime.submitters
}

// TransferClient returns the underlying downloader.TransferClient for the named
// (or default) downloader so callers can pass it directly to organization.CanDeleteMovedTorrent.
func (r *DownloadDeleteLinkageRuntime) TransferClient(name string) (downloader.TransferClient, bool) {
	if r == nil || r.downloadRuntime == nil {
		return nil, false
	}
	entry, ok := r.downloadRuntime.controlClient(name)
	if !ok {
		return nil, false
	}
	tc, ok := entry.client.(downloader.TransferClient)
	return tc, ok
}

// NewDownloaderTransferAdapter wraps an existing internal/downloader TransferClient
// (*downloader.QBittorrent or *downloader.Transmission) with its logical downloader name.
func NewDownloaderTransferAdapter(name string, client downloader.TransferClient) (*DownloaderTransferAdapter, error) {
	if client == nil {
		return nil, errors.New("下载器客户端不能为空")
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		switch client.(type) {
		case *downloader.Transmission:
			trimmed = "Transmission"
		default:
			trimmed = "qBittorrent"
		}
	}
	return &DownloaderTransferAdapter{
		name:   trimmed,
		client: client,
	}, nil
}

func transferTorrentFromTask(task downloader.Task, downloaderName string) DownloadTransferTorrent {
	return DownloadTransferTorrent{
		Hash:        strings.ToLower(strings.TrimSpace(task.Hash)),
		Name:        task.Title,
		SavePath:    task.SavePath,
		ContentPath: task.ContentPath,
		Tags:        task.Tags,
		State:       task.State,
		Progress:    task.ProgressPercent,
		Downloader:  downloaderName,
	}
}

func transferFilesFromDownloader(files []downloader.TorrentFile) []DownloadTransferTorrentFile {
	out := make([]DownloadTransferTorrentFile, 0, len(files))
	for _, f := range files {
		out = append(out, DownloadTransferTorrentFile{
			Index:    f.Index,
			Name:     f.Name,
			Size:     f.Size,
			Priority: f.Priority,
		})
	}
	return out
}

// ListCompletedForTransfer returns completed torrents from the wrapped downloader
// that have not yet been tagged with TransferredTorrentTag ("已整理").
func (a *DownloaderTransferAdapter) ListCompletedForTransfer(ctx context.Context, requiredTag string) ([]DownloadTransferTorrent, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("下载器客户端不可用")
	}
	tasks, err := a.client.ListCompleted(ctx)
	if err != nil {
		return nil, err
	}
	requiredTag = strings.TrimSpace(requiredTag)
	out := make([]DownloadTransferTorrent, 0, len(tasks))
	for _, task := range tasks {
		if downloader.HasTag(task.Tags, TransferredTorrentTag) {
			continue
		}
		if requiredTag != "" && !downloader.HasTag(task.Tags, requiredTag) {
			continue
		}
		out = append(out, transferTorrentFromTask(task, a.name))
	}
	return out, nil
}

// GetTorrent inspects one torrent by hash and enforces requiredTag when non-empty.
func (a *DownloaderTransferAdapter) GetTorrent(ctx context.Context, hash string, requiredTag string) (DownloadTransferTorrent, bool, error) {
	if a == nil || a.client == nil {
		return DownloadTransferTorrent{}, false, errors.New("下载器客户端不可用")
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return DownloadTransferTorrent{}, false, nil
	}
	task, found, err := a.client.InspectControlTask(ctx, h)
	if err != nil || !found {
		return DownloadTransferTorrent{}, false, err
	}
	if tag := strings.TrimSpace(requiredTag); tag != "" && !downloader.HasTag(task.Tags, tag) {
		return DownloadTransferTorrent{}, false, nil
	}
	return transferTorrentFromTask(task, a.name), true, nil
}

// ListTorrentFiles returns the torrent's file entries from the wrapped downloader.
func (a *DownloaderTransferAdapter) ListTorrentFiles(ctx context.Context, hash string) ([]DownloadTransferTorrentFile, error) {
	if a == nil || a.client == nil {
		return nil, errors.New("下载器客户端不可用")
	}
	files, err := a.client.ListTorrentFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	return transferFilesFromDownloader(files), nil
}

// AddTorrentTag appends a tag/label onto the torrent in the wrapped downloader.
func (a *DownloaderTransferAdapter) AddTorrentTag(ctx context.Context, hash string, tag string) error {
	if a == nil || a.client == nil {
		return errors.New("下载器客户端不可用")
	}
	return a.client.AddTags(ctx, hash, []string{tag})
}

// RemoveTorrent removes the torrent with explicit deleteFiles semantics.
func (a *DownloaderTransferAdapter) RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error {
	if a == nil || a.client == nil {
		return errors.New("下载器客户端不可用")
	}
	return a.client.DeleteTorrent(ctx, hash, deleteFiles)
}

func (r *downloadRuntime) snapshotClients(downloaderName string) []downloadClientEntry {
	name := strings.TrimSpace(downloaderName)
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := make([]downloadClientEntry, 0, len(r.clients))
	for _, entry := range r.clients {
		if name == "" || strings.EqualFold(entry.name, name) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// GetTorrentInDownloader searches either the named downloader or all active downloaders
// (qBittorrent, Transmission, etc.) for a torrent matching hash and requiredTag.
func (r *downloadRuntime) GetTorrentInDownloader(
	ctx context.Context,
	downloaderName string,
	hash string,
	requiredTag string,
) (DownloadTransferTorrent, bool, error) {
	if r == nil || ctx == nil {
		return DownloadTransferTorrent{}, false, errors.New("下载器运行时不可用")
	}
	if err := ctx.Err(); err != nil {
		return DownloadTransferTorrent{}, false, err
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return DownloadTransferTorrent{}, false, nil
	}
	requiredTag = strings.TrimSpace(requiredTag)
	entries := r.snapshotClients(downloaderName)
	var (
		lastErr     error
		inspectedOK bool
	)
	for _, entry := range entries {
		controller, ok := entry.client.(downloader.TaskController)
		if !ok {
			continue
		}
		task, found, err := controller.InspectControlTask(ctx, h)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return DownloadTransferTorrent{}, false, ctxErr
			}
			lastErr = err
			continue
		}
		inspectedOK = true
		if !found {
			continue
		}
		if requiredTag != "" && !downloader.HasTag(task.Tags, requiredTag) {
			continue
		}
		return transferTorrentFromTask(task, entry.name), true, nil
	}
	if !inspectedOK && lastErr != nil {
		return DownloadTransferTorrent{}, false, lastErr
	}
	return DownloadTransferTorrent{}, false, nil
}

// GetTorrent searches all active downloaders for a torrent matching hash and requiredTag.
func (r *downloadRuntime) GetTorrent(ctx context.Context, hash string, requiredTag string) (DownloadTransferTorrent, bool, error) {
	return r.GetTorrentInDownloader(ctx, "", hash, requiredTag)
}

// RemoveTorrentInDownloader removes hash from either the named downloader or whichever active
// downloader currently owns hash, honoring explicit deleteFiles semantics.
func (r *downloadRuntime) RemoveTorrentInDownloader(
	ctx context.Context,
	downloaderName string,
	hash string,
	deleteFiles bool,
) error {
	if r == nil || ctx == nil {
		return errors.New("下载器运行时不可用")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return errors.New("种子 Hash 不能为空")
	}
	name := strings.TrimSpace(downloaderName)
	if name != "" {
		entries := r.snapshotClients(name)
		for _, entry := range entries {
			deleter, ok := entry.client.(downloader.TorrentDeleter)
			if !ok {
				continue
			}
			return deleter.DeleteTorrent(ctx, h, deleteFiles)
		}
		return errors.New("下载器不支持删除任务")
	}

	entries := r.snapshotClients("")
	var lastErr error
	for _, entry := range entries {
		controller, hasController := entry.client.(downloader.TaskController)
		deleter, hasDeleter := entry.client.(downloader.TorrentDeleter)
		if !hasController || !hasDeleter {
			continue
		}
		_, found, err := controller.InspectControlTask(ctx, h)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			lastErr = err
			continue
		}
		if !found {
			continue
		}
		return deleter.DeleteTorrent(ctx, h, deleteFiles)
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("下载任务不存在")
}

// RemoveTorrent locates hash across active downloaders and removes it with explicit deleteFiles.
func (r *downloadRuntime) RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error {
	return r.RemoveTorrentInDownloader(ctx, "", hash, deleteFiles)
}

// ListCompletedForTransfer aggregates completed untransferred torrents across all active downloaders.
func (r *downloadRuntime) ListCompletedForTransfer(ctx context.Context, requiredTag string) ([]DownloadTransferTorrent, error) {
	if r == nil || ctx == nil {
		return nil, errors.New("下载器运行时不可用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	requiredTag = strings.TrimSpace(requiredTag)
	entries := r.snapshotClients("")
	out := make([]DownloadTransferTorrent, 0)
	for _, entry := range entries {
		lister, ok := entry.client.(downloader.CompletedTaskLister)
		if !ok {
			continue
		}
		tasks, err := lister.ListCompleted(ctx)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		for _, task := range tasks {
			if downloader.HasTag(task.Tags, TransferredTorrentTag) {
				continue
			}
			if requiredTag != "" && !downloader.HasTag(task.Tags, requiredTag) {
				continue
			}
			out = append(out, transferTorrentFromTask(task, entry.name))
		}
	}
	return out, nil
}

// ListTorrentFiles locates hash across active downloaders and returns its file list.
func (r *downloadRuntime) ListTorrentFiles(ctx context.Context, hash string) ([]DownloadTransferTorrentFile, error) {
	if r == nil || ctx == nil {
		return nil, errors.New("下载器运行时不可用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return []DownloadTransferTorrentFile{}, nil
	}
	for _, entry := range r.snapshotClients("") {
		controller, hasCtrl := entry.client.(downloader.TaskController)
		lister, hasLister := entry.client.(downloader.TorrentFileLister)
		if !hasCtrl || !hasLister {
			continue
		}
		_, found, err := controller.InspectControlTask(ctx, h)
		if err != nil || !found {
			continue
		}
		files, err := lister.ListTorrentFiles(ctx, h)
		if err != nil {
			return nil, err
		}
		return transferFilesFromDownloader(files), nil
	}
	return []DownloadTransferTorrentFile{}, nil
}

// AddTorrentTag locates hash across active downloaders and appends tag.
func (r *downloadRuntime) AddTorrentTag(ctx context.Context, hash string, tag string) error {
	if r == nil || ctx == nil {
		return errors.New("下载器运行时不可用")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return errors.New("种子 Hash 不能为空")
	}
	for _, entry := range r.snapshotClients("") {
		controller, hasCtrl := entry.client.(downloader.TaskController)
		tagger, hasTagger := entry.client.(downloader.TorrentTagger)
		if !hasCtrl || !hasTagger {
			continue
		}
		_, found, err := controller.InspectControlTask(ctx, h)
		if err != nil || !found {
			continue
		}
		return tagger.AddTags(ctx, h, []string{tag})
	}
	return errors.New("下载任务不存在")
}
