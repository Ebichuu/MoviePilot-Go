package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
)

func TestClientRefreshPathsMatchesLibraryAndFallsBack(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var refreshCalls []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "plex-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/library/sections":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"MediaContainer": {
					"machineIdentifier": "plex-machine-1",
					"Directory": [
						{"key": "1", "title": "Movies", "type": "movie", "Location": [{"path": "/media/movies"}]},
						{"key": "2", "title": "TV", "type": "show", "Location": [{"path": "/media/tv"}]},
						{"key": "3", "title": "Root", "type": "movie", "Location": [{"path": "/media/special"}]},
						{"key": "4", "title": "Nested", "type": "movie", "Location": [{"path": "/media/special/4k"}]}
					]
				}
			}`))
		case "/library/sections/1/refresh",
			"/library/sections/2/refresh",
			"/library/sections/3/refresh",
			"/library/sections/4/refresh",
			"/library/sections/all/refresh":
			mu.Lock()
			entry := r.URL.Path
			if p := r.URL.Query().Get("path"); p != "" {
				entry += "?path=" + p
			}
			refreshCalls = append(refreshCalls, entry)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(Config{BaseURL: srv.URL, Token: "plex-secret"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	reset := func() {
		mu.Lock()
		refreshCalls = nil
		mu.Unlock()
	}
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), refreshCalls...)
	}

	t.Run("single movie refreshes only movie folder", func(t *testing.T) {
		reset()
		if err := client.RefreshPaths(context.Background(), []string{"/media/movies/Inception (2010)/Inception (2010) - 1080p.mkv"}); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/1/refresh?path=/media/movies/Inception (2010)"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("multiple episodes in same season folder deduplicate to one refresh", func(t *testing.T) {
		reset()
		paths := []string{
			"/media/tv/Show/Season 01/Show - S01E01.mkv",
			"/media/tv/Show/Season 01/Show - S01E02.mkv",
			"/media/tv/Show/Season 01/Show - S01E03.mkv",
		}
		if err := client.RefreshPaths(context.Background(), paths); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/2/refresh?path=/media/tv/Show/Season 01"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("multiple files in two different folders trigger two targeted refreshes", func(t *testing.T) {
		reset()
		paths := []string{
			"/media/tv/Show/Season 01/Show - S01E01.mkv",
			"/media/tv/Show/Season 02/Show - S02E01.mkv",
		}
		if err := client.RefreshPaths(context.Background(), paths); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{
			"/library/sections/2/refresh?path=/media/tv/Show/Season 01",
			"/library/sections/2/refresh?path=/media/tv/Show/Season 02",
		}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("nested library picks longest matching section", func(t *testing.T) {
		reset()
		if err := client.RefreshPaths(context.Background(), []string{"/media/special/4k/Dune/Dune.mkv"}); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/4/refresh?path=/media/special/4k/Dune"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("prefix lookalike outside library falls back to full refresh", func(t *testing.T) {
		reset()
		if err := client.RefreshPaths(context.Background(), []string{"/media/movies2/Other/Other.mkv"}); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/all/refresh"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("mixed matched and unmatched paths falls back to full refresh", func(t *testing.T) {
		reset()
		paths := []string{
			"/media/movies/Inception (2010)/Inception.mkv",
			"/unmapped/elsewhere/Video.mkv",
		}
		if err := client.RefreshPaths(context.Background(), paths); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/all/refresh"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})

	t.Run("empty paths falls back to full refresh", func(t *testing.T) {
		reset()
		if err := client.RefreshPaths(context.Background(), nil); err != nil {
			t.Fatalf("RefreshPaths: %v", err)
		}
		want := []string{"/library/sections/all/refresh"}
		if got := calls(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %#v, want %#v", got, want)
		}
	})
}

func TestClientAuthenticateDirectTokenOnlyNoResourcesLookup(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var plexTVPaths []string
	var pmsPaths []string

	plexTV := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		plexTVPaths = append(plexTVPaths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/users/sign_in.json":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			login := r.FormValue("user[login]")
			pass := r.FormValue("user[password]")
			w.Header().Set("Content-Type", "application/json")
			switch {
			case login == "owner@example.com" && pass == "OwnerPass!":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"user": map[string]any{"username": "owner_plex", "authToken": "owner-tok"},
				})
			case login == "shared@example.com" && pass == "SharedPass!":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"user": map[string]any{"username": "shared_plex", "authentication_token": "shared-account-tok"},
				})
			default:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"Invalid email, username, or password."}`))
			}
		case "/api/v2/resources":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"clientIdentifier":"server-machine-42","accessToken":"shared-server-tok","provides":"server"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(plexTV.Close)

	pms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		pmsPaths = append(pmsPaths, r.URL.Path)
		mu.Unlock()
		tok := r.Header.Get("X-Plex-Token")
		if r.URL.Path == "/" && tok == "owner-tok" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"server-machine-42"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(pms.Close)

	client, err := NewClient(Config{
		BaseURL:   pms.URL,
		Token:     "admin-server-tok",
		SignInURL: plexTV.URL + "/users/sign_in.json",
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	t.Run("server owner logs in by email and resolves plex username", func(t *testing.T) {
		tok, name, ok, err := client.Authenticate(context.Background(), "owner@example.com", "OwnerPass!")
		if err != nil || !ok || tok != "owner-tok" || name != "owner_plex" {
			t.Fatalf("Authenticate owner = (%q, %q, %v, %v)", tok, name, ok, err)
		}
	})

	t.Run("direct server 401 fails immediately without calling resources endpoint", func(t *testing.T) {
		mu.Lock()
		plexTVPaths = nil
		pmsPaths = nil
		mu.Unlock()

		tok, name, ok, err := client.Authenticate(context.Background(), "shared@example.com", "SharedPass!")
		if err != nil || ok || tok != "" || name != "" {
			t.Fatalf("Authenticate direct-401 = (%q, %q, %v, %v), want rejected", tok, name, ok, err)
		}
		mu.Lock()
		gotPlexTV := append([]string(nil), plexTVPaths...)
		gotPMS := append([]string(nil), pmsPaths...)
		mu.Unlock()
		if !reflect.DeepEqual(gotPlexTV, []string{"/users/sign_in.json"}) {
			t.Fatalf("plex.tv requests = %#v, want only [/users/sign_in.json] (must not call /api/v2/resources)", gotPlexTV)
		}
		if !reflect.DeepEqual(gotPMS, []string{"/"}) {
			t.Fatalf("pms requests = %#v, want only [/] (must not call /identity or retry)", gotPMS)
		}
	})

	t.Run("wrong plex password is rejected", func(t *testing.T) {
		tok, name, ok, err := client.Authenticate(context.Background(), "owner@example.com", "WrongPass!")
		if err != nil || ok || tok != "" || name != "" {
			t.Fatalf("Authenticate wrong pass = (%q, %q, %v, %v), want rejected", tok, name, ok, err)
		}
	})

	// Sanity check URL query encoding on RefreshSectionPath.
	t.Run("RefreshSectionPath escapes section key and path", func(t *testing.T) {
		var gotQuery string
		checkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(checkSrv.Close)
		c, err := NewClient(Config{BaseURL: checkSrv.URL, Token: "tok"})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.RefreshSectionPath(context.Background(), "7", "/media/电影/星际穿越 (2014)"); err != nil {
			t.Fatal(err)
		}
		vals, err := url.ParseQuery(gotQuery)
		if err != nil || vals.Get("path") != "/media/电影/星际穿越 (2014)" {
			t.Fatalf("raw query = %q (parsed=%v err=%v)", gotQuery, vals, err)
		}
	})
}
