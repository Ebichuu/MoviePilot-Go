package app

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/scraper"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

const (
	defaultDirectoryMonitorInterval  = time.Minute
	defaultDirectoryMonitorStability = 5 * time.Second
	directoryMonitorDirectoriesKey   = "Directories"
)

type directoryMonitorStore interface {
	GetSetting(ctx context.Context, key string, target any) (bool, error)
	RecordManualOrganizationWithMode(ctx context.Context, source, target, mode string) error
	RecordFailedOrganization(ctx context.Context, source, target, mode, errMsg string) error
}

type processedFileStamp struct {
	size    int64
	modTime int64
}

type directoryMonitorRuntimeConfig struct {
	DownloadTmpExts  []string
	TransferThreads  int
	ScrapSource      string
	ScrapFollowTMDB  bool
	DownloadSubtitle bool
}

// directoryMonitor 定时巡检 V2 `Directories` 中 `monitor_type == "monitor"` 的本地目录，
// 对新落盘且已写稳的视频文件执行识别、自定义模板命名、不可变计划整理与成败历史落库。
type directoryMonitor struct {
	store       directoryMonitorStore
	templatesFn func() organization.NamingTemplates
	logger      *slog.Logger
	interval    time.Duration
	stability   time.Duration
	recognizer  *metadata.Coordinator
	scraper     httpapi.ManualScraper
	refresher   httpapi.MediaServerRefresher
	eventBus    *events.Bus
	storage     storage.Provider

	mu             sync.Mutex
	runtimeCfg     directoryMonitorRuntimeConfig
	startedAt      time.Time
	scanning       bool
	triggeredUntil time.Time
	progressValue  float64
	progressText   string
	processed      map[string]processedFileStamp
	triggerCh      chan struct{}
}

// SetRuntimeConfig 热更新目录监控的临时文件后缀（DOWNLOAD_TMPEXT）、并发线程数（TRANSFER_THREADS）与刮削源配置。
func (m *directoryMonitor) SetRuntimeConfig(cfg directoryMonitorRuntimeConfig) {
	if m == nil {
		return
	}
	if cfg.TransferThreads <= 0 {
		cfg.TransferThreads = 2
	}
	if strings.TrimSpace(cfg.ScrapSource) == "" {
		cfg.ScrapSource = "themoviedb"
	}
	m.mu.Lock()
	m.runtimeCfg = cfg
	m.mu.Unlock()
}

func (m *directoryMonitor) currentRuntimeConfig() directoryMonitorRuntimeConfig {
	if m == nil {
		return directoryMonitorRuntimeConfig{TransferThreads: 2, ScrapSource: "themoviedb", ScrapFollowTMDB: true}
	}
	m.mu.Lock()
	cfg := m.runtimeCfg
	m.mu.Unlock()
	if cfg.TransferThreads <= 0 {
		cfg.TransferThreads = 2
	}
	if strings.TrimSpace(cfg.ScrapSource) == "" {
		cfg.ScrapSource = "themoviedb"
	}
	return cfg
}

// SetStorage 注入多存储提供方，使目录监控支持本地→云盘（如 115）与云盘同盘整理。
func (m *directoryMonitor) SetStorage(provider storage.Provider) {
	if m == nil {
		return
	}
	m.storage = provider
}

// SetPostHooks 注入目录监控整理完成后的可选闭环钩子（刮削、媒体库刷新、事件发布）。
func (m *directoryMonitor) SetPostHooks(
	recognizer *metadata.Coordinator,
	scraper httpapi.ManualScraper,
	refresher httpapi.MediaServerRefresher,
	eventBus *events.Bus,
) {
	if m == nil {
		return
	}
	m.recognizer = recognizer
	m.scraper = scraper
	m.refresher = refresher
	m.eventBus = eventBus
}

func newDirectoryMonitor(
	store directoryMonitorStore,
	templatesFn func() organization.NamingTemplates,
	logger *slog.Logger,
) *directoryMonitor {
	if store == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &directoryMonitor{
		store:       store,
		templatesFn: templatesFn,
		logger:      logger,
		interval:    defaultDirectoryMonitorInterval,
		stability:   defaultDirectoryMonitorStability,
		startedAt:   time.Now().UTC(),
		processed:   make(map[string]processedFileStamp),
		triggerCh:   make(chan struct{}, 1),
	}
}

// Start 在后台协程中按周期运行目录监控，并在 ctx 取消时优雅退出。
func (m *directoryMonitor) Start(ctx context.Context) {
	if m == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = m.ScanOnce(ctx)
			case <-m.triggerCh:
				_ = m.ScanOnce(ctx)
			}
		}
	}()
}

// TriggerScan 立即触发一次目录监控扫描（若当前已有扫描在进行则合并）。
func (m *directoryMonitor) TriggerScan(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.triggeredUntil = time.Now().Add(3 * time.Second)
	if !m.scanning {
		m.progressValue = 5
		m.progressText = "正在准备扫描监控目录..."
	}
	m.mu.Unlock()
	select {
	case m.triggerCh <- struct{}{}:
	default:
	}
	return nil
}

func (m *directoryMonitor) setProgress(value float64, text string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if value >= 0 {
		m.progressValue = value
	}
	if strings.TrimSpace(text) != "" {
		m.progressText = text
	}
	m.mu.Unlock()
}

// ScanProgress 返回目录监控当前的实时扫描进度快照。
func (m *directoryMonitor) ScanProgress(now time.Time) (httpapi.ScheduleProgress, bool) {
	if m == nil {
		return httpapi.ScheduleProgress{}, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	m.mu.Lock()
	running := m.scanning || (!m.triggeredUntil.IsZero() && now.Before(m.triggeredUntil))
	value := m.progressValue
	text := m.progressText
	m.mu.Unlock()
	return httpapi.ScheduleProgress{
		Enable: running,
		Value:  value,
		Text:   text,
	}, true
}

// ScheduleInfo 将目录监控投影为 V2 `/dashboard/schedule` 条目。
func (m *directoryMonitor) ScheduleInfo(now time.Time, loc *time.Location) (httpapi.ScheduleInfo, bool) {
	if m == nil {
		return httpapi.ScheduleInfo{}, false
	}
	m.mu.Lock()
	base := m.startedAt
	interval := m.interval
	scanning := m.scanning || (!m.triggeredUntil.IsZero() && now.Before(m.triggeredUntil))
	m.mu.Unlock()

	if base.IsZero() {
		base = now
	}
	if interval <= 0 {
		interval = defaultDirectoryMonitorInterval
	}
	elapsed := now.Sub(base)
	steps := elapsed/interval + 1
	if elapsed < 0 {
		steps = 1
	}
	next := base.Add(steps * interval)
	status := "等待"
	if scanning {
		status = "正在运行"
	}
	return httpapi.ScheduleInfo{
		ID:       "directory_monitor",
		Name:     "目录监控整理",
		Provider: "系统",
		Status:   status,
		NextRun:  formatScheduleNextRun(now, next, loc),
	}, true
}

// ScanOnce 读取当前配置中所有 `monitor_type == "monitor"` 的本地目录并整理新文件。
func (m *directoryMonitor) ScanOnce(ctx context.Context) error {
	if m == nil || m.store == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	if m.scanning {
		m.mu.Unlock()
		return nil
	}
	m.scanning = true
	m.triggeredUntil = time.Time{}
	m.progressValue = 10
	m.progressText = "正在读取监控目录配置..."
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.scanning = false
		m.progressValue = 100
		m.progressText = "目录监控扫描完成"
		m.mu.Unlock()
	}()

	var directories []downloadconfig.Directory
	found, err := m.store.GetSetting(ctx, directoryMonitorDirectoriesKey, &directories)
	if err != nil {
		m.logger.Warn("目录监控读取目录配置失败", "error", err)
		return err
	}
	if !found || len(directories) == 0 {
		return nil
	}

	var templates organization.NamingTemplates
	if m.templatesFn != nil {
		templates = m.templatesFn()
	}
	excludeWords := httpapi.LoadTransferExcludeWords(ctx, m.store)

	totalEnabled := 0
	for _, dir := range directories {
		if isDirectoryMonitorEnabled(dir) {
			totalEnabled++
		}
	}
	if totalEnabled == 0 {
		return nil
	}

	scannedIdx := 0
	for _, dir := range directories {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isDirectoryMonitorEnabled(dir) {
			continue
		}
		pct := 15.0 + 75.0*float64(scannedIdx)/float64(totalEnabled)
		scannedIdx++
		m.setProgress(pct, fmt.Sprintf("正在扫描监控目录 (%d/%d)...", scannedIdx, totalEnabled))
		mode, okMode := parseMonitorTransferMode(dir.TransferType)
		if !okMode {
			continue
		}
		downloadRoot, okDown := dir.LocalDownloadPath()
		libraryRoot, okLib := dir.LocalLibraryPath()
		if okDown && okLib {
			m.scanDirectory(ctx, dir, downloadRoot, libraryRoot, mode, templates, excludeWords)
			continue
		}
		// 非纯本地目录（如 local→u115 或 u115→u115）使用多存储提供方整理。
		if m.storage != nil {
			m.scanCloudDirectory(ctx, dir, mode, templates, excludeWords)
		}
	}
	return nil
}

func (m *directoryMonitor) scanCloudDirectory(
	ctx context.Context,
	dir downloadconfig.Directory,
	mode organizer.Mode,
	templates organization.NamingTemplates,
	excludeWords []string,
) {
	srcStorage := ""
	if dir.Storage != nil {
		srcStorage = strings.TrimSpace(*dir.Storage)
	}
	if srcStorage == "" {
		srcStorage = "local"
	}
	dstStorage := ""
	if dir.LibraryStorage != nil {
		dstStorage = strings.TrimSpace(*dir.LibraryStorage)
	}
	if dstStorage == "" {
		dstStorage = srcStorage
	}
	srcPath := ""
	if dir.DownloadPath != nil {
		srcPath = strings.TrimSpace(*dir.DownloadPath)
	}
	dstPath := ""
	if dir.LibraryPath != nil {
		dstPath = strings.TrimSpace(*dir.LibraryPath)
	}
	if srcPath == "" || dstPath == "" {
		return
	}
	if strings.EqualFold(srcStorage, "local") {
		absDownload, err := filepath.Abs(srcPath)
		if err != nil {
			return
		}
		info, err := os.Stat(absDownload)
		if err != nil || !info.IsDir() {
			return
		}
		now := time.Now()
		_ = filepath.WalkDir(absDownload, func(filePath string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || ctx.Err() != nil {
				return nil
			}
			if entry.IsDir() {
				if strings.HasPrefix(entry.Name(), ".") && filePath != absDownload {
					return filepath.SkipDir
				}
				return nil
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || isTempDownloadFileWithExts(name, m.currentRuntimeConfig().DownloadTmpExts) || !organization.IsVideoFilename(name) || media.MatchTransferExclude(filePath, excludeWords) {
				return nil
			}
			fileInfo, statErr := entry.Info()
			if statErr != nil || !fileInfo.Mode().IsRegular() {
				return nil
			}
			if m.stability > 0 && now.Sub(fileInfo.ModTime()) < m.stability {
				return nil
			}
			stamp := processedFileStamp{size: fileInfo.Size(), modTime: fileInfo.ModTime().UnixNano()}
			key := srcStorage + ":" + filePath + "->" + dstStorage
			m.mu.Lock()
			prev, seen := m.processed[key]
			m.mu.Unlock()
			if seen && prev == stamp {
				return nil
			}
			m.setProgress(-1, "正在整理文件: "+filepath.Base(filePath))
			if err := m.organizeCloudFile(ctx, dir, srcStorage, dstStorage, filePath, dstPath, mode, templates); err != nil {
				m.logger.Warn("云盘目录监控整理失败", "source", filePath, "target_storage", dstStorage, "error", err)
				return nil
			}
			m.mu.Lock()
			m.processed[key] = stamp
			m.mu.Unlock()
			return nil
		})
		return
	}

	// 远端存储（如 115）递归扫描目录并执行同盘/跨盘整理。
	var walkRemote func(dirPath string, depth int)
	walkRemote = func(dirPath string, depth int) {
		if depth > 8 || ctx.Err() != nil {
			return
		}
		items, err := m.storage.List(ctx, srcStorage, dirPath, "name", "")
		if err != nil {
			return
		}
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			if item.Type == "dir" {
				if strings.HasPrefix(item.Name, ".") {
					continue
				}
				walkRemote(item.Path, depth+1)
				continue
			}
			if strings.HasPrefix(item.Name, ".") || isTempDownloadFileWithExts(item.Name, m.currentRuntimeConfig().DownloadTmpExts) || !organization.IsVideoFilename(item.Name) || media.MatchTransferExclude(item.Path, excludeWords) {
				continue
			}
			var sz int64
			if item.Size != nil {
				sz = *item.Size
			}
			var mt int64
			if item.ModifyTime != nil {
				mt = int64(*item.ModifyTime)
			}
			stamp := processedFileStamp{size: sz, modTime: mt}
			key := srcStorage + ":" + item.Path + "->" + dstStorage
			m.mu.Lock()
			prev, seen := m.processed[key]
			m.mu.Unlock()
			if seen && prev == stamp {
				continue
			}
			m.setProgress(-1, "正在整理云端文件: "+item.Name)
			if err := m.organizeCloudFile(ctx, dir, srcStorage, dstStorage, item.Path, dstPath, mode, templates); err != nil {
				m.logger.Warn("云盘目录监控整理失败", "source", item.Path, "storage", srcStorage, "error", err)
				continue
			}
			m.mu.Lock()
			m.processed[key] = stamp
			m.mu.Unlock()
		}
	}
	walkRemote(srcPath, 0)
}

func (m *directoryMonitor) organizeCloudFile(
	ctx context.Context,
	dir downloadconfig.Directory,
	srcStorage, dstStorage, sourcePath, libraryRoot string,
	mode organizer.Mode,
	templates organization.NamingTemplates,
) error {
	parsed := media.Parse(path.Base(strings.ReplaceAll(sourcePath, `\`, "/")), media.Options{})
	mediaType := string(parsed.Type)
	if dir.MediaType != nil && strings.TrimSpace(*dir.MediaType) != "" {
		mediaType = strings.TrimSpace(*dir.MediaType)
	}
	category := ""
	if dir.MediaCategory != nil {
		category = strings.TrimSpace(*dir.MediaCategory)
	}
	renaming := dir.Renaming == nil || *dir.Renaming
	var relTarget string
	if renaming {
		rendered, err := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath: sourcePath,
			MediaType:  mediaType,
			Category:   category,
		}, templates)
		if err != nil {
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, libraryRoot, string(mode), err.Error())
			return err
		}
		relTarget = rendered
	} else {
		relTarget = path.Base(strings.ReplaceAll(sourcePath, `\`, "/"))
	}
	prefix := make([]string, 0, 2)
	if dir.LibraryTypeFolder != nil && *dir.LibraryTypeFolder && mediaType != "" && mediaType != string(media.TypeUnknown) {
		prefix = append(prefix, mediaType)
	}
	if dir.LibraryCategoryFolder != nil && *dir.LibraryCategoryFolder && category != "" {
		prefix = append(prefix, category)
	}
	if len(prefix) > 0 {
		relTarget = path.Join(append(prefix, relTarget)...)
	}
	targetPath := path.Join(strings.TrimRight(strings.ReplaceAll(libraryRoot, `\`, "/"), "/"), relTarget)

	if strings.EqualFold(srcStorage, dstStorage) {
		transferer, ok := m.storage.(storage.FileTransferer)
		if !ok {
			err := fmt.Errorf("存储 %s 不支持同盘移动/复制", srcStorage)
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
			return err
		}
		var (
			done bool
			err  error
		)
		if mode == organizer.Copy {
			done, err = transferer.Copy(ctx, srcStorage, sourcePath, targetPath)
		} else {
			done, err = transferer.Move(ctx, srcStorage, sourcePath, targetPath)
		}
		if err != nil || !done {
			if err == nil {
				err = fmt.Errorf("云盘整理未执行")
			}
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
			return err
		}
	} else {
		writer, okWriter := m.storage.(storage.FileWriter)
		if !okWriter {
			err := fmt.Errorf("存储 %s 不支持上传写入", dstStorage)
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
			return err
		}
		var (
			f    *os.File
			size int64 = -1
		)
		if strings.EqualFold(srcStorage, "local") {
			var openErr error
			f, openErr = os.Open(sourcePath)
			if openErr != nil {
				_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), openErr.Error())
				return openErr
			}
			defer func() { _ = f.Close() }()
			if info, statErr := f.Stat(); statErr == nil {
				size = info.Size()
			}
			if err := writer.Write(ctx, dstStorage, targetPath, f, size); err != nil {
				_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
				return err
			}
			if mode == organizer.Move {
				_ = f.Close()
				_ = os.Remove(sourcePath)
			}
		} else {
			opener, okOpener := m.storage.(storage.FileOpener)
			if !okOpener {
				err := fmt.Errorf("存储 %s 不支持读取", srcStorage)
				_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
				return err
			}
			rc, _, openErr := opener.Open(ctx, srcStorage, sourcePath)
			if openErr != nil {
				_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), openErr.Error())
				return openErr
			}
			defer func() { _ = rc.Close() }()
			if err := writer.Write(ctx, dstStorage, targetPath, rc, -1); err != nil {
				_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
				return err
			}
			if mode == organizer.Move {
				_ = rc.Close()
				_, _ = m.storage.Delete(ctx, srcStorage, sourcePath)
			}
		}
	}

	if err := m.store.RecordManualOrganizationWithMode(ctx, sourcePath, targetPath, string(mode)); err != nil {
		m.logger.Warn("云盘目录监控记录整理历史失败", "source", sourcePath, "target", targetPath, "error", err)
	}
	cloudScraped := m.scrapeMonitoredCloudFile(ctx, dir, parsed, dstStorage, targetPath)
	if m.refresher != nil {
		_ = m.refresher.RefreshAllMediaServers(ctx)
	}
	if m.eventBus != nil {
		m.eventBus.Publish(events.Event{
			Type: events.TypeOrganizationCompleted,
			Payload: map[string]any{
				"source":         "directory_monitor",
				"source_path":    sourcePath,
				"target_path":    targetPath,
				"storage":        srcStorage,
				"target_storage": dstStorage,
				"mode":           string(mode),
				"media_type":     mediaType,
				"scraped":        cloudScraped,
			},
		})
	}
	return nil
}

func (m *directoryMonitor) scanDirectory(
	ctx context.Context,
	dir downloadconfig.Directory,
	downloadRoot string,
	libraryRoot string,
	mode organizer.Mode,
	templates organization.NamingTemplates,
	excludeWords []string,
) {
	absDownload, err := filepath.Abs(downloadRoot)
	if err != nil {
		return
	}
	absLibrary, err := filepath.Abs(libraryRoot)
	if err != nil || strings.EqualFold(filepath.Clean(absDownload), filepath.Clean(absLibrary)) {
		return
	}
	info, err := os.Stat(absDownload)
	if err != nil || !info.IsDir() {
		return
	}

	now := time.Now()
	_ = filepath.WalkDir(absDownload, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() {
			if strings.HasPrefix(entry.Name(), ".") && filePath != absDownload {
				return filepath.SkipDir
			}
			// 识别蓝光原盘目录（BDMV），整盘保留目录结构整理并跳过拆散内部 .m2ts 流文件。
			if filePath != absDownload && organization.IsBluRayDir(filePath) {
				if err := m.organizeBluRayDisc(ctx, dir, absDownload, absLibrary, filePath, mode, templates); err != nil {
					m.logger.Warn("目录监控蓝光原盘整理失败", "source", filePath, "error", err)
				}
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || isTempDownloadFileWithExts(name, m.currentRuntimeConfig().DownloadTmpExts) || !organization.IsVideoFilename(name) || media.MatchTransferExclude(filePath, excludeWords) {
			return nil
		}
		fileInfo, statErr := entry.Info()
		if statErr != nil || !fileInfo.Mode().IsRegular() {
			return nil
		}
		if m.stability > 0 && now.Sub(fileInfo.ModTime()) < m.stability {
			return nil
		}

		stamp := processedFileStamp{size: fileInfo.Size(), modTime: fileInfo.ModTime().UnixNano()}
		m.mu.Lock()
		prev, seen := m.processed[filePath]
		m.mu.Unlock()
		if seen && prev == stamp {
			return nil
		}

		m.setProgress(-1, "正在整理文件: "+filepath.Base(filePath))
		if err := m.organizeMonitoredFile(ctx, dir, absDownload, absLibrary, filePath, mode, templates); err != nil {
			m.logger.Warn("目录监控整理失败", "source", filePath, "error", err)
			return nil
		}

		m.mu.Lock()
		m.processed[filePath] = stamp
		m.mu.Unlock()
		return nil
	})
}

func (m *directoryMonitor) organizeMonitoredFile(
	ctx context.Context,
	dir downloadconfig.Directory,
	downloadRoot string,
	libraryRoot string,
	sourcePath string,
	mode organizer.Mode,
	templates organization.NamingTemplates,
) error {
	parsed := media.ParsePath(sourcePath, media.Options{})
	mediaType := string(parsed.Type)
	if dir.MediaType != nil && strings.TrimSpace(*dir.MediaType) != "" {
		mediaType = strings.TrimSpace(*dir.MediaType)
	}
	category := ""
	if dir.MediaCategory != nil {
		category = strings.TrimSpace(*dir.MediaCategory)
	}

	renaming := dir.Renaming == nil || *dir.Renaming
	var relTarget string
	if renaming {
		rendered, err := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath: sourcePath,
			MediaType:  mediaType,
			Category:   category,
		}, templates)
		if err != nil {
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, libraryRoot, string(mode), err.Error())
			return err
		}
		relTarget = rendered
	} else {
		rel, err := filepath.Rel(downloadRoot, sourcePath)
		if err != nil {
			_ = m.store.RecordFailedOrganization(ctx, sourcePath, libraryRoot, string(mode), err.Error())
			return err
		}
		relTarget = filepath.ToSlash(rel)
	}

	prefix := make([]string, 0, 2)
	if dir.LibraryTypeFolder != nil && *dir.LibraryTypeFolder && mediaType != "" && mediaType != string(media.TypeUnknown) {
		prefix = append(prefix, mediaType)
	}
	if dir.LibraryCategoryFolder != nil && *dir.LibraryCategoryFolder && category != "" {
		prefix = append(prefix, category)
	}
	if len(prefix) > 0 {
		relTarget = path.Join(append(prefix, relTarget)...)
	}

	targetPath := filepath.Clean(filepath.Join(libraryRoot, filepath.FromSlash(relTarget)))

	expectedSize, expectedSHA256, err := organizer.FingerprintFile(ctx, sourcePath)
	if err != nil {
		_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), fmt.Sprintf("计算文件指纹失败: %v", err))
		return err
	}
	overwriteMode := ""
	if dir.OverwriteMode != nil {
		overwriteMode = strings.ToLower(strings.TrimSpace(*dir.OverwriteMode))
	}
	plan, err := organizer.BuildPlan(libraryRoot, []organizer.Operation{{
		Source:         sourcePath,
		Target:         targetPath,
		Mode:           mode,
		OverwriteMode:  overwriteMode,
		ExpectedSize:   expectedSize,
		ExpectedSHA256: expectedSHA256,
	}})
	if err != nil {
		_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), fmt.Sprintf("构建整理计划失败: %v", err))
		return err
	}
	if err := organizer.ExecuteWithinSourceRoot(ctx, downloadRoot, plan); err != nil {
		_ = m.store.RecordFailedOrganization(ctx, sourcePath, targetPath, string(mode), err.Error())
		if m.eventBus != nil {
			m.eventBus.Publish(events.Event{
				Type: events.TypeTransferFailed,
				Payload: map[string]any{
					"source":      "directory_monitor",
					"source_path": sourcePath,
					"target_path": targetPath,
					"mode":        string(mode),
					"error":       err.Error(),
				},
			})
		}
		return err
	}
	// 洗版/覆盖模式下清理同目录被替代的旧版本文件
	if overwriteMode == "always" || overwriteMode == "size" || overwriteMode == "latest" {
		if _, delErr := organization.DeleteReplacedFiles(targetPath, nil); delErr != nil {
			m.logger.Warn("清理旧版本文件失败", "target", targetPath, "error", delErr)
		}
	}
	// 同步整理配套字幕（RMT_SUBEXT）与外挂音轨（RMT_AUDIOEXT）并广播标准事件
	m.transferCompanionFiles(ctx, downloadRoot, libraryRoot, sourcePath, targetPath, mode, overwriteMode)
	if err := m.store.RecordManualOrganizationWithMode(ctx, sourcePath, targetPath, string(mode)); err != nil {
		m.logger.Warn("目录监控记录整理成功历史失败", "source", sourcePath, "target", targetPath, "error", err)
	}
	scraped := m.scrapeMonitoredFile(ctx, dir, parsed, targetPath)
	refreshed := false
	if m.refresher != nil {
		if err := m.refresher.RefreshAllMediaServers(ctx); err != nil {
			m.logger.Warn("目录监控整理后刷新媒体服务器失败", "target", targetPath, "error", err)
		} else {
			refreshed = true
		}
	}
	if m.eventBus != nil {
		m.eventBus.Publish(events.Event{
			Type: events.TypeOrganizationCompleted,
			Payload: map[string]any{
				"source":      "directory_monitor",
				"source_path": sourcePath,
				"target_path": targetPath,
				"mode":        string(mode),
				"media_type":  mediaType,
				"scraped":     scraped,
				"refreshed":   refreshed,
			},
		})
	}
	m.logger.Info("目录监控整理完成", "source", sourcePath, "target", targetPath, "mode", string(mode), "scraped", scraped, "refreshed", refreshed)
	return nil
}

func (m *directoryMonitor) scrapeMonitoredFile(
	ctx context.Context,
	dir downloadconfig.Directory,
	parsed media.ParseResult,
	targetPath string,
) bool {
	if m == nil || m.scraper == nil || m.recognizer == nil || dir.Scraping == nil || !*dir.Scraping {
		return false
	}
	keyword := strings.TrimSpace(parsed.Name())
	if keyword == "" {
		return false
	}
	yearInt, _ := strconv.Atoi(strings.TrimSpace(parsed.Year))
	scrapSrc := m.currentRuntimeConfig().ScrapSource
	if scrapSrc == "" {
		scrapSrc = "themoviedb"
	}
	results, err := m.recognizer.Search(ctx, metadata.Query{
		Keyword: keyword,
		Year:    yearInt,
		Source:  scrapSrc,
	})
	if err != nil {
		return false
	}
	tmdbID := 0
	isTV := parsed.Type == media.TypeTV
	for _, match := range results.Matches {
		item := match.Media
		if !strings.EqualFold(item.Source, "themoviedb") {
			continue
		}
		if id, convErr := strconv.Atoi(strings.TrimSpace(item.ID)); convErr == nil && id > 0 {
			tmdbID = id
			if strings.EqualFold(item.Type, "tv") || item.Type == "电视剧" {
				isTV = true
			}
			break
		}
	}
	if tmdbID <= 0 {
		return false
	}
	if isTV {
		if err := m.scraper.ScrapeTVShowNFO(ctx, tmdbID, targetPath); err != nil {
			m.logger.Warn("目录监控剧集 NFO 刮削失败", "target", targetPath, "error", err)
		}
		if err := m.scraper.ScrapeTVShowImages(ctx, tmdbID, targetPath); err != nil {
			m.logger.Warn("目录监控剧集图片刮削失败", "target", targetPath, "error", err)
		}
		if parsed.BeginSeason > 0 && parsed.BeginEpisode > 0 {
			if err := m.scraper.ScrapeEpisodeNFO(ctx, tmdbID, parsed.BeginSeason, parsed.BeginEpisode, targetPath); err != nil {
				m.logger.Warn("目录监控单集 NFO 刮削失败", "target", targetPath, "error", err)
			}
			if err := m.scraper.ScrapeEpisodeImages(ctx, tmdbID, parsed.BeginSeason, parsed.BeginEpisode, targetPath); err != nil {
				m.logger.Warn("目录监控单集图片刮削失败", "target", targetPath, "error", err)
			}
		}
		return true
	}
	if err := m.scraper.ScrapeMovieNFO(ctx, tmdbID, targetPath); err != nil {
		m.logger.Warn("目录监控电影 NFO 刮削失败", "target", targetPath, "error", err)
	}
	if err := m.scraper.ScrapeMovieImages(ctx, tmdbID, targetPath); err != nil {
		m.logger.Warn("目录监控电影图片刮削失败", "target", targetPath, "error", err)
	}
	return true
}

func (m *directoryMonitor) transferCompanionFiles(
	ctx context.Context,
	downloadRoot, libraryRoot, videoSource, videoTarget string,
	mode organizer.Mode,
	overwriteMode string,
) {
	companions := organization.FindCompanionFiles(videoSource, videoTarget)
	for _, comp := range companions {
		size, sum, fpErr := organizer.FingerprintFile(ctx, comp.SourcePath)
		var transferErr error
		if fpErr != nil {
			transferErr = fpErr
		} else if plan, perr := organizer.BuildPlan(libraryRoot, []organizer.Operation{{
			Source:         comp.SourcePath,
			Target:         comp.TargetPath,
			Mode:           mode,
			OverwriteMode:  overwriteMode,
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}}); perr != nil {
			transferErr = perr
		} else {
			transferErr = organizer.ExecuteWithinSourceRoot(ctx, downloadRoot, plan)
		}
		if m.eventBus == nil {
			continue
		}
		payload := map[string]any{
			"source_path": comp.SourcePath,
			"target_path": comp.TargetPath,
			"kind":        string(comp.Kind),
			"lang":        comp.LangTag,
		}
		if transferErr != nil {
			payload["error"] = transferErr.Error()
			if comp.Kind == organization.CompanionAudio {
				m.eventBus.Publish(events.Event{Type: events.TypeAudioTransferFailed, Payload: payload})
			} else {
				m.eventBus.Publish(events.Event{Type: events.TypeSubtitleTransferFailed, Payload: payload})
			}
			continue
		}
		if comp.Kind == organization.CompanionAudio {
			m.eventBus.Publish(events.Event{Type: events.TypeAudioTransferComplete, Payload: payload})
		} else {
			m.eventBus.Publish(events.Event{Type: events.TypeSubtitleTransferComplete, Payload: payload})
		}
	}
}

func (m *directoryMonitor) organizeBluRayDisc(
	ctx context.Context,
	dir downloadconfig.Directory,
	downloadRoot, libraryRoot, discSourceDir string,
	mode organizer.Mode,
	templates organization.NamingTemplates,
) error {
	relDir, err := organization.RenderBluRayTargetDir(discSourceDir, templates)
	if err != nil {
		return err
	}
	parsed := media.ParsePath(discSourceDir, media.Options{})
	mediaType := string(parsed.Type)
	if dir.MediaType != nil && strings.TrimSpace(*dir.MediaType) != "" {
		mediaType = strings.TrimSpace(*dir.MediaType)
	}
	if dir.LibraryTypeFolder != nil && *dir.LibraryTypeFolder && mediaType != "" && mediaType != string(media.TypeUnknown) {
		relDir = path.Join(mediaType, relDir)
	}
	targetDiscDir := filepath.Clean(filepath.Join(libraryRoot, filepath.FromSlash(relDir)))
	overwriteMode := ""
	if dir.OverwriteMode != nil {
		overwriteMode = strings.ToLower(strings.TrimSpace(*dir.OverwriteMode))
	}
	var ops []organizer.Operation
	_ = filepath.WalkDir(discSourceDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(discSourceDir, p)
		if rerr != nil {
			return nil
		}
		sz, sum, fpErr := organizer.FingerprintFile(ctx, p)
		if fpErr != nil {
			return nil
		}
		ops = append(ops, organizer.Operation{
			Source:         p,
			Target:         filepath.Join(targetDiscDir, rel),
			Mode:           mode,
			OverwriteMode:  overwriteMode,
			ExpectedSize:   sz,
			ExpectedSHA256: sum,
		})
		return nil
	})
	if len(ops) == 0 {
		return nil
	}
	plan, err := organizer.BuildPlan(libraryRoot, ops)
	if err != nil {
		_ = m.store.RecordFailedOrganization(ctx, discSourceDir, targetDiscDir, string(mode), err.Error())
		return err
	}
	if err := organizer.ExecuteWithinSourceRoot(ctx, downloadRoot, plan); err != nil {
		_ = m.store.RecordFailedOrganization(ctx, discSourceDir, targetDiscDir, string(mode), err.Error())
		return err
	}
	_ = m.store.RecordManualOrganizationWithMode(ctx, discSourceDir, targetDiscDir, string(mode))
	if m.eventBus != nil {
		m.eventBus.Publish(events.Event{
			Type: events.TypeOrganizationCompleted,
			Payload: map[string]any{
				"source":      "directory_monitor_bluray",
				"source_path": discSourceDir,
				"target_path": targetDiscDir,
				"mode":        string(mode),
				"media_type":  mediaType,
			},
		})
	}
	return nil
}

func (m *directoryMonitor) scrapeMonitoredCloudFile(
	ctx context.Context,
	dir downloadconfig.Directory,
	parsed media.ParseResult,
	storageName string,
	remoteTargetPath string,
) bool {
	if m == nil || m.scraper == nil || m.recognizer == nil || m.storage == nil || dir.Scraping == nil || !*dir.Scraping {
		return false
	}
	writer, ok := m.storage.(storage.FileWriter)
	if !ok {
		return false
	}
	keyword := strings.TrimSpace(parsed.Name())
	if keyword == "" {
		return false
	}
	yearInt, _ := strconv.Atoi(strings.TrimSpace(parsed.Year))
	scrapSrc := m.currentRuntimeConfig().ScrapSource
	if scrapSrc == "" {
		scrapSrc = "themoviedb"
	}
	results, err := m.recognizer.Search(ctx, metadata.Query{
		Keyword: keyword,
		Year:    yearInt,
		Source:  scrapSrc,
	})
	if err != nil {
		return false
	}
	tmdbID := 0
	isTV := parsed.Type == media.TypeTV
	for _, match := range results.Matches {
		if !strings.EqualFold(match.Media.Source, "themoviedb") {
			continue
		}
		if id, convErr := strconv.Atoi(strings.TrimSpace(match.Media.ID)); convErr == nil && id > 0 {
			tmdbID = id
			if strings.EqualFold(match.Media.Type, "tv") || match.Media.Type == "电视剧" {
				isTV = true
			}
			break
		}
	}
	if tmdbID <= 0 {
		return false
	}
	uploaded, err := scraper.ScrapeRemote(ctx, m.scraper, writer, storageName, remoteTargetPath, isTV, tmdbID, parsed.BeginSeason, parsed.BeginEpisode)
	if err != nil {
		m.logger.Warn("云盘目录监控远端刮削失败", "storage", storageName, "target", remoteTargetPath, "error", err)
		return uploaded > 0
	}
	return uploaded > 0
}

func isDirectoryMonitorEnabled(dir downloadconfig.Directory) bool {
	if dir.MonitorType == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(*dir.MonitorType), "monitor")
}

func parseMonitorTransferMode(raw *string) (organizer.Mode, bool) {
	if raw == nil {
		return organizer.Move, true
	}
	switch strings.ToLower(strings.TrimSpace(*raw)) {
	case "", "move":
		return organizer.Move, true
	case "copy":
		return organizer.Copy, true
	case "link", "hardlink":
		return organizer.Hardlink, true
	case "softlink", "symlink":
		return organizer.Symlink, true
	default:
		return "", false
	}
}

func isTempDownloadFile(name string) bool {
	return isTempDownloadFileWithExts(name, nil)
}

func isTempDownloadFileWithExts(name string, configured []string) bool {
	lower := strings.ToLower(name)
	suffixes := configured
	if len(suffixes) == 0 {
		suffixes = []string{".!qb", ".part", ".mp", ".tmp", ".crdownload", ".downloading"}
	}
	for _, raw := range suffixes {
		suffix := strings.ToLower(strings.TrimSpace(raw))
		if suffix == "" {
			continue
		}
		if !strings.HasPrefix(suffix, ".") {
			suffix = "." + suffix
		}
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}
