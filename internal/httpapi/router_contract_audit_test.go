package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

func TestSubscriptionFlexibleJSONDecoding(t *testing.T) {
	t.Run("createSubscription accepts VSwitch booleans, numeric strings, empty strings, and null arrays", func(t *testing.T) {
		raw := `{
			"name": "进击的巨人",
			"type": "电视剧",
			"year": 2023,
			"tmdbid": "1429",
			"doubanid": 1292052,
			"bangumiid": "",
			"anilistid": null,
			"season": "4",
			"total_episode": "28",
			"start_episode": "",
			"sites": ["1", 2, "", null],
			"filter_groups": null,
			"best_version": true,
			"best_version_full": false,
			"search_imdbid": "true",
			"vote": "9.3"
		}`
		var input subscriptionRequest
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			t.Fatalf("Unmarshal(subscriptionRequest) error = %v", err)
		}
		if input.Year != "2023" || input.TMDBID != 1429 || input.DoubanID != "1292052" {
			t.Fatalf("identity = %+v", input)
		}
		if input.Season == nil || *input.Season != 4 || input.TotalEpisode != 28 || input.StartEpisode != 0 {
			t.Fatalf("episodes = season:%v total:%d start:%d", input.Season, input.TotalEpisode, input.StartEpisode)
		}
		if len(input.Sites) != 2 || input.Sites[0] != 1 || input.Sites[1] != 2 {
			t.Fatalf("sites = %#v", input.Sites)
		}
		if input.FilterGroups == nil || len(input.FilterGroups) != 0 {
			t.Fatalf("filter_groups = %#v, want non-nil empty slice", input.FilterGroups)
		}
		if input.BestVersion != 1 || input.BestVersionFull != 0 || input.SearchIMDBID != 1 {
			t.Fatalf("flags = best:%d full:%d imdb:%d", input.BestVersion, input.BestVersionFull, input.SearchIMDBID)
		}
		if input.Vote != 9.3 {
			t.Fatalf("vote = %v, want 9.3", input.Vote)
		}
		if err := validateSubscriptionRequest(input); err != nil {
			t.Fatalf("validateSubscriptionRequest() error = %v", err)
		}
	})

	t.Run("updateSubscription accepts SubscribeEditDialog boolean flags and string/cleared episodes", func(t *testing.T) {
		raw := `{
			"id": "42",
			"name": "葬送的芙莉莲",
			"type": "电视剧",
			"year": 2023,
			"tmdbid": "209867",
			"season": "1",
			"total_episode": "28",
			"start_episode": "",
			"sites": null,
			"filter_groups": null,
			"best_version": true,
			"best_version_full": true,
			"search_imdbid": false
		}`
		input := newSubscriptionUpdateRequest()
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			t.Fatalf("Unmarshal(subscriptionUpdateRequest) error = %v", err)
		}
		if input.ID == nil || *input.ID != 42 {
			t.Fatalf("id = %v", input.ID)
		}
		if input.TotalEpisode == nil || *input.TotalEpisode != 28 {
			t.Fatalf("total_episode = %v, want 28", input.TotalEpisode)
		}
		if input.StartEpisode != nil {
			t.Fatalf("cleared start_episode = %v, want nil", input.StartEpisode)
		}
		if input.BestVersion == nil || *input.BestVersion != 1 ||
			input.BestVersionFull == nil || *input.BestVersionFull != 1 ||
			input.SearchIMDBID == nil || *input.SearchIMDBID != 0 {
			t.Fatalf("flags = best:%v full:%v imdb:%v", input.BestVersion, input.BestVersionFull, input.SearchIMDBID)
		}
		if input.Sites == nil || len(input.Sites) != 0 || input.FilterGroups == nil || len(input.FilterGroups) != 0 {
			t.Fatalf("slices = sites:%#v groups:%#v", input.Sites, input.FilterGroups)
		}
		if !validSubscriptionUpdateRequest(input) {
			t.Fatalf("validSubscriptionUpdateRequest() = false, want true")
		}
	})
}

func TestRouterContractTrailingSlashesAndSystemGlobalToken(t *testing.T) {
	cfgStore := &memoryUserConfigStore{values: make(map[string]any)}
	authService := auth.NewService(nil, "audit-jwt-secret", "audit-res-secret", time.Hour)
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	adminToken := accessTokenForTest(t, authService, adminUser)

	router := NewRouter(Dependencies{
		Config: config.Config{
			APIToken:       "audit-api-token",
			MaxRequestBody: 1 << 20,
			FrontendDir:    t.TempDir(),
		},
		Auth:                authService,
		Users:               staticUserLookup{users: map[int64]auth.User{1: adminUser}},
		UserConfigs:         cfgStore,
		NotificationHistory: &notificationHistoryStoreFake{},
	})

	// 1. 未登录首屏 GET /api/v1/system/global?token=moviepilot 必须返回 200（不能 401）
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/global?token=moviepilot", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"PROJECT_NAME":"MoviePilot"`) ||
		!strings.Contains(rec.Body.String(), `"RECOGNIZE_SOURCE"`) {
		t.Fatalf("pre-login system/global = %d %s", rec.Code, rec.Body.String())
	}

	// 既无 Bearer 也无 token 查询参数时按 V2 返回 422；错误 token 返回 403
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/global", nil))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unauthed system/global without token = %d, want 422", rec.Code)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/global?token=wrong", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unauthed system/global with wrong token = %d, want 403", rec.Code)
	}

	// 2. Webhook 带尾斜杠与不带尾斜杠都可达
	for _, path := range []string{"/api/v1/webhook?token=audit-api-token", "/api/v1/webhook/?token=audit-api-token"} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// 3. 鉴权路由带/不带尾斜杠及公开 PLUGIN_MARKET 配置不返 404/405
	authedGETPaths := []string{
		"/api/v1/plugin",
		"/api/v1/plugin/",
		"/api/v1/workflow",
		"/api/v1/workflow/",
		"/api/v1/command",
		"/api/v1/command/",
		"/api/v1/message/notification",
		"/api/v1/message/notification/",
		"/api/v1/system/setting/public/PLUGIN_MARKET",
		"/api/v1/system/setting/SEARCH_SOURCE",
		"/api/v1/system/setting/TorrentsPriority",
		"/api/v1/system/setting/NotificationSwitchs",
		"/api/v1/system/setting/ScrapingSwitchs",
		"/api/v1/system/modulelist",
		"/api/v1/system/moduletest/FileManagerModule",
	}
	for _, path := range authedGETPaths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// 4. Axios 发送纯字符串设置（SEARCH_SOURCE / UserCustomCSS / PLUGIN_MARKET / SetupWizardState）不返 400
	rawSettingCases := []struct {
		key         string
		contentType string
		body        string
		wantSubstr  string
	}{
		{key: "SEARCH_SOURCE", contentType: "application/x-www-form-urlencoded", body: "themoviedb,douban", wantSubstr: "themoviedb,douban"},
		{key: "UserCustomCSS", contentType: "text/plain", body: "body { background: #111; }", wantSubstr: "background: #111"},
		{key: "PLUGIN_MARKET", contentType: "application/x-www-form-urlencoded", body: "https://github.com/jxxghp/MoviePilot-Plugins/", wantSubstr: "MoviePilot-Plugins"},
		{key: "SetupWizardState", contentType: "application/x-www-form-urlencoded", body: "1", wantSubstr: `"1"`},
	}
	for _, tc := range rawSettingCases {
		postReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/setting/"+tc.key, strings.NewReader(tc.body))
		postReq.Header.Set("Authorization", "Bearer "+adminToken)
		postReq.Header.Set("Content-Type", tc.contentType)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, postReq)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST setting %s = %d %s", tc.key, rec.Code, rec.Body.String())
		}

		getReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/setting/"+tc.key, nil)
		getReq.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, getReq)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.wantSubstr) {
			t.Fatalf("GET setting %s = %d %s, want %q", tc.key, rec.Code, rec.Body.String(), tc.wantSubstr)
		}
	}
}

func TestProjectUserV2AlwaysIncludesSettingsAndActiveDefault(t *testing.T) {
	cfgStore := &memoryUserConfigStore{values: make(map[string]any)}
	deps := Dependencies{UserConfigs: cfgStore}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/user/alice", nil)
	claims := auth.Claims{Username: "alice", RegisteredClaims: jwt.RegisteredClaims{Subject: "9"}}
	req = req.WithContext(context.WithValue(req.Context(), claimsContextKey, claims))

	view := deps.projectUserV2(req, auth.User{ID: 9, Username: "alice", SuperUser: false})
	if active, ok := view["is_active"].(bool); !ok || !active {
		t.Fatalf("is_active = %#v, want true by default", view["is_active"])
	}
	if view["email"] != nil {
		t.Fatalf("empty email = %#v, want nil (JSON null matching V2 schemas.User)", view["email"])
	}
	if _, hasTopNickname := view["nickname"]; hasTopNickname {
		t.Fatalf("unexpected top-level nickname key in V2 User projection: %#v", view)
	}
	settings, ok := view["settings"].(map[string]any)
	if !ok || settings == nil {
		t.Fatalf("settings = %#v, want non-nil map to prevent Vue profile crash", view["settings"])
	}
	for _, key := range []string{"wechat_userid", "telegram_userid", "feishu_openid", "nickname"} {
		if _, exists := settings[key]; !exists {
			t.Fatalf("settings missing %q: %#v", key, settings)
		}
	}
}

func TestRecognizeMediaExposesMetaInfoNameAndNormalizeIdentityStripsTypePrefix(t *testing.T) {
	// Offline / unmatched returns V2 empty schemas.Context() (8 keys, meta_info=null).
	offlineRec := httptest.NewRecorder()
	offlineReq := httptest.NewRequest(http.MethodGet, "/api/v1/media/recognize?title=Frieren.S01E01.2023.1080p.WEB-DL", nil)
	Dependencies{}.recognizeMedia(offlineRec, offlineReq)
	if offlineRec.Code != http.StatusOK {
		t.Fatalf("offline recognizeMedia status = %d body=%s", offlineRec.Code, offlineRec.Body.String())
	}
	var offlinePayload map[string]any
	if err := json.Unmarshal(offlineRec.Body.Bytes(), &offlinePayload); err != nil {
		t.Fatalf("Unmarshal(offline recognizeMedia) = %v", err)
	}
	if len(offlinePayload) != 8 || offlinePayload["meta_info"] != nil || offlinePayload["media_info"] != nil {
		t.Fatalf("offline recognizeMedia = %#v, want empty 8-key V2 Context", offlinePayload)
	}

	// Matched returns 8-key V2 Context with populated meta_info.name.
	metaCoord, err := metadata.NewCoordinator([]metadata.Provider{staticRecognizeProvider{
		matches: []metadata.Media{{
			Source: "themoviedb", ID: "209867", Type: "tv", Title: "Frieren", OriginalTitle: "Frieren", Year: 2023,
		}},
	}}, metadata.Options{
		RequestTimeout: time.Second, CacheTTL: time.Hour, MaxResults: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/recognize?title=Frieren.S01E01.2023.1080p.WEB-DL", nil)
	Dependencies{Metadata: metaCoord}.recognizeMedia(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("recognizeMedia status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("Unmarshal(recognizeMedia) = %v", err)
	}
	if len(payload) != 8 {
		t.Fatalf("recognizeMedia top-level keys = %d, want 8: %#v", len(payload), payload)
	}
	metaInfo, _ := payload["meta_info"].(map[string]any)
	if name, _ := metaInfo["name"].(string); strings.TrimSpace(name) == "" {
		t.Fatalf("meta_info.name is empty: %#v", metaInfo)
	}

	source, id := normalizeSubscriptionIdentity(subscriptionRequest{MediaKey: "tmdb:movie:693134"})
	if source != "themoviedb" || id != "693134" {
		t.Fatalf("normalizeSubscriptionIdentity(tmdb:movie:693134) = (%q, %q)", source, id)
	}
	source, id = normalizeSubscriptionIdentity(subscriptionRequest{MediaSource: "tmdb", MediaID: "tv:209867"})
	if source != "themoviedb" || id != "209867" {
		t.Fatalf("normalizeSubscriptionIdentity(tv:209867) = (%q, %q)", source, id)
	}
}

type staticUserLookup struct {
	users map[int64]auth.User
}

func (s staticUserLookup) UserByID(_ context.Context, id int64) (auth.User, error) {
	u, ok := s.users[id]
	if !ok {
		return auth.User{}, context.Canceled
	}
	return u, nil
}
