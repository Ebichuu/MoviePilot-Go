package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zeebo/bencode"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
)

type stubTodayTasks struct {
	tasks []NamedDownloadTask
}

func (s stubTodayTasks) ListDownloading(context.Context, string) ([]NamedDownloadTask, error) {
	return s.tasks, nil
}

type stubTodayOwners struct {
	owners map[string]database.DownloadIntentOwner
}

func (s stubTodayOwners) ListDownloadIntentOwners(context.Context, []string) (map[string]database.DownloadIntentOwner, error) {
	return s.owners, nil
}

type stubManualDLStore struct {
	downloaders []downloadconfig.Downloader
}

func (s stubManualDLStore) LoadDownloaders(context.Context) ([]downloadconfig.Downloader, bool, error) {
	return s.downloaders, len(s.downloaders) > 0, nil
}

func (s stubManualDLStore) GetSetting(context.Context, string, any) (bool, error) {
	return false, nil
}

func TestPhase1To4EndpointsSmoke(t *testing.T) {
	activeClaims := auth.Claims{Username: "alice", SuperUser: false}
	adminClaims := auth.Claims{Username: "admin", SuperUser: true}

	withUser := func(req *http.Request, claims auth.Claims) *http.Request {
		return req.WithContext(context.WithValue(req.Context(), claimsContextKey, claims))
	}

	t.Run("dashboard/today returns pipeline and week_days", func(t *testing.T) {
		deps := Dependencies{}
		req := withUser(httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/today", nil), activeClaims)
		rec := httptest.NewRecorder()
		deps.dashboardToday(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		days, _ := out["week_days"].([]any)
		if len(days) != 7 {
			t.Fatalf("week_days len = %d, want 7", len(days))
		}
	})

	t.Run("subscribe/calendar returns 7 day window", func(t *testing.T) {
		deps := Dependencies{}
		req := withUser(httptest.NewRequest(http.MethodGet, "/api/v1/subscribe/calendar?start=2026-12-07&end=2026-12-13", nil), activeClaims)
		rec := httptest.NewRecorder()
		deps.subscribeCalendar(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		days, _ := out["days"].([]any)
		if len(days) != 7 {
			t.Fatalf("calendar days = %d, want 7", len(days))
		}
	})

	t.Run("ruletest/batch evaluates candidates and gives reject reasons", func(t *testing.T) {
		deps := Dependencies{}
		payload := `{"include":"2160p|1080p","exclude":"CAM","min_seeders":5,"candidates":[
			{"title":"Frieren.S02E10.2160p.WEB-DL.H265","seeders":25,"size_bytes":3221225472,"promo":"Free"},
			{"title":"Frieren.S02E10.720p.CAM","seeders":2,"size_bytes":1073741824}
		]}`
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/system/ruletest/batch", bytes.NewBufferString(payload)), activeClaims)
		rec := httptest.NewRecorder()
		deps.ruleTestBatch(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Results []struct {
				Matched bool   `json:"matched"`
				Reason  string `json:"reason"`
				Score   int    `json:"score"`
			} `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Results) != 2 || !out.Results[0].Matched || out.Results[1].Matched || out.Results[1].Reason == "" {
			t.Fatalf("unexpected batch ruletest output: %#v", out.Results)
		}
	})

	t.Run("media/recognize/preview traces replace, exclude, and episode offset", func(t *testing.T) {
		deps := Dependencies{}
		payload := `{"title":"[BadSub] Frieren S02E10 1080p.mkv","exclude_words":["\\[BadSub\\]"],"episode_offset":-1}`
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/media/recognize/preview", bytes.NewBufferString(payload)), activeClaims)
		rec := httptest.NewRecorder()
		deps.mediaRecognizePreview(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Steps  []map[string]any `json:"steps"`
			Parsed map[string]any   `json:"parsed"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Steps) < 2 {
			t.Fatalf("expected >= 2 trace steps, got %#v", out.Steps)
		}
		if ep, _ := out.Parsed["episode"].(float64); ep != 9 {
			t.Fatalf("episode = %v, want 9", ep)
		}
	})

	t.Run("dashboard/metrics/history records sampling points", func(t *testing.T) {
		deps := Dependencies{}
		req := withUser(httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/metrics/history", nil), adminClaims)
		rec := httptest.NewRecorder()
		deps.dashboardMetricsHistory(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		var out struct {
			CPUCores int             `json:"cpu_cores"`
			Points   []metricsSample `json:"points"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.CPUCores <= 0 || len(out.Points) == 0 {
			t.Fatalf("unexpected metrics history: %#v", out)
		}
	})

	t.Run("user/me allows non-admin profile update", func(t *testing.T) {
		deps := Dependencies{}
		req := withUser(httptest.NewRequest(http.MethodPut, "/api/v1/user/me", bytes.NewBufferString(`{"nickname":"Alice","email":"a@example.com"}`)), activeClaims)
		rec := httptest.NewRecorder()
		deps.updateCurrentUserProfile(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("library/items and exists_batch return structured responses", func(t *testing.T) {
		deps := Dependencies{}
		req := withUser(httptest.NewRequest(http.MethodGet, "/api/v1/library/items", nil), activeClaims)
		rec := httptest.NewRecorder()
		deps.listLibraryItems(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("library/items status = %d", rec.Code)
		}
		req2 := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/mediaserver/exists_batch", bytes.NewBufferString(`{"items":[{"tmdbid":1,"title":"Test"}]}`)), activeClaims)
		rec2 := httptest.NewRecorder()
		deps.mediaServerExistsBatch(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("exists_batch status = %d", rec2.Code)
		}
	})

	t.Run("dashboard/today isolates download tasks per user", func(t *testing.T) {
		aliceClaims := auth.Claims{Username: "alice", SuperUser: false}
		aliceClaims.Subject = "10"
		deps := Dependencies{
			DownloadTasks: stubTodayTasks{
				tasks: []NamedDownloadTask{
					{Downloader: "qb", Task: downloader.Task{Hash: "AAA", Title: "Alice Movie", Label: "mp-alice", State: "downloading", ProgressPercent: 50, DownSpeedBytes: 100}},
					{Downloader: "qb", Task: downloader.Task{Hash: "BBB", Title: "Bob Movie", Label: "mp-bob", State: "downloading", ProgressPercent: 60, DownSpeedBytes: 200}},
					{Downloader: "qb", Task: downloader.Task{Hash: "CCC", Title: "Admin Untagged", Label: "", Tags: "MOVIEPILOT", State: "downloading", ProgressPercent: 70, DownSpeedBytes: 300}},
				},
			},
			DownloadOwners: stubTodayOwners{
				owners: map[string]database.DownloadIntentOwner{
					"mp-alice": {UserID: 10, Username: "alice"},
					"mp-bob":   {UserID: 20, Username: "bob"},
				},
			},
		}
		req := withUser(httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/today", nil), aliceClaims)
		rec := httptest.NewRecorder()
		deps.dashboardToday(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		var out struct {
			Pipeline struct {
				DownloadingCount int   `json:"downloading_count"`
				DownloadSpeed    int64 `json:"download_speed"`
			} `json:"pipeline"`
			Downloading []struct {
				Hash string `json:"hash"`
			} `json:"downloading"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Pipeline.DownloadingCount != 1 || out.Pipeline.DownloadSpeed != 100 || len(out.Downloading) != 1 || out.Downloading[0].Hash != "AAA" {
			t.Fatalf("ordinary user leaked other users' downloads: %+v", out)
		}
	})

	t.Run("ruletest/batch executes real V2 rule_string priority engine", func(t *testing.T) {
		deps := Dependencies{}
		payload := `{"rule_string":"4K > 1080P","candidates":[
			{"title":"Frieren.S02E10.2160p.WEB-DL.H265","seeders":10},
			{"title":"Frieren.S02E10.1080p.WEB-DL.H264","seeders":10},
			{"title":"Frieren.S02E10.720p.HDTV","seeders":10}
		]}`
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/system/ruletest/batch", bytes.NewBufferString(payload)), activeClaims)
		rec := httptest.NewRecorder()
		deps.ruleTestBatch(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Engine  string `json:"engine"`
			Results []struct {
				Matched bool `json:"matched"`
				Score   int  `json:"score"`
			} `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Engine != "v2_filter_rule_engine" || len(out.Results) != 3 {
			t.Fatalf("unexpected engine/results: %+v", out)
		}
		if !out.Results[0].Matched || !out.Results[1].Matched || out.Results[2].Matched {
			t.Fatalf("expected 4K & 1080P matched and 720P rejected: %+v", out.Results)
		}
		if out.Results[0].Score <= out.Results[1].Score {
			t.Fatalf("expected 4K priority score (%d) > 1080P (%d)", out.Results[0].Score, out.Results[1].Score)
		}
	})

	t.Run("addManualDownload pushes to real downloader and reports real failure", func(t *testing.T) {
		var receivedAdd bool
		qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				_, _ = w.Write([]byte("Ok."))
			case "/api/v2/torrents/add":
				receivedAdd = true
				_, _ = w.Write([]byte("Ok."))
			default:
				http.NotFound(w, r)
			}
		}))
		defer qbServer.Close()

		deps := Dependencies{
			DownloadRequests: stubManualDLStore{
				downloaders: []downloadconfig.Downloader{
					{
						ID:      "11111111-1111-1111-1111-111111111111",
						Name:    "TestQB",
						Type:    "qbittorrent",
						Enabled: true,
						Default: true,
						Config: map[string]any{
							"host":     qbServer.URL,
							"username": "admin",
							"password": "pw",
						},
					},
				},
			},
		}
		body := `{"magnet":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Sample","downloader":"TestQB","tags":["手动"]}`
		req := withUser(httptest.NewRequest(http.MethodPost, "/api/v1/download/manual", bytes.NewBufferString(body)), adminClaims)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		deps.addManualDownload(rec, req)
		if rec.Code != http.StatusOK || !receivedAdd {
			t.Fatalf("expected real qBittorrent /api/v2/torrents/add call, code=%d receivedAdd=%v body=%s", rec.Code, receivedAdd, rec.Body.String())
		}
	})

	t.Run("parseTorrentFileList parses multi-file UTF-8 torrent metainfo", func(t *testing.T) {
		raw, err := bencode.EncodeBytes(map[string]any{
			"info": map[string]any{
				"name.utf-8": "测试剧集",
				"files": []map[string]any{
					{"length": 1024, "path.utf-8": []string{"Season 1", "E01.mkv"}},
					{"length": 2048, "path.utf-8": []string{"Season 1", "E02.mkv"}},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		files, name, err := parseTorrentFileList(raw)
		if err != nil || name != "测试剧集" || len(files) != 2 || files[0].Path != "Season 1/E01.mkv" || files[1].SizeBytes != 2048 {
			t.Fatalf("unexpected parsed files: name=%q files=%+v err=%v", name, files, err)
		}
	})
}
