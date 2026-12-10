package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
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

	"github.com/moviepilot-go/moviepilot-go/internal/app"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizationflow"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/torrentmeta"
)

// ============================================================================
// Shared Timezone & Bencode Helpers
// ============================================================================

func bgPipeDiffLocation() *time.Location {
	for _, key := range []string{"MOVIEPILOT_TIMEZONE", "TZ"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if loc, err := time.LoadLocation(raw); err == nil {
				return loc
			}
		}
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

func bgPipeDiffStrPtr(s string) *string { return &s }
func bgPipeDiffBoolPtr(b bool) *bool    { return &b }
func bgPipeDiffIntPtr(i int) *int       { return &i }

// bgPipeDiffMakeTorrentBytes builds a valid minimal single-file bencoded .torrent
// so both Python V2's torrentool and Go's fake qBittorrent parse it identically.
func bgPipeDiffMakeTorrentBytes(name string, length int64) ([]byte, string) {
	if length <= 0 {
		length = 1024
	}
	pieceLen := max(length, int64(16384))
	pieceHash := strings.Repeat("a", 20)
	infoDict := fmt.Sprintf(
		"d6:lengthi%de4:name%d:%s12:piece lengthi%de6:pieces20:%se",
		length, len(name), name, pieceLen, pieceHash,
	)
	sum := sha1.Sum([]byte(infoDict))
	infoHash := hex.EncodeToString(sum[:])
	torrent := fmt.Sprintf("d8:announce24:http://127.0.0.1/tracker4:info%se", infoDict)
	return []byte(torrent), infoHash
}

// bgPipeDiffExtractBencodeName pulls the "4:name<len>:<val>" field from minimal bencoded .torrent bytes.
func bgPipeDiffExtractBencodeName(data []byte) string {
	marker := []byte("4:name")
	idx := bytes.Index(data, marker)
	if idx < 0 {
		return ""
	}
	rest := data[idx+len(marker):]
	colon := bytes.IndexByte(rest, ':')
	if colon <= 0 {
		return ""
	}
	n, err := strconv.Atoi(string(rest[:colon]))
	if err != nil || n <= 0 || colon+1+n > len(rest) {
		return ""
	}
	return string(rest[colon+1 : colon+1+n])
}

// ============================================================================
// Shared Local Fake qBittorrent Server (WebAPI v2)
// ============================================================================

type bgPipeDiffQBTorrent struct {
	Hash             string  `json:"hash"`
	Name             string  `json:"name"`
	Size             int64   `json:"size"`
	TotalSize        int64   `json:"total_size"`
	Completed        int64   `json:"completed"`
	Progress         float64 `json:"progress"`
	State            string  `json:"state"`
	Tags             string  `json:"tags"`
	SavePath         string  `json:"save_path"`
	ContentPath      string  `json:"content_path"`
	Category         string  `json:"category"`
	RatioLimit       float64 `json:"ratio_limit"`
	SeedingTimeLimit int64   `json:"seeding_time_limit"`
}

type bgPipeDiffQBFile struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Priority int     `json:"priority"`
	Progress float64 `json:"progress"`
}

type bgPipeDiffQBTagCall struct {
	Hashes []string `json:"hashes"`
	Tags   []string `json:"tags"`
}

type bgPipeDiffQBDeleteCall struct {
	Hashes      []string `json:"hashes"`
	DeleteFiles string   `json:"delete_files"`
}

type bgPipeDiffQBAddCall struct {
	TorrentName string `json:"torrent_name"`
	URLs        string `json:"urls"`
	Tags        string `json:"tags"`
	SavePath    string `json:"save_path"`
}

type bgPipeDiffFakeQBServer struct {
	server      *httptest.Server
	mu          sync.Mutex
	torrents    map[string]*bgPipeDiffQBTorrent
	files       map[string][]bgPipeDiffQBFile
	tagCalls    []bgPipeDiffQBTagCall
	deleteCalls []bgPipeDiffQBDeleteCall
	addCalls    []bgPipeDiffQBAddCall
}

func newBGPipeDiffFakeQBServer() *bgPipeDiffFakeQBServer {
	f := &bgPipeDiffFakeQBServer{
		torrents: make(map[string]*bgPipeDiffQBTorrent),
		files:    make(map[string][]bgPipeDiffQBFile),
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *bgPipeDiffFakeQBServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *bgPipeDiffFakeQBServer) URL() string {
	return f.server.URL
}

func (f *bgPipeDiffFakeQBServer) Reset(torrents []bgPipeDiffQBTorrent, filesByHash map[string][]bgPipeDiffQBFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.torrents = make(map[string]*bgPipeDiffQBTorrent, len(torrents))
	for _, t := range torrents {
		cp := t
		cp.Hash = strings.ToLower(strings.TrimSpace(cp.Hash))
		f.torrents[cp.Hash] = &cp
	}
	f.files = make(map[string][]bgPipeDiffQBFile, len(filesByHash))
	for h, fl := range filesByHash {
		cp := append([]bgPipeDiffQBFile(nil), fl...)
		f.files[strings.ToLower(strings.TrimSpace(h))] = cp
	}
	f.tagCalls = nil
	f.deleteCalls = nil
	f.addCalls = nil
}

func (f *bgPipeDiffFakeQBServer) Snapshot() ([]bgPipeDiffQBTagCall, []bgPipeDiffQBDeleteCall, []bgPipeDiffQBAddCall, map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tags := append([]bgPipeDiffQBTagCall(nil), f.tagCalls...)
	dels := append([]bgPipeDiffQBDeleteCall(nil), f.deleteCalls...)
	adds := append([]bgPipeDiffQBAddCall(nil), f.addCalls...)
	remaining := make(map[string]string, len(f.torrents))
	for h, t := range f.torrents {
		remaining[h] = t.Tags
	}
	return tags, dels, adds, remaining
}

func (f *bgPipeDiffFakeQBServer) ResetAddCallsOnly() []bgPipeDiffQBAddCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	adds := append([]bgPipeDiffQBAddCall(nil), f.addCalls...)
	f.addCalls = nil
	return adds
}

func (f *bgPipeDiffFakeQBServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "bg-parity-sid", Path: "/"})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/app/version":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("v4.6.5"))
	case "/api/v2/app/webapiVersion":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("2.9.3"))
	case "/api/v2/app/preferences":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"incomplete_files_ext":true,"torrent_content_layout":"Original","save_path":"/downloads"}`))
	case "/api/v2/app/setPreferences":
		w.WriteHeader(http.StatusOK)
	case "/api/v2/torrents/info":
		f.handleTorrentsInfo(w, r)
	case "/api/v2/torrents/files":
		f.handleTorrentsFiles(w, r)
	case "/api/v2/torrents/addTags":
		f.handleAddTags(w, r)
	case "/api/v2/torrents/removeTags":
		f.handleRemoveTags(w, r)
	case "/api/v2/torrents/deleteTags":
		w.WriteHeader(http.StatusOK)
	case "/api/v2/torrents/delete":
		f.handleDelete(w, r)
	case "/api/v2/torrents/add":
		f.handleAdd(w, r)
	case "/api/v2/torrents/resume", "/api/v2/torrents/pause", "/api/v2/torrents/setForceStart", "/api/v2/torrents/filePrio":
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func bgPipeDiffHasTagCSV(tagsCSV, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return true
	}
	for _, part := range strings.Split(tagsCSV, ",") {
		if strings.TrimSpace(part) == target {
			return true
		}
	}
	return false
}

func (f *bgPipeDiffFakeQBServer) handleTorrentsInfo(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()

	wantHashes := make(map[string]struct{})
	if raw := strings.TrimSpace(r.FormValue("hashes")); raw != "" {
		for _, h := range strings.Split(raw, "|") {
			if trimmed := strings.ToLower(strings.TrimSpace(h)); trimmed != "" {
				wantHashes[trimmed] = struct{}{}
			}
		}
	}
	wantTag := strings.TrimSpace(r.FormValue("tag"))
	filter := strings.TrimSpace(r.FormValue("filter"))

	keys := make([]string, 0, len(f.torrents))
	for k := range f.torrents {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]bgPipeDiffQBTorrent, 0, len(keys))
	for _, k := range keys {
		t := f.torrents[k]
		if len(wantHashes) > 0 {
			if _, ok := wantHashes[k]; !ok {
				continue
			}
		}
		if wantTag != "" && !bgPipeDiffHasTagCSV(t.Tags, wantTag) {
			continue
		}
		if filter == "completed" {
			if t.Progress < 1.0 && !strings.Contains(strings.ToLower(t.State), "up") {
				continue
			}
		} else if filter == "downloading" {
			if t.Progress >= 1.0 {
				continue
			}
		}
		out = append(out, *t)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (f *bgPipeDiffFakeQBServer) handleTorrentsFiles(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	h := strings.ToLower(strings.TrimSpace(r.FormValue("hash")))
	files := f.files[h]
	if files == nil {
		files = []bgPipeDiffQBFile{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(files)
}

func (f *bgPipeDiffFakeQBServer) handleAddTags(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	hashes := bgPipeDiffSplitNonEmpty(r.FormValue("hashes"), "|")
	tags := bgPipeDiffSplitNonEmpty(r.FormValue("tags"), ",")
	for i := range hashes {
		hashes[i] = strings.ToLower(hashes[i])
	}
	sort.Strings(hashes)
	sort.Strings(tags)

	f.mu.Lock()
	f.tagCalls = append(f.tagCalls, bgPipeDiffQBTagCall{Hashes: hashes, Tags: tags})
	for _, h := range hashes {
		if t, ok := f.torrents[h]; ok {
			existing := bgPipeDiffSplitNonEmpty(t.Tags, ",")
			seen := make(map[string]struct{}, len(existing)+len(tags))
			var merged []string
			for _, x := range append(existing, tags...) {
				if _, dup := seen[x]; !dup {
					seen[x] = struct{}{}
					merged = append(merged, x)
				}
			}
			t.Tags = strings.Join(merged, ", ")
		}
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (f *bgPipeDiffFakeQBServer) handleRemoveTags(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	hashes := bgPipeDiffSplitNonEmpty(r.FormValue("hashes"), "|")
	drop := make(map[string]struct{})
	for _, tg := range bgPipeDiffSplitNonEmpty(r.FormValue("tags"), ",") {
		drop[tg] = struct{}{}
	}
	f.mu.Lock()
	for _, h := range hashes {
		if t, ok := f.torrents[strings.ToLower(h)]; ok {
			var kept []string
			for _, existing := range bgPipeDiffSplitNonEmpty(t.Tags, ",") {
				if _, rm := drop[existing]; !rm {
					kept = append(kept, existing)
				}
			}
			t.Tags = strings.Join(kept, ", ")
		}
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (f *bgPipeDiffFakeQBServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	hashes := bgPipeDiffSplitNonEmpty(r.FormValue("hashes"), "|")
	for i := range hashes {
		hashes[i] = strings.ToLower(hashes[i])
	}
	sort.Strings(hashes)
	delFiles := strings.ToLower(strings.TrimSpace(r.FormValue("deleteFiles")))
	if delFiles == "" {
		delFiles = "false"
	}

	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, bgPipeDiffQBDeleteCall{
		Hashes:      hashes,
		DeleteFiles: delFiles,
	})
	for _, h := range hashes {
		delete(f.torrents, h)
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (f *bgPipeDiffFakeQBServer) handleAdd(w http.ResponseWriter, r *http.Request) {
	var torrentName, urls, tags, savePath string
	var rawTorrent []byte
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err == nil {
			urls = strings.TrimSpace(r.FormValue("urls"))
			tags = strings.TrimSpace(r.FormValue("tags"))
			savePath = strings.TrimSpace(r.FormValue("savepath"))
			if r.MultipartForm != nil {
				for _, fhs := range r.MultipartForm.File {
					if len(fhs) == 0 {
						continue
					}
					fh := fhs[0]
					if file, err := fh.Open(); err == nil {
						data, _ := io.ReadAll(io.LimitReader(file, 4<<20))
						_ = file.Close()
						rawTorrent = data
						if parsedName := bgPipeDiffExtractBencodeName(data); parsedName != "" {
							torrentName = parsedName
						} else {
							torrentName = fh.Filename
						}
						break
					}
				}
			}
		}
	} else {
		_ = r.ParseForm()
		urls = strings.TrimSpace(r.FormValue("urls"))
		tags = strings.TrimSpace(r.FormValue("tags"))
		savePath = strings.TrimSpace(r.FormValue("savepath"))
	}

	// Compute real BitTorrent info_hash when metainfo is provided so real Go
	// downloader.QBittorrent + TorrentBytesSubmitter AND Python V2 reconcile identically!
	var addedHash string
	var totalSize int64 = 1024
	if len(rawTorrent) > 0 {
		if insp, err := torrentmeta.Inspect(rawTorrent); err == nil {
			if insp.PrimaryHash != "" {
				addedHash = strings.ToLower(insp.PrimaryHash)
			}
			if insp.TotalSize > 0 {
				totalSize = insp.TotalSize
			}
		}
	}
	if addedHash == "" {
		sumInput := rawTorrent
		if len(sumInput) == 0 {
			sumInput = []byte(torrentName + "|" + urls)
		}
		hBytes := sha1.Sum(sumInput)
		addedHash = hex.EncodeToString(hBytes[:])
	}

	f.mu.Lock()
	f.addCalls = append(f.addCalls, bgPipeDiffQBAddCall{
		TorrentName: torrentName,
		URLs:        urls,
		Tags:        tags,
		SavePath:    savePath,
	})
	f.torrents[addedHash] = &bgPipeDiffQBTorrent{
		Hash:        addedHash,
		Name:        torrentName,
		Size:        totalSize,
		TotalSize:   totalSize,
		Completed:   0,
		Progress:    0,
		State:       "downloading",
		Tags:        tags,
		SavePath:    savePath,
		ContentPath: filepath.ToSlash(filepath.Join(filepath.FromSlash(savePath), torrentName)),
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("Ok."))
}

func bgPipeDiffSplitNonEmpty(raw, sep string) []string {
	var out []string
	for _, part := range strings.Split(raw, sep) {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ============================================================================
// Shared Local Fake Transmission RPC Server (RPC v17)
// ============================================================================

type bgPipeDiffTRFile struct {
	Name           string
	Length         int64
	BytesCompleted int64
	Wanted         bool
	Priority       int
}

type bgPipeDiffTRTorrent struct {
	ID          int
	HashString  string
	Name        string
	Labels      []string
	Status      int     // 0=stopped, 4=downloading, 6=seeding
	PercentDone float64 // 0..1
	TotalSize   int64
	DownloadDir string
	Files       []bgPipeDiffTRFile
}

type bgPipeDiffTRTagCall struct {
	Hashes []string `json:"hashes"`
	Labels []string `json:"labels"`
}

type bgPipeDiffTRDeleteCall struct {
	Hashes          []string `json:"hashes"`
	DeleteLocalData bool     `json:"delete_local_data"`
}

type bgPipeDiffFakeTRServer struct {
	server      *httptest.Server
	mu          sync.Mutex
	torrents    map[string]*bgPipeDiffTRTorrent
	byNumericID map[int]string
	tagCalls    []bgPipeDiffTRTagCall
	deleteCalls []bgPipeDiffTRDeleteCall
}

func newBGPipeDiffFakeTRServer() *bgPipeDiffFakeTRServer {
	f := &bgPipeDiffFakeTRServer{
		torrents:    make(map[string]*bgPipeDiffTRTorrent),
		byNumericID: make(map[int]string),
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *bgPipeDiffFakeTRServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *bgPipeDiffFakeTRServer) URL() string {
	return f.server.URL
}

func (f *bgPipeDiffFakeTRServer) RPCURL() string {
	return f.server.URL + "/transmission/rpc"
}

func (f *bgPipeDiffFakeTRServer) Reset(torrents []bgPipeDiffTRTorrent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.torrents = make(map[string]*bgPipeDiffTRTorrent, len(torrents))
	f.byNumericID = make(map[int]string, len(torrents))
	for i, t := range torrents {
		cp := t
		if cp.ID <= 0 {
			cp.ID = i + 1
		}
		cp.HashString = strings.ToLower(strings.TrimSpace(cp.HashString))
		cp.Labels = append([]string(nil), t.Labels...)
		cp.Files = append([]bgPipeDiffTRFile(nil), t.Files...)
		f.torrents[cp.HashString] = &cp
		f.byNumericID[cp.ID] = cp.HashString
	}
	f.tagCalls = nil
	f.deleteCalls = nil
}

func (f *bgPipeDiffFakeTRServer) Snapshot() ([]bgPipeDiffTRTagCall, []bgPipeDiffTRDeleteCall, map[string][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tags := append([]bgPipeDiffTRTagCall(nil), f.tagCalls...)
	dels := append([]bgPipeDiffTRDeleteCall(nil), f.deleteCalls...)
	remaining := make(map[string][]string, len(f.torrents))
	for h, t := range f.torrents {
		cp := append([]string(nil), t.Labels...)
		sort.Strings(cp)
		remaining[h] = cp
	}
	return tags, dels, remaining
}

func (f *bgPipeDiffFakeTRServer) resolveIDsLocked(raw any) []string {
	if raw == nil {
		return nil
	}
	var out []string
	addOne := func(v any) {
		switch x := v.(type) {
		case string:
			h := strings.ToLower(strings.TrimSpace(x))
			if h != "" {
				out = append(out, h)
			}
		case float64:
			if h, ok := f.byNumericID[int(x)]; ok {
				out = append(out, h)
			}
		case int:
			if h, ok := f.byNumericID[x]; ok {
				out = append(out, h)
			}
		}
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			addOne(item)
		}
	default:
		addOne(v)
	}
	return out
}

func (f *bgPipeDiffFakeTRServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Transmission-Session-Id") == "" {
		w.Header().Set("X-Transmission-Session-Id", "bg-parity-tr-sid")
		w.WriteHeader(http.StatusConflict)
		return
	}
	var req struct {
		Method    string         `json:"method"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch req.Method {
	case "session-get":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": "success",
			"arguments": map[string]any{
				"rpc-version":          17,
				"rpc-version-minimum":  14,
				"version":              "4.0.5",
				"download-dir":         "/downloads",
				"rename-partial-files": true,
			},
		})
	case "session-set", "torrent-start", "torrent-stop":
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
	case "torrent-get":
		f.handleTorrentGet(w, req.Arguments)
	case "torrent-set":
		f.handleTorrentSet(w, req.Arguments)
	case "torrent-remove":
		f.handleTorrentRemove(w, req.Arguments)
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "unrecognized method"})
	}
}

func (f *bgPipeDiffFakeTRServer) handleTorrentGet(w http.ResponseWriter, args map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	wantIDs := f.resolveIDsLocked(args["ids"])
	wantSet := make(map[string]struct{}, len(wantIDs))
	for _, h := range wantIDs {
		wantSet[h] = struct{}{}
	}
	keys := make([]string, 0, len(f.torrents))
	for k := range f.torrents {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if len(wantSet) > 0 {
			if _, ok := wantSet[k]; !ok {
				continue
			}
		}
		t := f.torrents[k]
		files := make([]map[string]any, 0, len(t.Files))
		stats := make([]map[string]any, 0, len(t.Files))
		priorities := make([]int, 0, len(t.Files))
		wanted := make([]int, 0, len(t.Files))
		for _, fl := range t.Files {
			files = append(files, map[string]any{
				"name":           fl.Name,
				"length":         fl.Length,
				"bytesCompleted": fl.BytesCompleted,
			})
			stats = append(stats, map[string]any{
				"wanted":         fl.Wanted,
				"priority":       fl.Priority,
				"bytesCompleted": fl.BytesCompleted,
			})
			priorities = append(priorities, fl.Priority)
			if fl.Wanted {
				wanted = append(wanted, 1)
			} else {
				wanted = append(wanted, 0)
			}
		}
		left := int64(0)
		if t.PercentDone < 1.0 {
			left = max(t.TotalSize-int64(float64(t.TotalSize)*t.PercentDone), int64(1))
		}
		out = append(out, map[string]any{
			"id":                 t.ID,
			"hashString":         t.HashString,
			"name":               t.Name,
			"labels":             append([]string(nil), t.Labels...),
			"status":             t.Status,
			"percentDone":        t.PercentDone,
			"totalSize":          t.TotalSize,
			"leftUntilDone":      left,
			"downloadDir":        t.DownloadDir,
			"doneDate":           1704067200,
			"addedDate":          1704067100,
			"activityDate":       1704067200,
			"rateDownload":       0,
			"rateUpload":         0,
			"eta":                0,
			"error":              0,
			"errorString":        "",
			"queuePosition":      0,
			"recheckProgress":    0,
			"peersGettingFromUs": 0,
			"peersSendingToUs":   0,
			"uploadRatio":        1.0,
			"uploadedEver":       t.TotalSize,
			"downloadedEver":     t.TotalSize,
			"trackers":           []any{},
			"trackerStats":       []any{},
			"trackerList":        "",
			"files":              files,
			"fileStats":          stats,
			"priorities":         priorities,
			"wanted":             wanted,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"result":    "success",
		"arguments": map[string]any{"torrents": out},
	})
}

func (f *bgPipeDiffFakeTRServer) handleTorrentSet(w http.ResponseWriter, args map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	hashes := f.resolveIDsLocked(args["ids"])
	sort.Strings(hashes)
	var labels []string
	if rawLabels, ok := args["labels"].([]any); ok {
		for _, item := range rawLabels {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					labels = append(labels, trimmed)
				}
			}
		}
	}
	sort.Strings(labels)
	if len(hashes) > 0 && len(labels) > 0 {
		f.tagCalls = append(f.tagCalls, bgPipeDiffTRTagCall{Hashes: hashes, Labels: labels})
		for _, h := range hashes {
			if t, ok := f.torrents[h]; ok {
				t.Labels = append([]string(nil), labels...)
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
}

func (f *bgPipeDiffFakeTRServer) handleTorrentRemove(w http.ResponseWriter, args map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	hashes := f.resolveIDsLocked(args["ids"])
	sort.Strings(hashes)
	delLocal, _ := args["delete-local-data"].(bool)
	f.deleteCalls = append(f.deleteCalls, bgPipeDiffTRDeleteCall{
		Hashes:          hashes,
		DeleteLocalData: delLocal,
	})
	for _, h := range hashes {
		if t, ok := f.torrents[h]; ok {
			delete(f.byNumericID, t.ID)
			delete(f.torrents, h)
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
}

// ============================================================================
// Shared Local Fake RSS XML + .torrent Server
// ============================================================================

type bgPipeDiffRSSFeedItem struct {
	ID          string
	Title       string
	Description string
	Size        int64
	PubDateRFC  string
	TorrentName string
}

type bgPipeDiffFakeRSSServer struct {
	server   *httptest.Server
	site1    []bgPipeDiffRSSFeedItem
	site2    []bgPipeDiffRSSFeedItem
	torrents map[string][]byte
}

func newBGPipeDiffFakeRSSServer(site1, site2 []bgPipeDiffRSSFeedItem) *bgPipeDiffFakeRSSServer {
	s := &bgPipeDiffFakeRSSServer{
		site1:    site1,
		site2:    site2,
		torrents: make(map[string][]byte, len(site1)+len(site2)),
	}
	for _, item := range append(append([]bgPipeDiffRSSFeedItem(nil), site1...), site2...) {
		tName := item.TorrentName
		if tName == "" {
			tName = item.Title
		}
		raw, _ := bgPipeDiffMakeTorrentBytes(tName, max(item.Size, 1024))
		s.torrents[item.ID] = raw
	}
	s.server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *bgPipeDiffFakeRSSServer) Close() {
	if s != nil && s.server != nil {
		s.server.Close()
	}
}

func (s *bgPipeDiffFakeRSSServer) URL() string {
	return s.server.URL
}

func (s *bgPipeDiffFakeRSSServer) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/rss/site1.xml":
		s.writeRSS(w, "SiteAlpha", s.site1)
	case r.URL.Path == "/rss/site2.xml":
		s.writeRSS(w, "SiteBeta", s.site2)
	case strings.HasPrefix(r.URL.Path, "/torrents/") && strings.HasSuffix(r.URL.Path, ".torrent"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/torrents/"), ".torrent")
		data, ok := s.torrents[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

func (s *bgPipeDiffFakeRSSServer) writeRSS(w http.ResponseWriter, title string, items []bgPipeDiffRSSFeedItem) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0"><channel><title>` + title + `</title><link>` + s.server.URL + `</link><description>Parity RSS</description>`)
	for _, it := range items {
		dlURL := fmt.Sprintf("%s/torrents/%s.torrent", s.server.URL, it.ID)
		detailURL := fmt.Sprintf("%s/details.php?id=%s", s.server.URL, it.ID)
		b.WriteString("<item>")
		b.WriteString("<title><![CDATA[" + it.Title + "]]></title>")
		b.WriteString("<description><![CDATA[" + it.Description + "]]></description>")
		b.WriteString("<link>" + detailURL + "</link>")
		b.WriteString(`<guid isPermaLink="false">` + it.ID + `</guid>`)
		b.WriteString(fmt.Sprintf(`<enclosure url="%s" length="%d" type="application/x-bittorrent"/>`, dlURL, it.Size))
		if it.PubDateRFC != "" {
			b.WriteString("<pubDate>" + it.PubDateRFC + "</pubDate>")
		}
		b.WriteString("</item>")
	}
	b.WriteString("</channel></rss>")
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

// ============================================================================
// Python V2 Subprocess Runner Helper
// ============================================================================

type bgPipeDiffProbeEnvelope struct {
	OK            bool            `json:"ok"`
	Error         string          `json:"error,omitempty"`
	Traceback     string          `json:"traceback,omitempty"`
	V2Version     string          `json:"v2_version,omitempty"`
	PythonVersion string          `json:"python_version,omitempty"`
	Flow          string          `json:"flow,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
}

func bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python string, payload any) (bgPipeDiffProbeEnvelope, error) {
	py, err := resolveV2Python(v2Root, v2Python)
	if err != nil {
		return bgPipeDiffProbeEnvelope{}, fmt.Errorf("resolve python for v2 root %s: %w", v2Root, err)
	}
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_bg_pipelines.py")
	rawIn, err := json.Marshal(payload)
	if err != nil {
		return bgPipeDiffProbeEnvelope{}, fmt.Errorf("marshal probe payload: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(rawIn)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	var env bgPipeDiffProbeEnvelope
	if stdout.Len() > 0 {
		if uerr := json.Unmarshal(stdout.Bytes(), &env); uerr != nil {
			return bgPipeDiffProbeEnvelope{}, fmt.Errorf("parse probe output failed (%v): stdout=%s stderr=%s", uerr, stdout.String(), stderr.String())
		}
	}
	if runErr != nil || !env.OK {
		return env, fmt.Errorf("probe_bg_pipelines.py failed: err=%v probe_err=%s tb=%s stderr=%s", runErr, env.Error, env.Traceback, stderr.String())
	}
	return env, nil
}

func bgPipeDiffSnapshotDirTree(root string) map[string]string {
	out := make(map[string]string)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}
		out[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	return out
}

func bgPipeDiffWriteFile(root, rel, content string) error {
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

func bgPipeDiffRecordCheck(stats *APIDiffStats, addResult func(domain, item string, ok bool, detail string), item string, ok bool, detail string) {
	stats.Total++
	if ok {
		stats.Passed++
	} else {
		stats.Failed++
	}
	if addResult != nil {
		addResult(stats.Domain, item, ok, detail)
	}
}

// ============================================================================
// FLOW 1: Download-Completed Auto-Transfer (`diff_bg_download_transfer`)
// Executes the REAL production pipeline wired in internal/app/app.go:
//   app.NewDownloadDeleteLinkageRuntime (loadDownloadRuntime -> *downloader.QBittorrent + *downloader.Transmission)
//   -> downloadflow.NewReconciliationHandler
//   -> organizationflow.NewPlanningService
//   -> organizationflow.NewHandler (organizer.ExecuteWithinSourceRoot + organization.FinalizeLocalVideoTransfer + finalizeBatchTorrent)
// ============================================================================

type bgPipeDiffTransferHistoryView struct {
	SrcRel       string `json:"src_rel"`
	DestRel      string `json:"dest_rel"`
	Mode         string `json:"mode"`
	Type         string `json:"type"`
	Title        string `json:"title"`
	Year         string `json:"year"`
	Seasons      string `json:"seasons"`
	Episodes     string `json:"episodes"`
	DownloadHash string `json:"download_hash"`
	Status       bool   `json:"status"`
}

type bgPipeDiffTransferResult struct {
	LibraryFiles    map[string]string               `json:"library_files"`
	DownloadFiles   map[string]string               `json:"download_files"`
	TransferHistory []bgPipeDiffTransferHistoryView `json:"transfer_history"`
	QBTaggedHashes  []string                        `json:"qb_tagged_hashes"`
	TRTaggedHashes  []string                        `json:"tr_tagged_hashes"`
	TRDeleteCalls   []bgPipeDiffTRDeleteCall        `json:"tr_delete_calls"`
}

const (
	bgPipeDiffQBDownloaderID = "12e2fe2b-2ed7-4c6a-b5ba-1c1c0f7a3ad8"
	bgPipeDiffTRDownloaderID = "58b08ab7-c5c1-43da-82af-16d3a3f4912e"

	bgPipeDiffHashMovie      = "1111111111111111111111111111111111111111"
	bgPipeDiffHashTV         = "2222222222222222222222222222222222222222"
	bgPipeDiffHashMultiPart  = "3333333333333333333333333333333333333333"
	bgPipeDiffHashTagged     = "4444444444444444444444444444444444444444"
	bgPipeDiffHashAlreadyHis = "5555555555555555555555555555555555555555"
	bgPipeDiffHashWashLatest = "6666666666666666666666666666666666666666"
	bgPipeDiffHashIncomplete = "7777777777777777777777777777777777777777"
	bgPipeDiffHashOutsideDir = "8888888888888888888888888888888888888888"

	bgPipeDiffHashTRMovie      = "9111111111111111111111111111111111111111"
	bgPipeDiffHashTRTV         = "9222222222222222222222222222222222222222"
	bgPipeDiffHashTRTagged     = "9333333333333333333333333333333333333333"
	bgPipeDiffHashTRIncomplete = "9444444444444444444444444444444444444444"
	bgPipeDiffHashTRMove       = "9555555555555555555555555555555555555555"
)

type bgPipeDiffTransferSeedIntent struct {
	DownloaderID string
	Hash         string
	Media        organization.MediaContext
	Episodes     []organization.Episode
}

type bgPipeDiffTransferScenario struct {
	dlRoot       string
	libRoot      string
	outsideRoot  string
	qbTorrents   []bgPipeDiffQBTorrent
	qbFiles      map[string][]bgPipeDiffQBFile
	trTorrents   []bgPipeDiffTRTorrent
	mediaCatalog []map[string]any
	seedDLHist   []map[string]any
	seedTRHist   []map[string]any
	dirsV2       []map[string]any
	dirsGo       []downloadconfig.Directory
	goIntents    []bgPipeDiffTransferSeedIntent
}

func bgPipeDiffSetupTransferScenario(baseDir string) (bgPipeDiffTransferScenario, error) {
	dlRoot := filepath.Join(baseDir, "downloads")
	libRoot := filepath.Join(baseDir, "library")
	outsideRoot := filepath.Join(baseDir, "outside")
	dlWashRoot := filepath.Join(dlRoot, "wash")
	dlMoveRoot := filepath.Join(dlRoot, "move")

	for _, d := range []string{dlRoot, libRoot, outsideRoot, dlWashRoot, dlMoveRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return bgPipeDiffTransferScenario{}, err
		}
	}

	// Seed source files on disk (qBittorrent + Transmission)
	seedDownloadFiles := map[string]string{
		"Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv":  "movie-4k-inception",
		"Three.Body.S01E05.1080p.WEB-DL.mkv":            "tv-threebody-s01e05",
		"Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv": "titanic-cd1-bytes",
		"Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv": "titanic-cd2-bytes",
		"AlreadyTagged.2022.1080p.mkv":                  "already-tagged-bytes",
		"AlreadyInHistory.2021.1080p.mkv":               "already-history-bytes",
		"wash/Dune.2021.2160p.WEB-DL.mkv":               "dune-4k-wash-bytes",
		"Incomplete.2024.1080p.mkv":                     "incomplete-bytes",
		"Interstellar.2014.1080p.BluRay.x264.mkv":       "tr-movie-interstellar",
		"Dark.S01E01.1080p.WEB-DL.mkv":                  "tr-tv-dark-s01e01",
		"TRAlreadyTagged.2023.1080p.mkv":                "tr-already-tagged-bytes",
		"TRIncomplete.2024.1080p.mkv":                   "tr-incomplete-bytes",
		"move/Arrival.2016.1080p.BluRay.mkv":            "tr-move-arrival-bytes",
	}
	for rel, body := range seedDownloadFiles {
		if err := bgPipeDiffWriteFile(dlRoot, rel, body); err != nil {
			return bgPipeDiffTransferScenario{}, err
		}
	}
	if err := bgPipeDiffWriteFile(outsideRoot, "OutsideDir.2024.1080p.mkv", "outside-bytes"); err != nil {
		return bgPipeDiffTransferScenario{}, err
	}

	// Pre-seed existing library files for wash/latest replacement scenario
	seedLibraryFiles := map[string]string{
		"Dune (2021)/Dune (2021) - 1080p.mkv":     "old-dune-1080p",
		"Dune (2021)/Dune (2021) - 1080p.chs.srt": "keep-dune-sub",
		"Dune (2021)/Dune (2021) - 1080p.nfo":     "<movie>Dune</movie>",
	}
	for rel, body := range seedLibraryFiles {
		if err := bgPipeDiffWriteFile(libRoot, rel, body); err != nil {
			return bgPipeDiffTransferScenario{}, err
		}
	}

	p := func(root, rel string) string {
		return filepath.ToSlash(filepath.Join(root, filepath.FromSlash(rel)))
	}
	dlPosix := filepath.ToSlash(dlRoot)
	dlWashPosix := filepath.ToSlash(dlWashRoot)
	dlMovePosix := filepath.ToSlash(dlMoveRoot)
	libPosix := filepath.ToSlash(libRoot)
	outPosix := filepath.ToSlash(outsideRoot)

	sz := func(rel string) int64 { return int64(len(seedDownloadFiles[rel])) }

	qbTorrents := []bgPipeDiffQBTorrent{
		{
			Hash: bgPipeDiffHashMovie, Name: "Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv",
			Size: sz("Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"), TotalSize: sz("Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"),
			Completed: sz("Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"),
		},
		{
			Hash: bgPipeDiffHashTV, Name: "Three.Body.S01E05.1080p.WEB-DL.mkv",
			Size: sz("Three.Body.S01E05.1080p.WEB-DL.mkv"), TotalSize: sz("Three.Body.S01E05.1080p.WEB-DL.mkv"),
			Completed: sz("Three.Body.S01E05.1080p.WEB-DL.mkv"), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Three.Body.S01E05.1080p.WEB-DL.mkv"),
		},
		{
			Hash: bgPipeDiffHashMultiPart, Name: "Titanic.1997.Multi",
			Size:      sz("Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv") + sz("Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv"),
			TotalSize: sz("Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv") + sz("Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv"),
			Completed: sz("Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv") + sz("Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv"),
			Progress:  1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Titanic.1997.Multi"),
		},
		{
			Hash: bgPipeDiffHashTagged, Name: "AlreadyTagged.2022.1080p.mkv",
			Size: sz("AlreadyTagged.2022.1080p.mkv"), TotalSize: sz("AlreadyTagged.2022.1080p.mkv"),
			Completed: sz("AlreadyTagged.2022.1080p.mkv"), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT, 已整理", SavePath: dlPosix, ContentPath: p(dlRoot, "AlreadyTagged.2022.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashAlreadyHis, Name: "AlreadyInHistory.2021.1080p.mkv",
			Size: sz("AlreadyInHistory.2021.1080p.mkv"), TotalSize: sz("AlreadyInHistory.2021.1080p.mkv"),
			Completed: sz("AlreadyInHistory.2021.1080p.mkv"), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "AlreadyInHistory.2021.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashWashLatest, Name: "Dune.2021.2160p.WEB-DL.mkv",
			Size: sz("wash/Dune.2021.2160p.WEB-DL.mkv"), TotalSize: sz("wash/Dune.2021.2160p.WEB-DL.mkv"),
			Completed: sz("wash/Dune.2021.2160p.WEB-DL.mkv"), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlWashPosix, ContentPath: p(dlRoot, "wash/Dune.2021.2160p.WEB-DL.mkv"),
		},
		{
			Hash: bgPipeDiffHashIncomplete, Name: "Incomplete.2024.1080p.mkv",
			Size: 100, TotalSize: 100, Completed: 40, Progress: 0.4, State: "downloading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Incomplete.2024.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashOutsideDir, Name: "OutsideDir.2024.1080p.mkv",
			Size: int64(len("outside-bytes")), TotalSize: int64(len("outside-bytes")),
			Completed: int64(len("outside-bytes")), Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: outPosix, ContentPath: p(outsideRoot, "OutsideDir.2024.1080p.mkv"),
		},
	}

	qbFiles := map[string][]bgPipeDiffQBFile{
		bgPipeDiffHashMovie: {
			{Index: 0, Name: "Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv", Size: sz("Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashTV: {
			{Index: 0, Name: "Three.Body.S01E05.1080p.WEB-DL.mkv", Size: sz("Three.Body.S01E05.1080p.WEB-DL.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashMultiPart: {
			{Index: 0, Name: "Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv", Size: sz("Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv"), Priority: 1, Progress: 1.0},
			{Index: 1, Name: "Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv", Size: sz("Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashTagged: {
			{Index: 0, Name: "AlreadyTagged.2022.1080p.mkv", Size: sz("AlreadyTagged.2022.1080p.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashAlreadyHis: {
			{Index: 0, Name: "AlreadyInHistory.2021.1080p.mkv", Size: sz("AlreadyInHistory.2021.1080p.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashWashLatest: {
			{Index: 0, Name: "Dune.2021.2160p.WEB-DL.mkv", Size: sz("wash/Dune.2021.2160p.WEB-DL.mkv"), Priority: 1, Progress: 1.0},
		},
		bgPipeDiffHashIncomplete: {
			{Index: 0, Name: "Incomplete.2024.1080p.mkv", Size: 100, Priority: 1, Progress: 0.4},
		},
		bgPipeDiffHashOutsideDir: {
			{Index: 0, Name: "OutsideDir.2024.1080p.mkv", Size: int64(len("outside-bytes")), Priority: 1, Progress: 1.0},
		},
	}

	trTorrents := []bgPipeDiffTRTorrent{
		{
			ID: 1, HashString: bgPipeDiffHashTRMovie, Name: "Interstellar.2014.1080p.BluRay.x264.mkv",
			Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0,
			TotalSize: sz("Interstellar.2014.1080p.BluRay.x264.mkv"), DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{{
				Name:   "Interstellar.2014.1080p.BluRay.x264.mkv",
				Length: sz("Interstellar.2014.1080p.BluRay.x264.mkv"), BytesCompleted: sz("Interstellar.2014.1080p.BluRay.x264.mkv"),
				Wanted: true, Priority: 0,
			}},
		},
		{
			ID: 2, HashString: bgPipeDiffHashTRTV, Name: "Dark.S01E01.1080p.WEB-DL.mkv",
			Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0,
			TotalSize: sz("Dark.S01E01.1080p.WEB-DL.mkv"), DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{{
				Name:   "Dark.S01E01.1080p.WEB-DL.mkv",
				Length: sz("Dark.S01E01.1080p.WEB-DL.mkv"), BytesCompleted: sz("Dark.S01E01.1080p.WEB-DL.mkv"),
				Wanted: true, Priority: 0,
			}},
		},
		{
			ID: 3, HashString: bgPipeDiffHashTRTagged, Name: "TRAlreadyTagged.2023.1080p.mkv",
			Labels: []string{"MOVIEPILOT", "已整理"}, Status: 6, PercentDone: 1.0,
			TotalSize: sz("TRAlreadyTagged.2023.1080p.mkv"), DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{{
				Name:   "TRAlreadyTagged.2023.1080p.mkv",
				Length: sz("TRAlreadyTagged.2023.1080p.mkv"), BytesCompleted: sz("TRAlreadyTagged.2023.1080p.mkv"),
				Wanted: true, Priority: 0,
			}},
		},
		{
			ID: 4, HashString: bgPipeDiffHashTRIncomplete, Name: "TRIncomplete.2024.1080p.mkv",
			Labels: []string{"MOVIEPILOT"}, Status: 4, PercentDone: 0.5,
			TotalSize: 100, DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{{
				Name: "TRIncomplete.2024.1080p.mkv", Length: 100, BytesCompleted: 50, Wanted: true, Priority: 0,
			}},
		},
		{
			ID: 5, HashString: bgPipeDiffHashTRMove, Name: "Arrival.2016.1080p.BluRay.mkv",
			Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0,
			TotalSize: sz("move/Arrival.2016.1080p.BluRay.mkv"), DownloadDir: dlMovePosix,
			Files: []bgPipeDiffTRFile{{
				Name:   "Arrival.2016.1080p.BluRay.mkv",
				Length: sz("move/Arrival.2016.1080p.BluRay.mkv"), BytesCompleted: sz("move/Arrival.2016.1080p.BluRay.mkv"),
				Wanted: true, Priority: 0,
			}},
		},
	}

	mediaCatalog := []map[string]any{
		{"type": "电影", "title": "Inception", "original_title": "Inception", "year": "2010", "tmdbid": 27205, "names": []string{"Inception", "盗梦空间"}},
		{"type": "电视剧", "title": "三体", "original_title": "Three-Body", "year": "2023", "tmdbid": 154516, "names": []string{"Three Body", "三体"}},
		{"type": "电影", "title": "Titanic", "original_title": "Titanic", "year": "1997", "tmdbid": 597, "names": []string{"Titanic"}},
		{"type": "电影", "title": "Dune", "original_title": "Dune", "year": "2021", "tmdbid": 438631, "names": []string{"Dune", "沙丘"}},
		{"type": "电影", "title": "AlreadyInHistory", "original_title": "AlreadyInHistory", "year": "2021", "tmdbid": 90001, "names": []string{"AlreadyInHistory"}},
		{"type": "电影", "title": "Interstellar", "original_title": "Interstellar", "year": "2014", "tmdbid": 157336, "names": []string{"Interstellar", "星际穿越"}},
		{"type": "电视剧", "title": "暗黑", "original_title": "Dark", "year": "2017", "tmdbid": 70523, "names": []string{"Dark", "暗黑"}},
		{"type": "电影", "title": "Arrival", "original_title": "Arrival", "year": "2016", "tmdbid": 329865, "names": []string{"Arrival", "降临"}},
	}

	seedDLHist := []map[string]any{
		{"path": p(dlRoot, "Three.Body.S01E05.1080p.WEB-DL.mkv"), "type": "电视剧", "title": "三体", "year": "2023", "tmdbid": 154516, "downloader": "qBittorrent", "download_hash": bgPipeDiffHashTV, "torrent_name": "Three.Body.S01E05.1080p.WEB-DL.mkv"},
		{"path": p(dlRoot, "Dark.S01E01.1080p.WEB-DL.mkv"), "type": "电视剧", "title": "暗黑", "year": "2017", "tmdbid": 70523, "downloader": "Transmission", "download_hash": bgPipeDiffHashTRTV, "torrent_name": "Dark.S01E01.1080p.WEB-DL.mkv"},
	}
	seedTRHist := []map[string]any{
		{"src": p(dlRoot, "AlreadyInHistory.2021.1080p.mkv"), "dest": p(libRoot, "AlreadyInHistory (2021)/AlreadyInHistory (2021) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "AlreadyInHistory", "year": "2021", "tmdbid": 90001, "download_hash": bgPipeDiffHashAlreadyHis, "status": true},
	}

	dirsV2 := []map[string]any{
		{
			"name": "wash-dir", "storage": "local", "download_path": dlWashPosix, "priority": 1,
			"monitor_type": "downloader", "transfer_type": "copy", "overwrite_mode": "latest",
			"library_storage": "local", "library_path": libPosix,
			"renaming": true, "scraping": false, "notify": false,
			"library_type_folder": false, "library_category_folder": false,
		},
		{
			"name": "move-dir", "storage": "local", "download_path": dlMovePosix, "priority": 2,
			"monitor_type": "downloader", "transfer_type": "move", "overwrite_mode": "never",
			"library_storage": "local", "library_path": libPosix,
			"renaming": true, "scraping": false, "notify": false,
			"library_type_folder": false, "library_category_folder": false,
		},
		{
			"name": "main-dir", "storage": "local", "download_path": dlPosix, "priority": 3,
			"monitor_type": "downloader", "transfer_type": "copy", "overwrite_mode": "never",
			"library_storage": "local", "library_path": libPosix,
			"renaming": true, "scraping": false, "notify": false,
			"library_type_folder": false, "library_category_folder": false,
		},
	}
	dirsGo := []downloadconfig.Directory{
		{
			Name: bgPipeDiffStrPtr("wash-dir"), Storage: bgPipeDiffStrPtr("local"), DownloadPath: bgPipeDiffStrPtr(dlWashPosix),
			Priority: bgPipeDiffIntPtr(1), MonitorType: bgPipeDiffStrPtr("downloader"),
			TransferType: bgPipeDiffStrPtr("copy"), OverwriteMode: bgPipeDiffStrPtr("latest"),
			LibraryStorage: bgPipeDiffStrPtr("local"), LibraryPath: bgPipeDiffStrPtr(libPosix),
			Renaming: bgPipeDiffBoolPtr(true), Scraping: bgPipeDiffBoolPtr(false), Notify: bgPipeDiffBoolPtr(false),
			LibraryTypeFolder: bgPipeDiffBoolPtr(false), LibraryCategoryFolder: bgPipeDiffBoolPtr(false),
		},
		{
			Name: bgPipeDiffStrPtr("move-dir"), Storage: bgPipeDiffStrPtr("local"), DownloadPath: bgPipeDiffStrPtr(dlMovePosix),
			Priority: bgPipeDiffIntPtr(2), MonitorType: bgPipeDiffStrPtr("downloader"),
			TransferType: bgPipeDiffStrPtr("move"), OverwriteMode: bgPipeDiffStrPtr("never"),
			LibraryStorage: bgPipeDiffStrPtr("local"), LibraryPath: bgPipeDiffStrPtr(libPosix),
			Renaming: bgPipeDiffBoolPtr(true), Scraping: bgPipeDiffBoolPtr(false), Notify: bgPipeDiffBoolPtr(false),
			LibraryTypeFolder: bgPipeDiffBoolPtr(false), LibraryCategoryFolder: bgPipeDiffBoolPtr(false),
		},
		{
			Name: bgPipeDiffStrPtr("main-dir"), Storage: bgPipeDiffStrPtr("local"), DownloadPath: bgPipeDiffStrPtr(dlPosix),
			Priority: bgPipeDiffIntPtr(3), MonitorType: bgPipeDiffStrPtr("downloader"),
			TransferType: bgPipeDiffStrPtr("copy"), OverwriteMode: bgPipeDiffStrPtr("never"),
			LibraryStorage: bgPipeDiffStrPtr("local"), LibraryPath: bgPipeDiffStrPtr(libPosix),
			Renaming: bgPipeDiffBoolPtr(true), Scraping: bgPipeDiffBoolPtr(false), Notify: bgPipeDiffBoolPtr(false),
			LibraryTypeFolder: bgPipeDiffBoolPtr(false), LibraryCategoryFolder: bgPipeDiffBoolPtr(false),
		},
	}

	goIntents := []bgPipeDiffTransferSeedIntent{
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashMovie, Media: organization.MediaContext{Source: "themoviedb", MediaID: "27205", TitleYear: "Inception (2010)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashTV, Media: organization.MediaContext{Source: "themoviedb", MediaID: "154516", TitleYear: "三体 (2023)", MediaType: "电视剧"}, Episodes: []organization.Episode{{Season: 1, Episode: 5}}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashMultiPart, Media: organization.MediaContext{Source: "themoviedb", MediaID: "597", TitleYear: "Titanic (1997)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashTagged, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90002", TitleYear: "AlreadyTagged (2022)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashAlreadyHis, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90001", TitleYear: "AlreadyInHistory (2021)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashWashLatest, Media: organization.MediaContext{Source: "themoviedb", MediaID: "438631", TitleYear: "Dune (2021)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashIncomplete, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90003", TitleYear: "Incomplete (2024)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffQBDownloaderID, Hash: bgPipeDiffHashOutsideDir, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90004", TitleYear: "OutsideDir (2024)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffTRDownloaderID, Hash: bgPipeDiffHashTRMovie, Media: organization.MediaContext{Source: "themoviedb", MediaID: "157336", TitleYear: "Interstellar (2014)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffTRDownloaderID, Hash: bgPipeDiffHashTRTV, Media: organization.MediaContext{Source: "themoviedb", MediaID: "70523", TitleYear: "暗黑 (2017)", MediaType: "电视剧"}, Episodes: []organization.Episode{{Season: 1, Episode: 1}}},
		{DownloaderID: bgPipeDiffTRDownloaderID, Hash: bgPipeDiffHashTRTagged, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90005", TitleYear: "TRAlreadyTagged (2023)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffTRDownloaderID, Hash: bgPipeDiffHashTRIncomplete, Media: organization.MediaContext{Source: "themoviedb", MediaID: "90006", TitleYear: "TRIncomplete (2024)", MediaType: "电影"}},
		{DownloaderID: bgPipeDiffTRDownloaderID, Hash: bgPipeDiffHashTRMove, Media: organization.MediaContext{Source: "themoviedb", MediaID: "329865", TitleYear: "Arrival (2016)", MediaType: "电影"}},
	}

	return bgPipeDiffTransferScenario{
		dlRoot: dlRoot, libRoot: libRoot, outsideRoot: outsideRoot,
		qbTorrents: qbTorrents, qbFiles: qbFiles, trTorrents: trTorrents,
		mediaCatalog: mediaCatalog, seedDLHist: seedDLHist, seedTRHist: seedTRHist,
		dirsV2: dirsV2, dirsGo: dirsGo, goIntents: goIntents,
	}, nil
}

// bgPipeDiffRealOrgStore implements the exact production store interfaces for
// downloadflow.ReconciliationHandler, organizationflow.PlanningService, and
// organizationflow.Handler without any duplicate business logic.
type bgPipeDiffRealOrgStore struct {
	mu           sync.Mutex
	dirs         []downloadconfig.Directory
	intents      map[uuid.UUID]downloader.Intent
	targets      []downloader.ReconciliationTarget
	downloaderBy map[uuid.UUID]string
	successIn    map[uuid.UUID]organization.SuccessInput
	batches      map[uuid.UUID]*database.OrganizationBatch
	batchByInt   map[uuid.UUID]uuid.UUID
	filesByBatch map[uuid.UUID][]*database.OrganizationFile
	snapshots    map[uuid.UUID][]organization.SuccessSnapshot
	seededHist   []bgPipeDiffTransferHistoryView
	nextFileID   int64
	dlRoot       string
	libRoot      string
}

func newBGPipeDiffRealOrgStore(sc bgPipeDiffTransferScenario, baseTime time.Time) *bgPipeDiffRealOrgStore {
	s := &bgPipeDiffRealOrgStore{
		dirs:         sc.dirsGo,
		intents:      make(map[uuid.UUID]downloader.Intent, len(sc.goIntents)),
		downloaderBy: make(map[uuid.UUID]string, len(sc.goIntents)),
		successIn:    make(map[uuid.UUID]organization.SuccessInput, len(sc.goIntents)),
		batches:      make(map[uuid.UUID]*database.OrganizationBatch),
		batchByInt:   make(map[uuid.UUID]uuid.UUID),
		filesByBatch: make(map[uuid.UUID][]*database.OrganizationFile),
		snapshots:    make(map[uuid.UUID][]organization.SuccessSnapshot),
		dlRoot:       sc.dlRoot,
		libRoot:      sc.libRoot,
	}
	for i, seed := range sc.goIntents {
		intentID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed.DownloaderID+":"+seed.Hash))
		label := fmt.Sprintf("mp-%032x", i+1)
		updated := baseTime.Add(time.Duration(i) * time.Second).UTC()
		s.intents[intentID] = downloader.Intent{
			ID:          intentID,
			Label:       label,
			State:       downloader.IntentDownloading,
			TorrentHash: seed.Hash,
		}
		s.downloaderBy[intentID] = seed.DownloaderID
		s.targets = append(s.targets, downloader.ReconciliationTarget{
			ID:           intentID,
			Username:     "admin",
			DownloaderID: seed.DownloaderID,
			State:        downloader.IntentDownloading,
			TorrentHash:  seed.Hash,
			UpdatedAt:    updated,
		})
		s.successIn[intentID] = organization.SuccessInput{
			IntentID:   intentID,
			Version:    organization.CurrentSuccessVersion,
			Username:   "admin",
			Background: true,
			Media:      seed.Media,
			Episodes:   seed.Episodes,
		}
	}
	// Seed pre-existing successful transfer history row (AlreadyInHistory).
	s.seededHist = []bgPipeDiffTransferHistoryView{{
		SrcRel:       "AlreadyInHistory.2021.1080p.mkv",
		DestRel:      "AlreadyInHistory (2021)/AlreadyInHistory (2021) - 1080p.mkv",
		Mode:         "copy",
		Type:         "电影",
		Title:        "AlreadyInHistory",
		Year:         "2021",
		DownloadHash: bgPipeDiffHashAlreadyHis,
		Status:       true,
	}}
	return s
}

func (s *bgPipeDiffRealOrgStore) ListDownloadReconciliationTargets(
	_ context.Context,
	cutoff time.Time,
	afterUpdatedAt time.Time,
	afterID uuid.UUID,
	limit int,
) ([]downloader.ReconciliationTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]downloader.ReconciliationTarget, 0, len(s.targets))
	for _, t := range s.targets {
		if t.UpdatedAt.After(cutoff) {
			continue
		}
		if !afterUpdatedAt.IsZero() {
			if t.UpdatedAt.Before(afterUpdatedAt) || (t.UpdatedAt.Equal(afterUpdatedAt) && t.ID.String() <= afterID.String()) {
				continue
			}
		}
		out = append(out, t)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *bgPipeDiffRealOrgStore) CompareAndSwapDownloadIntent(
	_ context.Context,
	_ string,
	id uuid.UUID,
	fromStates []downloader.IntentState,
	next downloader.IntentState,
	torrentHash string,
) (downloader.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.intents[id]
	if !ok {
		return downloader.Intent{}, database.ErrDownloadIntentNotFound
	}
	matched := false
	for _, st := range fromStates {
		if intent.State == st {
			matched = true
			break
		}
	}
	if !matched {
		return downloader.Intent{}, database.ErrDownloadIntentStateConflict
	}
	intent.State = next
	if torrentHash != "" {
		intent.TorrentHash = torrentHash
	}
	s.intents[id] = intent
	for i := range s.targets {
		if s.targets[i].ID == id {
			s.targets[i].State = next
		}
	}
	return intent, nil
}

func (s *bgPipeDiffRealOrgStore) TransitionSubscriptionEpisodesByIntent(context.Context, string, uuid.UUID, []subscription.SubscriptionEpisodeState, subscription.SubscriptionEpisodeState) (int64, error) {
	return 0, nil
}

func (s *bgPipeDiffRealOrgStore) CompareAndSwapSubscriptionStateByIntent(context.Context, string, uuid.UUID, subscription.State, subscription.State) error {
	return nil
}

func (s *bgPipeDiffRealOrgStore) RecoverSubscriptionDownloadIntent(context.Context, string, uuid.UUID, []downloader.IntentState, *time.Time) error {
	return nil
}

func (s *bgPipeDiffRealOrgStore) GetDownloadIntent(_ context.Context, _ string, id uuid.UUID) (downloader.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.intents[id]
	if !ok {
		return downloader.Intent{}, database.ErrDownloadIntentNotFound
	}
	return intent, nil
}

func (s *bgPipeDiffRealOrgStore) GetDownloadIntentSuccessInput(_ context.Context, _ string, id uuid.UUID) (organization.SuccessInput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, ok := s.successIn[id]
	if !ok {
		return organization.SuccessInput{}, errors.New("success input not found")
	}
	return in.Clone(), nil
}

func (s *bgPipeDiffRealOrgStore) GetSetting(_ context.Context, key string, target any) (bool, error) {
	if key != "Directories" {
		return false, nil
	}
	dirsPtr, ok := target.(*[]downloadconfig.Directory)
	if !ok {
		return false, errors.New("unexpected setting target")
	}
	*dirsPtr = append([]downloadconfig.Directory(nil), s.dirs...)
	return true, nil
}

func (s *bgPipeDiffRealOrgStore) HasSuccessfulTransferSource(_ context.Context, sourcePath string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rel, err := filepath.Rel(s.dlRoot, filepath.Clean(filepath.FromSlash(sourcePath)))
	if err == nil {
		relPosix := filepath.ToSlash(rel)
		for _, seeded := range s.seededHist {
			if seeded.Status && strings.EqualFold(seeded.SrcRel, relPosix) {
				return true, nil
			}
		}
	}
	norm := filepath.ToSlash(filepath.Clean(filepath.FromSlash(sourcePath)))
	for _, files := range s.filesByBatch {
		for _, f := range files {
			if f.State == database.OrganizationFileCompleted &&
				strings.EqualFold(filepath.ToSlash(filepath.Clean(f.SourcePath)), norm) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s *bgPipeDiffRealOrgStore) CreateOrganizationBatch(
	_ context.Context,
	_ string,
	intentID uuid.UUID,
	sourceRoot string,
	plan organizer.Plan,
	snapshots []organization.SuccessSnapshot,
) (database.OrganizationBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existingID, ok := s.batchByInt[intentID]; ok {
		return *s.batches[existingID], nil
	}
	batchID := uuid.NewSHA1(intentID, []byte(plan.ID))
	batch := &database.OrganizationBatch{
		ID:         batchID,
		IntentID:   intentID,
		State:      database.OrganizationBatchPlanned,
		SourceRoot: sourceRoot,
		Plan:       plan,
	}
	s.batches[batchID] = batch
	s.batchByInt[intentID] = batchID
	files := make([]*database.OrganizationFile, 0, len(plan.Operations))
	for i, op := range plan.Operations {
		s.nextFileID++
		files = append(files, &database.OrganizationFile{
			ID:             s.nextFileID,
			BatchID:        batchID,
			Ordinal:        i,
			SourcePath:     op.Source,
			TargetPath:     op.Target,
			Mode:           op.Mode,
			ExpectedSize:   op.ExpectedSize,
			ExpectedSHA256: op.ExpectedSHA256,
			State:          database.OrganizationFilePlanned,
		})
	}
	s.filesByBatch[batchID] = files
	cloned := make([]organization.SuccessSnapshot, len(snapshots))
	for i := range snapshots {
		cloned[i] = snapshots[i].Clone()
	}
	s.snapshots[batchID] = cloned
	return *batch, nil
}

func (s *bgPipeDiffRealOrgStore) GetOrganizationBatchByIntent(_ context.Context, _ string, intentID uuid.UUID) (database.OrganizationBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batchID, ok := s.batchByInt[intentID]
	if !ok {
		return database.OrganizationBatch{}, database.ErrOrganizationBatchNotFound
	}
	return *s.batches[batchID], nil
}

func (s *bgPipeDiffRealOrgStore) ClaimOrganizationBatch(_ context.Context, batchID uuid.UUID, _ time.Time, _ time.Duration) (database.OrganizationBatch, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch, ok := s.batches[batchID]
	if !ok || batch.State == database.OrganizationBatchCompleted {
		return database.OrganizationBatch{}, false, nil
	}
	batch.State = database.OrganizationBatchOrganizing
	batch.LeaseToken = uuid.New()
	return *batch, true, nil
}

func (s *bgPipeDiffRealOrgStore) RenewOrganizationBatchLease(context.Context, uuid.UUID, uuid.UUID, time.Time, time.Duration) error {
	return nil
}

func (s *bgPipeDiffRealOrgStore) ClaimOrganizationFiles(_ context.Context, batchID, _ uuid.UUID, limit int) ([]database.OrganizationFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var claimed []database.OrganizationFile
	for _, f := range s.filesByBatch[batchID] {
		if f.State != database.OrganizationFilePlanned {
			continue
		}
		f.State = database.OrganizationFileOrganizing
		claimed = append(claimed, *f)
		if len(claimed) >= limit {
			break
		}
	}
	return claimed, nil
}

func (s *bgPipeDiffRealOrgStore) CompleteOrganizationFile(_ context.Context, batchID, _ uuid.UUID, fileID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.filesByBatch[batchID] {
		if f.ID == fileID {
			f.State = database.OrganizationFileCompleted
			return nil
		}
	}
	return nil
}

func (s *bgPipeDiffRealOrgStore) FailOrganizationFile(_ context.Context, batchID, _ uuid.UUID, fileID int64, stableErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.filesByBatch[batchID] {
		if f.ID == fileID {
			f.State = database.OrganizationFileFailed
			f.LastError = stableErr
			return nil
		}
	}
	return nil
}

func (s *bgPipeDiffRealOrgStore) FailOrganizationBatch(_ context.Context, batchID, _ uuid.UUID, _ time.Time, stableErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if batch, ok := s.batches[batchID]; ok {
		batch.State = database.OrganizationBatchFailed
		batch.LastError = stableErr
	}
	return nil
}

func (s *bgPipeDiffRealOrgStore) CompleteOrganizationBatchForIndexing(_ context.Context, batchID, _ uuid.UUID, _ mediaindex.CompletionPlan) (uuid.UUID, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if batch, ok := s.batches[batchID]; ok {
		batch.State = database.OrganizationBatchCompleted
	}
	return uuid.New(), true, nil
}

func (s *bgPipeDiffRealOrgStore) RecoverExpiredOrganizationLeases(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func (s *bgPipeDiffRealOrgStore) ListDueOrganizationBatchIDs(context.Context, time.Time, int) ([]uuid.UUID, error) {
	return nil, nil
}

func (s *bgPipeDiffRealOrgStore) ResolveIntentTorrent(_ context.Context, intentID uuid.UUID) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dlID := s.downloaderBy[intentID]
	intent, ok := s.intents[intentID]
	if !ok || dlID == "" || intent.TorrentHash == "" {
		return "", "", false, nil
	}
	return dlID, intent.TorrentHash, true, nil
}

func (s *bgPipeDiffRealOrgStore) TransferHistoryViews() []bgPipeDiffTransferHistoryView {
	s.mu.Lock()
	defer s.mu.Unlock()
	views := append([]bgPipeDiffTransferHistoryView(nil), s.seededHist...)
	for batchID, files := range s.filesByBatch {
		batch := s.batches[batchID]
		intent := s.intents[batch.IntentID]
		in := s.successIn[batch.IntentID]
		title, year := bgPipeDiffSplitTitleYear(in.Media.TitleYear)
		for _, f := range files {
			srcRel := filepath.ToSlash(f.SourcePath)
			if rel, err := filepath.Rel(s.dlRoot, f.SourcePath); err == nil {
				srcRel = filepath.ToSlash(rel)
			}
			destRel := filepath.ToSlash(f.TargetPath)
			if rel, err := filepath.Rel(s.libRoot, f.TargetPath); err == nil {
				destRel = filepath.ToSlash(rel)
			}
			parsed := media.ParsePath(f.SourcePath, media.Options{})
			seasonsStr, episodesStr := bgPipeDiffFormatSE(parsed, in.Media.MediaType)
			views = append(views, bgPipeDiffTransferHistoryView{
				SrcRel:       srcRel,
				DestRel:      destRel,
				Mode:         string(f.Mode),
				Type:         in.Media.MediaType,
				Title:        title,
				Year:         year,
				Seasons:      seasonsStr,
				Episodes:     episodesStr,
				DownloadHash: strings.ToLower(intent.TorrentHash),
				Status:       f.State == database.OrganizationFileCompleted,
			})
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].SrcRel < views[j].SrcRel })
	return views
}

func bgPipeDiffSplitTitleYear(titleYear string) (string, string) {
	v := strings.TrimSpace(titleYear)
	open := strings.LastIndex(v, "(")
	if open < 0 || !strings.HasSuffix(v, ")") {
		return v, ""
	}
	year := strings.TrimSpace(v[open+1 : len(v)-1])
	if len(year) != 4 {
		return v, ""
	}
	return strings.TrimSpace(v[:open]), year
}

func bgPipeDiffFormatSE(parsed media.ParseResult, mediaType string) (string, string) {
	if mediaType != "电视剧" {
		return "", ""
	}
	seasonsStr := ""
	if parsed.BeginSeason > 0 {
		seasonsStr = fmt.Sprintf("S%02d", parsed.BeginSeason)
	}
	episodesStr := ""
	if parsed.BeginEpisode > 0 {
		if parsed.EndEpisode > parsed.BeginEpisode {
			episodesStr = fmt.Sprintf("E%02d-E%02d", parsed.BeginEpisode, parsed.EndEpisode)
		} else {
			episodesStr = fmt.Sprintf("E%02d", parsed.BeginEpisode)
		}
	}
	return seasonsStr, episodesStr
}

type bgPipeDiffOrgBatchQueue struct {
	mu   sync.Mutex
	args []organizationflow.OrganizationArgs
}

func (q *bgPipeDiffOrgBatchQueue) EnqueueOrganization(_ context.Context, args organizationflow.OrganizationArgs) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.args = append(q.args, args)
	return nil
}

func (q *bgPipeDiffOrgBatchQueue) EnqueueMediaIndex(context.Context, organizationflow.MediaIndexArgs) error {
	return nil
}

func (q *bgPipeDiffOrgBatchQueue) MediaIndexCompletionPlan(context.Context, organizer.Plan) (mediaindex.CompletionPlan, error) {
	return mediaindex.CompletionPlan{}, nil
}

func (q *bgPipeDiffOrgBatchQueue) Drain() []organizationflow.OrganizationArgs {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := append([]organizationflow.OrganizationArgs(nil), q.args...)
	q.args = nil
	return out
}

func bgPipeDiffCollectQBTagged(fakeQB *bgPipeDiffFakeQBServer) []string {
	tagCalls, _, _, _ := fakeQB.Snapshot()
	taggedSet := make(map[string]struct{})
	for _, tc := range tagCalls {
		for _, tg := range tc.Tags {
			if tg == downloader.TransferredTorrentTag {
				for _, h := range tc.Hashes {
					taggedSet[h] = struct{}{}
				}
			}
		}
	}
	tagged := make([]string, 0, len(taggedSet))
	for h := range taggedSet {
		tagged = append(tagged, h)
	}
	sort.Strings(tagged)
	return tagged
}

func bgPipeDiffCollectTRTagged(fakeTR *bgPipeDiffFakeTRServer) []string {
	tagCalls, _, _ := fakeTR.Snapshot()
	taggedSet := make(map[string]struct{})
	for _, tc := range tagCalls {
		for _, lbl := range tc.Labels {
			if lbl == downloader.TransferredTorrentTag {
				for _, h := range tc.Hashes {
					taggedSet[h] = struct{}{}
				}
			}
		}
	}
	tagged := make([]string, 0, len(taggedSet))
	for h := range taggedSet {
		tagged = append(tagged, h)
	}
	sort.Strings(tagged)
	return tagged
}

func bgPipeDiffRunGoDownloadTransfer(fakeQB *bgPipeDiffFakeQBServer, fakeTR *bgPipeDiffFakeTRServer) (bgPipeDiffTransferResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-transfer-*")
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupTransferScenario(tmpDir)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	fakeQB.Reset(sc.qbTorrents, sc.qbFiles)
	fakeTR.Reset(sc.trTorrents)

	ctx := context.Background()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Construct the EXACT production multi-downloader runtime wired in internal/app/app.go
	// (real *downloader.QBittorrent + real *downloader.Transmission via loadDownloadRuntime).
	rt, err := app.NewDownloadDeleteLinkageRuntime(ctx, []downloadconfig.Downloader{
		{
			ID: bgPipeDiffQBDownloaderID, Name: "qBittorrent", Type: "qbittorrent", Enabled: true, Default: true,
			Config: map[string]any{"host": fakeQB.URL(), "username": "admin", "password": "parity-password"},
		},
		{
			ID: bgPipeDiffTRDownloaderID, Name: "Transmission", Type: "transmission", Enabled: true, Default: false,
			Config: map[string]any{"host": fakeTR.RPCURL(), "username": "admin", "password": "parity-password"},
		},
	}, 10*time.Second, discardLogger)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	defer rt.CloseIdleConnections()

	baseTime := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	store := newBGPipeDiffRealOrgStore(sc, baseTime)
	queue := &bgPipeDiffOrgBatchQueue{}
	bus := events.New(discardLogger, 64)
	defer bus.Close()

	// Wire the EXACT production organizationflow.PlanningService + organizationflow.Handler
	// + downloadflow.ReconciliationHandler stack from internal/app/app.go!
	planner, err := organizationflow.NewPlanningService(store, rt.SubmitterProvider(), queue)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	planner.SetNamingTemplatesProvider(func() organization.NamingTemplates {
		return organization.NamingTemplates{
			Movie: organization.DefaultMovieRenameFormat,
			TV:    organization.DefaultTVRenameFormat,
		}
	})

	orgHandler, err := organizationflow.NewHandler(store, queue, queue, queue)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	orgHandler.SetEventBus(bus)
	orgHandler.SetTorrentFinalizer(store, rt.SubmitterProvider(), nil, func() string { return "MOVIEPILOT" })

	reconcileHandler, err := downloadflow.NewReconciliationHandler(store, rt.SubmitterProvider(), planner)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	reconcileHandler.SetEventBus(bus)
	reconcileHandler.SetLogger(discardLogger)

	// 1. Run download reconciliation sweep (polls both real qBittorrent & Transmission -> invokes PlanningService).
	if err := reconcileHandler.HandleDownloadReconciliation(ctx, baseTime.Add(time.Minute)); err != nil {
		return bgPipeDiffTransferResult{}, err
	}

	// 2. Execute every enqueued immutable OrganizationBatch through real organizationflow.Handler.
	for _, args := range queue.Drain() {
		if err := orgHandler.HandleOrganization(ctx, args); err != nil {
			return bgPipeDiffTransferResult{}, err
		}
	}

	_, trDelCalls, _ := fakeTR.Snapshot()
	return bgPipeDiffTransferResult{
		LibraryFiles:    bgPipeDiffSnapshotDirTree(sc.libRoot),
		DownloadFiles:   bgPipeDiffSnapshotDirTree(sc.dlRoot),
		TransferHistory: store.TransferHistoryViews(),
		QBTaggedHashes:  bgPipeDiffCollectQBTagged(fakeQB),
		TRTaggedHashes:  bgPipeDiffCollectTRTagged(fakeTR),
		TRDeleteCalls:   trDelCalls,
	}, nil
}

func bgPipeDiffRunV2DownloadTransfer(repoRoot, v2Root, v2Python string, fakeQB *bgPipeDiffFakeQBServer, fakeTR *bgPipeDiffFakeTRServer) (bgPipeDiffTransferResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-v2-bg-transfer-*")
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupTransferScenario(tmpDir)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	fakeQB.Reset(sc.qbTorrents, sc.qbFiles)
	fakeTR.Reset(sc.trTorrents)

	payload := map[string]any{
		"flow":                  "download_transfer",
		"qb_url":                fakeQB.URL(),
		"tr_url":                fakeTR.URL(),
		"torrent_tag":           "MOVIEPILOT",
		"movie_rename_format":   organization.DefaultMovieRenameFormat,
		"tv_rename_format":      organization.DefaultTVRenameFormat,
		"download_root":         filepath.ToSlash(sc.dlRoot),
		"library_root":          filepath.ToSlash(sc.libRoot),
		"media_catalog":         sc.mediaCatalog,
		"seed_download_history": sc.seedDLHist,
		"seed_transfer_history": sc.seedTRHist,
		"seed_settings": map[string]any{
			"Directories": sc.dirsV2,
		},
	}

	env, err := bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python, payload)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	var out bgPipeDiffTransferResult
	if err := json.Unmarshal(env.Result, &out); err != nil {
		return bgPipeDiffTransferResult{}, fmt.Errorf("unmarshal v2 transfer result: %w", err)
	}
	sort.Slice(out.TransferHistory, func(i, j int) bool { return out.TransferHistory[i].SrcRel < out.TransferHistory[j].SrcRel })
	_, trDelCalls, _ := fakeTR.Snapshot()
	out.QBTaggedHashes = bgPipeDiffCollectQBTagged(fakeQB)
	out.TRTaggedHashes = bgPipeDiffCollectTRTagged(fakeTR)
	out.TRDeleteCalls = trDelCalls
	return out, nil
}

// evaluateBGDownloadTransferDifferential runs live Python V2 TransferChain.process
// (QbittorrentModule + TransmissionModule) vs Go's REAL production
// downloadflow.ReconciliationHandler -> organizationflow.PlanningService -> organizationflow.Handler pipeline.
func evaluateBGDownloadTransferDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_download_transfer"}
	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeTR := newBGPipeDiffFakeTRServer()
	defer fakeTR.Close()

	v2Res, err := bgPipeDiffRunV2DownloadTransfer(repoRoot, v2Root, v2Python, fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}
	goRes, err := bgPipeDiffRunGoDownloadTransfer(fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}

	// 1. Exact library file tree (paths + contents) across BOTH qBittorrent & Transmission
	ok := reflect.DeepEqual(v2Res.LibraryFiles, goRes.LibraryFiles)
	bgPipeDiffRecordCheck(&stats, addResult, "library_files_tree_and_contents", ok,
		fmt.Sprintf("v2=%v go=%v", v2Res.LibraryFiles, goRes.LibraryFiles))

	// 2. Exact download directory tree (confirms move-mode source deleted, copy-mode preserved)
	dlOK := reflect.DeepEqual(v2Res.DownloadFiles, goRes.DownloadFiles)
	bgPipeDiffRecordCheck(&stats, addResult, "download_files_tree_after_transfer", dlOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.DownloadFiles, goRes.DownloadFiles))

	// 3. Specific scenario checks on organized destination paths (qBittorrent + Transmission)
	expectedChecks := []struct {
		name string
		rel  string
		want bool
	}{
		{"qb_movie_inception_organized", "Inception (2010)/Inception (2010) - 2160p.mkv", true},
		{"qb_tv_three_body_s01e05_organized", "三体 (2023)/Season 1/三体 - S01E05 - 第 5 集.mkv", true},
		{"qb_multipart_titanic_cd1_organized", "Titanic (1997)/Titanic (1997)-CD1 - 1080p.mkv", true},
		{"qb_multipart_titanic_cd2_organized", "Titanic (1997)/Titanic (1997)-CD2 - 1080p.mkv", true},
		{"qb_wash_latest_dune_4k_created", "Dune (2021)/Dune (2021) - 2160p.mkv", true},
		{"qb_wash_latest_dune_old_1080p_deleted", "Dune (2021)/Dune (2021) - 1080p.mkv", false},
		{"qb_wash_latest_dune_sub_preserved", "Dune (2021)/Dune (2021) - 1080p.chs.srt", true},
		{"qb_wash_latest_dune_nfo_preserved", "Dune (2021)/Dune (2021) - 1080p.nfo", true},
		{"qb_already_tagged_skipped", "AlreadyTagged (2022)/AlreadyTagged (2022) - 1080p.mkv", false},
		{"qb_incomplete_torrent_skipped", "Incomplete (2024)/Incomplete (2024) - 1080p.mkv", false},
		{"qb_outside_monitor_dir_skipped", "OutsideDir (2024)/OutsideDir (2024) - 1080p.mkv", false},
		{"tr_movie_interstellar_organized", "Interstellar (2014)/Interstellar (2014) - 1080p.mkv", true},
		{"tr_tv_dark_s01e01_organized", "暗黑 (2017)/Season 1/暗黑 - S01E01 - 第 1 集.mkv", true},
		{"tr_already_tagged_skipped", "TRAlreadyTagged (2023)/TRAlreadyTagged (2023) - 1080p.mkv", false},
		{"tr_incomplete_torrent_skipped", "TRIncomplete (2024)/TRIncomplete (2024) - 1080p.mkv", false},
		{"tr_move_arrival_organized", "Arrival (2016)/Arrival (2016) - 1080p.mkv", true},
	}
	for _, tc := range expectedChecks {
		_, v2Has := v2Res.LibraryFiles[tc.rel]
		_, goHas := goRes.LibraryFiles[tc.rel]
		match := (v2Has == goHas) && (goHas == tc.want)
		bgPipeDiffRecordCheck(&stats, addResult, tc.name, match,
			fmt.Sprintf("path=%s want=%v v2=%v go=%v", tc.rel, tc.want, v2Has, goHas))
	}

	// 4. Exact TransferHistory records written across BOTH qBittorrent & Transmission
	histOK := reflect.DeepEqual(v2Res.TransferHistory, goRes.TransferHistory)
	bgPipeDiffRecordCheck(&stats, addResult, "transfer_history_records", histOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.TransferHistory, goRes.TransferHistory))

	// 5. Exact qBittorrent 已整理 addTags calls
	qbTagOK := reflect.DeepEqual(v2Res.QBTaggedHashes, goRes.QBTaggedHashes)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_transferred_tag_calls", qbTagOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.QBTaggedHashes, goRes.QBTaggedHashes))

	// 6. Exact Transmission 已整理 label calls
	trTagOK := reflect.DeepEqual(v2Res.TRTaggedHashes, goRes.TRTaggedHashes)
	bgPipeDiffRecordCheck(&stats, addResult, "transmission_transferred_label_calls", trTagOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.TRTaggedHashes, goRes.TRTaggedHashes))

	// 7. Exact Transmission move-mode torrent-remove (delete-local-data=true) calls
	trDelOK := reflect.DeepEqual(v2Res.TRDeleteCalls, goRes.TRDeleteCalls)
	bgPipeDiffRecordCheck(&stats, addResult, "transmission_move_mode_torrent_remove", trDelOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.TRDeleteCalls, goRes.TRDeleteCalls))

	return stats, nil
}

// Flow 2 (`diff_bg_subscribe_refresh_rss`) lives in diff_bg_sub_rss.go and
// executes the real production subscriptionflow.NewRSSHandler + NewHandler pipeline.

// ============================================================================
// FLOW 5: Delete Download Task / Transfer History Event Linkage (`diff_bg_delete_linkage`)
// Executes the EXACT production wiring from internal/app/app.go:
//   app.NewDownloadDeleteLinkageRuntime (loadDownloadRuntime -> *downloader.QBittorrent + *downloader.Transmission)
//   + app.NewDownloaderTransferAdapter
//   + app.WireDownloadDeleteLinkage + events.Bus
//   + organization.CanDeleteMovedTorrent
// ============================================================================

type bgPipeDiffDeleteActionResult struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Success   *bool  `json:"success,omitempty"`
	Message   string `json:"message,omitempty"`
	CanDelete *bool  `json:"can_delete,omitempty"`
	Removed   *bool  `json:"removed,omitempty"`
}

type bgPipeDiffDownloadDeletedEvt struct {
	Hash         string `json:"hash"`
	TorrentCount int    `json:"torrent_count"`
}

type bgPipeDiffDLFileView struct {
	ID           int64  `json:"id"`
	DownloadHash string `json:"download_hash"`
	RelPath      string `json:"rel_path"`
	State        int    `json:"state"`
}

type bgPipeDiffHistIDView struct {
	ID           int64  `json:"id"`
	DownloadHash string `json:"download_hash"`
	Title        string `json:"title"`
}

type bgPipeDiffDeleteLinkageResult struct {
	ActionResults         []bgPipeDiffDeleteActionResult `json:"action_results"`
	DownloadDeletedEvents []bgPipeDiffDownloadDeletedEvt `json:"download_deleted_events"`
	DownloadFilesDB       []bgPipeDiffDLFileView         `json:"download_files_db"`
	DownloadHistoryDB     []bgPipeDiffHistIDView         `json:"download_history_db"`
	TransferHistoryDB     []bgPipeDiffHistIDView         `json:"transfer_history_db"`
	DownloadFilesDisk     map[string]string              `json:"download_files_disk"`
	LibraryFilesDisk      map[string]string              `json:"library_files_disk"`
	QBDeleteCalls         []bgPipeDiffQBDeleteCall       `json:"qb_delete_calls,omitempty"`
	QBRemainingHashes     []string                       `json:"qb_remaining_hashes,omitempty"`
	TRDeleteCalls         []bgPipeDiffTRDeleteCall       `json:"tr_delete_calls,omitempty"`
	TRRemainingHashes     []string                       `json:"tr_remaining_hashes,omitempty"`
}

const (
	bgPipeDiffDelHashSingle     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	bgPipeDiffDelHashMulti      = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	bgPipeDiffDelHashDestOnly   = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	bgPipeDiffDelHashMissingDL  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	bgPipeDiffDelHashMoveAllDel = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	bgPipeDiffDelHashMoveSib    = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	bgPipeDiffDelHashRemoveDL   = "0707070707070707070707070707070707070707"
)

type bgPipeDiffDeleteScenario struct {
	dlRoot     string
	libRoot    string
	qbTorrents []bgPipeDiffQBTorrent
	qbFiles    map[string][]bgPipeDiffQBFile
	trTorrents []bgPipeDiffTRTorrent
	dirsV2     []map[string]any
	dirsGo     []downloadconfig.Directory
	dlHist     []map[string]any
	dlFiles    []map[string]any
	trHist     []map[string]any
	actions    []map[string]any
}

func bgPipeDiffSetupDeleteScenario(baseDir, downloaderName string) (bgPipeDiffDeleteScenario, error) {
	dlRoot := filepath.Join(baseDir, "downloads")
	libRoot := filepath.Join(baseDir, "library")
	for _, d := range []string{dlRoot, libRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return bgPipeDiffDeleteScenario{}, err
		}
	}

	dlDisk := map[string]string{
		"SingleMovie/Single.2024.1080p.mkv":    "single-src",
		"MultiShow/Show.S01E01.1080p.mkv":      "multi-ep1-src",
		"MultiShow/Show.S01E02.1080p.mkv":      "multi-ep2-sibling-src",
		"DestOnly/DestOnly.2024.1080p.mkv":     "destonly-src",
		"MissingDL/Untracked.2024.1080p.mkv":   "untracked-src",
		"MoveSibling/MoveSib.S01E02.1080p.mkv": "move-sibling-still-on-disk",
	}
	for rel, body := range dlDisk {
		if err := bgPipeDiffWriteFile(dlRoot, rel, body); err != nil {
			return bgPipeDiffDeleteScenario{}, err
		}
	}
	libDisk := map[string]string{
		"Single (2024)/Single (2024) - 1080p.mkv":       "single-dest",
		"MultiShow (2024)/Season 1/Show - S01E01.mkv":   "multi-ep1-dest",
		"DestOnly (2024)/DestOnly (2024) - 1080p.mkv":   "destonly-dest",
		"Untracked (2024)/Untracked (2024) - 1080p.mkv": "untracked-dest",
	}
	for rel, body := range libDisk {
		if err := bgPipeDiffWriteFile(libRoot, rel, body); err != nil {
			return bgPipeDiffDeleteScenario{}, err
		}
	}

	p := func(root, rel string) string {
		return filepath.ToSlash(filepath.Join(root, filepath.FromSlash(rel)))
	}
	dlPosix := filepath.ToSlash(dlRoot)
	libPosix := filepath.ToSlash(libRoot)

	qbTorrents := []bgPipeDiffQBTorrent{
		{Hash: bgPipeDiffDelHashSingle, Name: "SingleMovie", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "SingleMovie")},
		{Hash: bgPipeDiffDelHashMulti, Name: "MultiShow", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MultiShow")},
		{Hash: bgPipeDiffDelHashDestOnly, Name: "DestOnly", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "DestOnly")},
		{Hash: bgPipeDiffDelHashMoveAllDel, Name: "MoveAllGone", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MoveAllGone")},
		{Hash: bgPipeDiffDelHashMoveSib, Name: "MoveSibling", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MoveSibling")},
		{Hash: bgPipeDiffDelHashRemoveDL, Name: "DirectRemove", Progress: 0.5, State: "downloading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "DirectRemove")},
	}
	qbFiles := map[string][]bgPipeDiffQBFile{
		bgPipeDiffDelHashMoveAllDel: {
			{Index: 0, Name: "MoveAllGone/AllMoved.2024.1080p.mkv", Size: 1000, Priority: 1, Progress: 1.0},
		},
		bgPipeDiffDelHashMoveSib: {
			{Index: 0, Name: "MoveSibling/MoveSib.S01E01.1080p.mkv", Size: 1000, Priority: 1, Progress: 1.0},
			{Index: 1, Name: "MoveSibling/MoveSib.S01E02.1080p.mkv", Size: 1000, Priority: 1, Progress: 1.0},
		},
	}
	trTorrents := []bgPipeDiffTRTorrent{
		{ID: 1, HashString: bgPipeDiffDelHashSingle, Name: "SingleMovie", Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0, TotalSize: 100, DownloadDir: dlPosix},
		{ID: 2, HashString: bgPipeDiffDelHashMulti, Name: "MultiShow", Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0, TotalSize: 200, DownloadDir: dlPosix},
		{ID: 3, HashString: bgPipeDiffDelHashDestOnly, Name: "DestOnly", Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0, TotalSize: 100, DownloadDir: dlPosix},
		{
			ID: 4, HashString: bgPipeDiffDelHashMoveAllDel, Name: "MoveAllGone", Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0, TotalSize: 1000, DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{{Name: "MoveAllGone/AllMoved.2024.1080p.mkv", Length: 1000, BytesCompleted: 1000, Wanted: true, Priority: 0}},
		},
		{
			ID: 5, HashString: bgPipeDiffDelHashMoveSib, Name: "MoveSibling", Labels: []string{"MOVIEPILOT"}, Status: 6, PercentDone: 1.0, TotalSize: 2000, DownloadDir: dlPosix,
			Files: []bgPipeDiffTRFile{
				{Name: "MoveSibling/MoveSib.S01E01.1080p.mkv", Length: 1000, BytesCompleted: 1000, Wanted: true, Priority: 0},
				{Name: "MoveSibling/MoveSib.S01E02.1080p.mkv", Length: 1000, BytesCompleted: 1000, Wanted: true, Priority: 0},
			},
		},
		{ID: 6, HashString: bgPipeDiffDelHashRemoveDL, Name: "DirectRemove", Labels: []string{"MOVIEPILOT"}, Status: 4, PercentDone: 0.5, TotalSize: 1000, DownloadDir: dlPosix},
	}

	dlHist := []map[string]any{
		{"id": 1, "path": p(dlRoot, "SingleMovie"), "type": "电影", "title": "Single", "year": "2024", "downloader": downloaderName, "download_hash": bgPipeDiffDelHashSingle, "torrent_name": "SingleMovie"},
		{"id": 2, "path": p(dlRoot, "MultiShow"), "type": "电视剧", "title": "MultiShow", "year": "2024", "downloader": downloaderName, "download_hash": bgPipeDiffDelHashMulti, "torrent_name": "MultiShow"},
		{"id": 3, "path": p(dlRoot, "DestOnly"), "type": "电影", "title": "DestOnly", "year": "2024", "downloader": downloaderName, "download_hash": bgPipeDiffDelHashDestOnly, "torrent_name": "DestOnly"},
	}
	dlFiles := []map[string]any{
		{"id": 1, "downloader": downloaderName, "download_hash": bgPipeDiffDelHashSingle, "fullpath": p(dlRoot, "SingleMovie/Single.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "SingleMovie/Single.2024.1080p.mkv", "torrentname": "SingleMovie", "state": 1},
		{"id": 2, "downloader": downloaderName, "download_hash": bgPipeDiffDelHashMulti, "fullpath": p(dlRoot, "MultiShow/Show.S01E01.1080p.mkv"), "savepath": dlPosix, "filepath": "MultiShow/Show.S01E01.1080p.mkv", "torrentname": "MultiShow", "state": 1},
		{"id": 3, "downloader": downloaderName, "download_hash": bgPipeDiffDelHashMulti, "fullpath": p(dlRoot, "MultiShow/Show.S01E02.1080p.mkv"), "savepath": dlPosix, "filepath": "MultiShow/Show.S01E02.1080p.mkv", "torrentname": "MultiShow", "state": 1},
		{"id": 4, "downloader": downloaderName, "download_hash": bgPipeDiffDelHashDestOnly, "fullpath": p(dlRoot, "DestOnly/DestOnly.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "DestOnly/DestOnly.2024.1080p.mkv", "torrentname": "DestOnly", "state": 1},
		{"id": 5, "downloader": downloaderName, "download_hash": bgPipeDiffDelHashMissingDL, "fullpath": p(dlRoot, "MissingDL/Untracked.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "MissingDL/Untracked.2024.1080p.mkv", "torrentname": "MissingDL", "state": 1},
	}
	trHist := []map[string]any{
		{"id": 1, "src": p(dlRoot, "SingleMovie/Single.2024.1080p.mkv"), "dest": p(libRoot, "Single (2024)/Single (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "Single", "year": "2024", "download_hash": bgPipeDiffDelHashSingle},
		{"id": 2, "src": p(dlRoot, "MultiShow/Show.S01E01.1080p.mkv"), "dest": p(libRoot, "MultiShow (2024)/Season 1/Show - S01E01.mkv"), "mode": "copy", "type": "电视剧", "title": "MultiShow", "year": "2024", "download_hash": bgPipeDiffDelHashMulti},
		{"id": 3, "src": p(dlRoot, "DestOnly/DestOnly.2024.1080p.mkv"), "dest": p(libRoot, "DestOnly (2024)/DestOnly (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "DestOnly", "year": "2024", "download_hash": bgPipeDiffDelHashDestOnly},
		{"id": 4, "src": p(dlRoot, "MissingDL/Untracked.2024.1080p.mkv"), "dest": p(libRoot, "Untracked (2024)/Untracked (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "Untracked", "year": "2024", "download_hash": bgPipeDiffDelHashMissingDL},
	}
	actions := []map[string]any{
		{"id": "delete_single_src", "kind": "delete_transfer_history", "history_id": 1, "deletesrc": true, "deletedest": false, "downloader": downloaderName},
		{"id": "delete_multi_ep1_src", "kind": "delete_transfer_history", "history_id": 2, "deletesrc": true, "deletedest": false, "downloader": downloaderName},
		{"id": "delete_dest_only", "kind": "delete_transfer_history", "history_id": 3, "deletesrc": false, "deletedest": true, "downloader": downloaderName},
		{"id": "delete_missing_dl_src", "kind": "delete_transfer_history", "history_id": 4, "deletesrc": true, "deletedest": false, "downloader": downloaderName},
		{"id": "move_all_files_gone", "kind": "can_delete_moved_torrent", "hash": bgPipeDiffDelHashMoveAllDel, "downloader": downloaderName},
		{"id": "move_sibling_preserved", "kind": "can_delete_moved_torrent", "hash": bgPipeDiffDelHashMoveSib, "downloader": downloaderName},
		{"id": "remove_downloading_direct", "kind": "remove_downloading", "hash": bgPipeDiffDelHashRemoveDL, "downloader": downloaderName},
	}

	dirsV2 := []map[string]any{
		{
			"name": "main", "storage": "local", "download_path": dlPosix, "priority": 1,
			"monitor_type": "downloader", "transfer_type": "copy",
			"library_storage": "local", "library_path": libPosix,
		},
	}
	dirsGo := []downloadconfig.Directory{
		{
			Name: bgPipeDiffStrPtr("main"), Storage: bgPipeDiffStrPtr("local"), DownloadPath: bgPipeDiffStrPtr(dlPosix),
			Priority: bgPipeDiffIntPtr(1), MonitorType: bgPipeDiffStrPtr("downloader"),
			TransferType: bgPipeDiffStrPtr("copy"), LibraryStorage: bgPipeDiffStrPtr("local"), LibraryPath: bgPipeDiffStrPtr(libPosix),
		},
	}

	return bgPipeDiffDeleteScenario{
		dlRoot: dlRoot, libRoot: libRoot, qbTorrents: qbTorrents, qbFiles: qbFiles, trTorrents: trTorrents,
		dirsV2: dirsV2, dirsGo: dirsGo, dlHist: dlHist, dlFiles: dlFiles, trHist: trHist, actions: actions,
	}, nil
}

type bgPipeDiffMemDeleteStore struct {
	dirs    []downloadconfig.Directory
	trHist  map[int64]app.TransferHistoryRecord
	dlFiles []app.DownloadFileRecord
	dlHist  []bgPipeDiffHistIDView
}

func (s *bgPipeDiffMemDeleteStore) ListDirectories(_ context.Context) ([]downloadconfig.Directory, error) {
	return s.dirs, nil
}

func (s *bgPipeDiffMemDeleteStore) GetTransferHistoryByID(_ context.Context, id int64) (app.TransferHistoryRecord, bool, error) {
	rec, ok := s.trHist[id]
	return rec, ok, nil
}

func (s *bgPipeDiffMemDeleteStore) DeleteTransferHistoryByID(_ context.Context, id int64) error {
	delete(s.trHist, id)
	return nil
}

func (s *bgPipeDiffMemDeleteStore) MarkDownloadFileDeletedByPath(_ context.Context, fullPath string) error {
	norm := filepath.ToSlash(filepath.Clean(filepath.FromSlash(fullPath)))
	for i := range s.dlFiles {
		if s.dlFiles[i].State == 1 && filepath.ToSlash(filepath.Clean(filepath.FromSlash(s.dlFiles[i].FullPath))) == norm {
			s.dlFiles[i].State = 0
		}
	}
	return nil
}

func bgPipeDiffRunGoDeleteLinkageForDownloader(
	downloaderName string,
	fakeQB *bgPipeDiffFakeQBServer,
	fakeTR *bgPipeDiffFakeTRServer,
) (bgPipeDiffDeleteLinkageResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-delete-*")
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupDeleteScenario(tmpDir, downloaderName)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}

	ctx := context.Background()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var dlSettings []downloadconfig.Downloader
	if downloaderName == "Transmission" {
		fakeTR.Reset(sc.trTorrents)
		dlSettings = []downloadconfig.Downloader{{
			ID: bgPipeDiffTRDownloaderID, Name: "Transmission", Type: "transmission", Enabled: true, Default: true,
			Config: map[string]any{"host": fakeTR.RPCURL(), "username": "admin", "password": "parity-password"},
		}}
	} else {
		fakeQB.Reset(sc.qbTorrents, sc.qbFiles)
		dlSettings = []downloadconfig.Downloader{{
			ID: bgPipeDiffQBDownloaderID, Name: "qBittorrent", Type: "qbittorrent", Enabled: true, Default: true,
			Config: map[string]any{"host": fakeQB.URL(), "username": "admin", "password": "parity-password"},
		}}
	}

	// Build the EXACT production runtime wired in internal/app/app.go (loadDownloadRuntime -> *downloader.QBittorrent / *downloader.Transmission)
	// AND verify NewDownloaderTransferAdapter wraps the underlying TransferClient cleanly.
	rt, err := app.NewDownloadDeleteLinkageRuntime(ctx, dlSettings, 10*time.Second, discardLogger)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	defer rt.CloseIdleConnections()

	transferClient, ok := rt.TransferClient(downloaderName)
	if !ok {
		return bgPipeDiffDeleteLinkageResult{}, fmt.Errorf("missing TransferClient for %s", downloaderName)
	}
	adapter, err := app.NewDownloaderTransferAdapter(downloaderName, transferClient)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}

	store := &bgPipeDiffMemDeleteStore{
		dirs:   sc.dirsGo,
		trHist: make(map[int64]app.TransferHistoryRecord, len(sc.trHist)),
	}
	for _, item := range sc.trHist {
		id := int64(item["id"].(int))
		store.trHist[id] = app.TransferHistoryRecord{
			ID:           id,
			Src:          item["src"].(string),
			Dest:         item["dest"].(string),
			Mode:         item["mode"].(string),
			Type:         item["type"].(string),
			Title:        item["title"].(string),
			Year:         item["year"].(string),
			DownloadHash: item["download_hash"].(string),
			Status:       true,
		}
	}
	for _, item := range sc.dlFiles {
		store.dlFiles = append(store.dlFiles, app.DownloadFileRecord{
			ID:           int64(item["id"].(int)),
			Downloader:   downloaderName,
			DownloadHash: item["download_hash"].(string),
			FullPath:     item["fullpath"].(string),
			SavePath:     item["savepath"].(string),
			FilePath:     item["filepath"].(string),
			TorrentName:  item["torrentname"].(string),
			State:        item["state"].(int),
		})
	}
	for _, item := range sc.dlHist {
		store.dlHist = append(store.dlHist, bgPipeDiffHistIDView{
			ID:           int64(item["id"].(int)),
			DownloadHash: strings.ToLower(item["download_hash"].(string)),
			Title:        item["title"].(string),
		})
	}

	bus := events.New(discardLogger, 64)
	// Exercise the EXACT app.WireDownloadDeleteLinkage path wired in internal/app/app.go!
	linkage, err := app.WireDownloadDeleteLinkage(rt, store, bus, func() string { return "MOVIEPILOT" })
	if err != nil {
		bus.Close()
		return bgPipeDiffDeleteLinkageResult{}, err
	}

	var actionResults []bgPipeDiffDeleteActionResult
	for _, act := range sc.actions {
		aid := act["id"].(string)
		kind := act["kind"].(string)
		switch kind {
		case "delete_transfer_history":
			ok, msg, delErr := linkage.DeleteTransferHistory(ctx, int64(act["history_id"].(int)), act["deletesrc"].(bool), act["deletedest"].(bool))
			if delErr != nil {
				bus.Close()
				return bgPipeDiffDeleteLinkageResult{}, delErr
			}
			actionResults = append(actionResults, bgPipeDiffDeleteActionResult{
				ID: aid, Kind: kind, Success: bgPipeDiffBoolPtr(ok), Message: msg,
			})
		case "can_delete_moved_torrent":
			h := strings.ToLower(act["hash"].(string))
			canDel := organization.CanDeleteMovedTorrent(ctx, transferClient, h, "MOVIEPILOT", nil)
			removed := false
			if canDel {
				if err := adapter.RemoveTorrent(ctx, h, true); err == nil {
					removed = true
				}
			}
			actionResults = append(actionResults, bgPipeDiffDeleteActionResult{
				ID: aid, Kind: kind, CanDelete: bgPipeDiffBoolPtr(canDel), Removed: bgPipeDiffBoolPtr(removed),
			})
		case "remove_downloading":
			h := strings.ToLower(act["hash"].(string))
			removed := linkage.RemoveDownloadingTask(ctx, h) == nil
			actionResults = append(actionResults, bgPipeDiffDeleteActionResult{
				ID: aid, Kind: kind, Removed: bgPipeDiffBoolPtr(removed),
			})
		}
	}
	bus.Close()

	rawEvts := linkage.DownloadDeletedEvents()
	delEvts := make([]bgPipeDiffDownloadDeletedEvt, 0, len(rawEvts))
	for _, e := range rawEvts {
		h, _ := e["hash"].(string)
		torrents, _ := e["torrents"].([]app.DownloadTransferTorrent)
		delEvts = append(delEvts, bgPipeDiffDownloadDeletedEvt{
			Hash: strings.ToLower(h), TorrentCount: len(torrents),
		})
	}

	dlFilesOut := make([]bgPipeDiffDLFileView, 0, len(store.dlFiles))
	for _, f := range store.dlFiles {
		rel := f.FullPath
		if r, err := filepath.Rel(sc.dlRoot, filepath.FromSlash(f.FullPath)); err == nil {
			rel = filepath.ToSlash(r)
		}
		dlFilesOut = append(dlFilesOut, bgPipeDiffDLFileView{
			ID: f.ID, DownloadHash: strings.ToLower(f.DownloadHash), RelPath: rel, State: f.State,
		})
	}
	sort.Slice(dlFilesOut, func(i, j int) bool { return dlFilesOut[i].ID < dlFilesOut[j].ID })

	trHistOut := make([]bgPipeDiffHistIDView, 0, len(store.trHist))
	for _, r := range store.trHist {
		trHistOut = append(trHistOut, bgPipeDiffHistIDView{
			ID: r.ID, DownloadHash: strings.ToLower(r.DownloadHash), Title: r.Title,
		})
	}
	sort.Slice(trHistOut, func(i, j int) bool { return trHistOut[i].ID < trHistOut[j].ID })

	res := bgPipeDiffDeleteLinkageResult{
		ActionResults:         actionResults,
		DownloadDeletedEvents: delEvts,
		DownloadFilesDB:       dlFilesOut,
		DownloadHistoryDB:     store.dlHist,
		TransferHistoryDB:     trHistOut,
		DownloadFilesDisk:     bgPipeDiffSnapshotDirTree(sc.dlRoot),
		LibraryFilesDisk:      bgPipeDiffSnapshotDirTree(sc.libRoot),
	}
	if downloaderName == "Transmission" {
		_, delCalls, remaining := fakeTR.Snapshot()
		remHashes := make([]string, 0, len(remaining))
		for h := range remaining {
			remHashes = append(remHashes, h)
		}
		sort.Strings(remHashes)
		res.TRDeleteCalls = delCalls
		res.TRRemainingHashes = remHashes
	} else {
		_, delCalls, _, remaining := fakeQB.Snapshot()
		remHashes := make([]string, 0, len(remaining))
		for h := range remaining {
			remHashes = append(remHashes, h)
		}
		sort.Strings(remHashes)
		res.QBDeleteCalls = delCalls
		res.QBRemainingHashes = remHashes
	}
	return res, nil
}

func bgPipeDiffRunV2DeleteLinkageForDownloader(
	repoRoot, v2Root, v2Python, downloaderName string,
	fakeQB *bgPipeDiffFakeQBServer,
	fakeTR *bgPipeDiffFakeTRServer,
) (bgPipeDiffDeleteLinkageResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-v2-bg-delete-*")
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupDeleteScenario(tmpDir, downloaderName)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}

	payload := map[string]any{
		"flow":                  "delete_linkage",
		"default_downloader":    downloaderName,
		"torrent_tag":           "MOVIEPILOT",
		"download_root":         filepath.ToSlash(sc.dlRoot),
		"library_root":          filepath.ToSlash(sc.libRoot),
		"seed_download_history": sc.dlHist,
		"seed_download_files":   sc.dlFiles,
		"seed_transfer_history": sc.trHist,
		"actions":               sc.actions,
		"seed_settings": map[string]any{
			"Directories": sc.dirsV2,
		},
	}
	if downloaderName == "Transmission" {
		fakeTR.Reset(sc.trTorrents)
		payload["tr_url"] = fakeTR.URL()
	} else {
		fakeQB.Reset(sc.qbTorrents, sc.qbFiles)
		payload["qb_url"] = fakeQB.URL()
	}

	env, err := bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python, payload)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	var out bgPipeDiffDeleteLinkageResult
	if err := json.Unmarshal(env.Result, &out); err != nil {
		return bgPipeDiffDeleteLinkageResult{}, fmt.Errorf("unmarshal v2 delete result: %w", err)
	}
	if downloaderName == "Transmission" {
		_, delCalls, remaining := fakeTR.Snapshot()
		remHashes := make([]string, 0, len(remaining))
		for h := range remaining {
			remHashes = append(remHashes, h)
		}
		sort.Strings(remHashes)
		out.TRDeleteCalls = delCalls
		out.TRRemainingHashes = remHashes
	} else {
		_, delCalls, _, remaining := fakeQB.Snapshot()
		remHashes := make([]string, 0, len(remaining))
		for h := range remaining {
			remHashes = append(remHashes, h)
		}
		sort.Strings(remHashes)
		out.QBDeleteCalls = delCalls
		out.QBRemainingHashes = remHashes
	}
	if out.TransferHistoryDB == nil {
		out.TransferHistoryDB = []bgPipeDiffHistIDView{}
	}
	return out, nil
}

// evaluateBGDeleteLinkageDifferential runs live Python V2 delete linkage vs Go's
// app.WireDownloadDeleteLinkage + events.Bus + DownloadDeleteLinkageRuntime / DownloaderTransferAdapter
// across BOTH qBittorrent AND Transmission.
func evaluateBGDeleteLinkageDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_delete_linkage"}
	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeTR := newBGPipeDiffFakeTRServer()
	defer fakeTR.Close()

	// ---- Suite A: qBittorrent ----
	v2QB, err := bgPipeDiffRunV2DeleteLinkageForDownloader(repoRoot, v2Root, v2Python, "qBittorrent", fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}
	goQB, err := bgPipeDiffRunGoDeleteLinkageForDownloader("qBittorrent", fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}

	sortQBDelCalls := func(in []bgPipeDiffQBDeleteCall) []bgPipeDiffQBDeleteCall {
		cp := append([]bgPipeDiffQBDeleteCall(nil), in...)
		sort.Slice(cp, func(i, j int) bool {
			li := strings.Join(cp[i].Hashes, ",") + ":" + cp[i].DeleteFiles
			lj := strings.Join(cp[j].Hashes, ",") + ":" + cp[j].DeleteFiles
			return li < lj
		})
		return cp
	}
	v2QBDel := sortQBDelCalls(v2QB.QBDeleteCalls)
	goQBDel := sortQBDelCalls(goQB.QBDeleteCalls)

	bgPipeDiffRecordCheck(&stats, addResult, "qb_delete_actions_outcomes",
		reflect.DeepEqual(v2QB.ActionResults, goQB.ActionResults),
		fmt.Sprintf("v2=%+v go=%+v", v2QB.ActionResults, goQB.ActionResults))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_delete_calls_exact",
		reflect.DeepEqual(v2QBDel, goQBDel),
		fmt.Sprintf("v2=%+v go=%+v", v2QBDel, goQBDel))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_remaining_torrents_preserved",
		reflect.DeepEqual(v2QB.QBRemainingHashes, goQB.QBRemainingHashes),
		fmt.Sprintf("v2=%v go=%v", v2QB.QBRemainingHashes, goQB.QBRemainingHashes))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_download_deleted_events_emitted",
		reflect.DeepEqual(v2QB.DownloadDeletedEvents, goQB.DownloadDeletedEvents),
		fmt.Sprintf("v2=%+v go=%+v", v2QB.DownloadDeletedEvents, goQB.DownloadDeletedEvents))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_download_files_db_state",
		reflect.DeepEqual(v2QB.DownloadFilesDB, goQB.DownloadFilesDB),
		fmt.Sprintf("v2=%+v go=%+v", v2QB.DownloadFilesDB, goQB.DownloadFilesDB))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_download_history_db_state",
		reflect.DeepEqual(v2QB.DownloadHistoryDB, goQB.DownloadHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2QB.DownloadHistoryDB, goQB.DownloadHistoryDB))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_transfer_history_db_state",
		reflect.DeepEqual(v2QB.TransferHistoryDB, goQB.TransferHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2QB.TransferHistoryDB, goQB.TransferHistoryDB))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_download_files_disk_state",
		reflect.DeepEqual(v2QB.DownloadFilesDisk, goQB.DownloadFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2QB.DownloadFilesDisk, goQB.DownloadFilesDisk))
	bgPipeDiffRecordCheck(&stats, addResult, "qb_library_files_disk_state",
		reflect.DeepEqual(v2QB.LibraryFilesDisk, goQB.LibraryFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2QB.LibraryFilesDisk, goQB.LibraryFilesDisk))

	// ---- Suite B: Transmission ----
	v2TR, err := bgPipeDiffRunV2DeleteLinkageForDownloader(repoRoot, v2Root, v2Python, "Transmission", fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}
	goTR, err := bgPipeDiffRunGoDeleteLinkageForDownloader("Transmission", fakeQB, fakeTR)
	if err != nil {
		return stats, err
	}

	sortTRDelCalls := func(in []bgPipeDiffTRDeleteCall) []bgPipeDiffTRDeleteCall {
		cp := append([]bgPipeDiffTRDeleteCall(nil), in...)
		sort.Slice(cp, func(i, j int) bool {
			li := fmt.Sprintf("%s:%v", strings.Join(cp[i].Hashes, ","), cp[i].DeleteLocalData)
			lj := fmt.Sprintf("%s:%v", strings.Join(cp[j].Hashes, ","), cp[j].DeleteLocalData)
			return li < lj
		})
		return cp
	}
	v2TRDel := sortTRDelCalls(v2TR.TRDeleteCalls)
	goTRDel := sortTRDelCalls(goTR.TRDeleteCalls)

	bgPipeDiffRecordCheck(&stats, addResult, "tr_delete_actions_outcomes",
		reflect.DeepEqual(v2TR.ActionResults, goTR.ActionResults),
		fmt.Sprintf("v2=%+v go=%+v", v2TR.ActionResults, goTR.ActionResults))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_delete_calls_exact",
		reflect.DeepEqual(v2TRDel, goTRDel),
		fmt.Sprintf("v2=%+v go=%+v", v2TRDel, goTRDel))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_remaining_torrents_preserved",
		reflect.DeepEqual(v2TR.TRRemainingHashes, goTR.TRRemainingHashes),
		fmt.Sprintf("v2=%v go=%v", v2TR.TRRemainingHashes, goTR.TRRemainingHashes))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_download_deleted_events_emitted",
		reflect.DeepEqual(v2TR.DownloadDeletedEvents, goTR.DownloadDeletedEvents),
		fmt.Sprintf("v2=%+v go=%+v", v2TR.DownloadDeletedEvents, goTR.DownloadDeletedEvents))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_download_files_db_state",
		reflect.DeepEqual(v2TR.DownloadFilesDB, goTR.DownloadFilesDB),
		fmt.Sprintf("v2=%+v go=%+v", v2TR.DownloadFilesDB, goTR.DownloadFilesDB))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_download_history_db_state",
		reflect.DeepEqual(v2TR.DownloadHistoryDB, goTR.DownloadHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2TR.DownloadHistoryDB, goTR.DownloadHistoryDB))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_transfer_history_db_state",
		reflect.DeepEqual(v2TR.TransferHistoryDB, goTR.TransferHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2TR.TransferHistoryDB, goTR.TransferHistoryDB))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_download_files_disk_state",
		reflect.DeepEqual(v2TR.DownloadFilesDisk, goTR.DownloadFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2TR.DownloadFilesDisk, goTR.DownloadFilesDisk))
	bgPipeDiffRecordCheck(&stats, addResult, "tr_library_files_disk_state",
		reflect.DeepEqual(v2TR.LibraryFilesDisk, goTR.LibraryFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2TR.LibraryFilesDisk, goTR.LibraryFilesDisk))

	return stats, nil
}
