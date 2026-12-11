package zspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestClientRefreshPathsRefreshesAllMatchedLibraries(t *testing.T) {
	t.Parallel()
	var refreshed []string
	var refreshAllCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessToken": "zs-tok",
				"User":        map[string]any{"Id": "u1"},
			})
		case "/emby/Library/VirtualFolders/Query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"ItemId": "zs-lib-1", "Name": "Movies",
						"LibraryOptions": map[string]any{"PathInfos": []map[string]any{{"Path": "/nas/movies"}}},
					},
					{
						"ItemId": "zs-lib-2", "Name": "TV",
						"LibraryOptions": map[string]any{"PathInfos": []map[string]any{{"Path": "/nas/tv"}}},
					},
				},
			})
		case "/emby/Items/zs-lib-1/Refresh", "/emby/Items/zs-lib-2/Refresh":
			refreshed = append(refreshed, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case "/emby/Library/Refresh":
			refreshAllCount++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{BaseURL: srv.URL, Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.RefreshPaths(t.Context(), []string{"/nas/movies/a.mkv", "/nas/tv/b.mkv"}); err != nil {
		t.Fatalf("RefreshPaths() error = %v", err)
	}
	want := []string{"/emby/Items/zs-lib-1/Refresh", "/emby/Items/zs-lib-2/Refresh"}
	if !reflect.DeepEqual(refreshed, want) || refreshAllCount != 0 {
		t.Fatalf("refreshed=%v refreshAll=%d, want %v and 0", refreshed, refreshAllCount, want)
	}
}
