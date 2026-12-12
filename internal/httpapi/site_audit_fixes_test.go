package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

type stubMediaServerSettings struct {
	snapshot mediaconfig.Snapshot
}

func (s stubMediaServerSettings) LoadMediaServers(context.Context) (mediaconfig.Snapshot, bool, error) {
	return s.snapshot, true, nil
}

func (s stubMediaServerSettings) SaveMediaServers(_ context.Context, _ []mediaconfig.Server) (mediaconfig.Snapshot, error) {
	return s.snapshot, nil
}

func TestSiteCategoriesDefaultForNexusPHPAndResourceAbsoluteEnclosure(t *testing.T) {
	sites := &siteCompatStoreFake{
		sites: map[int]database.Site{
			3: {ID: 3, Name: "ZMPT", Domain: "zmpt.cc", URL: "https://zmpt.cc", Adapter: "nexusphp", Enabled: true},
		},
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}

	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 3, Key: "zmpt", Name: "ZMPT", URL: "https://zmpt.cc", Schema: "nexusphp",
		Categories: []sitesvc.CategoryGroup{{
			Name:    "类型",
			Options: []sitesvc.CategoryOption{{ID: "movie", Name: "电影"}, {ID: "tv", Name: "电视剧"}},
		}},
		Driver: &httpapiFakeDriver{
			searchFn: func(_ context.Context, ms sitesvc.MergedSite, _ string, _ string, _ []string, _ int) (sitesvc.SiteResult, error) {
				return sitesvc.SiteResult{
					SiteID: ms.Def.ID,
					Site:   ms.EffectiveName(),
					Status: sitesvc.StatusOK,
					Resources: []sitesvc.Resource{
						{
							SiteID:      3,
							Site:        "ZMPT",
							Title:       "The.Odyssey.2026.2160p",
							DownloadID:  "dl-1",
							Category:    "电影 / Movies",
							SizeBytes:   1024,
							PublishedAt: time.Date(2026, 12, 10, 0, 4, 14, 0, shanghai),
						},
						{
							SiteID:     3,
							Site:       "ZMPT",
							Title:      "Live.in.This.Moment.S01E15",
							DownloadID: "dl-2",
							Category:   "电视剧 / TV Series",
							SizeBytes:  2048,
						},
					},
				}, nil
			},
		},
	})

	deps := Dependencies{
		Sites:       sites,
		SiteCatalog: siteCatalogFake{supported: true, categories: nil},
		SiteService: siteSvc,
	}
	deps.Config.Location = shanghai

	catRec := httptest.NewRecorder()
	deps.siteCategories(catRec, siteParamRequest(http.MethodGet, "/api/v1/site/category/3", "site_id", "3", ""))
	if catRec.Code != http.StatusOK {
		t.Fatalf("siteCategories status = %d", catRec.Code)
	}
	var cats []map[string]any
	if err := json.Unmarshal(catRec.Body.Bytes(), &cats); err != nil {
		t.Fatalf("decode categories: %v", err)
	}
	if len(cats) == 0 || cats[0]["id"] != "movie" {
		t.Fatalf("expected default nexusphp categories, got %#v", cats)
	}

	resReq := siteParamRequest(http.MethodGet, "http://localhost:3000/api/v1/site/resource/3?cat=movie", "site_id", "3", "")
	resReq.Host = "localhost:3000"
	resRec := httptest.NewRecorder()
	deps.siteResources(resRec, resReq)
	if resRec.Code != http.StatusOK {
		t.Fatalf("siteResources status = %d body=%s", resRec.Code, resRec.Body.String())
	}
	var items []map[string]any
	if err := json.Unmarshal(resRec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode siteResources: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 movie resource after category filter, got %d: %#v", len(items), items)
	}
	enc, _ := items[0]["enclosure"].(string)
	if !strings.HasPrefix(enc, "http://localhost:3000/api/v1/resource/download/3/") {
		t.Fatalf("enclosure must start with http://localhost:3000 for SiteResourceDialog, got %q", enc)
	}
	if pub, _ := items[0]["pubdate"].(string); pub != "2026-12-10 00:04:14" {
		t.Fatalf("pubdate = %q, want 2026-12-10 00:04:14", pub)
	}

	dlReq := httptest.NewRequest(http.MethodPost, "http://localhost:3000/api/v1/download/", nil)
	dlReq.Host = "localhost:3000"
	normalized := normalizeSameHostEnclosure(dlReq, enc)
	if siteID, locator, parseErr := parseDownloadEnclosure(normalized); parseErr != nil || siteID != 3 || locator != "dl-1" {
		t.Fatalf("same-host absolute enclosure failed download check: norm=%q site=%d loc=%q err=%v", normalized, siteID, locator, parseErr)
	}
	evil := normalizeSameHostEnclosure(dlReq, "https://evil.example.com/api/v1/resource/download/3/dl-1")
	if _, _, parseErr := parseDownloadEnclosure(evil); parseErr == nil {
		t.Fatalf("cross-host enclosure must be rejected: %q", evil)
	}
}

func TestSystemImageWhitelistsConfiguredMediaServerHost(t *testing.T) {
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 10, G: 120, B: 220, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBuf.Bytes())
	}))
	defer embySrv.Close()

	deps := Dependencies{
		MediaServerSettings: stubMediaServerSettings{
			snapshot: mediaconfig.Snapshot{
				Servers: []mediaconfig.Server{
					{
						ID:      "srv-1",
						Name:    "LocalEmby",
						Type:    "emby",
						Enabled: true,
						Config:  mediaconfig.Config{Host: embySrv.URL},
					},
				},
			},
		},
	}

	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/img/0?imgurl="+embySrv.URL+"/Items/3/Images/Primary&cache=false", nil)
	okRec := httptest.NewRecorder()
	deps.systemImageProxy(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("configured media server image status = %d body=%s", okRec.Code, okRec.Body.String())
	}

	blockedReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/img/0?imgurl=http://127.0.0.1:65531/Items/3/Images/Primary&cache=false", nil)
	blockedRec := httptest.NewRecorder()
	deps.systemImageProxy(blockedRec, blockedReq)
	if blockedRec.Code != http.StatusOK || strings.TrimSpace(blockedRec.Body.String()) != "null" {
		t.Fatalf("unconfigured internal host = (%d, %q), want (200, null)", blockedRec.Code, blockedRec.Body.String())
	}
}

func TestNewTransferHistoryItemInLocationConvertsUTC(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	entry := database.TransferHistoryEntry{
		TitleYear: "此刻的生活 (2026)",
		CreatedAt: time.Date(2026, 12, 9, 14, 41, 38, 0, time.UTC),
	}
	got := newTransferHistoryItemInLocation(entry, 1, shanghai)
	if got.Date != "2026-12-09 22:41:38" {
		t.Fatalf("Date = %q, want 2026-12-09 22:41:38", got.Date)
	}
}

func TestNewTransferHistoryItemInfersYearFromTargetPath(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	entry := database.TransferHistoryEntry{
		TitleYear:  "奥德赛",
		SourcePath: "/downloads/2001.A.Space.Odyssey.1968.2160p.mp4",
		TargetPath: "/media/电影/奥德赛 (1968)/奥德赛 (1968) - 2160p.mp4",
		CreatedAt:  time.Date(2026, 12, 9, 17, 23, 38, 0, time.UTC),
	}
	got := newTransferHistoryItemInLocation(entry, 488954859, shanghai)
	if got.Title != "奥德赛" || got.Year != "1968" {
		t.Fatalf("Title=%q Year=%q, want 奥德赛 / 1968", got.Title, got.Year)
	}
	if got.Date != "2026-12-10 01:23:38" {
		t.Fatalf("Date = %q, want 2026-12-10 01:23:38", got.Date)
	}
}

func TestSiteViewDefaultsPositivePriorityAndUserAgentFallback(t *testing.T) {
	site := database.Site{
		ID:      3,
		Name:    "ZMPT",
		URL:     "https://zmpt.cc/",
		Adapter: "nexusphp",
		Enabled: true,
		Config: map[string]any{
			"pri":        0,
			"user_agent": "Mozilla/5.0 (Test)",
		},
	}
	view := siteView(site)
	if view["pri"] != 1 {
		t.Fatalf("pri = %#v, want 1 so SiteAddEditDialog requiredValidator passes", view["pri"])
	}
	if view["ua"] != "Mozilla/5.0 (Test)" {
		t.Fatalf("ua = %#v, want fallback from user_agent", view["ua"])
	}

	newUA := "Mozilla/5.0 (Updated)"
	applySiteConfigFields(site.Config, siteRequest{UA: &newUA})
	if site.Config["ua"] != newUA || site.Config["user_agent"] != newUA {
		t.Fatalf("updated ua did not sync legacy user_agent: %#v", site.Config)
	}
	emptyUA := ""
	applySiteConfigFields(site.Config, siteRequest{UA: &emptyUA})
	if _, hasUA := site.Config["ua"]; hasUA {
		t.Fatalf("expected ua cleared: %#v", site.Config)
	}
	if _, hasLegacy := site.Config["user_agent"]; hasLegacy {
		t.Fatalf("expected legacy user_agent cleared: %#v", site.Config)
	}
}

func TestNormalizeBangumiImagesDropsEmptyObject(t *testing.T) {
	empty := map[string]any{"grid": "", "large": "  ", "medium": "", "small": ""}
	if got := normalizeBangumiImages(empty); got != nil {
		t.Fatalf("empty bangumi images = %#v, want nil for PersonCard fallback icon", got)
	}
	valid := map[string]any{"grid": "", "medium": "https://lain.bgm.tv/pic/crt/m/1.jpg"}
	if got := normalizeBangumiImages(valid); got == nil {
		t.Fatal("valid bangumi images must be preserved")
	}
}

func TestDoubanV2MediaInfoProjectsFrontendContractShapes(t *testing.T) {
	info := v2MediaInfo(metadata.Media{
		Source:              "douban",
		ID:                  "36778103",
		Type:                "movie",
		Title:               "示例豆瓣片",
		Year:                2024,
		ReleaseDate:         "2024-05-01",
		Runtime:             128,
		Genres:              []string{"剧情", "悬疑"},
		ProductionCountries: []string{"法国", "中国大陆"},
		Directors: []metadata.MediaPerson{{
			Source:      "douban",
			ID:          "1009531",
			Name:        "某导演",
			Character:   "导演",
			ProfilePath: "https://img.test/d.jpg",
		}},
		Actors: []metadata.MediaPerson{{
			Source:      "douban",
			ID:          "1025175",
			Name:        "某演员",
			Character:   "饰 主角",
			ProfilePath: "https://img.test/a.jpg",
		}},
	}, 0)

	if info["runtime"] != 128 || info["release_date"] != "2024-05-01" {
		t.Fatalf("runtime/release_date = %#v / %#v", info["runtime"], info["release_date"])
	}
	countries, ok := info["production_countries"].([]any)
	if !ok || len(countries) != 2 || countries[0].(map[string]any)["name"] != "法国" {
		t.Fatalf("production_countries must be {name} objects: %#v", info["production_countries"])
	}
	directors, ok := info["directors"].([]any)
	if !ok || len(directors) != 1 {
		t.Fatalf("directors = %#v", info["directors"])
	}
	dirObj := directors[0].(map[string]any)
	roles, ok := dirObj["roles"].([]string)
	if !ok || len(roles) == 0 || roles[0] != "导演" {
		t.Fatalf("director roles must be non-empty slice for roles.join: %#v", dirObj["roles"])
	}
	if dirObj["url"] != "https://movie.douban.com/celebrity/1009531/" {
		t.Fatalf("director url = %#v", dirObj["url"])
	}
}

func TestStorageListReturnsVirtualRootSlashesForFileManager(t *testing.T) {
	deps, root := storageTestDeps(t)
	mustMkdir := filepath.Join(root, "media", "电影")
	if err := os.MkdirAll(mustMkdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mustMkdir, "奥德赛 (1968).mp4"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	deps.storageList(rec, storageRequest(http.MethodPost, `{"storage":"local","path":"/media/"}`, "sort=name"))
	if rec.Code != http.StatusOK {
		t.Fatalf("storageList(/media/) status=%d body=%s", rec.Code, rec.Body.String())
	}
	var dirs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &dirs); err != nil {
		t.Fatal(err)
	}
	wantDirPath := filepath.ToSlash(filepath.Join(root, "media", "电影")) + "/"
	if len(dirs) != 1 || dirs[0]["path"] != wantDirPath {
		t.Fatalf("dir path must be full server path with trailing slash, got %#v, want %q", dirs, wantDirPath)
	}
	if extVal, hasExt := dirs[0]["extension"]; !hasExt || extVal != nil {
		t.Fatalf("dir extension must be JSON null, got has=%v val=%#v", hasExt, extVal)
	}

	fileReqBody, _ := json.Marshal(map[string]any{"storage": "local", "path": wantDirPath})
	fileRec := httptest.NewRecorder()
	deps.storageList(fileRec, storageRequest(http.MethodPost, string(fileReqBody), "sort=name"))
	var files []map[string]any
	if err := json.Unmarshal(fileRec.Body.Bytes(), &files); err != nil {
		t.Fatal(err)
	}
	wantFilePath := filepath.ToSlash(filepath.Join(root, "media", "电影", "奥德赛 (1968).mp4"))
	if len(files) != 1 || files[0]["path"] != wantFilePath {
		t.Fatalf("file path must be full server path without trailing slash, got %#v, want %q", files, wantFilePath)
	}
}

func TestCleanTorrentCacheDescriptionStripsNexusPHPHTML(t *testing.T) {
	rawHTML := `<img style="max-width: 100%" src="https://img9.doubanio.com/p1.jpg" /><br />◎译　　名　2001太空漫游 / 奥德赛<br />◎片　　名　2001: A Space Odyssey<br />◎年　　代　1968`
	got := cleanTorrentCacheDescription(rawHTML)
	if strings.Contains(got, "<img") || strings.Contains(got, "<br") {
		t.Fatalf("HTML tags leaked into description: %q", got)
	}
	if !strings.Contains(got, "2001太空漫游") || !strings.Contains(got, "2001: A Space Odyssey") {
		t.Fatalf("expected cleaned lines in description, got %q", got)
	}
	if plain := cleanTorrentCacheDescription("沙丘2"); plain != "沙丘2" {
		t.Fatalf("plain subtitle mutated: %q", plain)
	}
}

func TestNotificationSwitchesNormalizeForV2DialogAndMatcher(t *testing.T) {
	if !notificationconfig.SwitchMatches([]string{"智能体"}, "agent") {
		t.Fatal("SwitchMatches must match V2 frontend label 智能体 to agent")
	}
	if !notificationconfig.SwitchMatches([]string{"其它"}, "other") {
		t.Fatal("SwitchMatches must match V2 frontend label 其它 to other")
	}

	store := &notificationSettingStoreFake{
		found: true,
		value: json.RawMessage(`[{"name":"TG","type":"telegram","enabled":true,"config":{},"switchs":["search","download","subscribe","site","mediaserver","plugin","agent","system"]}]`),
	}
	handler, accessToken := newNotificationSettingTestRouter(t, store, nil)
	rec := performNotificationRequest(handler, http.MethodGet, "/api/v1/system/setting/Notifications", "", accessToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			Value []struct {
				Switchs []string `json:"switchs"`
			} `json:"value"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(resp.Data.Value[0].Switchs, ",")
	want := "其它,资源下载,订阅,站点,媒体服务器,插件,智能体"
	if got != want {
		t.Fatalf("normalized switchs = %q, want %q", got, want)
	}
}

type stubWorkflowServiceForUpdate struct {
	WorkflowService
	existing workflow.Workflow
	saved    workflow.Workflow
}

func (s *stubWorkflowServiceForUpdate) GetWorkflow(_ context.Context, id int) (workflow.Workflow, bool, error) {
	if s.existing.ID == id {
		return s.existing, true, nil
	}
	return workflow.Workflow{}, false, nil
}

func (s *stubWorkflowServiceForUpdate) UpdateWorkflow(_ context.Context, wf workflow.Workflow) (bool, error) {
	s.saved = wf
	return true, nil
}

func TestUpdateWorkflowPreservesExistingLastTimeAndState(t *testing.T) {
	svc := &stubWorkflowServiceForUpdate{
		existing: workflow.Workflow{
			ID:       1,
			Name:     "最新电影订阅",
			State:    workflow.StateFailed,
			AddTime:  "2026-12-08 21:43:29",
			LastTime: "2026-12-10 01:08:11",
		},
	}
	deps := Dependencies{Workflows: svc}
	req := siteParamRequest(http.MethodPut, "/api/v1/workflow/1", "workflow_id", "1", `{"id":1,"name":"最新电影订阅-改","trigger_type":"timer","timer":"0 */6 * * *"}`)
	rec := httptest.NewRecorder()
	deps.updateWorkflow(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if svc.saved.LastTime != "2026-12-10 01:08:11" || svc.saved.State != workflow.StateFailed || svc.saved.AddTime != "2026-12-08 21:43:29" {
		t.Fatalf("updateWorkflow wiped runtime timestamps/state: %+v", svc.saved)
	}
}

func TestRewriteContainerBrowserURLReplacesDockerServiceHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://localhost:3000/api/v1/mediaserver/play/90", nil)
	req.Host = "localhost:3000"

	got := rewriteContainerBrowserURL("http://emby:8096/web/index.html#!/item?id=90", req)
	if got != "http://localhost:8096/web/index.html#!/item?id=90" {
		t.Fatalf("rewritten localhost link = %q", got)
	}

	lanReq := httptest.NewRequest(http.MethodGet, "http://192.168.50.10:3000/api/v1/mediaserver/latest", nil)
	lanReq.Host = "192.168.50.10:3000"
	gotLAN := rewriteContainerBrowserURL("http://jellyfin:8096/web/index.html#!/details?id=9", lanReq)
	if gotLAN != "http://192.168.50.10:8096/web/index.html#!/details?id=9" {
		t.Fatalf("rewritten LAN link = %q", gotLAN)
	}

	customPlayHost := "https://emby.mydomain.example:8443/web/index.html#!/item?id=90"
	if preserved := rewriteContainerBrowserURL(customPlayHost, req); preserved != customPlayHost {
		t.Fatalf("configured FQDN play_host must not be modified: %q", preserved)
	}
}

func TestUnsetArraySettingsAndDefaultIndexerSites(t *testing.T) {
	deps := Dependencies{
		Sites: &siteStoreBranchFake{
			sites: map[int]database.Site{
				3: {ID: 3, Name: "ZMPT", Enabled: true},
				4: {ID: 4, Name: "DisabledPT", Enabled: false},
			},
		},
	}

	pubRec := httptest.NewRecorder()
	deps.publicSetting(pubRec, publicSettingRequest("IndexerSites"))
	if pubRec.Code != http.StatusOK || !strings.Contains(pubRec.Body.String(), `"value":[3]`) {
		t.Fatalf("publicSetting(IndexerSites) = %d %s, want [3]", pubRec.Code, pubRec.Body.String())
	}

	for _, key := range []string{"CustomFilterRules", "CustomIdentifiers", "EpisodeFormatRuleTable", "UserFilterRuleGroups"} {
		defVal := defaultUnsetSystemSettingValue(key, false)
		norm := deps.normalizeLoadedSettingValue(key, defVal, false)
		slice, ok := norm.([]any)
		if !ok || len(slice) != 0 {
			t.Fatalf("key %s normalized unset value = %#v, want empty slice", key, norm)
		}
	}
}

func TestAPITokenHotUpdateAndExternalAPIKeyModes(t *testing.T) {
	cfg := config.Config{
		APIToken:          "initial-token-111",
		BootstrapUsername: "admin",
		ConfigDir:         t.TempDir(),
		FrontendDir:       t.TempDir(),
		MaxRequestBody:    1 << 20,
	}
	envSettings := config.NewEnvironmentSettings(cfg, nil)
	kv := &memorySettingsKV{}
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	authService := auth.NewService(nil, "api-audit-jwt-secret", "api-audit-res-secret", time.Hour)
	adminJWT := accessTokenForTest(t, authService, adminUser)

	router := NewRouter(Dependencies{
		Config:              cfg,
		EnvironmentSettings: envSettings,
		UserConfigs:         kv,
		Users:               staticUserLookup{users: map[int64]auth.User{1: adminUser}},
		Auth:                authService,
	})

	// 1. Both *2 and protected /api/v1 & /api/v2 routes accept X-API-KEY, ?apikey=, Bearer API_TOKEN, and trailing slashes
	cases := []struct {
		name   string
		path   string
		header string
		hval   string
	}{
		{"stat2 query apikey + trailing slash", "/api/v1/dashboard/statistic2/?apikey=initial-token-111", "", ""},
		{"stat2 X-API-KEY", "/api/v1/dashboard/statistic2", "X-API-KEY", "initial-token-111"},
		{"protected v1 X-API-KEY + trailing slash", "/api/v1/system/ping/", "X-API-KEY", "initial-token-111"},
		{"protected v2 query apikey", "/api/v2/system/ping?apikey=initial-token-111", "", ""},
		{"protected v1 Bearer API_TOKEN", "/api/v1/dashboard/statistic", "Authorization", "Bearer initial-token-111"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.header != "" {
			req.Header.Set(tc.header, tc.hval)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// Wrong X-API-KEY on protected route returns 401 (aligned with V2 verify_apikey)
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/ping", nil)
	badReq.Header.Set("X-API-KEY", "wrong-token")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong X-API-KEY status = %d, want 401", badRec.Code)
	}

	// 2. Rotate API_TOKEN via POST /api/v1/system/env and verify immediate hot effect
	rotateReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/env", strings.NewReader(`{"API_TOKEN":"rotated-token-222"}`))
	rotateReq.Header.Set("Authorization", "Bearer "+adminJWT)
	rotateReq.Header.Set("Content-Type", "application/json")
	rotateRec := httptest.NewRecorder()
	router.ServeHTTP(rotateRec, rotateReq)
	if rotateRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/system/env status = %d body=%s", rotateRec.Code, rotateRec.Body.String())
	}

	var savedToken string
	if found, err := kv.GetSetting(context.Background(), "API_TOKEN", &savedToken); err != nil || !found || savedToken != "rotated-token-222" {
		t.Fatalf("mirrored API_TOKEN = %q (found=%v, err=%v)", savedToken, found, err)
	}

	oldRec := httptest.NewRecorder()
	router.ServeHTTP(oldRec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/statistic2?token=initial-token-111", nil))
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("stale API_TOKEN should be rejected with 401 after rotation, got %d", oldRec.Code)
	}

	newReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/ping", nil)
	newReq.Header.Set("X-API-KEY", "rotated-token-222")
	newRec := httptest.NewRecorder()
	router.ServeHTTP(newRec, newReq)
	if newRec.Code != http.StatusOK {
		t.Fatalf("rotated X-API-KEY should immediately succeed, got %d %s", newRec.Code, newRec.Body.String())
	}
}

func TestResourceCookieSSERoutesForProgressAndSubtitles(t *testing.T) {
	authService := auth.NewService(nil, "sse-jwt-secret", "sse-resource-secret", time.Hour)
	resToken, err := authService.ResourceToken(auth.User{ID: 7, Username: "alice", SuperUser: false}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(Dependencies{
		Config: config.Config{MaxRequestBody: 1 << 20, FrontendDir: t.TempDir()},
		Auth:   authService,
	})

	// Unauthenticated EventSource must be rejected with 403
	unauthRec := httptest.NewRecorder()
	router.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/system/progress/batchrename", nil))
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("unauthed /system/progress status = %d, want 403", unauthRec.Code)
	}

	// Browser EventSource carrying only MoviePilot resource cookie (and non-admin user) must succeed
	for _, ssePath := range []string{
		"/api/v1/system/progress/batchrename",
		"/api/v1/search/subtitle/title/stream?keyword=Inception",
	} {
		ctx, cancel := context.WithCancel(context.Background())
		rec := &cancelOnFlushRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
		req := httptest.NewRequest(http.MethodGet, ssePath, nil).WithContext(ctx)
		req.Header.Set("Accept", "text/event-stream")
		req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: resToken})
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("SSE %s with resource cookie = %d %s", ssePath, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
			t.Fatalf("SSE %s Content-Type = %q, want text/event-stream", ssePath, ct)
		}
		if ssePath == "/api/v1/system/progress/batchrename" && !strings.Contains(rec.Body.String(), "data: null\n\n") {
			t.Fatalf("idle SSE /system/progress body = %q, want data: null", rec.Body.String())
		}
	}
}

func TestVueFederationPluginFormAndSaveRoundTrip(t *testing.T) {
	ctx := context.Background()
	storedCfg := map[string]any{
		"global":    map[string]any{"enabled": true, "notify": false, "username": "自动订阅助手"},
		"providers": map[string]any{"douban": map[string]any{"enabled": false, "cron": "0 8 * * *"}},
	}
	reg := newPluginHTTPRegistry(t, pluginengine.Services{
		AutoSubscribeHandler: func(_ context.Context, req pluginengine.APIRequest) (pluginengine.APIResponse, error) {
			switch {
			case req.Method == http.MethodGet && req.Endpoint == "config":
				return pluginengine.APIResponse{Status: 200, Data: map[string]any{"config": storedCfg}}, nil
			case req.Method == http.MethodPost && req.Endpoint == "config":
				storedCfg = req.Body
				return pluginengine.APIResponse{Status: 200, Data: map[string]any{"code": 0, "message": "保存成功"}}, nil
			default:
				return pluginengine.APIResponse{Status: 200, Data: map[string]any{}}, nil
			}
		},
	})
	if err := reg.Install(ctx, pluginengine.PluginAutoSubscribe); err != nil {
		t.Fatal(err)
	}
	if err := reg.Enable(ctx, pluginengine.PluginAutoSubscribe); err != nil {
		t.Fatal(err)
	}

	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	authService := auth.NewService(nil, "vue-plugin-jwt", "vue-plugin-res", time.Hour)
	adminToken := accessTokenForTest(t, authService, adminUser)
	router := NewRouter(Dependencies{
		Config:      config.Config{MaxRequestBody: 1 << 20, FrontendDir: t.TempDir()},
		Plugins:     reg,
		Auth:        authService,
		Users:       staticUserLookup{users: map[int64]auth.User{1: adminUser}},
		UserConfigs: &memoryUserConfigStore{values: make(map[string]any)},
	})

	// 1. GET /api/v1/plugin/form/AutomaticSubscriptionAssistant hydrates model.global & model.providers
	formReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/form/AutomaticSubscriptionAssistant", nil)
	formReq.Header.Set("Authorization", "Bearer "+adminToken)
	formRec := httptest.NewRecorder()
	router.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusOK {
		t.Fatalf("GET plugin/form status = %d body=%s", formRec.Code, formRec.Body.String())
	}
	var formPayload struct {
		RenderMode string         `json:"render_mode"`
		Model      map[string]any `json:"model"`
	}
	if err := json.Unmarshal(formRec.Body.Bytes(), &formPayload); err != nil {
		t.Fatal(err)
	}
	if formPayload.RenderMode != "vue" || formPayload.Model["providers"] == nil || formPayload.Model["global"] == nil {
		t.Fatalf("vue plugin form missing global/providers: %+v", formPayload)
	}

	// 2. PUT /api/v1/plugin/auto_subscribe with global.enabled=false syncs plugin Enabled=false while keeping remote & form accessible
	saveBody := `{"global":{"enabled":false,"notify":true,"username":"测试助手"},"providers":{"douban":{"enabled":true,"cron":"0 9 * * *"}}}`
	saveReq := httptest.NewRequest(http.MethodPut, "/api/v1/plugin/auto_subscribe", strings.NewReader(saveBody))
	saveReq.Header.Set("Authorization", "Bearer "+adminToken)
	saveReq.Header.Set("Content-Type", "application/json")
	saveRec := httptest.NewRecorder()
	router.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK || !strings.Contains(saveRec.Body.String(), `"success":true`) {
		t.Fatalf("PUT plugin/auto_subscribe = %d %s", saveRec.Code, saveRec.Body.String())
	}

	snap, err := reg.Get(pluginengine.PluginAutoSubscribe)
	if err != nil || snap.Enabled {
		t.Fatalf("expected global.enabled=false to disable plugin running state, got Enabled=%v err=%v", snap.Enabled, err)
	}

	// Installed but paused Vue plugin must remain in /plugin/remotes and preserve saved config on next /plugin/form read
	remRec := httptest.NewRecorder()
	router.ServeHTTP(remRec, httptest.NewRequest(http.MethodGet, "/api/v1/plugin/remotes?token=moviepilot", nil))
	if remRec.Code != http.StatusOK || !strings.Contains(remRec.Body.String(), "auto_subscribe") {
		t.Fatalf("paused Vue plugin missing from /plugin/remotes: %d %s", remRec.Code, remRec.Body.String())
	}

	reopenReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/form/auto_subscribe", nil)
	reopenReq.Header.Set("Authorization", "Bearer "+adminToken)
	reopenRec := httptest.NewRecorder()
	router.ServeHTTP(reopenRec, reopenReq)
	if reopenRec.Code != http.StatusOK || !strings.Contains(reopenRec.Body.String(), `"测试助手"`) || !strings.Contains(reopenRec.Body.String(), `"enabled":false`) {
		t.Fatalf("reopened Vue plugin form lost saved settings: %d %s", reopenRec.Code, reopenRec.Body.String())
	}
}
