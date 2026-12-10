package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
)

type memTransferWorkerStore struct {
	dirs   []downloadconfig.Directory
	dlHist map[string]DownloadHistoryLookup
	trHist []TransferHistoryRecord
}

func (s *memTransferWorkerStore) ListDirectories(_ context.Context) ([]downloadconfig.Directory, error) {
	return s.dirs, nil
}

func (s *memTransferWorkerStore) GetDownloadHistoryByHash(_ context.Context, hash string) (DownloadHistoryLookup, bool, error) {
	v, ok := s.dlHist[strings.ToLower(hash)]
	return v, ok, nil
}

func (s *memTransferWorkerStore) HasSuccessfulTransfer(_ context.Context, srcPath string) (bool, error) {
	norm := filepath.ToSlash(filepath.Clean(filepath.FromSlash(srcPath)))
	for _, r := range s.trHist {
		if r.Status && filepath.ToSlash(filepath.Clean(filepath.FromSlash(r.Src))) == norm {
			return true, nil
		}
	}
	return false, nil
}

func (s *memTransferWorkerStore) RecordTransferHistory(_ context.Context, rec TransferHistoryRecord) error {
	s.trHist = append(s.trHist, rec)
	return nil
}

func (s *memTransferWorkerStore) TransferExcludeWords(_ context.Context) ([]string, error) {
	return nil, nil
}

func TestDownloadTransferWorkerEndToEndAndMoveCleanup(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	libRoot := filepath.Join(tmp, "library")
	if err := os.MkdirAll(filepath.Join(dlRoot, "MoveSingle"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(libRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dlRoot, "MoveSingle", "Inception.2010.2160p.mkv")
	if err := os.WriteFile(srcFile, []byte("4k-movie"), 0o644); err != nil {
		t.Fatal(err)
	}

	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var mu sync.Mutex
	var tagged, deleted []string
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"hash":         hash,
				"name":         "MoveSingle",
				"save_path":    filepath.ToSlash(dlRoot),
				"content_path": filepath.ToSlash(filepath.Join(dlRoot, "MoveSingle")),
				"tags":         "MOVIEPILOT",
				"state":        "uploading",
				"progress":     1.0,
			}})
		case "/api/v2/torrents/files":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"index": 0, "name": "MoveSingle/Inception.2010.2160p.mkv", "size": 8, "priority": 1,
			}})
		case "/api/v2/torrents/addTags":
			mu.Lock()
			tagged = append(tagged, r.FormValue("hashes")+":"+r.FormValue("tags"))
			mu.Unlock()
		case "/api/v2/torrents/delete":
			mu.Lock()
			deleted = append(deleted, r.FormValue("hashes")+":"+r.FormValue("deleteFiles"))
			mu.Unlock()
		}
	}))
	defer qb.Close()

	client, err := NewQBittorrentTransferClient(qb.URL, "admin", "pass", "qB", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	store := &memTransferWorkerStore{
		dirs: []downloadconfig.Directory{{
			Storage: strPtr("local"), DownloadPath: strPtr(filepath.ToSlash(dlRoot)),
			MonitorType: strPtr("downloader"), TransferType: strPtr("move"),
			OverwriteMode: strPtr("never"), LibraryStorage: strPtr("local"),
			LibraryPath: strPtr(filepath.ToSlash(libRoot)), Renaming: boolPtr(true),
		}},
		dlHist: map[string]DownloadHistoryLookup{
			hash: {DownloadHash: hash, Type: "电影", Title: "Inception", Year: "2010", TMDBID: 27205},
		},
	}

	worker, err := NewDownloadTransferWorker(client, store, "MOVIEPILOT", organization.NamingTemplates{})
	if err != nil {
		t.Fatal(err)
	}
	report, err := worker.Process(context.Background())
	if err != nil {
		t.Fatalf("Process failed: %v", err)
	}
	if len(report.TransferredHashes) != 1 || report.TransferredHashes[0] != hash {
		t.Fatalf("expected transferred=%s got %v", hash, report.TransferredHashes)
	}
	dest := filepath.Join(libRoot, "Inception (2010)", "Inception (2010) - 2160p.mkv")
	if data, err := os.ReadFile(dest); err != nil || string(data) != "4k-movie" {
		t.Fatalf("expected organized dest file, err=%v data=%q", err, string(data))
	}
	if len(tagged) != 1 || tagged[0] != hash+":已整理" {
		t.Fatalf("expected addTags 已整理, got %v", tagged)
	}
	if len(deleted) != 1 || deleted[0] != hash+":true" {
		t.Fatalf("expected move-mode deleteFiles=true after all files moved, got %v", deleted)
	}
}
