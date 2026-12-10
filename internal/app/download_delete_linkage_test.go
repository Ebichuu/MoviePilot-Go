package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
)

type memDeleteLinkageStore struct {
	dirs    []downloadconfig.Directory
	trHist  map[int64]TransferHistoryRecord
	deleted []string
}

func (s *memDeleteLinkageStore) ListDirectories(_ context.Context) ([]downloadconfig.Directory, error) {
	return s.dirs, nil
}
func (s *memDeleteLinkageStore) GetTransferHistoryByID(_ context.Context, id int64) (TransferHistoryRecord, bool, error) {
	r, ok := s.trHist[id]
	return r, ok, nil
}
func (s *memDeleteLinkageStore) DeleteTransferHistoryByID(_ context.Context, id int64) error {
	delete(s.trHist, id)
	return nil
}
func (s *memDeleteLinkageStore) MarkDownloadFileDeletedByPath(_ context.Context, fullPath string) error {
	s.deleted = append(s.deleted, fullPath)
	return nil
}

func TestDownloadDeleteLinkageEventAndSiblingPreservation(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	showDir := filepath.Join(dlRoot, "Show")
	if err := os.MkdirAll(showDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1 := filepath.Join(showDir, "Show.S01E01.mkv")
	ep2 := filepath.Join(showDir, "Show.S01E02.mkv")
	if err := os.WriteFile(ep1, []byte("ep1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep2, []byte("ep2"), 0o644); err != nil {
		t.Fatal(err)
	}

	const hash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var mu sync.Mutex
	var delCalls []string
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"hash": hash, "name": "Show", "tags": "MOVIEPILOT", "progress": 1.0,
				"save_path": filepath.ToSlash(dlRoot), "content_path": filepath.ToSlash(showDir),
			}})
		case "/api/v2/torrents/delete":
			mu.Lock()
			delCalls = append(delCalls, r.FormValue("hashes")+":"+r.FormValue("deleteFiles"))
			mu.Unlock()
		}
	}))
	defer qb.Close()

	qbClient, err := downloader.NewQBittorrent(downloader.QBittorrentConfig{
		URL: qb.URL, Username: "admin", Password: "pass", Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewDownloaderTransferAdapter("qB", qbClient)
	if err != nil {
		t.Fatal(err)
	}
	strPtr := func(s string) *string { return &s }
	store := &memDeleteLinkageStore{
		dirs: []downloadconfig.Directory{{
			Storage: strPtr("local"), DownloadPath: strPtr(filepath.ToSlash(dlRoot)),
		}},
		trHist: map[int64]TransferHistoryRecord{
			1: {ID: 1, Src: filepath.ToSlash(ep1), DownloadHash: hash},
		},
	}

	bus := events.New(nil, 16)
	linkage, err := NewDownloadDeleteLinkage(client, store, bus, "MOVIEPILOT")
	if err != nil {
		t.Fatal(err)
	}
	linkage.RegisterEventHandlers()

	ok, msg, err := linkage.DeleteTransferHistory(context.Background(), 1, true, false)
	bus.Close()
	if err != nil || !ok {
		t.Fatalf("DeleteTransferHistory failed: ok=%v msg=%q err=%v", ok, msg, err)
	}
	if _, err := os.Stat(ep1); !os.IsNotExist(err) {
		t.Fatalf("expected ep1 deleted")
	}
	if _, err := os.Stat(ep2); err != nil {
		t.Fatalf("expected sibling ep2 preserved, err=%v", err)
	}
	if len(delCalls) != 1 || delCalls[0] != hash+":false" {
		t.Fatalf("expected deleteFiles=false call, got %v", delCalls)
	}
	if len(linkage.DownloadDeletedEvents()) != 1 {
		t.Fatalf("expected 1 DownloadDeleted event, got %d", len(linkage.DownloadDeletedEvents()))
	}
}

func TestDownloadDeleteLinkageProductionBusWiringQBAndTransmission(t *testing.T) {
	t.Parallel()

	const (
		qbID          = "12e2fe2b-2ed7-4c6a-b5ba-1c1c0f7a3ad8"
		trID          = "58b08ab7-c5c1-43da-82af-16d3a3f4912e"
		qbHash        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		trHashAuto    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		trHashNamed   = "cccccccccccccccccccccccccccccccccccccccc"
		untaggedHash  = "dddddddddddddddddddddddddddddddddddddddd"
		customTagHash = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)

	type qbDelCall struct {
		hashes      string
		deleteFiles string
	}
	type trDelCall struct {
		ids             []string
		deleteLocalData bool
	}

	var (
		qbMu       sync.Mutex
		qbTorrents = map[string]map[string]any{
			qbHash: {
				"hash": qbHash, "name": "QB.Movie.2025", "tags": "MOVIEPILOT",
				"progress": 1.0, "state": "uploading",
				"save_path": "/downloads/qb", "content_path": "/downloads/qb/QB.Movie.2025",
			},
			untaggedHash: {
				"hash": untaggedHash, "name": "Unmanaged.Movie", "tags": "OTHER",
				"progress": 1.0, "state": "uploading",
				"save_path": "/downloads/qb", "content_path": "/downloads/qb/Unmanaged.Movie",
			},
		}
		qbDelCalls []qbDelCall
	)
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "qb-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			hashesParam := strings.TrimSpace(r.FormValue("hashes"))
			qbMu.Lock()
			out := make([]map[string]any, 0)
			if hashesParam != "" {
				for _, raw := range strings.Split(hashesParam, "|") {
					if t, ok := qbTorrents[strings.ToLower(strings.TrimSpace(raw))]; ok {
						out = append(out, t)
					}
				}
			} else {
				for _, t := range qbTorrents {
					out = append(out, t)
				}
			}
			qbMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		case "/api/v2/torrents/delete":
			qbMu.Lock()
			qbDelCalls = append(qbDelCalls, qbDelCall{
				hashes:      r.FormValue("hashes"),
				deleteFiles: r.FormValue("deleteFiles"),
			})
			for _, h := range strings.Split(r.FormValue("hashes"), "|") {
				delete(qbTorrents, strings.ToLower(strings.TrimSpace(h)))
			}
			qbMu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	var (
		trMu       sync.Mutex
		trTorrents = map[string]map[string]any{
			trHashAuto: {
				"hashString": trHashAuto, "name": "TR.Show.S01", "labels": []string{"MOVIEPILOT"},
				"status": 6, "percentDone": 1.0, "totalSize": 1000, "downloadDir": "/downloads/tr",
			},
			trHashNamed: {
				"hashString": trHashNamed, "name": "TR.Named.2025", "labels": []string{"MOVIEPILOT"},
				"status": 6, "percentDone": 1.0, "totalSize": 2000, "downloadDir": "/downloads/tr",
			},
			customTagHash: {
				"hashString": customTagHash, "name": "TR.CustomTag", "labels": []string{"CUSTOM_TAG"},
				"status": 6, "percentDone": 1.0, "totalSize": 3000, "downloadDir": "/downloads/tr",
			},
		}
		trDelCalls []trDelCall
	)
	trServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") == "" {
			w.Header().Set("X-Transmission-Session-Id", "tr-sess-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		trMu.Lock()
		defer trMu.Unlock()
		switch req.Method {
		case "torrent-get":
			out := make([]map[string]any, 0)
			if rawIDs, ok := req.Arguments["ids"].([]any); ok {
				for _, raw := range rawIDs {
					if idStr, ok := raw.(string); ok {
						if t, exists := trTorrents[strings.ToLower(strings.TrimSpace(idStr))]; exists {
							out = append(out, t)
						}
					}
				}
			} else {
				for _, t := range trTorrents {
					out = append(out, t)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":    "success",
				"arguments": map[string]any{"torrents": out},
			})
		case "torrent-remove":
			var ids []string
			if rawIDs, ok := req.Arguments["ids"].([]any); ok {
				for _, raw := range rawIDs {
					if s, ok := raw.(string); ok {
						ids = append(ids, strings.ToLower(s))
						delete(trTorrents, strings.ToLower(s))
					}
				}
			}
			delLocal, _ := req.Arguments["delete-local-data"].(bool)
			trDelCalls = append(trDelCalls, trDelCall{ids: ids, deleteLocalData: delLocal})
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer trServer.Close()

	dlStore := &downloaderRuntimeTestStore{
		found: true,
		settings: []downloadconfig.Downloader{
			{
				ID: qbID, Name: "qBittorrent", Type: "qbittorrent", Enabled: true, Default: true,
				Config: map[string]any{"host": qbServer.URL, "username": "admin", "password": "secret"},
			},
			{
				ID: trID, Name: "Transmission", Type: "transmission", Enabled: true,
				Config: map[string]any{"host": trServer.URL},
			},
		},
	}
	runtime, err := loadDownloadRuntime(t.Context(), dlStore, 5*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("loadDownloadRuntime() error = %v", err)
	}
	defer runtime.CloseIdleConnections()

	var (
		tagMu      sync.Mutex
		currentTag = DefaultTorrentTag
	)
	tagProvider := func() string {
		tagMu.Lock()
		defer tagMu.Unlock()
		return currentTag
	}

	bus := events.New(nil, 32)
	var (
		dlDeletedMu sync.Mutex
		dlDeleted   []events.Event
	)
	bus.Subscribe("test-observer", func(_ context.Context, ev events.Event) {
		if ev.Type == events.TypeDownloadDeleted {
			dlDeletedMu.Lock()
			dlDeleted = append(dlDeleted, ev)
			dlDeletedMu.Unlock()
		}
	})

	linkage, err := wireDownloadDeleteLinkage(runtime, &memDeleteLinkageStore{}, bus, tagProvider)
	if err != nil {
		bus.Close()
		t.Fatalf("wireDownloadDeleteLinkage() error = %v", err)
	}

	// 1. Auto-search hits qBittorrent (deleteFiles=false).
	bus.Publish(events.Event{
		Type:     events.TypeDownloadFileDeleted,
		Username: "alice",
		Payload:  map[string]any{"src": "/downloads/qb/QB.Movie.2025/movie.mkv", "hash": qbHash},
	})
	// 2. Auto-search misses qBittorrent and hits Transmission (delete-local-data=false).
	bus.Publish(events.Event{
		Type:     events.TypeDownloadFileDeleted,
		Username: "alice",
		Payload:  map[string]any{"src": "/downloads/tr/TR.Show.S01/ep1.mkv", "hash": trHashAuto},
	})
	// 3. Explicit downloader routing directly targets Transmission (delete-local-data=false).
	bus.Publish(events.Event{
		Type:     events.TypeDownloadFileDeleted,
		Username: "bob",
		Payload:  map[string]any{"src": "/downloads/tr/TR.Named.2025/movie.mkv", "hash": trHashNamed, "downloader": "Transmission"},
	})
	// 4. Untagged torrent must NOT be removed.
	bus.Publish(events.Event{
		Type:     events.TypeDownloadFileDeleted,
		Username: "alice",
		Payload:  map[string]any{"src": "/downloads/qb/Unmanaged.Movie/movie.mkv", "hash": untaggedHash},
	})

	// Wait for the first 3 deletions to be processed before flipping TORRENT_TAG dynamically.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(linkage.DownloadDeletedEvents()) >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 5. Dynamic TORRENT_TAG update via provider takes effect immediately.
	tagMu.Lock()
	currentTag = "CUSTOM_TAG"
	tagMu.Unlock()
	bus.Publish(events.Event{
		Type:     events.TypeDownloadFileDeleted,
		Username: "carol",
		Payload:  map[string]any{"src": "/downloads/tr/TR.CustomTag/movie.mkv", "hash": customTagHash},
	})

	// Wait for the 4th cascading TypeDownloadDeleted event to be observed before closing the bus.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dlDeletedMu.Lock()
		n := len(dlDeleted)
		dlDeletedMu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	bus.Close()

	qbMu.Lock()
	wantQB := []qbDelCall{{hashes: qbHash, deleteFiles: "false"}}
	if !reflect.DeepEqual(qbDelCalls, wantQB) {
		t.Fatalf("qBittorrent delete calls = %+v, want %+v", qbDelCalls, wantQB)
	}
	if _, stillExists := qbTorrents[untaggedHash]; !stillExists {
		t.Fatalf("untagged torrent %s must remain untouched in qBittorrent", untaggedHash)
	}
	qbMu.Unlock()

	trMu.Lock()
	wantTR := []trDelCall{
		{ids: []string{trHashAuto}, deleteLocalData: false},
		{ids: []string{trHashNamed}, deleteLocalData: false},
		{ids: []string{customTagHash}, deleteLocalData: false},
	}
	if !reflect.DeepEqual(trDelCalls, wantTR) {
		t.Fatalf("Transmission delete calls = %+v, want %+v", trDelCalls, wantTR)
	}
	trMu.Unlock()

	recorded := linkage.DownloadDeletedEvents()
	if len(recorded) != 4 {
		t.Fatalf("recorded DownloadDeletedEvents = %d, want 4 (%+v)", len(recorded), recorded)
	}
	dlDeletedMu.Lock()
	publishedCount := len(dlDeleted)
	dlDeletedMu.Unlock()
	if publishedCount != 4 {
		t.Fatalf("published TypeDownloadDeleted events = %d, want 4", publishedCount)
	}
}

func TestDownloadRuntimeMultiDownloaderRemoveDownloadingAndTransferAdapter(t *testing.T) {
	t.Parallel()

	const (
		trID   = "58b08ab7-c5c1-43da-82af-16d3a3f4912e"
		trHash = "1111111111111111111111111111111111111111"
	)
	var (
		mu            sync.Mutex
		labels        = []string{"MOVIEPILOT"}
		removedLocal  bool
		removedCalled bool
	)
	trServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") == "" {
			w.Header().Set("X-Transmission-Session-Id", "sess-tr")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		switch req.Method {
		case "torrent-get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrents": []map[string]any{{
						"hashString": trHash, "name": "Demo.mkv", "labels": labels,
						"status": 6, "percentDone": 1.0, "totalSize": 512, "downloadDir": "/downloads",
						"files":     []map[string]any{{"name": "Demo.mkv", "length": 512, "bytesCompleted": 512}},
						"fileStats": []map[string]any{{"wanted": true, "priority": 0}},
					}},
				},
			})
		case "torrent-set":
			if raw, ok := req.Arguments["labels"].([]any); ok {
				labels = nil
				for _, item := range raw {
					if s, ok := item.(string); ok {
						labels = append(labels, s)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		case "torrent-remove":
			removedCalled = true
			removedLocal, _ = req.Arguments["delete-local-data"].(bool)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		}
	}))
	defer trServer.Close()

	runtime, err := loadDownloadRuntime(t.Context(), &downloaderRuntimeTestStore{
		found: true,
		settings: []downloadconfig.Downloader{{
			ID: trID, Name: "Transmission", Type: "transmission", Enabled: true, Default: true,
			Config: map[string]any{"host": trServer.URL},
		}},
	}, 5*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("loadDownloadRuntime() error = %v", err)
	}
	defer runtime.CloseIdleConnections()

	completed, err := runtime.ListCompletedForTransfer(context.Background(), "MOVIEPILOT")
	if err != nil || len(completed) != 1 || completed[0].Downloader != "Transmission" || completed[0].ContentPath != "/downloads/Demo.mkv" {
		t.Fatalf("ListCompletedForTransfer() = %+v err=%v", completed, err)
	}
	files, err := runtime.ListTorrentFiles(context.Background(), trHash)
	if err != nil || len(files) != 1 || files[0].Name != "Demo.mkv" {
		t.Fatalf("ListTorrentFiles() = %+v err=%v", files, err)
	}
	if err := runtime.AddTorrentTag(context.Background(), trHash, TransferredTorrentTag); err != nil {
		t.Fatalf("AddTorrentTag() error = %v", err)
	}
	// Once tagged "已整理", ListCompletedForTransfer must skip it.
	afterTag, err := runtime.ListCompletedForTransfer(context.Background(), "MOVIEPILOT")
	if err != nil || len(afterTag) != 0 {
		t.Fatalf("ListCompletedForTransfer() after tag = %+v err=%v", afterTag, err)
	}

	linkage, err := NewDownloadDeleteLinkage(runtime, &memDeleteLinkageStore{}, nil, "MOVIEPILOT")
	if err != nil {
		t.Fatal(err)
	}
	if err := linkage.RemoveDownloadingTask(context.Background(), trHash); err != nil {
		t.Fatalf("RemoveDownloadingTask() error = %v", err)
	}
	mu.Lock()
	if !removedCalled || !removedLocal {
		t.Fatalf("RemoveDownloadingTask must pass delete-local-data=true, called=%v local=%v", removedCalled, removedLocal)
	}
	mu.Unlock()
}
