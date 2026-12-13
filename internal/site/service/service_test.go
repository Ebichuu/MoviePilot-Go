package service

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

type stubCatalog struct {
	defs map[int]site.Definition
}

func (c stubCatalog) ByID(id int) (site.Definition, bool) {
	d, ok := c.defs[id]
	return d, ok
}
func (c stubCatalog) ByKey(key string) (site.Definition, bool) {
	for _, d := range c.defs {
		if d.Key == key {
			return d, true
		}
	}
	return site.Definition{}, false
}
func (c stubCatalog) ByDomain(domainOrURL string) (site.Definition, bool) {
	return site.Definition{}, false
}
func (c stubCatalog) All() []site.Definition {
	out := make([]site.Definition, 0, len(c.defs))
	for _, d := range c.defs {
		out = append(out, d)
	}
	return out
}
func (c stubCatalog) Available() []site.Definition      { return c.All() }
func (c stubCatalog) Invalid() []site.InvalidDefinition { return nil }

type stubDriver struct {
	searchFn func(ctx context.Context, tr *transport.Transport, ms site.MergedSite, kw string, imdbID string, cats []string, page int) (site.SiteResult, error)
}

func (d *stubDriver) ResolverKind(ms site.MergedSite) string { return defaultResolverKind(ms.Def) }
func (d *stubDriver) SearchPage(ctx context.Context, tr *transport.Transport, ms site.MergedSite, kw, imdbID string, cats []string, page int) (site.SiteResult, error) {
	return d.searchFn(ctx, tr, ms, kw, imdbID, cats, page)
}
func (d *stubDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return site.RSSResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusOK}, nil
}
func (d *stubDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	return DirectDownloadTorrent(ctx, tr, ms, ref.DownloadURL)
}
func (d *stubDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	return site.UserDataResult{SiteID: ms.Setting.SiteID, Status: site.StatusOK}, nil
}
func (d *stubDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	return site.CheckInResult{SiteID: ms.Setting.SiteID, Signed: true, Status: site.StatusOK}, nil
}
func (d *stubDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	return "uid=1; pass=abc", nil
}
func (d *stubDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	return site.TestResult{SiteID: ms.Setting.SiteID, Success: true, Status: site.StatusOK, Message: "连接成功", Recordable: true}, nil
}
func (d *stubDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	return site.TestResult{SiteID: ms.Setting.SiteID, Success: true, Status: site.StatusOK, Message: "验证成功"}, nil
}

type stubResolver struct {
	drv Driver
}

func (r stubResolver) Resolve(def site.Definition) (Driver, bool) {
	if def.Schema == "" && def.CustomHandler == "" {
		return nil, false
	}
	return r.drv, true
}

func TestServiceSearchSkipsPausedAndMissingConfigAndStopsEarlyOnKeywordMatch(t *testing.T) {
	tr, err := transport.New(20, 5*time.Second, 1<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
		return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Body: []byte("ok")}, nil
	}))
	if err != nil {
		t.Fatalf("New transport failed: %v", err)
	}
	// 让站点 2 处于暂停中
	tr.RecordOutcome(2, site.StatusNeedLogin, "Cookie 已失效")

	var mu sync.Mutex
	var searchedKeywords []string
	drv := &stubDriver{
		searchFn: func(ctx context.Context, tr *transport.Transport, ms site.MergedSite, kw, imdbID string, cats []string, page int) (site.SiteResult, error) {
			mu.Lock()
			searchedKeywords = append(searchedKeywords, kw)
			mu.Unlock()
			return site.SiteResult{
				SiteID: ms.Setting.SiteID,
				Site:   ms.EffectiveName(),
				Status: site.StatusOK,
				Resources: []site.Resource{{
					Title:       "Movie.2026.1080p",
					DownloadURL: "https://example.org/download.php?id=1",
					Seeders:     10,
				}},
			}, nil
		},
	}

	cat := stubCatalog{defs: map[int]site.Definition{
		1: {ID: 1, Key: "site1", Name: "Site1", Schema: "NexusPHP", URLs: []string{"https://s1.example.org/"}},
		2: {ID: 2, Key: "site2", Name: "Site2", Schema: "NexusPHP", URLs: []string{"https://s2.example.org/"}},
		23: {
			ID: 23, Key: "mteam", Name: "M-Team", Schema: "mTorrent", CustomHandler: "mteam",
			URLs:       []string{"https://kp.m-team.cc/"},
			UserInputs: []site.UserInputField{{Name: "apikey", Label: "API Key", Required: true, Secret: true}},
		},
	}}

	svc, err := New(Config{
		Transport: tr,
		Catalog:   cat,
		Drivers:   stubResolver{drv: drv},
	})
	if err != nil {
		t.Fatalf("New service failed: %v", err)
	}
	svc.SetSettings([]site.UserSetting{
		{SiteID: 1, Name: "Site1", URL: "https://s1.example.org/", Enabled: true, Searchable: true},
		{SiteID: 2, Name: "Site2", URL: "https://s2.example.org/", Enabled: true, Searchable: true},
		{SiteID: 23, Name: "M-Team", URL: "https://kp.m-team.cc/", Enabled: true, Searchable: true}, // 未填 APIKey
	})

	var streamEvents []site.SiteResult
	results, err := svc.Search(context.Background(), site.SearchRequest{
		Keywords: []string{"FirstKeyword", "SecondKeyword"},
	}, func(sr site.SiteResult) {
		streamEvents = append(streamEvents, sr)
	})
	if err != nil {
		t.Fatalf("Search returned unexpected error: %v", err)
	}
	if len(results) != 3 || len(streamEvents) != 3 {
		t.Fatalf("expected 3 site results, got %d / %d", len(results), len(streamEvents))
	}

	statusByID := make(map[int]site.Status)
	for _, r := range results {
		statusByID[r.SiteID] = r.Status
	}
	if statusByID[1] != site.StatusOK {
		t.Fatalf("site 1 expected OK, got %s", statusByID[1])
	}
	if statusByID[2] != site.StatusPaused {
		t.Fatalf("site 2 expected Paused, got %s", statusByID[2])
	}
	if statusByID[23] != site.StatusMissingConfig {
		t.Fatalf("site 23 expected MissingConfig, got %s", statusByID[23])
	}
	if len(searchedKeywords) != 1 || searchedKeywords[0] != "FirstKeyword" {
		t.Fatalf("expected early stop after FirstKeyword, got %v", searchedKeywords)
	}
	if kind, ver := svc.ResolverMeta(23); kind != "mtorrent-23" || ver != 1 {
		t.Fatalf("expected mtorrent-23 v1, got %s v%d", kind, ver)
	}
	if len(svc.LastSearchResults()) != 1 {
		t.Fatalf("expected 1 cached last search result, got %d", len(svc.LastSearchResults()))
	}
}

func TestServiceSiteStateStartsUnknownAndTransitionsToOKAfterTest(t *testing.T) {
	tr, err := transport.New(4, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatalf("New transport failed: %v", err)
	}
	cat := stubCatalog{defs: map[int]site.Definition{
		5: {ID: 5, Key: "ssd", Name: "SpringSunday", Schema: "NexusPHP", URLs: []string{"https://springsunday.net/"}},
	}}
	svc, err := New(Config{
		Transport: tr,
		Catalog:   cat,
		Drivers:   stubResolver{drv: &stubDriver{}},
	})
	if err != nil {
		t.Fatalf("New service failed: %v", err)
	}
	svc.SetSettings([]site.UserSetting{
		{SiteID: 5, Name: "SpringSunday", URL: "https://springsunday.net/", Enabled: true, Searchable: true},
	})

	if st := svc.SiteState(5); st.Status != site.StatusUnknown || st.Status.Label() != "未验证" {
		t.Fatalf("newly configured site expected StatusUnknown, got %+v", st)
	}

	res, err := svc.Test(context.Background(), 5)
	if err != nil || !res.Success {
		t.Fatalf("Test failed: res=%+v err=%v", res, err)
	}
	if st := svc.SiteState(5); st.Status != site.StatusOK || st.Status.Label() != "成功" {
		t.Fatalf("tested site expected StatusOK, got %+v", st)
	}
}
