package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

func TestUISwitchAndDualStaticHandler(t *testing.T) {
	nextDir := t.TempDir()
	legacyDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(nextDir, "index.html"), []byte("<!doctype html><html><body>NEXT_UI</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "index.html"), []byte("<!doctype html><html><body>LEGACY_UI</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "app.js"), []byte(`x={class:"moviepilot-wordmark"},"MOVIEPILOT"),y={class:"text-sm text-gray-500"},"v2"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nextDir, "app.js"), []byte(`x={class:"moviepilot-wordmark"},"MOVIEPILOT"),y={class:"text-sm text-gray-500"},"v2"`), 0o600); err != nil {
		t.Fatal(err)
	}

	router := NewRouter(Dependencies{
		Config: config.Config{
			FrontendDir:       nextDir,
			LegacyFrontendDir: legacyDir,
			UIDefault:         "next",
			MaxRequestBody:    1 << 20,
		},
	})

	// 1. Default serves NEXT_UI with Vary: Cookie and no-cache
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "NEXT_UI") {
		t.Fatalf("default root = %d %q, want NEXT_UI", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Cookie") {
		t.Fatalf("expected Vary: Cookie, got %q", rec.Header().Get("Vary"))
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("expected Cache-Control: no-cache, got %q", rec.Header().Get("Cache-Control"))
	}

	// 2. NEXT_UI JS is NOT rewritten by legacy badge regex
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if !strings.Contains(rec.Body.String(), `"v2"`) {
		t.Fatalf("next UI js should not be rewritten, got %q", rec.Body.String())
	}

	// 3. Switch to legacy via /ui/switch sets cookie and validates redirect
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/switch?mode=legacy&redirect=/settings", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("switch redirect = %d %q, want 302 /settings", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != uiSwitchCookieName || cookies[0].Value != "legacy" {
		t.Fatalf("unexpected cookies: %#v", cookies)
	}

	// 4. Open redirect protection on /ui/switch
	for _, bad := range []string{"https://evil.example/", "//evil.example/foo", "/\\evil", "javascript:alert(1)"} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/switch?mode=next&redirect="+bad, nil))
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Fatalf("bad redirect %q resolved to %q, want /", bad, loc)
		}
	}

	// 5. Cookie mp_ui=legacy serves LEGACY_UI with switch-back pill and rewrites v2 badge to Go
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: uiSwitchCookieName, Value: "legacy"})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "LEGACY_UI") {
		t.Fatalf("legacy root = %d %q, want LEGACY_UI", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "/ui/switch?mode=next&redirect=/") {
		t.Fatalf("expected legacy index.html to contain switch-back pill, got %q", rec.Body.String())
	}
	if len(rec.Header().Values("Vary")) != 1 {
		t.Fatalf("expected single Vary header, got %#v", rec.Header().Values("Vary"))
	}
	req = httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.AddCookie(&http.Cookie{Name: uiSwitchCookieName, Value: "legacy"})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"Go"`) {
		t.Fatalf("legacy js should rewrite v2 to Go, got %q", rec.Body.String())
	}

	// 6. GET /api/v1/system/ui returns current/default/availability
	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/ui", nil)
	req.AddCookie(&http.Cookie{Name: uiSwitchCookieName, Value: "legacy"})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/v1/system/ui status = %d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["current"] != "legacy" || payload["default"] != "next" || payload["legacy_available"] != true || payload["next_available"] != true {
		t.Fatalf("unexpected /api/v1/system/ui payload: %#v", payload)
	}
}
