package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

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
}
