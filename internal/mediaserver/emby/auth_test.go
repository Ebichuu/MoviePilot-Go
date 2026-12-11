package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientAuthenticateEmbyAndJellyfin(t *testing.T) {
	t.Parallel()

	t.Run("Emby authenticates via /emby/Users/AuthenticateByName", func(t *testing.T) {
		var gotPath, gotAuthHeader string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuthHeader = r.Header.Get("X-Emby-Authorization")
			var body struct {
				Username string `json:"Username"`
				Pw       string `json:"Pw"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.Username == "embyuser" && body.Pw == "secret123" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"AccessToken":"emby-user-tok"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)

		c, err := NewClient(Config{ServerType: "emby", BaseURL: srv.URL, Token: "emby-api-key"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.CloseIdleConnections)

		tok, ok, err := c.Authenticate(context.Background(), "embyuser", "secret123")
		if err != nil || !ok || tok != "emby-user-tok" {
			t.Fatalf("Authenticate valid = (%q, %v, %v)", tok, ok, err)
		}
		if gotPath != "/emby/Users/AuthenticateByName" {
			t.Fatalf("path = %q, want /emby/Users/AuthenticateByName", gotPath)
		}
		if !strings.Contains(gotAuthHeader, `Token="emby-api-key"`) {
			t.Fatalf("X-Emby-Authorization = %q, missing server token", gotAuthHeader)
		}

		tok, ok, err = c.Authenticate(context.Background(), "embyuser", "wrong")
		if err != nil || ok || tok != "" {
			t.Fatalf("Authenticate invalid = (%q, %v, %v), want rejected", tok, ok, err)
		}
	})

	t.Run("Emby falls back to /Users/AuthenticateByName on 404", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/Users/AuthenticateByName" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"AccessToken":"fallback-tok"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		c, err := NewClient(Config{ServerType: "emby", BaseURL: srv.URL, Token: "emby-api-key"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.CloseIdleConnections)

		tok, ok, err := c.Authenticate(context.Background(), "alice", "pass")
		if err != nil || !ok || tok != "fallback-tok" {
			t.Fatalf("Authenticate fallback = (%q, %v, %v)", tok, ok, err)
		}
	})

	t.Run("Jellyfin authenticates via /Users/authenticatebyname", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"AccessToken":"jf-user-tok"}`))
		}))
		t.Cleanup(srv.Close)

		c, err := NewClient(Config{ServerType: "jellyfin", BaseURL: srv.URL, Token: "jf-api-key"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.CloseIdleConnections)

		tok, ok, err := c.Authenticate(context.Background(), "jfuser", "pass")
		if err != nil || !ok || tok != "jf-user-tok" {
			t.Fatalf("Authenticate jellyfin = (%q, %v, %v)", tok, ok, err)
		}
		if gotPath != "/Users/authenticatebyname" {
			t.Fatalf("path = %q, want /Users/authenticatebyname", gotPath)
		}
	})
}
