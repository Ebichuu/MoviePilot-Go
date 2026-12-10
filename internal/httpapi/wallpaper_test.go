package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

type stubWallpaperMediaServer struct {
	latest  []MediaServerPlayItem
	playing []MediaServerPlayItem
}

func (s stubWallpaperMediaServer) ListMediaServerLibraries(context.Context, string, bool) ([]MediaServerLibrary, error) {
	return nil, nil
}

func (s stubWallpaperMediaServer) ListMediaServerLatest(context.Context, string, int) ([]MediaServerPlayItem, error) {
	return s.latest, nil
}

func (s stubWallpaperMediaServer) ListMediaServerPlaying(context.Context, string, int) ([]MediaServerPlayItem, error) {
	return s.playing, nil
}

func TestLoginWallpapersTMDBAndV1V2Contracts(t *testing.T) {
	var tmdbHits atomic.Int32
	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[
			{"id":693134,"media_type":"movie","title":"沙丘2","release_date":"2024-02-27","backdrop_path":"/dune2.jpg","poster_path":"/dune2_p.jpg"},
			{"id":1396,"media_type":"tv","name":"绝命毒师","first_air_date":"2008-01-20","backdrop_path":"/bb.jpg"}
		]}`))
	}))
	t.Cleanup(tmdbServer.Close)

	metaClient, err := metadata.NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(metaClient.CloseIdleConnections)
	tmdb := metadata.NewTMDB(metaClient, tmdbServer.URL, "eyJhbGciOiJIUzI1NiJ9.test.sig")
	discover := metadata.NewDiscover(tmdb, nil, nil, nil)

	deps := Dependencies{
		Config: config.Config{
			Wallpaper:       "tmdb",
			TMDBImageDomain: "img.tmdb-mirror.test",
		},
		Discover:   discover,
		Wallpapers: NewWallpaperCache(),
	}
	router := NewRouter(deps)

	// V1: /api/v1/login/wallpapers 返回裸数组，且路径升级为 /t/p/original/ 并应用自定义图片域名。
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/login/wallpapers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("v1 status = %d body = %s", rec.Code, rec.Body.String())
	}
	var urls []string
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil {
		t.Fatalf("decode v1 wallpapers: %v (%s)", err, rec.Body.String())
	}
	if len(urls) != 2 || urls[0] != "https://img.tmdb-mirror.test/t/p/original/dune2.jpg" {
		t.Fatalf("unexpected tmdb wallpapers = %#v", urls)
	}

	// 第二次调用应命中内存 TTL 缓存，不再请求上游 TMDB。
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/login/wallpaper", nil))
	var single Response
	if err := json.Unmarshal(rec2.Body.Bytes(), &single); err != nil {
		t.Fatalf("decode single wallpaper: %v", err)
	}
	if !single.Success || single.Message != "https://img.tmdb-mirror.test/t/p/original/dune2.jpg" {
		t.Fatalf("single wallpaper = %#v", single)
	}
	if hits := tmdbHits.Load(); hits != 1 {
		t.Fatalf("expected cached TMDB wallpaper fetch (1 hit), got %d", hits)
	}

	// V2: /api/v2/login/wallpapers 返回 Response 包装。
	recV2 := httptest.NewRecorder()
	router.ServeHTTP(recV2, httptest.NewRequest(http.MethodGet, "/api/v2/login/wallpapers", nil))
	var v2Body struct {
		Success bool     `json:"success"`
		Data    []string `json:"data"`
	}
	if err := json.Unmarshal(recV2.Body.Bytes(), &v2Body); err != nil {
		t.Fatalf("decode v2 wallpapers: %v", err)
	}
	if !v2Body.Success || len(v2Body.Data) != 2 {
		t.Fatalf("v2 wallpapers = %#v", v2Body)
	}
}

func TestLoginWallpapersBingMediaServerCustomizeAndNone(t *testing.T) {
	bingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"images":[{"url":"/th?id=OHR.Test1_1920x1080.jpg"},{"url":"/th?id=OHR.Test2_1920x1080.jpg"}]}`))
	}))
	t.Cleanup(bingServer.Close)

	customServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"urls":["https://cdn.example.com/wp1.jpg","https://cdn.example.com/wp2.webp"]}}`))
	}))
	t.Cleanup(customServer.Close)

	wpCache := NewWallpaperCache()
	wpCache.BingAPIURL = bingServer.URL
	wpCache.BingBaseURL = "https://cn.bing.com"

	env := &fakeEnvironmentSettings{
		snapshot: map[string]any{"WALLPAPER": "bing"},
	}
	deps := Dependencies{
		Config:              config.Config{AllowPrivateSiteHosts: true},
		EnvironmentSettings: env,
		Wallpapers:          wpCache,
		MediaServerLibraries: stubWallpaperMediaServer{
			latest: []MediaServerPlayItem{{Image: "https://emby.example.com/Items/1/Images/Backdrop"}},
		},
	}

	// 1. Bing 壁纸
	rec := httptest.NewRecorder()
	deps.loginWallpapersV1(rec, httptest.NewRequest(http.MethodGet, "/login/wallpapers", nil))
	var urls []string
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil || len(urls) != 2 || urls[0] != "https://cn.bing.com/th?id=OHR.Test1_1920x1080.jpg" {
		t.Fatalf("bing wallpapers = %#v err=%v", urls, err)
	}

	// 2. 热切换为 mediaserver
	env.snapshot["WALLPAPER"] = "mediaserver"
	rec = httptest.NewRecorder()
	deps.loginWallpapersV1(rec, httptest.NewRequest(http.MethodGet, "/login/wallpapers", nil))
	urls = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil || len(urls) != 1 || urls[0] != "https://emby.example.com/Items/1/Images/Backdrop" {
		t.Fatalf("mediaserver wallpapers = %#v err=%v", urls, err)
	}

	// 3. 热切换为 customize（JSON 接口）
	env.snapshot["WALLPAPER"] = "customize"
	env.snapshot["CUSTOMIZE_WALLPAPER_API_URL"] = customServer.URL
	rec = httptest.NewRecorder()
	deps.loginWallpapersV1(rec, httptest.NewRequest(http.MethodGet, "/login/wallpapers", nil))
	urls = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil || len(urls) != 2 || urls[0] != "https://cdn.example.com/wp1.jpg" {
		t.Fatalf("customize wallpapers = %#v err=%v", urls, err)
	}

	// 4. 关闭私网放行时拦截回环地址（防 SSRF）
	depsNoPrivate := deps
	depsNoPrivate.Config.AllowPrivateSiteHosts = false
	depsNoPrivate.Wallpapers = NewWallpaperCache()
	rec = httptest.NewRecorder()
	depsNoPrivate.loginWallpapersV1(rec, httptest.NewRequest(http.MethodGet, "/login/wallpapers", nil))
	urls = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil || len(urls) != 0 {
		t.Fatalf("loopback customize URL should be blocked when AllowPrivateSiteHosts=false, got %#v", urls)
	}

	// 5. 热切换为 ""（关闭壁纸）
	env.snapshot["WALLPAPER"] = ""
	rec = httptest.NewRecorder()
	deps.loginWallpapersV1(rec, httptest.NewRequest(http.MethodGet, "/login/wallpapers", nil))
	urls = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &urls); err != nil || len(urls) != 0 {
		t.Fatalf("disabled wallpapers = %#v err=%v", urls, err)
	}

	// 单张壁纸接口在关闭/无可用壁纸时应返回 success=false（对齐 V2 login.py:94）。
	rec = httptest.NewRecorder()
	deps.loginWallpaper(rec, httptest.NewRequest(http.MethodGet, "/login/wallpaper", nil))
	var emptySingle Response
	if err := json.Unmarshal(rec.Body.Bytes(), &emptySingle); err != nil || emptySingle.Success {
		t.Fatalf("disabled single wallpaper = %#v err=%v", emptySingle, err)
	}
}
