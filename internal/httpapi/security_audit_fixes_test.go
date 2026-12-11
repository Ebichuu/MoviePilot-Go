package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

func TestSecurityReviewAuditFixes(t *testing.T) {
	localRoot := t.TempDir()
	allowedDir := filepath.Join(localRoot, "downloads")
	outsideDir := filepath.Join(localRoot, "secret-cfg")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "config.yaml")
	if err := os.WriteFile(outsideFile, []byte("secret: true"), 0o600); err != nil {
		t.Fatal(err)
	}

	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	manageUser := auth.User{ID: 2, Username: "manager", SuperUser: false, Permissions: map[string]any{"manage": true}}
	userStore := &securityTestUserStore{users: map[string]auth.User{
		"admin":   adminUser,
		"manager": manageUser,
	}}
	authSvc := auth.NewService(userStore, "audit-jwt-secret", "audit-res-secret", time.Hour)
	adminJWT, err := authSvc.AccessToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	manageJWT, err := authSvc.AccessToken(manageUser)
	if err != nil {
		t.Fatal(err)
	}

	cfgStore := &authTierTestConfigStore{}
	_ = cfgStore.SetSetting(t.Context(), "Directories", []map[string]any{
		{"storage": "local", "download_path": allowedDir, "library_storage": "local", "library_path": allowedDir},
	}, true)

	siteStore := &securityTestSiteStore{
		sites: []database.Site{
			{
				ID: 1, Name: "SecretPT", URL: "https://secret.pt.example/", Domain: "secret.pt.example",
				Adapter: "nexusphp", Enabled: true,
				Config: map[string]any{
					"cookie": "c_secure_uid=1; c_secure_pass=topsecret",
					"apikey": "apikey-super-secret",
					"token":  "token-super-secret",
					"rss":    "https://secret.pt.example/torrentrss.php?passkey=pksecret",
				},
			},
		},
	}

	router := NewRouter(Dependencies{
		Auth:        authSvc,
		Users:       userStore,
		UserConfigs: cfgStore,
		Sites:       siteStore,
		Storage:     storage.NewLocalProvider(map[string]string{"local": localRoot}),
		Config: config.Config{
			BootstrapUsername: "admin",
			MaxRequestBody:    1 << 20,
			FrontendDir:       t.TempDir(),
			StorageLocalPath:  localRoot,
		},
	})

	doReq := func(method, target, body, jwt string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+jwt)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("GET /site and /site/{id} redact credentials for non-superuser manage user", func(t *testing.T) {
		for _, ep := range []string{"/api/v1/site", "/api/v1/site/1"} {
			mgrRec := doReq(http.MethodGet, ep, "", manageJWT)
			if mgrRec.Code != http.StatusOK {
				t.Fatalf("manage %s status=%d body=%s", ep, mgrRec.Code, mgrRec.Body.String())
			}
			for _, secret := range []string{"topsecret", "apikey-super-secret", "token-super-secret", "pksecret"} {
				if strings.Contains(mgrRec.Body.String(), secret) {
					t.Fatalf("manage %s leaked %q: %s", ep, secret, mgrRec.Body.String())
				}
			}
			adminRec := doReq(http.MethodGet, ep, "", adminJWT)
			if adminRec.Code != http.StatusOK || !strings.Contains(adminRec.Body.String(), "apikey-super-secret") {
				t.Fatalf("admin %s should keep secrets, status=%d body=%s", ep, adminRec.Code, adminRec.Body.String())
			}
		}
	})

	t.Run("manage user cannot escape configured directories via transfer/manual or media/scrape", func(t *testing.T) {
		legacyBody, _ := json.Marshal(map[string]any{
			"storage":        "local",
			"target_storage": "local",
			"source_path":    outsideFile,
			"target_path":    filepath.Join(allowedDir, "exfil.yaml"),
			"transfer_type":  "copy",
		})
		rec1 := doReq(http.MethodPost, "/api/v1/transfer/manual", string(legacyBody), manageJWT)
		if rec1.Code != http.StatusForbidden {
			t.Fatalf("legacy manualTransfer outside dir status=%d body=%s, want 403", rec1.Code, rec1.Body.String())
		}

		v2Body, _ := json.Marshal(map[string]any{
			"fileitem":       map[string]any{"storage": "local", "path": outsideFile, "type": "file"},
			"target_storage": "local",
			"target_path":    allowedDir,
		})
		rec2 := doReq(http.MethodPost, "/api/v1/transfer/manual", string(v2Body), manageJWT)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("v2 manualTransfer outside dir status=%d body=%s, want 403", rec2.Code, rec2.Body.String())
		}

		scrapeBody, _ := json.Marshal(map[string]any{"storage": "local", "path": outsideFile})
		rec3 := doReq(http.MethodPost, "/api/v1/media/scrape/local", string(scrapeBody), manageJWT)
		if rec3.Code != http.StatusForbidden {
			t.Fatalf("scrapeMedia outside dir status=%d body=%s, want 403", rec3.Code, rec3.Body.String())
		}
	})
}

func TestLoginThrottleExpiresStaleFailuresAndIsolatesBehindProxy(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	throttle := NewLoginThrottle()
	throttle.now = func() time.Time { return now }

	key := BuildLoginThrottleKey("198.51.100.7", "admin")
	for i := 0; i < 4; i++ {
		if sec := throttle.RecordFailure(key); sec != 0 {
			t.Fatalf("failure %d locked early: %d", i+1, sec)
		}
	}
	// Advance past 1-hour TTL: old 4 failures must expire instead of causing instant lockout on the next typo.
	now = now.Add(2 * time.Hour)
	if sec := throttle.RecordFailure(key); sec != 0 {
		t.Fatalf("single failure after TTL expiry should not lock, got %ds", sec)
	}

	// Behind loopback/private reverse proxy, X-Forwarded-For isolates distinct public client IPs.
	reqAttacker := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
	reqAttacker.RemoteAddr = "127.0.0.1:54321"
	reqAttacker.Header.Set("X-Forwarded-For", "198.51.100.99")
	reqAdmin := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
	reqAdmin.RemoteAddr = "127.0.0.1:54322"
	reqAdmin.Header.Set("X-Forwarded-For", "203.0.113.10")

	if got := directClientHost(reqAttacker); got != "198.51.100.99" {
		t.Fatalf("attacker behind proxy = %q, want 198.51.100.99", got)
	}
	if got := directClientHost(reqAdmin); got != "203.0.113.10" {
		t.Fatalf("admin behind proxy = %q, want 203.0.113.10", got)
	}

	// Direct public client spoofing X-Forwarded-For must STILL be ignored.
	reqSpoof := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
	reqSpoof.RemoteAddr = "203.0.113.5:50000"
	reqSpoof.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := directClientHost(reqSpoof); got != "203.0.113.5" {
		t.Fatalf("direct public spoof = %q, want 203.0.113.5", got)
	}
}
