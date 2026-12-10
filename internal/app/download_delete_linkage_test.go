package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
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

	client, err := NewQBittorrentTransferClient(qb.URL, "admin", "pass", "qB", 5*time.Second)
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
