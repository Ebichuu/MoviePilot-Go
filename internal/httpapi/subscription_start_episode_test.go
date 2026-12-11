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

func TestCreateSubscriptionRejectsStartEpisodeExceedingTotal(t *testing.T) {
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

	cases := []struct {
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
			name:    "start_episode greater than TMDB season actual episode count",
			body:    `{"name":"神探夏洛克","type":"电视剧","year":"2010","tmdbid":19885,"season":1,"start_episode":5,"total_episode":6}`,
			wantMsg: "起始集数（5）大于该季实际总集数（3）",
		},
		{
			name:    "start_episode greater than TMDB season actual count even when poster and backdrop provided",
			body:    `{"name":"神探夏洛克","type":"电视剧","year":"2010","tmdbid":19885,"season":1,"start_episode":4,"total_episode":6,"poster":"https://image.tmdb.org/t/p/w500/p.jpg","backdrop":"https://image.tmdb.org/t/p/w500/b.jpg"}`,
			wantMsg: "起始集数（4）大于该季实际总集数（3）",
		},
	}

	for _, tc := range cases {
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
}
