package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

const (
	// DefaultTorrentTag matches MoviePilot V2 settings.TORRENT_TAG.
	DefaultTorrentTag = "MOVIEPILOT"
	// TransferredTorrentTag matches MoviePilot V2 qBittorrent transferred marker tag.
	TransferredTorrentTag = "已整理"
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

// DownloadTransferClient defines the downloader operations required by
// V2-parity download-completed transfer and deletion linkage workflows.
type DownloadTransferClient interface {
	ListCompletedForTransfer(ctx context.Context, requiredTag string) ([]DownloadTransferTorrent, error)
	GetTorrent(ctx context.Context, hash string, requiredTag string) (DownloadTransferTorrent, bool, error)
	ListTorrentFiles(ctx context.Context, hash string) ([]DownloadTransferTorrentFile, error)
	AddTorrentTag(ctx context.Context, hash string, tag string) error
	RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error
	AddTorrent(ctx context.Context, req QBittorrentAddRequest) error
}

// QBittorrentAddRequest describes one torrent push to qBittorrent /api/v2/torrents/add.
type QBittorrentAddRequest struct {
	URLs         string
	TorrentBytes []byte
	TorrentName  string
	SavePath     string
	Tags         string
	Category     string
	Paused       bool
}

// QBittorrentTransferClient talks directly to qBittorrent WebAPI v2 for
// background transfer polling, tagging, torrent adding, and deletion linkage.
type QBittorrentTransferClient struct {
	baseURL  string
	username string
	password string
	name     string
	client   *http.Client

	mu       sync.Mutex
	loggedIn bool
}

// NewQBittorrentTransferClient builds a qBittorrent WebAPI v2 client.
func NewQBittorrentTransferClient(baseURL, username, password, name string, timeout time.Duration) (*QBittorrentTransferClient, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, errors.New("qBittorrent URL 不能为空")
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if strings.TrimSpace(name) == "" {
		name = "qBittorrent"
	}
	jar, _ := cookiejar.New(nil)
	return &QBittorrentTransferClient{
		baseURL:  trimmed,
		username: username,
		password: password,
		name:     strings.TrimSpace(name),
		client:   &http.Client{Timeout: timeout, Jar: jar},
	}, nil
}

func (c *QBittorrentTransferClient) ensureLogin(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return nil
	}
	form := url.Values{}
	form.Set("username", c.username)
	form.Set("password", c.password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("qBittorrent login failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	c.loggedIn = true
	return nil
}

type qbRawTorrent struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	SavePath    string  `json:"save_path"`
	ContentPath string  `json:"content_path"`
	Tags        string  `json:"tags"`
	State       string  `json:"state"`
	Progress    float64 `json:"progress"`
}

func (c *QBittorrentTransferClient) queryTorrents(ctx context.Context, params url.Values) ([]DownloadTransferTorrent, error) {
	if err := c.ensureLogin(ctx); err != nil {
		return nil, err
	}
	endpoint := c.baseURL + "/api/v2/torrents/info"
	if encoded := params.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("qBittorrent torrents/info failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var raw []qbRawTorrent
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]DownloadTransferTorrent, 0, len(raw))
	for _, t := range raw {
		out = append(out, DownloadTransferTorrent{
			Hash:        strings.ToLower(strings.TrimSpace(t.Hash)),
			Name:        t.Name,
			SavePath:    t.SavePath,
			ContentPath: t.ContentPath,
			Tags:        t.Tags,
			State:       t.State,
			Progress:    t.Progress * 100,
			Downloader:  c.name,
		})
	}
	return out, nil
}

func hasTorrentTag(tagsCSV, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, part := range strings.Split(tagsCSV, ",") {
		if strings.TrimSpace(part) == target {
			return true
		}
	}
	return false
}

// ListCompletedForTransfer mirrors V2 QbittorrentModule.list_torrents(status=TorrentStatus.TRANSFER).
func (c *QBittorrentTransferClient) ListCompletedForTransfer(ctx context.Context, requiredTag string) ([]DownloadTransferTorrent, error) {
	params := url.Values{}
	params.Set("filter", "completed")
	if tag := strings.TrimSpace(requiredTag); tag != "" {
		params.Set("tag", tag)
	}
	torrents, err := c.queryTorrents(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]DownloadTransferTorrent, 0, len(torrents))
	for _, t := range torrents {
		if hasTorrentTag(t.Tags, TransferredTorrentTag) {
			continue
		}
		if requiredTag != "" && !hasTorrentTag(t.Tags, requiredTag) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// GetTorrent mirrors V2 QbittorrentModule.list_torrents(hashs=[hash]).
func (c *QBittorrentTransferClient) GetTorrent(ctx context.Context, hash string, requiredTag string) (DownloadTransferTorrent, bool, error) {
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return DownloadTransferTorrent{}, false, nil
	}
	params := url.Values{}
	params.Set("hashes", h)
	if tag := strings.TrimSpace(requiredTag); tag != "" {
		params.Set("tag", tag)
	}
	torrents, err := c.queryTorrents(ctx, params)
	if err != nil {
		return DownloadTransferTorrent{}, false, err
	}
	for _, t := range torrents {
		if strings.EqualFold(t.Hash, h) {
			if requiredTag != "" && !hasTorrentTag(t.Tags, requiredTag) {
				continue
			}
			return t, true, nil
		}
	}
	return DownloadTransferTorrent{}, false, nil
}

// ListTorrentFiles queries GET /api/v2/torrents/files?hash=<hash>.
func (c *QBittorrentTransferClient) ListTorrentFiles(ctx context.Context, hash string) ([]DownloadTransferTorrentFile, error) {
	if err := c.ensureLogin(ctx); err != nil {
		return nil, err
	}
	endpoint := c.baseURL + "/api/v2/torrents/files?hash=" + url.QueryEscape(strings.ToLower(strings.TrimSpace(hash)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("qBittorrent torrents/files failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var files []DownloadTransferTorrentFile
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&files); err != nil {
		return nil, err
	}
	return files, nil
}

// AddTorrentTag posts POST /api/v2/torrents/addTags.
func (c *QBittorrentTransferClient) AddTorrentTag(ctx context.Context, hash string, tag string) error {
	if err := c.ensureLogin(ctx); err != nil {
		return err
	}
	form := url.Values{}
	form.Set("hashes", strings.ToLower(strings.TrimSpace(hash)))
	form.Set("tags", strings.TrimSpace(tag))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/torrents/addTags", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("qBittorrent torrents/addTags failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// RemoveTorrent posts POST /api/v2/torrents/delete with explicit deleteFiles boolean.
func (c *QBittorrentTransferClient) RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error {
	if err := c.ensureLogin(ctx); err != nil {
		return err
	}
	form := url.Values{}
	form.Set("hashes", strings.ToLower(strings.TrimSpace(hash)))
	if deleteFiles {
		form.Set("deleteFiles", "true")
	} else {
		form.Set("deleteFiles", "false")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/torrents/delete", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("qBittorrent torrents/delete failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// AddTorrent pushes a magnet/URL or raw .torrent payload to POST /api/v2/torrents/add.
func (c *QBittorrentTransferClient) AddTorrent(ctx context.Context, addReq QBittorrentAddRequest) error {
	if err := c.ensureLogin(ctx); err != nil {
		return err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if strings.TrimSpace(addReq.URLs) != "" {
		_ = mw.WriteField("urls", strings.TrimSpace(addReq.URLs))
	}
	if len(addReq.TorrentBytes) > 0 {
		fname := strings.TrimSpace(addReq.TorrentName)
		if fname == "" {
			fname = "download.torrent"
		}
		part, err := mw.CreateFormFile("torrents", fname)
		if err != nil {
			return err
		}
		if _, err := part.Write(addReq.TorrentBytes); err != nil {
			return err
		}
	}
	if strings.TrimSpace(addReq.SavePath) != "" {
		_ = mw.WriteField("savepath", strings.TrimSpace(addReq.SavePath))
	}
	if strings.TrimSpace(addReq.Tags) != "" {
		_ = mw.WriteField("tags", strings.TrimSpace(addReq.Tags))
	}
	if strings.TrimSpace(addReq.Category) != "" {
		_ = mw.WriteField("category", strings.TrimSpace(addReq.Category))
	}
	if addReq.Paused {
		_ = mw.WriteField("paused", "true")
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/torrents/add", &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("qBittorrent torrents/add failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// DownloadHistoryLookup provides media metadata seeded from DownloadHistory.
type DownloadHistoryLookup struct {
	DownloadHash string
	Type         string
	Title        string
	Year         string
	TMDBID       int
	IMDBID       string
	Category     string
	Seasons      string
	Episodes     string
}

// TransferHistoryRecord represents a persisted transfer history entry.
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

// DownloadTransferMediaResolver resolves canonical media metadata when no DownloadHistory exists.
type DownloadTransferMediaResolver func(ctx context.Context, parsed media.ParseResult, srcPath string) (DownloadHistoryLookup, bool)

// DownloadTransferStore abstracts directory rules, history lookup, and transfer history persistence.
type DownloadTransferStore interface {
	ListDirectories(ctx context.Context) ([]downloadconfig.Directory, error)
	GetDownloadHistoryByHash(ctx context.Context, hash string) (DownloadHistoryLookup, bool, error)
	HasSuccessfulTransfer(ctx context.Context, srcPath string) (bool, error)
	RecordTransferHistory(ctx context.Context, rec TransferHistoryRecord) error
	TransferExcludeWords(ctx context.Context) ([]string, error)
}

// DownloadTransferReport summarizes one Process() pass.
type DownloadTransferReport struct {
	TransferredHashes []string `json:"transferred_hashes"`
	SkippedHashes     []string `json:"skipped_hashes"`
	TaggedHashes      []string `json:"tagged_hashes"`
	DeletedHashes     []string `json:"deleted_hashes"`
	RecordsWritten    int      `json:"records_written"`
}

// DownloadTransferWorker mirrors V2 TransferChain.process for completed downloader tasks.
type DownloadTransferWorker struct {
	client        DownloadTransferClient
	store         DownloadTransferStore
	torrentTag    string
	templates     organization.NamingTemplates
	mediaResolver DownloadTransferMediaResolver
	eventBus      *events.Bus
	mu            sync.Mutex
}

// NewDownloadTransferWorker creates a V2-parity download-completed transfer worker.
func NewDownloadTransferWorker(
	client DownloadTransferClient,
	store DownloadTransferStore,
	torrentTag string,
	templates organization.NamingTemplates,
) (*DownloadTransferWorker, error) {
	if client == nil || store == nil {
		return nil, errors.New("下载整理执行器依赖不完整")
	}
	tag := strings.TrimSpace(torrentTag)
	if tag == "" {
		tag = DefaultTorrentTag
	}
	return &DownloadTransferWorker{
		client:     client,
		store:      store,
		torrentTag: tag,
		templates:  templates,
	}, nil
}

// SetMediaResolver injects an optional metadata recognizer fallback.
func (w *DownloadTransferWorker) SetMediaResolver(resolver DownloadTransferMediaResolver) {
	if w != nil {
		w.mediaResolver = resolver
	}
}

// SetEventBus injects an optional domain event bus.
func (w *DownloadTransferWorker) SetEventBus(bus *events.Bus) {
	if w != nil {
		w.eventBus = bus
	}
}

// Process executes one download-completed transfer cycle matching V2 TransferChain.process.
func (w *DownloadTransferWorker) Process(ctx context.Context) (DownloadTransferReport, error) {
	var report DownloadTransferReport
	if ctx == nil {
		ctx = context.Background()
	}
	if w == nil || w.client == nil || w.store == nil {
		return report, errors.New("下载整理执行器未初始化")
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	dirs, err := w.store.ListDirectories(ctx)
	if err != nil {
		return report, err
	}
	downloaderDirs := make([]downloadconfig.Directory, 0, len(dirs))
	for _, d := range dirs {
		if d.MonitorType != nil && strings.EqualFold(strings.TrimSpace(*d.MonitorType), "downloader") {
			if _, ok := d.LocalDownloadPath(); ok {
				downloaderDirs = append(downloaderDirs, d)
			}
		}
	}
	if len(downloaderDirs) == 0 {
		return report, nil
	}

	torrents, err := w.client.ListCompletedForTransfer(ctx, w.torrentTag)
	if err != nil {
		return report, err
	}
	if len(torrents) == 0 {
		return report, nil
	}

	excludeWords, _ := w.store.TransferExcludeWords(ctx)
	seenHashes := make(map[string]struct{}, len(torrents))

	for _, torrent := range torrents {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		h := strings.ToLower(strings.TrimSpace(torrent.Hash))
		if h == "" {
			continue
		}
		if _, dup := seenHashes[h]; dup {
			continue
		}
		seenHashes[h] = struct{}{}

		contentPath := resolveTorrentContentPath(torrent)
		if contentPath == "" {
			report.SkippedHashes = append(report.SkippedHashes, h)
			continue
		}
		info, statErr := os.Stat(contentPath)
		if statErr != nil {
			report.SkippedHashes = append(report.SkippedHashes, h)
			continue
		}

		matchedDir, ok := matchDownloaderDirectory(contentPath, downloaderDirs)
		if !ok {
			report.SkippedHashes = append(report.SkippedHashes, h)
			continue
		}

		dlHist, hasDLHist, _ := w.store.GetDownloadHistoryByHash(ctx, h)
		mediaFiles, err := discoverTransferMediaFiles(contentPath, info, excludeWords)
		if err != nil || len(mediaFiles) == 0 {
			report.SkippedHashes = append(report.SkippedHashes, h)
			continue
		}

		transferMode, modeOK := organization.ParseTransferMode(derefDirStr(matchedDir.TransferType))
		if !modeOK {
			transferMode = organizer.Copy
		}
		overwriteMode := strings.ToLower(strings.TrimSpace(derefDirStr(matchedDir.OverwriteMode)))
		if overwriteMode == "" {
			overwriteMode = "never"
		}
		renaming := true
		if matchedDir.Renaming != nil {
			renaming = *matchedDir.Renaming
		}

		libRoot := filepath.Clean(filepath.FromSlash(strings.TrimSpace(derefDirStr(matchedDir.LibraryPath))))
		dlRoot := filepath.Clean(filepath.FromSlash(strings.TrimSpace(derefDirStr(matchedDir.DownloadPath))))

		transferredCount := 0
		skippedAlreadyCount := 0
		failedCount := 0
		historyExists := false

		for _, srcFile := range mediaFiles {
			srcPosix := filepath.ToSlash(filepath.Clean(srcFile))
			alreadyDone, checkErr := w.store.HasSuccessfulTransfer(ctx, srcPosix)
			if checkErr == nil && alreadyDone {
				skippedAlreadyCount++
				historyExists = true
				continue
			}

			parsed := media.ParsePath(srcFile, media.Options{})
			meta := dlHist
			if !hasDLHist && w.mediaResolver != nil {
				if resolved, ok := w.mediaResolver(ctx, parsed, srcFile); ok {
					meta = resolved
				}
			}

			mediaType := normalizeTransferMediaType(meta.Type, parsed.Type)
			title := strings.TrimSpace(meta.Title)
			if title == "" {
				title = strings.TrimSpace(parsed.Name())
			}
			if title == "" {
				title = strings.TrimSuffix(filepath.Base(srcFile), filepath.Ext(srcFile))
			}
			year := strings.TrimSpace(meta.Year)
			if year == "" {
				year = strings.TrimSpace(parsed.Year)
			}
			category := strings.TrimSpace(meta.Category)

			targetBase := buildTransferLibraryDir(libRoot, matchedDir, mediaType, category)
			var targetFile string
			if renaming {
				relTarget, renderErr := organization.RenderRelativeTarget(organization.NamingInput{
					SourcePath: srcFile,
					MediaType:  mediaType,
					Title:      title,
					Year:       year,
					Category:   category,
					TMDBID:     intToStringIfPositive(meta.TMDBID),
					IMDBID:     meta.IMDBID,
				}, w.templates)
				if renderErr != nil {
					relTarget = filepath.Base(srcFile)
				}
				targetFile = filepath.Join(targetBase, filepath.FromSlash(relTarget))
			} else {
				targetFile = filepath.Join(targetBase, filepath.Base(srcFile))
			}

			res, transferErr := organization.ExecuteLocalTransfer(ctx, organization.TransferRequest{
				EntryPoint:    "download_complete",
				SourcePath:    srcFile,
				SourceRoot:    dlRoot,
				TargetPath:    targetFile,
				TargetRoot:    libRoot,
				Mode:          transferMode,
				OverwriteMode: overwriteMode,
				Templates:     w.templates,
				MediaType:     mediaType,
				Category:      category,
				EmitEvent:     organization.EventBusEmitter(w.eventBus),
			})

			seasonsStr, episodesStr := formatParsedSeasonEpisodeStrings(parsed, mediaType)
			rec := TransferHistoryRecord{
				Src:          srcPosix,
				Dest:         filepath.ToSlash(filepath.Clean(targetFile)),
				Mode:         string(transferMode),
				Type:         mediaType,
				Title:        title,
				Year:         year,
				Seasons:      seasonsStr,
				Episodes:     episodesStr,
				TMDBID:       meta.TMDBID,
				DownloadHash: h,
				Status:       transferErr == nil,
			}
			if transferErr != nil {
				rec.ErrMsg = transferErr.Error()
				failedCount++
			} else {
				rec.Files = []string{filepath.ToSlash(filepath.Clean(res.TargetPath))}
				transferredCount++
			}
			_ = w.store.RecordTransferHistory(ctx, rec)
			report.RecordsWritten++
			historyExists = true
		}

		if transferredCount > 0 {
			report.TransferredHashes = append(report.TransferredHashes, h)
		} else {
			report.SkippedHashes = append(report.SkippedHashes, h)
		}

		// Mirror V2 __mark_torrent_completed_if_done + skipped-already-transferred tag backfill:
		// Tag the torrent with "已整理" when history exists (transferred, failed-recorded, or already-transferred)
		// AND the torrent is confirmed 100% completed in the downloader.
		if historyExists && (transferredCount > 0 || skippedAlreadyCount > 0 || failedCount > 0) {
			if fresh, found, qErr := w.client.GetTorrent(ctx, h, w.torrentTag); qErr == nil && found && fresh.Progress >= 100 {
				if tagErr := w.client.AddTorrentTag(ctx, h, TransferredTorrentTag); tagErr == nil {
					report.TaggedHashes = append(report.TaggedHashes, h)
				}
			}
		}

		// Mirror V2 TransferChain move-mode cleanup (app/chain/transfer.py:1341-1373):
		// In move mode, if all tasks succeeded (none failed) and _can_delete_torrent confirms
		// no non-excluded media/subtitle/audio files remain on disk, delete the torrent.
		if transferMode == organizer.Move && failedCount == 0 && transferredCount > 0 {
			if CanDeleteMovedTorrent(ctx, w.client, h, w.torrentTag, excludeWords) {
				if delErr := w.client.RemoveTorrent(ctx, h, true); delErr == nil {
					report.DeletedHashes = append(report.DeletedHashes, h)
				}
			}
		}
	}

	sort.Strings(report.TransferredHashes)
	sort.Strings(report.SkippedHashes)
	sort.Strings(report.TaggedHashes)
	sort.Strings(report.DeletedHashes)
	return report, nil
}

// CanDeleteMovedTorrent mirrors V2 TransferChain._can_delete_torrent
// (app/chain/transfer.py:4063-4110). It returns true ONLY when the torrent is
// 100% completed and NO remaining non-excluded media/subtitle/audio files of
// the torrent exist on disk.
func CanDeleteMovedTorrent(
	ctx context.Context,
	client DownloadTransferClient,
	hash string,
	requiredTag string,
	excludeWords []string,
) bool {
	if client == nil || strings.TrimSpace(hash) == "" {
		return false
	}
	torrent, found, err := client.GetTorrent(ctx, hash, requiredTag)
	if err != nil || !found || torrent.Progress < 100 {
		return false
	}
	files, err := client.ListTorrentFiles(ctx, hash)
	if err != nil || len(files) == 0 {
		return false
	}
	contentPath := resolveTorrentContentPath(torrent)
	if contentPath == "" {
		return false
	}
	saveBase := filepath.Dir(contentPath)
	for _, f := range files {
		relName := strings.TrimSpace(f.Name)
		if relName == "" {
			continue
		}
		candidate := filepath.Join(saveBase, filepath.FromSlash(relName))
		if !isAllowedTransferExt(candidate) {
			continue
		}
		if len(excludeWords) > 0 && media.MatchTransferExclude(filepath.ToSlash(candidate), excludeWords) {
			continue
		}
		if _, statErr := os.Stat(candidate); statErr == nil {
			// A non-excluded sibling media file still exists on disk: preserve the torrent!
			return false
		}
	}
	return true
}

func isAllowedTransferExt(p string) bool {
	if organization.IsVideoFilename(p) {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(p, `\`, "/")))
	return organization.IsSubExt(ext) || organization.IsAudioExt(ext)
}

func resolveTorrentContentPath(t DownloadTransferTorrent) string {
	if p := strings.TrimSpace(t.ContentPath); p != "" {
		return filepath.Clean(filepath.FromSlash(p))
	}
	sp := strings.TrimSpace(t.SavePath)
	nm := strings.TrimSpace(t.Name)
	if sp == "" || nm == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(filepath.FromSlash(sp), filepath.FromSlash(nm)))
}

func matchDownloaderDirectory(contentPath string, dirs []downloadconfig.Directory) (downloadconfig.Directory, bool) {
	cleanContent := filepath.Clean(contentPath)
	var best downloadconfig.Directory
	bestLen := -1
	for _, d := range dirs {
		dlPath := filepath.Clean(filepath.FromSlash(strings.TrimSpace(derefDirStr(d.DownloadPath))))
		if dlPath == "" || dlPath == "." {
			continue
		}
		if isLocalSubPath(dlPath, cleanContent) {
			if len(dlPath) > bestLen {
				best = d
				bestLen = len(dlPath)
			}
		}
	}
	return best, bestLen >= 0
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

func discoverTransferMediaFiles(contentPath string, info os.FileInfo, excludeWords []string) ([]string, error) {
	if !info.IsDir() {
		if !organization.IsVideoFilename(contentPath) {
			return nil, nil
		}
		if len(excludeWords) > 0 && media.MatchTransferExclude(filepath.ToSlash(contentPath), excludeWords) {
			return nil, nil
		}
		return []string{filepath.Clean(contentPath)}, nil
	}
	if organization.IsBluRayDir(contentPath) {
		return []string{filepath.Clean(contentPath)}, nil
	}
	var files []string
	err := filepath.WalkDir(contentPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != contentPath && organization.IsBluRayDir(p) {
				files = append(files, filepath.Clean(p))
				return filepath.SkipDir
			}
			return nil
		}
		if !organization.IsVideoFilename(p) {
			return nil
		}
		if len(excludeWords) > 0 && media.MatchTransferExclude(filepath.ToSlash(p), excludeWords) {
			return nil
		}
		files = append(files, filepath.Clean(p))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool {
		return filepath.ToSlash(files[i]) < filepath.ToSlash(files[j])
	})
	return files, nil
}

func normalizeTransferMediaType(explicit string, parsedType media.MediaType) string {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case "tv", "电视剧":
		return "电视剧"
	case "movie", "电影":
		return "电影"
	}
	if parsedType == media.TypeTV {
		return "电视剧"
	}
	return "电影"
}

func buildTransferLibraryDir(libRoot string, dir downloadconfig.Directory, mediaType, category string) string {
	target := libRoot
	needType := dir.LibraryTypeFolder != nil && *dir.LibraryTypeFolder
	needCat := dir.LibraryCategoryFolder != nil && *dir.LibraryCategoryFolder

	dirType := strings.TrimSpace(derefDirStr(dir.MediaType))
	if dirType == "" && needType && mediaType != "" {
		target = filepath.Join(target, mediaType)
	} else if dirType != "" && needType {
		target = filepath.Join(target, dirType)
	}

	dirCat := strings.TrimSpace(derefDirStr(dir.MediaCategory))
	if dirCat == "" && needCat && category != "" {
		target = filepath.Join(target, category)
	} else if dirCat != "" && needCat {
		target = filepath.Join(target, dirCat)
	}
	return target
}

func derefDirStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func formatParsedSeasonEpisodeStrings(parsed media.ParseResult, mediaType string) (string, string) {
	if mediaType != "电视剧" {
		return "", ""
	}
	seasonStr := ""
	if parsed.BeginSeason > 0 {
		seasonStr = fmt.Sprintf("S%02d", parsed.BeginSeason)
	}
	episodeStr := ""
	if parsed.BeginEpisode > 0 {
		if parsed.EndEpisode > parsed.BeginEpisode {
			episodeStr = fmt.Sprintf("E%02d-E%02d", parsed.BeginEpisode, parsed.EndEpisode)
		} else {
			episodeStr = fmt.Sprintf("E%02d", parsed.BeginEpisode)
		}
	}
	return seasonStr, episodeStr
}

func intToStringIfPositive(v int) string {
	if v > 0 {
		return strconv.Itoa(v)
	}
	return ""
}
