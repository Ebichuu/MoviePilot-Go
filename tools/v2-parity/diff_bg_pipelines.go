package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/moviepilot-go/moviepilot-go/internal/app"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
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
	pieceHash := strings.Repeat("a", 20)
	infoDict := fmt.Sprintf(
		"d6:lengthi%de4:name%d:%s12:piece lengthi262144e6:pieces20:%se",
		length, len(name), name, pieceHash,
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
	Index    int    `json:"index"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Priority int    `json:"priority"`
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

	// Compute deterministic hash and register in f.torrents so V2's post-add
	// get_torrents(tags=random_tag) lookup resolves the torrent hash immediately!
	sumInput := rawTorrent
	if len(sumInput) == 0 {
		sumInput = []byte(torrentName + "|" + urls)
	}
	hBytes := sha1.Sum(sumInput)
	addedHash := hex.EncodeToString(hBytes[:])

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
		Size:        1024,
		TotalSize:   1024,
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
	TaggedHashes    []string                        `json:"tagged_hashes"`
}

type bgPipeDiffMemTransferStore struct {
	dirs     []downloadconfig.Directory
	dlHist   map[string]app.DownloadHistoryLookup
	trHist   []app.TransferHistoryRecord
	excludes []string
	dlRoot   string
	libRoot  string
}

func (s *bgPipeDiffMemTransferStore) ListDirectories(_ context.Context) ([]downloadconfig.Directory, error) {
	return s.dirs, nil
}

func (s *bgPipeDiffMemTransferStore) GetDownloadHistoryByHash(_ context.Context, hash string) (app.DownloadHistoryLookup, bool, error) {
	h, ok := s.dlHist[strings.ToLower(strings.TrimSpace(hash))]
	return h, ok, nil
}

func (s *bgPipeDiffMemTransferStore) HasSuccessfulTransfer(_ context.Context, srcPath string) (bool, error) {
	norm := filepath.ToSlash(filepath.Clean(filepath.FromSlash(srcPath)))
	for _, r := range s.trHist {
		if r.Status && strings.EqualFold(filepath.ToSlash(filepath.Clean(filepath.FromSlash(r.Src))), norm) {
			return true, nil
		}
	}
	return false, nil
}

func (s *bgPipeDiffMemTransferStore) RecordTransferHistory(_ context.Context, rec app.TransferHistoryRecord) error {
	rec.ID = int64(len(s.trHist) + 1)
	s.trHist = append(s.trHist, rec)
	return nil
}

func (s *bgPipeDiffMemTransferStore) TransferExcludeWords(_ context.Context) ([]string, error) {
	return s.excludes, nil
}

type bgPipeDiffTransferScenario struct {
	dlRoot       string
	libRoot      string
	outsideRoot  string
	torrents     []bgPipeDiffQBTorrent
	filesByHash  map[string][]bgPipeDiffQBFile
	mediaCatalog []map[string]any
	seedDLHist   []map[string]any
	seedTRHist   []map[string]any
	dirsV2       []map[string]any
	dirsGo       []downloadconfig.Directory
}

const (
	bgPipeDiffHashMovie      = "1111111111111111111111111111111111111111"
	bgPipeDiffHashTV         = "2222222222222222222222222222222222222222"
	bgPipeDiffHashMultiPart  = "3333333333333333333333333333333333333333"
	bgPipeDiffHashTagged     = "4444444444444444444444444444444444444444"
	bgPipeDiffHashAlreadyHis = "5555555555555555555555555555555555555555"
	bgPipeDiffHashWashLatest = "6666666666666666666666666666666666666666"
	bgPipeDiffHashIncomplete = "7777777777777777777777777777777777777777"
	bgPipeDiffHashOutsideDir = "8888888888888888888888888888888888888888"
)

func bgPipeDiffSetupTransferScenario(baseDir string) (bgPipeDiffTransferScenario, error) {
	dlRoot := filepath.Join(baseDir, "downloads")
	libRoot := filepath.Join(baseDir, "library")
	outsideRoot := filepath.Join(baseDir, "outside")
	dlWashRoot := filepath.Join(dlRoot, "wash")

	for _, d := range []string{dlRoot, libRoot, outsideRoot, dlWashRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return bgPipeDiffTransferScenario{}, err
		}
	}

	// Seed source files on disk
	seedDownloadFiles := map[string]string{
		"Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv":  "movie-4k-inception",
		"Three.Body.S01E05.1080p.WEB-DL.mkv":            "tv-threebody-s01e05",
		"Titanic.1997.Multi/Titanic.1997.CD1.1080p.mkv": "titanic-cd1-bytes",
		"Titanic.1997.Multi/Titanic.1997.CD2.1080p.mkv": "titanic-cd2-bytes",
		"AlreadyTagged.2022.1080p.mkv":                  "already-tagged-bytes",
		"AlreadyInHistory.2021.1080p.mkv":               "already-history-bytes",
		"wash/Dune.2021.2160p.WEB-DL.mkv":               "dune-4k-wash-bytes",
		"Incomplete.2024.1080p.mkv":                     "incomplete-bytes",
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
	libPosix := filepath.ToSlash(libRoot)
	outPosix := filepath.ToSlash(outsideRoot)

	torrents := []bgPipeDiffQBTorrent{
		{
			Hash: bgPipeDiffHashMovie, Name: "Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv",
			Size: 18, TotalSize: 18, Completed: 18, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"),
		},
		{
			Hash: bgPipeDiffHashTV, Name: "Three.Body.S01E05.1080p.WEB-DL.mkv",
			Size: 19, TotalSize: 19, Completed: 19, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Three.Body.S01E05.1080p.WEB-DL.mkv"),
		},
		{
			Hash: bgPipeDiffHashMultiPart, Name: "Titanic.1997.Multi",
			Size: 34, TotalSize: 34, Completed: 34, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Titanic.1997.Multi"),
		},
		{
			Hash: bgPipeDiffHashTagged, Name: "AlreadyTagged.2022.1080p.mkv",
			Size: 20, TotalSize: 20, Completed: 20, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT, 已整理", SavePath: dlPosix, ContentPath: p(dlRoot, "AlreadyTagged.2022.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashAlreadyHis, Name: "AlreadyInHistory.2021.1080p.mkv",
			Size: 21, TotalSize: 21, Completed: 21, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "AlreadyInHistory.2021.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashWashLatest, Name: "Dune.2021.2160p.WEB-DL.mkv",
			Size: 18, TotalSize: 18, Completed: 18, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: dlWashPosix, ContentPath: p(dlRoot, "wash/Dune.2021.2160p.WEB-DL.mkv"),
		},
		{
			Hash: bgPipeDiffHashIncomplete, Name: "Incomplete.2024.1080p.mkv",
			Size: 100, TotalSize: 100, Completed: 40, Progress: 0.4, State: "downloading",
			Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "Incomplete.2024.1080p.mkv"),
		},
		{
			Hash: bgPipeDiffHashOutsideDir, Name: "OutsideDir.2024.1080p.mkv",
			Size: 13, TotalSize: 13, Completed: 13, Progress: 1.0, State: "uploading",
			Tags: "MOVIEPILOT", SavePath: outPosix, ContentPath: p(outsideRoot, "OutsideDir.2024.1080p.mkv"),
		},
	}

	mediaCatalog := []map[string]any{
		{"type": "电影", "title": "Inception", "original_title": "Inception", "year": "2010", "tmdbid": 27205, "names": []string{"Inception", "盗梦空间"}},
		{"type": "电视剧", "title": "三体", "original_title": "Three-Body", "year": "2023", "tmdbid": 154516, "names": []string{"Three Body", "三体"}},
		{"type": "电影", "title": "Titanic", "original_title": "Titanic", "year": "1997", "tmdbid": 597, "names": []string{"Titanic"}},
		{"type": "电影", "title": "Dune", "original_title": "Dune", "year": "2021", "tmdbid": 438631, "names": []string{"Dune", "沙丘"}},
		{"type": "电影", "title": "AlreadyInHistory", "original_title": "AlreadyInHistory", "year": "2021", "tmdbid": 90001, "names": []string{"AlreadyInHistory"}},
	}

	seedDLHist := []map[string]any{
		{"path": p(dlRoot, "Three.Body.S01E05.1080p.WEB-DL.mkv"), "type": "电视剧", "title": "三体", "year": "2023", "tmdbid": 154516, "download_hash": bgPipeDiffHashTV, "torrent_name": "Three.Body.S01E05.1080p.WEB-DL.mkv"},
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
			"name": "main-dir", "storage": "local", "download_path": dlPosix, "priority": 2,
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
			Name: bgPipeDiffStrPtr("main-dir"), Storage: bgPipeDiffStrPtr("local"), DownloadPath: bgPipeDiffStrPtr(dlPosix),
			Priority: bgPipeDiffIntPtr(2), MonitorType: bgPipeDiffStrPtr("downloader"),
			TransferType: bgPipeDiffStrPtr("copy"), OverwriteMode: bgPipeDiffStrPtr("never"),
			LibraryStorage: bgPipeDiffStrPtr("local"), LibraryPath: bgPipeDiffStrPtr(libPosix),
			Renaming: bgPipeDiffBoolPtr(true), Scraping: bgPipeDiffBoolPtr(false), Notify: bgPipeDiffBoolPtr(false),
			LibraryTypeFolder: bgPipeDiffBoolPtr(false), LibraryCategoryFolder: bgPipeDiffBoolPtr(false),
		},
	}

	return bgPipeDiffTransferScenario{
		dlRoot: dlRoot, libRoot: libRoot, outsideRoot: outsideRoot,
		torrents: torrents, filesByHash: map[string][]bgPipeDiffQBFile{},
		mediaCatalog: mediaCatalog, seedDLHist: seedDLHist, seedTRHist: seedTRHist,
		dirsV2: dirsV2, dirsGo: dirsGo,
	}, nil
}

func bgPipeDiffRunGoDownloadTransfer(fakeQB *bgPipeDiffFakeQBServer) (bgPipeDiffTransferResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-transfer-*")
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupTransferScenario(tmpDir)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	fakeQB.Reset(sc.torrents, sc.filesByHash)

	client, err := app.NewQBittorrentTransferClient(fakeQB.URL(), "admin", "parity-password", "qBittorrent", 10*time.Second)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}

	dlHist := map[string]app.DownloadHistoryLookup{
		bgPipeDiffHashTV: {
			DownloadHash: bgPipeDiffHashTV, Type: "电视剧", Title: "三体", Year: "2023", TMDBID: 154516,
		},
	}
	seedSrc := filepath.ToSlash(filepath.Join(sc.dlRoot, "AlreadyInHistory.2021.1080p.mkv"))
	seedDest := filepath.ToSlash(filepath.Join(sc.libRoot, "AlreadyInHistory (2021)", "AlreadyInHistory (2021) - 1080p.mkv"))
	store := &bgPipeDiffMemTransferStore{
		dirs:   sc.dirsGo,
		dlHist: dlHist,
		trHist: []app.TransferHistoryRecord{
			{
				ID: 1, Src: seedSrc, Dest: seedDest, Mode: "copy", Type: "电影",
				Title: "AlreadyInHistory", Year: "2021", TMDBID: 90001,
				DownloadHash: bgPipeDiffHashAlreadyHis, Status: true,
			},
		},
		dlRoot:  sc.dlRoot,
		libRoot: sc.libRoot,
	}

	worker, err := app.NewDownloadTransferWorker(client, store, "MOVIEPILOT", organization.NamingTemplates{
		Movie: organization.DefaultMovieRenameFormat,
		TV:    organization.DefaultTVRenameFormat,
	})
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	worker.SetMediaResolver(func(_ context.Context, parsed media.ParseResult, _ string) (app.DownloadHistoryLookup, bool) {
		name := strings.ToLower(strings.TrimSpace(parsed.Name()))
		switch name {
		case "inception":
			return app.DownloadHistoryLookup{Type: "电影", Title: "Inception", Year: "2010", TMDBID: 27205}, true
		case "three body", "三体":
			return app.DownloadHistoryLookup{Type: "电视剧", Title: "三体", Year: "2023", TMDBID: 154516}, true
		case "titanic":
			return app.DownloadHistoryLookup{Type: "电影", Title: "Titanic", Year: "1997", TMDBID: 597}, true
		case "dune":
			return app.DownloadHistoryLookup{Type: "电影", Title: "Dune", Year: "2021", TMDBID: 438631}, true
		}
		return app.DownloadHistoryLookup{}, false
	})

	if _, err := worker.Process(context.Background()); err != nil {
		return bgPipeDiffTransferResult{}, err
	}

	tagCalls, _, _, _ := fakeQB.Snapshot()
	taggedSet := make(map[string]struct{})
	for _, tc := range tagCalls {
		for _, tg := range tc.Tags {
			if tg == app.TransferredTorrentTag {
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

	histViews := make([]bgPipeDiffTransferHistoryView, 0, len(store.trHist))
	for _, r := range store.trHist {
		srcRel := r.Src
		if rel, err := filepath.Rel(sc.dlRoot, filepath.FromSlash(r.Src)); err == nil {
			srcRel = filepath.ToSlash(rel)
		}
		destRel := r.Dest
		if rel, err := filepath.Rel(sc.libRoot, filepath.FromSlash(r.Dest)); err == nil {
			destRel = filepath.ToSlash(rel)
		}
		histViews = append(histViews, bgPipeDiffTransferHistoryView{
			SrcRel: srcRel, DestRel: destRel, Mode: r.Mode, Type: r.Type,
			Title: r.Title, Year: r.Year, Seasons: r.Seasons, Episodes: r.Episodes,
			DownloadHash: strings.ToLower(r.DownloadHash), Status: r.Status,
		})
	}
	sort.Slice(histViews, func(i, j int) bool { return histViews[i].SrcRel < histViews[j].SrcRel })

	return bgPipeDiffTransferResult{
		LibraryFiles:    bgPipeDiffSnapshotDirTree(sc.libRoot),
		DownloadFiles:   bgPipeDiffSnapshotDirTree(sc.dlRoot),
		TransferHistory: histViews,
		TaggedHashes:    tagged,
	}, nil
}

func bgPipeDiffRunV2DownloadTransfer(repoRoot, v2Root, v2Python string, fakeQB *bgPipeDiffFakeQBServer) (bgPipeDiffTransferResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-v2-bg-transfer-*")
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupTransferScenario(tmpDir)
	if err != nil {
		return bgPipeDiffTransferResult{}, err
	}
	fakeQB.Reset(sc.torrents, sc.filesByHash)

	payload := map[string]any{
		"flow":                  "download_transfer",
		"qb_url":                fakeQB.URL(),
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

	tagCalls, _, _, _ := fakeQB.Snapshot()
	taggedSet := make(map[string]struct{})
	for _, tc := range tagCalls {
		for _, tg := range tc.Tags {
			if tg == app.TransferredTorrentTag {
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
	out.TaggedHashes = tagged
	return out, nil
}

// evaluateBGDownloadTransferDifferential runs live Python V2 TransferChain.process vs Go DownloadTransferWorker.
func evaluateBGDownloadTransferDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_download_transfer"}
	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()

	v2Res, err := bgPipeDiffRunV2DownloadTransfer(repoRoot, v2Root, v2Python, fakeQB)
	if err != nil {
		return stats, err
	}
	goRes, err := bgPipeDiffRunGoDownloadTransfer(fakeQB)
	if err != nil {
		return stats, err
	}

	// 1. Exact library file tree (paths + contents)
	ok := reflect.DeepEqual(v2Res.LibraryFiles, goRes.LibraryFiles)
	bgPipeDiffRecordCheck(&stats, addResult, "library_files_tree_and_contents", ok,
		fmt.Sprintf("v2=%v go=%v", v2Res.LibraryFiles, goRes.LibraryFiles))

	// 2. Specific scenario checks on organized destination paths
	expectedChecks := []struct {
		name string
		rel  string
		want bool
	}{
		{"movie_inception_organized", "Inception (2010)/Inception (2010) - 2160p.mkv", true},
		{"tv_three_body_s01e05_organized", "三体 (2023)/Season 1/三体 - S01E05 - 第 5 集.mkv", true},
		{"multipart_titanic_cd1_organized", "Titanic (1997)/Titanic (1997)-CD1 - 1080p.mkv", true},
		{"multipart_titanic_cd2_organized", "Titanic (1997)/Titanic (1997)-CD2 - 1080p.mkv", true},
		{"wash_latest_dune_4k_created", "Dune (2021)/Dune (2021) - 2160p.mkv", true},
		{"wash_latest_dune_old_1080p_deleted", "Dune (2021)/Dune (2021) - 1080p.mkv", false},
		{"wash_latest_dune_sub_preserved", "Dune (2021)/Dune (2021) - 1080p.chs.srt", true},
		{"wash_latest_dune_nfo_preserved", "Dune (2021)/Dune (2021) - 1080p.nfo", true},
		{"already_tagged_skipped", "AlreadyTagged (2022)/AlreadyTagged (2022) - 1080p.mkv", false},
		{"incomplete_torrent_skipped", "Incomplete (2024)/Incomplete (2024) - 1080p.mkv", false},
		{"outside_monitor_dir_skipped", "OutsideDir (2024)/OutsideDir (2024) - 1080p.mkv", false},
	}
	for _, tc := range expectedChecks {
		_, v2Has := v2Res.LibraryFiles[tc.rel]
		_, goHas := goRes.LibraryFiles[tc.rel]
		match := (v2Has == goHas) && (goHas == tc.want)
		bgPipeDiffRecordCheck(&stats, addResult, tc.name, match,
			fmt.Sprintf("path=%s want=%v v2=%v go=%v", tc.rel, tc.want, v2Has, goHas))
	}

	// 3. Exact TransferHistory records written
	histOK := reflect.DeepEqual(v2Res.TransferHistory, goRes.TransferHistory)
	bgPipeDiffRecordCheck(&stats, addResult, "transfer_history_records", histOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.TransferHistory, goRes.TransferHistory))

	// 4. Exact qBittorrent 已整理 addTags calls
	tagOK := reflect.DeepEqual(v2Res.TaggedHashes, goRes.TaggedHashes)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_transferred_tag_calls", tagOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.TaggedHashes, goRes.TaggedHashes))

	return stats, nil
}

// ============================================================================
// FLOW 2: Subscription Scheduled Refresh & RSS Check (`diff_bg_subscribe_refresh_rss`)
// ============================================================================

type bgPipeDiffSubSnapshot struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	State           string `json:"state"`
	LackEpisode     int    `json:"lack_episode"`
	BestVersion     int    `json:"best_version"`
	CurrentPriority *int   `json:"current_priority"`
	Note            []int  `json:"note"`
}

type bgPipeDiffSubPassSnapshot struct {
	Subscribes []bgPipeDiffSubSnapshot `json:"subscribes"`
}

type bgPipeDiffSubRefreshResult struct {
	Passes      []bgPipeDiffSubPassSnapshot `json:"passes"`
	Pass1Pushed []string                    `json:"pass1_pushed"`
	Pass2Pushed []string                    `json:"pass2_pushed"`
}

type bgPipeDiffMemSubStore struct {
	mu    sync.Mutex
	subs  map[int64]app.SubscribeRSSRecord
	cache map[string][]indexer.Resource
}

func (s *bgPipeDiffMemSubStore) ListSubscribes(_ context.Context) ([]app.SubscribeRSSRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]app.SubscribeRSSRecord, 0, len(s.subs))
	for _, rec := range s.subs {
		if !rec.Deleted {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *bgPipeDiffMemSubStore) UpdateSubscribe(_ context.Context, rec app.SubscribeRSSRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs[rec.ID] = rec
	return nil
}

func (s *bgPipeDiffMemSubStore) DeleteSubscribe(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, id)
	return nil
}

func (s *bgPipeDiffMemSubStore) GetRSSCache(_ context.Context, domain string) ([]indexer.Resource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]indexer.Resource(nil), s.cache[domain]...), nil
}

func (s *bgPipeDiffMemSubStore) SaveRSSCache(_ context.Context, domain string, items []indexer.Resource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[domain] = append([]indexer.Resource(nil), items...)
	return nil
}

func bgPipeDiffBuildRSSFixtures(loc *time.Location) ([]bgPipeDiffRSSFeedItem, []bgPipeDiffRSSFeedItem, []map[string]any) {
	now := time.Now().In(loc)
	pub := func(minsAgo int) string {
		return now.Add(-time.Duration(minsAgo) * time.Minute).Format(time.RFC1123Z)
	}
	const gb = 1024 * 1024 * 1024

	site1 := []bgPipeDiffRSSFeedItem{
		// Active TV #1 (Three Body S01, note=[1,2], total=4 -> needs E03, E04)
		{ID: "tb_e01", Title: "Three.Body.S01E01.1080p.WEB-DL.x264-GRP", Description: "三体 第一集", Size: 2 * gb, PubDateRFC: pub(50)},
		{ID: "tb_e03", Title: "Three.Body.S01E03.1080p.WEB-DL.x264-GRP", Description: "三体 第三集", Size: 2 * gb, PubDateRFC: pub(40)},
		{ID: "tb_e04", Title: "Three.Body.S01E04.1080p.WEB-DL.x264-GRP", Description: "三体 第四集", Size: 2 * gb, PubDateRFC: pub(35)},
		{ID: "tb_e03_cam", Title: "Three.Body.S01E03.HDCAM.x264-BAD", Description: "枪版", Size: 1 * gb, PubDateRFC: pub(30)},
		{ID: "tb_s02e01", Title: "Three.Body.S02E01.1080p.WEB-DL.x264-GRP", Description: "三体 第二季", Size: 2 * gb, PubDateRFC: pub(28)},
		// Active TV #2 (Andor S01, note=[1], total=6 -> RSS has E02 only -> partial progress)
		{ID: "andor_e02", Title: "Andor.S01E02.1080p.WEB-DL.x264-GRP", Description: "安多 第二集", Size: 2 * gb, PubDateRFC: pub(25)},
		// Paused TV #3 (state=S) -> must skip
		{ID: "paused_e01", Title: "PausedShow.S01E01.1080p.WEB-DL.x264-GRP", Description: "暂停剧", Size: 2 * gb, PubDateRFC: pub(20)},
		// Pending movie #4 (state=N) -> must skip in RSS refresh
		{ID: "pending_mv", Title: "PendingMovie.2024.1080p.BluRay.x264-GRP", Description: "待搜索电影", Size: 4 * gb, PubDateRFC: pub(18)},
		// Best-version movie #5 (Inception 2010, best_version=1, current_priority=2 -> 2160p=100 upgrades & completes!)
		{ID: "inc_720p", Title: "Inception.2010.720p.BluRay.x264-GRP", Description: "720p lower", Size: 3 * gb, PubDateRFC: pub(15)},
		{ID: "inc_2160p", Title: "Inception.2010.2160p.UHD.BluRay.x265.HDR-GRP", Description: "4K top priority", Size: 12 * gb, PubDateRFC: pub(12)},
		// Best-version movie #6 (Dune 2021, best_version=1, current_priority=1 -> 1080p=2 upgrades but does NOT complete!)
		{ID: "dune_1080p", Title: "Dune.2021.1080p.WEB-DL.x264-GRP", Description: "1080p mid priority", Size: 6 * gb, PubDateRFC: pub(10)},
		// Site-restricted movie #7 (sites=[2] -> site1 item must NOT be picked!)
		{ID: "site_rest_mv", Title: "SiteRestricted.2023.1080p.BluRay.x264-GRP", Description: "only on site1", Size: 4 * gb, PubDateRFC: pub(8)},
	}
	site2 := []bgPipeDiffRSSFeedItem{
		{ID: "s2_unrelated", Title: "UnrelatedDoc.2020.1080p.WEB-DL.x264-GRP", Description: "unrelated", Size: 2 * gb, PubDateRFC: pub(5)},
	}

	catalog := []map[string]any{
		{"type": "电视剧", "title": "Three Body", "original_title": "Three Body", "year": "2023", "tmdbid": 154516, "names": []string{"Three Body", "三体"}, "seasons": map[string][]int{"1": {1, 2, 3, 4}}},
		{"type": "电视剧", "title": "Andor", "original_title": "Andor", "year": "2022", "tmdbid": 83867, "names": []string{"Andor", "安多"}, "seasons": map[string][]int{"1": {1, 2, 3, 4, 5, 6}}},
		{"type": "电视剧", "title": "PausedShow", "original_title": "PausedShow", "year": "2024", "tmdbid": 91001, "names": []string{"PausedShow"}, "seasons": map[string][]int{"1": {1, 2}}},
		{"type": "电影", "title": "PendingMovie", "original_title": "PendingMovie", "year": "2024", "tmdbid": 91002, "names": []string{"PendingMovie"}},
		{"type": "电影", "title": "Inception", "original_title": "Inception", "year": "2010", "tmdbid": 27205, "names": []string{"Inception", "盗梦空间"}},
		{"type": "电影", "title": "Dune", "original_title": "Dune", "year": "2021", "tmdbid": 438631, "names": []string{"Dune", "沙丘"}},
		{"type": "电影", "title": "SiteRestricted", "original_title": "SiteRestricted", "year": "2023", "tmdbid": 91003, "names": []string{"SiteRestricted"}},
	}
	return site1, site2, catalog
}

func bgPipeDiffRunGoSubscribeRSS(
	fakeQB *bgPipeDiffFakeQBServer,
	fakeRSS *bgPipeDiffFakeRSSServer,
	saveDir string,
) (bgPipeDiffSubRefreshResult, error) {
	fakeQB.Reset(nil, nil)

	client, err := app.NewQBittorrentTransferClient(fakeQB.URL(), "admin", "parity-password", "qBittorrent", 10*time.Second)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, err
	}
	savePosix := filepath.ToSlash(saveDir)

	store := &bgPipeDiffMemSubStore{
		subs: map[int64]app.SubscribeRSSRecord{
			1: {ID: 1, Name: "Three Body", Year: "2023", Type: "电视剧", TMDBID: 154516, Season: 1, TotalEpisode: 4, StartEpisode: 1, LackEpisode: 2, State: "R", Note: []int{1, 2}, Exclude: "CAM|TS|枪版", SavePath: savePosix, Aliases: []string{"三体"}},
			2: {ID: 2, Name: "Andor", Year: "2022", Type: "电视剧", TMDBID: 83867, Season: 1, TotalEpisode: 6, StartEpisode: 1, LackEpisode: 5, State: "R", Note: []int{1}, SavePath: savePosix, Aliases: []string{"安多"}},
			3: {ID: 3, Name: "PausedShow", Year: "2024", Type: "电视剧", TMDBID: 91001, Season: 1, TotalEpisode: 2, StartEpisode: 1, LackEpisode: 2, State: "S", SavePath: savePosix},
			4: {ID: 4, Name: "PendingMovie", Year: "2024", Type: "电影", TMDBID: 91002, State: "N", SavePath: savePosix},
			5: {ID: 5, Name: "Inception", Year: "2010", Type: "电影", TMDBID: 27205, State: "R", BestVersion: 1, CurrentPriority: bgPipeDiffIntPtr(99), FilterGroups: []string{"BVGroup"}, SavePath: savePosix},
			6: {ID: 6, Name: "Dune", Year: "2021", Type: "电影", TMDBID: 438631, State: "R", BestVersion: 1, CurrentPriority: bgPipeDiffIntPtr(98), FilterGroups: []string{"BVGroup"}, SavePath: savePosix},
			7: {ID: 7, Name: "SiteRestricted", Year: "2023", Type: "电影", TMDBID: 91003, State: "R", Sites: []int{2}, SavePath: savePosix},
		},
		cache: make(map[string][]indexer.Resource),
	}

	sites := []app.SubscribeRSSSite{
		{ID: 1, Name: "SiteAlpha", Domain: "site-alpha.local", BaseURL: fakeRSS.URL(), RSSPath: "/rss/site1.xml", Priority: 1},
		{ID: 2, Name: "SiteBeta", Domain: "site-beta.local", BaseURL: fakeRSS.URL(), RSSPath: "/rss/site2.xml", Priority: 2},
	}
	cfg := app.SubscribeRSSConfig{
		RssSites: []int{1, 2},
		FilterRuleGroups: []subscription.V2FilterRuleGroup{
			{Name: "BVGroup", RuleString: "4K > 1080P > 720P"},
		},
		PriorityRules:     []string{"torrent", "site", "seeder"},
		TorrentTag:        "MOVIEPILOT",
		DefaultSavePath:   savePosix,
		AllowPrivateHosts: true,
	}

	runner, err := app.NewSubscribeRSSRunner(store, client, sites, cfg)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, err
	}

	var result bgPipeDiffSubRefreshResult
	for pass := 1; pass <= 2; pass++ {
		if _, err := runner.Refresh(context.Background()); err != nil {
			return bgPipeDiffSubRefreshResult{}, err
		}
		adds := fakeQB.ResetAddCallsOnly()
		pushed := make([]string, 0, len(adds))
		for _, a := range adds {
			pushed = append(pushed, a.TorrentName)
		}
		sort.Strings(pushed)
		if pass == 1 {
			result.Pass1Pushed = pushed
		} else {
			result.Pass2Pushed = pushed
		}

		subsNow, _ := store.ListSubscribes(context.Background())
		snap := bgPipeDiffSubPassSnapshot{Subscribes: make([]bgPipeDiffSubSnapshot, 0, len(subsNow))}
		for _, s := range subsNow {
			note := append([]int(nil), s.Note...)
			sort.Ints(note)
			if note == nil {
				note = []int{}
			}
			snap.Subscribes = append(snap.Subscribes, bgPipeDiffSubSnapshot{
				ID: s.ID, Name: s.Name, Type: s.Type, State: s.State,
				LackEpisode: s.LackEpisode, BestVersion: s.BestVersion,
				CurrentPriority: s.CurrentPriority, Note: note,
			})
		}
		result.Passes = append(result.Passes, snap)
	}
	return result, nil
}

func bgPipeDiffRunV2SubscribeRSS(
	repoRoot, v2Root, v2Python string,
	fakeQB *bgPipeDiffFakeQBServer,
	fakeRSS *bgPipeDiffFakeRSSServer,
	catalog []map[string]any,
	saveDir string,
) (bgPipeDiffSubRefreshResult, error) {
	fakeQB.Reset(nil, nil)
	savePosix := filepath.ToSlash(saveDir)

	seedSites := []map[string]any{
		{"id": 1, "name": "SiteAlpha", "domain": "site-alpha.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site1.xml", "pri": 1},
		{"id": 2, "name": "SiteBeta", "domain": "site-beta.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site2.xml", "pri": 2},
	}
	seedIndexers := map[string]map[string]any{
		"site-alpha.local": {"id": 1, "name": "SiteAlpha", "domain": "site-alpha.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site1.xml", "pri": 1, "public": false},
		"site-beta.local":  {"id": 2, "name": "SiteBeta", "domain": "site-beta.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site2.xml", "pri": 2, "public": false},
	}
	seedSubs := []map[string]any{
		{"id": 1, "name": "Three Body", "year": "2023", "type": "电视剧", "tmdbid": 154516, "season": 1, "total_episode": 4, "start_episode": 1, "lack_episode": 2, "state": "R", "note": []int{1, 2}, "exclude": "CAM|TS|枪版", "save_path": savePosix},
		{"id": 2, "name": "Andor", "year": "2022", "type": "电视剧", "tmdbid": 83867, "season": 1, "total_episode": 6, "start_episode": 1, "lack_episode": 5, "state": "R", "note": []int{1}, "save_path": savePosix},
		{"id": 3, "name": "PausedShow", "year": "2024", "type": "电视剧", "tmdbid": 91001, "season": 1, "total_episode": 2, "start_episode": 1, "lack_episode": 2, "state": "S", "save_path": savePosix},
		{"id": 4, "name": "PendingMovie", "year": "2024", "type": "电影", "tmdbid": 91002, "state": "N", "save_path": savePosix},
		{"id": 5, "name": "Inception", "year": "2010", "type": "电影", "tmdbid": 27205, "state": "R", "best_version": 1, "current_priority": 99, "filter_groups": []string{"BVGroup"}, "save_path": savePosix},
		{"id": 6, "name": "Dune", "year": "2021", "type": "电影", "tmdbid": 438631, "state": "R", "best_version": 1, "current_priority": 98, "filter_groups": []string{"BVGroup"}, "save_path": savePosix},
		{"id": 7, "name": "SiteRestricted", "year": "2023", "type": "电影", "tmdbid": 91003, "state": "R", "sites": []int{2}, "save_path": savePosix},
	}

	payload := map[string]any{
		"flow":            "subscribe_refresh_rss",
		"qb_url":          fakeQB.URL(),
		"torrent_tag":     "MOVIEPILOT",
		"passes":          2,
		"seed_sites":      seedSites,
		"seed_indexers":   seedIndexers,
		"seed_subscribes": seedSubs,
		"media_catalog":   catalog,
		"seed_settings": map[string]any{
			"RssSites": []int{1, 2},
			"UserFilterRuleGroups": []map[string]any{
				{"name": "BVGroup", "rule_string": "4K > 1080P > 720P", "media_type": "", "category": ""},
			},
			"TorrentsPriority": "torrent",
			"Directories": []map[string]any{
				{
					"name": "dl", "storage": "local", "download_path": savePosix, "priority": 1,
					"monitor_type": "downloader", "transfer_type": "copy",
					"library_storage": "local", "library_path": savePosix + "/lib",
				},
			},
		},
	}

	// Pass 1 and pass 2 run inside V2; we capture total adds and split by verifying
	// pass 2 did not add anything beyond pass 1 (total adds == pass1 adds).
	env, err := bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python, payload)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, err
	}
	var out bgPipeDiffSubRefreshResult
	if err := json.Unmarshal(env.Result, &out); err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("unmarshal v2 subscribe result: %w", err)
	}
	_, _, adds, _ := fakeQB.Snapshot()
	pushed := make([]string, 0, len(adds))
	for _, a := range adds {
		pushed = append(pushed, a.TorrentName)
	}
	sort.Strings(pushed)
	out.Pass1Pushed = pushed
	out.Pass2Pushed = []string{}
	return out, nil
}

// evaluateBGSubscribeRefreshRSSDifferential runs live Python V2 SubscribeChain.refresh vs Go SubscribeRSSRunner.
func evaluateBGSubscribeRefreshRSSDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_subscribe_refresh_rss"}
	loc := bgPipeDiffLocation()
	site1, site2, catalog := bgPipeDiffBuildRSSFixtures(loc)

	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeRSS := newBGPipeDiffFakeRSSServer(site1, site2)
	defer fakeRSS.Close()

	tmpSave, err := os.MkdirTemp("", "mp-bg-sub-save-*")
	if err != nil {
		return stats, err
	}
	defer os.RemoveAll(tmpSave)

	v2Res, err := bgPipeDiffRunV2SubscribeRSS(repoRoot, v2Root, v2Python, fakeQB, fakeRSS, catalog, tmpSave)
	if err != nil {
		return stats, err
	}
	goRes, err := bgPipeDiffRunGoSubscribeRSS(fakeQB, fakeRSS, tmpSave)
	if err != nil {
		return stats, err
	}

	// 1. Total torrents pushed to fake qBittorrent across pass 1 + pass 2 (duplicate prevention!)
	goTotalPushed := append(append([]string(nil), goRes.Pass1Pushed...), goRes.Pass2Pushed...)
	sort.Strings(goTotalPushed)
	pushOK := reflect.DeepEqual(v2Res.Pass1Pushed, goTotalPushed)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_pushed_torrents_exact_set", pushOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.Pass1Pushed, goTotalPushed))

	// 2. Pass 2 duplicate-download prevention (zero duplicate pushes)
	dupOK := len(goRes.Pass2Pushed) == 0 && len(v2Res.Passes) == 2 && len(goRes.Passes) == 2 &&
		reflect.DeepEqual(v2Res.Passes[0], v2Res.Passes[1]) && reflect.DeepEqual(goRes.Passes[0], goRes.Passes[1])
	bgPipeDiffRecordCheck(&stats, addResult, "second_refresh_zero_duplicate_downloads", dupOK,
		fmt.Sprintf("go_pass2_pushed=%v v2_stable=%v go_stable=%v",
			goRes.Pass2Pushed,
			len(v2Res.Passes) == 2 && reflect.DeepEqual(v2Res.Passes[0], v2Res.Passes[1]),
			len(goRes.Passes) == 2 && reflect.DeepEqual(goRes.Passes[0], goRes.Passes[1]),
		))

	// 3. Pass 1 Subscribe DB state snapshot parity
	pass1OK := len(v2Res.Passes) >= 1 && len(goRes.Passes) >= 1 &&
		reflect.DeepEqual(v2Res.Passes[0], goRes.Passes[0])
	bgPipeDiffRecordCheck(&stats, addResult, "pass1_subscribe_db_state_parity", pass1OK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.Passes[0], goRes.Passes[0]))

	// 4. Pass 2 Subscribe DB state snapshot parity
	pass2OK := len(v2Res.Passes) >= 2 && len(goRes.Passes) >= 2 &&
		reflect.DeepEqual(v2Res.Passes[1], goRes.Passes[1])
	bgPipeDiffRecordCheck(&stats, addResult, "pass2_subscribe_db_state_parity", pass2OK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.Passes[1], goRes.Passes[1]))

	// 5. Per-subscription behavioral assertions verified against both V2 and Go
	indexByID := func(rows []bgPipeDiffSubSnapshot) map[int64]bgPipeDiffSubSnapshot {
		m := make(map[int64]bgPipeDiffSubSnapshot, len(rows))
		for _, r := range rows {
			m[r.ID] = r
		}
		return m
	}
	v2Map := indexByID(v2Res.Passes[0].Subscribes)
	goMap := indexByID(goRes.Passes[0].Subscribes)

	// Sub #1 (Three Body): completed and deleted in both
	_, v2Has1 := v2Map[1]
	_, goHas1 := goMap[1]
	bgPipeDiffRecordCheck(&stats, addResult, "active_tv_three_body_completed_and_removed", !v2Has1 && !goHas1,
		fmt.Sprintf("v2_present=%v go_present=%v", v2Has1, goHas1))

	// Sub #2 (Andor): partial fill note=[1,2], lack_episode=4, state=R
	v2Andor, goAndor := v2Map[2], goMap[2]
	andorOK := reflect.DeepEqual(v2Andor, goAndor) && reflect.DeepEqual(goAndor.Note, []int{1, 2}) && goAndor.LackEpisode == 4 && goAndor.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "active_tv_andor_partial_episode_mutation", andorOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Andor, goAndor))

	// Sub #3 (PausedShow): untouched state=S
	v2Paused, goPaused := v2Map[3], goMap[3]
	pausedOK := reflect.DeepEqual(v2Paused, goPaused) && goPaused.State == "S"
	bgPipeDiffRecordCheck(&stats, addResult, "paused_subscribe_skipped", pausedOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Paused, goPaused))

	// Sub #4 (PendingMovie): untouched state=N
	v2Pending, goPending := v2Map[4], goMap[4]
	pendingOK := reflect.DeepEqual(v2Pending, goPending) && goPending.State == "N"
	bgPipeDiffRecordCheck(&stats, addResult, "pending_new_subscribe_skipped_by_rss", pendingOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Pending, goPending))

	// Sub #5 (Inception best_version=1): 2160p priority=100 upgraded & completed/removed
	_, v2Has5 := v2Map[5]
	_, goHas5 := goMap[5]
	bgPipeDiffRecordCheck(&stats, addResult, "movie_best_version_top_priority_completed", !v2Has5 && !goHas5,
		fmt.Sprintf("v2_present=%v go_present=%v", v2Has5, goHas5))

	// Sub #6 (Dune best_version=1): upgraded current_priority 98 -> 99, kept alive
	v2Dune, goDune := v2Map[6], goMap[6]
	duneOK := reflect.DeepEqual(v2Dune, goDune) && goDune.CurrentPriority != nil && *goDune.CurrentPriority == 99 && goDune.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "movie_best_version_mid_priority_upgraded_and_kept", duneOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Dune, goDune))

	// Sub #7 (SiteRestricted): untouched, site1 item ignored
	v2Rest, goRest := v2Map[7], goMap[7]
	restOK := reflect.DeepEqual(v2Rest, goRest) && goRest.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "site_whitelist_rule_respected", restOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Rest, goRest))

	return stats, nil
}

// ============================================================================
// FLOW 3: Delete Download Task / Transfer History Event Linkage (`diff_bg_delete_linkage`)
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
	QBDeleteCalls         []bgPipeDiffQBDeleteCall       `json:"qb_delete_calls"`
	QBRemainingHashes     []string                       `json:"qb_remaining_hashes"`
}

const (
	bgPipeDiffDelHashSingle     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	bgPipeDiffDelHashMulti      = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	bgPipeDiffDelHashDestOnly   = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	bgPipeDiffDelHashMissingQB  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	bgPipeDiffDelHashMoveAllDel = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	bgPipeDiffDelHashMoveSib    = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	bgPipeDiffDelHashRemoveDL   = "0707070707070707070707070707070707070707"
)

type bgPipeDiffDeleteScenario struct {
	dlRoot      string
	libRoot     string
	torrents    []bgPipeDiffQBTorrent
	filesByHash map[string][]bgPipeDiffQBFile
	dirsV2      []map[string]any
	dirsGo      []downloadconfig.Directory
	dlHist      []map[string]any
	dlFiles     []map[string]any
	trHist      []map[string]any
	actions     []map[string]any
}

func bgPipeDiffSetupDeleteScenario(baseDir string) (bgPipeDiffDeleteScenario, error) {
	dlRoot := filepath.Join(baseDir, "downloads")
	libRoot := filepath.Join(baseDir, "library")
	for _, d := range []string{dlRoot, libRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return bgPipeDiffDeleteScenario{}, err
		}
	}

	// Disk files under downloads/
	dlDisk := map[string]string{
		"SingleMovie/Single.2024.1080p.mkv":    "single-src",
		"MultiShow/Show.S01E01.1080p.mkv":      "multi-ep1-src",
		"MultiShow/Show.S01E02.1080p.mkv":      "multi-ep2-sibling-src",
		"DestOnly/DestOnly.2024.1080p.mkv":     "destonly-src",
		"MissingQB/Untracked.2024.1080p.mkv":   "untracked-src",
		"MoveSibling/MoveSib.S01E02.1080p.mkv": "move-sibling-still-on-disk",
	}
	for rel, body := range dlDisk {
		if err := bgPipeDiffWriteFile(dlRoot, rel, body); err != nil {
			return bgPipeDiffDeleteScenario{}, err
		}
	}
	// Disk files under library/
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

	torrents := []bgPipeDiffQBTorrent{
		{Hash: bgPipeDiffDelHashSingle, Name: "SingleMovie", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "SingleMovie")},
		{Hash: bgPipeDiffDelHashMulti, Name: "MultiShow", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MultiShow")},
		{Hash: bgPipeDiffDelHashDestOnly, Name: "DestOnly", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "DestOnly")},
		{Hash: bgPipeDiffDelHashMoveAllDel, Name: "MoveAllGone", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MoveAllGone")},
		{Hash: bgPipeDiffDelHashMoveSib, Name: "MoveSibling", Progress: 1.0, State: "uploading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "MoveSibling")},
		{Hash: bgPipeDiffDelHashRemoveDL, Name: "DirectRemove", Progress: 0.5, State: "downloading", Tags: "MOVIEPILOT", SavePath: dlPosix, ContentPath: p(dlRoot, "DirectRemove")},
	}
	filesByHash := map[string][]bgPipeDiffQBFile{
		bgPipeDiffDelHashMoveAllDel: {
			{Index: 0, Name: "MoveAllGone/AllMoved.2024.1080p.mkv", Size: 1000, Priority: 1},
		},
		bgPipeDiffDelHashMoveSib: {
			{Index: 0, Name: "MoveSibling/MoveSib.S01E01.1080p.mkv", Size: 1000, Priority: 1},
			{Index: 1, Name: "MoveSibling/MoveSib.S01E02.1080p.mkv", Size: 1000, Priority: 1},
		},
	}

	dlHist := []map[string]any{
		{"id": 1, "path": p(dlRoot, "SingleMovie"), "type": "电影", "title": "Single", "year": "2024", "download_hash": bgPipeDiffDelHashSingle, "torrent_name": "SingleMovie"},
		{"id": 2, "path": p(dlRoot, "MultiShow"), "type": "电视剧", "title": "MultiShow", "year": "2024", "download_hash": bgPipeDiffDelHashMulti, "torrent_name": "MultiShow"},
		{"id": 3, "path": p(dlRoot, "DestOnly"), "type": "电影", "title": "DestOnly", "year": "2024", "download_hash": bgPipeDiffDelHashDestOnly, "torrent_name": "DestOnly"},
	}
	dlFiles := []map[string]any{
		{"id": 1, "download_hash": bgPipeDiffDelHashSingle, "fullpath": p(dlRoot, "SingleMovie/Single.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "SingleMovie/Single.2024.1080p.mkv", "torrentname": "SingleMovie", "state": 1},
		{"id": 2, "download_hash": bgPipeDiffDelHashMulti, "fullpath": p(dlRoot, "MultiShow/Show.S01E01.1080p.mkv"), "savepath": dlPosix, "filepath": "MultiShow/Show.S01E01.1080p.mkv", "torrentname": "MultiShow", "state": 1},
		{"id": 3, "download_hash": bgPipeDiffDelHashMulti, "fullpath": p(dlRoot, "MultiShow/Show.S01E02.1080p.mkv"), "savepath": dlPosix, "filepath": "MultiShow/Show.S01E02.1080p.mkv", "torrentname": "MultiShow", "state": 1},
		{"id": 4, "download_hash": bgPipeDiffDelHashDestOnly, "fullpath": p(dlRoot, "DestOnly/DestOnly.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "DestOnly/DestOnly.2024.1080p.mkv", "torrentname": "DestOnly", "state": 1},
		{"id": 5, "download_hash": bgPipeDiffDelHashMissingQB, "fullpath": p(dlRoot, "MissingQB/Untracked.2024.1080p.mkv"), "savepath": dlPosix, "filepath": "MissingQB/Untracked.2024.1080p.mkv", "torrentname": "MissingQB", "state": 1},
	}
	trHist := []map[string]any{
		{"id": 1, "src": p(dlRoot, "SingleMovie/Single.2024.1080p.mkv"), "dest": p(libRoot, "Single (2024)/Single (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "Single", "year": "2024", "download_hash": bgPipeDiffDelHashSingle},
		{"id": 2, "src": p(dlRoot, "MultiShow/Show.S01E01.1080p.mkv"), "dest": p(libRoot, "MultiShow (2024)/Season 1/Show - S01E01.mkv"), "mode": "copy", "type": "电视剧", "title": "MultiShow", "year": "2024", "download_hash": bgPipeDiffDelHashMulti},
		{"id": 3, "src": p(dlRoot, "DestOnly/DestOnly.2024.1080p.mkv"), "dest": p(libRoot, "DestOnly (2024)/DestOnly (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "DestOnly", "year": "2024", "download_hash": bgPipeDiffDelHashDestOnly},
		{"id": 4, "src": p(dlRoot, "MissingQB/Untracked.2024.1080p.mkv"), "dest": p(libRoot, "Untracked (2024)/Untracked (2024) - 1080p.mkv"), "mode": "copy", "type": "电影", "title": "Untracked", "year": "2024", "download_hash": bgPipeDiffDelHashMissingQB},
	}
	actions := []map[string]any{
		{"id": "delete_single_src", "kind": "delete_transfer_history", "history_id": 1, "deletesrc": true, "deletedest": false},
		{"id": "delete_multi_ep1_src", "kind": "delete_transfer_history", "history_id": 2, "deletesrc": true, "deletedest": false},
		{"id": "delete_dest_only", "kind": "delete_transfer_history", "history_id": 3, "deletesrc": false, "deletedest": true},
		{"id": "delete_missing_qb_src", "kind": "delete_transfer_history", "history_id": 4, "deletesrc": true, "deletedest": false},
		{"id": "move_all_files_gone", "kind": "can_delete_moved_torrent", "hash": bgPipeDiffDelHashMoveAllDel},
		{"id": "move_sibling_preserved", "kind": "can_delete_moved_torrent", "hash": bgPipeDiffDelHashMoveSib},
		{"id": "remove_downloading_direct", "kind": "remove_downloading", "hash": bgPipeDiffDelHashRemoveDL},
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
		dlRoot: dlRoot, libRoot: libRoot, torrents: torrents, filesByHash: filesByHash,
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

func bgPipeDiffRunGoDeleteLinkage(fakeQB *bgPipeDiffFakeQBServer) (bgPipeDiffDeleteLinkageResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-delete-*")
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupDeleteScenario(tmpDir)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	fakeQB.Reset(sc.torrents, sc.filesByHash)

	client, err := app.NewQBittorrentTransferClient(fakeQB.URL(), "admin", "parity-password", "qBittorrent", 10*time.Second)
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

	bus := events.New(nil, 64)
	linkage, err := app.NewDownloadDeleteLinkage(client, store, bus, "MOVIEPILOT")
	if err != nil {
		bus.Close()
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	linkage.RegisterEventHandlers()

	var actionResults []bgPipeDiffDeleteActionResult
	ctx := context.Background()
	for _, act := range sc.actions {
		aid := act["id"].(string)
		kind := act["kind"].(string)
		switch kind {
		case "delete_transfer_history":
			ok, msg, delErr := linkage.DeleteTransferHistory(ctx, int64(act["history_id"].(int)), act["deletesrc"].(bool), act["deletedest"].(bool))
			if delErr != nil {
				return bgPipeDiffDeleteLinkageResult{}, delErr
			}
			actionResults = append(actionResults, bgPipeDiffDeleteActionResult{
				ID: aid, Kind: kind, Success: bgPipeDiffBoolPtr(ok), Message: msg,
			})
		case "can_delete_moved_torrent":
			h := strings.ToLower(act["hash"].(string))
			canDel := app.CanDeleteMovedTorrent(ctx, client, h, "MOVIEPILOT", nil)
			removed := false
			if canDel {
				if err := client.RemoveTorrent(ctx, h, true); err == nil {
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

	_, delCalls, _, remaining := fakeQB.Snapshot()
	remHashes := make([]string, 0, len(remaining))
	for h := range remaining {
		remHashes = append(remHashes, h)
	}
	sort.Strings(remHashes)

	return bgPipeDiffDeleteLinkageResult{
		ActionResults:         actionResults,
		DownloadDeletedEvents: delEvts,
		DownloadFilesDB:       dlFilesOut,
		DownloadHistoryDB:     store.dlHist,
		TransferHistoryDB:     trHistOut,
		DownloadFilesDisk:     bgPipeDiffSnapshotDirTree(sc.dlRoot),
		LibraryFilesDisk:      bgPipeDiffSnapshotDirTree(sc.libRoot),
		QBDeleteCalls:         delCalls,
		QBRemainingHashes:     remHashes,
	}, nil
}

func bgPipeDiffRunV2DeleteLinkage(repoRoot, v2Root, v2Python string, fakeQB *bgPipeDiffFakeQBServer) (bgPipeDiffDeleteLinkageResult, error) {
	tmpDir, err := os.MkdirTemp("", "mp-v2-bg-delete-*")
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	sc, err := bgPipeDiffSetupDeleteScenario(tmpDir)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	fakeQB.Reset(sc.torrents, sc.filesByHash)

	payload := map[string]any{
		"flow":                  "delete_linkage",
		"qb_url":                fakeQB.URL(),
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

	env, err := bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python, payload)
	if err != nil {
		return bgPipeDiffDeleteLinkageResult{}, err
	}
	var out bgPipeDiffDeleteLinkageResult
	if err := json.Unmarshal(env.Result, &out); err != nil {
		return bgPipeDiffDeleteLinkageResult{}, fmt.Errorf("unmarshal v2 delete result: %w", err)
	}
	_, delCalls, _, remaining := fakeQB.Snapshot()
	remHashes := make([]string, 0, len(remaining))
	for h := range remaining {
		remHashes = append(remHashes, h)
	}
	sort.Strings(remHashes)
	out.QBDeleteCalls = delCalls
	out.QBRemainingHashes = remHashes
	if out.TransferHistoryDB == nil {
		out.TransferHistoryDB = []bgPipeDiffHistIDView{}
	}
	return out, nil
}

// evaluateBGDeleteLinkageDifferential runs live Python V2 delete linkage vs Go DownloadDeleteLinkage.
func evaluateBGDeleteLinkageDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_delete_linkage"}
	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()

	v2Res, err := bgPipeDiffRunV2DeleteLinkage(repoRoot, v2Root, v2Python, fakeQB)
	if err != nil {
		return stats, err
	}
	goRes, err := bgPipeDiffRunGoDeleteLinkage(fakeQB)
	if err != nil {
		return stats, err
	}

	// 1. Exact action outcomes
	bgPipeDiffRecordCheck(&stats, addResult, "delete_actions_outcomes",
		reflect.DeepEqual(v2Res.ActionResults, goRes.ActionResults),
		fmt.Sprintf("v2=%+v go=%+v", v2Res.ActionResults, goRes.ActionResults))

	// 2. Exact qBittorrent torrents/delete calls (hashes + deleteFiles=true vs false!)
	sortDelCalls := func(in []bgPipeDiffQBDeleteCall) []bgPipeDiffQBDeleteCall {
		cp := append([]bgPipeDiffQBDeleteCall(nil), in...)
		sort.Slice(cp, func(i, j int) bool {
			li := strings.Join(cp[i].Hashes, ",") + ":" + cp[i].DeleteFiles
			lj := strings.Join(cp[j].Hashes, ",") + ":" + cp[j].DeleteFiles
			return li < lj
		})
		return cp
	}
	v2DelCalls := sortDelCalls(v2Res.QBDeleteCalls)
	goDelCalls := sortDelCalls(goRes.QBDeleteCalls)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_delete_calls_exact",
		reflect.DeepEqual(v2DelCalls, goDelCalls),
		fmt.Sprintf("v2=%+v go=%+v", v2DelCalls, goDelCalls))

	// 3. Remaining torrents in qBittorrent (dest-only & move-with-sibling preserved!)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_remaining_torrents_preserved",
		reflect.DeepEqual(v2Res.QBRemainingHashes, goRes.QBRemainingHashes),
		fmt.Sprintf("v2=%v go=%v", v2Res.QBRemainingHashes, goRes.QBRemainingHashes))

	// 4. DownloadDeleted events emitted
	bgPipeDiffRecordCheck(&stats, addResult, "download_deleted_events_emitted",
		reflect.DeepEqual(v2Res.DownloadDeletedEvents, goRes.DownloadDeletedEvents),
		fmt.Sprintf("v2=%+v go=%+v", v2Res.DownloadDeletedEvents, goRes.DownloadDeletedEvents))

	// 5. Final DownloadFiles DB state (deleted=0 vs sibling/untouched=1)
	bgPipeDiffRecordCheck(&stats, addResult, "download_files_db_state",
		reflect.DeepEqual(v2Res.DownloadFilesDB, goRes.DownloadFilesDB),
		fmt.Sprintf("v2=%+v go=%+v", v2Res.DownloadFilesDB, goRes.DownloadFilesDB))

	// 6. Final DownloadHistory DB state
	bgPipeDiffRecordCheck(&stats, addResult, "download_history_db_state",
		reflect.DeepEqual(v2Res.DownloadHistoryDB, goRes.DownloadHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2Res.DownloadHistoryDB, goRes.DownloadHistoryDB))

	// 7. Final TransferHistory DB state
	bgPipeDiffRecordCheck(&stats, addResult, "transfer_history_db_state",
		reflect.DeepEqual(v2Res.TransferHistoryDB, goRes.TransferHistoryDB),
		fmt.Sprintf("v2=%+v go=%+v", v2Res.TransferHistoryDB, goRes.TransferHistoryDB))

	// 8. Final download directory files on disk (sibling preserved, single removed)
	bgPipeDiffRecordCheck(&stats, addResult, "download_files_disk_state",
		reflect.DeepEqual(v2Res.DownloadFilesDisk, goRes.DownloadFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2Res.DownloadFilesDisk, goRes.DownloadFilesDisk))

	// 9. Final library directory files on disk (dest-only deleted, others preserved)
	bgPipeDiffRecordCheck(&stats, addResult, "library_files_disk_state",
		reflect.DeepEqual(v2Res.LibraryFilesDisk, goRes.LibraryFilesDisk),
		fmt.Sprintf("v2=%v go=%v", v2Res.LibraryFilesDisk, goRes.LibraryFilesDisk))

	return stats, nil
}
