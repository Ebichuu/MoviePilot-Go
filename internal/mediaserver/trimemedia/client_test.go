package trimemedia

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestLoginUsesV2ProtocolWithSHA256(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotPassword string
	var v1Called atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.URL.Path == "/v/api/v1/login" {
			v1Called.Add(1)
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/v/api/v2/user/loginByPassword" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotPassword = body["password"]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"token": "v2-token-ok"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		BaseURL:  srv.URL + "/v",
		Username: "fnuser",
		Password: "secret-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Login(t.Context()); err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	sum := sha256.Sum256([]byte("secret-password"))
	wantHash := hex.EncodeToString(sum[:])
	if gotPath != "/v/api/v2/user/loginByPassword" {
		t.Fatalf("path = %q, want /v/api/v2/user/loginByPassword", gotPath)
	}
	if gotPassword != wantHash {
		t.Fatalf("password = %q, want SHA256 %q", gotPassword, wantHash)
	}
	if v1Called.Load() != 0 {
		t.Fatalf("v1 should not be called when v2 succeeds")
	}
}

func TestLoginV2BusinessErrorDoesNotFallbackToV1(t *testing.T) {
	t.Parallel()
	var v1Called atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v/api/v2/user/loginByPassword":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1001, "msg": "wrong password"})
		case "/v/api/v1/login":
			v1Called.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"token": "should-not-use"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{BaseURL: srv.URL + "/v", Username: "fnuser", Password: "bad"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Login(t.Context()); err == nil {
		t.Fatal("expected error on v2 business rejection")
	}
	if v1Called.Load() != 0 {
		t.Fatalf("v1 fallback called %d times, want 0", v1Called.Load())
	}
}

func TestLoginFallsBackToV1WhenV2Unavailable(t *testing.T) {
	t.Parallel()
	var gotV1Password string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v/api/v2/user/loginByPassword":
			http.NotFound(w, r)
		case "/v/api/v1/login":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotV1Password = body["password"]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"token": "v1-token"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{BaseURL: srv.URL + "/v", Username: "fnuser", Password: "legacy-plain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Login(t.Context()); err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if gotV1Password != "legacy-plain" {
		t.Fatalf("v1 password = %q, want legacy-plain", gotV1Password)
	}
}
