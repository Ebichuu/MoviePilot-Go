package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

type memSubscribeRSSUnitStore struct {
	mu    sync.Mutex
	subs  map[int64]SubscribeRSSRecord
	cache map[string][]indexer.Resource
}

func (s *memSubscribeRSSUnitStore) ListSubscribes(_ context.Context) ([]SubscribeRSSRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SubscribeRSSRecord, 0, len(s.subs))
	for _, r := range s.subs {
		out = append(out, r)
	}
	return out, nil
}
func (s *memSubscribeRSSUnitStore) UpdateSubscribe(_ context.Context, rec SubscribeRSSRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs[rec.ID] = rec
	return nil
}
func (s *memSubscribeRSSUnitStore) DeleteSubscribe(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, id)
	return nil
}
func (s *memSubscribeRSSUnitStore) GetRSSCache(_ context.Context, domain string) ([]indexer.Resource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]indexer.Resource(nil), s.cache[domain]...), nil
}
func (s *memSubscribeRSSUnitStore) SaveRSSCache(_ context.Context, domain string, items []indexer.Resource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[domain] = append([]indexer.Resource(nil), items...)
	return nil
}

func TestSubscribeRSSRunnerMovieBestVersionAndDuplicatePrevention(t *testing.T) {
	t.Parallel()

	var rssSrv *httptest.Server
	rssSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss.xml":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>UnitSite</title>
<item>
  <title>Dune.2021.1080p.WEB-DL.x264-GRP</title>
  <description>1080p</description>
  <guid>dune-1080</guid>
  <enclosure url="` + rssSrv.URL + `/dune.torrent" length="2000000000" type="application/x-bittorrent"/>
</item>
</channel></rss>`))
		case "/dune.torrent":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write([]byte("d8:announce16:http://127.0.0.14:infod6:lengthi1024e4:name8:dune.mkv12:piece lengthi262144e6:pieces20:aaaaaaaaaaaaaaaaaaaaee"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer rssSrv.Close()

	var mu sync.Mutex
	addCount := 0
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			mu.Lock()
			addCount++
			mu.Unlock()
			_, _ = w.Write([]byte("Ok."))
		}
	}))
	defer qbSrv.Close()

	client, err := NewQBittorrentTransferClient(qbSrv.URL, "admin", "pass", "qB", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pri := 98
	store := &memSubscribeRSSUnitStore{
		subs: map[int64]SubscribeRSSRecord{
			1: {ID: 1, Name: "Dune", Year: "2021", Type: "电影", State: "R", BestVersion: 1, CurrentPriority: &pri, FilterGroups: []string{"BV"}},
		},
		cache: make(map[string][]indexer.Resource),
	}
	runner, err := NewSubscribeRSSRunner(
		store, client,
		[]SubscribeRSSSite{{ID: 1, Name: "UnitSite", Domain: "unit.local", BaseURL: rssSrv.URL, RSSPath: "/rss.xml", Priority: 1}},
		SubscribeRSSConfig{
			RssSites:          []int{1},
			FilterRuleGroups:  []subscription.V2FilterRuleGroup{{Name: "BV", RuleString: "4K > 1080P > 720P"}},
			AllowPrivateHosts: true,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := runner.Refresh(context.Background()); err != nil {
		t.Fatalf("pass 1 refresh failed: %v", err)
	}
	if _, err := runner.Refresh(context.Background()); err != nil {
		t.Fatalf("pass 2 refresh failed: %v", err)
	}
	if addCount != 1 {
		t.Fatalf("expected exactly 1 push across 2 passes (no duplicate), got %d", addCount)
	}
	sub := store.subs[1]
	if sub.CurrentPriority == nil || *sub.CurrentPriority != 99 {
		t.Fatalf("expected upgraded current_priority=99, got %v", sub.CurrentPriority)
	}
	if len(sub.Note) != 1 || sub.Note[0] != 1 {
		t.Fatalf("expected movie note=[1] matching V2, got %v", sub.Note)
	}
}
