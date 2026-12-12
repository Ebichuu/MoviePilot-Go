package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

func TestCustomWordsReleaseGroupsCustomizationAndSearchFilterRulesEndToEnd(t *testing.T) {
	t.Parallel()

	authService := auth.NewService(nil, "custom-words-jwt-secret", "custom-words-resource-secret", time.Hour)
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	token := accessTokenForTest(t, authService, adminUser)
	store := &memoryUserConfigStore{values: make(map[string]any)}
	metaCoord, err := metadata.NewCoordinator([]metadata.Provider{staticRecognizeProvider{
		matches: []metadata.Media{{
			Source: "themoviedb", ID: "30983", Type: "tv", Title: "名侦探柯南",
		}},
	}}, metadata.Options{
		RequestTimeout: time.Second, CacheTTL: time.Hour, MaxResults: 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	zero := 0.0
	one := 1.0
	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 1, Key: "mteam", Name: "MTeam",
		Driver: &httpapiFakeDriver{
			searchFn: func(_ context.Context, ms sitesvc.MergedSite, _ string, _ string, _ []string, _ int) (sitesvc.SiteResult, error) {
				return sitesvc.SiteResult{
					SiteID: ms.Def.ID,
					Site:   ms.EffectiveName(),
					Status: sitesvc.StatusOK,
					Resources: []sitesvc.Resource{
						{
							SiteID:               1,
							Site:                 "MTeam",
							Title:                "[喵萌奶茶屋] 葬送的芙莉莲 [01][1080p][CHS&CHT&JPN].mkv",
							DownloadID:           "non-gz",
							Seeders:              99,
							Labels:               []string{"中字"},
							DownloadVolumeFactor: &zero,
							UploadVolumeFactor:   &one,
						},
						{
							SiteID:               1,
							Site:                 "MTeam",
							Title:                "[SBSUB][CONAN][1150][1080P][CHS_JP](1234ABCD).mp4",
							DownloadID:           "gz-hit",
							Seeders:              15,
							Labels:               []string{"官方", "中字"},
							DownloadVolumeFactor: &zero,
							UploadVolumeFactor:   &one,
						},
					},
				}, nil
			},
		},
	})
	handler := NewRouter(Dependencies{
		Config:      config.Config{MaxRequestBody: 1 << 20},
		Auth:        authService,
		Users:       fakeUserLookup{user: adminUser},
		UserConfigs: store,
		Metadata:    metaCoord,
		SiteService: siteSvc,
	})

	doGet := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	saveSetting := func(key string, payload any) {
		t.Helper()
		raw, mErr := json.Marshal(payload)
		if mErr != nil {
			t.Fatal(mErr)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/system/setting/"+key, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/system/setting/%s code=%d body=%s", key, rec.Code, rec.Body.String())
		}
	}

	saveSetting("CustomIdentifiers", []string{
		"(?<=\\[SBSUB\\]\\[)CONAN(?=\\]) => 名侦探柯南\r",
		"\\([0-9A-Fa-f]{8}\\)\r",
		"(?i)\\[(CHS|SC|GB)_?(JP|JPN)\\] => [简日双语]\r",
		"(?i)\\[(CHS|SC|GB)&?(CHT|TC|BIG5)&?(JP|JPN)\\] => [简繁日内封]\r",
	})
	saveSetting("CustomReleaseGroups", []string{"喵萌奶茶屋\r", "VCB-Studio\r"})
	saveSetting("Customization", []string{"\\b(简繁日内封|简日双语)\\b\r"})
	saveSetting("CustomFilterRules", []subscription.V2CustomFilterRule{
		{ID: "DVP8", Name: "DVP8", Include: "(?i)(DoVi|DV)(?!.*HDR)\r"},
	})
	saveSetting("UserFilterRuleGroups", []subscription.V2FilterRuleGroup{
		{Name: "官种优先", RuleString: "GZ > !GZ"},
		{Name: "DVP8测试", RuleString: "DVP8"},
	})
	saveSetting("SearchFilterRuleGroups", []string{"官种优先"})

	// 1. 验证保存后的 CustomIdentifiers 已清洗末尾 \r
	getRec := doGet("/api/v1/system/setting/CustomIdentifiers")
	if bytes.Contains(getRec.Body.Bytes(), []byte(`\r`)) {
		t.Fatalf("GET CustomIdentifiers still contains \\r: %s", getRec.Body.String())
	}

	// 2. 验证 /media/recognize 应用全局识别词、制作组与占位符
	recRes := doGet("/api/v1/media/recognize?title=" + url.QueryEscape("[SBSUB][CONAN][1150][1080P][CHS_JP](1234ABCD).mp4"))
	if recRes.Code != http.StatusOK {
		t.Fatalf("recognize status=%d body=%s", recRes.Code, recRes.Body.String())
	}
	var recPayload map[string]any
	if err := json.Unmarshal(recRes.Body.Bytes(), &recPayload); err != nil {
		t.Fatal(err)
	}
	metaInfo, _ := recPayload["meta_info"].(map[string]any)
	if len(metaInfo) != 34 || metaInfo["cn_name"] != "名侦探柯南" || metaInfo["season_episode"] != "S01 E1150" || metaInfo["resource_team"] != "SBSUB" {
		t.Fatalf("unexpected recognize meta_info: %#v", metaInfo)
	}

	// 3. 验证 /transfer/name 支持 {{releaseGroup}} 与 {{customization}} 占位符渲染
	tnRes := doGet(
		"/api/v1/transfer/name?filename=" + url.QueryEscape("[喵萌奶茶屋] 葬送的芙莉莲 [01][1080p][CHS&CHT&JPN].mkv") +
			"&template=" + url.QueryEscape("{{title}} - {{season_episode}}{% if customization %} [{{customization}}]{% endif %}{% if releaseGroup %}-{{releaseGroup}}{% endif %}{{fileExt}}"),
	)
	var tnPayload struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(tnRes.Body.Bytes(), &tnPayload); err != nil {
		t.Fatal(err)
	}
	if !tnPayload.Success || tnPayload.Data["name"] != "葬送的芙莉莲 - S01E01 [简繁日内封]-喵萌奶茶屋.mkv" {
		t.Fatalf("unexpected transfer/name payload: %#v (raw=%s)", tnPayload, tnRes.Body.String())
	}

	// 4. 验证 /system/ruletest 支持负向前瞻 (?!.*HDR)
	rtHitRes := doGet("/api/v1/system/ruletest?title=" + url.QueryEscape("Dune.Part.Two.2024.2160p.WEB-DL.DoVi.H265.mkv") + "&rulegroup_name=" + url.QueryEscape("DVP8测试"))
	var rtHit struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rtHitRes.Body.Bytes(), &rtHit); err != nil {
		t.Fatal(err)
	}
	if !rtHit.Success || rtHit.Data["matched"] != true {
		t.Fatalf("expected DVP8 negative lookahead to match DoVi without HDR: %s", rtHitRes.Body.String())
	}

	// 5. 验证 /search/title 应用 SearchFilterRuleGroups 并按 pri_order 降序排列
	searchRes := doGet("/api/v1/search/title?keyword=test")
	var searchPayload struct {
		Success bool             `json:"success"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(searchRes.Body.Bytes(), &searchPayload); err != nil {
		t.Fatal(err)
	}
	if !searchPayload.Success || len(searchPayload.Data) != 2 {
		t.Fatalf("unexpected search payload: %s", searchRes.Body.String())
	}
	firstTorrent, _ := searchPayload.Data[0]["torrent_info"].(map[string]any)
	secondTorrent, _ := searchPayload.Data[1]["torrent_info"].(map[string]any)
	if firstTorrent["pri_order"] != float64(100) || secondTorrent["pri_order"] != float64(99) {
		t.Fatalf("expected pri_order [100, 99], got [%v, %v]", firstTorrent["pri_order"], secondTorrent["pri_order"])
	}
	secondMeta, _ := searchPayload.Data[1]["meta_info"].(map[string]any)
	if len(secondMeta) != 34 || secondMeta["resource_team"] != "喵萌奶茶屋" {
		t.Fatalf("expected custom release_group in 34-key search meta_info, got: %#v", secondMeta)
	}
}

type staticRecognizeProvider struct {
	matches []metadata.Media
}

func (staticRecognizeProvider) Name() string { return "themoviedb" }

func (p staticRecognizeProvider) Search(context.Context, string) ([]metadata.Media, error) {
	return p.matches, nil
}

func (p staticRecognizeProvider) Detail(_ context.Context, id string) (metadata.Media, error) {
	for _, item := range p.matches {
		if item.ID == id {
			return item, nil
		}
	}
	return metadata.Media{}, nil
}
