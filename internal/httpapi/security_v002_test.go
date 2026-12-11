package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

type securityTestUserStore struct {
	users map[string]auth.User
}

func (s *securityTestUserStore) UserByName(_ context.Context, username string) (auth.User, error) {
	u, ok := s.users[strings.ToLower(strings.TrimSpace(username))]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

func (s *securityTestUserStore) UserByID(_ context.Context, id int64) (auth.User, error) {
	for _, u := range s.users {
		if u.ID == id {
			return u, nil
		}
	}
	return auth.User{}, os.ErrNotExist
}

type securityTestSiteStore struct {
	sites []database.Site
}

func (s *securityTestSiteStore) ListSites(context.Context) ([]database.Site, error) {
	return s.sites, nil
}

func (s *securityTestSiteStore) ListRuntimeSites(context.Context) ([]database.Site, error) {
	return s.sites, nil
}

func (s *securityTestSiteStore) SiteByID(_ context.Context, id int) (database.Site, error) {
	for _, site := range s.sites {
		if site.ID == id {
			return site, nil
		}
	}
	return database.Site{}, os.ErrNotExist
}

func (s *securityTestSiteStore) RuntimeSiteByID(ctx context.Context, id int) (database.Site, error) {
	return s.SiteByID(ctx, id)
}

func (s *securityTestSiteStore) UpsertSite(context.Context, database.Site) (int, error) {
	return 0, nil
}
func (s *securityTestSiteStore) UpdateSite(context.Context, database.Site) error { return nil }
func (s *securityTestSiteStore) DeleteSite(context.Context, int) (bool, error)   { return false, nil }

func TestSecurityV002AuthorizationAndRedaction(t *testing.T) {
	t.Parallel()

	const apiToken = "v002-api-token-secret"
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	manageUser := auth.User{ID: 2, Username: "manager", SuperUser: false, Permissions: map[string]any{"manage": true}}
	regularUser := auth.User{ID: 3, Username: "alice", SuperUser: false}

	authSvc := auth.NewService(nil, "sec-jwt-secret", "sec-res-secret", time.Hour)
	adminJWT, _ := authSvc.AccessToken(adminUser)
	manageJWT, _ := authSvc.AccessToken(manageUser)
	regularJWT, _ := authSvc.AccessToken(regularUser)

	localRoot := t.TempDir()
	allowedDir := filepath.Join(localRoot, "downloads")
	outsideDir := filepath.Join(localRoot, "secret")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfgStore := &authTierTestConfigStore{}
	_ = cfgStore.SetSetting(context.Background(), "Storages", []map[string]any{
		{"type": "local", "name": "本地存储", "config": map[string]any{}},
		{
			"type": "smb",
			"name": "NAS",
			"config": map[string]any{
				"host":     "192.168.1.2",
				"username": "smb-user",
				"password": "smb-password",
			},
		},
		{
			"type":   "u115",
			"config": map[string]any{"refresh_token": "u115-refresh", "access_token": "u115-access"},
		},
		{"name": "缺少类型", "config": map[string]any{"token": "untyped-token"}},
	}, false)
	_ = cfgStore.SetSetting(context.Background(), "Directories", []map[string]any{
		{
			"name":          "下载目录",
			"storage":       "local",
			"download_path": allowedDir,
		},
	}, false)

	siteStore := &securityTestSiteStore{
		sites: []database.Site{
			{
				ID:      1,
				Name:    "SecretPT",
				Domain:  "secret.example",
				URL:     "https://secret.example",
				Adapter: "nexusphp",
				Enabled: true,
				Config: map[string]any{
					"cookie": "uid=1; pass=topsecret",
					"apikey": "sk-secret-key",
					"token":  "tok-secret-val",
					"rss":    "https://secret.example/rss.php?passkey=999",
				},
			},
		},
	}

	router := NewRouter(Dependencies{
		Auth: authSvc,
		Users: authTierTestUserLookup{users: map[int64]auth.User{
			1: adminUser,
			2: manageUser,
			3: regularUser,
		}},
		UserConfigs: cfgStore,
		Sites:       siteStore,
		Storage:     storage.NewLocalProvider(map[string]string{"local": localRoot}),
		Config: config.Config{
			APIToken:          apiToken,
			BootstrapUsername: "admin",
			MaxRequestBody:    1 << 20,
			FrontendDir:       t.TempDir(),
			StorageLocalPath:  localRoot,
		},
	})

	doReq := func(method, path, body, authHeader string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("tightened manage endpoints reject regular user and allow manage user", func(t *testing.T) {
		allowedScrapeBody, _ := json.Marshal(map[string]string{
			"storage": "local",
			"path":    filepath.Join(allowedDir, "movie.mkv"),
		})
		cases := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/api/v1/media/scrape/local", string(allowedScrapeBody)},
			{http.MethodDelete, "/api/v1/history/download", `{"id":1}`},
			{http.MethodDelete, "/api/v1/transfer/queue", `{"storage":"local","path":"/downloads/movie.mkv"}`},
			{http.MethodDelete, "/api/v1/subscribe/share/101", ""},
			{http.MethodGet, "/api/v1/subscribe/follow", ""},
			{http.MethodPost, "/api/v1/subscribe/follow?share_uid=uid1", ""},
			{http.MethodDelete, "/api/v1/subscribe/follow?share_uid=uid1", ""},
		}
		for _, tc := range cases {
			regRec := doReq(tc.method, tc.path, tc.body, "Bearer "+regularJWT, nil)
			if regRec.Code != http.StatusBadRequest {
				t.Errorf("%s %s regular user status=%d body=%s, want 400", tc.method, tc.path, regRec.Code, regRec.Body.String())
			}
			mgrRec := doReq(tc.method, tc.path, tc.body, "Bearer "+manageJWT, nil)
			if mgrRec.Code == http.StatusUnauthorized || mgrRec.Code == http.StatusForbidden ||
				(mgrRec.Code == http.StatusBadRequest && strings.Contains(mgrRec.Body.String(), "用户权限不足")) {
				t.Errorf("%s %s manage user rejected unexpectedly status=%d body=%s", tc.method, tc.path, mgrRec.Code, mgrRec.Body.String())
			}
		}
	})

	t.Run("clear notification requires superuser", func(t *testing.T) {
		for role, tok := range map[string]string{"regular": regularJWT, "manage": manageJWT} {
			rec := doReq(http.MethodDelete, "/api/v1/message/notification?scope=all", "", "Bearer "+tok, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("DELETE /message/notification %s status=%d body=%s, want 400", role, rec.Code, rec.Body.String())
			}
		}
		adminRec := doReq(http.MethodDelete, "/api/v1/message/notification?scope=all", "", "Bearer "+adminJWT, nil)
		if adminRec.Code == http.StatusUnauthorized || adminRec.Code == http.StatusForbidden ||
			(adminRec.Code == http.StatusBadRequest && strings.Contains(adminRec.Body.String(), "用户权限不足")) {
			t.Errorf("DELETE /message/notification admin rejected status=%d body=%s", adminRec.Code, adminRec.Body.String())
		}
	})

	t.Run("public Storages strips config secrets for non-superusers and preserves full config for superuser", func(t *testing.T) {
		for role, tok := range map[string]string{"regular": regularJWT, "manage": manageJWT} {
			rec := doReq(http.MethodGet, "/api/v1/system/setting/public/Storages", "", "Bearer "+tok, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d body=%s", role, rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			for _, secret := range []string{"smb-user", "smb-password", "192.168.1.2", "u115-refresh", "u115-access", "untyped-token"} {
				if strings.Contains(body, secret) {
					t.Errorf("%s leaked secret %q in public Storages: %s", role, secret, body)
				}
			}
			var resp struct {
				Success bool `json:"success"`
				Data    struct {
					Value []map[string]any `json:"value"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(resp.Data.Value) != 3 {
				t.Fatalf("%s got %d storages, want 3: %+v", role, len(resp.Data.Value), resp.Data.Value)
			}
			if resp.Data.Value[2]["name"] != "u115" || resp.Data.Value[2]["type"] != "u115" {
				t.Fatalf("%s default name fallback failed: %+v", role, resp.Data.Value[2])
			}
		}
		adminRec := doReq(http.MethodGet, "/api/v1/system/setting/public/Storages", "", "Bearer "+adminJWT, nil)
		if adminRec.Code != http.StatusOK || !strings.Contains(adminRec.Body.String(), "smb-user") {
			t.Fatalf("admin should keep full Storages for V2 frontend config dialogs, got status=%d body=%s", adminRec.Code, adminRec.Body.String())
		}
	})

	t.Run("site/rss and site/domain omit auth secrets for non-superusers and keep them for superuser", func(t *testing.T) {
		for _, ep := range []string{"/api/v1/site/rss", "/api/v1/site/domain/secret.example"} {
			for role, tok := range map[string]string{"regular": regularJWT, "manage": manageJWT} {
				rec := doReq(http.MethodGet, ep, "", "Bearer "+tok, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s %s status=%d body=%s", role, ep, rec.Code, rec.Body.String())
				}
				body := rec.Body.String()
				for _, secret := range []string{"topsecret", "sk-secret-key", "tok-secret-val", "passkey=999"} {
					if strings.Contains(body, secret) {
						t.Errorf("%s %s leaked secret %q: %s", role, ep, secret, body)
					}
				}
				if !strings.Contains(body, `"SecretPT"`) {
					t.Errorf("%s %s missing site name: %s", role, ep, body)
				}
			}
			adminRec := doReq(http.MethodGet, ep, "", "Bearer "+adminJWT, nil)
			if adminRec.Code != http.StatusOK || !strings.Contains(adminRec.Body.String(), "topsecret") {
				t.Fatalf("admin %s missing full site fields: status=%d body=%s", ep, adminRec.Code, adminRec.Body.String())
			}
		}
	})

	t.Run("subscribe/list strictly enforces API_TOKEN", func(t *testing.T) {
		if rec := doReq(http.MethodGet, "/api/v1/subscribe/list", "", "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("missing token status=%d, want 401", rec.Code)
		}
		if rec := doReq(http.MethodGet, "/api/v1/subscribe/list?token=wrong", "", "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong token status=%d, want 401", rec.Code)
		}
		if rec := doReq(http.MethodGet, "/api/v1/subscribe/list", "", "Bearer "+regularJWT, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("user JWT status=%d, want 401", rec.Code)
		}
		if rec := doReq(http.MethodGet, "/api/v1/subscribe/list?token="+apiToken, "", "", nil); rec.Code == http.StatusUnauthorized {
			t.Fatalf("valid query token rejected with 401: %s", rec.Body.String())
		}
		if rec := doReq(http.MethodGet, "/api/v1/subscribe/list", "", "", map[string]string{"X-API-KEY": apiToken}); rec.Code == http.StatusUnauthorized {
			t.Fatalf("valid X-API-KEY rejected with 401: %s", rec.Body.String())
		}
	})

	t.Run("storage manage boundary restricts non-superuser to configured directories and blocks unsafe child names", func(t *testing.T) {
		// Non-superuser manage user can list configured downloads dir
		okBody, _ := json.Marshal(map[string]string{"storage": "local", "path": allowedDir})
		if rec := doReq(http.MethodPost, "/api/v1/storage/list", string(okBody), "Bearer "+manageJWT, nil); rec.Code != http.StatusOK {
			t.Fatalf("manage user allowed dir status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		// Non-superuser manage user cannot list outside configured dir
		badBody, _ := json.Marshal(map[string]string{"storage": "local", "path": outsideDir})
		if rec := doReq(http.MethodPost, "/api/v1/storage/list", string(badBody), "Bearer "+manageJWT, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("manage user outside dir status=%d body=%s, want 403", rec.Code, rec.Body.String())
		}
		// Superuser retains full file manager access
		if rec := doReq(http.MethodPost, "/api/v1/storage/list", string(badBody), "Bearer "+adminJWT, nil); rec.Code != http.StatusOK {
			t.Fatalf("superuser outside dir status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		// Path separator in mkdir/rename rejected even for superuser
		mkdirRec := doReq(http.MethodPost, "/api/v1/storage/mkdir?name="+url.QueryEscape("../escape"), string(okBody), "Bearer "+adminJWT, nil)
		if mkdirRec.Code != http.StatusOK || !strings.Contains(mkdirRec.Body.String(), `"success":false`) {
			t.Fatalf("unsafe mkdir name should fail cleanly, got status=%d body=%s", mkdirRec.Code, mkdirRec.Body.String())
		}
		renameRec := doReq(http.MethodPost, "/api/v1/storage/rename?new_name="+url.QueryEscape("a/b"), string(okBody), "Bearer "+adminJWT, nil)
		if renameRec.Code != http.StatusOK || !strings.Contains(renameRec.Body.String(), `"success":false`) {
			t.Fatalf("unsafe rename name should fail cleanly, got status=%d body=%s", renameRec.Code, renameRec.Body.String())
		}
	})

	t.Run("no wildcard CORS with credentials (V3 0cfb292ce)", func(t *testing.T) {
		rec := doReq(http.MethodGet, "/api/v1/system/ping", "", "Bearer "+regularJWT, map[string]string{
			"Origin": "https://evil.example",
		})
		if rec.Header().Get("Access-Control-Allow-Origin") == "*" &&
			strings.EqualFold(rec.Header().Get("Access-Control-Allow-Credentials"), "true") {
			t.Fatalf("dangerous wildcard+credentials CORS headers detected: %v", rec.Header())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected Access-Control-Allow-Origin header: %q", rec.Header().Get("Access-Control-Allow-Origin"))
		}
	})
}

func TestLoginThrottleBruteForceProtection(t *testing.T) {
	t.Parallel()

	hash, err := auth.HashPassword("CorrectPass123!")
	if err != nil {
		t.Fatal(err)
	}
	alice := auth.User{ID: 10, Username: "alice", Password: hash, SuperUser: false}
	userStore := &securityTestUserStore{users: map[string]auth.User{"alice": alice}}
	authSvc := auth.NewService(userStore, "throttle-jwt-secret", "throttle-res-secret", time.Hour)

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	throttle := NewLoginThrottle()
	throttle.now = func() time.Time { return now }

	cfgStore := &authTierTestConfigStore{}
	router := NewRouter(Dependencies{
		Auth:          authSvc,
		Users:         userStore,
		UserConfigs:   cfgStore,
		LoginThrottle: throttle,
		Config: config.Config{
			MaxRequestBody: 1 << 20,
			FrontendDir:    t.TempDir(),
		},
	})

	postLogin := func(remoteAddr, xff, username, password string) *httptest.ResponseRecorder {
		form := url.Values{"username": {username}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 5 consecutive failures lock out the account for 30s; spoofing X-Forwarded-For must NOT bypass it.
	for i := 1; i <= 5; i++ {
		rec := postLogin("203.0.113.5:50000", "198.51.100."+strconv.Itoa(i), "Alice", "wrong")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d, want 401", i, rec.Code)
		}
	}
	locked := postLogin("203.0.113.5:50001", "198.51.100.99", "alice", "CorrectPass123!")
	if locked.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt status=%d body=%s, want 429", locked.Code, locked.Body.String())
	}
	if locked.Header().Get("Retry-After") != "30" {
		t.Fatalf("Retry-After=%q, want 30", locked.Header().Get("Retry-After"))
	}

	// Different direct client IP is not locked out.
	otherIP := postLogin("203.0.113.99:50000", "", "alice", "CorrectPass123!")
	if otherIP.Code != http.StatusOK {
		t.Fatalf("other IP status=%d body=%s, want 200", otherIP.Code, otherIP.Body.String())
	}

	// After 30s, a 6th failure doubles the lockout to 60s.
	now = now.Add(31 * time.Second)
	fail6 := postLogin("203.0.113.5:50002", "", "alice", "still-wrong")
	if fail6.Code != http.StatusUnauthorized {
		t.Fatalf("post-cooldown fail status=%d, want 401", fail6.Code)
	}
	locked2 := postLogin("203.0.113.5:50003", "", "alice", "CorrectPass123!")
	if locked2.Code != http.StatusTooManyRequests || locked2.Header().Get("Retry-After") != "60" {
		t.Fatalf("doubled lockout status=%d retry-after=%q, want 429 & 60", locked2.Code, locked2.Header().Get("Retry-After"))
	}

	// After 60s, valid login succeeds and resets the failure counter.
	now = now.Add(61 * time.Second)
	okLogin := postLogin("203.0.113.5:50004", "", "alice", "CorrectPass123!")
	if okLogin.Code != http.StatusOK {
		t.Fatalf("valid login after cooldown status=%d body=%s, want 200", okLogin.Code, okLogin.Body.String())
	}
	if got := throttle.RetryAfter(BuildLoginThrottleKey("203.0.113.5", "alice")); got != 0 {
		t.Fatalf("retry_after after success = %d, want 0", got)
	}

	// MFA challenge after valid password must NOT increment failure counter.
	_ = cfgStore.SetSetting(context.Background(), mfaSettingKey("alice"), mfaRecord{
		Secret:  "JBSWY3DPEHPK3PXP",
		Enabled: true,
	}, true)
	for i := 0; i < 6; i++ {
		mfaReq := postLogin("203.0.113.5:50005", "", "alice", "CorrectPass123!")
		if mfaReq.Code != http.StatusUnauthorized || mfaReq.Header().Get("X-MFA-Required") != "true" {
			t.Fatalf("MFA challenge %d status=%d header=%q", i, mfaReq.Code, mfaReq.Header().Get("X-MFA-Required"))
		}
	}
}
