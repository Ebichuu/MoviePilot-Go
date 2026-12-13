package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/custom"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestSiteResourcesReturnsErrorAndLogsWhenSiteSearchFails(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 5, Key: "broken", Name: "BrokenPT", URL: "https://broken.example",
		Driver: searchStreamErrorDriver(errors.New("站点 Cookie 已失效")),
	})
	deps := Dependencies{
		Logger:      logger,
		SiteService: siteSvc,
		Sites: &siteCompatStoreFake{
			sites: map[int]database.Site{
				5: {ID: 5, Name: "BrokenPT", Domain: "broken.example", URL: "https://broken.example", Adapter: "nexusphp", Enabled: true},
			},
		},
	}

	rec := httptest.NewRecorder()
	deps.siteResources(rec, siteParamRequest(http.MethodGet, "/api/v1/site/resource/5?keyword=Dune", "site_id", "5", ""))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body=%s, want 502", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "站点 Cookie 已失效") {
		t.Fatalf("error body missing failure reason: %s", rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), "BrokenPT") || !strings.Contains(logBuf.String(), "站点 Cookie 已失效") {
		t.Fatalf("expected failure logged, got %q", logBuf.String())
	}
}

func TestSiteResourcesCategoryFilterMatchesMTeamCatalogAndPassesCategories(t *testing.T) {
	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatalf("defs.Load: %v", err)
	}
	tr, err := transport.New(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.CloseIdleConnections)

	drv := &httpapiFakeDriver{
		searchFn: func(_ context.Context, ms sitesvc.MergedSite, _ string, _ string, _ []string, _ int) (sitesvc.SiteResult, error) {
			return sitesvc.SiteResult{
				SiteID: ms.Def.ID,
				Site:   ms.EffectiveName(),
				Status: sitesvc.StatusOK,
				Resources: []sitesvc.Resource{
					{SiteID: 23, Site: "M-Team - TP", Title: "Dune.2024.HD", DownloadID: "1", Category: "电影", CategoryID: "419"},
					{SiteID: 23, Site: "M-Team - TP", Title: "Dune.2024.NoID", DownloadID: "2", Category: "电影"},
					{SiteID: 23, Site: "M-Team - TP", Title: "Show.S01E01", DownloadID: "3", Category: "电视剧", CategoryID: "402"},
				},
			}, nil
		},
	}
	siteSvc, err := siteservice.New(siteservice.Config{
		Transport: tr,
		Catalog:   cat,
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			return []sitesvc.UserSetting{{
				SiteID: 23, Name: "M-Team - TP", Domain: "kp.m-team.cc", URL: "https://kp.m-team.cc",
				APIKey: "test-apikey", Enabled: true, Searchable: true,
			}}, nil
		},
		Drivers: httpapiDriverMap{"*": drv},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := siteSvc.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	deps := Dependencies{
		SiteService: siteSvc,
		Sites: &siteCompatStoreFake{
			sites: map[int]database.Site{
				23: {ID: 23, Name: "M-Team - TP", Domain: "kp.m-team.cc", URL: "https://kp.m-team.cc", Adapter: "mtorrent", Enabled: true},
			},
		},
	}

	rec := httptest.NewRecorder()
	req := siteParamRequest(http.MethodGet, "http://localhost:3000/api/v1/site/resource/23?keyword=Dune&cat=419", "site_id", "23", "")
	req.Host = "localhost:3000"
	deps.siteResources(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(drv.lastCategories) != 1 || drv.lastCategories[0] != "419" {
		t.Fatalf("driver got categories = %v, want [419]", drv.lastCategories)
	}
	var items []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 movie items (matched by CategoryID and alias), got %d: %#v", len(items), items)
	}
	for _, item := range items {
		if item["title"] == "Show.S01E01" {
			t.Fatalf("TV item should have been filtered out: %#v", items)
		}
	}
}

func TestSearchJSONLogsPartialSiteFailureAndReturnsResults(t *testing.T) {
	var logBuf bytes.Buffer
	siteSvc := newTestHTTPAPISiteService(t,
		testSiteSpec{ID: 1, Key: "sitefail", Name: "SiteFail", Driver: searchStreamErrorDriver(errors.New("HTTP 403"))},
		testSiteSpec{ID: 2, Key: "siteok", Name: "SiteOK", Driver: staticSearchDriver(sitesvc.Resource{
			SiteID: 2, Site: "SiteOK", Title: "Dune.2024", DownloadID: "d1",
		})},
	)
	deps := Dependencies{
		Logger:      slog.New(slog.NewTextHandler(&logBuf, nil)),
		SiteService: siteSvc,
	}

	rec := httptest.NewRecorder()
	deps.searchJSON(rec, httptest.NewRequest(http.MethodGet, "/api/v1/search/title?keyword=Dune", nil), "Dune")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Dune.2024") {
		t.Fatalf("partial success got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), "SiteFail") || !strings.Contains(logBuf.String(), "HTTP 403") {
		t.Fatalf("expected partial failure logged, got %q", logBuf.String())
	}
}

func TestSiteResourcesAppliesSiteProxyConfig(t *testing.T) {
	proxyHits := 0
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"0","data":{"torrents":[{"id":77,"title":"Proxied.Movie.2026","category":"movie","size":2048}]}}`))
	}))
	defer proxySrv.Close()

	tr, err := transport.New(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.CloseIdleConnections)
	if err := tr.SetProxy(proxySrv.URL); err != nil {
		t.Fatal(err)
	}

	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatal(err)
	}
	siteSvc, err := siteservice.New(siteservice.Config{
		Transport: tr,
		Catalog:   cat,
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			return []sitesvc.UserSetting{{
				SiteID: 86, Name: "Rousi", Domain: "rousi.invalid", URL: "http://rousi.invalid",
				APIKey: "k", Proxy: true, Enabled: true, Searchable: true,
			}}, nil
		},
		Drivers: custom.NewDefaultRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := siteSvc.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	site := database.Site{
		ID:      86,
		Name:    "Rousi",
		Domain:  "rousi.invalid",
		URL:     "http://rousi.invalid",
		Adapter: "rousi",
		Enabled: true,
		Config:  map[string]any{"apikey": "k", "proxy": 1},
	}
	deps := Dependencies{
		SiteService: siteSvc,
		Sites:       &siteCompatStoreFake{sites: map[int]database.Site{86: site}},
	}

	rec := httptest.NewRecorder()
	deps.siteResources(rec, siteParamRequest(http.MethodGet, "http://localhost:3000/api/v1/site/resource/86?keyword=Proxied", "site_id", "86", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Proxied.Movie.2026") || proxyHits != 1 {
		t.Fatalf("proxied siteResources = (%d, proxyHits=%d, body=%s)", rec.Code, proxyHits, rec.Body.String())
	}
}
