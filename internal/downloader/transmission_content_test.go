package downloader

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTransmissionInspectTaskAndContent(t *testing.T) {
	t.Parallel()

	const (
		hash  = "1111111111111111111111111111111111111111"
		label = "mp-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(transmissionSessionHeader) == "" {
			w.Header().Set(transmissionSessionHeader, "sess-content-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Method != "torrent-get" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": "success",
			"arguments": map[string]any{
				"torrents": []map[string]any{{
					"hashString":  hash,
					"name":        "Show.S01",
					"labels":      []string{"MOVIEPILOT", label},
					"status":      6,
					"percentDone": 1.0,
					"totalSize":   300,
					"downloadDir": "/downloads",
					"files": []map[string]any{
						{"name": "Show.S01/Show.S01E01.mkv", "length": 200, "bytesCompleted": 200},
						{"name": "Show.S01/sample.mkv", "length": 100, "bytesCompleted": 0},
					},
					"fileStats": []map[string]any{
						{"wanted": true, "priority": 0},
						{"wanted": false, "priority": 0},
					},
				}},
			},
		})
	}))
	defer server.Close()

	tr, err := NewTransmission(TransmissionConfig{URL: server.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()

	submitter := NewTorrentBytesSubmitter(tr)
	content, found, err := submitter.InspectTaskContent(context.Background(), label, hash)
	if err != nil {
		t.Fatalf("InspectTaskContent() error = %v", err)
	}
	if !found {
		t.Fatal("InspectTaskContent() found = false")
	}
	if content.Task.Hash != hash || content.Task.Label != label || content.Task.State != TaskStateCompleted {
		t.Fatalf("unexpected task = %+v", content.Task)
	}
	if content.Task.SavePath != "/downloads" || content.Task.ContentPath != "/downloads/Show.S01" {
		t.Fatalf("unexpected paths: save=%q content=%q", content.Task.SavePath, content.Task.ContentPath)
	}
	wantFiles := []TaskContentFile{{RelativePath: "Show.S01/Show.S01E01.mkv", SizeBytes: 200}}
	if !reflect.DeepEqual(content.Files, wantFiles) {
		t.Fatalf("Files = %+v, want %+v", content.Files, wantFiles)
	}
}

func TestTransmissionInspectTaskContentRejectsIncompleteOrUnsafe(t *testing.T) {
	t.Parallel()

	const hash = "2222222222222222222222222222222222222222"

	cases := []struct {
		name      string
		status    int
		pct       float64
		files     []map[string]any
		fileStats []map[string]any
	}{
		{
			name:   "downloading torrent rejected",
			status: 4, pct: 0.5,
			files:     []map[string]any{{"name": "a.mkv", "length": 10, "bytesCompleted": 5}},
			fileStats: []map[string]any{{"wanted": true, "priority": 0}},
		},
		{
			name:   "incomplete wanted file rejected",
			status: 6, pct: 1.0,
			files:     []map[string]any{{"name": "a.mkv", "length": 10, "bytesCompleted": 5}},
			fileStats: []map[string]any{{"wanted": true, "priority": 0}},
		},
		{
			name:   "path traversal file rejected",
			status: 6, pct: 1.0,
			files:     []map[string]any{{"name": "../escape.mkv", "length": 10, "bytesCompleted": 10}},
			fileStats: []map[string]any{{"wanted": true, "priority": 0}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(transmissionSessionHeader) == "" {
					w.Header().Set(transmissionSessionHeader, "sess-reject")
					w.WriteHeader(http.StatusConflict)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrents": []map[string]any{{
							"hashString":  hash,
							"name":        "a.mkv",
							"labels":      []string{"MOVIEPILOT"},
							"status":      tc.status,
							"percentDone": tc.pct,
							"totalSize":   10,
							"downloadDir": "/downloads",
							"files":       tc.files,
							"fileStats":   tc.fileStats,
						}},
					},
				})
			}))
			defer server.Close()

			tr, err := NewTransmission(TransmissionConfig{URL: server.URL, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer tr.CloseIdleConnections()

			_, found, err := tr.InspectTaskContent(context.Background(), "", hash)
			if err == nil || found {
				t.Fatalf("InspectTaskContent() = (found=%v, err=%v), want error", found, err)
			}
			if !strings.Contains(err.Error(), "Transmission") {
				t.Fatalf("expected sanitized Transmission error, got %v", err)
			}
		})
	}
}
