package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/mediaconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/plex"
)

func TestMediaServerRuntimePlexTargetedRefreshWithPathMapping(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var plexRefreshCalls []string
	var embyAllRefreshes int

	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/sections":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"MediaContainer": {
					"machineIdentifier": "plex-id-1",
					"Directory": [
						{"key": "1", "title": "Movies", "type": "movie", "Location": [{"path": "/plex/movies"}]}
					]
				}
			}`))
		case "/library/sections/1/refresh", "/library/sections/all/refresh":
			mu.Lock()
			entry := r.URL.Path
			if p := r.URL.Query().Get("path"); p != "" {
				entry += "?path=" + p
			}
			plexRefreshCalls = append(plexRefreshCalls, entry)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(plexSrv.Close)

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/Library/Refresh" {
			mu.Lock()
			embyAllRefreshes++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(embySrv.Close)

	snap := mediaconfig.Snapshot{
		Servers: []mediaconfig.Server{
			{
				ID:      "plex-1",
				Name:    "MainPlex",
				Type:    "plex",
				Enabled: true,
				Config:  mediaconfig.Config{Host: plexSrv.URL, Token: "plex-tok"},
				PathMapping: []mediaconfig.PathMapping{
					{LocalRoot: "/local/movies", EmbyRoot: "/plex/movies", RemoteStyle: mediaconfig.PathStylePOSIX},
				},
			},
			{
				ID:      "emby-1",
				Name:    "MainEmby",
				Type:    "emby",
				Enabled: true,
				Config:  mediaconfig.Config{Host: embySrv.URL, APIKey: "emby-key"},
			},
		},
	}

	rt, err := buildMediaServerRuntime(snap, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("buildMediaServerRuntime: %v", err)
	}
	t.Cleanup(rt.CloseIdleConnections)

	if err := rt.RefreshMediaServersByPaths(context.Background(), []string{
		"/local/movies/Dune (2024)/Dune (2024) - 2160p.mkv",
	}); err != nil {
		t.Fatalf("RefreshMediaServersByPaths: %v", err)
	}

	mu.Lock()
	gotPlex := append([]string(nil), plexRefreshCalls...)
	gotEmby := embyAllRefreshes
	mu.Unlock()

	wantPlex := []string{"/library/sections/1/refresh?path=/plex/movies/Dune (2024)"}
	if !reflect.DeepEqual(gotPlex, wantPlex) {
		t.Fatalf("Plex refresh calls = %#v, want %#v", gotPlex, wantPlex)
	}
	if gotEmby != 1 {
		t.Fatalf("Emby RefreshAll count = %d, want 1", gotEmby)
	}

	// Verify mediaindex.Registry resolved Plex server implements mediaindex.PathRefresher.
	ref := mediaindex.ServerRef{
		ID:          "plex-1",
		Name:        "MainPlex",
		Type:        "plex",
		Fingerprint: mediaServerEndpointFingerprint(snap.Servers[0]),
	}
	srv, ok := rt.Resolve(ref)
	if !ok {
		t.Fatal("Resolve(plex-1) = false, want true")
	}
	pr, ok := srv.(mediaindex.PathRefresher)
	if !ok {
		t.Fatal("resolved Plex mediaindex.Server does not implement mediaindex.PathRefresher")
	}
	mu.Lock()
	plexRefreshCalls = nil
	mu.Unlock()
	if err := pr.RefreshPaths(context.Background(), []string{"/plex/movies/Matrix (1999)/Matrix.mkv"}); err != nil {
		t.Fatalf("mediaindex PathRefresher.RefreshPaths: %v", err)
	}
	mu.Lock()
	gotPlex = append([]string(nil), plexRefreshCalls...)
	mu.Unlock()
	wantPlex = []string{"/library/sections/1/refresh?path=/plex/movies/Matrix (1999)"}
	if !reflect.DeepEqual(gotPlex, wantPlex) {
		t.Fatalf("mediaindex Plex refresh calls = %#v, want %#v", gotPlex, wantPlex)
	}
}

func TestMediaServerRuntimeAuthenticateAuxiliaryPriorityAndPlexEmail(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var attemptOrder []string

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attemptOrder = append(attemptOrder, "emby")
		mu.Unlock()
		var body struct {
			Username string `json:"Username"`
			Pw       string `json:"Pw"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Username == "emby_alice" && body.Pw == "embyPass" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"AccessToken":"emby-tok-1"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(embySrv.Close)

	jellyfinSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attemptOrder = append(attemptOrder, "jellyfin")
		mu.Unlock()
		var body struct {
			Username string `json:"Username"`
			Pw       string `json:"Pw"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Username == "jf_bob" && body.Pw == "jfPass" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"AccessToken":"jf-tok-1"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(jellyfinSrv.Close)

	plexTV := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attemptOrder = append(attemptOrder, "plex")
		mu.Unlock()
		_ = r.ParseForm()
		if r.FormValue("user[login]") == "carol@plex.test" && r.FormValue("user[password]") == "plexPass" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"user":{"username":"plex_carol","authToken":"plex-carol-tok"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(plexTV.Close)

	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("X-Plex-Token") == "plex-carol-tok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(plexSrv.Close)

	// Intentionally put Plex first in config to verify V2 priority ordering: Emby(1) -> Jellyfin(2) -> Plex(3).
	snap := mediaconfig.Snapshot{
		Servers: []mediaconfig.Server{
			{ID: "plex-1", Name: "HomePlex", Type: "plex", Enabled: true, Config: mediaconfig.Config{Host: plexSrv.URL, Token: "srv-tok"}},
			{ID: "jf-1", Name: "HomeJF", Type: "jellyfin", Enabled: true, Config: mediaconfig.Config{Host: jellyfinSrv.URL, APIKey: "jf-key"}},
			{ID: "emby-1", Name: "HomeEmby", Type: "emby", Enabled: true, Config: mediaconfig.Config{Host: embySrv.URL, APIKey: "emby-key"}},
		},
	}

	rt, err := buildMediaServerRuntime(snap, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("buildMediaServerRuntime: %v", err)
	}
	t.Cleanup(rt.CloseIdleConnections)

	// Inject local Plex.tv mock URL into the built Plex client.
	customPlex, err := plex.NewClient(plex.Config{
		BaseURL:   plexSrv.URL,
		Token:     "srv-tok",
		SignInURL: plexTV.URL + "/users/sign_in.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(customPlex.CloseIdleConnections)
	rt.byID["plex-1"].client = &plexMediaServerAdapter{client: customPlex}

	t.Run("Plex login falls through Emby -> Jellyfin -> Plex and resolves username", func(t *testing.T) {
		mu.Lock()
		attemptOrder = nil
		mu.Unlock()
		res, ok := rt.AuthenticateAuxiliary(context.Background(), "carol@plex.test", "plexPass")
		if !ok {
			t.Fatal("AuthenticateAuxiliary(plex) = false, want true")
		}
		if res.Username != "plex_carol" || res.Channel != "Plex" || res.Service != "HomePlex" || res.Token != "plex-carol-tok" {
			t.Fatalf("unexpected result: %+v", res)
		}
		mu.Lock()
		gotOrder := append([]string(nil), attemptOrder...)
		mu.Unlock()
		wantOrder := []string{"emby", "jellyfin", "plex"}
		if !reflect.DeepEqual(gotOrder, wantOrder) {
			t.Fatalf("attempt order = %#v, want %#v", gotOrder, wantOrder)
		}
	})

	t.Run("Emby login succeeds on first priority server", func(t *testing.T) {
		res, ok := rt.AuthenticateAuxiliary(context.Background(), "emby_alice", "embyPass")
		if !ok || res.Username != "emby_alice" || res.Channel != "Emby" || res.Service != "HomeEmby" {
			t.Fatalf("AuthenticateAuxiliary(emby) = (%+v, %v)", res, ok)
		}
	})

	t.Run("Jellyfin login succeeds on second priority server", func(t *testing.T) {
		res, ok := rt.AuthenticateAuxiliary(context.Background(), "jf_bob", "jfPass")
		if !ok || res.Username != "jf_bob" || res.Channel != "Jellyfin" || res.Service != "HomeJF" {
			t.Fatalf("AuthenticateAuxiliary(jellyfin) = (%+v, %v)", res, ok)
		}
	})
}
