package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

func TestCreateSubscriptionStartEpisodeValidation(t *testing.T) {
	globalSubscriptionArtworkMemo = &subscriptionArtworkMemo{
		entries: make(map[string]resolvedSubscriptionArtwork),
	}

	tmdbProvider := stubArtworkProvider{
		source: "themoviedb",
		details: map[string]metadata.Media{
			"tv:19885": {
				Source:          "themoviedb",
				ID:              "19885",
				TMDBID:          "19885",
				Type:            "tv",
				Title:           "神探夏洛克",
				Year:            2010,
				PosterURL:       "https://image.tmdb.org/t/p/w500/sherlock.jpg",
				BackdropURL:     "https://image.tmdb.org/t/p/w1280/sherlock_bg.jpg",
				NumberOfSeasons: 4,
				SeasonInfo: []metadata.SeasonInfo{
					{SeasonNumber: 1, EpisodeCount: 3},
					{SeasonNumber: 2, EpisodeCount: 3},
				},
			},
			"tv:99999": {
				Source:          "themoviedb",
				ID:              "99999",
				TMDBID:          "99999",
				Type:            "tv",
				Title:           "连载番剧",
				Year:            2026,
				NumberOfSeasons: 1,
				SeasonInfo: []metadata.SeasonInfo{
					{SeasonNumber: 1, EpisodeCount: 12},
				},
			},
		},
	}
	coordinator, err := metadata.NewCoordinator([]metadata.Provider{tmdbProvider}, metadata.Options{
		Cache:          metadata.NewMemoryCache(64),
		CacheTTL:       time.Minute,
		RequestTimeout: 3 * time.Second,
		MaxResults:     20,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	deps := Dependencies{
		Config:   config.Config{MaxRequestBody: 1 << 20},
		Metadata: coordinator,
	}

	rejectCases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "start_episode greater than explicit total_episode",
			body:    `{"name":"某剧","type":"电视剧","season":1,"start_episode":5,"total_episode":3}`,
			wantMsg: "起始集数（5）不能大于总集数（3）",
		},
		{
			name:    "start_episode greater than TMDB season actual count when total_episode omitted",
			body:    `{"name":"神探夏洛克","type":"电视剧","year":"2010","tmdbid":19885,"season":1,"start_episode":5}`,
			wantMsg: "起始集数（5）大于该季已知总集数（3）",
		},
		{
			name:    "start_episode greater than TMDB season actual count when total_episode=0 and artwork provided",
			body:    `{"name":"神探夏洛克","type":"电视剧","year":"2010","tmdbid":19885,"season":1,"start_episode":4,"total_episode":0,"poster":"https://image.tmdb.org/t/p/w500/p.jpg","backdrop":"https://image.tmdb.org/t/p/w500/b.jpg"}`,
			wantMsg: "起始集数（4）大于该季已知总集数（3）",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := subscriptionHandlerRequest(tc.body)
			deps.createSubscription(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
			}
			if resp.Success || !strings.Contains(resp.Message, tc.wantMsg) {
				t.Fatalf("resp = %+v, want success=false with message containing %q", resp, tc.wantMsg)
			}
		})
	}

	t.Run("airing show with explicit total_episode exceeding TMDB is allowed", func(t *testing.T) {
		// deps.Store == nil will reach store check (500) rather than being blocked by start_episode validation (200 success=false).
		rec := httptest.NewRecorder()
		req := subscriptionHandlerRequest(`{"name":"连载番剧","type":"电视剧","year":"2026","tmdbid":99999,"season":1,"start_episode":13,"total_episode":24}`)
		deps.createSubscription(rec, req)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "起始集数") {
			t.Fatalf("airing subscription with explicit total_episode=24 was wrongly rejected: %s", rec.Body.String())
		}
	})
}
