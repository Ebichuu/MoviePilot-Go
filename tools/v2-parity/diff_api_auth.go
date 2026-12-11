package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
)

// authDiffEndpoint mirrors one V2 endpoint record emitted by tools/v2-parity/probe_api_auth.py.
type authDiffEndpoint struct {
	Method          string   `json:"method"`
	Path            string   `json:"path"`
	NormalizedPath  string   `json:"normalized_path"`
	Module          string   `json:"module"`
	Handler         string   `json:"handler"`
	SourceFile      string   `json:"source_file"`
	Line            int      `json:"line"`
	RawDependencies []string `json:"raw_dependencies"`
	AuthTier        string   `json:"auth_tier"`
	InlineAuthNotes []string `json:"inline_auth_notes"`
	Excluded        bool     `json:"excluded"`
	ExcludeReason   string   `json:"exclude_reason"`
}

// authDiffSummary mirrors the summary object emitted by probe_api_auth.py.
type authDiffSummary struct {
	Total             int            `json:"total"`
	InScope           int            `json:"in_scope"`
	Excluded          int            `json:"excluded"`
	ExcludedByReason  map[string]int `json:"excluded_by_reason"`
	ByAuthTier        map[string]int `json:"by_auth_tier"`
	InScopeByAuthTier map[string]int `json:"in_scope_by_auth_tier"`
}

// authDiffProbeOutput is the top-level JSON schema produced by tools/v2-parity/probe_api_auth.py.
type authDiffProbeOutput struct {
	OK            bool               `json:"ok"`
	Error         string             `json:"error,omitempty"`
	Traceback     string             `json:"traceback,omitempty"`
	V2Version     string             `json:"v2_version,omitempty"`
	PythonVersion string             `json:"python_version,omitempty"`
	Summary       authDiffSummary    `json:"summary"`
	Endpoints     []authDiffEndpoint `json:"endpoints"`
}

type authDiffIdentity string

const (
	authDiffIDAnonymous         authDiffIdentity = "anonymous"
	authDiffIDInvalidToken      authDiffIdentity = "invalid_token"
	authDiffIDStaticToken       authDiffIdentity = "static_moviepilot_token"
	authDiffIDCookieCloudSecret authDiffIdentity = "cookiecloud_secret"
	authDiffIDSeerrHeader       authDiffIdentity = "seerr_api_token_header"
	authDiffIDAPIKey            authDiffIdentity = "api_key_header"
	authDiffIDAPITokenQuery     authDiffIdentity = "api_token_query"
	authDiffIDResourceRegular   authDiffIdentity = "resource_regular"
	authDiffIDResourceSuperuser authDiffIdentity = "resource_superuser"
	authDiffIDDeletedUser       authDiffIdentity = "deleted_user"
	authDiffIDInactiveUser      authDiffIdentity = "inactive_user"
	authDiffIDRegularUser       authDiffIdentity = "regular_user"
	authDiffIDManageUser        authDiffIdentity = "manage_user"
	authDiffIDSuperuser         authDiffIdentity = "superuser"
)

// authDiffUserStore implements both auth.UserStore and httpapi.UserLookup in memory.
type authDiffUserStore struct {
	byID   map[int64]auth.User
	byName map[string]auth.User
}

func newAuthDiffUserStore(users ...auth.User) authDiffUserStore {
	s := authDiffUserStore{
		byID:   make(map[int64]auth.User, len(users)),
		byName: make(map[string]auth.User, len(users)),
	}
	for _, u := range users {
		s.byID[u.ID] = u
		s.byName[strings.ToLower(u.Username)] = u
	}
	return s
}

func (s authDiffUserStore) UserByID(_ context.Context, id int64) (auth.User, error) {
	u, ok := s.byID[id]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

func (s authDiffUserStore) UserByName(_ context.Context, username string) (auth.User, error) {
	u, ok := s.byName[strings.ToLower(strings.TrimSpace(username))]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

type authDiffUserConfigStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func newAuthDiffUserConfigStore() *authDiffUserConfigStore {
	return &authDiffUserConfigStore{data: make(map[string][]byte)}
}

func (s *authDiffUserConfigStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.data[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if dest == nil {
		return true, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *authDiffUserConfigStore) SetSetting(_ context.Context, key string, val any, _ bool) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

// authDiffPanicCapture records recoverer panic details so we can distinguish expected
// nil-*database.Store dereferences inside post-auth handlers from real unexpected panics.
type authDiffPanicCapture struct {
	mu        sync.Mutex
	lastError string
}

func (c *authDiffPanicCapture) reset() {
	c.mu.Lock()
	c.lastError = ""
	c.mu.Unlock()
}

func (c *authDiffPanicCapture) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastError
}

func (c *authDiffPanicCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *authDiffPanicCapture) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			c.mu.Lock()
			c.lastError = a.Value.String()
			c.mu.Unlock()
		}
		return true
	})
	return nil
}

func (c *authDiffPanicCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *authDiffPanicCapture) WithGroup(string) slog.Handler      { return c }

type authDiffHarness struct {
	router          http.Handler
	chiRoutes       chi.Routes
	panicCapture    *authDiffPanicCapture
	apiToken        string
	ccAuthHeader    string
	deletedJWT      string
	inactiveJWT     string
	regularJWT      string
	manageJWT       string
	superuserJWT    string
	regularResToken string
	superResToken   string
	cleanup         func()
}

func newAuthDiffHarness() (*authDiffHarness, error) {
	const (
		apiToken       = "auth-diff-api-token-2026"
		ccAuthHeader   = "auth-diff-cc-secret-2026"
		jwtSecret      = "auth-diff-jwt-secret-key"
		resourceSecret = "auth-diff-resource-secret-key"
	)

	cookieDir, err := os.MkdirTemp("", "mp-auth-diff-cc-*")
	if err != nil {
		return nil, fmt.Errorf("create temp cookie dir: %w", err)
	}

	adminUser := auth.User{
		ID:        1,
		Username:  "admin",
		SuperUser: true,
	}
	manageUser := auth.User{
		ID:          2,
		Username:    "manager",
		SuperUser:   false,
		Permissions: map[string]any{"manage": true},
	}
	regularUser := auth.User{
		ID:          3,
		Username:    "alice",
		SuperUser:   false,
		Permissions: map[string]any{},
	}
	inactiveUser := auth.User{
		ID:          4,
		Username:    "disabled",
		SuperUser:   false,
		Permissions: map[string]any{},
	}
	deletedUser := auth.User{
		ID:          99,
		Username:    "deleted",
		SuperUser:   false,
		Permissions: map[string]any{},
	}

	userStore := newAuthDiffUserStore(adminUser, manageUser, regularUser, inactiveUser)
	authSvc := auth.NewService(userStore, jwtSecret, resourceSecret, time.Hour)

	deletedJWT, err := authSvc.AccessToken(deletedUser)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue deleted JWT: %w", err)
	}
	inactiveJWT, err := authSvc.AccessToken(inactiveUser)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue inactive JWT: %w", err)
	}
	regularJWT, err := authSvc.AccessToken(regularUser)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue regular JWT: %w", err)
	}
	manageJWT, err := authSvc.AccessToken(manageUser)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue manage JWT: %w", err)
	}
	superuserJWT, err := authSvc.AccessToken(adminUser)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue superuser JWT: %w", err)
	}
	regularResToken, err := authSvc.ResourceToken(regularUser, 30*time.Minute)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue regular resource token: %w", err)
	}
	superResToken, err := authSvc.ResourceToken(adminUser, 30*time.Minute)
	if err != nil {
		_ = os.RemoveAll(cookieDir)
		return nil, fmt.Errorf("issue superuser resource token: %w", err)
	}

	userConfigs := newAuthDiffUserConfigStore()
	falseVal := false
	_ = userConfigs.SetSetting(context.Background(), "user-profile:v1:4", map[string]any{
		"is_active": &falseVal,
	}, false)

	envSettings := newAPIDiffEnvSettings(map[string]any{
		"API_TOKEN":                apiToken,
		"SUPERUSER":                "admin",
		"COOKIECLOUD_ENABLE_LOCAL": true,
		"COOKIECLOUD_AUTH_HEADER":  ccAuthHeader,
	})

	panicCapture := &authDiffPanicCapture{}

	router := httpapi.NewRouter(httpapi.Dependencies{
		Auth:                authSvc,
		Users:               userStore,
		UserConfigs:         userConfigs,
		EnvironmentSettings: envSettings,
		Logger:              slog.New(panicCapture),
		Config: config.Config{
			APIToken:               apiToken,
			BootstrapUsername:      "admin",
			ConfigDir:              cookieDir,
			CookieCloudEnableLocal: true,
			CookieCloudCookiePath:  cookieDir,
			MaxRequestBody:         4 << 20,
			Location:               time.UTC,
		},
	})

	chiRoutes, _ := router.(chi.Routes)

	return &authDiffHarness{
		router:          router,
		chiRoutes:       chiRoutes,
		panicCapture:    panicCapture,
		apiToken:        apiToken,
		ccAuthHeader:    ccAuthHeader,
		deletedJWT:      deletedJWT,
		inactiveJWT:     inactiveJWT,
		regularJWT:      regularJWT,
		manageJWT:       manageJWT,
		superuserJWT:    superuserJWT,
		regularResToken: regularResToken,
		superResToken:   superResToken,
		cleanup: func() {
			_ = os.RemoveAll(cookieDir)
		},
	}, nil
}

// authDiffProbeOutcome captures the result of probing one endpoint with one identity.
type authDiffProbeOutcome struct {
	StatusCode      int
	Body            string
	RouteMissing    bool
	AuthRejected    bool
	NilStoreInBody  bool
	UnexpectedPanic string
}

var authDiffParamRe = regexp.MustCompile(`\{([^}]+)\}`)

func authDiffIdentitySelf(id authDiffIdentity) (username string, userID string) {
	switch id {
	case authDiffIDSuperuser, authDiffIDResourceSuperuser, authDiffIDAPIKey, authDiffIDAPITokenQuery:
		return "admin", "1"
	case authDiffIDManageUser:
		return "manager", "2"
	case authDiffIDDeletedUser:
		return "deleted", "99"
	case authDiffIDInactiveUser:
		return "disabled", "4"
	default:
		return "alice", "3"
	}
}

// authDiffMaterializePath replaces FastAPI path parameters with safe non-destructive probe values.
// For self-scoped endpoints, username/user_id match the caller's own identity unless overridden.
func authDiffMaterializePath(rawPath string, id authDiffIdentity, targetUsername, targetUserID string) string {
	selfName, selfID := authDiffIdentitySelf(id)
	if targetUsername != "" {
		selfName = targetUsername
	}
	if targetUserID != "" {
		selfID = targetUserID
	}
	return authDiffParamRe.ReplaceAllStringFunc(rawPath, func(tok string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(tok, "{"), "}")
		name := strings.ToLower(strings.SplitN(inner, ":", 2)[0])
		switch name {
		case "username", "user_name":
			return selfName
		case "user_id":
			return selfID
		case "uuid":
			return "TestUuid12345"
		case "proxy":
			return "0"
		case "process_type":
			return "transfer"
		case "mediaid":
			return "tmdb:1"
		case "type_name":
			return "movie"
		case "mtype":
			return "movie"
		case "storage":
			return "local"
		case "name":
			return "local"
		case "key":
			return "TEST_KEY"
		case "domain":
			return "example.com"
		case "site_url":
			return "example.com"
		case "filepath":
			return "assets/index.js"
		case "cache_key":
			return "test-cache-key"
		case "itemid":
			return "item-1"
		case "hashstring", "torrent_hash":
			return "deadbeef1234"
		case "plugin_id":
			return "NonExistentPlugin"
		case "folder_name":
			return "test-folder"
		case "job_id":
			return "nonexistent-job"
		case "moduleid":
			return "nonexistent-module"
		case "provider_id":
			return "nonexistent-provider"
		case "episode_group":
			return "group-1"
		default:
			if strings.Contains(name, "id") || name == "season" || name == "mid" || name == "tid" {
				return "999999"
			}
			return "probe"
		}
	})
}

// authDiffShouldCancelEarly returns true for SSE / long-poll / external-HTTP endpoints
// whose handlers run AFTER auth middleware and should not block or dial the internet.
func authDiffShouldCancelEarly(normPath string) bool {
	switch normPath {
	case "/api/v1/system/message",
		"/api/v1/system/progress/{param}",
		"/api/v1/search/media/{param}/stream",
		"/api/v1/search/title/stream",
		"/api/v1/search/subtitle/title/stream",
		"/api/v1/search/subtitle/media/{param}/stream",
		"/api/v1/system/versions",
		"/api/v1/login/wallpaper",
		"/api/v1/login/wallpapers",
		"/api/v1/subscribe/popular",
		"/api/v1/subscribe/shares",
		"/api/v1/subscribe/share/statistics",
		"/api/v1/workflow/shares":
		return true
	}
	for _, prefix := range []string{
		"/api/v1/anilist/",
		"/api/v1/bangumi/",
		"/api/v1/douban/",
		"/api/v1/tmdb/",
		"/api/v1/discover/",
		"/api/v1/recommend/",
	} {
		if strings.HasPrefix(normPath, prefix) && !strings.HasPrefix(normPath, "/api/v1/tmdb/cache") {
			return true
		}
	}
	return false
}

func (h *authDiffHarness) routeRegistered(method, materializedPath string) bool {
	if h.chiRoutes == nil {
		return true
	}
	rctx := chi.NewRouteContext()
	if h.chiRoutes.Match(rctx, method, materializedPath) {
		return true
	}
	trimmed := strings.TrimRight(materializedPath, "/")
	if trimmed != "" && trimmed != materializedPath {
		rctx2 := chi.NewRouteContext()
		if h.chiRoutes.Match(rctx2, method, trimmed) {
			return true
		}
	}
	return false
}

func (h *authDiffHarness) probe(ep authDiffEndpoint, id authDiffIdentity) authDiffProbeOutcome {
	return h.probeWithTarget(ep, id, "", "")
}

func (h *authDiffHarness) probeWithTarget(ep authDiffEndpoint, id authDiffIdentity, targetUsername, targetUserID string) authDiffProbeOutcome {
	reqPath := authDiffMaterializePath(ep.Path, id, targetUsername, targetUserID)

	// Add safe query params so passing auth returns fast without outbound HTTP or SSE blocking.
	switch ep.NormalizedPath {
	case "/api/v1/system/logging":
		reqPath += "?length=1"
	case "/api/v1/system/nettest":
		reqPath += "?url="
	case "/api/v1/system/img/{param}":
		reqPath += "?imgurl="
	case "/api/v1/system/cache/image":
		reqPath += "?url="
	}

	var body []byte
	if ep.Method == http.MethodPost || ep.Method == http.MethodPut || ep.Method == http.MethodPatch {
		body = []byte(`{}`)
	}

	appendQuery := func(p, kv string) string {
		if strings.Contains(p, "?") {
			return p + "&" + kv
		}
		return p + "?" + kv
	}
	switch id {
	case authDiffIDStaticToken:
		reqPath = appendQuery(reqPath, "token=moviepilot")
	case authDiffIDAPITokenQuery:
		reqPath = appendQuery(reqPath, "token="+h.apiToken)
	case authDiffIDInvalidToken:
		if ep.AuthTier == "public_static_token" {
			reqPath = appendQuery(reqPath, "token=wrong-static-token")
		}
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if authDiffShouldCancelEarly(ep.NormalizedPath) {
		ctx, cancel = context.WithCancel(context.Background())
		cancel()
	} else {
		ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
	}

	req := httptest.NewRequest(ep.Method, reqPath, bytes.NewReader(body)).WithContext(ctx)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	switch id {
	case authDiffIDAnonymous:
		// No credentials.
	case authDiffIDInvalidToken:
		switch ep.AuthTier {
		case "public_static_token":
			// Invalid query token already appended above.
		case "cookiecloud_update_auth":
			req.Header.Set("X-CookieCloud-Auth", "wrong-cc-secret")
		case "seerr_apitoken":
			req.Header.Set("Authorization", "wrong-seerr-token")
		case "verify_apikey":
			req.Header.Set("X-Api-Key", "wrong-api-key")
		case "verify_apitoken":
			req.URL.RawQuery = strings.TrimPrefix(req.URL.RawQuery+"&token=wrong-api-token", "&")
		case "verify_resource_token", "verify_resource_superuser", "verify_plugin_static_file":
			req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: "invalid.resource.jwt"})
		default:
			req.Header.Set("Authorization", "Bearer invalid.jwt.token")
		}
	case authDiffIDStaticToken:
		// ?token=moviepilot already appended.
	case authDiffIDCookieCloudSecret:
		req.Header.Set("X-CookieCloud-Auth", h.ccAuthHeader)
	case authDiffIDSeerrHeader:
		req.Header.Set("Authorization", h.apiToken)
	case authDiffIDAPIKey:
		req.Header.Set("X-API-KEY", h.apiToken)
	case authDiffIDAPITokenQuery:
		// ?token=<apiToken> already appended.
	case authDiffIDResourceRegular:
		req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: h.regularResToken})
	case authDiffIDResourceSuperuser:
		req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: h.superResToken})
	case authDiffIDDeletedUser:
		req.Header.Set("Authorization", "Bearer "+h.deletedJWT)
	case authDiffIDInactiveUser:
		req.Header.Set("Authorization", "Bearer "+h.inactiveJWT)
	case authDiffIDRegularUser:
		req.Header.Set("Authorization", "Bearer "+h.regularJWT)
	case authDiffIDManageUser:
		req.Header.Set("Authorization", "Bearer "+h.manageJWT)
	case authDiffIDSuperuser:
		req.Header.Set("Authorization", "Bearer "+h.superuserJWT)
	}

	h.panicCapture.reset()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	respBody := rec.Body.String()
	routeMissing := authDiffIsRouteMissing(rec.Code, respBody)
	authRejected := authDiffIsAuthRejected(ep.NormalizedPath, rec.Code, respBody)

	var nilStoreInBody bool
	var unexpectedPanic string
	if rec.Code == http.StatusInternalServerError && strings.Contains(respBody, "服务器内部错误") {
		panicErr := h.panicCapture.last()
		if strings.Contains(panicErr, "nil pointer dereference") {
			// In this DB-less auth harness (Store == nil), a nil-pointer dereference
			// inside recoverer indicates the request passed all auth middlewares and
			// reached the handler's DB store call.
			nilStoreInBody = true
		} else {
			unexpectedPanic = panicErr
			if unexpectedPanic == "" {
				unexpectedPanic = "unknown 500 panic"
			}
		}
	}

	return authDiffProbeOutcome{
		StatusCode:      rec.Code,
		Body:            respBody,
		RouteMissing:    routeMissing,
		AuthRejected:    authRejected,
		NilStoreInBody:  nilStoreInBody,
		UnexpectedPanic: unexpectedPanic,
	}
}

func authDiffIsRouteMissing(status int, body string) bool {
	if status == http.StatusMethodNotAllowed {
		return true
	}
	if status == http.StatusNotFound {
		trimmed := strings.TrimSpace(body)
		if strings.Contains(trimmed, `"接口不存在"`) || trimmed == "404 page not found" {
			return true
		}
	}
	return false
}

func authDiffIsAuthRejected(normPath string, status int, body string) bool {
	// Public login / ticket exchange / WebAuthn finish endpoints return 401 when verifying
	// empty credentials/tickets inside the handler itself (NOT an auth-gate rejection).
	if status == http.StatusUnauthorized {
		if normPath == "/api/v1/login/access-token" && strings.Contains(body, "用户名或密码错误") {
			return false
		}
		if normPath == "/api/v1/auth/exchange" && strings.Contains(body, "认证票据无效或已过期") {
			return false
		}
		if normPath == "/api/v1/mfa/passkey/authenticate/finish" && strings.Contains(body, "认证失败") {
			return false
		}
		return true
	}
	if status == http.StatusForbidden {
		return true
	}
	if status == http.StatusUnprocessableEntity {
		if normPath == "/api/v1/system/global" || normPath == "/api/v1/plugin/remotes" {
			return true
		}
	}
	if status == http.StatusBadRequest {
		lower := strings.ToLower(body)
		for _, marker := range []string{
			"用户权限不足",
			"授权失败",
			"not authenticated",
			"api_token",
			"apikey",
			"token校验不通过",
			"token 校验不通过",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

type authDiffExpectation struct {
	Identity             authDiffIdentity
	ExpectReject         bool
	ExpectedStatus       int    // Exact V2 HTTP status code required when ExpectReject is true.
	ExpectedBodyContains string // Optional exact error message substring required when ExpectReject is true.
}

// authDiffExpectationsForTier defines the exact identity matrix and exact V2 HTTP status codes
// required for each auth tier (verified directly against V2 app/core/security.py, app/db/user_oper.py,
// app/api/endpoints/{system,plugin,subscribe}.py, and app/api/servcookie.py).
func authDiffExpectationsForTier(tier string) ([]authDiffExpectation, error) {
	switch tier {
	case "public":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: false},
		}, nil

	case "public_static_token":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnprocessableEntity},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDStaticToken, ExpectReject: false},
		}, nil

	case "cookiecloud_update_auth":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDCookieCloudSecret, ExpectReject: false},
		}, nil

	case "seerr_apitoken":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusBadRequest},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusBadRequest},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest},
			{Identity: authDiffIDManageUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest},
			{Identity: authDiffIDSeerrHeader, ExpectReject: false},
		}, nil

	case "verify_apitoken":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDManageUser, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDAPITokenQuery, ExpectReject: false},
		}, nil

	case "verify_apikey":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDManageUser, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDAPIKey, ExpectReject: false},
		}, nil

	case "verify_resource_token":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDResourceRegular, ExpectReject: false},
			{Identity: authDiffIDResourceSuperuser, ExpectReject: false},
		}, nil

	case "verify_plugin_static_file":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDResourceRegular, ExpectReject: false},
		}, nil

	case "verify_resource_superuser":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDResourceRegular, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDManageUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDResourceSuperuser, ExpectReject: false},
			{Identity: authDiffIDSuperuser, ExpectReject: false},
		}, nil

	case "verify_token":
		// V2 `verify_token` (app/core/security.py:254-281) only decodes and validates the JWT
		// signature/purpose without querying the users table, so valid non-expired tokens of
		// deleted or disabled users are still allowed on verify_token-only endpoints.
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDDeletedUser, ExpectReject: false},
			{Identity: authDiffIDInactiveUser, ExpectReject: false},
			{Identity: authDiffIDRegularUser, ExpectReject: false},
			{Identity: authDiffIDManageUser, ExpectReject: false},
			{Identity: authDiffIDSuperuser, ExpectReject: false},
			{Identity: authDiffIDAPIKey, ExpectReject: false},
		}, nil

	case "get_current_active_user":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDDeletedUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden, ExpectedBodyContains: "用户不存在"},
			{Identity: authDiffIDInactiveUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden, ExpectedBodyContains: "用户未激活"},
			{Identity: authDiffIDRegularUser, ExpectReject: false},
			{Identity: authDiffIDManageUser, ExpectReject: false},
			{Identity: authDiffIDSuperuser, ExpectReject: false},
			{Identity: authDiffIDAPIKey, ExpectReject: false},
		}, nil

	case "get_current_active_manage_user":
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDDeletedUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden, ExpectedBodyContains: "用户不存在"},
			{Identity: authDiffIDInactiveUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden, ExpectedBodyContains: "用户未激活"},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest, ExpectedBodyContains: "用户权限不足"},
			{Identity: authDiffIDManageUser, ExpectReject: false},
			{Identity: authDiffIDSuperuser, ExpectReject: false},
			{Identity: authDiffIDAPIKey, ExpectReject: false},
		}, nil

	case "get_current_active_superuser":
		// V2 `get_current_active_superuser` (app/db/user_oper.py:91-115) depends on `get_current_user`
		// (not `get_current_active_user`), so a deleted user returns 403 "用户不存在" while a disabled
		// non-superuser returns 400 "用户权限不足".
		return []authDiffExpectation{
			{Identity: authDiffIDAnonymous, ExpectReject: true, ExpectedStatus: http.StatusUnauthorized},
			{Identity: authDiffIDInvalidToken, ExpectReject: true, ExpectedStatus: http.StatusForbidden},
			{Identity: authDiffIDDeletedUser, ExpectReject: true, ExpectedStatus: http.StatusForbidden, ExpectedBodyContains: "用户不存在"},
			{Identity: authDiffIDInactiveUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest, ExpectedBodyContains: "用户权限不足"},
			{Identity: authDiffIDRegularUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest, ExpectedBodyContains: "用户权限不足"},
			{Identity: authDiffIDManageUser, ExpectReject: true, ExpectedStatus: http.StatusBadRequest, ExpectedBodyContains: "用户权限不足"},
			{Identity: authDiffIDSuperuser, ExpectReject: false},
			{Identity: authDiffIDAPIKey, ExpectReject: false},
		}, nil

	default:
		return nil, fmt.Errorf("unsupported V2 auth tier: %q", tier)
	}
}

func runPythonAPIAuthProbe(repoRoot, v2Root, pythonPath string) (authDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_auth.py")
	if _, err := os.Stat(probeScript); err != nil {
		return authDiffProbeOutput{}, "", fmt.Errorf("probe_api_auth.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return authDiffProbeOutput{}, "", err
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp authDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return authDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_auth output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()),
			)
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resp, resolvedPy, fmt.Errorf("probe_api_auth.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

// evaluateAPIAuthDifferential executes the full V2-vs-Go all-endpoint auth-tier parity audit.
// It extracts every V2 endpoint and FastAPI auth dependency tier via probe_api_auth.py,
// then probes Go's real httpapi.NewRouter across all auth identities for every in-scope endpoint
// (plus cross-user horizontal-privilege-escalation checks on self-scoped user/subscribe routes).
func evaluateAPIAuthDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_auth"}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, errors.New("v2Root is required for API auth differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	v2Inv, _, err := runPythonAPIAuthProbe(repoRoot, trimmedV2, v2Python)
	if err != nil {
		return stats, err
	}

	harness, err := newAuthDiffHarness()
	if err != nil {
		return stats, err
	}
	defer harness.cleanup()

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_auth", item, ok, detail)
		}
	}

	endpoints := make([]authDiffEndpoint, 0, len(v2Inv.Endpoints))
	for _, ep := range v2Inv.Endpoints {
		if ep.Excluded {
			continue
		}
		endpoints = append(endpoints, ep)
	}
	sort.Slice(endpoints, func(i, j int) bool {
		if endpoints[i].Module != endpoints[j].Module {
			return endpoints[i].Module < endpoints[j].Module
		}
		if endpoints[i].NormalizedPath != endpoints[j].NormalizedPath {
			return endpoints[i].NormalizedPath < endpoints[j].NormalizedPath
		}
		return endpoints[i].Method < endpoints[j].Method
	})

	for _, ep := range endpoints {
		item := fmt.Sprintf("%s %s", ep.Method, ep.Path)
		matPath := authDiffMaterializePath(ep.Path, authDiffIDRegularUser, "", "")
		if !harness.routeRegistered(ep.Method, matPath) {
			record(item, false, fmt.Sprintf("missing route in Go router (V2 tier=%s, src=%s:%d)", ep.AuthTier, ep.SourceFile, ep.Line))
			continue
		}

		effectiveTier := ep.AuthTier
		if hardened, ok := authDiffHardenedTierOverride(ep.Method, ep.NormalizedPath); ok {
			effectiveTier = hardened
		}
		expectations, tierErr := authDiffExpectationsForTier(effectiveTier)
		if tierErr != nil {
			record(item, false, tierErr.Error())
			continue
		}

		var diffs []string
		for _, exp := range expectations {
			out := harness.probe(ep, exp.Identity)
			if out.RouteMissing {
				diffs = append(diffs, fmt.Sprintf("%s: route missing (status=%d body=%s)", exp.Identity, out.StatusCode, authDiffTrunc(out.Body)))
				continue
			}
			if out.UnexpectedPanic != "" {
				diffs = append(diffs, fmt.Sprintf("%s: unexpected panic (%s)", exp.Identity, out.UnexpectedPanic))
				continue
			}
			if exp.ExpectReject && !out.AuthRejected {
				diffs = append(diffs, fmt.Sprintf("PRIV_ESCALATION %s allowed (status=%d body=%s)", exp.Identity, out.StatusCode, authDiffTrunc(out.Body)))
			} else if exp.ExpectReject && exp.ExpectedStatus > 0 && out.StatusCode != exp.ExpectedStatus {
				diffs = append(diffs, fmt.Sprintf("STATUS_MISMATCH %s: got=%d want=%d (body=%s)", exp.Identity, out.StatusCode, exp.ExpectedStatus, authDiffTrunc(out.Body)))
			} else if exp.ExpectReject && exp.ExpectedBodyContains != "" && !strings.Contains(out.Body, exp.ExpectedBodyContains) {
				diffs = append(diffs, fmt.Sprintf("BODY_MISMATCH %s: body=%s want substring %q", exp.Identity, authDiffTrunc(out.Body), exp.ExpectedBodyContains))
			} else if !exp.ExpectReject && out.AuthRejected {
				diffs = append(diffs, fmt.Sprintf("OVER_RESTRICTED %s rejected (status=%d body=%s)", exp.Identity, out.StatusCode, authDiffTrunc(out.Body)))
			}
		}

		// Cross-user horizontal privilege escalation check on self-scoped endpoints.
		switch ep.NormalizedPath {
		case "/api/v1/user/{param}":
			if ep.Method == http.MethodGet {
				cross := harness.probeWithTarget(ep, authDiffIDRegularUser, "manager", "2")
				if !cross.AuthRejected || cross.StatusCode != http.StatusBadRequest {
					diffs = append(diffs, fmt.Sprintf("PRIV_ESCALATION cross-user access status=%d want=400 (body=%s)", cross.StatusCode, authDiffTrunc(cross.Body)))
				}
			}
		case "/api/v1/subscribe/user/{param}":
			if ep.Method == http.MethodGet {
				// V2 subscribe.py:659-660 returns HTTP 200 [] (empty list, no DB access) for non-superuser cross-user queries.
				cross := harness.probeWithTarget(ep, authDiffIDRegularUser, "manager", "2")
				if cross.StatusCode != http.StatusOK || strings.TrimSpace(cross.Body) != "[]" {
					diffs = append(diffs, fmt.Sprintf("PRIV_ESCALATION cross-user subscribe did not return empty [] (status=%d body=%s)", cross.StatusCode, authDiffTrunc(cross.Body)))
				}
			}
		}

		if len(diffs) == 0 {
			record(item, true, fmt.Sprintf("tier=%s verified (%d identities)", ep.AuthTier, len(expectations)))
		} else {
			record(item, false, fmt.Sprintf("V2 tier=%s (%s:%d): %s", ep.AuthTier, ep.SourceFile, ep.Line, strings.Join(diffs, " | ")))
		}
	}

	return stats, nil
}

// authDiffHardenedTierOverride returns Go's intentionally tightened auth tier for
// v2.15.6 endpoints hardened in v0.0.2 (documented under security:tightened_permissions_and_redaction
// in coverage.go, aligned with V3 914abf627 & 873c4c708).
func authDiffHardenedTierOverride(method, normPath string) (string, bool) {
	p := strings.TrimRight(normPath, "/")
	switch method + " " + p {
	case "DELETE /api/v1/message/notification":
		return "get_current_active_superuser", true
	case "DELETE /api/v1/transfer/queue",
		"DELETE /api/v1/subscribe/share/{param}",
		"POST /api/v1/subscribe/follow",
		"GET /api/v1/subscribe/follow",
		"DELETE /api/v1/subscribe/follow",
		"POST /api/v1/media/scrape/{param}",
		"DELETE /api/v1/history/download":
		return "get_current_active_manage_user", true
	default:
		return "", false
	}
}

func authDiffTrunc(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}
