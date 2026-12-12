package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestSiteUserAuthSchemaVerifyPersistenceAndLevelUpgrade(t *testing.T) {
	iyuuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("token")
		w.Header().Set("Content-Type", "application/json")
		if token == "IYUU123456Tvalid" {
			_, _ = w.Write([]byte(`{"ret":200,"data":{"uid":1},"msg":""}`))
			return
		}
		_, _ = w.Write([]byte(`{"ret":401,"msg":"IYUU 令牌无效"}`))
	}))
	t.Cleanup(iyuuSrv.Close)

	nexusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		passkey := r.URL.Query().Get("passkey")
		uid := r.URL.Query().Get("uid")
		if passkey == "0123456789abcdef0123456789abcdef" && uid == "alice_pt" {
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><rss version="2.0"><channel><title>HHClub Torrents</title></channel></rss>`))
			return
		}
		_, _ = w.Write([]byte(`invalid passkey`))
	}))
	t.Cleanup(nexusSrv.Close)

	hash, err := auth.HashPassword("AdminPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	admin := auth.User{
		ID:          1,
		Username:    "admin",
		Password:    hash,
		SuperUser:   true,
		Permissions: map[string]any{"manage": true},
	}
	userStore := &memoryPasskeyUserStore{users: map[string]auth.User{"admin": admin}}
	authSvc := auth.NewService(userStore, "site-auth-test-jwt-secret-key-32b", "site-auth-test-res-secret-key-32b", time.Hour)
	kv := &memorySettingsKV{}
	siteStore := &fakeSiteStore{
		sites: map[int]database.Site{
			10: {
				ID:      10,
				Name:    "CustomPT",
				URL:     "https://custom-pt.example.org/",
				Enabled: true,
				Config:  map[string]any{"public": 0},
			},
		},
	}
	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatalf("defs.Load: %v", err)
	}
	tr, err := transport.New(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}
	tr.SetAllowPrivateHosts(true)
	t.Cleanup(tr.CloseIdleConnections)
	hhDriver := &httpapiFakeDriver{
		verifyCredFn: func(_ context.Context, ms sitesvc.MergedSite, cred sitesvc.Credentials) (sitesvc.TestResult, error) {
			resp, reqErr := http.Get(nexusSrv.URL + "?passkey=" + url.QueryEscape(cred.Passkey) + "&uid=" + url.QueryEscape(cred.Username))
			if reqErr != nil {
				return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNetworkError, Message: reqErr.Error()}, reqErr
			}
			defer resp.Body.Close()
			buf := make([]byte, 256)
			n, _ := resp.Body.Read(buf)
			if strings.Contains(string(buf[:n]), "<rss") {
				return sitesvc.TestResult{SiteID: ms.Def.ID, Success: true, Status: sitesvc.StatusOK, Message: "认证成功"}, nil
			}
			return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNeedLogin, Message: "认证失败"}, nil
		},
	}
	siteSvc, err := siteservice.New(siteservice.Config{
		Transport: tr,
		Catalog:   cat,
		Drivers:   httpapiDriverMap{"*": hhDriver},
	})
	if err != nil {
		t.Fatalf("siteservice.New: %v", err)
	}

	router := NewRouter(Dependencies{
		Config:         config.Config{MaxRequestBody: 1 << 20},
		Auth:           authSvc,
		Users:          userStore,
		UserConfigs:    kv,
		Sites:          siteStore,
		SiteService:    siteSvc,
		IYUUAuthAPIURL: iyuuSrv.URL,
	})

	doLogin := func() (string, int) {
		t.Helper()
		form := url.Values{"username": {"admin"}, "password": {"AdminPass123!"}}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login status = %d body = %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			AccessToken string `json:"access_token"`
			Level       int    `json:"level"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode login: %v", err)
		}
		return payload.AccessToken, payload.Level
	}

	// 1. 认证前登录 level 应为 1（前端据此展示“用户认证”入口）
	token, level := doLogin()
	if level != 1 {
		t.Fatalf("initial login level = %d, want 1", level)
	}

	// 2. GET /api/v1/site/auth 返回前端 UserAuthDialog 所需的站点与字段字典
	getAuthReq := httptest.NewRequest(http.MethodGet, "/api/v1/site/auth", nil)
	getAuthReq.Header.Set("Authorization", "Bearer "+token)
	getAuthRec := httptest.NewRecorder()
	router.ServeHTTP(getAuthRec, getAuthReq)
	if getAuthRec.Code != http.StatusOK {
		t.Fatalf("GET /site/auth status = %d body = %s", getAuthRec.Code, getAuthRec.Body.String())
	}
	var catalog map[string]struct {
		Name   string `json:"name"`
		Params map[string]struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"params"`
	}
	if err := json.Unmarshal(getAuthRec.Body.Bytes(), &catalog); err != nil {
		t.Fatalf("decode site auth catalog: %v", err)
	}
	if _, ok := catalog["iyuu"].Params["sign"]; !ok {
		t.Fatalf("expected iyuu.params.sign in catalog, got %#v", catalog["iyuu"])
	}
	if _, ok := catalog["hhclub"].Params["username"]; !ok {
		t.Fatalf("expected hhclub.params.username in catalog, got %#v", catalog["hhclub"])
	}
	if _, ok := catalog["hhclub"].Params["passkey"]; !ok {
		t.Fatalf("expected hhclub.params.passkey in catalog, got %#v", catalog["hhclub"])
	}
	if _, ok := catalog["audiences"].Params["uid"]; !ok {
		t.Fatalf("expected audiences.params.uid in catalog, got %#v", catalog["audiences"])
	}

	// 3. POST /api/v1/site/auth 错误凭据返回 success=false，且登录等级仍保持 1
	badBody := `{"site":"hhclub","params":{"HHCLUB_USERNAME":"alice_pt","HHCLUB_PASSKEY":"wrong"}}`
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/auth", strings.NewReader(badBody))
	badReq.Header.Set("Authorization", "Bearer "+token)
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	var badResp Response
	if err := json.Unmarshal(badRec.Body.Bytes(), &badResp); err != nil {
		t.Fatalf("decode bad auth resp: %v", err)
	}
	if badResp.Success {
		t.Fatalf("expected bad passkey to fail, got %#v", badResp)
	}
	if _, lvl := doLogin(); lvl != 1 {
		t.Fatalf("level after failed auth = %d, want 1", lvl)
	}

	// 4. POST /api/v1/site/auth 使用有效 NexusPHP RSS Passkey 通过认证
	goodNexus := `{"site":"hhclub","params":{"HHCLUB_USERNAME":"alice_pt","HHCLUB_PASSKEY":"0123456789abcdef0123456789abcdef"}}`
	goodReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/auth", strings.NewReader(goodNexus))
	goodReq.Header.Set("Authorization", "Bearer "+token)
	goodReq.Header.Set("Content-Type", "application/json")
	goodRec := httptest.NewRecorder()
	router.ServeHTTP(goodRec, goodReq)
	var goodResp Response
	if err := json.Unmarshal(goodRec.Body.Bytes(), &goodResp); err != nil {
		t.Fatalf("decode good auth resp: %v", err)
	}
	if !goodResp.Success {
		t.Fatalf("expected valid hhclub auth to succeed, got %#v", goodResp)
	}

	// 5. GET /api/v1/system/setting/UserSiteAuthParams 能回读前端保存的参数结构
	settingReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/setting/UserSiteAuthParams", nil)
	settingReq.Header.Set("Authorization", "Bearer "+token)
	settingRec := httptest.NewRecorder()
	router.ServeHTTP(settingRec, settingReq)
	if settingRec.Code != http.StatusOK {
		t.Fatalf("GET UserSiteAuthParams status = %d body = %s", settingRec.Code, settingRec.Body.String())
	}
	var settingResp struct {
		Success bool `json:"success"`
		Data    struct {
			Values struct {
				Site   string            `json:"site"`
				Params map[string]string `json:"params"`
			} `json:"value"`
			Site   string            `json:"site"`
			Params map[string]string `json:"params"`
		} `json:"data"`
	}
	if err := json.Unmarshal(settingRec.Body.Bytes(), &settingResp); err != nil {
		t.Fatalf("decode UserSiteAuthParams: %v (%s)", err, settingRec.Body.String())
	}
	if !settingResp.Success || settingResp.Data.Values.Site != "hhclub" || settingResp.Data.Values.Params["HHCLUB_USERNAME"] != "alice_pt" {
		t.Fatalf("unexpected persisted UserSiteAuthParams = %s", settingRec.Body.String())
	}

	// 6. 认证通过后再次登录，level 升级为 2
	if _, lvl := doLogin(); lvl != 2 {
		t.Fatalf("level after successful site auth = %d, want 2", lvl)
	}

	// 7. IYUU 令牌认证同样可独立校验成功
	iyuuBody := `{"site":"iyuu","params":{"IYUU_SIGN":"IYUU123456Tvalid"}}`
	iyuuReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/auth", strings.NewReader(iyuuBody))
	iyuuReq.Header.Set("Authorization", "Bearer "+token)
	iyuuReq.Header.Set("Content-Type", "application/json")
	iyuuRec := httptest.NewRecorder()
	router.ServeHTTP(iyuuRec, iyuuReq)
	var iyuuResp Response
	if err := json.Unmarshal(iyuuRec.Body.Bytes(), &iyuuResp); err != nil || !iyuuResp.Success {
		t.Fatalf("expected valid IYUU auth to succeed, body = %s", iyuuRec.Body.String())
	}

	// 8. GET /api/v1/site/supporting 同时包含内置站点与用户自定义站点映射
	suppReq := httptest.NewRequest(http.MethodGet, "/api/v1/site/supporting", nil)
	suppReq.Header.Set("Authorization", "Bearer "+token)
	suppRec := httptest.NewRecorder()
	router.ServeHTTP(suppRec, suppReq)
	if suppRec.Code != http.StatusOK {
		t.Fatalf("GET /site/supporting status = %d body = %s", suppRec.Code, suppRec.Body.String())
	}
	var supporting map[string]struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		Public bool   `json:"public"`
	}
	if err := json.Unmarshal(suppRec.Body.Bytes(), &supporting); err != nil {
		t.Fatalf("decode supporting sites: %v", err)
	}
	if supporting["kp.m-team.cc"].Name == "" {
		t.Fatalf("expected built-in kp.m-team.cc in supporting sites, got %#v", supporting["kp.m-team.cc"])
	}
	if supporting["custom-pt.example.org"].Name != "CustomPT" {
		t.Fatalf("expected custom site in supporting sites, got %#v", supporting["custom-pt.example.org"])
	}
}

func TestAuxiliaryAuthEnableAndEnvAuthSiteUpgradeUserLevel(t *testing.T) {
	// 1. AUXILIARY_AUTH_ENABLE=true + 存在已启用站点 -> level = 2
	depsAux := Dependencies{
		Config: config.Config{AuxiliaryAuthEnable: true},
		Sites: &fakeSiteStore{
			sites: map[int]database.Site{
				1: {ID: 1, Name: "MTeam", URL: "https://kp.m-team.cc", Enabled: true},
			},
		},
	}
	if got := depsAux.resolveUserAuthLevel(httptest.NewRequest(http.MethodGet, "/", nil).Context()); got != 2 {
		t.Fatalf("AuxiliaryAuthEnable with enabled site level = %d, want 2", got)
	}

	// 2. AUXILIARY_AUTH_ENABLE=true 但无已启用站点 -> level = 1
	depsAuxEmpty := Dependencies{
		Config: config.Config{AuxiliaryAuthEnable: true},
		Sites:  &fakeSiteStore{sites: map[int]database.Site{}},
	}
	if got := depsAuxEmpty.resolveUserAuthLevel(httptest.NewRequest(http.MethodGet, "/", nil).Context()); got != 1 {
		t.Fatalf("AuxiliaryAuthEnable without sites level = %d, want 1", got)
	}

	// 3. AUTH_SITE + 对应环境变量已配置 -> level = 2
	t.Setenv("IYUU_SIGN", "IYUU-ENV-TOKEN")
	depsEnv := Dependencies{
		Config: config.Config{AuthSite: "iyuu"},
	}
	if got := depsEnv.resolveUserAuthLevel(httptest.NewRequest(http.MethodGet, "/", nil).Context()); got != 2 {
		t.Fatalf("AUTH_SITE=iyuu with IYUU_SIGN level = %d, want 2", got)
	}
}
