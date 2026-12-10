package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQBittorrentDeleteTorrent(t *testing.T) {
	t.Parallel()

	type deleteCall struct {
		hashes      string
		deleteFiles string
	}
	var (
		mu    sync.Mutex
		calls []deleteCall
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "qb-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/delete":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			_ = r.ParseForm()
			mu.Lock()
			calls = append(calls, deleteCall{
				hashes:      r.FormValue("hashes"),
				deleteFiles: r.FormValue("deleteFiles"),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	qb := newQBAdapter(t, server)
	upperHash := strings.ToUpper(testTaskHash)

	if err := qb.DeleteTorrent(context.Background(), upperHash, false); err != nil {
		t.Fatalf("DeleteTorrent(false) error = %v", err)
	}
	if err := qb.DeleteTorrent(context.Background(), upperHash, true); err != nil {
		t.Fatalf("DeleteTorrent(true) error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []deleteCall{
		{hashes: strings.ToLower(testTaskHash), deleteFiles: "false"},
		{hashes: strings.ToLower(testTaskHash), deleteFiles: "true"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("delete calls = %+v, want %+v", calls, want)
	}
}

func TestQBittorrentAddTagsAndListTorrentFiles(t *testing.T) {
	t.Parallel()

	type tagCall struct {
		hashes string
		tags   string
	}
	var (
		mu       sync.Mutex
		tagCalls []tagCall
		fileHash string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "qb-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/addTags":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			_ = r.ParseForm()
			mu.Lock()
			tagCalls = append(tagCalls, tagCall{
				hashes: r.FormValue("hashes"),
				tags:   r.FormValue("tags"),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/api/v2/torrents/files":
			mu.Lock()
			fileHash = r.URL.Query().Get("hash")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"index":0,"name":"Show/Show.S01E01.mkv","size":1024,"priority":1,"progress":1.0},
				{"index":1,"name":"Show/Show.S01E02.mkv","size":2048,"priority":0,"progress":0.5}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	qb := newQBAdapter(t, server)
	// Empty/whitespace tags should be a clean no-op with zero HTTP requests.
	if err := qb.AddTags(context.Background(), testTaskHash, []string{" ", ""}); err != nil {
		t.Fatalf("AddTags(empty) error = %v", err)
	}
	if err := qb.AddTags(context.Background(), strings.ToUpper(testTaskHash), []string{"已整理", " MOVIEPILOT , 已整理 "}); err != nil {
		t.Fatalf("AddTags() error = %v", err)
	}

	files, err := qb.ListTorrentFiles(context.Background(), strings.ToUpper(testTaskHash))
	if err != nil {
		t.Fatalf("ListTorrentFiles() error = %v", err)
	}
	wantFiles := []TorrentFile{
		{Index: 0, Name: "Show/Show.S01E01.mkv", Size: 1024, Priority: 1, Progress: 1.0},
		{Index: 1, Name: "Show/Show.S01E02.mkv", Size: 2048, Priority: 0, Progress: 0.5},
	}
	if !reflect.DeepEqual(files, wantFiles) {
		t.Fatalf("ListTorrentFiles() = %+v, want %+v", files, wantFiles)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(tagCalls) != 1 || tagCalls[0].hashes != strings.ToLower(testTaskHash) || tagCalls[0].tags != "已整理,MOVIEPILOT" {
		t.Fatalf("tag calls = %+v", tagCalls)
	}
	if fileHash != strings.ToLower(testTaskHash) {
		t.Fatalf("files query hash = %q, want %q", fileHash, strings.ToLower(testTaskHash))
	}
}

func TestQBittorrentTransferClientGuardsAndErrors(t *testing.T) {
	t.Parallel()

	var nilQB *QBittorrent
	if err := nilQB.DeleteTorrent(context.Background(), testTaskHash, false); err == nil {
		t.Fatal("nil qB DeleteTorrent should fail")
	}
	if err := nilQB.AddTags(context.Background(), testTaskHash, []string{"已整理"}); err == nil {
		t.Fatal("nil qB AddTags should fail")
	}
	if _, err := nilQB.ListTorrentFiles(context.Background(), testTaskHash); err == nil {
		t.Fatal("nil qB ListTorrentFiles should fail")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.Error(w, "upstream failure secret-password", http.StatusInternalServerError)
	}))
	defer server.Close()
	qb := newQBAdapter(t, server)

	if err := qb.DeleteTorrent(nil, testTaskHash, false); err == nil {
		t.Fatal("nil ctx DeleteTorrent should fail")
	}
	if err := qb.DeleteTorrent(context.Background(), "not-a-hash", false); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash DeleteTorrent error = %v", err)
	}
	if err := qb.AddTags(context.Background(), "not-a-hash", []string{"a"}); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash AddTags error = %v", err)
	}
	if _, err := qb.ListTorrentFiles(context.Background(), "not-a-hash"); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash ListTorrentFiles error = %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := qb.DeleteTorrent(cancelled, testTaskHash, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled DeleteTorrent error = %v", err)
	}
	if err := qb.AddTags(cancelled, testTaskHash, []string{"a"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled AddTags error = %v", err)
	}
	if _, err := qb.ListTorrentFiles(cancelled, testTaskHash); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ListTorrentFiles error = %v", err)
	}

	if err := qb.DeleteTorrent(context.Background(), testTaskHash, false); err == nil || strings.Contains(err.Error(), "secret-password") {
		t.Fatalf("HTTP 500 DeleteTorrent error = %v", err)
	}
	if err := qb.AddTags(context.Background(), testTaskHash, []string{"已整理"}); err == nil || strings.Contains(err.Error(), "secret-password") {
		t.Fatalf("HTTP 500 AddTags error = %v", err)
	}
	if _, err := qb.ListTorrentFiles(context.Background(), testTaskHash); err == nil || strings.Contains(err.Error(), "secret-password") {
		t.Fatalf("HTTP 500 ListTorrentFiles error = %v", err)
	}
}

func TestTransmissionDeleteTorrent(t *testing.T) {
	t.Parallel()

	transmission, fake := newTransmissionFake(t)
	upperHash := strings.ToUpper(testTaskHash)

	if err := transmission.DeleteTorrent(context.Background(), upperHash, false); err != nil {
		t.Fatalf("DeleteTorrent(false) error = %v", err)
	}
	method, args := fake.lastMethod(t)
	if method != "torrent-remove" {
		t.Fatalf("method = %q, want torrent-remove", method)
	}
	if args["delete-local-data"] != false {
		t.Fatalf("delete-local-data = %v, want false", args["delete-local-data"])
	}
	ids, _ := args["ids"].([]any)
	if len(ids) != 1 || ids[0] != strings.ToLower(testTaskHash) {
		t.Fatalf("ids = %v, want [%s]", args["ids"], strings.ToLower(testTaskHash))
	}

	if err := transmission.DeleteTorrent(context.Background(), upperHash, true); err != nil {
		t.Fatalf("DeleteTorrent(true) error = %v", err)
	}
	method, args = fake.lastMethod(t)
	if method != "torrent-remove" || args["delete-local-data"] != true {
		t.Fatalf("DeleteTorrent(true) method=%q args=%v", method, args)
	}
}

func TestTransmissionAddTagsMergesExistingLabels(t *testing.T) {
	t.Parallel()

	transmission, fake := newTransmissionFake(t)
	fake.torrents = []any{
		map[string]any{
			"hashString": strings.ToLower(testTaskHash),
			"name":       "Movie.2025",
			"labels":     []string{"MOVIEPILOT", "keep-me"},
			"status":     6,
		},
	}

	// Empty tags must be a no-op with zero RPC calls.
	if err := transmission.AddTags(context.Background(), testTaskHash, []string{"  "}); err != nil {
		t.Fatalf("AddTags(empty) error = %v", err)
	}
	if fake.count() != 0 {
		t.Fatalf("empty AddTags should not issue RPC, got %d calls", fake.count())
	}

	if err := transmission.AddTags(context.Background(), strings.ToUpper(testTaskHash), []string{"已整理", "MOVIEPILOT", "已整理"}); err != nil {
		t.Fatalf("AddTags() error = %v", err)
	}

	fake.mu.Lock()
	methods := append([]string(nil), fake.methods...)
	setArgs := fake.args[len(fake.args)-1]
	fake.mu.Unlock()

	if !reflect.DeepEqual(methods, []string{"torrent-get", "torrent-set"}) {
		t.Fatalf("RPC sequence = %v, want [torrent-get torrent-set]", methods)
	}
	rawLabels, _ := setArgs["labels"].([]any)
	gotLabels := make([]string, 0, len(rawLabels))
	for _, item := range rawLabels {
		if s, ok := item.(string); ok {
			gotLabels = append(gotLabels, s)
		}
	}
	wantLabels := []string{"MOVIEPILOT", "keep-me", "已整理"}
	if !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Fatalf("merged labels = %v, want %v", gotLabels, wantLabels)
	}

	// Missing torrent hash must return error without calling torrent-set.
	fake.mu.Lock()
	fake.torrents = []any{}
	before := len(fake.methods)
	fake.mu.Unlock()
	if err := transmission.AddTags(context.Background(), testTaskHash, []string{"已整理"}); err == nil {
		t.Fatal("missing torrent AddTags should fail")
	}
	if fake.count() != before+1 {
		t.Fatalf("expected only torrent-get on missing torrent, got %d extra calls", fake.count()-before)
	}
}

func TestTransmissionListTorrentFilesAndCompletedMetadata(t *testing.T) {
	t.Parallel()

	transmission, fake := newTransmissionFake(t)
	fake.torrents = []any{
		map[string]any{
			"hashString":  strings.ToLower(testTaskHash),
			"name":        "Show.S01",
			"labels":      []string{"MOVIEPILOT"},
			"status":      0, // stopped, but 100% done
			"percentDone": 1.0,
			"totalSize":   3072,
			"downloadDir": "/downloads/tv",
			"doneDate":    int64(1700000000),
			"files": []any{
				map[string]any{"name": "Show.S01/Show.S01E01.mkv", "length": 1024, "bytesCompleted": 1024},
				map[string]any{"name": "Show.S01/Show.S01E02.mkv", "length": 2048, "bytesCompleted": 1024},
			},
			"fileStats": []any{
				map[string]any{"wanted": true, "priority": 0},
				map[string]any{"wanted": false, "priority": 0},
			},
		},
	}

	completed, err := transmission.ListCompleted(context.Background())
	if err != nil {
		t.Fatalf("ListCompleted() error = %v", err)
	}
	if len(completed) != 1 {
		t.Fatalf("completed len = %d, want 1", len(completed))
	}
	got := completed[0]
	if got.SavePath != "/downloads/tv" || got.ContentPath != "/downloads/tv/Show.S01" {
		t.Fatalf("paths = save:%q content:%q", got.SavePath, got.ContentPath)
	}
	if got.Tags != "MOVIEPILOT" || got.ProgressPercent != 100 || got.State != TaskStateCompleted {
		t.Fatalf("task = %+v", got)
	}
	if !got.CompletedAt.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("CompletedAt = %v", got.CompletedAt)
	}

	inspected, found, err := transmission.InspectControlTask(context.Background(), testTaskHash)
	if err != nil || !found {
		t.Fatalf("InspectControlTask() = found:%v err:%v", found, err)
	}
	if inspected.SavePath != "/downloads/tv" || inspected.ContentPath != "/downloads/tv/Show.S01" || inspected.SizeBytes != 3072 {
		t.Fatalf("InspectControlTask() = %+v", inspected)
	}

	files, err := transmission.ListTorrentFiles(context.Background(), testTaskHash)
	if err != nil {
		t.Fatalf("ListTorrentFiles() error = %v", err)
	}
	wantFiles := []TorrentFile{
		{Index: 0, Name: "Show.S01/Show.S01E01.mkv", Size: 1024, Priority: 1, Progress: 1.0},
		{Index: 1, Name: "Show.S01/Show.S01E02.mkv", Size: 2048, Priority: 0, Progress: 0.5},
	}
	if !reflect.DeepEqual(files, wantFiles) {
		t.Fatalf("ListTorrentFiles() = %+v, want %+v", files, wantFiles)
	}
}

func TestTransmissionTransferClientGuardsAndErrors(t *testing.T) {
	t.Parallel()

	var nilTR *Transmission
	if err := nilTR.DeleteTorrent(context.Background(), testTaskHash, false); err == nil {
		t.Fatal("nil Transmission DeleteTorrent should fail")
	}
	if err := nilTR.AddTags(context.Background(), testTaskHash, []string{"已整理"}); err == nil {
		t.Fatal("nil Transmission AddTags should fail")
	}
	if _, err := nilTR.ListTorrentFiles(context.Background(), testTaskHash); err == nil {
		t.Fatal("nil Transmission ListTorrentFiles should fail")
	}

	tr, fake := newTransmissionFake(t)
	if err := tr.DeleteTorrent(context.Background(), "bad", false); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash DeleteTorrent error = %v", err)
	}
	if err := tr.AddTags(context.Background(), "bad", []string{"a"}); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash AddTags error = %v", err)
	}
	if _, err := tr.ListTorrentFiles(context.Background(), "bad"); !errors.Is(err, errInvalidControlTask) {
		t.Fatalf("invalid hash ListTorrentFiles error = %v", err)
	}

	fake.status = http.StatusInternalServerError
	if err := tr.DeleteTorrent(context.Background(), testTaskHash, true); err == nil {
		t.Fatal("HTTP 500 DeleteTorrent should fail")
	}
	if err := tr.AddTags(context.Background(), testTaskHash, []string{"a"}); err == nil {
		t.Fatal("HTTP 500 AddTags should fail")
	}
	if _, err := tr.ListTorrentFiles(context.Background(), testTaskHash); err == nil {
		t.Fatal("HTTP 500 ListTorrentFiles should fail")
	}
}

func TestSharedTransferClientContractAcrossQBAndTransmission(t *testing.T) {
	t.Parallel()

	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// Fake qBittorrent server implementing login, info, files, addTags, delete.
	var (
		qbMu      sync.Mutex
		qbTags    = "MOVIEPILOT"
		qbDeleted = map[bool]int{}
	)
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			qbMu.Lock()
			tags := qbTags
			qbMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"hash": hash, "name": "Movie.mkv", "tags": tags,
				"progress": 1.0, "state": "uploading",
				"save_path": "/downloads", "content_path": "/downloads/Movie.mkv",
			}})
		case "/api/v2/torrents/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"index":0,"name":"Movie.mkv","size":100,"priority":1,"progress":1.0}]`))
		case "/api/v2/torrents/addTags":
			qbMu.Lock()
			qbTags = qbTags + "," + r.FormValue("tags")
			qbMu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/api/v2/torrents/delete":
			qbMu.Lock()
			qbDeleted[r.FormValue("deleteFiles") == "true"]++
			qbMu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	// Fake Transmission server implementing session handshake, torrent-get, torrent-set, torrent-remove.
	var (
		trMu      sync.Mutex
		trLabels  = []string{"MOVIEPILOT"}
		trDeleted = map[bool]int{}
	)
	trServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(transmissionSessionHeader) == "" {
			w.Header().Set(transmissionSessionHeader, "tr-sess")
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
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": "success",
				"arguments": map[string]any{
					"torrents": []map[string]any{{
						"hashString": hash, "name": "Movie.mkv", "labels": trLabels,
						"status": 6, "percentDone": 1.0, "totalSize": 100, "downloadDir": "/downloads",
						"files":     []map[string]any{{"name": "Movie.mkv", "length": 100, "bytesCompleted": 100}},
						"fileStats": []map[string]any{{"wanted": true, "priority": 0}},
					}},
				},
			})
		case "torrent-set":
			if raw, ok := req.Arguments["labels"].([]any); ok {
				trLabels = nil
				for _, item := range raw {
					if s, ok := item.(string); ok {
						trLabels = append(trLabels, s)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		case "torrent-remove":
			delLocal, _ := req.Arguments["delete-local-data"].(bool)
			trDeleted[delLocal]++
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": map[string]any{}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer trServer.Close()

	qbClient := newQBAdapter(t, qbServer)
	trClient, err := NewTransmission(TransmissionConfig{URL: trServer.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	runContract := func(name string, client TransferClient) {
		t.Run(name, func(t *testing.T) {
			completed, err := client.ListCompleted(context.Background())
			if err != nil || len(completed) != 1 {
				t.Fatalf("ListCompleted() = %+v, err=%v", completed, err)
			}
			if !HasTag(completed[0].Tags, "MOVIEPILOT") || completed[0].ContentPath != "/downloads/Movie.mkv" || completed[0].ProgressPercent != 100 {
				t.Fatalf("completed task = %+v", completed[0])
			}
			files, err := client.ListTorrentFiles(context.Background(), hash)
			if err != nil || len(files) != 1 || files[0].Name != "Movie.mkv" {
				t.Fatalf("ListTorrentFiles() = %+v, err=%v", files, err)
			}
			if err := client.AddTags(context.Background(), hash, []string{"已整理"}); err != nil {
				t.Fatalf("AddTags() error = %v", err)
			}
			task, found, err := client.InspectControlTask(context.Background(), hash)
			if err != nil || !found || !HasTag(task.Tags, "已整理") || !HasTag(task.Tags, "MOVIEPILOT") {
				t.Fatalf("InspectControlTask() after AddTags = %+v found=%v err=%v", task, found, err)
			}
			if err := client.DeleteTorrent(context.Background(), hash, false); err != nil {
				t.Fatalf("DeleteTorrent(false) error = %v", err)
			}
			if err := client.DeleteTorrent(context.Background(), hash, true); err != nil {
				t.Fatalf("DeleteTorrent(true) error = %v", err)
			}
		})
	}

	runContract("qBittorrent", qbClient)
	runContract("Transmission", trClient)

	qbMu.Lock()
	if qbDeleted[false] != 1 || qbDeleted[true] != 1 {
		t.Fatalf("qB delete counts = %+v", qbDeleted)
	}
	qbMu.Unlock()
	trMu.Lock()
	if trDeleted[false] != 1 || trDeleted[true] != 1 {
		t.Fatalf("Transmission delete counts = %+v", trDeleted)
	}
	trMu.Unlock()
}

func TestHasTag(t *testing.T) {
	t.Parallel()

	if !HasTag("MOVIEPILOT, 已整理", "已整理") {
		t.Fatal("expected HasTag match")
	}
	if HasTag("MOVIEPILOT,已整理", "未命中") {
		t.Fatal("unexpected HasTag match")
	}
	if HasTag("MOVIEPILOT", "  ") {
		t.Fatal("blank target should not match")
	}
}
