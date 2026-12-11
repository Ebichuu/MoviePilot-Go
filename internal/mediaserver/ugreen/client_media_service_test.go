package ugreen

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMediaServiceSearchAndSessionExpiryRelogin(t *testing.T) {
	t.Parallel()

	var authCalls atomic.Int32
	var searchCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Users/AuthenticateByName":
			n := authCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessToken": "tok-" + string(rune('0'+n)),
				"User":        map[string]any{"Id": "uid-42"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/emby/Users/uid-42/Items":
			n := searchCalls.Add(1)
			// Simulate expired session on first search call -> must re-authenticate and retry once.
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if got := r.URL.Query().Get("api_key"); got != "tok-2" {
				t.Errorf("retry api_key = %q, want tok-2", got)
			}
			if got := r.URL.Query().Get("SearchTerm"); got != "Dune" {
				t.Errorf("SearchTerm = %q, want Dune", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"Id":             "item-1",
						"Name":           "沙丘",
						"OriginalTitle":  "Dune",
						"Type":           "Movie",
						"ProductionYear": 2021,
						"Path":           "/media/movies/Dune.mkv",
						"ProviderIds":    map[string]string{"Tmdb": "438631"},
					},
					{
						"Id":             "item-2",
						"Name":           "沙丘：预言",
						"Type":           "Series",
						"ProductionYear": 2024,
						"Path":           "/media/tv/DuneProphecy",
						"ProviderIds":    map[string]string{"tmdb": "90228"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		BaseURL:  srv.URL,
		Username: "admin",
		Password: "secret",
		Mode:     ModeMediaService,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if client.ConnectionMode() != ModeMediaService {
		t.Fatalf("ConnectionMode = %q, want %q", client.ConnectionMode(), ModeMediaService)
	}

	items, err := client.Search(context.Background(), "Dune")
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if authCalls.Load() != 2 {
		t.Fatalf("authCalls = %d, want 2 (initial + relogin)", authCalls.Load())
	}
	if searchCalls.Load() != 2 {
		t.Fatalf("searchCalls = %d, want 2 (401 + retry)", searchCalls.Load())
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2: %+v", len(items), items)
	}
	if items[0].ID != "item-1" || items[0].MediaType != "movie" || items[0].TMDBID != 438631 || items[0].Year != "2021" {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].ID != "item-2" || items[1].MediaType != "tv" || items[1].TMDBID != 90228 || !strings.Contains(items[1].Path, "DuneProphecy") {
		t.Fatalf("items[1] = %+v", items[1])
	}
}
