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
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
)

type captureQueryAdapter struct {
	id       int
	name     string
	items    []indexer.Resource
	err      error
	gotQuery indexer.Query
}

func (a *captureQueryAdapter) Name() string { return a.name }
func (a *captureQueryAdapter) SiteID() int  { return a.id }
func (a *captureQueryAdapter) Search(_ context.Context, q indexer.Query) ([]indexer.Resource, error) {
	a.gotQuery = q
	return a.items, a.err
}

func TestSiteResourcesReturnsErrorAndLogsWhenSiteSearchFails(t *testing.T) {
	coord, err := indexer.NewCoordinator(1)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	deps := Dependencies{
		Logger: logger,
		Search: coord,
		Sites: &siteCompatStoreFake{
			sites: map[int]database.Site{
				5: {ID: 5, Name: "BrokenPT", Domain: "broken.example", URL: "https://broken.example", Adapter: "nexusphp", Enabled: true},
			},
		},
		SearchAdapters: []indexer.Adapter{
			searchStreamAdapter{name: "BrokenPT", siteID: 5, err: errors.New("站点 Cookie 已失效")},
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
	coord, err := indexer.NewCoordinator(1)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	adapter := &captureQueryAdapter{
		id:   10,
		name: "M-Team - TP",
		items: []indexer.Resource{
			{SiteID: 10, Site: "M-Team - TP", Title: "Dune.2024.HD", DownloadID: "1", Category: "电影", CategoryID: "419"},
			{SiteID: 10, Site: "M-Team - TP", Title: "Dune.2024.NoID", DownloadID: "2", Category: "电影"},
			{SiteID: 10, Site: "M-Team - TP", Title: "Show.S01E01", DownloadID: "3", Category: "电视剧", CategoryID: "402"},
		},
	}
	dir := indexer.NewSiteDirectory(indexer.BuiltinSiteCatalog())
	deps := Dependencies{
		Search:      coord,
		SiteCatalog: dir,
		Sites: &siteCompatStoreFake{
			sites: map[int]database.Site{
				10: {ID: 10, Name: "M-Team - TP", Domain: "kp.m-team.cc", URL: "https://kp.m-team.cc", Adapter: "mtorrent", Enabled: true},
			},
		},
		SearchAdapters: []indexer.Adapter{adapter},
	}

	rec := httptest.NewRecorder()
	req := siteParamRequest(http.MethodGet, "http://localhost:3000/api/v1/site/resource/10?keyword=Dune&cat=419", "site_id", "10", "")
	req.Host = "localhost:3000"
	deps.siteResources(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(adapter.gotQuery.Categories) != 1 || adapter.gotQuery.Categories[0] != "419" {
		t.Fatalf("adapter got categories = %v, want [419]", adapter.gotQuery.Categories)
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
	coord, err := indexer.NewCoordinator(2)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	var logBuf bytes.Buffer
	deps := Dependencies{
		Logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
		Search: coord,
		SearchAdapters: []indexer.Adapter{
			searchStreamAdapter{name: "SiteFail", siteID: 1, err: errors.New("HTTP 403")},
			searchStreamAdapter{name: "SiteOK", siteID: 2, resources: []indexer.Resource{
				{SiteID: 2, Site: "SiteOK", Title: "Dune.2024", DownloadID: "d1"},
			}},
		},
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

	httpClient, err := indexer.NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := httpClient.SetProxy(proxySrv.URL); err != nil {
		t.Fatal(err)
	}
	coord, err := indexer.NewCoordinator(1)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	site := database.Site{
		ID:      12,
		Name:    "Rousi",
		Domain:  "rousi.invalid",
		URL:     "http://rousi.invalid",
		Adapter: "rousi",
		Enabled: true,
		Config:  map[string]any{"apikey": "k", "proxy": 1},
	}
	deps := Dependencies{
		Search: coord,
		Sites:  &siteCompatStoreFake{sites: map[int]database.Site{12: site}},
		BuildSiteAdapter: func(s database.Site) (indexer.Adapter, error) {
			return indexer.NewAdapterFromConfig(httpClient, s.ID, s.Name, s.URL, s.Adapter, s.Config)
		},
	}

	rec := httptest.NewRecorder()
	deps.siteResources(rec, siteParamRequest(http.MethodGet, "http://localhost:3000/api/v1/site/resource/12?keyword=Proxied", "site_id", "12", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Proxied.Movie.2026") || proxyHits != 1 {
		t.Fatalf("proxied siteResources = (%d, proxyHits=%d, body=%s)", rec.Code, proxyHits, rec.Body.String())
	}
}
