package ugreen

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testRSAPubBase64(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	return base64.StdEncoding.EncodeToString(pemBytes)
}

func TestResolveConnectionModePort9443(t *testing.T) {
	t.Parallel()
	mode, explicit := resolveConnectionMode("https://nas.example:9443", "")
	if mode != ModeMediaService || explicit {
		t.Fatalf("9443 default = (%q, %v), want (media_service, false)", mode, explicit)
	}
	mode, explicit = resolveConnectionMode("https://nas.example:9443", "internal")
	if mode != ModeInternal || !explicit {
		t.Fatalf("9443 explicit internal = (%q, %v), want (internal, true)", mode, explicit)
	}
	mode, explicit = resolveConnectionMode("https://nas.example:9999", "")
	if mode != ModeInternal || explicit {
		t.Fatalf("9999 default = (%q, %v), want (internal, false)", mode, explicit)
	}
}

func TestLoginPort9443AutoFallsBackToInternalOn401(t *testing.T) {
	t.Parallel()
	pubB64 := testRSAPubBase64(t)
	var mediaCalls, internalCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Users/AuthenticateByName":
			mediaCalls++
			w.WriteHeader(http.StatusUnauthorized)
		case "/ugreen/v1/verify/check":
			internalCalls++
			w.Header().Set("X-Rsa-Token", pubB64)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{}})
		case "/ugreen/v1/verify/login":
			internalCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"token": "internal-tok", "public_key": pubB64}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		BaseURL:  srv.URL,
		Username: "tester",
		Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate 9443 auto mode against local httptest server
	client.mode = ModeMediaService
	client.explicitMode = false

	if err := client.Login(t.Context()); err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if mediaCalls != 1 || internalCalls != 2 {
		t.Fatalf("calls media=%d internal=%d, want 1 and 2", mediaCalls, internalCalls)
	}
	if client.ConnectionMode() != ModeInternal {
		t.Fatalf("ConnectionMode() = %q, want %q", client.ConnectionMode(), ModeInternal)
	}
}

func TestLoginSurfacesTLSErrorWithoutFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		BaseURL:   srv.URL,
		Username:  "tester",
		Password:  "secret",
		VerifySSL: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client.mode = ModeMediaService
	client.explicitMode = false

	err = client.Login(t.Context())
	if err == nil {
		t.Fatal("expected TLS verification error")
	}
	if !strings.Contains(err.Error(), "校验 SSL 证书") {
		t.Fatalf("expected self-signed SSL hint in error, got: %v", err)
	}
	if client.ConnectionMode() != ModeMediaService {
		t.Fatalf("TLS error must not fall back to internal mode, got %q", client.ConnectionMode())
	}
}
