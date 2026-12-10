package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
)

func TestRegularEndpointsAcceptQueryToken(t *testing.T) {
	t.Parallel()

	authSvc := auth.NewService(nil, "jwt-secret-for-query-test", "resource-secret-for-query-test", time.Hour)
	jwtToken, err := authSvc.AccessToken(auth.User{
		ID:        1,
		Username:  "admin",
		SuperUser: true,
	})
	if err != nil {
		t.Fatalf("issue access token: %v", err)
	}

	router := NewRouter(Dependencies{
		Auth: authSvc,
		Config: config.Config{
			APIToken:       "query-api-token-123",
			MaxRequestBody: 4 << 20,
		},
	})

	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping?token=query-api-token-123", nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid ?token= API_TOKEN status = %d, body = %s", recOK.Code, recOK.Body.String())
	}

	recV2 := httptest.NewRecorder()
	router.ServeHTTP(recV2, httptest.NewRequest(http.MethodGet, "/api/v2/system/ping?token=query-api-token-123", nil))
	if recV2.Code != http.StatusOK {
		t.Fatalf("v2 valid ?token= API_TOKEN status = %d, body = %s", recV2.Code, recV2.Body.String())
	}

	// Sanity check: the JWT works via Authorization: Bearer header.
	recBearer := httptest.NewRecorder()
	reqBearer := httptest.NewRequest(http.MethodGet, "/api/v1/system/ping", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+jwtToken)
	router.ServeHTTP(recBearer, reqBearer)
	if recBearer.Code != http.StatusOK {
		t.Fatalf("valid Bearer JWT status = %d, want 200", recBearer.Code)
	}

	// Security & V2 parity: ?token= ONLY validates API_TOKEN and MUST reject JWT access tokens with 401.
	recJWTQuery := httptest.NewRecorder()
	router.ServeHTTP(recJWTQuery, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping?token="+jwtToken, nil))
	if recJWTQuery.Code != http.StatusUnauthorized {
		t.Fatalf("JWT via ?token= status = %d, want 401", recJWTQuery.Code)
	}

	recJWTQueryV2 := httptest.NewRecorder()
	router.ServeHTTP(recJWTQueryV2, httptest.NewRequest(http.MethodGet, "/api/v2/system/ping?token="+jwtToken, nil))
	if recJWTQueryV2.Code != http.StatusUnauthorized {
		t.Fatalf("v2 JWT via ?token= status = %d, want 401", recJWTQueryV2.Code)
	}

	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping?token=wrong", nil))
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("invalid ?token= status = %d, want 401", recBad.Code)
	}

	recMissing := httptest.NewRecorder()
	router.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping", nil))
	if recMissing.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d, want 401", recMissing.Code)
	}
}

func TestCookieCloudLocalServerEndpoints(t *testing.T) {
	cookieDir := t.TempDir()
	t.Setenv("COOKIECLOUD_AUTH_HEADER", "cc-secret-hdr")

	disabledRouter := NewRouter(Dependencies{
		Config: config.Config{CookieCloudEnableLocal: false, CookieCloudCookiePath: cookieDir, MaxRequestBody: 4 << 20},
	})
	recDisabled := httptest.NewRecorder()
	disabledRouter.ServeHTTP(recDisabled, httptest.NewRequest(http.MethodGet, "/cookiecloud/", nil))
	if recDisabled.Code != http.StatusBadRequest {
		t.Fatalf("disabled cookiecloud status = %d, want 400", recDisabled.Code)
	}

	router := NewRouter(Dependencies{
		Config: config.Config{CookieCloudEnableLocal: true, CookieCloudCookiePath: cookieDir, MaxRequestBody: 4 << 20},
	})

	recRoot := httptest.NewRecorder()
	router.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/cookiecloud/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "COOKIECLOUD API ROOT") {
		t.Fatalf("root = %d %q", recRoot.Code, recRoot.Body.String())
	}

	uuid := "UserKey12345"
	pass := "p4ssw0rd"
	rawJSON := `{"cookie_data":{"pt.example.com":[{"name":"uid","value":"42"}]}}`
	encrypted, err := cookiecloud.Encrypt([]byte(rawJSON), cookiecloud.CryptKey(uuid, pass))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"uuid": uuid, "encrypted": encrypted})
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(body)
	_ = gzw.Close()

	// Wrong auth header -> 403
	recForbid := httptest.NewRecorder()
	reqForbid := httptest.NewRequest(http.MethodPost, "/cookiecloud/update", bytes.NewReader(body))
	reqForbid.Header.Set("X-CookieCloud-Auth", "wrong")
	router.ServeHTTP(recForbid, reqForbid)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("bad X-CookieCloud-Auth status = %d, want 403", recForbid.Code)
	}

	// Gzip + valid auth header -> done
	recUpd := httptest.NewRecorder()
	reqUpd := httptest.NewRequest(http.MethodPost, "/cookiecloud/update", &gzBuf)
	reqUpd.Header.Set("Content-Encoding", "gzip")
	reqUpd.Header.Set("X-CookieCloud-Auth", "cc-secret-hdr")
	router.ServeHTTP(recUpd, reqUpd)
	if recUpd.Code != http.StatusOK || !strings.Contains(recUpd.Body.String(), `"done"`) {
		t.Fatalf("update = %d %s", recUpd.Code, recUpd.Body.String())
	}

	// GET encrypted payload
	recGet := httptest.NewRecorder()
	router.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/cookiecloud/get/"+uuid, nil))
	if recGet.Code != http.StatusOK || !strings.Contains(recGet.Body.String(), encrypted) {
		t.Fatalf("get = %d %s", recGet.Code, recGet.Body.String())
	}

	// POST with password decrypts cookie_data
	recPost := httptest.NewRecorder()
	router.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/cookiecloud/get/"+uuid, strings.NewReader(`{"password":"`+pass+`"}`)))
	if recPost.Code != http.StatusOK || !strings.Contains(recPost.Body.String(), `"pt.example.com"`) {
		t.Fatalf("post decrypt = %d %s", recPost.Code, recPost.Body.String())
	}
}

func TestServarrV3Endpoints(t *testing.T) {
	t.Parallel()

	router := NewRouter(Dependencies{
		Config: config.Config{
			APIToken:       "arr-secret-key",
			ConfigDir:      "/config",
			MaxRequestBody: 4 << 20,
		},
	})

	// Missing API key -> 401 (aligned with V2 verify_apikey)
	recDeny := httptest.NewRecorder()
	router.ServeHTTP(recDeny, httptest.NewRequest(http.MethodGet, "/api/v3/system/status", nil))
	if recDeny.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d, want 401", recDeny.Code)
	}

	// Check core Radarr / Sonarr v3 discovery & list endpoints
	paths := []string{
		"/api/v3/system/status",
		"/api/v3/qualityProfile",
		"/api/v3/rootfolder",
		"/api/v3/tag",
		"/api/v3/languageprofile",
		"/api/v3/movie",
		"/api/v3/series",
		"/api/v3/movie/lookup?term=tmdb:123",
		"/api/v3/series/lookup?term=tvdb:456",
	}
	for _, p := range paths {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("X-Api-Key", "arr-secret-key")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", p, rec.Code, rec.Body.String())
		}
	}
}
