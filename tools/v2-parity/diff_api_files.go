package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

const filesDiffAPIToken = "parity-files-api-token-2026"

type filesDiffSeedFile struct {
	Content       string   `json:"content,omitempty"`
	ContentBase64 string   `json:"content_base64,omitempty"`
	MtimeOffset   *float64 `json:"mtime_offset_sec,omitempty"`
}

type filesDiffRequest struct {
	ID         string            `json:"id"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Auth       string            `json:"auth,omitempty"` // "jwt" (default), "api_key", "none"
	Headers    map[string]string `json:"headers,omitempty"`
	BodyJSON   any               `json:"body_json,omitempty"`
	BodyBase64 string            `json:"body_base64,omitempty"`
}

type filesDiffScenario struct {
	ID                  string                       `json:"id"`
	SeedDirs            []string                     `json:"seed_dirs,omitempty"`
	SeedFiles           map[string]filesDiffSeedFile `json:"seed_files,omitempty"`
	SeedOutsideFiles    map[string]string            `json:"seed_outside_files,omitempty"`
	SeedDirectoriesConf []map[string]any             `json:"seed_directories_conf,omitempty"`
	SeedTransferHistory []map[string]any             `json:"seed_transfer_history,omitempty"`
	SeedDownloadHistory []map[string]any             `json:"seed_download_history,omitempty"`
	SeedDownloadFiles   []map[string]any             `json:"seed_download_files,omitempty"`
	SeedEpisodeRules    []map[string]any             `json:"seed_episode_format_rules,omitempty"`
	EnableStubMetadata  bool                         `json:"enable_stub_metadata,omitempty"`
	Requests            []filesDiffRequest           `json:"requests"`
}

type filesDiffProbeInput struct {
	APIToken  string              `json:"api_token"`
	Scenarios []filesDiffScenario `json:"scenarios"`
}

type filesDiffFSSnapshot struct {
	Files           []string          `json:"files"`
	Dirs            []string          `json:"dirs"`
	Contents        map[string]string `json:"contents"`
	Inodes          map[string]string `json:"inodes"`
	OutsideExisting []string          `json:"outside_existing"`
}

type filesDiffDBSnapshot struct {
	TransferHistoryIDs  []int    `json:"transfer_history_ids"`
	DownloadHistoryIDs  []int    `json:"download_history_ids"`
	ActiveDownloadFiles []string `json:"active_download_files"`
}

type filesDiffEvent struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

type filesDiffResponse struct {
	StatusCode  int                 `json:"status_code"`
	ContentType string              `json:"content_type"`
	BodyText    string              `json:"body_text"`
	BodyBase64  string              `json:"body_base64"`
	IsJSON      bool                `json:"is_json"`
	JSON        any                 `json:"json"`
	FS          filesDiffFSSnapshot `json:"fs"`
	DB          filesDiffDBSnapshot `json:"db"`
	Events      []filesDiffEvent    `json:"events"`
}

type filesDiffProbeOutput struct {
	OK            bool                         `json:"ok"`
	Error         string                       `json:"error,omitempty"`
	Traceback     string                       `json:"traceback,omitempty"`
	V2Version     string                       `json:"v2_version,omitempty"`
	PythonVersion string                       `json:"python_version,omitempty"`
	RouterMode    string                       `json:"router_mode,omitempty"`
	Results       map[string]filesDiffResponse `json:"results"`
}

// --- In-memory Go test doubles mirroring V2 seeded SQLite state ---

type filesDiffUserConfigStore struct {
	mu     sync.RWMutex
	values map[string][]byte
}

func newFilesDiffUserConfigStore() *filesDiffUserConfigStore {
	return &filesDiffUserConfigStore{values: make(map[string][]byte)}
}

func (s *filesDiffUserConfigStore) GetSetting(_ context.Context, key string, out any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if out == nil {
		return true, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *filesDiffUserConfigStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.values[key] = raw
	s.mu.Unlock()
	return nil
}

type filesDiffTransferHistoryStore struct {
	mu            sync.Mutex
	entries       []database.TransferHistoryEntry
	downloadFiles map[string]bool // posix fullpath -> active
}

func (r *filesDiffTransferHistoryStore) ListTransferHistoryFiltered(_ context.Context, filter database.TransferHistoryFilter) ([]database.TransferHistoryEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	title := strings.TrimSpace(filter.Title)
	hasWildcard := strings.ContainsAny(title, "*?")

	out := make([]database.TransferHistoryEntry, 0, len(r.entries))
	for _, entry := range r.entries {
		if filter.Status != nil {
			wantSuccess := *filter.Status
			if wantSuccess == entry.Failed {
				continue
			}
		}
		if title != "" {
			if hasWildcard {
				if !filesDiffGlobMatchCI(title, entry.TitleYear) &&
					!filesDiffGlobMatchCI(title, entry.SourcePath) &&
					!filesDiffGlobMatchCI(title, entry.TargetPath) {
					continue
				}
			} else {
				needle := strings.ToLower(title)
				if !strings.Contains(strings.ToLower(entry.TitleYear), needle) &&
					!strings.Contains(strings.ToLower(entry.SourcePath), needle) &&
					!strings.Contains(strings.ToLower(entry.TargetPath), needle) {
					continue
				}
			}
		}
		out = append(out, entry)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].FileID > out[j].FileID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if filter.Offset >= len(out) {
		return []database.TransferHistoryEntry{}, nil
	}
	out = out[filter.Offset:]
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (r *filesDiffTransferHistoryStore) CountTransferHistoryFiltered(ctx context.Context, filter database.TransferHistoryFilter) (int, error) {
	cp := filter
	cp.Limit = 0
	cp.Offset = 0
	list, err := r.ListTransferHistoryFiltered(ctx, cp)
	return len(list), err
}

func (r *filesDiffTransferHistoryStore) DeleteFailedTransferHistory(_ context.Context, fileID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, entry := range r.entries {
		if entry.FileID == fileID {
			r.entries = append(r.entries[:i], r.entries[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (r *filesDiffTransferHistoryStore) DeleteDownloadFileByPath(_ context.Context, fullPath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	norm := strings.ReplaceAll(strings.TrimSpace(fullPath), `\`, "/")
	if _, ok := r.downloadFiles[norm]; ok {
		r.downloadFiles[norm] = false
	}
	return nil
}

func (r *filesDiffTransferHistoryStore) activeDownloadFiles(rootPosix string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0)
	for p, active := range r.downloadFiles {
		if active {
			out = append(out, filesDiffNormalizeString(p, rootPosix))
		}
	}
	sort.Strings(out)
	return out
}

func (r *filesDiffTransferHistoryStore) visibleTransferIDs(cfgStore *filesDiffUserConfigStore) []int {
	r.mu.Lock()
	entries := append([]database.TransferHistoryEntry(nil), r.entries...)
	r.mu.Unlock()

	var hidden struct {
		ClearedBefore time.Time    `json:"cleared_before"`
		HiddenIDs     map[int]bool `json:"hidden_ids"`
	}
	if cfgStore != nil {
		_, _ = cfgStore.GetSetting(context.Background(), "TransferHistoryHidden", &hidden)
	}
	ids := make([]int, 0, len(entries))
	for _, e := range entries {
		if !hidden.ClearedBefore.IsZero() && !e.CreatedAt.IsZero() && !e.CreatedAt.After(hidden.ClearedBefore) {
			continue
		}
		if hidden.HiddenIDs != nil && hidden.HiddenIDs[int(e.FileID)] {
			continue
		}
		ids = append(ids, int(e.FileID))
	}
	sort.Ints(ids)
	return ids
}

type filesDiffDownloadSource struct {
	tasks []httpapi.NamedDownloadTask
}

func (s *filesDiffDownloadSource) ListDownloading(context.Context, string) ([]httpapi.NamedDownloadTask, error) {
	return nil, nil
}

func (s *filesDiffDownloadSource) ListDownloadHistory(context.Context, string) ([]httpapi.NamedDownloadTask, error) {
	return append([]httpapi.NamedDownloadTask(nil), s.tasks...), nil
}

type filesDiffStubMetadataProvider struct{}

func (filesDiffStubMetadataProvider) Name() string { return "themoviedb" }

func (filesDiffStubMetadataProvider) Search(_ context.Context, keyword string) ([]metadata.Media, error) {
	key := strings.ToLower(strings.TrimSpace(keyword))
	if strings.Contains(key, "dune") {
		return []metadata.Media{{
			Source: "themoviedb", ID: "movie:438631", Type: "movie", Title: "Dune", Year: 2021,
		}}, nil
	}
	if strings.Contains(key, "breaking") {
		return []metadata.Media{{
			Source: "themoviedb", ID: "tv:1396", Type: "tv", Title: "Breaking Bad", Year: 2008,
		}}, nil
	}
	return nil, nil
}

func (filesDiffStubMetadataProvider) Detail(_ context.Context, id string) (metadata.Media, error) {
	switch strings.TrimSpace(id) {
	case "movie:438631", "438631":
		return metadata.Media{
			Source: "themoviedb", ID: "movie:438631", Type: "movie", Title: "Dune", Year: 2021,
		}, nil
	case "tv:1396", "1396":
		return metadata.Media{
			Source: "themoviedb", ID: "tv:1396", Type: "tv", Title: "Breaking Bad", Year: 2008,
		}, nil
	default:
		return metadata.Media{}, os.ErrNotExist
	}
}

func filesDiffGlobMatchCI(pattern, text string) bool {
	p := strings.ToLower(pattern)
	s := strings.ToLower(text)
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(p) && p[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func filesDiffSubstituteValue(v any, rootPosix, storageRoot string) any {
	switch typed := v.(type) {
	case string:
		out := strings.ReplaceAll(typed, "{{ROOT}}", rootPosix)
		out = strings.ReplaceAll(out, "{{STORAGE_ROOT}}", storageRoot)
		return out
	case []any:
		cp := make([]any, len(typed))
		for i, item := range typed {
			cp[i] = filesDiffSubstituteValue(item, rootPosix, storageRoot)
		}
		return cp
	case []map[string]any:
		cp := make([]map[string]any, len(typed))
		for i, item := range typed {
			m := make(map[string]any, len(item))
			for k, val := range item {
				m[k] = filesDiffSubstituteValue(val, rootPosix, storageRoot)
			}
			cp[i] = m
		}
		return cp
	case map[string]any:
		cp := make(map[string]any, len(typed))
		for k, val := range typed {
			cp[k] = filesDiffSubstituteValue(val, rootPosix, storageRoot)
		}
		return cp
	default:
		return v
	}
}

func filesDiffNormalizeString(s, rootPosix string) string {
	norm := strings.ReplaceAll(s, `\`, "/")
	if rootPosix != "" {
		norm = strings.ReplaceAll(norm, rootPosix, "{{ROOT}}")
	}
	return norm
}

func filesDiffNormalizeValue(v any, rootPosix string) any {
	switch typed := v.(type) {
	case string:
		return filesDiffNormalizeString(typed, rootPosix)
	case []any:
		cp := make([]any, len(typed))
		for i, item := range typed {
			cp[i] = filesDiffNormalizeValue(item, rootPosix)
		}
		return cp
	case map[string]any:
		cp := make(map[string]any, len(typed))
		for k, val := range typed {
			cp[k] = filesDiffNormalizeValue(val, rootPosix)
		}
		return cp
	default:
		return v
	}
}

func filesDiffSnapshotFS(root string, parentDir string, outsideNames []string) filesDiffFSSnapshot {
	snap := filesDiffFSSnapshot{
		Files:           []string{},
		Dirs:            []string{},
		Contents:        map[string]string{},
		Inodes:          map[string]string{},
		OutsideExisting: []string{},
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return nil
		}
		relPosix := filepath.ToSlash(rel)
		if d.IsDir() {
			snap.Dirs = append(snap.Dirs, relPosix)
			return nil
		}
		snap.Files = append(snap.Files, relPosix)
		if info, iErr := d.Info(); iErr == nil {
			if info.Size() <= 65536 {
				if raw, readErr := os.ReadFile(p); readErr == nil {
					sum := sha256.Sum256(raw)
					snap.Contents[relPosix] = hex.EncodeToString(sum[:])
				}
			}
		}
		return nil
	})
	sort.Strings(snap.Files)
	sort.Strings(snap.Dirs)

	// Group hardlinked files using os.SameFile for cross-platform Windows/Linux equality.
	groupID := 0
	assigned := make(map[string]string, len(snap.Files))
	infos := make(map[string]os.FileInfo, len(snap.Files))
	for _, f := range snap.Files {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(f))); err == nil {
			infos[f] = info
		}
	}
	for i, f1 := range snap.Files {
		if _, ok := assigned[f1]; ok {
			continue
		}
		info1, ok1 := infos[f1]
		if !ok1 {
			continue
		}
		groupID++
		gid := fmt.Sprintf("g%d", groupID)
		assigned[f1] = gid
		for j := i + 1; j < len(snap.Files); j++ {
			f2 := snap.Files[j]
			if _, ok := assigned[f2]; ok {
				continue
			}
			if info2, ok2 := infos[f2]; ok2 && os.SameFile(info1, info2) {
				assigned[f2] = gid
			}
		}
	}
	snap.Inodes = assigned

	sort.Strings(outsideNames)
	for _, name := range outsideNames {
		if _, err := os.Stat(filepath.Join(parentDir, filepath.FromSlash(name))); err == nil {
			snap.OutsideExisting = append(snap.OutsideExisting, name)
		}
	}
	return snap
}

func filesDiffParseTime(raw string) time.Time {
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		time.RFC3339,
	} {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return t
		}
	}
	return time.Now().UTC()
}

func runPythonFilesProbe(repoRoot, v2Root, pythonPath string, input filesDiffProbeInput) (filesDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_files.py")
	if _, err := os.Stat(probeScript); err != nil {
		return filesDiffProbeOutput{}, "", fmt.Errorf("probe_api_files.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return filesDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return filesDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal files probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp filesDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return filesDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_files output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()),
			)
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resp, resolvedPy, fmt.Errorf("probe_api_files.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func runGoFilesDifferential(input filesDiffProbeInput) (filesDiffProbeOutput, error) {
	authSvc := auth.NewService(nil, "files-diff-jwt-secret-key-2026", "files-diff-resource-secret-key", time.Hour)
	jwtToken, err := authSvc.AccessToken(auth.User{
		ID:        1,
		Username:  "admin",
		SuperUser: true,
	})
	if err != nil {
		return filesDiffProbeOutput{}, fmt.Errorf("create Go admin JWT: %w", err)
	}

	results := make(map[string]filesDiffResponse)
	for _, scenario := range input.Scenarios {
		parentDir, mkErr := os.MkdirTemp("", "mp-go-files-case-*")
		if mkErr != nil {
			return filesDiffProbeOutput{}, fmt.Errorf("create temp scenario dir: %w", mkErr)
		}
		fsRoot := filepath.Join(parentDir, "root")
		if mkErr := os.MkdirAll(fsRoot, 0o755); mkErr != nil {
			_ = os.RemoveAll(parentDir)
			return filesDiffProbeOutput{}, mkErr
		}
		rootPosix := filepath.ToSlash(fsRoot)

		// Seed outside files
		outsideNames := make([]string, 0, len(scenario.SeedOutsideFiles))
		for rel, content := range scenario.SeedOutsideFiles {
			p := filepath.Join(parentDir, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte(content), 0o644)
			outsideNames = append(outsideNames, rel)
		}

		// Seed dirs
		now := time.Now()
		for idx, relDir := range scenario.SeedDirs {
			d := filepath.Join(fsRoot, filepath.FromSlash(relDir))
			_ = os.MkdirAll(d, 0o755)
			ts := now.Add(-time.Duration(1000+idx*30) * time.Second)
			_ = os.Chtimes(d, ts, ts)
		}

		// Seed files
		for relFile, spec := range scenario.SeedFiles {
			full := filepath.Join(fsRoot, filepath.FromSlash(relFile))
			_ = os.MkdirAll(filepath.Dir(full), 0o755)
			var content []byte
			if spec.ContentBase64 != "" {
				content, _ = base64.StdEncoding.DecodeString(spec.ContentBase64)
			} else {
				content = []byte(spec.Content)
			}
			_ = os.WriteFile(full, content, 0o644)
			if spec.MtimeOffset != nil {
				ts := now.Add(time.Duration(*spec.MtimeOffset * float64(time.Second)))
				_ = os.Chtimes(full, ts, ts)
			}
		}

		// Re-apply deterministic directory mtimes after creating child files
		for idx, relDir := range scenario.SeedDirs {
			d := filepath.Join(fsRoot, filepath.FromSlash(relDir))
			ts := now.Add(-time.Duration(1000+idx*30) * time.Second)
			_ = os.Chtimes(d, ts, ts)
		}

		// Seed Go stores
		cfgStore := newFilesDiffUserConfigStore()
		if len(scenario.SeedDirectoriesConf) > 0 {
			dirsSub := filesDiffSubstituteValue(scenario.SeedDirectoriesConf, rootPosix, "")
			_ = cfgStore.SetSetting(context.Background(), "Directories", dirsSub, false)
		}

		thStore := &filesDiffTransferHistoryStore{
			downloadFiles: make(map[string]bool),
		}
		for _, rawRow := range scenario.SeedTransferHistory {
			row := filesDiffSubstituteValue(rawRow, rootPosix, "").(map[string]any)
			id := int64(filesDiffAsInt(row["id"]))
			titleStr := filesDiffAsString(row["title"])
			yearStr := filesDiffAsString(row["year"])
			titleYear := titleStr
			if titleStr != "" && yearStr != "" {
				titleYear = titleStr + " (" + yearStr + ")"
			}
			statusBool := true
			if b, ok := row["status"].(bool); ok {
				statusBool = b
			}
			entry := database.TransferHistoryEntry{
				FileID:       id,
				BatchID:      uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("seed-%d", id))),
				GroupKey:     fmt.Sprintf("seed:%d", id),
				Username:     "admin",
				TitleYear:    titleYear,
				MediaType:    filesDiffAsString(row["type"]),
				Category:     filesDiffAsString(row["category"]),
				MediaSource:  filesDiffAsString(row["media_source"]),
				MediaID:      filesDiffAsString(row["media_id"]),
				SourcePath:   filesDiffAsString(row["src"]),
				TargetPath:   filesDiffAsString(row["dest"]),
				Mode:         filesDiffAsString(row["mode"]),
				DownloadHash: filesDiffAsString(row["download_hash"]),
				Failed:       !statusBool,
				ErrMsg:       filesDiffAsString(row["errmsg"]),
				CreatedAt:    filesDiffParseTime(filesDiffAsString(row["date"])),
			}
			thStore.entries = append(thStore.entries, entry)
		}

		for _, rawDF := range scenario.SeedDownloadFiles {
			row := filesDiffSubstituteValue(rawDF, rootPosix, "").(map[string]any)
			fp := strings.ReplaceAll(filesDiffAsString(row["fullpath"]), `\`, "/")
			state := 1
			if v, ok := row["state"]; ok {
				state = filesDiffAsInt(v)
			}
			if fp != "" {
				thStore.downloadFiles[fp] = (state == 1)
			}
		}

		var dlTasks []httpapi.NamedDownloadTask
		for _, rawDH := range scenario.SeedDownloadHistory {
			row := filesDiffSubstituteValue(rawDH, rootPosix, "").(map[string]any)
			dlTasks = append(dlTasks, httpapi.NamedDownloadTask{
				Downloader: filesDiffAsString(row["downloader"]),
				Task: downloader.Task{
					Title:       filesDiffAsString(row["torrent_name"]),
					Hash:        filesDiffAsString(row["download_hash"]),
					SavePath:    filesDiffAsString(row["path"]),
					ContentPath: filesDiffAsString(row["path"]),
					CompletedAt: filesDiffParseTime(filesDiffAsString(row["date"])),
				},
			})
		}

		var metaCoord *metadata.Coordinator
		if scenario.EnableStubMetadata {
			var mcErr error
			metaCoord, mcErr = metadata.NewCoordinator(
				[]metadata.Provider{filesDiffStubMetadataProvider{}},
				metadata.Options{RequestTimeout: 5 * time.Second, CacheTTL: time.Minute, MaxResults: 20},
			)
			if mcErr != nil {
				_ = os.RemoveAll(parentDir)
				return filesDiffProbeOutput{}, fmt.Errorf("init stub metadata coordinator: %w", mcErr)
			}
		}

		var (
			eventMu sync.Mutex
			events  []filesDiffEvent
		)
		localProvider := storage.NewLocalProvider(map[string]string{"local": fsRoot})
		router := httpapi.NewRouter(httpapi.Dependencies{
			Auth:            authSvc,
			Users:           apiDiffUserLookup{},
			Storage:         localProvider,
			TransferHistory: thStore,
			DownloadTasks:   &filesDiffDownloadSource{tasks: dlTasks},
			UserConfigs:     cfgStore,
			Metadata:        metaCoord,
			TransferTracker: httpapi.NewTransferTracker(),
			PublishEvent: func(eventType, _ string, payload map[string]any) {
				eventMu.Lock()
				defer eventMu.Unlock()
				normData, _ := filesDiffNormalizeValue(payload, rootPosix).(map[string]any)
				if normData == nil {
					normData = map[string]any{}
				}
				events = append(events, filesDiffEvent{
					Type: eventType,
					Data: normData,
				})
			},
			Config: config.Config{
				APIToken:          input.APIToken,
				BootstrapUsername: "admin",
				ConfigDir:         parentDir,
				StorageLocalPath:  fsRoot,
				MaxRequestBody:    4 << 20,
				Location:          time.UTC,
			},
		})

		for _, spec := range scenario.Requests {
			reqPath := strings.ReplaceAll(spec.Path, "{{ROOT}}", rootPosix)
			reqPath = strings.ReplaceAll(reqPath, "{{STORAGE_ROOT}}", "")
			reqPath = strings.ReplaceAll(reqPath, "{{API_TOKEN}}", input.APIToken)

			var bodyBytes []byte
			if spec.BodyJSON != nil {
				subBody := filesDiffSubstituteValue(spec.BodyJSON, rootPosix, "")
				bodyBytes, err = json.Marshal(subBody)
				if err != nil {
					_ = os.RemoveAll(parentDir)
					return filesDiffProbeOutput{}, fmt.Errorf("marshal body for %s: %w", spec.ID, err)
				}
			} else if spec.BodyBase64 != "" {
				bodyBytes, err = base64.StdEncoding.DecodeString(spec.BodyBase64)
				if err != nil {
					_ = os.RemoveAll(parentDir)
					return filesDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, err)
				}
			}

			req := httptest.NewRequest(spec.Method, reqPath, bytes.NewReader(bodyBytes))
			for k, v := range spec.Headers {
				req.Header.Set(k, v)
			}
			if spec.BodyJSON != nil && req.Header.Get("Content-Type") == "" {
				req.Header.Set("Content-Type", "application/json")
			}
			authMode := spec.Auth
			if authMode == "" {
				authMode = "jwt"
			}
			if authMode == "jwt" && req.Header.Get("Authorization") == "" {
				req.Header.Set("Authorization", "Bearer "+jwtToken)
			} else if authMode == "api_key" && req.Header.Get("X-API-KEY") == "" {
				req.Header.Set("X-API-KEY", input.APIToken)
			}

			eventMu.Lock()
			events = nil
			eventMu.Unlock()

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			eventMu.Lock()
			capturedEvents := append([]filesDiffEvent(nil), events...)
			eventMu.Unlock()

			rawBytes := rec.Body.Bytes()
			bodyText := string(rawBytes)
			contentType := rec.Header().Get("Content-Type")
			var parsed any
			isJSON := false
			if strings.TrimSpace(bodyText) != "" &&
				(strings.Contains(strings.ToLower(contentType), "json") ||
					strings.HasPrefix(strings.TrimLeft(bodyText, " \t\r\n"), "{") ||
					strings.HasPrefix(strings.TrimLeft(bodyText, " \t\r\n"), "[")) {
				if uErr := json.Unmarshal(rawBytes, &parsed); uErr == nil {
					parsed = filesDiffNormalizeValue(parsed, rootPosix)
					isJSON = true
				}
			}
			bodyB64 := ""
			if len(rawBytes) <= 65536 {
				bodyB64 = base64.StdEncoding.EncodeToString(rawBytes)
			}

			results[spec.ID] = filesDiffResponse{
				StatusCode:  rec.Code,
				ContentType: contentType,
				BodyText:    filesDiffNormalizeString(bodyText, rootPosix),
				BodyBase64:  bodyB64,
				IsJSON:      isJSON,
				JSON:        parsed,
				FS:          filesDiffSnapshotFS(fsRoot, parentDir, outsideNames),
				DB: filesDiffDBSnapshot{
					TransferHistoryIDs:  thStore.visibleTransferIDs(cfgStore),
					ActiveDownloadFiles: thStore.activeDownloadFiles(rootPosix),
				},
				Events: capturedEvents,
			}
		}

		_ = os.RemoveAll(parentDir)
	}

	return filesDiffProbeOutput{OK: true, Results: results}, nil
}

func filesDiffAsString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func filesDiffAsInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	default:
		return 0
	}
}

func filesDiffFloatPtr(v float64) *float64 { return &v }

// --- Scenario Builders (History, Storage, Transfer) ---

func filesDiffHistoryScenarios() []filesDiffScenario {
	makeFileItem := func(rel string) map[string]any {
		base := filepath.Base(rel)
		ext := strings.TrimPrefix(filepath.Ext(base), ".")
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		return map[string]any{
			"storage":   "local",
			"type":      "file",
			"path":      "{{ROOT}}/" + rel,
			"name":      base,
			"basename":  stem,
			"extension": ext,
		}
	}

	return []filesDiffScenario{
		{
			ID: "history_list_search_delete_empty",
			SeedFiles: map[string]filesDiffSeedFile{
				"downloads/m1/Dune.2021.mkv":       {Content: "src-m1"},
				"library/Dune (2021)/Dune.mkv":     {Content: "dst-m1"},
				"downloads/m2/Arrival.2016.mkv":    {Content: "src-m2"},
				"library/Arrival/Arrival.2016.mkv": {Content: "dst-m2"},
				"downloads/m3/Tenet.2020.mkv":      {Content: "src-m3"},
				"library/Tenet/Tenet.2020.mkv":     {Content: "dst-m3"},
				"downloads/m4/Matrix.1999.mkv":     {Content: "src-m4"},
				"library/Matrix/Matrix.1999.mkv":   {Content: "dst-m4"},
				"downloads/m5/Failed.2022.mkv":     {Content: "src-m5"},
			},
			SeedDirectoriesConf: []map[string]any{
				{
					"name":            "default",
					"storage":         "local",
					"download_path":   "{{ROOT}}/downloads",
					"library_storage": "local",
					"library_path":    "{{ROOT}}/library",
					"transfer_type":   "copy",
				},
			},
			SeedTransferHistory: []map[string]any{
				{
					"id": 1, "src": "{{ROOT}}/downloads/m1/Dune.2021.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m1/Dune.2021.mkv"),
					"dest":         "{{ROOT}}/library/Dune (2021)/Dune.mkv", "dest_storage": "local",
					"dest_fileitem": makeFileItem("library/Dune (2021)/Dune.mkv"),
					"mode":          "copy", "type": "电影", "title": "Dune", "year": "2021",
					"download_hash": "hash-m1", "status": true, "date": "2026-01-01 10:00:00",
				},
				{
					"id": 2, "src": "{{ROOT}}/downloads/m2/Arrival.2016.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m2/Arrival.2016.mkv"),
					"dest":         "{{ROOT}}/library/Arrival/Arrival.2016.mkv", "dest_storage": "local",
					"dest_fileitem": makeFileItem("library/Arrival/Arrival.2016.mkv"),
					"mode":          "copy", "type": "电影", "title": "Arrival", "year": "2016",
					"download_hash": "hash-m2", "status": true, "date": "2026-01-02 10:00:00",
				},
				{
					"id": 3, "src": "{{ROOT}}/downloads/m3/Tenet.2020.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m3/Tenet.2020.mkv"),
					"dest":         "{{ROOT}}/library/Tenet/Tenet.2020.mkv", "dest_storage": "local",
					"dest_fileitem": makeFileItem("library/Tenet/Tenet.2020.mkv"),
					"mode":          "copy", "type": "电影", "title": "Tenet", "year": "2020",
					"download_hash": "hash-m3", "status": true, "date": "2026-01-03 10:00:00",
				},
				{
					"id": 4, "src": "{{ROOT}}/downloads/m4/Matrix.1999.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m4/Matrix.1999.mkv"),
					"dest":         "{{ROOT}}/library/Matrix/Matrix.1999.mkv", "dest_storage": "local",
					"dest_fileitem": makeFileItem("library/Matrix/Matrix.1999.mkv"),
					"mode":          "copy", "type": "电影", "title": "Matrix", "year": "1999",
					"download_hash": "hash-m4", "status": true, "date": "2026-01-04 10:00:00",
				},
				{
					"id": 5, "src": "{{ROOT}}/downloads/m5/Failed.2022.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m5/Failed.2022.mkv"),
					"dest":         "", "dest_storage": "local",
					"mode": "copy", "type": "电影", "title": "FailedMovie", "year": "2022",
					"download_hash": "hash-m5", "status": false, "errmsg": "识别失败", "date": "2026-01-05 10:00:00",
				},
				{
					"id": 6, "src": "{{ROOT}}/downloads/m6/AlreadyGone.2023.mkv", "src_storage": "local",
					"src_fileitem": makeFileItem("downloads/m6/AlreadyGone.2023.mkv"),
					"dest":         "{{ROOT}}/library/Gone/AlreadyGone.2023.mkv", "dest_storage": "local",
					"dest_fileitem": makeFileItem("library/Gone/AlreadyGone.2023.mkv"),
					"mode":          "copy", "type": "电影", "title": "AlreadyGone", "year": "2023",
					"download_hash": "hash-m6", "status": true, "date": "2026-01-06 10:00:00",
				},
				{
					"id": 7, "src": "/shallow.mkv", "src_storage": "local",
					"src_fileitem": map[string]any{
						"storage": "local", "type": "file", "path": "/shallow.mkv",
						"name": "shallow.mkv", "basename": "shallow", "extension": "mkv",
					},
					"dest": "", "dest_storage": "local",
					"mode": "copy", "type": "电影", "title": "ShallowGuard", "year": "2023",
					"download_hash": "hash-m7", "status": false, "errmsg": "shallow", "date": "2026-01-07 10:00:00",
				},
			},
			SeedDownloadFiles: []map[string]any{
				{"downloader": "qb", "download_hash": "hash-m1", "fullpath": "{{ROOT}}/downloads/m1/Dune.2021.mkv", "savepath": "{{ROOT}}/downloads/m1", "filepath": "Dune.2021.mkv", "torrentname": "Dune", "state": 1},
				{"downloader": "qb", "download_hash": "hash-m2", "fullpath": "{{ROOT}}/downloads/m2/Arrival.2016.mkv", "savepath": "{{ROOT}}/downloads/m2", "filepath": "Arrival.2016.mkv", "torrentname": "Arrival", "state": 1},
				{"downloader": "qb", "download_hash": "hash-m3", "fullpath": "{{ROOT}}/downloads/m3/Tenet.2020.mkv", "savepath": "{{ROOT}}/downloads/m3", "filepath": "Tenet.2020.mkv", "torrentname": "Tenet", "state": 1},
				{"downloader": "qb", "download_hash": "hash-m4", "fullpath": "{{ROOT}}/downloads/m4/Matrix.1999.mkv", "savepath": "{{ROOT}}/downloads/m4", "filepath": "Matrix.1999.mkv", "torrentname": "Matrix", "state": 1},
				{"downloader": "qb", "download_hash": "hash-m6", "fullpath": "{{ROOT}}/downloads/m6/AlreadyGone.2023.mkv", "savepath": "{{ROOT}}/downloads/m6", "filepath": "AlreadyGone.2023.mkv", "torrentname": "AlreadyGone", "state": 1},
				{"downloader": "qb", "download_hash": "hash-m7", "fullpath": "/shallow.mkv", "savepath": "/", "filepath": "shallow.mkv", "torrentname": "Shallow", "state": 1},
			},
			SeedDownloadHistory: []map[string]any{
				// Seed ID 1 as newest so both V2 (ordered by date desc) and Go archive assign ID 1 to Arrival and ID 2 to Dune.
				{
					"id": 1, "path": "{{ROOT}}/downloads/m2/Arrival.2016.mkv", "type": "电影",
					"title": "Arrival", "year": "2016", "downloader": "qb",
					"download_hash": "hash-m2", "torrent_name": "Arrival.2016.1080p.BluRay",
					"date": "2026-01-02 09:00:00",
				},
				{
					"id": 2, "path": "{{ROOT}}/downloads/m1/Dune.2021.mkv", "type": "电影",
					"title": "Dune", "year": "2021", "downloader": "qb",
					"download_hash": "hash-m1", "torrent_name": "Dune.2021.2160p.WEB-DL",
					"date": "2026-01-01 09:00:00",
				},
			},
			Requests: []filesDiffRequest{
				// GET /history/transfer queries
				{ID: "history:transfer_list_all", Method: http.MethodGet, Path: "/api/v1/history/transfer?page=1&count=30"},
				{ID: "history:transfer_list_page1", Method: http.MethodGet, Path: "/api/v1/history/transfer?page=1&count=2"},
				{ID: "history:transfer_list_page2", Method: http.MethodGet, Path: "/api/v1/history/transfer?page=2&count=2"},
				{ID: "history:transfer_filter_status_true", Method: http.MethodGet, Path: "/api/v1/history/transfer?status=true"},
				{ID: "history:transfer_filter_status_false", Method: http.MethodGet, Path: "/api/v1/history/transfer?status=false"},
				{ID: "history:transfer_filter_title_success_zh", Method: http.MethodGet, Path: "/api/v1/history/transfer?title=%E6%88%90%E5%8A%9F"},
				{ID: "history:transfer_filter_title_failed_zh", Method: http.MethodGet, Path: "/api/v1/history/transfer?title=%E5%A4%B1%E8%B4%A5"},
				{ID: "history:transfer_filter_title_keyword", Method: http.MethodGet, Path: "/api/v1/history/transfer?title=Dune"},
				{ID: "history:transfer_filter_title_wildcard", Method: http.MethodGet, Path: "/api/v1/history/transfer?title=*2021*"},

				// DELETE /history/transfer matrix (all 4 deletesrc/deletedest combos + missing + already-missing + shallow-guard)
				{ID: "history:transfer_delete_missing", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=false&deletedest=false", BodyJSON: map[string]any{"id": 99999}},
				{ID: "history:transfer_delete_false_false", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=false&deletedest=false", BodyJSON: map[string]any{"id": 1}},
				{ID: "history:transfer_delete_src_only", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=true&deletedest=false", BodyJSON: map[string]any{"id": 2}},
				{ID: "history:transfer_delete_dest_only", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=false&deletedest=true", BodyJSON: map[string]any{"id": 3}},
				{ID: "history:transfer_delete_true_true", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=true&deletedest=true", BodyJSON: map[string]any{"id": 4}},
				{ID: "history:transfer_delete_src_already_missing", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=true&deletedest=false", BodyJSON: map[string]any{"id": 6}},
				{ID: "history:transfer_delete_src_shallow_rejected", Method: http.MethodDelete, Path: "/api/v1/history/transfer?deletesrc=true&deletedest=false", BodyJSON: map[string]any{"id": 7}},

				// AI-redo disabled endpoints
				{ID: "history:ai_redo_single_disabled", Method: http.MethodPost, Path: "/api/v1/history/transfer/5/ai-redo"},
				{ID: "history:ai_redo_batch_disabled", Method: http.MethodPost, Path: "/api/v1/history/transfer/ai-redo", BodyJSON: map[string]any{"history_ids": []int{5}}},

				// GET /history/empty/transfer + verify emptied
				{ID: "history:transfer_empty", Method: http.MethodGet, Path: "/api/v1/history/empty/transfer"},
				{ID: "history:transfer_list_after_empty", Method: http.MethodGet, Path: "/api/v1/history/transfer?page=1&count=30"},

				// GET & DELETE /history/download
				{ID: "history:download_list_default", Method: http.MethodGet, Path: "/api/v1/history/download?page=1&count=30"},
				{ID: "history:download_list_page1", Method: http.MethodGet, Path: "/api/v1/history/download?page=1&count=1"},
				{ID: "history:download_delete_existing", Method: http.MethodDelete, Path: "/api/v1/history/download", BodyJSON: map[string]any{"id": 1}},
				{ID: "history:download_list_after_delete", Method: http.MethodGet, Path: "/api/v1/history/download?page=1&count=30"},
				{ID: "history:download_delete_missing", Method: http.MethodDelete, Path: "/api/v1/history/download", BodyJSON: map[string]any{"id": 99999}},
			},
		},
	}
}

func filesDiffStorageScenarios() []filesDiffScenario {
	jpegBytes := base64.StdEncoding.EncodeToString([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'})
	return []filesDiffScenario{
		{
			ID: "storage_local_ops_and_security",
			SeedDirs: []string{
				"work/sub_keep",
				"work/dir_to_rename",
				"work/dir_to_delete",
			},
			SeedFiles: map[string]filesDiffSeedFile{
				"work/ep2.mkv":               {Content: "video-2", MtimeOffset: filesDiffFloatPtr(-300)},
				"work/ep10.mkv":              {Content: "video-10", MtimeOffset: filesDiffFloatPtr(-100)},
				"work/notes.txt":             {Content: "hello-storage", MtimeOffset: filesDiffFloatPtr(-200)},
				"work/poster.jpg":            {ContentBase64: jpegBytes, MtimeOffset: filesDiffFloatPtr(-400)},
				"work/rename_me.txt":         {Content: "rename-payload", MtimeOffset: filesDiffFloatPtr(-50)},
				"work/delete_me.txt":         {Content: "delete-payload", MtimeOffset: filesDiffFloatPtr(-20)},
				"work/dir_to_rename/in.txt":  {Content: "inside-rename", MtimeOffset: filesDiffFloatPtr(-600)},
				"work/dir_to_delete/sub.txt": {Content: "inside-delete", MtimeOffset: filesDiffFloatPtr(-700)},
			},
			SeedOutsideFiles: map[string]string{
				"outside_sentinel.txt": "do-not-touch-or-leak",
			},
			SeedDirectoriesConf: []map[string]any{
				{
					"name":            "default",
					"storage":         "local",
					"download_path":   "{{ROOT}}/work",
					"library_storage": "local",
					"library_path":    "{{ROOT}}/work",
					"transfer_type":   "copy",
				},
			},
			Requests: []filesDiffRequest{
				// List
				{ID: "storage:list_dir_sort_name", Method: http.MethodPost, Path: "/api/v1/storage/list?sort=name", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},
				{ID: "storage:list_dir_sort_mtime", Method: http.MethodPost, Path: "/api/v1/storage/list?sort=updated_at", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},
				{ID: "storage:list_dir_keyword_glob", Method: http.MethodPost, Path: "/api/v1/storage/list?sort=name&keyword=*.MKV", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},
				{ID: "storage:list_single_file", Method: http.MethodPost, Path: "/api/v1/storage/list", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/notes.txt"}},
				{ID: "storage:list_nonexistent_dir", Method: http.MethodPost, Path: "/api/v1/storage/list", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/does_not_exist"}},

				// Mkdir
				{ID: "storage:mkdir_success", Method: http.MethodPost, Path: "/api/v1/storage/mkdir?name=created_dir", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},
				{ID: "storage:mkdir_empty_name", Method: http.MethodPost, Path: "/api/v1/storage/mkdir?name=", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},

				// Rename
				{ID: "storage:rename_file_success", Method: http.MethodPost, Path: "/api/v1/storage/rename?new_name=renamed.txt", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/rename_me.txt"}},
				{ID: "storage:rename_dir_success", Method: http.MethodPost, Path: "/api/v1/storage/rename?new_name=dir_renamed", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/dir_to_rename"}},
				{ID: "storage:rename_empty_name", Method: http.MethodPost, Path: "/api/v1/storage/rename?new_name=", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/notes.txt"}},
				{ID: "storage:rename_nonexistent", Method: http.MethodPost, Path: "/api/v1/storage/rename?new_name=ghost.txt", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/no_such_file.txt"}},

				// Delete
				{ID: "storage:delete_file_success", Method: http.MethodPost, Path: "/api/v1/storage/delete", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/delete_me.txt"}},
				{ID: "storage:delete_dir_recursive", Method: http.MethodPost, Path: "/api/v1/storage/delete", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/dir_to_delete"}},
				{ID: "storage:delete_nonexistent", Method: http.MethodPost, Path: "/api/v1/storage/delete", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/already_gone.txt"}},

				// Download & Image
				{ID: "storage:download_file_success", Method: http.MethodPost, Path: "/api/v1/storage/download", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/notes.txt"}},
				{ID: "storage:image_file_success", Method: http.MethodPost, Path: "/api/v1/storage/image", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/poster.jpg"}},
				{ID: "storage:image_missing_file", Method: http.MethodPost, Path: "/api/v1/storage/image", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/missing.jpg"}},

				// Usage & TransType & Config/Auth endpoints
				{ID: "storage:usage_local", Method: http.MethodGet, Path: "/api/v1/storage/usage/local"},
				{ID: "storage:usage_unknown", Method: http.MethodGet, Path: "/api/v1/storage/usage/nonexistent_storage"},
				{ID: "storage:transtype_local", Method: http.MethodGet, Path: "/api/v1/storage/transtype/local"},
				{ID: "storage:transtype_unknown", Method: http.MethodGet, Path: "/api/v1/storage/transtype/nonexistent_storage"},
				{ID: "storage:qrcode_local", Method: http.MethodGet, Path: "/api/v1/storage/qrcode/local"},
				{ID: "storage:auth_url_local", Method: http.MethodGet, Path: "/api/v1/storage/auth_url/local"},
				{ID: "storage:check_local", Method: http.MethodGet, Path: "/api/v1/storage/check/local"},
				{ID: "storage:save_local", Method: http.MethodPost, Path: "/api/v1/storage/save/local", BodyJSON: map[string]any{}},
				{ID: "storage:reset_local", Method: http.MethodGet, Path: "/api/v1/storage/reset/local"},

				// Security: Path traversal & root escape attempts (Go intentionally jails local storage)
				{ID: "storage:security_list_traversal", Method: http.MethodPost, Path: "/api/v1/storage/list", BodyJSON: map[string]any{"storage": "local", "path": "../"}},
				{ID: "storage:security_mkdir_traversal_name", Method: http.MethodPost, Path: "/api/v1/storage/mkdir?name=../escaped_dir", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work"}},
				{ID: "storage:security_rename_traversal_name", Method: http.MethodPost, Path: "/api/v1/storage/rename?new_name=../escaped_file.txt", BodyJSON: map[string]any{"storage": "local", "path": "{{STORAGE_ROOT}}/work/notes.txt"}},
				{ID: "storage:security_delete_traversal", Method: http.MethodPost, Path: "/api/v1/storage/delete", BodyJSON: map[string]any{"storage": "local", "path": "../outside_sentinel.txt"}},
				{ID: "storage:security_delete_root", Method: http.MethodPost, Path: "/api/v1/storage/delete", BodyJSON: map[string]any{"storage": "local", "path": "."}},
			},
		},
	}
}

func filesDiffTransferScenarios() []filesDiffScenario {
	return []filesDiffScenario{
		{
			ID:                 "transfer_full_suite",
			EnableStubMetadata: true,
			SeedDirs: []string{
				"downloads/copy_src",
				"downloads/move_src",
				"downloads/link_src",
				"downloads/tv_src",
				"downloads/part_src",
				"downloads/preview_src",
				"downloads/anime_rec",
				"library_copy",
				"library_move",
				"library_link",
				"library_tv",
				"library_part",
				"library_preview",
				"library_default",
			},
			SeedFiles: map[string]filesDiffSeedFile{
				"downloads/copy_src/Dune.2021.1080p.mkv":               {Content: "dune-copy-payload"},
				"downloads/move_src/Dune.2021.1080p.mkv":               {Content: "dune-move-payload"},
				"downloads/link_src/Dune.2021.1080p.mkv":               {Content: "dune-link-payload"},
				"downloads/preview_src/Dune.2021.1080p.mkv":            {Content: "dune-preview-payload"},
				"downloads/part_src/Dune.2021.1080p.mkv":               {Content: "dune-part-payload"},
				"downloads/tv_src/[Sub] Breaking Bad - 04 [1080p].mkv": {Content: "bb-ep04-payload"},
				"downloads/anime_rec/[Sub] TestShow - 01 [1080p].mkv":  {Content: "ep1"},
				"downloads/anime_rec/[Sub] TestShow - 02 [1080p].mkv":  {Content: "ep2"},
				"downloads/anime_rec/[Sub] TestShow - 03 [1080p].mkv":  {Content: "ep3"},
				"downloads/hist_hit/Dune.2021.1080p.mkv":               {Content: "hist-hit"},
				"downloads/hist_fail/Failed.2021.1080p.mkv":            {Content: "hist-fail"},
			},
			SeedDirectoriesConf: []map[string]any{
				{
					"name":                    "default",
					"storage":                 "local",
					"download_path":           "{{ROOT}}/downloads",
					"library_storage":         "local",
					"library_path":            "{{ROOT}}/library_default",
					"monitor_type":            "monitor",
					"transfer_type":           "copy",
					"scraping":                false,
					"library_type_folder":     false,
					"library_category_folder": false,
				},
			},
			SeedTransferHistory: []map[string]any{
				{
					"id": 101, "src": "{{ROOT}}/downloads/hist_hit/Dune.2021.1080p.mkv", "src_storage": "local",
					"src_fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/hist_hit/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"dest":         "{{ROOT}}/library_default/Dune (2021)/Dune (2021) - 1080p.mkv", "dest_storage": "local",
					"dest_fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/library_default/Dune (2021)/Dune (2021) - 1080p.mkv", "name": "Dune (2021) - 1080p.mkv"},
					"mode":          "copy", "type": "电影", "title": "Dune", "year": "2021",
					"status": true, "date": "2026-02-01 10:00:00",
				},
				{
					"id": 102, "src": "{{ROOT}}/downloads/hist_fail/Failed.2021.1080p.mkv", "src_storage": "local",
					"src_fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/hist_fail/Failed.2021.1080p.mkv", "name": "Failed.2021.1080p.mkv"},
					"dest":         "", "dest_storage": "local",
					"mode": "copy", "type": "电影", "title": "Failed", "year": "2021",
					"status": false, "errmsg": "boom", "date": "2026-02-02 10:00:00",
				},
			},
			Requests: []filesDiffRequest{
				// Queue & Now
				{ID: "transfer:queue_empty", Method: http.MethodGet, Path: "/api/v1/transfer/queue"},
				{ID: "transfer:queue_delete", Method: http.MethodDelete, Path: "/api/v1/transfer/queue", BodyJSON: map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv"}},
				{ID: "transfer:now_trigger", Method: http.MethodGet, Path: "/api/v1/transfer/now?token={{API_TOKEN}}", Auth: "none"},

				// Name recommendation
				{ID: "transfer:name_movie_file", Method: http.MethodGet, Path: "/api/v1/transfer/name?path={{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv&filetype=file"},
				{ID: "transfer:name_movie_dir", Method: http.MethodGet, Path: "/api/v1/transfer/name?path={{ROOT}}/downloads/Dune.2021.2160p.BluRay&filetype=dir"},
				{ID: "transfer:name_tv_file", Method: http.MethodGet, Path: "/api/v1/transfer/name?path={{ROOT}}/downloads/Breaking.Bad.S01E02.1080p.mkv&filetype=file"},

				// Manual target-path matching
				{ID: "transfer:manual_target_path_matched", Method: http.MethodPost, Path: "/api/v1/transfer/manual/target-path", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
				}},
				{ID: "transfer:manual_target_path_unmatched", Method: http.MethodPost, Path: "/api/v1/transfer/manual/target-path", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "smb", "type": "file", "path": "/unconfigured/Other.2021.mkv", "name": "Other.2021.mkv"},
				}},
				{ID: "transfer:manual_target_path_missing_logid", Method: http.MethodPost, Path: "/api/v1/transfer/manual/target-path", BodyJSON: map[string]any{"logid": 99999}},

				// Manual history hit / miss / failed / missing logid
				{ID: "transfer:manual_history_hit_success", Method: http.MethodPost, Path: "/api/v1/transfer/manual/history", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/hist_hit/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
				}},
				{ID: "transfer:manual_history_miss_failed", Method: http.MethodPost, Path: "/api/v1/transfer/manual/history", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/hist_fail/Failed.2021.1080p.mkv", "name": "Failed.2021.1080p.mkv"},
				}},
				{ID: "transfer:manual_history_miss_unseen", Method: http.MethodPost, Path: "/api/v1/transfer/manual/history", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
				}},
				{ID: "transfer:manual_history_missing_logid", Method: http.MethodPost, Path: "/api/v1/transfer/manual/history", BodyJSON: map[string]any{"logid": 99999}},

				// Episode format recommend
				{ID: "transfer:episode_format_recommend_dir", Method: http.MethodPost, Path: "/api/v1/transfer/episode-format/recommend", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "dir", "path": "{{ROOT}}/downloads/anime_rec", "name": "anime_rec"},
				}},
				{ID: "transfer:episode_format_recommend_missing_dir", Method: http.MethodPost, Path: "/api/v1/transfer/episode-format/recommend", BodyJSON: map[string]any{
					"fileitem": map[string]any{"storage": "local", "type": "dir", "path": "{{ROOT}}/downloads/no_such_dir", "name": "no_such_dir"},
				}},
				{ID: "transfer:episode_format_recommend_empty", Method: http.MethodPost, Path: "/api/v1/transfer/episode-format/recommend", BodyJSON: map[string]any{}},

				// Manual transfer validation & error cases
				{ID: "transfer:manual_missing_params", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{}},
				{ID: "transfer:manual_invalid_type_name", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":  map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"type_name": "invalid_media_type",
				}},
				{ID: "transfer:manual_missing_logid", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{"logid": 99999}},
				{ID: "transfer:manual_missing_source_file", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/no_such_video.mkv", "name": "no_such_video.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_copy", "transfer_type": "copy",
					"tmdbid": 438631, "type_name": "电影",
				}},

				// Manual transfer preview (no disk mutation)
				{ID: "transfer:manual_preview_movie", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/preview_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_preview", "transfer_type": "copy",
					"tmdbid": 438631, "type_name": "电影", "preview": true,
				}},

				// Manual transfer copy / move / link / episode_format+offset / episode_part (REAL disk mutations!)
				{ID: "transfer:manual_copy_movie", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/copy_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_copy", "transfer_type": "copy",
					"tmdbid": 438631, "type_name": "电影", "scrape": false,
				}},
				{ID: "transfer:manual_move_movie", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/move_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_move", "transfer_type": "move",
					"tmdbid": 438631, "type_name": "电影", "scrape": false,
				}},
				{ID: "transfer:manual_link_movie", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/link_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_link", "transfer_type": "link",
					"tmdbid": 438631, "type_name": "电影", "scrape": false,
				}},
				{ID: "transfer:manual_episode_format_and_offset", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/tv_src/[Sub] Breaking Bad - 04 [1080p].mkv", "name": "[Sub] Breaking Bad - 04 [1080p].mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_tv", "transfer_type": "copy",
					"tmdbid": 1396, "type_name": "电视剧", "season": 1,
					"episode_format": "{t1} - {ep} {t2}", "episode_offset": "+1", "scrape": false,
				}},
				{ID: "transfer:manual_episode_part", Method: http.MethodPost, Path: "/api/v1/transfer/manual", BodyJSON: map[string]any{
					"fileitem":       map[string]any{"storage": "local", "type": "file", "path": "{{ROOT}}/downloads/part_src/Dune.2021.1080p.mkv", "name": "Dune.2021.1080p.mkv"},
					"target_storage": "local", "target_path": "{{ROOT}}/library_part", "transfer_type": "copy",
					"tmdbid": 438631, "type_name": "电影", "episode_part": "part1", "scrape": false,
				}},
			},
		},
	}
}

// --- Evaluators matching diff_api.go convention ---

func evaluateAPIHistoryDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	return evaluateAPIFilesDomain(
		"diff_api_history",
		filesDiffHistoryScenarios(),
		repoRoot, v2Root, v2Python,
		addResult,
	)
}

func evaluateAPIStorageDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	return evaluateAPIFilesDomain(
		"diff_api_storage",
		filesDiffStorageScenarios(),
		repoRoot, v2Root, v2Python,
		addResult,
	)
}

func evaluateAPITransferDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	return evaluateAPIFilesDomain(
		"diff_api_transfer",
		filesDiffTransferScenarios(),
		repoRoot, v2Root, v2Python,
		addResult,
	)
}

func evaluateAPIFilesDomain(
	domain string,
	scenarios []filesDiffScenario,
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: domain}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for %s differential evaluation", domain)
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	input := filesDiffProbeInput{
		APIToken:  filesDiffAPIToken,
		Scenarios: scenarios,
	}
	v2Out, _, err := runPythonFilesProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := runGoFilesDifferential(input)
	if err != nil {
		return stats, fmt.Errorf("run Go %s differential: %w", domain, err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, item, ok, detail)
		}
	}

	for _, sc := range scenarios {
		for _, req := range sc.Requests {
			v2Res, hasV2 := v2Out.Results[req.ID]
			goRes, hasGo := goOut.Results[req.ID]
			if !hasV2 || !hasGo {
				record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
				continue
			}
			ok, detail := compareFilesDiffCase(req.ID, v2Res, goRes)
			record(req.ID, ok, detail)
		}
	}
	return stats, nil
}

// --- Comparison Logic (HTTP + JSON + FS + DB + Events) ---

func compareFilesDiffCase(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	switch {
	// History
	case strings.HasPrefix(id, "history:transfer_list_") || strings.HasPrefix(id, "history:transfer_filter_"):
		return filesDiffCompareTransferHistoryList(v2Res, goRes)
	case strings.HasPrefix(id, "history:transfer_delete_"):
		return filesDiffCompareTransferHistoryDelete(id, v2Res, goRes)
	case id == "history:transfer_empty" || strings.HasPrefix(id, "history:ai_redo_"):
		return filesDiffCompareResponseSuccess(v2Res, goRes, true)
	case strings.HasPrefix(id, "history:download_list_"):
		return filesDiffCompareDownloadHistoryList(v2Res, goRes)
	case strings.HasPrefix(id, "history:download_delete_"):
		return filesDiffCompareResponseSuccess(v2Res, goRes, false)

	// Storage
	case strings.HasPrefix(id, "storage:list_"):
		return filesDiffCompareStorageList(v2Res, goRes)
	case strings.HasPrefix(id, "storage:mkdir_"),
		strings.HasPrefix(id, "storage:rename_"),
		strings.HasPrefix(id, "storage:delete_"):
		return filesDiffCompareStorageMutation(id, v2Res, goRes)
	case id == "storage:download_file_success":
		return filesDiffCompareBinaryDownload(v2Res, goRes, false)
	case id == "storage:image_file_success":
		return filesDiffCompareBinaryDownload(v2Res, goRes, true)
	case id == "storage:image_missing_file":
		return filesDiffCompareStatusOnly(v2Res, goRes)
	case strings.HasPrefix(id, "storage:usage_"):
		return filesDiffCompareStorageUsage(id, v2Res, goRes)
	case strings.HasPrefix(id, "storage:transtype_"):
		return filesDiffCompareExactJSON(v2Res, goRes)
	case id == "storage:qrcode_local", id == "storage:check_local":
		return filesDiffCompareStorageUnsupportedAuth(id, v2Res, goRes)
	case id == "storage:auth_url_local", id == "storage:save_local", id == "storage:reset_local":
		return filesDiffCompareResponseSuccess(v2Res, goRes, false)
	case strings.HasPrefix(id, "storage:security_"):
		return filesDiffCompareStorageSecurity(id, v2Res, goRes)

	// Transfer
	case id == "transfer:queue_empty":
		return filesDiffCompareExactJSON(v2Res, goRes)
	case id == "transfer:queue_delete", id == "transfer:now_trigger":
		return filesDiffCompareResponseSuccess(v2Res, goRes, false)
	case strings.HasPrefix(id, "transfer:name_"):
		return filesDiffCompareTransferName(v2Res, goRes)
	case strings.HasPrefix(id, "transfer:manual_target_path_"):
		return filesDiffCompareManualTargetPath(v2Res, goRes)
	case strings.HasPrefix(id, "transfer:manual_history_"):
		return filesDiffCompareManualHistory(v2Res, goRes)
	case strings.HasPrefix(id, "transfer:episode_format_recommend_"):
		return filesDiffCompareEpisodeRecommend(v2Res, goRes)
	case id == "transfer:manual_preview_movie":
		return filesDiffCompareManualPreview(v2Res, goRes)
	case strings.HasPrefix(id, "transfer:manual_"):
		return filesDiffCompareManualTransfer(id, v2Res, goRes)
	default:
		return filesDiffCompareExactJSON(v2Res, goRes)
	}
}

func filesDiffResponseEnvelope(res filesDiffResponse) (map[string]any, bool, bool) {
	m, ok := res.JSON.(map[string]any)
	if !ok {
		return nil, false, false
	}
	succ, hasSucc := m["success"].(bool)
	return m, ok && hasSucc, succ
}

func filesDiffCompareStatusOnly(v2Res, goRes filesDiffResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)
}

func filesDiffCompareExactJSON(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !v2Res.IsJSON || !goRes.IsJSON {
		diffs = append(diffs, fmt.Sprintf("is_json: V2=%v vs Go=%v", v2Res.IsJSON, goRes.IsJSON))
	} else if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
		diffs = append(diffs, fmt.Sprintf("json: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d JSON matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareResponseSuccess(v2Res, goRes filesDiffResponse, checkDB bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	_, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	_, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	} else if v2Succ != goSucc {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v (%s) vs Go=%v (%s)", v2Succ, truncBody(v2Res.BodyText), goSucc, truncBody(goRes.BodyText)))
	}
	if checkDB && !reflect.DeepEqual(v2Res.DB.TransferHistoryIDs, goRes.DB.TransferHistoryIDs) {
		diffs = append(diffs, fmt.Sprintf("db_transfer_ids: V2=%v vs Go=%v", v2Res.DB.TransferHistoryIDs, goRes.DB.TransferHistoryIDs))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, goSucc)
	}
	return false, strings.Join(diffs, "; ")
}

// filesDiffCompareStorageUnsupportedAuth handles GET /storage/qrcode/local and
// GET /storage/check/local. Known upstream V2 v2.15.6 bug: FileManagerModule.generate_qrcode
// (app/modules/filemanager/__init__.py:197) and check_login (line 217) return None instead
// of (None, errmsg), so storage.py:34/66 raises TypeError unpacking None (HTTP 500) instead
// of returning Response(success=False, message=...) like generate_auth_url does.
// Go cleanly returns HTTP 200 {"success": false, "message": "..."}.
func filesDiffCompareStorageUnsupportedAuth(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("go_status: got=%d want=200", goRes.StatusCode))
	}
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !goOK || goSucc {
		diffs = append(diffs, fmt.Sprintf("go_envelope: want success=false, got=%s", truncBody(goRes.BodyText)))
	} else if strings.TrimSpace(filesDiffAsString(goMap["message"])) == "" {
		diffs = append(diffs, "go_message: empty")
	}
	switch v2Res.StatusCode {
	case http.StatusInternalServerError:
		// Upstream V2 v2.15.6 None-unpacking bug in filemanager/__init__.py:197,217.
	case http.StatusOK:
		_, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
		if !v2OK || v2Succ {
			diffs = append(diffs, fmt.Sprintf("v2_envelope: unexpected=%s", truncBody(v2Res.BodyText)))
		}
	default:
		diffs = append(diffs, fmt.Sprintf("v2_status: unexpected=%d", v2Res.StatusCode))
	}
	if len(diffs) == 0 {
		if v2Res.StatusCode == http.StatusInternalServerError {
			return true, fmt.Sprintf("Go=200 (success=false) verified; V2=500 known upstream None-unpack bug in filemanager/__init__.py (%s)", id)
		}
		return true, "status=200 success=false matched"
	}
	return false, fmt.Sprintf("%s: %s", id, strings.Join(diffs, "; "))
}

func filesDiffCompareTransferHistoryList(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if v2Data == nil || goData == nil {
		return false, fmt.Sprintf("data_object: V2=%T vs Go=%T", v2Map["data"], goMap["data"])
	}
	if !reflect.DeepEqual(v2Data["total"], goData["total"]) {
		diffs = append(diffs, fmt.Sprintf("total: V2=%v vs Go=%v", v2Data["total"], goData["total"]))
	}
	v2List, _ := v2Data["list"].([]any)
	goList, _ := goData["list"].([]any)
	if len(v2List) != len(goList) {
		diffs = append(diffs, fmt.Sprintf("list_len: V2=%d vs Go=%d", len(v2List), len(goList)))
	} else {
		for i := range v2List {
			v2Item, _ := v2List[i].(map[string]any)
			goItem, _ := goList[i].(map[string]any)
			for _, field := range []string{"id", "src", "dest", "mode", "type", "title", "year", "status"} {
				v2Val := v2Item[field]
				goVal := goItem[field]
				if field == "dest" && ((v2Val == nil && goVal == "") || (v2Val == "" && goVal == nil)) {
					continue
				}
				if !reflect.DeepEqual(v2Val, goVal) {
					diffs = append(diffs, fmt.Sprintf("list[%d].%s: V2=%#v vs Go=%#v", i, field, v2Val, goVal))
				}
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d total=%v count=%d matched", goRes.StatusCode, goData["total"], len(goList))
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareTransferHistoryDelete(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	_, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	_, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	} else if v2Succ != goSucc {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v (%s) vs Go=%v (%s)", v2Succ, truncBody(v2Res.BodyText), goSucc, truncBody(goRes.BodyText)))
	}
	if !reflect.DeepEqual(v2Res.FS.Files, goRes.FS.Files) {
		diffs = append(diffs, fmt.Sprintf("fs_files: V2=%v vs Go=%v", v2Res.FS.Files, goRes.FS.Files))
	}
	if !reflect.DeepEqual(v2Res.DB.TransferHistoryIDs, goRes.DB.TransferHistoryIDs) {
		diffs = append(diffs, fmt.Sprintf("db_transfer_ids: V2=%v vs Go=%v", v2Res.DB.TransferHistoryIDs, goRes.DB.TransferHistoryIDs))
	}
	if !reflect.DeepEqual(v2Res.DB.ActiveDownloadFiles, goRes.DB.ActiveDownloadFiles) {
		diffs = append(diffs, fmt.Sprintf("active_download_files: V2=%v vs Go=%v", v2Res.DB.ActiveDownloadFiles, goRes.DB.ActiveDownloadFiles))
	}
	v2DelEv := filesDiffFindEvent(v2Res.Events, "downloadfile.deleted")
	goDelEv := filesDiffFindEvent(goRes.Events, "downloadfile.deleted")
	if (v2DelEv != nil) != (goDelEv != nil) {
		diffs = append(diffs, fmt.Sprintf("event(downloadfile.deleted): V2=%v vs Go=%v", v2DelEv != nil, goDelEv != nil))
	} else if v2DelEv != nil && goDelEv != nil {
		if filesDiffAsString(v2DelEv.Data["src"]) != filesDiffAsString(goDelEv.Data["src"]) {
			diffs = append(diffs, fmt.Sprintf("event.src: V2=%q vs Go=%q", v2DelEv.Data["src"], goDelEv.Data["src"]))
		}
		if filesDiffAsString(v2DelEv.Data["hash"]) != filesDiffAsString(goDelEv.Data["hash"]) {
			diffs = append(diffs, fmt.Sprintf("event.hash: V2=%q vs Go=%q", v2DelEv.Data["hash"], goDelEv.Data["hash"]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v fs(%d files) db(%d recs) event(%v) matched",
			goRes.StatusCode, goSucc, len(goRes.FS.Files), len(goRes.DB.TransferHistoryIDs), goDelEv != nil)
	}
	return false, fmt.Sprintf("%s | %s", id, strings.Join(diffs, "; "))
}

func filesDiffFindEvent(evts []filesDiffEvent, eventType string) *filesDiffEvent {
	for i := range evts {
		if evts[i].Type == eventType {
			return &evts[i]
		}
	}
	return nil
}

func filesDiffCompareDownloadHistoryList(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		diffs = append(diffs, fmt.Sprintf("len: V2=%d vs Go=%d", len(v2Arr), len(goArr)))
	} else {
		for i := range v2Arr {
			v2Item, _ := v2Arr[i].(map[string]any)
			goItem, _ := goArr[i].(map[string]any)
			for _, field := range []string{"path", "type", "title", "year", "download_hash", "torrent_name"} {
				if !reflect.DeepEqual(v2Item[field], goItem[field]) {
					diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, field, v2Item[field], goItem[field]))
				}
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d count=%d matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareStorageList(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
		return false, strings.Join(diffs, "; ")
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		diffs = append(diffs, fmt.Sprintf("len: V2=%d vs Go=%d", len(v2Arr), len(goArr)))
	} else {
		for i := range v2Arr {
			v2Item, _ := v2Arr[i].(map[string]any)
			goItem, _ := goArr[i].(map[string]any)
			for _, field := range []string{"storage", "type", "name", "basename", "extension", "size"} {
				v2Val := v2Item[field]
				goVal := goItem[field]
				if field == "extension" && ((v2Val == nil && goVal == "") || (v2Val == "" && goVal == nil)) {
					continue
				}
				if !reflect.DeepEqual(v2Val, goVal) {
					diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, field, v2Val, goVal))
				}
			}
			v2Path := strings.TrimPrefix(filesDiffAsString(v2Item["path"]), "{{ROOT}}")
			goPath := filesDiffAsString(goItem["path"])
			if v2Path != goPath {
				diffs = append(diffs, fmt.Sprintf("[%d].path: V2=%q vs Go=%q", i, v2Path, goPath))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d count=%d items & order matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareStorageMutation(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	_, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	_, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	} else if v2Succ != goSucc {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Succ, goSucc))
	}
	if !reflect.DeepEqual(v2Res.FS.Dirs, goRes.FS.Dirs) {
		diffs = append(diffs, fmt.Sprintf("fs_dirs: V2=%v vs Go=%v", v2Res.FS.Dirs, goRes.FS.Dirs))
	}
	if !reflect.DeepEqual(v2Res.FS.Files, goRes.FS.Files) {
		diffs = append(diffs, fmt.Sprintf("fs_files: V2=%v vs Go=%v", v2Res.FS.Files, goRes.FS.Files))
	}
	if !reflect.DeepEqual(v2Res.FS.Contents, goRes.FS.Contents) {
		diffs = append(diffs, fmt.Sprintf("fs_contents mismatch: V2=%v vs Go=%v", v2Res.FS.Contents, goRes.FS.Contents))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v fs(%d dirs, %d files) matched",
			goRes.StatusCode, goSucc, len(goRes.FS.Dirs), len(goRes.FS.Files))
	}
	return false, fmt.Sprintf("%s: %s", id, strings.Join(diffs, "; "))
}

func filesDiffCompareBinaryDownload(v2Res, goRes filesDiffResponse, requireJPEG bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if v2Res.BodyBase64 != goRes.BodyBase64 {
		diffs = append(diffs, fmt.Sprintf("bytes mismatch: V2_len=%d vs Go_len=%d", len(v2Res.BodyBase64), len(goRes.BodyBase64)))
	}
	if requireJPEG {
		if !strings.HasPrefix(strings.ToLower(v2Res.ContentType), "image/jpeg") ||
			!strings.HasPrefix(strings.ToLower(goRes.ContentType), "image/jpeg") {
			diffs = append(diffs, fmt.Sprintf("content_type: V2=%q vs Go=%q", v2Res.ContentType, goRes.ContentType))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d binary content matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareStorageUsage(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	v2Total, _ := v2Map["total"].(float64)
	goTotal, _ := goMap["total"].(float64)
	v2Avail, _ := v2Map["available"].(float64)
	goAvail, _ := goMap["available"].(float64)
	if id == "storage:usage_unknown" {
		if v2Total != 0 || goTotal != 0 || v2Avail != 0 || goAvail != 0 {
			diffs = append(diffs, fmt.Sprintf("expected zero usage: V2=%v vs Go=%v", v2Map, goMap))
		}
	} else {
		if (v2Total > 0) != (goTotal > 0) || (v2Avail > 0) != (goAvail > 0) {
			diffs = append(diffs, fmt.Sprintf("usage sign mismatch: V2=%v vs Go=%v", v2Map, goMap))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d usage keys & values matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareStorageSecurity(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if goRes.StatusCode != http.StatusBadRequest {
		diffs = append(diffs, fmt.Sprintf("go_status: got=%d want=400 (body=%s)", goRes.StatusCode, truncBody(goRes.BodyText)))
	}
	_, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !goOK || goSucc {
		diffs = append(diffs, fmt.Sprintf("go_envelope: want success=false, got=%s", truncBody(goRes.BodyText)))
	}
	if !reflect.DeepEqual(goRes.FS.OutsideExisting, []string{"outside_sentinel.txt"}) {
		diffs = append(diffs, fmt.Sprintf("go_outside_sentinel_mutated: got=%v", goRes.FS.OutsideExisting))
	}
	if strings.Contains(goRes.BodyText, "outside_sentinel.txt") {
		diffs = append(diffs, "go_leaked_outside_filename")
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("Go=400 (jailed, outside intact) verified; V2_status=%d (V2 LocalStorage is unjailed)", v2Res.StatusCode)
	}
	return false, fmt.Sprintf("%s: %s", id, strings.Join(diffs, "; "))
}

func filesDiffCompareTransferName(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if v2Succ {
		v2Name := filesDiffAsString(v2Data["name"])
		goName := filesDiffAsString(goData["name"])
		if v2Name != goName {
			diffs = append(diffs, fmt.Sprintf("data.name: V2=%q vs Go=%q", v2Name, goName))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d name=%q matched", goRes.StatusCode, filesDiffAsString(goData["name"]))
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareManualTargetPath(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if v2Succ {
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		if !reflect.DeepEqual(v2Data, goData) {
			diffs = append(diffs, fmt.Sprintf("data: V2=%v vs Go=%v", v2Data, goData))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v target-path matched", goRes.StatusCode, goSucc)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareManualHistory(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if v2Succ {
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		if !reflect.DeepEqual(v2Data, goData) {
			diffs = append(diffs, fmt.Sprintf("data: V2=%v vs Go=%v", v2Data, goData))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v manual-history matched", goRes.StatusCode, goSucc)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareEpisodeRecommend(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if v2Succ {
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		v2Fmt := filesDiffAsString(v2Data["episode_format"])
		goFmt := filesDiffAsString(goData["episode_format"])
		if !strings.Contains(v2Fmt, "{ep}") || !strings.Contains(goFmt, "{ep}") {
			diffs = append(diffs, fmt.Sprintf("episode_format invalid: V2=%q vs Go=%q", v2Fmt, goFmt))
		}
		if filesDiffAsString(goData["sample_file"]) == "" {
			diffs = append(diffs, "go missing sample_file")
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v episode-format matched", goRes.StatusCode, goSucc)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareManualPreview(v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	goMap, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK || v2Succ != goSucc {
		return false, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if !reflect.DeepEqual(v2Data["summary"], goData["summary"]) {
		diffs = append(diffs, fmt.Sprintf("summary: V2=%v vs Go=%v", v2Data["summary"], goData["summary"]))
	}
	v2Items, _ := v2Data["items"].([]any)
	goItems, _ := goData["items"].([]any)
	if len(v2Items) != len(goItems) || len(goItems) != 1 {
		diffs = append(diffs, fmt.Sprintf("items_len: V2=%d vs Go=%d", len(v2Items), len(goItems)))
	} else {
		v2Target := filesDiffAsString(v2Items[0].(map[string]any)["target"])
		goTarget := filesDiffAsString(goItems[0].(map[string]any)["target"])
		if v2Target != goTarget {
			diffs = append(diffs, fmt.Sprintf("preview target: V2=%q vs Go=%q", v2Target, goTarget))
		}
	}
	if !reflect.DeepEqual(v2Res.FS.Files, goRes.FS.Files) {
		diffs = append(diffs, fmt.Sprintf("preview fs_files: V2=%v vs Go=%v", v2Res.FS.Files, goRes.FS.Files))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d preview summary, target & zero-disk-mutation matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func filesDiffCompareManualTransfer(id string, v2Res, goRes filesDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	_, v2OK, v2Succ := filesDiffResponseEnvelope(v2Res)
	_, goOK, goSucc := filesDiffResponseEnvelope(goRes)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("envelope: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	} else if v2Succ != goSucc {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v (%s) vs Go=%v (%s)", v2Succ, truncBody(v2Res.BodyText), goSucc, truncBody(goRes.BodyText)))
	}
	if !reflect.DeepEqual(v2Res.FS.Files, goRes.FS.Files) {
		diffs = append(diffs, fmt.Sprintf("fs_files: V2=%v vs Go=%v", v2Res.FS.Files, goRes.FS.Files))
	}
	if !reflect.DeepEqual(v2Res.FS.Contents, goRes.FS.Contents) {
		diffs = append(diffs, fmt.Sprintf("fs_contents mismatch"))
	}
	if id == "transfer:manual_link_movie" && v2Succ && goSucc {
		srcRel := "downloads/link_src/Dune.2021.1080p.mkv"
		v2Dst := filesDiffFindFileWithPrefix(v2Res.FS.Files, "library_link/")
		goDst := filesDiffFindFileWithPrefix(goRes.FS.Files, "library_link/")
		if v2Dst == "" || goDst == "" {
			diffs = append(diffs, fmt.Sprintf("link dst missing: V2=%q Go=%q", v2Dst, goDst))
		} else {
			v2Linked := v2Res.FS.Inodes[srcRel] != "" && v2Res.FS.Inodes[srcRel] == v2Res.FS.Inodes[v2Dst]
			goLinked := goRes.FS.Inodes[srcRel] != "" && goRes.FS.Inodes[srcRel] == goRes.FS.Inodes[goDst]
			if !v2Linked || !goLinked {
				diffs = append(diffs, fmt.Sprintf("hardlink same-inode: V2=%v Go=%v", v2Linked, goLinked))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v fs(%d files) matched", goRes.StatusCode, goSucc, len(goRes.FS.Files))
	}
	return false, fmt.Sprintf("%s: %s", id, strings.Join(diffs, "; "))
}

func filesDiffFindFileWithPrefix(files []string, prefix string) string {
	for _, f := range files {
		if strings.HasPrefix(f, prefix) {
			return f
		}
	}
	return ""
}
