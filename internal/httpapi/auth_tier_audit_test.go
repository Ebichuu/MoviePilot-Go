package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

type authTierTestUserLookup struct {
	users map[int64]auth.User
}

func (l authTierTestUserLookup) UserByID(_ context.Context, id int64) (auth.User, error) {
	u, ok := l.users[id]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

type authTierTestConfigStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func (s *authTierTestConfigStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.data[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *authTierTestConfigStore) SetSetting(_ context.Context, key string, val any, _ bool) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.data == nil {
		s.data = make(map[string][]byte)
	}
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

// TestAuthTierAuditEnforcement verifies V2-aligned privilege boundaries across
// regular, manage, superuser, inactive, resource-token, and API-token identities.
func TestAuthTierAuditEnforcement(t *testing.T) {
	t.Parallel()

	const apiToken = "tier-audit-api-token"
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	manageUser := auth.User{ID: 2, Username: "manager", SuperUser: false, Permissions: map[string]any{"manage": true}}
	regularUser := auth.User{ID: 3, Username: "alice", SuperUser: false}
	inactiveUser := auth.User{ID: 4, Username: "disabled", SuperUser: false}

	authSvc := auth.NewService(nil, "tier-jwt-secret", "tier-resource-secret", time.Hour)
	adminJWT, _ := authSvc.AccessToken(adminUser)
	manageJWT, _ := authSvc.AccessToken(manageUser)
	regularJWT, _ := authSvc.AccessToken(regularUser)
	inactiveJWT, _ := authSvc.AccessToken(inactiveUser)
	regularRes, _ := authSvc.ResourceToken(regularUser, 30*time.Minute)

	cfgStore := &authTierTestConfigStore{}
	falseVal := false
	_ = cfgStore.SetSetting(context.Background(), "user-profile:v1:4", map[string]any{"is_active": &falseVal}, false)

	router := NewRouter(Dependencies{
		Auth: authSvc,
		Users: authTierTestUserLookup{users: map[int64]auth.User{
			1: adminUser,
			2: manageUser,
			3: regularUser,
			4: inactiveUser,
		}},
		UserConfigs: cfgStore,
		Config: config.Config{
			APIToken:          apiToken,
			BootstrapUsername: "admin",
			MaxRequestBody:    1 << 20,
			FrontendDir:       t.TempDir(),
		},
	})

	doReq := func(method, path, body, authHeader, cookieVal string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: resourceCookieName, Value: cookieVal})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("inactive user JWT rejected with 403", func(t *testing.T) {
		rec := doReq(http.MethodGet, "/api/v1/system/ping", "", "Bearer "+inactiveJWT, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("inactive user status=%d body=%s, want 403", rec.Code, rec.Body.String())
		}
	})

	t.Run("manage-tier transfer and history routes reject regular user and allow manage user", func(t *testing.T) {
		manageEndpoints := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/api/v1/transfer/manual", `{}`},
			{http.MethodPost, "/api/v1/transfer/manual/history", `{}`},
			{http.MethodPost, "/api/v1/transfer/manual/target-path", `{}`},
			{http.MethodPost, "/api/v1/transfer/episode-format/recommend", `{}`},
			{http.MethodDelete, "/api/v1/history/transfer", `{}`},
		}
		for _, ep := range manageEndpoints {
			regRec := doReq(ep.method, ep.path, ep.body, "Bearer "+regularJWT, "")
			if regRec.Code != http.StatusBadRequest {
				t.Errorf("%s %s regular user status=%d body=%s, want 400", ep.method, ep.path, regRec.Code, regRec.Body.String())
			}
			mgrRec := doReq(ep.method, ep.path, ep.body, "Bearer "+manageJWT, "")
			if mgrRec.Code == http.StatusUnauthorized || mgrRec.Code == http.StatusForbidden {
				t.Errorf("%s %s manage user rejected with status=%d body=%s", ep.method, ep.path, mgrRec.Code, mgrRec.Body.String())
			}
		}
	})

	t.Run("superuser-tier plugin, user update, and web message routes reject regular and manage users", func(t *testing.T) {
		superEndpoints := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/api/v1/plugin/", ""},
			{http.MethodGet, "/api/v1/plugin/installed", ""},
			{http.MethodPut, "/api/v1/user/", `{}`},
			{http.MethodPost, "/api/v1/message/web", `{}`},
			{http.MethodGet, "/api/v1/plugin/rating", ""},
			{http.MethodGet, "/api/v1/notification/wechatclawbot/status", ""},
		}
		for _, ep := range superEndpoints {
			for role, jwtTok := range map[string]string{"regular": regularJWT, "manage": manageJWT} {
				rec := doReq(ep.method, ep.path, ep.body, "Bearer "+jwtTok, "")
				if rec.Code != http.StatusBadRequest {
					t.Errorf("%s %s %s status=%d body=%s, want 400", ep.method, ep.path, role, rec.Code, rec.Body.String())
				}
			}
			adminRec := doReq(ep.method, ep.path, ep.body, "Bearer "+adminJWT, "")
			if adminRec.Code == http.StatusUnauthorized || adminRec.Code == http.StatusForbidden {
				t.Errorf("%s %s superuser rejected with status=%d body=%s", ep.method, ep.path, adminRec.Code, adminRec.Body.String())
			}
		}
	})

	t.Run("apitoken-only routes reject user JWT with 401 and accept API_TOKEN", func(t *testing.T) {
		apiTokenRoutes := []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/transfer/now"},
			{http.MethodGet, "/api/v1/webhook/"},
			{http.MethodPost, "/api/v1/webhook/"},
			{http.MethodGet, "/api/v1/message/"},
			{http.MethodPost, "/api/v1/message/"},
			{http.MethodGet, "/api/v1/system/runscheduler2"},
		}
		for _, ep := range apiTokenRoutes {
			regRec := doReq(ep.method, ep.path, `{}`, "Bearer "+regularJWT, "")
			if regRec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s regular JWT status=%d body=%s, want 401", ep.method, ep.path, regRec.Code, regRec.Body.String())
			}
			okRec := doReq(ep.method, ep.path+"?token="+apiToken, `{}`, "", "")
			if okRec.Code == http.StatusUnauthorized || okRec.Code == http.StatusForbidden {
				t.Errorf("%s %s valid API_TOKEN rejected with status=%d body=%s", ep.method, ep.path, okRec.Code, okRec.Body.String())
			}
		}
	})

	t.Run("seerr rejects regular JWT with 400 and accepts API_TOKEN", func(t *testing.T) {
		regRec := doReq(http.MethodPost, "/api/v1/subscribe/seerr", `{}`, "Bearer "+regularJWT, "")
		if regRec.Code != http.StatusBadRequest {
			t.Fatalf("seerr regular JWT status=%d body=%s, want 400", regRec.Code, regRec.Body.String())
		}
		okRec := doReq(http.MethodPost, "/api/v1/subscribe/seerr", `{}`, apiToken, "")
		if okRec.Code == http.StatusBadRequest || okRec.Code == http.StatusUnauthorized || okRec.Code == http.StatusForbidden {
			t.Fatalf("seerr valid API_TOKEN rejected status=%d body=%s", okRec.Code, okRec.Body.String())
		}
	})

	t.Run("plugin static files require resource token and plugin remotes require static/bearer token", func(t *testing.T) {
		anonFile := doReq(http.MethodGet, "/api/v1/plugin/file/demo/assets/index.js", "", "", "")
		if anonFile.Code != http.StatusForbidden {
			t.Fatalf("anonymous plugin static file status=%d, want 403", anonFile.Code)
		}
		authedFile := doReq(http.MethodGet, "/api/v1/plugin/file/demo/assets/index.js", "", "", regularRes)
		if authedFile.Code == http.StatusUnauthorized || authedFile.Code == http.StatusForbidden {
			t.Fatalf("resource-token plugin static file rejected with status=%d", authedFile.Code)
		}

		anonRemotes := doReq(http.MethodGet, "/api/v1/plugin/remotes", "", "", "")
		if anonRemotes.Code != http.StatusUnprocessableEntity {
			t.Fatalf("anonymous /plugin/remotes without token status=%d, want 422", anonRemotes.Code)
		}
		wrongRemotes := doReq(http.MethodGet, "/api/v1/plugin/remotes?token=wrong", "", "", "")
		if wrongRemotes.Code != http.StatusForbidden {
			t.Fatalf("/plugin/remotes?token=wrong status=%d, want 403", wrongRemotes.Code)
		}
		okRemotes := doReq(http.MethodGet, "/api/v1/plugin/remotes?token=moviepilot", "", "", "")
		if okRemotes.Code != http.StatusOK {
			t.Fatalf("/plugin/remotes?token=moviepilot status=%d, want 200", okRemotes.Code)
		}
	})
}
