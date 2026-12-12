package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

func TestSiteProbeReturnsV2ResultWithoutManagePermission(t *testing.T) {
	store := &fakeSiteStore{sites: map[int]database.Site{7: {
		ID: 7, Name: "Fixture", URL: "https://fixture.example", Adapter: "fixture", Enabled: true,
		Config: map[string]any{"timeout": 5},
	}}}
	svc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 7, Key: "fixture", Name: "Fixture", URL: "https://fixture.example", Enabled: true, Searchable: true,
		Driver: &httpapiFakeDriver{},
	})
	deps := Dependencies{Sites: store, SiteService: svc}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/site/test/7", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("site probe status=%d body=%s", response.Code, response.Body.String())
	}
	var result Response
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.Message != "连接成功" {
		t.Fatalf("site probe response mismatch: %#v", result)
	}
}

func TestSiteProbeUsesRequestDeadlineAndReturnsSafeTimeout(t *testing.T) {
	store := &fakeSiteStore{sites: map[int]database.Site{9: {
		ID: 9, Name: "Slow", URL: "https://slow.example", Adapter: "fixture", Enabled: true,
		Config: map[string]any{"timeout": 120},
	}}}
	drv := &httpapiFakeDriver{
		testFn: func(ctx context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
			<-ctx.Done()
			return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNetworkError, Message: "连接超时"}, ctx.Err()
		},
	}
	svc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 9, Key: "slow", Name: "Slow", URL: "https://slow.example", Enabled: true, Searchable: true,
		Driver: drv,
	})
	deps := Dependencies{
		Config:      config.Config{RequestTimeout: 25 * time.Millisecond},
		Sites:       store,
		SiteService: svc,
	}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)
	request := httptest.NewRequest(http.MethodGet, "/site/test/9", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	var result Response
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Success || result.Message != "连接超时" {
		t.Fatalf("timeout response mismatch: status=%d result=%#v", response.Code, result)
	}
}

func TestSiteProbeReportsMissingAndUnavailableSites(t *testing.T) {
	store := &fakeSiteStore{sites: map[int]database.Site{
		2: {ID: 2, Name: "Disabled", URL: "https://disabled.example", Adapter: "fixture", Enabled: false},
		4: {ID: 4, Name: "Proxy", URL: "https://proxy.example", Adapter: "fixture", Enabled: true, Config: map[string]any{"proxy": 1}},
		5: {ID: 5, Name: "Render", URL: "https://render.example", Adapter: "fixture", Enabled: true, Config: map[string]any{"render": true}},
	}}
	svc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 2, Key: "disabled", Name: "Disabled", URL: "https://disabled.example", Enabled: false, Searchable: false,
		Driver: &httpapiFakeDriver{},
	})
	deps := Dependencies{Sites: store, SiteService: svc}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)

	tests := []struct {
		path    string
		status  int
		success bool
		message string
	}{
		{path: "/site/test/not-an-id", status: http.StatusUnprocessableEntity, message: "站点 ID 无效"},
		{path: "/site/test/99", status: http.StatusNotFound, message: "站点 99 不存在"},
		{path: "/site/test/2", status: http.StatusOK, success: true, message: "连接成功"},
		{path: "/site/test/4", status: http.StatusOK, message: "代理站点连接测试尚未支持"},
		{path: "/site/test/5", status: http.StatusOK, message: "仿真渲染站点连接测试尚未支持"},
	}
	for _, test := range tests {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		var result Response
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatalf("%s decode response: %v", test.path, err)
		}
		if response.Code != test.status || result.Success != test.success || result.Message != test.message {
			t.Errorf("%s response mismatch: status=%d result=%#v", test.path, response.Code, result)
		}
	}
}
