package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// tmdbGroupsFake 提供剧集组（Raw）端点。
func tmdbGroupsFake(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/123/episode_groups":
			_, _ = w.Write([]byte(`{"results":[
				{"id":"g1","name":"组一","episode_count":5},
				{"id":"g2","name":"组二","episode_count":7}
			]}`))
		case "/3/tv/episode_group/g1":
			_, _ = w.Write([]byte(`{"id":"g1","name":"组一","groups":[{"order":1,"episodes":[]}]}`))
		case "/3/tv/321/episode_groups":
			// 结果字段类型不对：按空数组降级，不返回 5xx。
			_, _ = w.Write([]byte(`{"results":"不是数组"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func tmdbCoordinatorDeps(t *testing.T, baseURL string) Dependencies {
	t.Helper()
	client, err := metadata.NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatalf("创建元数据 HTTP 客户端失败: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)
	deps, _ := metadataDeps(t, metadata.NewTMDB(client, baseURL, "test-token"))
	return deps
}

func TestMediaGroupsFromTMDBRaw(t *testing.T) {
	server := tmdbGroupsFake(t)
	deps := tmdbCoordinatorDeps(t, server.URL)
	router := chi.NewRouter()
	router.Get("/media/groups/{tmdbid}", deps.mediaGroups)
	router.Get("/media/group/seasons/{episode_group}", deps.mediaGroupSeasons)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/media/groups/123", nil))
	var groups []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &groups); err != nil {
		t.Fatalf("解析剧集组: %v; body=%s", err, recorder.Body.String())
	}
	if len(groups) != 2 || groups[0]["id"] != "g1" || groups[1]["episode_count"] != float64(7) {
		t.Fatalf("剧集组 = %#v", groups)
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/media/group/seasons/g1", nil))
	var groupSeasons []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &groupSeasons); err != nil {
		t.Fatalf("解析剧集组季列表: %v; body=%s", err, recorder.Body.String())
	}
	if len(groupSeasons) != 1 || groupSeasons[0]["season_number"] != float64(1) || groupSeasons[0]["episode_count"] != float64(0) {
		t.Fatalf("剧集组季列表 = %#v", groupSeasons)
	}

	// 上游失败 → []
	for _, target := range []string{"/media/groups/999", "/media/group/seasons/unknown"} {
		recorder = httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		body := strings.TrimSpace(recorder.Body.String())
		if body != "[]" {
			t.Fatalf("%s = %s", target, body)
		}
	}

	// results 不是数组时同样降级为空数组。
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/media/groups/321", nil))
	if strings.TrimSpace(recorder.Body.String()) != "[]" {
		t.Fatalf("results 类型不符 = %s", recorder.Body.String())
	}

	// 没有元数据源：[]
	emptyRouter := chi.NewRouter()
	emptyRouter.Get("/media/groups/{tmdbid}", Dependencies{}.mediaGroups)
	emptyRouter.Get("/media/group/seasons/{episode_group}", Dependencies{}.mediaGroupSeasons)
	for target, want := range map[string]string{
		"/media/groups/123":                  "[]",
		"/media/group/seasons/episode_group": "[]",
	} {
		recorder = httptest.NewRecorder()
		emptyRouter.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if strings.TrimSpace(recorder.Body.String()) != want {
			t.Fatalf("%s = %s, want %s", target, recorder.Body.String(), want)
		}
	}
}

func TestTMDBSeasonEndpointsProjectSeasonInfo(t *testing.T) {
	provider := &mediaExtraFakeProvider{
		name: "themoviedb",
		details: map[string]metadata.Media{
			"tv:123": {
				Source: "themoviedb", ID: "123", Type: "tv", Title: "某剧", PosterURL: "https://img/tv.jpg",
				SeasonInfo: []metadata.SeasonInfo{
					{SeasonNumber: 1, EpisodeCount: 12, AirDate: "2020-01-01"},
					{SeasonNumber: 2, EpisodeCount: 10},
				},
			},
		},
	}
	deps := mediaExtraDeps(t, provider)
	router := chi.NewRouter()
	router.Get("/tmdb/seasons/{tmdbid}", deps.tmdbSeasons)
	router.Get("/tmdb/{tmdbid}/{season}", deps.tmdbSeasonDetail)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/seasons/123", nil))
	var seasons []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &seasons); err != nil {
		t.Fatalf("解析季列表: %v; body=%s", err, recorder.Body.String())
	}
	if len(seasons) != 2 || seasons[0]["name"] != "第 1 季" || seasons[0]["air_date"] != "2020-01-01" ||
		seasons[0]["poster_path"] != "https://img/tv.jpg" {
		t.Fatalf("季列表 = %#v", seasons)
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/123/2", nil))
	var episodes []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &episodes); err != nil {
		t.Fatalf("解析季剧集列表: %v; body=%s", err, recorder.Body.String())
	}
	if len(episodes) != 10 || episodes[0]["season_number"] != float64(2) || episodes[0]["episode_number"] != float64(1) {
		t.Fatalf("季剧集列表 = %#v", episodes)
	}

	// 不存在的季 → []（避免前端 renderList 把对象属性遍历出 null 导致崩溃）
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/123/9", nil))
	if strings.TrimSpace(recorder.Body.String()) != "[]" {
		t.Fatalf("未知季 = %s", recorder.Body.String())
	}

	// 未知剧集 ID 与空 ID 都降级为空列表。
	for _, target := range []string{"/tmdb/seasons/999", "/tmdb/seasons/%20"} {
		recorder = httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if strings.TrimSpace(recorder.Body.String()) != "[]" {
			t.Fatalf("%s = %s", target, recorder.Body.String())
		}
	}

	// 没有元数据源 → []
	emptyRouter := chi.NewRouter()
	emptyRouter.Get("/tmdb/seasons/{tmdbid}", Dependencies{}.tmdbSeasons)
	emptyRouter.Get("/tmdb/{tmdbid}/{season}", Dependencies{}.tmdbSeasonDetail)
	recorder = httptest.NewRecorder()
	emptyRouter.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/seasons/123", nil))
	if strings.TrimSpace(recorder.Body.String()) != "[]" {
		t.Fatalf("无元数据季列表 = %s", recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	emptyRouter.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/123/1", nil))
	if strings.TrimSpace(recorder.Body.String()) != "[]" {
		t.Fatalf("无元数据季详情 = %s", recorder.Body.String())
	}
}

func TestTMDBSeasonDetailFromTMDBRawAndEpisodeGroup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/123/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[
				{"episode_number":1,"season_number":1,"name":"首播集","air_date":"2024-01-01","overview":"简介","still_path":"/ep1.jpg","vote_average":8.5}
			]}`))
		case "/3/tv/episode_group/eg1":
			_, _ = w.Write([]byte(`{"id":"eg1","groups":[
				{"order":1,"episodes":[{"order":0,"name":"剧集组第1集","air_date":"2024-01-02","still_path":"/eg1.jpg"}]}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	deps := tmdbCoordinatorDeps(t, server.URL)
	router := chi.NewRouter()
	router.Get("/tmdb/{tmdbid}/{season}", deps.tmdbSeasonDetail)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tmdb/123/1", nil))
	var eps []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &eps); err != nil {
		t.Fatalf("decode season episodes: %v (%s)", err, rec.Body.String())
	}
	if len(eps) != 1 || eps[0]["name"] != "首播集" || eps[0]["still_path"] != "/ep1.jpg" || eps[0]["episode_number"] != float64(1) {
		t.Fatalf("unexpected season episodes: %#v", eps)
	}

	egRec := httptest.NewRecorder()
	router.ServeHTTP(egRec, httptest.NewRequest(http.MethodGet, "/tmdb/123/1?episode_group=eg1", nil))
	var egEps []map[string]any
	if err := json.Unmarshal(egRec.Body.Bytes(), &egEps); err != nil {
		t.Fatalf("decode episode_group episodes: %v (%s)", err, egRec.Body.String())
	}
	if len(egEps) != 1 || egEps[0]["name"] != "剧集组第1集" || egEps[0]["episode_number"] != float64(1) || egEps[0]["still_path"] != "/eg1.jpg" {
		t.Fatalf("unexpected episode_group episodes: %#v", egEps)
	}
}

func TestTMDBCompatibilityCacheEndpoints(t *testing.T) {
	recorder := httptest.NewRecorder()
	tmdbCache(recorder, httptest.NewRequest(http.MethodGet, "/tmdb/cache", nil))
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Count int   `json:"count"`
			Data  []any `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析缓存响应: %v; body=%s", err, recorder.Body.String())
	}
	if !body.Success || body.Data.Count != 0 || body.Data.Data == nil || len(body.Data.Data) != 0 {
		t.Fatalf("缓存列表 = %s", recorder.Body.String())
	}

	for _, handler := range []http.HandlerFunc{tmdbCacheClear, tmdbCacheDelete} {
		recorder = httptest.NewRecorder()
		handler(recorder, httptest.NewRequest(http.MethodDelete, "/tmdb/cache", nil))
		decoded := decodeResponseBody(t, recorder.Body.Bytes())
		if !decoded.Success {
			t.Fatalf("缓存清理 = %s", recorder.Body.String())
		}
	}
}

func TestTMDBCacheLiveListDeleteAndClearRoutes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/multi":
			_, _ = w.Write([]byte(`{"results":[{"id":693134,"media_type":"movie","title":"沙丘2","release_date":"2024-02-27","poster_path":"/dune2.jpg"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	client, err := metadata.NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	coord, err := metadata.NewCoordinator(
		[]metadata.Provider{metadata.NewTMDB(client, server.URL, "eyJhbGciOiJIUzI1NiJ9.test.sig")},
		metadata.Options{
			Cache:          metadata.NewMemoryCache(32),
			CacheTTL:       time.Hour,
			RequestTimeout: 5 * time.Second,
			MaxResults:     10,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := coord.Recognize(httptest.NewRequest(http.MethodGet, "/", nil).Context(), metadata.Query{
		Keyword: "沙丘2", Type: "movie", Year: 2024,
	}); err != nil {
		t.Fatal(err)
	}

	deps := Dependencies{Metadata: coord}
	router := chi.NewRouter()
	router.Get("/tmdb/cache", deps.tmdbCache)
	router.Delete("/tmdb/cache", deps.tmdbCacheClear)
	router.Delete("/tmdb/cache/*", deps.tmdbCacheDelete)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tmdb/cache", nil))
	var listResp struct {
		Success bool                       `json:"success"`
		Data    metadata.TMDBCacheSnapshot `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /tmdb/cache: %v (%s)", err, rec.Body.String())
	}
	if !listResp.Success || listResp.Data.Count != 1 || listResp.Data.Recognized != 1 || listResp.Data.Data[0].TMDBID != 693134 {
		t.Fatalf("unexpected /tmdb/cache payload: %+v", listResp)
	}

	// 按前端 encodeURIComponent(key) 删除单条包含中文、方括号、空格与括号的缓存键。
	encodedKey := "%5B%E7%94%B5%E5%BD%B1%5D%20%E6%B2%99%E4%B8%982%20(2024)"
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/tmdb/cache/"+encodedKey, nil))
	if !decodeResponseBody(t, delRec.Body.Bytes()).Success {
		t.Fatalf("delete single cache key failed: %s", delRec.Body.String())
	}

	recAfter := httptest.NewRecorder()
	router.ServeHTTP(recAfter, httptest.NewRequest(http.MethodGet, "/tmdb/cache", nil))
	if err := json.Unmarshal(recAfter.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Data.Count != 0 {
		t.Fatalf("expected 0 entries after single delete, got %+v", listResp.Data)
	}
}
