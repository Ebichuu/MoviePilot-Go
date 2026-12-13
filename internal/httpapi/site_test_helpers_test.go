package httpapi

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

type httpapiFakeDriver struct {
	mu           sync.Mutex
	kind         string
	searchFn     func(ctx context.Context, ms sitesvc.MergedSite, keyword, imdbID string, categories []string, page int) (sitesvc.SiteResult, error)
	downloadFn   func(ctx context.Context, ms sitesvc.MergedSite, ref sitesvc.DownloadRef) (sitesvc.TorrentFile, error)
	userDataFn   func(ctx context.Context, ms sitesvc.MergedSite) (sitesvc.UserDataResult, error)
	checkInFn    func(ctx context.Context, ms sitesvc.MergedSite) (sitesvc.CheckInResult, error)
	renewFn      func(ctx context.Context, ms sitesvc.MergedSite, cred sitesvc.Credentials) (string, error)
	testFn       func(ctx context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error)
	verifyCredFn func(ctx context.Context, ms sitesvc.MergedSite, cred sitesvc.Credentials) (sitesvc.TestResult, error)
	rssFn        func(ctx context.Context, ms sitesvc.MergedSite, req sitesvc.RSSRequest) (sitesvc.RSSResult, error)

	lastKeyword    string
	lastIMDB       string
	lastCategories []string
	lastPage       int
	searchCalls    int
}

func (d *httpapiFakeDriver) ResolverKind(ms sitesvc.MergedSite) string {
	if d.kind != "" {
		return d.kind
	}
	if ms.Def.Schema != "" {
		return ms.Def.Schema
	}
	return "fake"
}

func (d *httpapiFakeDriver) SearchPage(
	ctx context.Context,
	_ *transport.Transport,
	ms sitesvc.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (sitesvc.SiteResult, error) {
	d.mu.Lock()
	d.lastKeyword = keyword
	d.lastIMDB = imdbID
	d.lastCategories = append([]string(nil), categories...)
	d.lastPage = page
	d.searchCalls++
	fn := d.searchFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, ms, keyword, imdbID, categories, page)
	}
	return sitesvc.SiteResult{SiteID: ms.Def.ID, Site: ms.EffectiveName(), Status: sitesvc.StatusEmpty}, nil
}

func (d *httpapiFakeDriver) FetchRSS(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite, req sitesvc.RSSRequest) (sitesvc.RSSResult, error) {
	if d.rssFn != nil {
		return d.rssFn(ctx, ms, req)
	}
	return sitesvc.RSSResult{SiteID: ms.Def.ID, Status: sitesvc.StatusEmpty}, nil
}

func (d *httpapiFakeDriver) Download(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite, ref sitesvc.DownloadRef) (sitesvc.TorrentFile, error) {
	if d.downloadFn != nil {
		return d.downloadFn(ctx, ms, ref)
	}
	return sitesvc.TorrentFile{}, sitesvc.ErrNotSupported
}

func (d *httpapiFakeDriver) UserData(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite) (sitesvc.UserDataResult, error) {
	if d.userDataFn != nil {
		return d.userDataFn(ctx, ms)
	}
	return sitesvc.UserDataResult{}, sitesvc.ErrNotSupported
}

func (d *httpapiFakeDriver) CheckIn(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite) (sitesvc.CheckInResult, error) {
	if d.checkInFn != nil {
		return d.checkInFn(ctx, ms)
	}
	return sitesvc.CheckInResult{}, sitesvc.ErrNotSupported
}

func (d *httpapiFakeDriver) RenewCookie(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite, cred sitesvc.Credentials) (string, error) {
	if d.renewFn != nil {
		return d.renewFn(ctx, ms, cred)
	}
	return "", sitesvc.ErrNotSupported
}

func (d *httpapiFakeDriver) Test(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
	if d.testFn != nil {
		return d.testFn(ctx, ms)
	}
	return sitesvc.TestResult{SiteID: ms.Def.ID, Success: true, Status: sitesvc.StatusOK, Message: "连接成功", Recordable: true}, nil
}

func (d *httpapiFakeDriver) VerifyCredential(ctx context.Context, _ *transport.Transport, ms sitesvc.MergedSite, cred sitesvc.Credentials) (sitesvc.TestResult, error) {
	if d.verifyCredFn != nil {
		return d.verifyCredFn(ctx, ms, cred)
	}
	return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNeedLogin, Message: "验证失败"}, nil
}

type httpapiFakeCatalog struct {
	defs map[int]sitesvc.Definition
}

func (c httpapiFakeCatalog) ByID(id int) (sitesvc.Definition, bool) {
	d, ok := c.defs[id]
	return d, ok
}

func (c httpapiFakeCatalog) ByKey(key string) (sitesvc.Definition, bool) {
	for _, d := range c.All() {
		if strings.EqualFold(d.Key, key) {
			return d, true
		}
	}
	return sitesvc.Definition{}, false
}

func (c httpapiFakeCatalog) ByDomain(domainOrURL string) (sitesvc.Definition, bool) {
	host := defs.NormalizeHost(domainOrURL)
	for _, d := range c.All() {
		for _, u := range append(append([]string(nil), d.URLs...), d.LegacyURLs...) {
			if defs.NormalizeHost(u) == host && host != "" {
				return d, true
			}
		}
	}
	return sitesvc.Definition{}, false
}

func (c httpapiFakeCatalog) All() []sitesvc.Definition {
	out := make([]sitesvc.Definition, 0, len(c.defs))
	for _, d := range c.defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

func (c httpapiFakeCatalog) Available() []sitesvc.Definition      { return c.All() }
func (c httpapiFakeCatalog) Invalid() []sitesvc.InvalidDefinition { return nil }

type httpapiDriverMap map[string]siteservice.Driver

func (m httpapiDriverMap) Resolve(def sitesvc.Definition) (siteservice.Driver, bool) {
	if d, ok := m[def.Key]; ok && d != nil {
		return d, true
	}
	if d, ok := m[def.Schema]; ok && d != nil {
		return d, true
	}
	if d, ok := m["*"]; ok && d != nil {
		return d, true
	}
	return nil, false
}

type testSiteSpec struct {
	ID         int
	Key        string
	Name       string
	URL        string
	Schema     string
	Public     bool
	Enabled    bool
	Searchable bool
	Driver     siteservice.Driver
	Categories []sitesvc.CategoryGroup
}

func newTestHTTPAPISiteService(t *testing.T, specs ...testSiteSpec) *siteservice.DefaultService {
	t.Helper()
	tr, err := transport.New(4, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}
	tr.SetAllowPrivateHosts(true)
	t.Cleanup(tr.CloseIdleConnections)

	catDefs := make(map[int]sitesvc.Definition, len(specs))
	drvMap := make(httpapiDriverMap, len(specs))
	settings := make([]sitesvc.UserSetting, 0, len(specs))
	for i, sp := range specs {
		id := sp.ID
		if id <= 0 {
			id = i + 1
		}
		key := sp.Key
		if key == "" {
			key = strings.ToLower(strings.ReplaceAll(sp.Name, " ", "-"))
		}
		if key == "" {
			key = "site"
		}
		schema := sp.Schema
		if schema == "" {
			schema = key
		}
		u := sp.URL
		if u == "" {
			u = "https://" + key + ".example"
		}
		catDefs[id] = sitesvc.Definition{
			ID:         id,
			Key:        key,
			Name:       sp.Name,
			Schema:     schema,
			URLs:       []string{u},
			Public:     sp.Public,
			Categories: sp.Categories,
		}
		if sp.Driver != nil {
			drvMap[key] = sp.Driver
		}
		enabled := sp.Enabled
		searchable := sp.Searchable
		if !sp.Enabled && !sp.Searchable {
			enabled = true
			searchable = true
		}
		settings = append(settings, sitesvc.UserSetting{
			SiteID:     id,
			Name:       sp.Name,
			Domain:     defs.NormalizeHost(u),
			URL:        u,
			Enabled:    enabled,
			Searchable: searchable,
		})
	}

	svc, err := siteservice.New(siteservice.Config{
		Transport: tr,
		Catalog:   httpapiFakeCatalog{defs: catDefs},
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			return settings, nil
		},
		Drivers:        drvMap,
		MaxConcurrency: 4,
		DefaultTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("siteservice.New: %v", err)
	}
	if err := svc.Reload(context.Background()); err != nil {
		t.Fatalf("svc.Reload: %v", err)
	}
	return svc
}
