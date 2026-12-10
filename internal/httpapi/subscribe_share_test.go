package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

func TestSubscribeShareV2Shape(t *testing.T) {
	season := 2
	created := time.Date(2026, 11, 18, 3, 4, 5, 0, time.UTC)
	share := database.SubscribeShare{
		ID: 7, ShareKey: "abc123", Username: "admin", Title: "沙丘",
		MediaType: "电影", Year: "2021", Season: &season,
		MediaSource: "themoviedb", MediaID: "438631",
		Sites: []int{1, 2}, Filter: "4K", Description: "测试", Poster: "p.jpg",
		FollowCount: 3, CreatedAt: created,
	}
	payload := subscribeShareV2(share)
	for _, key := range []string{
		"id", "share_key", "username", "title", "media_type", "year", "season",
		"media_source", "media_id", "tmdbid", "sites", "filter", "description",
		"poster", "follow_count", "created_at",
	} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("share payload missing %q", key)
		}
	}
	if payload["season"] != season {
		t.Fatalf("season = %#v, want %d", payload["season"], season)
	}
	if payload["tmdbid"] != "438631" {
		t.Fatalf("tmdbid = %#v, want 438631", payload["tmdbid"])
	}
	if sites, ok := payload["sites"].([]int); !ok || len(sites) != 2 {
		t.Fatalf("sites = %#v", payload["sites"])
	}
	if payload["created_at"] != "2026-11-18T03:04:05Z" {
		t.Fatalf("created_at = %#v", payload["created_at"])
	}
}

func TestSubscribeShareV2NilSeason(t *testing.T) {
	payload := subscribeShareV2(database.SubscribeShare{ID: 1, Title: "x"})
	if payload["season"] != nil {
		t.Fatalf("season = %#v, want nil", payload["season"])
	}
}

func TestReadShareIDFromBodyAndQuery(t *testing.T) {
	body := httptest.NewRequest("POST", "/subscribe/follow", strings.NewReader(`{"share_id": 42}`))
	if got := readShareID(body); got != 42 {
		t.Fatalf("body share_id = %d, want 42", got)
	}
	query := httptest.NewRequest("GET", "/subscribe/refresh?share_id=9", nil)
	if got := readShareID(query); got != 9 {
		t.Fatalf("query share_id = %d, want 9", got)
	}
	bad := httptest.NewRequest("POST", "/subscribe/follow", strings.NewReader(`{}`))
	if got := readShareID(bad); got != 0 {
		t.Fatalf("missing share_id = %d, want 0", got)
	}
}

func TestTMDBMediaTypeMapping(t *testing.T) {
	if got := tmdbMediaType(string(media.TypeTV)); got != "tv" {
		t.Fatalf("tv mapping = %q", got)
	}
	if got := tmdbMediaType(string(media.TypeMovie)); got != "movie" {
		t.Fatalf("movie mapping = %q", got)
	}
	if got := tmdbMediaType(""); got != "movie" {
		t.Fatalf("empty mapping = %q", got)
	}
}

func TestNewShareKeyShape(t *testing.T) {
	first, second := newShareKey(), newShareKey()
	if len(first) != 16 || len(second) != 16 {
		t.Fatalf("share key length = %d/%d, want 16", len(first), len(second))
	}
	if first == second {
		t.Fatalf("share keys重复: %q", first)
	}
	if strings.Trim(first, "0123456789abcdef") != "" {
		t.Fatalf("share key 非十六进制: %q", first)
	}
}

type stubSubscribeScheduler struct {
	jobs []string
}

func (s *stubSubscribeScheduler) RunScheduler(_ context.Context, jobID string) (bool, error) {
	s.jobs = append(s.jobs, jobID)
	return true, nil
}

type stubSubscribeEnvSettings struct {
	values map[string]any
}

func (s stubSubscribeEnvSettings) Snapshot() map[string]any {
	return s.values
}

func (s stubSubscribeEnvSettings) Update(_ context.Context, updates map[string]any) (map[string]config.EnvironmentUpdateResult, error) {
	for k, v := range updates {
		s.values[k] = v
	}
	return map[string]config.EnvironmentUpdateResult{}, nil
}

func TestSubscribeCheckAndSearchSchedulerV2Parity(t *testing.T) {
	sched := &stubSubscribeScheduler{}
	deps := Dependencies{Scheduler: sched}

	// Non-superuser on GET /subscribe/check returns V2 {"success": false, "message": "订阅不存在"}.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/subscribe/check", nil)
	req = req.WithContext(context.WithValue(req.Context(), claimsContextKey, auth.Claims{Username: "alice", SuperUser: false}))
	rec := httptest.NewRecorder()
	deps.checkSubscribeShare(rec, req)
	var checkDenied map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &checkDenied); err != nil {
		t.Fatalf("decode check denied: %v", err)
	}
	if checkDenied["success"] != false || checkDenied["message"] != "订阅不存在" {
		t.Fatalf("non-superuser check = %#v", checkDenied)
	}

	// Superuser on GET /subscribe/check triggers subscribe_tmdb and returns {"success": true}.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/subscribe/check", nil)
	req = req.WithContext(context.WithValue(req.Context(), claimsContextKey, auth.Claims{Username: "admin", SuperUser: true}))
	rec = httptest.NewRecorder()
	deps.checkSubscribeShare(rec, req)
	var checkOK map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &checkOK); err != nil {
		t.Fatalf("decode check ok: %v", err)
	}
	if checkOK["success"] != true {
		t.Fatalf("superuser check = %#v", checkOK)
	}

	// GET /subscribe/search without keyword/page/count triggers subscribe_search.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/subscribe/search", nil)
	req = req.WithContext(context.WithValue(req.Context(), claimsContextKey, auth.Claims{Username: "admin", SuperUser: true}))
	rec = httptest.NewRecorder()
	deps.subscribeSearch(rec, req)
	var searchOK map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &searchOK); err != nil {
		t.Fatalf("decode search ok: %v", err)
	}
	if searchOK["success"] != true {
		t.Fatalf("subscribe search = %#v", searchOK)
	}

	if len(sched.jobs) != 2 || sched.jobs[0] != "subscribe_tmdb" || sched.jobs[1] != "subscribe_search" {
		t.Fatalf("scheduler jobs = %#v, want [subscribe_tmdb subscribe_search]", sched.jobs)
	}
}

func TestDeleteSubscribeShareUsesConfiguredMPServerHost(t *testing.T) {
	var gotPath, gotShareUID string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotShareUID = r.URL.Query().Get("share_uid")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
	}))
	t.Cleanup(upstream.Close)

	deps := Dependencies{
		Store: &database.Store{},
		EnvironmentSettings: stubSubscribeEnvSettings{
			values: map[string]any{"MP_SERVER_HOST": upstream.URL},
		},
	}

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("share_id", "101")
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/subscribe/share/101", nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	req = req.WithContext(context.WithValue(req.Context(), claimsContextKey, auth.Claims{Username: "alice"}))
	rec := httptest.NewRecorder()
	deps.deleteSubscribeShare(rec, req)

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode delete share response: %v", err)
	}
	if resp["success"] != true {
		t.Fatalf("delete share resp = %#v", resp)
	}
	if gotPath != "/subscribe/share/101" || gotShareUID != "alice" {
		t.Fatalf("upstream got path=%q share_uid=%q, want /subscribe/share/101 & alice", gotPath, gotShareUID)
	}
}
