package emby

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

func TestClientRefreshPathsRefreshesAllMatchedLibrariesAndFallsBack(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var refreshed []string
	var refreshAllCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Library/VirtualFolders", "/emby/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"ItemId": "lib-movies", "Name": "Movies", "Locations": []string{"/media/movies"}},
				{"ItemId": "lib-tv", "Name": "TV", "Locations": []string{"/media/tv"}},
				{"ItemId": "lib-tv-4k", "Name": "TV 4K", "Locations": []string{"/media/tv/4k"}},
			})
		case "/Items/lib-movies/Refresh", "/Items/lib-tv/Refresh", "/Items/lib-tv-4k/Refresh",
			"/emby/Items/lib-movies/Refresh", "/emby/Items/lib-tv/Refresh", "/emby/Items/lib-tv-4k/Refresh":
			mu.Lock()
			refreshed = append(refreshed, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "/Library/Refresh", "/emby/Library/Refresh":
			mu.Lock()
			refreshAllCount++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	err := client.RefreshPaths(t.Context(), []string{
		"/media/movies/A/A.mkv",
		"/media/movies/B/B.mkv", // deduplicated to lib-movies
		"/media/tv/4k/Show/E01.mkv",
	})
	if err != nil {
		t.Fatalf("RefreshPaths() error = %v", err)
	}
	want := []string{"/emby/Items/lib-movies/Refresh", "/emby/Items/lib-tv-4k/Refresh"}
	if len(refreshed) == 2 && refreshed[0] == "/Items/lib-movies/Refresh" {
		want = []string{"/Items/lib-movies/Refresh", "/Items/lib-tv-4k/Refresh"}
	}
	if !reflect.DeepEqual(refreshed, want) || refreshAllCount != 0 {
		t.Fatalf("refreshed=%v refreshAll=%d, want %v and 0", refreshed, refreshAllCount, want)
	}

	// Unmatched path falls back to RefreshAll
	refreshed = nil
	if err := client.RefreshPaths(t.Context(), []string{"/other/unmatched/file.mkv"}); err != nil {
		t.Fatalf("RefreshPaths(unmatched) error = %v", err)
	}
	if len(refreshed) != 0 || refreshAllCount != 1 {
		t.Fatalf("unmatched fallback: refreshed=%v refreshAll=%d, want empty and 1", refreshed, refreshAllCount)
	}
}
