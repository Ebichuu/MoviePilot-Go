package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
)

func TestSiteRequestAcceptsBooleanProxyAndRender(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/site", strings.NewReader(`{
		"name":"Fixture",
		"url":"https://fixture.example",
		"adapter":"declarative",
		"proxy":true,
		"render":false
	}`))

	input, err := decodeSiteRequest(request)
	if err != nil {
		t.Fatalf("boolean proxy/render should be accepted: %v", err)
	}
	site, err := input.toSite(true, database.Site{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if site.Config["proxy"] != 1 || site.Config["render"] != 0 {
		t.Fatalf("boolean proxy/render were not normalized to V2 integer flags: %#v", site.Config)
	}
}

func TestNormalizedSiteDomainCanonicalizesHost(t *testing.T) {
	if got := normalizedSiteDomain("https://Example.COM:443/path"); got != "example.com" {
		t.Fatalf("normalizedSiteDomain() = %q, want %q", got, "example.com")
	}
}

func TestSiteViewPrefersPersistedDomain(t *testing.T) {
	view := siteView(database.Site{
		ID:      7,
		Name:    "Fixture",
		Domain:  "persisted.example",
		URL:     "https://url-derived.example/path",
		Adapter: "declarative",
		Enabled: true,
	})

	if got := view["domain"]; got != "persisted.example" {
		t.Fatalf("siteView domain = %#v, want persisted domain", got)
	}
}

func TestSiteViewNormalizesBooleanFlagsFromStoredConfig(t *testing.T) {
	view := siteView(database.Site{Config: map[string]any{"proxy": true, "render": false}})
	if view["proxy"] != 1 || view["render"] != 0 {
		t.Fatalf("stored boolean flags were not normalized: %#v", view)
	}
}

func TestSiteCreatePayloadGeneratesDomain(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/site", strings.NewReader(`{
		"name":"Fixture",
		"url":"https://Example.COM:443/path",
		"adapter":"declarative"
	}`))

	input, err := decodeSiteRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	site, err := input.toSite(true, database.Site{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if site.Domain != "example.com" {
		t.Fatalf("created site domain = %q, want %q", site.Domain, "example.com")
	}
}

func TestSiteCategoryRouteReturnsStableV2Payload(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/api/v1", func(api chi.Router) {
		(Dependencies{}).registerSiteCompatibility(api)
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/site/category/7", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("site category route status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}
	var categories []map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &categories); err != nil {
		t.Fatalf("site category payload is not a V2 JSON array: %v; body=%s", err, response.Body.String())
	}
	if len(categories) != 0 {
		t.Fatalf("unsupported site category payload = %#v, want empty array", categories)
	}
}

func TestSiteAddEditAllowsDeferredCredentialsAndStringNumerics(t *testing.T) {
	store := &fakeSiteStore{sites: make(map[int]database.Site), nextID: 20}
	deps := Dependencies{
		Sites: store,
		SiteValidator: func(site database.Site) error {
			if site.Adapter == "nexusphp" && configString(site.Config, "cookie") == "" {
				return json.Unmarshal([]byte("bad"), &struct{}{}) // fallback overridden below
			}
			return nil
		},
	}
	// 模拟真实 indexer.NewNexusPHPAdapter 返回「NexusPHP 未配置 Cookie」：
	// 新增站点仅填 URL + RSS（尚未同步 CookieCloud）应允许入库。
	deps.SiteValidator = func(site database.Site) error {
		if site.Adapter == "nexusphp" && configString(site.Config, "cookie") == "" {
			return errMissingNexusCookie
		}
		return nil
	}

	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/", strings.NewReader(`{
		"id":0,
		"url":"https://pt.example.com",
		"rss":"https://pt.example.com/torrentrss.php?passkey=abc",
		"cookie":"",
		"pri":"5",
		"timeout":"25",
		"limit_interval":"60",
		"limit_count":"3",
		"limit_seconds":"10",
		"is_active":"true",
		"proxy":false,
		"render":false
	}`))
	createRec := httptest.NewRecorder()
	deps.createSite(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("createSite without cookie failed: status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	created := store.sites[21]
	if created.Config["pri"] != 5 || created.Config["timeout"] != 25 || !created.Enabled {
		t.Fatalf("unexpected created site: %#v", created)
	}

	// 写入真实 Cookie 后，模拟前端 GET /site/21（掩码 cookie:null）原样 PUT /site/ 保存：必须保留原 Cookie。
	created.Config["cookie"] = "c_secure_uid=123"
	store.sites[21] = created
	getRec := httptest.NewRecorder()
	deps.getSite(getRec, siteRouteRequest(http.MethodGet, "/api/v1/site/21", "21", ""))
	var detail map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	detail["pri"] = "2"
	detail["proxy"] = true
	putBody, _ := json.Marshal(detail)
	putRec := httptest.NewRecorder()
	deps.updateSite(putRec, httptest.NewRequest(http.MethodPut, "/api/v1/site/", strings.NewReader(string(putBody))))
	if putRec.Code != http.StatusOK {
		t.Fatalf("updateSite from masked detail failed: status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	if store.sites[21].Config["cookie"] != "c_secure_uid=123" || store.sites[21].Config["pri"] != 2 || store.sites[21].Config["proxy"] != 1 {
		t.Fatalf("masked update lost secret or fields: %#v", store.sites[21].Config)
	}
}

var errMissingNexusCookie = &siteTestErr{msg: "NexusPHP 未配置 Cookie"}

type siteTestErr struct{ msg string }

func (e *siteTestErr) Error() string { return e.msg }
