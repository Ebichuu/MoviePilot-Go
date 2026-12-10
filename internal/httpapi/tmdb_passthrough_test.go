package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

func tmdbDeps(t *testing.T, baseURL string) (Dependencies, *bytes.Buffer) {
	t.Helper()
	client, err := metadata.NewHTTPClient(4, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatalf("创建元数据 HTTP 客户端失败: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return metadataDeps(t, metadata.NewTMDB(client, baseURL, "tmdb-token"))
}

func TestTMDBPassthroughEndpointPaths(t *testing.T) {
	var gotPath string
	var gotQuery string
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "origin": "tmdb"})
	}))

	deps, _ := tmdbDeps(t, server.URL)
	recorder := httptest.NewRecorder()
	deps.tmdbPerson(recorder, chiRequest(http.MethodGet, "", map[string]string{"person_id": "5"}, ""))
	server.Close()

	if recorder.Code != http.StatusOK {
		t.Fatalf("人物: 状态码 = %d", recorder.Code)
	}
	// 人物详情归一化为完整的 25 键 V2 `schemas.MediaPerson`，透传 birthday/biography 等标准字段并剥离非 schema 私有键。
	var person map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &person); err != nil {
		t.Fatalf("人物: 非合法 JSON: %v body=%s", err, recorder.Body.String())
	}
	if len(person) != 25 || person["source"] != "themoviedb" || person["id"] != float64(7) || person["type"] != float64(1) {
		t.Fatalf("人物: 响应体 = %s", recorder.Body.String())
	}
	if _, hasExtra := person["origin"]; hasExtra {
		t.Fatalf("人物: 不应包含非 schemas.MediaPerson 键 origin: %s", recorder.Body.String())
	}
	if gotPath != "/3/person/5" {
		t.Fatalf("人物: 上游路径 = %q，期望 /3/person/5", gotPath)
	}
	if gotAuth != "Bearer tmdb-token" {
		t.Fatalf("人物: Authorization = %q", gotAuth)
	}
	if !strings.Contains(gotQuery, "language=zh-CN") {
		t.Fatalf("人物: 查询参数 = %q，缺少 language=zh-CN", gotQuery)
	}
	if strings.Contains(gotQuery, "tmdb-token") {
		t.Fatalf("人物: 凭据不应出现在查询串: %q", gotQuery)
	}
}

func TestTMDBMediaListEndpointsReturnV2MediaInfoArray(t *testing.T) {
	cases := []struct {
		name         string
		handler      func(Dependencies, http.ResponseWriter, *http.Request)
		params       map[string]string
		rawQuery     string
		wantPath     string
		wantQuery    string
		upstreamJSON string
		wantTitle    string
		wantType     string
		wantMediaID  string
	}{
		{
			name:         "合集",
			handler:      func(d Dependencies, w http.ResponseWriter, r *http.Request) { d.tmdbCollection(w, r) },
			params:       map[string]string{"collection_id": "42"},
			wantPath:     "/3/collection/42",
			upstreamJSON: `{"id":42,"name":"沙丘系列","parts":[{"id":438631,"media_type":"movie","title":"沙丘","release_date":"2021-09-15","poster_path":"/dune.jpg"}]}`,
			wantTitle:    "沙丘",
			wantType:     "电影",
			wantMediaID:  "438631",
		},
		{
			name:         "人物作品",
			handler:      func(d Dependencies, w http.ResponseWriter, r *http.Request) { d.tmdbPersonCredits(w, r) },
			params:       map[string]string{"person_id": "5"},
			wantPath:     "/3/person/5/combined_credits",
			upstreamJSON: `{"id":5,"cast":[{"id":693134,"media_type":"movie","title":"沙丘2","release_date":"2024-02-27"},{"id":693134,"media_type":"movie","title":"沙丘2","release_date":"2024-02-27"}]}`,
			wantTitle:    "沙丘2",
			wantType:     "电影",
			wantMediaID:  "693134",
		},
		{
			name:         "推荐",
			handler:      func(d Dependencies, w http.ResponseWriter, r *http.Request) { d.tmdbRecommend(w, r) },
			params:       map[string]string{"tmdbid": "3", "type_name": string(media.TypeTV)},
			wantPath:     "/3/tv/3/recommendations",
			wantQuery:    "page=1",
			upstreamJSON: `{"page":1,"results":[{"id":1399,"media_type":"tv","name":"权力的游戏","first_air_date":"2011-04-17"}]}`,
			wantTitle:    "权力的游戏",
			wantType:     "电视剧",
			wantMediaID:  "1399",
		},
		{
			name:         "相似",
			handler:      func(d Dependencies, w http.ResponseWriter, r *http.Request) { d.tmdbSimilar(w, r) },
			params:       map[string]string{"tmdbid": "3", "type_name": "电影"},
			wantPath:     "/3/movie/3/similar",
			wantQuery:    "page=1",
			upstreamJSON: `{"page":1,"results":[{"id":603,"title":"黑客帝国","release_date":"1999-03-31"}]}`,
			wantTitle:    "黑客帝国",
			wantType:     "电影",
			wantMediaID:  "603",
		},
	}

	for _, tc := range cases {
		var gotPath, gotQuery, gotAuth string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(tc.upstreamJSON))
		}))
		deps, _ := tmdbDeps(t, server.URL)
		recorder := httptest.NewRecorder()
		tc.handler(deps, recorder, chiRequest(http.MethodGet, "", tc.params, tc.rawQuery))
		server.Close()

		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: 状态码 = %d", tc.name, recorder.Code)
		}
		if gotPath != tc.wantPath {
			t.Fatalf("%s: 上游路径 = %q，期望 %q", tc.name, gotPath, tc.wantPath)
		}
		if tc.wantQuery != "" && !strings.Contains(gotQuery, tc.wantQuery) {
			t.Fatalf("%s: 查询参数 = %q，缺少 %s", tc.name, gotQuery, tc.wantQuery)
		}
		if gotAuth != "Bearer tmdb-token" || !strings.Contains(gotQuery, "language=zh-CN") || strings.Contains(gotQuery, "tmdb-token") {
			t.Fatalf("%s: 鉴权或查询参数异常 auth=%q query=%q", tc.name, gotAuth, gotQuery)
		}
		var items []map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &items); err != nil {
			t.Fatalf("%s: 响应不是 V2 MediaInfo 数组: %v; body=%s", tc.name, err, recorder.Body.String())
		}
		if len(items) != 1 {
			t.Fatalf("%s: 条目数 = %d，期望 1; body=%s", tc.name, len(items), recorder.Body.String())
		}
		if items[0]["title"] != tc.wantTitle || items[0]["type"] != tc.wantType || items[0]["media_id"] != tc.wantMediaID {
			t.Fatalf("%s: 首条 = %#v", tc.name, items[0])
		}
	}
}

func TestTMDBPassthroughProviderGuards(t *testing.T) {
	recorder := httptest.NewRecorder()
	Dependencies{}.tmdbPerson(recorder, chiRequest(http.MethodGet, "", map[string]string{"person_id": "5"}, ""))
	if !strings.Contains(recorder.Body.String(), "未配置元数据源") {
		t.Fatalf("缺少元数据源时响应 = %s", recorder.Body.String())
	}

	// 同名供应商但不是 TMDB 实现：必须明确拒绝，不能退化成别的数据源。
	deps, _ := metadataDeps(t, recognizeProvider{})
	recorder = httptest.NewRecorder()
	deps.tmdbPerson(recorder, chiRequest(http.MethodGet, "", map[string]string{"person_id": "5"}, ""))
	if !strings.Contains(recorder.Body.String(), "未配置 TMDB 数据源") {
		t.Fatalf("非 TMDB 供应商响应 = %s", recorder.Body.String())
	}
}

func TestTMDBPassthroughUpstreamFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	deps, logs := tmdbDeps(t, server.URL)

	recorder := httptest.NewRecorder()
	deps.tmdbPerson(recorder, chiRequest(http.MethodGet, "", map[string]string{"person_id": "8"}, ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("上游失败仍应返回 200 以符合 V2 前端约定，实际 %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "TMDB 请求失败") {
		t.Fatalf("响应 = %s", body)
	}
	if strings.Contains(body, "tmdb-token") {
		t.Fatal("响应绝不能泄露 TMDB 凭据")
	}
	// 列表型接口上游失败降级为空数组 []，避免前端 MediaCardListView 报 e.map is not a function。
	listRecorder := httptest.NewRecorder()
	deps.tmdbCollection(listRecorder, chiRequest(http.MethodGet, "", map[string]string{"collection_id": "8"}, ""))
	if strings.TrimSpace(listRecorder.Body.String()) != "[]" {
		t.Fatalf("合集上游失败应降级为 []，实际 %s", listRecorder.Body.String())
	}
	// 日志里要能定位是哪个路径失败，但不含凭据。
	logOutput := logs.String()
	if !strings.Contains(logOutput, "person/8") || !strings.Contains(logOutput, "collection/8") {
		t.Fatalf("日志缺少请求路径: %s", logOutput)
	}
	if strings.Contains(logOutput, "tmdb-token") {
		t.Fatalf("日志泄露凭据: %s", logOutput)
	}
}

func TestTMDBMediaType(t *testing.T) {
	cases := map[string]string{
		string(media.TypeTV):    "tv",
		string(media.TypeMovie): "movie",
		"":                      "movie",
		"unknown":               "movie",
	}
	for typeName, want := range cases {
		if got := tmdbMediaType(typeName); got != want {
			t.Fatalf("tmdbMediaType(%q) = %q，期望 %q", typeName, got, want)
		}
	}
}

// TestTMDBCreditsReturnsV2MediaPersonList 锁住 tmdb/credits 的 V2 响应契约。
//
// 2026-11-20 反馈「TMDB 的演员卡片不显示」：根因是这个接口把 TMDB 的
// {id, cast, crew} 原样透传，而前端 PersonCardListView 是把响应当数组 concat 的，
// 对象进不去列表，整张演员卡片就空白了。
func TestTMDBCreditsReturnsV2MediaPersonList(t *testing.T) {
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(`{
			"id": 603,
			"cast": [
				{"id": 6384, "name": "基努·里维斯", "character": "Neo", "profile_path": "/k.jpg"},
				{"id": 3894, "name": "劳伦斯·菲什伯恩", "character": "Morpheus", "profile_path": "/l.jpg"}
			],
			"crew": [{"id": 9330, "name": "沃卓斯基姐妹", "job": "Director"}]
		}`))
	}))
	defer server.Close()

	deps, _ := tmdbDeps(t, server.URL)
	recorder := httptest.NewRecorder()
	deps.tmdbCredits(recorder, chiRequest(http.MethodGet, "", map[string]string{
		"tmdbid": "603", "type_name": string(media.TypeMovie),
	}, ""))

	if gotPath != "/3/movie/603/credits" {
		t.Fatalf("上游路径 = %q，期望 /3/movie/603/credits", gotPath)
	}
	if !strings.Contains(gotQuery, "language=zh-CN") {
		t.Fatalf("缺少语言参数: %q", gotQuery)
	}
	body := recorder.Body.String()
	if strings.Contains(body, "Director") || strings.Contains(body, `"cast"`) {
		t.Fatalf("响应不应透传 TMDB 原始结构: %s", body)
	}
	// V2 的演职员接口返回裸数组：前端 PersonCardListView 直接 concat 响应。
	var parsed []struct {
		Source      string `json:"source"`
		ID          int    `json:"id"`
		Name        string `json:"name"`
		Character   string `json:"character"`
		ProfilePath string `json:"profile_path"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("响应不是 V2 列表: %v，原文 %s", err, body)
	}
	if len(parsed) != 2 {
		t.Fatalf("演职员列表 = %+v", parsed)
	}
	first := parsed[0]
	if first.Source != "themoviedb" || first.Name != "基努·里维斯" ||
		first.Character != "Neo" || first.ID != 6384 {
		t.Fatalf("首条演职员 = %+v", first)
	}
	// 相对路径：前端用 TMDB_IMAGE_DOMAIN 拼完整 URL，服务端不能擅自改写。
	if first.ProfilePath != "/k.jpg" {
		t.Fatalf("profile_path 应为相对路径，实际 %q", first.ProfilePath)
	}
}

// TestTMDBCreditsPaginationAndGuards 覆盖分页、未知类型、非法 ID 与未配置数据源四种降级。
func TestTMDBCreditsPaginationAndGuards(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"cast": [{"id": 1, "name": "甲", "character": "", "profile_path": ""}]}`))
	}))
	defer server.Close()
	deps, _ := tmdbDeps(t, server.URL)

	// 第 2 页超出总量：返回空数组而不是 null。
	recorder := httptest.NewRecorder()
	deps.tmdbCredits(recorder, chiRequest(http.MethodGet, "", map[string]string{
		"tmdbid": "603", "type_name": string(media.TypeMovie),
	}, "page=2"))
	if !strings.Contains(recorder.Body.String(), `[]`) {
		t.Fatalf("第 2 页响应 = %s", recorder.Body.String())
	}

	// 未知类型直接空表，不发上游请求。
	recorder = httptest.NewRecorder()
	deps.tmdbCredits(recorder, chiRequest(http.MethodGet, "", map[string]string{
		"tmdbid": "603", "type_name": "未知",
	}, ""))
	if !strings.Contains(recorder.Body.String(), `[]`) {
		t.Fatalf("未知类型响应 = %s", recorder.Body.String())
	}

	// 未配置 TMDB（没有密钥）时同样空表：页面显示「暂无数据」，不是网络错误。
	recorder = httptest.NewRecorder()
	Dependencies{}.tmdbCredits(recorder, chiRequest(http.MethodGet, "", map[string]string{
		"tmdbid": "603", "type_name": string(media.TypeMovie),
	}, ""))
	if !strings.Contains(recorder.Body.String(), `[]`) {
		t.Fatalf("未配置数据源响应 = %s", recorder.Body.String())
	}

	// 非法 ID 不 panic，同样空表。
	recorder = httptest.NewRecorder()
	deps.tmdbCredits(recorder, chiRequest(http.MethodGet, "", map[string]string{
		"tmdbid": "abc", "type_name": string(media.TypeMovie),
	}, ""))
	if !strings.Contains(recorder.Body.String(), `[]`) {
		t.Fatalf("非法 ID 响应 = %s", recorder.Body.String())
	}
}

func TestTMDBCollectionPaginationAndPersonDefaults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/collection/10":
			_, _ = w.Write([]byte(`{
				"id": 10,
				"name": "测试系列",
				"parts": [
					{"id": 101, "title": "第一部", "release_date": "2020-01-01"},
					{"id": 102, "title": "第二部", "release_date": "2022-01-01"}
				]
			}`))
		case "/3/person/6384":
			_, _ = w.Write([]byte(`{"id": 6384, "name": "基努·里维斯"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	deps, _ := tmdbDeps(t, server.URL)

	recorder := httptest.NewRecorder()
	deps.tmdbCollection(recorder, chiRequest(http.MethodGet, "", map[string]string{"collection_id": "10"}, "page=2&count=1"))
	var items []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &items); err != nil {
		t.Fatalf("collection unmarshal: %v", err)
	}
	if len(items) != 1 || items[0]["tmdb_id"] != float64(102) {
		t.Fatalf("collection page=2&count=1 = %#v", items)
	}

	recorder = httptest.NewRecorder()
	deps.tmdbPerson(recorder, chiRequest(http.MethodGet, "", map[string]string{"person_id": "6384"}, ""))
	var person map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &person); err != nil {
		t.Fatalf("person unmarshal: %v", err)
	}
	if person["source"] != "themoviedb" || person["type"] != float64(1) {
		t.Fatalf("person defaults = %#v", person)
	}

	recorder = httptest.NewRecorder()
	deps.tmdbCacheDelete(recorder, chiRequest(http.MethodDelete, "", map[string]string{"cache_key": "nonexistent"}, ""))
	var env Response
	if err := json.Unmarshal(recorder.Body.Bytes(), &env); err != nil {
		t.Fatalf("cache delete unmarshal: %v", err)
	}
	if env.Success || env.Message != "TheMovieDb 识别缓存不存在" {
		t.Fatalf("missing cache delete = %+v", env)
	}
}
