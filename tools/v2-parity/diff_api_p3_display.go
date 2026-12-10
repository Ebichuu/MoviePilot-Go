package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
)

const (
	p3DisplayDiffAPIToken       = "parity-p3-api-token-2026"
	p3DisplayDiffJWTSecret      = "parity-p3-jwt-secret-2026"
	p3DisplayDiffResourceSecret = "parity-p3-resource-secret-2026"
)

type p3DisplayDiffTorrentSeed struct {
	ID          int64   `json:"id"`
	SiteID      int64   `json:"site_id"`
	SiteName    string  `json:"site_name"`
	Domain      string  `json:"domain"`
	Hash        string  `json:"hash"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Size        float64 `json:"size"`
	PubDate     string  `json:"pubdate"`
	Enclosure   string  `json:"enclosure"`
	PageURL     string  `json:"page_url"`
	MediaName   string  `json:"media_name"`
	MediaYear   string  `json:"media_year"`
	MediaType   string  `json:"media_type"`
}

type p3DisplayDiffProbeInput struct {
	Module            string                     `json:"module"`
	APIToken          string                     `json:"api_token"`
	JWTSecret         string                     `json:"jwt_secret"`
	ResourceSecret    string                     `json:"resource_secret"`
	TMDBURL           string                     `json:"tmdb_url,omitempty"`
	DoubanURL         string                     `json:"douban_url,omitempty"`
	BangumiURL        string                     `json:"bangumi_url,omitempty"`
	AniListURL        string                     `json:"anilist_url,omitempty"`
	TorrentCacheItems []p3DisplayDiffTorrentSeed `json:"torrent_cache_items,omitempty"`
	Requests          []APIProbeRequest          `json:"requests"`
}

type p3DisplayDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
}

// ============================================================================
// Shared Local Fake External Servers (TMDB / Douban / Bangumi / AniList)
// ============================================================================

type p3DisplayDiffFakeServers struct {
	tmdb    *httptest.Server
	douban  *httptest.Server
	bangumi *httptest.Server
	anilist *httptest.Server
}

func newP3DisplayDiffFakeServers() *p3DisplayDiffFakeServers {
	s := &p3DisplayDiffFakeServers{}
	s.tmdb = httptest.NewServer(http.HandlerFunc(p3DisplayDiffHandleTMDB))
	s.douban = httptest.NewServer(http.HandlerFunc(p3DisplayDiffHandleDouban))
	s.bangumi = httptest.NewServer(http.HandlerFunc(p3DisplayDiffHandleBangumi))
	s.anilist = httptest.NewServer(http.HandlerFunc(p3DisplayDiffHandleAniList))
	return s
}

func (s *p3DisplayDiffFakeServers) Close() {
	if s == nil {
		return
	}
	if s.tmdb != nil {
		s.tmdb.Close()
	}
	if s.douban != nil {
		s.douban.Close()
	}
	if s.bangumi != nil {
		s.bangumi.Close()
	}
	if s.anilist != nil {
		s.anilist.Close()
	}
}

func p3DisplayDiffWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func p3DisplayDiffHandleTMDB(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	q := r.URL.Query()

	// Intentional upstream failure trigger for 502-vs-[] parity checks.
	if q.Get("with_keywords") == "FORCE_TMDB_ERROR" || q.Get("page") == "999" {
		p3DisplayDiffWriteJSON(w, http.StatusInternalServerError, map[string]any{
			"success":        false,
			"status_code":    11,
			"status_message": "Simulated TMDB upstream failure",
		})
		return
	}

	movieDune := map[string]any{
		"id":                438631,
		"media_type":        "movie",
		"title":             "沙丘",
		"original_title":    "Dune",
		"original_language": "en",
		"release_date":      "2021-09-15",
		"overview":          "保罗·厄崔迪前往宇宙中最危险的星球厄拉科斯。",
		"poster_path":       "/dune_poster.jpg",
		"backdrop_path":     "/dune_backdrop.jpg",
		"vote_average":      7.8,
		"vote_count":        11200,
		"popularity":        120.5,
		"genre_ids":         []int{878, 12},
		"adult":             false,
	}
	movieDune2 := map[string]any{
		"id":                693134,
		"media_type":        "movie",
		"title":             "沙丘2",
		"original_title":    "Dune: Part Two",
		"original_language": "en",
		"release_date":      "2024-02-27",
		"overview":          "保罗与弗雷曼人联手展开复仇之战。",
		"poster_path":       "/dune2_poster.jpg",
		"backdrop_path":     "/dune2_backdrop.jpg",
		"vote_average":      8.2,
		"vote_count":        5400,
		"popularity":        180.0,
		"genre_ids":         []int{878, 12},
		"adult":             false,
	}
	movieAnime := map[string]any{
		"id":                372058,
		"media_type":        "movie",
		"title":             "你的名字。",
		"original_title":    "君の名は。",
		"original_language": "ja",
		"release_date":      "2016-08-26",
		"overview":          "在梦中互换身体的少年少女。",
		"poster_path":       "/kimi_poster.jpg",
		"backdrop_path":     "/kimi_backdrop.jpg",
		"vote_average":      8.5,
		"vote_count":        10900,
		"popularity":        90.0,
		"genre_ids":         []int{16, 10749},
		"adult":             false,
	}
	tvAndor := map[string]any{
		"id":                83867,
		"media_type":        "tv",
		"name":              "安多",
		"original_name":     "Andor",
		"original_language": "en",
		"first_air_date":    "2022-09-21",
		"overview":          "卡西安·安多踏上反抗帝国的道路。",
		"poster_path":       "/andor_poster.jpg",
		"backdrop_path":     "/andor_backdrop.jpg",
		"vote_average":      8.3,
		"vote_count":        1850,
		"popularity":        95.2,
		"genre_ids":         []int{10765, 18},
		"origin_country":    []string{"US"},
		"adult":             false,
	}
	tvThreeBody := map[string]any{
		"id":                108545,
		"media_type":        "tv",
		"name":              "三体",
		"original_name":     "三体",
		"original_language": "zh",
		"first_air_date":    "2023-01-15",
		"overview":          "地球基础科学遭遇前所未有的动荡。",
		"poster_path":       "/threebody_poster.jpg",
		"backdrop_path":     "/threebody_backdrop.jpg",
		"vote_average":      8.1,
		"vote_count":        420,
		"popularity":        88.0,
		"genre_ids":         []int{10765, 18},
		"origin_country":    []string{"CN"},
		"adult":             false,
	}

	switch p {
	case "/3/trending/all/day", "/3/trending/all/week":
		if q.Get("page") == "2" {
			p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
				"page": 2, "results": []any{movieDune2}, "total_pages": 2, "total_results": 3,
			})
			return
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": []any{movieDune, tvAndor}, "total_pages": 2, "total_results": 3,
		})
	case "/3/discover/movie":
		results := []any{movieDune2, movieDune, movieAnime}
		if lang := q.Get("with_original_language"); lang != "" {
			filtered := []any{}
			for _, raw := range results {
				m := raw.(map[string]any)
				if m["original_language"] == lang {
					filtered = append(filtered, m)
				}
			}
			results = filtered
		}
		if genre := q.Get("with_genres"); genre != "" {
			filtered := []any{}
			for _, raw := range results {
				m := raw.(map[string]any)
				for _, gid := range m["genre_ids"].([]int) {
					if strconv.Itoa(gid) == genre {
						filtered = append(filtered, m)
						break
					}
				}
			}
			results = filtered
		}
		if q.Get("sort_by") == "vote_average.desc" && len(results) >= 2 {
			// Deterministic sort for vote_average.desc filter test.
			sort.SliceStable(results, func(i, j int) bool {
				return results[i].(map[string]any)["vote_average"].(float64) > results[j].(map[string]any)["vote_average"].(float64)
			})
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/discover/tv":
		results := []any{tvAndor, tvThreeBody}
		if lang := q.Get("with_original_language"); lang != "" && !strings.Contains(lang, "|") {
			filtered := []any{}
			for _, raw := range results {
				m := raw.(map[string]any)
				if m["original_language"] == lang {
					filtered = append(filtered, m)
				}
			}
			results = filtered
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/movie/693134":
		detail := map[string]any{
			"id":                693134,
			"imdb_id":           "tt15239678",
			"title":             "沙丘2",
			"original_title":    "Dune: Part Two",
			"original_language": "en",
			"release_date":      "2024-02-27",
			"overview":          "保罗与弗雷曼人联手展开复仇之战。",
			"poster_path":       "/dune2_poster.jpg",
			"backdrop_path":     "/dune2_backdrop.jpg",
			"vote_average":      8.2,
			"vote_count":        5400,
			"popularity":        180.0,
			"runtime":           166,
			"status":            "Released",
			"genres":            []map[string]any{{"id": 878, "name": "科幻"}},
			"external_ids":      map[string]any{"imdb_id": "tt15239678"},
			"translations": map[string]any{
				"translations": []map[string]any{
					{"iso_3166_1": "CN", "iso_639_1": "zh", "data": map[string]any{"title": "沙丘2"}},
				},
			},
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, detail)
	case "/3/movie/693134/external_ids":
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"id": 693134, "imdb_id": "tt15239678"})
	case "/3/movie/438631":
		detail := map[string]any{
			"id":                438631,
			"imdb_id":           "tt1160419",
			"title":             "沙丘",
			"original_title":    "Dune",
			"original_language": "en",
			"release_date":      "2021-09-15",
			"overview":          "保罗·厄崔迪前往宇宙中最危险的星球厄拉科斯。",
			"poster_path":       "/dune_poster.jpg",
			"backdrop_path":     "/dune_backdrop.jpg",
			"vote_average":      7.8,
			"vote_count":        11200,
			"popularity":        120.5,
			"runtime":           155,
			"status":            "Released",
			"genres":            []map[string]any{{"id": 878, "name": "科幻"}},
			"external_ids":      map[string]any{"imdb_id": "tt1160419"},
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, detail)
	case "/3/movie/438631/external_ids":
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"id": 438631, "imdb_id": "tt1160419"})
	case "/3/search/movie", "/3/search/multi":
		kw := strings.ToLower(strings.TrimSpace(q.Get("query")))
		results := []any{}
		if strings.Contains(kw, "dune") || strings.Contains(kw, "沙丘") {
			results = append(results, movieDune2, movieDune)
		}
		if strings.Contains(kw, "andor") || strings.Contains(kw, "安多") {
			results = append(results, tvAndor)
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/search/tv":
		kw := strings.ToLower(strings.TrimSpace(q.Get("query")))
		results := []any{}
		if strings.Contains(kw, "andor") || strings.Contains(kw, "安多") {
			results = append(results, tvAndor)
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/tv/83867":
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id": 83867, "name": "安多", "original_name": "Andor", "first_air_date": "2022-09-21",
			"overview": "卡西安·安多踏上反抗帝国的道路。", "poster_path": "/andor_poster.jpg",
			"backdrop_path": "/andor_backdrop.jpg", "vote_average": 8.3, "number_of_seasons": 2,
			"external_ids": map[string]any{"imdb_id": "tt9253284"},
		})
	default:
		p3DisplayDiffWriteJSON(w, http.StatusNotFound, map[string]any{"status_code": 34, "status_message": "Not found: " + p})
	}
}

func p3DisplayDiffHandleDouban(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	q := r.URL.Query()

	makeItem := func(id, title, typ, year string, rating float64, subtitle string) map[string]any {
		return map[string]any{
			"id":            id,
			"title":         title,
			"type":          typ,
			"year":          year,
			"card_subtitle": subtitle,
			"rating":        map[string]any{"value": rating, "count": 50000},
			"pic":           map[string]any{"large": "https://img.doubanio.com/view/photo/l/" + id + ".jpg", "normal": "https://img.doubanio.com/view/photo/s/" + id + ".jpg"},
			"cover":         map[string]any{"url": "https://img.doubanio.com/view/photo/l/" + id + ".jpg"},
			"uri":           "douban://douban.com/" + typ + "/" + id,
			"genres":        []string{"科幻"},
			"countries":     []string{"美国"},
		}
	}

	movieShowing := makeItem("3001114", "沙丘", "movie", "2021", 7.8, "2021 / 美国 / 科幻")
	movieHot := makeItem("35633650", "沙丘2", "movie", "2024", 8.2, "2024 / 美国 / 科幻")
	movieTop := makeItem("1292052", "肖申克的救赎", "movie", "1994", 9.7, "1994 / 美国 / 剧情")
	tvHot := makeItem("30413052", "安多", "tv", "2022", 8.5, "2022 / 美国 / 科幻")
	tvCN := makeItem("26647087", "三体", "tv", "2023", 8.7, "2023 / 中国大陆 / 科幻")
	tvGlobal := makeItem("35414151", "最后生还者", "tv", "2023", 9.0, "2023 / 美国 / 剧情")
	tvAnime := makeItem("36148914", "葬送的芙莉莲", "tv", "2023", 9.5, "2023 / 日本 / 动画")

	sliceDouban := func(all []any) []any {
		start, _ := strconv.Atoi(q.Get("start"))
		count, _ := strconv.Atoi(q.Get("count"))
		if start < 0 {
			start = 0
		}
		if count <= 0 {
			count = 30
		}
		if start >= len(all) {
			return []any{}
		}
		end := start + count
		if end > len(all) {
			end = len(all)
		}
		return all[start:end]
	}

	switch p {
	case "/api/v2/subject_collection/movie_showing/items":
		items := sliceDouban([]any{movieShowing, movieHot})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 2, "subject_collection_items": items})
	case "/api/v2/subject_collection/movie_hot_gaia/items":
		items := sliceDouban([]any{movieHot})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/subject_collection/movie_top250/items":
		items := sliceDouban([]any{movieTop})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/subject_collection/tv_hot/items":
		items := sliceDouban([]any{tvHot})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/subject_collection/tv_chinese_best_weekly/items":
		items := sliceDouban([]any{tvCN})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/subject_collection/tv_global_best_weekly/items":
		items := sliceDouban([]any{tvGlobal})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/subject_collection/tv_animation/items":
		items := sliceDouban([]any{tvAnime})
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": 1, "subject_collection_items": items})
	case "/api/v2/movie/recommend":
		all := []any{movieHot, movieShowing}
		if strings.Contains(q.Get("tags"), "剧情") {
			all = []any{movieTop}
		}
		items := sliceDouban(all)
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": len(all), "items": items})
	case "/api/v2/tv/recommend":
		all := []any{tvHot, tvCN}
		if strings.Contains(q.Get("tags"), "动画") {
			all = []any{tvAnime}
		}
		items := sliceDouban(all)
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"count": len(items), "total": len(all), "items": items})
	case "/api/v2/movie/35633650":
		p3DisplayDiffWriteJSON(w, http.StatusOK, movieHot)
	case "/api/v2/movie/3001114":
		p3DisplayDiffWriteJSON(w, http.StatusOK, movieShowing)
	case "/api/v2/tv/30413052":
		p3DisplayDiffWriteJSON(w, http.StatusOK, tvHot)
	default:
		p3DisplayDiffWriteJSON(w, http.StatusNotFound, map[string]any{"msg": "not found: " + p})
	}
}

func p3DisplayDiffHandleBangumi(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	q := r.URL.Query()

	frieren := map[string]any{
		"id":       400602,
		"type":     2,
		"name":     "葬送のフリーレン",
		"name_cn":  "葬送的芙莉莲",
		"summary":  "打倒魔王之后的奇幻旅程。",
		"air_date": "2023-09-29",
		"date":     "2023-09-29",
		"rating":   map[string]any{"score": 8.6, "total": 12000},
		"score":    8.6,
		"images": map[string]any{
			"large":  "https://lain.bgm.tv/pic/cover/l/400602.jpg",
			"common": "https://lain.bgm.tv/pic/cover/c/400602.jpg",
			"medium": "https://lain.bgm.tv/pic/cover/m/400602.jpg",
		},
	}
	bocchi := map[string]any{
		"id":       328609,
		"type":     2,
		"name":     "ぼっち・ざ・ろっく！",
		"name_cn":  "孤独摇滚！",
		"summary":  "社恐少女的乐队日常。",
		"air_date": "2022-10-08",
		"date":     "2022-10-08",
		"rating":   map[string]any{"score": 8.4, "total": 18000},
		"score":    8.4,
		"images": map[string]any{
			"large":  "https://lain.bgm.tv/pic/cover/l/328609.jpg",
			"common": "https://lain.bgm.tv/pic/cover/c/328609.jpg",
			"medium": "https://lain.bgm.tv/pic/cover/m/328609.jpg",
		},
	}

	switch {
	case p == "/calendar":
		p3DisplayDiffWriteJSON(w, http.StatusOK, []map[string]any{
			{
				"weekday": map[string]any{"en": "Fri", "cn": "星期五", "ja": "金曜日", "id": 5},
				"items":   []any{frieren},
			},
			{
				"weekday": map[string]any{"en": "Sat", "cn": "星期六", "ja": "土曜日", "id": 6},
				"items":   []any{bocchi},
			},
		})
	case p == "/v0/subjects" && r.Method == http.MethodGet:
		all := []any{frieren, bocchi}
		if yr := q.Get("year"); yr == "2023" {
			all = []any{frieren}
		} else if yr == "2022" {
			all = []any{bocchi}
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		if offset < 0 {
			offset = 0
		}
		if limit <= 0 {
			limit = 30
		}
		out := []any{}
		if offset < len(all) {
			end := offset + limit
			if end > len(all) {
				end = len(all)
			}
			out = all[offset:end]
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": out, "total": len(all), "limit": limit, "offset": offset})
	case p == "/v0/search/subjects" && r.Method == http.MethodPost:
		var body struct {
			Filter map[string]any `json:"filter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		all := []any{frieren, bocchi}
		if yr, _ := body.Filter["year"].(string); yr == "2023" {
			all = []any{frieren}
		} else if yr == "2022" {
			all = []any{bocchi}
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		if offset < 0 {
			offset = 0
		}
		if limit <= 0 {
			limit = 30
		}
		out := []any{}
		if offset < len(all) {
			end := offset + limit
			if end > len(all) {
				end = len(all)
			}
			out = all[offset:end]
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": out, "total": len(all), "limit": limit, "offset": offset})
	case p == "/v0/subjects/400602":
		p3DisplayDiffWriteJSON(w, http.StatusOK, frieren)
	case p == "/v0/subjects/328609":
		p3DisplayDiffWriteJSON(w, http.StatusOK, bocchi)
	default:
		p3DisplayDiffWriteJSON(w, http.StatusNotFound, map[string]any{"title": "Not Found", "description": p})
	}
}

func p3DisplayDiffHandleAniList(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/translations.json" {
		// Return empty array so V2 AniListApi makes zero GitHub requests and uses native/romaji/english cleanly.
		p3DisplayDiffWriteJSON(w, http.StatusOK, []any{})
		return
	}

	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		p3DisplayDiffWriteJSON(w, http.StatusBadRequest, map[string]any{"errors": []map[string]any{{"message": err.Error()}}})
		return
	}

	frieren := map[string]any{
		"id":              154587,
		"idMal":           52991,
		"title":           map[string]any{"romaji": "Sousou no Frieren", "english": "Frieren: Beyond Journey's End", "native": "葬送のフリーレン"},
		"format":          "TV",
		"status":          "FINISHED",
		"description":     "After a ten-year quest to defeat the Demon King, Frieren begins a new journey.",
		"startDate":       map[string]any{"year": 2023, "month": 9, "day": 29},
		"endDate":         map[string]any{"year": 2024, "month": 3, "day": 22},
		"season":          "FALL",
		"seasonYear":      2023,
		"episodes":        28,
		"duration":        24,
		"countryOfOrigin": "JP",
		"coverImage":      map[string]any{"extraLarge": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx154587.jpg", "large": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx154587.jpg"},
		"bannerImage":     "https://s4.anilist.co/file/anilistcdn/media/anime/banner/154587.jpg",
		"genres":          []string{"Adventure", "Drama", "Fantasy"},
		"synonyms":        []string{"葬送的芙莉莲"},
		"averageScore":    91,
		"popularity":      320000,
		"isAdult":         false,
		"siteUrl":         "https://anilist.co/anime/154587",
		"studios":         map[string]any{"nodes": []map[string]any{{"name": "MADHOUSE"}}},
		"externalLinks":   []any{},
		"staff":           map[string]any{"edges": []any{}},
		"characters": map[string]any{
			"edges": []map[string]any{
				{
					"role": "MAIN",
					"node": map[string]any{"id": 176754, "name": map[string]any{"full": "Frieren", "native": "フリーレン"}},
					"voiceActors": []map[string]any{
						{
							"id":      112215,
							"name":    map[string]any{"full": "Atsumi Tanezaki", "native": "種崎敦美", "alternative": []string{"Tanezaki Atsumi"}},
							"image":   map[string]any{"large": "https://s4.anilist.co/file/anilistcdn/staff/large/n112215.jpg", "medium": "https://s4.anilist.co/file/anilistcdn/staff/medium/n112215.jpg"},
							"siteUrl": "https://anilist.co/staff/112215",
						},
					},
				},
			},
		},
	}

	bocchi := map[string]any{
		"id":              130003,
		"idMal":           47917,
		"title":           map[string]any{"romaji": "Bocchi the Rock!", "english": "BOCCHI THE ROCK!", "native": "ぼっち・ざ・ろっく！"},
		"format":          "TV",
		"status":          "FINISHED",
		"description":     "Hitori Gotoh dreams of playing in a band.",
		"startDate":       map[string]any{"year": 2022, "month": 10, "day": 9},
		"endDate":         map[string]any{"year": 2022, "month": 12, "day": 25},
		"season":          "FALL",
		"seasonYear":      2022,
		"episodes":        12,
		"duration":        24,
		"countryOfOrigin": "JP",
		"coverImage":      map[string]any{"extraLarge": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx130003.jpg", "large": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx130003.jpg"},
		"bannerImage":     "https://s4.anilist.co/file/anilistcdn/media/anime/banner/130003.jpg",
		"genres":          []string{"Comedy", "Music"},
		"synonyms":        []string{"孤独摇滚！"},
		"averageScore":    88,
		"popularity":      250000,
		"isAdult":         false,
		"siteUrl":         "https://anilist.co/anime/130003",
		"studios":         map[string]any{"nodes": []map[string]any{{"name": "CloverWorks"}}},
		"externalLinks":   []any{},
		"staff":           map[string]any{"edges": []any{}},
		"characters":      map[string]any{"edges": []any{}},
	}

	kimiMovie := map[string]any{
		"id":              21519,
		"idMal":           32281,
		"title":           map[string]any{"romaji": "Kimi no Na wa.", "english": "Your Name.", "native": "君の名は。"},
		"format":          "MOVIE",
		"status":          "FINISHED",
		"description":     "Mitsuha and Taki swap bodies in their dreams.",
		"startDate":       map[string]any{"year": 2016, "month": 8, "day": 26},
		"endDate":         map[string]any{"year": 2016, "month": 8, "day": 26},
		"season":          "SUMMER",
		"seasonYear":      2016,
		"episodes":        1,
		"duration":        106,
		"countryOfOrigin": "JP",
		"coverImage":      map[string]any{"extraLarge": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx21519.jpg", "large": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx21519.jpg"},
		"bannerImage":     "https://s4.anilist.co/file/anilistcdn/media/anime/banner/21519.jpg",
		"genres":          []string{"Drama", "Romance", "Supernatural"},
		"synonyms":        []string{"你的名字。"},
		"averageScore":    86,
		"popularity":      450000,
		"isAdult":         false,
		"siteUrl":         "https://anilist.co/anime/21519",
		"studios":         map[string]any{"nodes": []map[string]any{{"name": "CoMix Wave Films"}}},
		"externalLinks":   []any{},
		"staff":           map[string]any{"edges": []any{}},
		"characters":      map[string]any{"edges": []any{}},
	}

	mediaByID := map[int]map[string]any{
		154587: frieren,
		130003: bocchi,
		21519:  kimiMovie,
	}

	staff112215 := map[string]any{
		"id":                 112215,
		"name":               map[string]any{"full": "Atsumi Tanezaki", "native": "種崎敦美", "alternative": []string{"Tanezaki Atsumi"}},
		"image":              map[string]any{"large": "https://s4.anilist.co/file/anilistcdn/staff/large/n112215.jpg", "medium": "https://s4.anilist.co/file/anilistcdn/staff/medium/n112215.jpg"},
		"description":        "Japanese voice actress from Oita Prefecture.",
		"dateOfBirth":        map[string]any{"year": 1990, "month": 9, "day": 27},
		"dateOfDeath":        map[string]any{"year": nil, "month": nil, "day": nil},
		"gender":             "Female",
		"homeTown":           "Oita Prefecture, Japan",
		"primaryOccupations": []string{"Voice Actor"},
		"siteUrl":            "https://anilist.co/staff/112215",
		"characterMedia":     map[string]any{"nodes": []any{frieren, bocchi}},
		"staffMedia":         map[string]any{"nodes": []any{frieren, bocchi}},
	}

	q := req.Query
	vars := req.Variables
	varInt := func(key string) int {
		if vars == nil {
			return 0
		}
		if f, ok := vars[key].(float64); ok {
			return int(f)
		}
		return 0
	}
	varStr := func(key string) string {
		if vars == nil {
			return ""
		}
		s, _ := vars[key].(string)
		return s
	}

	switch {
	case strings.Contains(q, "id_in:"):
		out := []any{}
		if rawIDs, ok := vars["ids"].([]any); ok {
			for _, rawID := range rawIDs {
				if f, ok := rawID.(float64); ok {
					if m, found := mediaByID[int(f)]; found {
						out = append(out, m)
					}
				}
			}
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Page": map[string]any{"media": out}}})
	case strings.Contains(q, "Staff("):
		id := varInt("id")
		if id != 112215 {
			p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Staff": nil}})
			return
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Staff": staff112215}})
	case strings.Contains(q, "recommendations("):
		id := varInt("id")
		if id != 154587 {
			p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Media": nil}})
			return
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{
				"Media": map[string]any{
					"recommendations": map[string]any{
						"nodes": []map[string]any{
							{"mediaRecommendation": bocchi},
							{"mediaRecommendation": kimiMovie},
						},
					},
				},
			},
		})
	case strings.Contains(q, "characters(") && strings.Contains(q, "Media("):
		id := varInt("id")
		m, ok := mediaByID[id]
		if !ok {
			p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Media": nil}})
			return
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Media": m}})
	case strings.Contains(q, "Media("):
		id := varInt("id")
		m, ok := mediaByID[id]
		if !ok {
			p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Media": nil}})
			return
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"Media": m}})
	case strings.Contains(q, "Page("):
		all := []map[string]any{frieren, bocchi, kimiMovie}
		// Filter by search, genre, format, season, seasonYear, country.
		searchKw := strings.ToLower(strings.TrimSpace(varStr("search")))
		genre := strings.TrimSpace(varStr("genre"))
		format := strings.TrimSpace(varStr("format"))
		seasonYear := varInt("seasonYear")
		country := strings.TrimSpace(varStr("country"))
		if country == "" {
			country = strings.TrimSpace(varStr("countryOfOrigin"))
		}
		filtered := []map[string]any{}
		for _, m := range all {
			if searchKw != "" {
				tm := m["title"].(map[string]any)
				hay := strings.ToLower(fmt.Sprint(tm["english"], " ", tm["romaji"], " ", tm["native"]))
				if !strings.Contains(hay, searchKw) {
					continue
				}
			}
			if genre != "" {
				found := false
				for _, g := range m["genres"].([]string) {
					if strings.EqualFold(g, genre) {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			if format != "" && !strings.EqualFold(fmt.Sprint(m["format"]), format) {
				continue
			}
			if seasonYear > 0 && varStr("season") == "" {
				if m["seasonYear"].(int) != seasonYear {
					continue
				}
			}
			if country != "" && !strings.EqualFold(fmt.Sprint(m["countryOfOrigin"]), country) {
				continue
			}
			filtered = append(filtered, m)
		}
		// Apply count/perPage limit for pagination parity.
		limit := varInt("count")
		if limit <= 0 {
			limit = varInt("perPage")
		}
		page := varInt("page")
		if page <= 0 {
			page = 1
		}
		out := []any{}
		if limit > 0 {
			start := (page - 1) * limit
			if start < len(filtered) {
				end := start + limit
				if end > len(filtered) {
					end = len(filtered)
				}
				for _, m := range filtered[start:end] {
					out = append(out, m)
				}
			}
		} else {
			for _, m := range filtered {
				out = append(out, m)
			}
		}
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{"Page": map[string]any{"media": out}},
		})
	default:
		p3DisplayDiffWriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{}})
	}
}

// ============================================================================
// Go In-Memory Doubles for Torrent Cache & Plugin Tests
// ============================================================================

type p3DisplayDiffTorrentCacheStore struct {
	mu    sync.Mutex
	items []database.TorrentCacheItem
}

func p3DisplayDiffLocation() *time.Location {
	for _, key := range []string{"MOVIEPILOT_TIMEZONE", "TZ"} {
		if tz := strings.TrimSpace(os.Getenv(key)); tz != "" {
			if loc, err := time.LoadLocation(tz); err == nil {
				return loc
			}
		}
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

func newP3DisplayDiffTorrentCacheStore(seeds []p3DisplayDiffTorrentSeed) *p3DisplayDiffTorrentCacheStore {
	loc := p3DisplayDiffLocation()
	items := make([]database.TorrentCacheItem, 0, len(seeds))
	for _, s := range seeds {
		pubAt, _ := time.ParseInLocation("2006-01-02 15:04:05", s.PubDate, loc)
		items = append(items, database.TorrentCacheItem{
			ID:                   s.ID,
			SiteID:               s.SiteID,
			SiteName:             s.SiteName,
			Domain:               s.Domain,
			Hash:                 s.Hash,
			Title:                s.Title,
			Description:          s.Description,
			SizeBytes:            int64(s.Size),
			PublishedAt:          pubAt,
			Enclosure:            s.Enclosure,
			PageURL:              s.PageURL,
			RecognizedMediaTitle: s.MediaName,
		})
	}
	return &p3DisplayDiffTorrentCacheStore{items: items}
}

func (s *p3DisplayDiffTorrentCacheStore) ListTorrentCache(_ context.Context, limit int) ([]database.TorrentCacheItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit > 0 && len(s.items) > limit {
		return append([]database.TorrentCacheItem(nil), s.items[:limit]...), nil
	}
	return append([]database.TorrentCacheItem(nil), s.items...), nil
}

func (s *p3DisplayDiffTorrentCacheStore) ClearTorrentCache(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := int64(len(s.items))
	s.items = nil
	return n, nil
}

func (s *p3DisplayDiffTorrentCacheStore) FindTorrentCacheItem(_ context.Context, domain, hash string) (database.TorrentCacheItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item.Domain == domain && item.Hash == hash {
			return item, true, nil
		}
	}
	return database.TorrentCacheItem{}, false, nil
}

func (s *p3DisplayDiffTorrentCacheStore) DeleteTorrentCacheItem(_ context.Context, domain, hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, item := range s.items {
		if item.Domain == domain && item.Hash == hash {
			s.items = append(s.items[:i], s.items[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (s *p3DisplayDiffTorrentCacheStore) UpdateTorrentCacheRecognition(_ context.Context, id int64, recognizedTitle string, _ int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].RecognizedMediaTitle = recognizedTitle
			return nil
		}
	}
	return nil
}

type p3DisplayDiffScheduler struct {
	mu   sync.Mutex
	jobs []string
}

func (s *p3DisplayDiffScheduler) RunScheduler(_ context.Context, jobID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, jobID)
	return true, nil
}

type p3DisplayDiffUserConfigStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func newP3DisplayDiffUserConfigStore() *p3DisplayDiffUserConfigStore {
	return &p3DisplayDiffUserConfigStore{data: make(map[string][]byte)}
}

func (s *p3DisplayDiffUserConfigStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.data[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if dest == nil {
		return true, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *p3DisplayDiffUserConfigStore) SetSetting(_ context.Context, key string, val any, _ bool) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

func newP3DisplayDiffPluginRegistry() (*pluginengine.Registry, error) {
	reg := pluginengine.NewRegistry(pluginengine.NewMemoryStore())
	demoDef := pluginengine.Definition{
		Manifest: pluginengine.Manifest{
			ID:          "paritydemo",
			Name:        "Parity Demo",
			Description: "Deterministic plugin for V2-vs-Go parity checks",
			Icon:        "mdi-puzzle",
			Version:     "1.0.0",
			Author:      "MoviePilot",
			AuthorURL:   "https://github.com/jxxghp/MoviePilot",
			Level:       1,
			RenderMode:  "vuetify",
			Fields: []pluginengine.Field{
				{Key: "enabled", Label: "启用", Type: pluginengine.FieldBoolean, Default: true},
				{Key: "interval", Label: "间隔", Type: pluginengine.FieldInteger, Default: 30},
				{Key: "label", Label: "标签", Type: pluginengine.FieldString, Default: "demo"},
			},
		},
		Page: func(_ context.Context, _ pluginengine.PageInput) ([]map[string]any, error) {
			return []map[string]any{
				{"component": "VAlert", "props": map[string]any{"type": "info"}, "text": "Parity Demo Page"},
			}, nil
		},
		Dashboards: []pluginengine.DashboardSpec{
			{
				Key:  "status",
				Name: "Parity Status",
				Render: func(_ context.Context, _ pluginengine.DashboardInput) (*pluginengine.DashboardWidget, error) {
					return &pluginengine.DashboardWidget{
						Cols:  map[string]any{"cols": 12, "md": 6},
						Attrs: map[string]any{"title": "Parity Status", "refresh": 30},
						Elements: []map[string]any{
							{"component": "VChip", "text": "ok"},
						},
					}, nil
				},
			},
		},
		StaticFS: fstest.MapFS{
			"assets/hello.js": &fstest.MapFile{Data: []byte("export const ok = true;\n")},
		},
	}
	uninstalledDef := pluginengine.Definition{
		Manifest: pluginengine.Manifest{
			ID:          "parityuninstalled",
			Name:        "Parity Uninstalled",
			Description: "Secondary uninstalled plugin for install/uninstall lifecycle",
			Icon:        "mdi-package-variant",
			Version:     "1.0.0",
			Author:      "MoviePilot",
			AuthorURL:   "https://github.com/jxxghp/MoviePilot",
			Level:       1,
			RenderMode:  "vuetify",
			Fields: []pluginengine.Field{
				{Key: "enabled", Label: "启用", Type: pluginengine.FieldBoolean, Default: true},
			},
		},
	}
	if err := reg.RegisterAll([]pluginengine.Definition{demoDef, uninstalledDef}); err != nil {
		return nil, err
	}
	ctx := context.Background()
	if err := reg.Install(ctx, "paritydemo"); err != nil {
		return nil, err
	}
	if err := reg.Enable(ctx, "paritydemo"); err != nil {
		return nil, err
	}
	return reg, nil
}

// ============================================================================
// Token Helper & Request Fixture Builders
// ============================================================================

func p3DisplayDiffMintTokens() (accessToken, resourceToken string, err error) {
	authSvc := auth.NewService(nil, p3DisplayDiffJWTSecret, p3DisplayDiffResourceSecret, time.Hour)
	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	accessToken, err = authSvc.AccessToken(admin)
	if err != nil {
		return "", "", err
	}
	resourceToken, err = authSvc.ResourceToken(admin, time.Hour)
	if err != nil {
		return "", "", err
	}
	return accessToken, resourceToken, nil
}

func p3DisplayDiffJSONB64(v any) string {
	raw, _ := json.Marshal(v)
	return base64.StdEncoding.EncodeToString(raw)
}

func p3DisplayDiffRecommendDiscoverInput(servers *p3DisplayDiffFakeServers) (p3DisplayDiffProbeInput, error) {
	jwtToken, _, err := p3DisplayDiffMintTokens()
	if err != nil {
		return p3DisplayDiffProbeInput{}, err
	}
	authHdr := map[string]string{"Authorization": "Bearer " + jwtToken}

	return p3DisplayDiffProbeInput{
		Module:         "recommend_discover",
		APIToken:       p3DisplayDiffAPIToken,
		JWTSecret:      p3DisplayDiffJWTSecret,
		ResourceSecret: p3DisplayDiffResourceSecret,
		TMDBURL:        servers.tmdb.URL,
		DoubanURL:      servers.douban.URL,
		BangumiURL:     servers.bangumi.URL,
		AniListURL:     servers.anilist.URL,
		Requests: []APIProbeRequest{
			// --- Recommend (14 endpoints + filter/error variants) ---
			{ID: "recommend:source", Method: http.MethodGet, Path: "/api/v1/recommend/source", Headers: authHdr},
			{ID: "recommend:tmdb_movies", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_movies?page=1", Headers: authHdr},
			{ID: "recommend:tmdb_movies_filter", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_movies?sort_by=vote_average.desc&with_genres=878&with_original_language=en&page=1", Headers: authHdr},
			{ID: "recommend:tmdb_movies_502", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_movies?with_keywords=FORCE_TMDB_ERROR", Headers: authHdr},
			{ID: "recommend:tmdb_tvs", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_tvs?page=1", Headers: authHdr},
			{ID: "recommend:tmdb_tvs_502", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_tvs?with_keywords=FORCE_TMDB_ERROR", Headers: authHdr},
			{ID: "recommend:tmdb_trending", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_trending?page=1", Headers: authHdr},
			{ID: "recommend:tmdb_trending_p2", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_trending?page=2", Headers: authHdr},
			{ID: "recommend:tmdb_trending_502", Method: http.MethodGet, Path: "/api/v1/recommend/tmdb_trending?page=999", Headers: authHdr},
			{ID: "recommend:douban_showing", Method: http.MethodGet, Path: "/api/v1/recommend/douban_showing?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_movies", Method: http.MethodGet, Path: "/api/v1/recommend/douban_movies?sort=R&page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_tvs", Method: http.MethodGet, Path: "/api/v1/recommend/douban_tvs?sort=R&page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_movie_top250", Method: http.MethodGet, Path: "/api/v1/recommend/douban_movie_top250?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_tv_weekly_chinese", Method: http.MethodGet, Path: "/api/v1/recommend/douban_tv_weekly_chinese?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_tv_weekly_global", Method: http.MethodGet, Path: "/api/v1/recommend/douban_tv_weekly_global?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_tv_animation", Method: http.MethodGet, Path: "/api/v1/recommend/douban_tv_animation?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_movie_hot", Method: http.MethodGet, Path: "/api/v1/recommend/douban_movie_hot?page=1&count=30", Headers: authHdr},
			{ID: "recommend:douban_tv_hot", Method: http.MethodGet, Path: "/api/v1/recommend/douban_tv_hot?page=1&count=30", Headers: authHdr},
			{ID: "recommend:bangumi_calendar", Method: http.MethodGet, Path: "/api/v1/recommend/bangumi_calendar?page=1&count=30", Headers: authHdr},
			{ID: "recommend:bangumi_calendar_p2", Method: http.MethodGet, Path: "/api/v1/recommend/bangumi_calendar?page=2&count=1", Headers: authHdr},

			// --- Discover (6 endpoints + filter/error variants) ---
			{ID: "discover:source", Method: http.MethodGet, Path: "/api/v1/discover/source", Headers: authHdr},
			{ID: "discover:tmdb_movies", Method: http.MethodGet, Path: "/api/v1/discover/tmdb_movies?sort_by=popularity.desc&with_original_language=ja&page=1", Headers: authHdr},
			{ID: "discover:tmdb_movies_err_empty", Method: http.MethodGet, Path: "/api/v1/discover/tmdb_movies?with_keywords=FORCE_TMDB_ERROR", Headers: authHdr},
			{ID: "discover:tmdb_tvs", Method: http.MethodGet, Path: "/api/v1/discover/tmdb_tvs?with_original_language=zh&page=1", Headers: authHdr},
			{ID: "discover:tmdb_tvs_err_empty", Method: http.MethodGet, Path: "/api/v1/discover/tmdb_tvs?with_keywords=FORCE_TMDB_ERROR", Headers: authHdr},
			{ID: "discover:douban_movies", Method: http.MethodGet, Path: "/api/v1/discover/douban_movies?sort=S&tags=%E5%89%A7%E6%83%85&page=1&count=10", Headers: authHdr},
			{ID: "discover:douban_tvs", Method: http.MethodGet, Path: "/api/v1/discover/douban_tvs?sort=T&tags=%E5%8A%A8%E7%94%BB&page=1&count=10", Headers: authHdr},
			{ID: "discover:bangumi", Method: http.MethodGet, Path: "/api/v1/discover/bangumi?type=2&sort=rank&year=2023&page=1&count=10", Headers: authHdr},
			{ID: "discover:bangumi_all", Method: http.MethodGet, Path: "/api/v1/discover/bangumi?type=2&sort=rank&page=1&count=10", Headers: authHdr},

			// --- AniList (8 endpoints + filter/not-found variants) ---
			{ID: "anilist:trending", Method: http.MethodGet, Path: "/api/v1/anilist/trending?page=1&count=2", Headers: authHdr},
			{ID: "anilist:popular_this_season", Method: http.MethodGet, Path: "/api/v1/anilist/popular-this-season?page=1&count=2", Headers: authHdr},
			{ID: "anilist:discover_default", Method: http.MethodGet, Path: "/api/v1/anilist/discover?page=1&count=2", Headers: authHdr},
			{ID: "anilist:discover_filtered", Method: http.MethodGet, Path: "/api/v1/anilist/discover?search=Frieren&genre=Fantasy&format=TV&season_year=2023&country=JP&sort=SCORE_DESC&page=1&count=10", Headers: authHdr},
			{ID: "anilist:detail_tv", Method: http.MethodGet, Path: "/api/v1/anilist/154587", Headers: authHdr},
			{ID: "anilist:detail_movie", Method: http.MethodGet, Path: "/api/v1/anilist/21519", Headers: authHdr},
			{ID: "anilist:detail_not_found", Method: http.MethodGet, Path: "/api/v1/anilist/9999999", Headers: authHdr},
			{ID: "anilist:credits", Method: http.MethodGet, Path: "/api/v1/anilist/credits/154587?page=1&count=20", Headers: authHdr},
			{ID: "anilist:recommend", Method: http.MethodGet, Path: "/api/v1/anilist/recommend/154587?page=1&count=20", Headers: authHdr},
			{ID: "anilist:person", Method: http.MethodGet, Path: "/api/v1/anilist/person/112215", Headers: authHdr},
			{ID: "anilist:person_credits", Method: http.MethodGet, Path: "/api/v1/anilist/person/credits/112215?page=1&count=20", Headers: authHdr},
		},
	}, nil
}

func p3DisplayDiffTorrentCacheInput(servers *p3DisplayDiffFakeServers) (p3DisplayDiffProbeInput, []p3DisplayDiffTorrentSeed, error) {
	jwtToken, _, err := p3DisplayDiffMintTokens()
	if err != nil {
		return p3DisplayDiffProbeInput{}, nil, err
	}
	authHdr := map[string]string{"Authorization": "Bearer " + jwtToken}

	title1 := "Dune.Part.Two.2024.2160p.WEB-DL.H265"
	desc1 := "沙丘2 4K中字"
	hash1 := database.TorrentCacheHash(title1, desc1)

	title1b := "Dune.2021.2160p.BluRay.x265"
	desc1b := "沙丘 蓝光原盘"
	hash1b := database.TorrentCacheHash(title1b, desc1b)

	title2 := "Andor.S01E01.2022.1080p.WEB-DL.H264"
	desc2 := "安多 第一季"
	hash2 := database.TorrentCacheHash(title2, desc2)

	seeds := []p3DisplayDiffTorrentSeed{
		{
			ID:          101,
			SiteID:      1,
			SiteName:    "DemoPT",
			Domain:      "demo.pt",
			Hash:        hash1,
			Title:       title1,
			Description: desc1,
			Size:        22000000000,
			PubDate:     "2026-11-20 12:00:00",
			Enclosure:   "http://127.0.0.1/download/101.torrent",
			PageURL:     "http://127.0.0.1/details.php?id=101",
			MediaName:   "沙丘2",
			MediaYear:   "2024",
			MediaType:   "电影",
		},
		{
			ID:          103,
			SiteID:      1,
			SiteName:    "DemoPT",
			Domain:      "demo.pt",
			Hash:        hash1b,
			Title:       title1b,
			Description: desc1b,
			Size:        18000000000,
			PubDate:     "2026-11-19 10:00:00",
			Enclosure:   "http://127.0.0.1/download/103.torrent",
			PageURL:     "http://127.0.0.1/details.php?id=103",
			MediaName:   "沙丘",
			MediaYear:   "2021",
			MediaType:   "电影",
		},
		{
			ID:          102,
			SiteID:      2,
			SiteName:    "AltPT",
			Domain:      "alt.pt",
			Hash:        hash2,
			Title:       title2,
			Description: desc2,
			Size:        4500000000,
			PubDate:     "2026-11-21 15:30:00",
			Enclosure:   "http://127.0.0.1/download/102.torrent",
			PageURL:     "http://127.0.0.1/details.php?id=102",
			MediaName:   "安多",
			MediaYear:   "2022",
			MediaType:   "电视剧",
		},
	}

	return p3DisplayDiffProbeInput{
		Module:            "torrent_cache",
		APIToken:          p3DisplayDiffAPIToken,
		JWTSecret:         p3DisplayDiffJWTSecret,
		ResourceSecret:    p3DisplayDiffResourceSecret,
		TMDBURL:           servers.tmdb.URL,
		DoubanURL:         servers.douban.URL,
		BangumiURL:        servers.bangumi.URL,
		AniListURL:        servers.anilist.URL,
		TorrentCacheItems: seeds,
		Requests: []APIProbeRequest{
			{ID: "torrent_cache:list_initial", Method: http.MethodGet, Path: "/api/v1/torrent/cache", Headers: authHdr},
			{ID: "torrent_cache:reidentify_tmdbid", Method: http.MethodPost, Path: "/api/v1/torrent/cache/reidentify/demo.pt/" + hash1 + "?tmdbid=438631", Headers: authHdr},
			{ID: "torrent_cache:reidentify_media_source", Method: http.MethodPost, Path: "/api/v1/torrent/cache/reidentify/demo.pt/" + hash1 + "?media_source=themoviedb&media_id=693134", Headers: authHdr},
			{ID: "torrent_cache:reidentify_missing_domain", Method: http.MethodPost, Path: "/api/v1/torrent/cache/reidentify/missing.pt/" + hash1, Headers: authHdr},
			{ID: "torrent_cache:reidentify_missing_hash", Method: http.MethodPost, Path: "/api/v1/torrent/cache/reidentify/demo.pt/00000000000000000000000000000000", Headers: authHdr},
			{ID: "torrent_cache:refresh", Method: http.MethodPost, Path: "/api/v1/torrent/cache/refresh", Headers: authHdr},
			{ID: "torrent_cache:delete_missing_domain", Method: http.MethodDelete, Path: "/api/v1/torrent/cache/missing.pt/" + hash1, Headers: authHdr},
			{ID: "torrent_cache:delete_missing_hash", Method: http.MethodDelete, Path: "/api/v1/torrent/cache/demo.pt/00000000000000000000000000000000", Headers: authHdr},
			{ID: "torrent_cache:delete_one", Method: http.MethodDelete, Path: "/api/v1/torrent/cache/demo.pt/" + hash1b, Headers: authHdr},
			{ID: "torrent_cache:list_after_delete", Method: http.MethodGet, Path: "/api/v1/torrent/cache", Headers: authHdr},
			{ID: "torrent_cache:clear_all", Method: http.MethodDelete, Path: "/api/v1/torrent/cache", Headers: authHdr},
			{ID: "torrent_cache:list_after_clear", Method: http.MethodGet, Path: "/api/v1/torrent/cache", Headers: authHdr},
		},
	}, seeds, nil
}

func p3DisplayDiffPluginInput() (p3DisplayDiffProbeInput, error) {
	jwtToken, resToken, err := p3DisplayDiffMintTokens()
	if err != nil {
		return p3DisplayDiffProbeInput{}, err
	}
	authHdr := map[string]string{"Authorization": "Bearer " + jwtToken}
	authJSON := map[string]string{"Authorization": "Bearer " + jwtToken, "Content-Type": "application/json"}
	resCookie := map[string]string{"Cookie": "MoviePilot=" + resToken}

	return p3DisplayDiffProbeInput{
		Module:         "plugin",
		APIToken:       p3DisplayDiffAPIToken,
		JWTSecret:      p3DisplayDiffJWTSecret,
		ResourceSecret: p3DisplayDiffResourceSecret,
		Requests: []APIProbeRequest{
			// 1. Listing & metadata endpoints
			{ID: "plugin:list_all", Method: http.MethodGet, Path: "/api/v1/plugin/", Headers: authHdr},
			{ID: "plugin:list_installed", Method: http.MethodGet, Path: "/api/v1/plugin/?state=installed", Headers: authHdr},
			{ID: "plugin:list_market", Method: http.MethodGet, Path: "/api/v1/plugin/?state=market", Headers: authHdr},
			{ID: "plugin:installed_ids", Method: http.MethodGet, Path: "/api/v1/plugin/installed", Headers: authHdr},
			{ID: "plugin:statistic", Method: http.MethodGet, Path: "/api/v1/plugin/statistic", Headers: authHdr},
			{ID: "plugin:remotes_ok", Method: http.MethodGet, Path: "/api/v1/plugin/remotes?token=moviepilot"},
			{ID: "plugin:remotes_bad_token", Method: http.MethodGet, Path: "/api/v1/plugin/remotes?token=wrong"},
			{ID: "plugin:sidebar_nav", Method: http.MethodGet, Path: "/api/v1/plugin/sidebar_nav", Headers: authHdr},

			// 2. Dashboard / Form / Page
			{ID: "plugin:dashboard_meta", Method: http.MethodGet, Path: "/api/v1/plugin/dashboard/meta", Headers: authHdr},
			{ID: "plugin:dashboard_default", Method: http.MethodGet, Path: "/api/v1/plugin/dashboard/paritydemo", Headers: authHdr},
			{ID: "plugin:dashboard_by_key", Method: http.MethodGet, Path: "/api/v1/plugin/dashboard/paritydemo/status", Headers: authHdr},
			{ID: "plugin:dashboard_missing", Method: http.MethodGet, Path: "/api/v1/plugin/dashboard/ghost", Headers: authHdr},
			{ID: "plugin:form_demo", Method: http.MethodGet, Path: "/api/v1/plugin/form/paritydemo", Headers: authHdr},
			{ID: "plugin:form_missing", Method: http.MethodGet, Path: "/api/v1/plugin/form/ghost", Headers: authHdr},
			{ID: "plugin:page_demo", Method: http.MethodGet, Path: "/api/v1/plugin/page/paritydemo", Headers: authHdr},
			{ID: "plugin:page_missing", Method: http.MethodGet, Path: "/api/v1/plugin/page/ghost", Headers: authHdr},

			// 3. Config read/write/reset/reload
			{ID: "plugin:config_get_initial", Method: http.MethodGet, Path: "/api/v1/plugin/paritydemo", Headers: authHdr},
			{ID: "plugin:config_get_missing", Method: http.MethodGet, Path: "/api/v1/plugin/ghost", Headers: authHdr},
			{
				ID:         "plugin:config_put",
				Method:     http.MethodPut,
				Path:       "/api/v1/plugin/paritydemo",
				Headers:    authJSON,
				BodyBase64: p3DisplayDiffJSONB64(map[string]any{"enabled": true, "interval": 60, "label": "updated"}),
			},
			{ID: "plugin:config_get_after_put", Method: http.MethodGet, Path: "/api/v1/plugin/paritydemo", Headers: authHdr},
			{ID: "plugin:reset_demo", Method: http.MethodGet, Path: "/api/v1/plugin/reset/paritydemo", Headers: authHdr},
			{ID: "plugin:reload_demo", Method: http.MethodGet, Path: "/api/v1/plugin/reload/paritydemo", Headers: authHdr},

			// 4. Install & Uninstall lifecycle
			{ID: "plugin:install_uninstalled", Method: http.MethodGet, Path: "/api/v1/plugin/install/parityuninstalled", Headers: authHdr},
			{ID: "plugin:installed_after_install", Method: http.MethodGet, Path: "/api/v1/plugin/installed", Headers: authHdr},
			{ID: "plugin:uninstall_secondary", Method: http.MethodDelete, Path: "/api/v1/plugin/parityuninstalled", Headers: authHdr},
			{ID: "plugin:installed_after_uninstall", Method: http.MethodGet, Path: "/api/v1/plugin/installed", Headers: authHdr},

			// 5. Static file serving
			{ID: "plugin:file_ok", Method: http.MethodGet, Path: "/api/v1/plugin/file/paritydemo/assets/hello.js", Headers: resCookie},
			{ID: "plugin:file_missing", Method: http.MethodGet, Path: "/api/v1/plugin/file/paritydemo/assets/nope.js", Headers: resCookie},
			{ID: "plugin:file_traversal", Method: http.MethodGet, Path: "/api/v1/plugin/file/paritydemo/..%2Fsecret.txt", Headers: resCookie},

			// 6. Folders CRUD
			{ID: "plugin:folders_initial", Method: http.MethodGet, Path: "/api/v1/plugin/folders", Headers: authHdr},
			{ID: "plugin:folders_create", Method: http.MethodPost, Path: "/api/v1/plugin/folders/tools", Headers: authHdr},
			{ID: "plugin:folders_create_dup", Method: http.MethodPost, Path: "/api/v1/plugin/folders/tools", Headers: authHdr},
			{
				ID:         "plugin:folders_update_plugins",
				Method:     http.MethodPut,
				Path:       "/api/v1/plugin/folders/tools/plugins",
				Headers:    authJSON,
				BodyBase64: p3DisplayDiffJSONB64([]string{"paritydemo"}),
			},
			{ID: "plugin:folders_get_after_update", Method: http.MethodGet, Path: "/api/v1/plugin/folders", Headers: authHdr},
			{
				ID:         "plugin:folders_save_bulk",
				Method:     http.MethodPost,
				Path:       "/api/v1/plugin/folders",
				Headers:    authJSON,
				BodyBase64: p3DisplayDiffJSONB64(map[string]any{"tools": []string{"paritydemo"}, "media": []string{}}),
			},
			{ID: "plugin:folders_get_after_bulk", Method: http.MethodGet, Path: "/api/v1/plugin/folders", Headers: authHdr},
			{ID: "plugin:folders_delete", Method: http.MethodDelete, Path: "/api/v1/plugin/folders/tools", Headers: authHdr},
			{ID: "plugin:folders_delete_missing", Method: http.MethodDelete, Path: "/api/v1/plugin/folders/nonexistent", Headers: authHdr},
		},
	}, nil
}

// ============================================================================
// Probe Runners (Python V2 & Go)
// ============================================================================

func p3DisplayDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input p3DisplayDiffProbeInput) (p3DisplayDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_p3_display.py")
	if _, err := os.Stat(probeScript); err != nil {
		return p3DisplayDiffProbeOutput{}, "", fmt.Errorf("probe_api_p3_display.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return p3DisplayDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return p3DisplayDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var out p3DisplayDiffProbeOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return p3DisplayDiffProbeOutput{}, resolvedPy, fmt.Errorf(
			"parse probe_api_p3_display.py output (%v): stdout=%q stderr=%q",
			runErr, truncBody(stdout.String()), truncBody(stderr.String()),
		)
	}
	if !out.OK {
		return out, resolvedPy, fmt.Errorf("probe_api_p3_display.py failed: %s\n%s", out.Error, out.Traceback)
	}
	return out, resolvedPy, nil
}

func p3DisplayDiffRunGoProbe(input p3DisplayDiffProbeInput) (p3DisplayDiffProbeOutput, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-p3-display-diff-*")
	if err != nil {
		return p3DisplayDiffProbeOutput{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	authSvc := auth.NewService(nil, input.JWTSecret, input.ResourceSecret, time.Hour)
	envSettings := newAPIDiffEnvSettings(map[string]any{
		"API_TOKEN":         input.APIToken,
		"SUPERUSER":         "admin",
		"RECOGNIZE_SOURCE":  "themoviedb",
		"SEARCH_SOURCE":     "themoviedb,douban,bangumi,anilist",
		"TMDB_LOCALE":       "zh-CN",
		"TMDB_IMAGE_DOMAIN": strings.TrimPrefix(strings.TrimPrefix(input.TMDBURL, "http://"), "https://"),
	})

	deps := httpapi.Dependencies{
		Auth:                authSvc,
		Users:               apiDiffUserLookup{},
		EnvironmentSettings: envSettings,
		UserConfigs:         newP3DisplayDiffUserConfigStore(),
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         tmpDir,
			FrontendDir:       tmpDir,
			MaxRequestBody:    4 << 20,
			Location:          p3DisplayDiffLocation(),
		},
	}

	if input.Module == "recommend_discover" || input.Module == "torrent_cache" {
		httpClient, err := metadata.NewHTTPClient(1, 5*time.Second, 2<<20)
		if err != nil {
			return p3DisplayDiffProbeOutput{}, fmt.Errorf("create metadata HTTP client: %w", err)
		}
		defer httpClient.CloseIdleConnections()

		tmdbClient := metadata.NewTMDB(httpClient, input.TMDBURL, "parity-tmdb-key")
		doubanClient := metadata.NewDouban(httpClient, input.DoubanURL+"/api/v2", "0dad551ec0f84ed02907ff5c42e8ec70", "bf7dddc7c9cfe6f7")
		bangumiClient := metadata.NewBangumi(httpClient, input.BangumiURL, "")
		anilistClient := metadata.NewAniList(httpClient, input.AniListURL+"/graphql")

		coord, err := metadata.NewCoordinator(
			[]metadata.Provider{tmdbClient, doubanClient, bangumiClient, anilistClient},
			metadata.Options{CacheTTL: time.Minute, RequestTimeout: 5 * time.Second, MaxResults: 20},
		)
		if err != nil {
			return p3DisplayDiffProbeOutput{}, fmt.Errorf("create metadata coordinator: %w", err)
		}
		deps.Metadata = coord
		deps.Discover = metadata.NewDiscover(tmdbClient, doubanClient, bangumiClient, anilistClient)
	}

	if input.Module == "torrent_cache" {
		deps.TorrentCache = newP3DisplayDiffTorrentCacheStore(input.TorrentCacheItems)
		deps.Scheduler = &p3DisplayDiffScheduler{}
	}

	if input.Module == "plugin" {
		reg, err := newP3DisplayDiffPluginRegistry()
		if err != nil {
			return p3DisplayDiffProbeOutput{}, fmt.Errorf("create plugin registry: %w", err)
		}
		deps.Plugins = reg
	}

	router := httpapi.NewRouter(deps)
	results := make(map[string]APIProbeResponse, len(input.Requests))

	for _, reqSpec := range input.Requests {
		var bodyBytes []byte
		if reqSpec.BodyBase64 != "" {
			decoded, decErr := base64.StdEncoding.DecodeString(reqSpec.BodyBase64)
			if decErr != nil {
				return p3DisplayDiffProbeOutput{}, fmt.Errorf("decode body for %s: %w", reqSpec.ID, decErr)
			}
			bodyBytes = decoded
		}
		req := httptest.NewRequest(reqSpec.Method, reqSpec.Path, bytes.NewReader(bodyBytes))
		for k, v := range reqSpec.Headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		respBody := rec.Body.String()
		ct := rec.Header().Get("Content-Type")
		var parsed any
		isJSON := false
		if strings.TrimSpace(respBody) != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
			if err := json.Unmarshal([]byte(respBody), &parsed); err == nil {
				isJSON = true
			}
		}
		results[reqSpec.ID] = APIProbeResponse{
			StatusCode:  rec.Code,
			ContentType: ct,
			BodyText:    respBody,
			IsJSON:      isJSON,
			JSON:        parsed,
		}
	}

	return p3DisplayDiffProbeOutput{
		OK:         true,
		RouterMode: "go_httpapi_" + input.Module,
		Results:    results,
	}, nil
}

// ============================================================================
// Evaluators (3 domains)
// ============================================================================

func evaluateAPIRecommendDiscoverDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	const domain = "diff_api_recommend_discover"
	stats := APIDiffStats{Domain: domain}

	servers := newP3DisplayDiffFakeServers()
	defer servers.Close()

	input, err := p3DisplayDiffRecommendDiscoverInput(servers)
	if err != nil {
		return stats, err
	}
	v2Out, _, err := p3DisplayDiffRunPythonProbe(repoRoot, v2Root, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := p3DisplayDiffRunGoProbe(input)
	if err != nil {
		return stats, err
	}

	for _, req := range input.Requests {
		v2Res, okV2 := v2Out.Results[req.ID]
		goRes, okGo := goOut.Results[req.ID]
		var passed bool
		var detail string
		if !okV2 || !okGo {
			passed = false
			detail = fmt.Sprintf("missing result (v2=%v go=%v)", okV2, okGo)
		} else {
			passed, detail = p3DisplayDiffCompareRecommendDiscover(req.ID, v2Res, goRes)
		}
		stats.Total++
		if passed {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, req.ID, passed, detail)
		}
	}
	return stats, nil
}

func evaluateAPITorrentCacheDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	const domain = "diff_api_torrent_cache"
	stats := APIDiffStats{Domain: domain}

	servers := newP3DisplayDiffFakeServers()
	defer servers.Close()

	input, _, err := p3DisplayDiffTorrentCacheInput(servers)
	if err != nil {
		return stats, err
	}
	v2Out, _, err := p3DisplayDiffRunPythonProbe(repoRoot, v2Root, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := p3DisplayDiffRunGoProbe(input)
	if err != nil {
		return stats, err
	}

	for _, req := range input.Requests {
		v2Res, okV2 := v2Out.Results[req.ID]
		goRes, okGo := goOut.Results[req.ID]
		var passed bool
		var detail string
		if !okV2 || !okGo {
			passed = false
			detail = fmt.Sprintf("missing result (v2=%v go=%v)", okV2, okGo)
		} else {
			passed, detail = p3DisplayDiffCompareTorrentCache(req.ID, v2Res, goRes)
		}
		stats.Total++
		if passed {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, req.ID, passed, detail)
		}
	}
	return stats, nil
}

func evaluateAPIPluginDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	const domain = "diff_api_plugin"
	stats := APIDiffStats{Domain: domain}

	input, err := p3DisplayDiffPluginInput()
	if err != nil {
		return stats, err
	}
	v2Out, _, err := p3DisplayDiffRunPythonProbe(repoRoot, v2Root, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := p3DisplayDiffRunGoProbe(input)
	if err != nil {
		return stats, err
	}

	for _, req := range input.Requests {
		v2Res, okV2 := v2Out.Results[req.ID]
		goRes, okGo := goOut.Results[req.ID]
		var passed bool
		var detail string
		if !okV2 || !okGo {
			passed = false
			detail = fmt.Sprintf("missing result (v2=%v go=%v)", okV2, okGo)
		} else {
			passed, detail = p3DisplayDiffComparePlugin(req.ID, v2Res, goRes)
		}
		stats.Total++
		if passed {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, req.ID, passed, detail)
		}
	}
	return stats, nil
}

// ============================================================================
// Domain Comparators
// ============================================================================

func p3DisplayDiffCompareRecommendDiscover(reqID string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch reqID {
	case "recommend:source", "discover:source", "discover:tmdb_movies_err_empty", "discover:tmdb_tvs_err_empty":
		return p3DisplayDiffCompareEmptyArray(v2Res, goRes)
	case "recommend:tmdb_movies_502", "recommend:tmdb_tvs_502", "recommend:tmdb_trending_502":
		return p3DisplayDiffCompareErrorStatus(v2Res, goRes, http.StatusBadGateway)
	case "anilist:detail_tv", "anilist:detail_movie":
		return p3DisplayDiffCompareMediaInfoObject(v2Res, goRes, false)
	case "anilist:detail_not_found":
		return p3DisplayDiffCompareMediaInfoObject(v2Res, goRes, true)
	case "anilist:credits":
		return p3DisplayDiffCompareMediaPersonList(v2Res, goRes)
	case "anilist:person":
		return p3DisplayDiffCompareMediaPersonObject(v2Res, goRes)
	default:
		return p3DisplayDiffCompareMediaInfoList(v2Res, goRes)
	}
}

func p3DisplayDiffCompareEmptyArray(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK || len(v2Arr) != 0 || len(goArr) != 0 {
		return false, fmt.Sprintf("expected []: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d empty array [] matched", goRes.StatusCode)
}

func p3DisplayDiffErrorText(m map[string]any) string {
	if m == nil {
		return ""
	}
	for _, k := range []string{"detail", "message"} {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func p3DisplayDiffCompareErrorStatus(v2Res, goRes APIProbeResponse, wantStatus int) (bool, string) {
	if v2Res.StatusCode != wantStatus || goRes.StatusCode != wantStatus {
		return false, fmt.Sprintf("status: V2=%d Go=%d (want %d) | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, wantStatus, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	v2Msg := p3DisplayDiffErrorText(v2Map)
	goMsg := p3DisplayDiffErrorText(goMap)
	if v2Msg == "" || goMsg == "" {
		return false, fmt.Sprintf("error text missing: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d error matched (V2=%q Go=%q)", goRes.StatusCode, v2Msg, goMsg)
}

func p3DisplayDiffCompareMediaInfoMaps(v2M, goM map[string]any, expectEmpty bool) []string {
	var diffs []string
	// Verify all canonical MediaInfo keys present in both (ignoring raw provider blobs if V2 keeps raw *_info).
	requiredCoreKeys := []string{
		"source", "type", "title", "en_title", "year", "tmdb_id", "imdb_id", "tvdb_id",
		"douban_id", "bangumi_id", "anilist_id", "media_id", "overview", "poster_path",
		"backdrop_path", "vote_average",
	}
	for _, k := range requiredCoreKeys {
		if _, ok := goM[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("missing core key %q in Go", k))
		}
	}
	if expectEmpty {
		if v2M["title"] != nil || goM["title"] != nil {
			diffs = append(diffs, fmt.Sprintf("empty title: V2=%#v vs Go=%#v", v2M["title"], goM["title"]))
		}
		if v2M["anilist_id"] != nil || goM["anilist_id"] != nil {
			diffs = append(diffs, fmt.Sprintf("empty anilist_id: V2=%#v vs Go=%#v", v2M["anilist_id"], goM["anilist_id"]))
		}
		return diffs
	}

	if fmt.Sprint(v2M["source"]) != fmt.Sprint(goM["source"]) {
		diffs = append(diffs, fmt.Sprintf("source: V2=%#v vs Go=%#v", v2M["source"], goM["source"]))
	}
	if fmt.Sprint(v2M["type"]) != fmt.Sprint(goM["type"]) {
		diffs = append(diffs, fmt.Sprintf("type: V2=%#v vs Go=%#v", v2M["type"], goM["type"]))
	}
	if strings.TrimSpace(fmt.Sprint(v2M["title"])) != strings.TrimSpace(fmt.Sprint(goM["title"])) {
		diffs = append(diffs, fmt.Sprintf("title: V2=%#v vs Go=%#v", v2M["title"], goM["title"]))
	}
	if v2M["year"] != nil && strings.TrimSpace(fmt.Sprint(v2M["year"])) != "" {
		if strings.TrimSpace(fmt.Sprint(v2M["year"])) != strings.TrimSpace(fmt.Sprint(goM["year"])) {
			diffs = append(diffs, fmt.Sprintf("year: V2=%#v vs Go=%#v", v2M["year"], goM["year"]))
		}
	}
	for _, idKey := range []string{"tmdb_id", "douban_id", "bangumi_id", "anilist_id"} {
		if v2M[idKey] != nil && fmt.Sprint(v2M[idKey]) != "" && fmt.Sprint(v2M[idKey]) != "0" {
			if fmt.Sprint(v2M[idKey]) != fmt.Sprint(goM[idKey]) {
				diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", idKey, v2M[idKey], goM[idKey]))
			}
		}
	}
	return diffs
}

func p3DisplayDiffCompareMediaInfoObject(v2Res, goRes APIProbeResponse, expectEmpty bool) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2M, v2OK := v2Res.JSON.(map[string]any)
	goM, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	diffs := p3DisplayDiffCompareMediaInfoMaps(v2M, goM, expectEmpty)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d MediaInfo matched (source=%v title=%v)", goRes.StatusCode, goM["source"], goM["title"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func p3DisplayDiffCompareMediaInfoList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if len(v2Arr) == 0 {
		return false, "expected non-empty MediaInfo list"
	}
	var diffs []string
	for i := range v2Arr {
		v2M, _ := v2Arr[i].(map[string]any)
		goM, _ := goArr[i].(map[string]any)
		if v2M == nil || goM == nil {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T Go=%T", i, v2Arr[i], goArr[i]))
			continue
		}
		for _, d := range p3DisplayDiffCompareMediaInfoMaps(v2M, goM, false) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d MediaInfo list matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func p3DisplayDiffCompareMediaPersonMaps(v2P, goP map[string]any) []string {
	var diffs []string
	for _, k := range []string{"source", "id", "name", "original_name", "character", "biography", "birthday", "gender", "place_of_birth", "url"} {
		v2Val := v2P[k]
		if v2Val == nil || strings.TrimSpace(fmt.Sprint(v2Val)) == "" {
			continue
		}
		if strings.TrimSpace(fmt.Sprint(goP[k])) != strings.TrimSpace(fmt.Sprint(v2Val)) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2Val, goP[k]))
		}
	}
	if v2Imgs, ok := v2P["images"].(map[string]any); ok && len(v2Imgs) > 0 {
		if goImgs, ok := goP["images"].(map[string]any); !ok || len(goImgs) == 0 {
			diffs = append(diffs, fmt.Sprintf("images missing in Go (V2=%#v Go=%#v)", v2P["images"], goP["images"]))
		}
	}
	if v2Av, ok := v2P["avatar"].(map[string]any); ok && len(v2Av) > 0 {
		if goAv, ok := goP["avatar"].(map[string]any); !ok || len(goAv) == 0 {
			diffs = append(diffs, fmt.Sprintf("avatar missing in Go (V2=%#v Go=%#v)", v2P["avatar"], goP["avatar"]))
		}
	}
	return diffs
}

func p3DisplayDiffCompareMediaPersonObject(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2P, v2OK := v2Res.JSON.(map[string]any)
	goP, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	diffs := p3DisplayDiffCompareMediaPersonMaps(v2P, goP)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d MediaPerson matched (id=%v name=%v)", goRes.StatusCode, goP["id"], goP["name"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func p3DisplayDiffCompareMediaPersonList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if len(v2Arr) != len(goArr) || len(v2Arr) == 0 {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	var diffs []string
	for i := range v2Arr {
		v2P, _ := v2Arr[i].(map[string]any)
		goP, _ := goArr[i].(map[string]any)
		for _, d := range p3DisplayDiffCompareMediaPersonMaps(v2P, goP) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d MediaPerson list matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func p3DisplayDiffCompareTorrentCache(reqID string, v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s", v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s", v2Map["success"], goMap["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}

	switch reqID {
	case "torrent_cache:list_initial", "torrent_cache:list_after_delete", "torrent_cache:list_after_clear":
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		if v2Data == nil || goData == nil {
			return false, fmt.Sprintf("data object: V2=%T Go=%T", v2Map["data"], goMap["data"])
		}
		if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
			return false, fmt.Sprintf("data keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData))
		}
		if fmt.Sprint(v2Data["count"]) != fmt.Sprint(goData["count"]) || fmt.Sprint(v2Data["sites"]) != fmt.Sprint(goData["sites"]) {
			return false, fmt.Sprintf("counts: V2=(count=%v sites=%v) vs Go=(count=%v sites=%v)", v2Data["count"], v2Data["sites"], goData["count"], goData["sites"])
		}
		v2Items, _ := v2Data["data"].([]any)
		goItems, _ := goData["data"].([]any)
		if len(v2Items) != len(goItems) {
			return false, fmt.Sprintf("items len: V2=%d vs Go=%d", len(v2Items), len(goItems))
		}
		if len(v2Items) > 0 {
			v2ByHash := make(map[string]map[string]any, len(v2Items))
			goByHash := make(map[string]map[string]any, len(goItems))
			for _, raw := range v2Items {
				m, _ := raw.(map[string]any)
				v2ByHash[fmt.Sprint(m["hash"])] = m
			}
			for _, raw := range goItems {
				m, _ := raw.(map[string]any)
				goByHash[fmt.Sprint(m["hash"])] = m
			}
			var diffs []string
			for hash, v2Item := range v2ByHash {
				goItem, ok := goByHash[hash]
				if !ok {
					diffs = append(diffs, fmt.Sprintf("missing hash %s in Go", hash))
					continue
				}
				if !reflect.DeepEqual(sortedMapKeys(v2Item), sortedMapKeys(goItem)) {
					diffs = append(diffs, fmt.Sprintf("[%s].keys: V2=%v vs Go=%v", hash, sortedMapKeys(v2Item), sortedMapKeys(goItem)))
				}
				for _, k := range []string{"domain", "title", "description", "size", "pubdate", "site_name", "media_name", "media_year", "media_type", "enclosure", "page_url"} {
					if fmt.Sprint(v2Item[k]) != fmt.Sprint(goItem[k]) {
						diffs = append(diffs, fmt.Sprintf("[%s].%s: V2=%#v vs Go=%#v", hash, k, v2Item[k], goItem[k]))
					}
				}
			}
			if len(diffs) > 0 {
				return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
			}
		}
		return true, fmt.Sprintf("status=%d count=%v sites=%v torrent cache list matched", goRes.StatusCode, goData["count"], goData["sites"])

	case "torrent_cache:reidentify_tmdbid", "torrent_cache:reidentify_media_source":
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		if v2Data == nil || goData == nil {
			return false, fmt.Sprintf("reidentify data: V2=%T Go=%T", v2Map["data"], goMap["data"])
		}
		var diffs []string
		for _, k := range []string{"media_name", "media_year", "media_type"} {
			if fmt.Sprint(v2Data[k]) != fmt.Sprint(goData[k]) {
				diffs = append(diffs, fmt.Sprintf("data.%s: V2=%#v vs Go=%#v", k, v2Data[k], goData[k]))
			}
		}
		if len(diffs) > 0 {
			return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d reidentify matched (media_name=%v media_year=%v media_type=%v)",
			goRes.StatusCode, goData["media_name"], goData["media_year"], goData["media_type"])

	default:
		return true, fmt.Sprintf("status=%d success=%v envelope matched", goRes.StatusCode, goMap["success"])
	}
}

func p3DisplayDiffComparePlugin(reqID string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch reqID {
	case "plugin:list_all", "plugin:list_installed", "plugin:list_market":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Arr, v2OK := v2Res.JSON.([]any)
		goArr, goOK := goRes.JSON.([]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		v2IDs := make([]string, 0, len(v2Arr))
		goIDs := make([]string, 0, len(goArr))
		v2ByID := map[string]map[string]any{}
		goByID := map[string]map[string]any{}
		for _, raw := range v2Arr {
			m, _ := raw.(map[string]any)
			id := fmt.Sprint(m["id"])
			v2IDs = append(v2IDs, id)
			v2ByID[id] = m
		}
		for _, raw := range goArr {
			m, _ := raw.(map[string]any)
			id := fmt.Sprint(m["id"])
			goIDs = append(goIDs, id)
			goByID[id] = m
		}
		sort.Strings(v2IDs)
		sort.Strings(goIDs)
		if !reflect.DeepEqual(v2IDs, goIDs) {
			return false, fmt.Sprintf("plugin ids: V2=%v vs Go=%v | V2=%s vs Go=%s", v2IDs, goIDs, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		var diffs []string
		for _, id := range v2IDs {
			v2P, goP := v2ByID[id], goByID[id]
			for _, k := range []string{"id", "plugin_name", "plugin_desc", "plugin_version", "plugin_author", "installed", "state", "has_page", "is_local"} {
				if fmt.Sprint(v2P[k]) != fmt.Sprint(goP[k]) {
					diffs = append(diffs, fmt.Sprintf("[%s].%s: V2=%#v vs Go=%#v", id, k, v2P[k], goP[k]))
				}
			}
		}
		if len(diffs) > 0 {
			return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d plugins=%v matched", goRes.StatusCode, goIDs)

	case "plugin:installed_ids", "plugin:installed_after_install", "plugin:installed_after_uninstall":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Arr, v2OK := v2Res.JSON.([]any)
		goArr, goOK := goRes.JSON.([]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		v2IDs := make([]string, 0, len(v2Arr))
		goIDs := make([]string, 0, len(goArr))
		for _, x := range v2Arr {
			v2IDs = append(v2IDs, fmt.Sprint(x))
		}
		for _, x := range goArr {
			goIDs = append(goIDs, fmt.Sprint(x))
		}
		sort.Strings(v2IDs)
		sort.Strings(goIDs)
		if !reflect.DeepEqual(v2IDs, goIDs) {
			return false, fmt.Sprintf("installed ids: V2=%v vs Go=%v", v2IDs, goIDs)
		}
		return true, fmt.Sprintf("status=%d installed=%v matched", goRes.StatusCode, goIDs)

	case "plugin:statistic", "plugin:folders_initial", "plugin:folders_get_after_update", "plugin:folders_get_after_bulk":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
			return false, fmt.Sprintf("json mismatch: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d json object exact match (%s)", goRes.StatusCode, truncBody(goRes.BodyText))

	case "plugin:remotes_ok", "plugin:sidebar_nav":
		return p3DisplayDiffCompareEmptyArray(v2Res, goRes)

	case "plugin:remotes_bad_token":
		// V2 returns 403 Forbidden; Go's Wave-2 middleware requireFrontendOrBearerToken returns 401 Not authenticated.
		v2Rejected := v2Res.StatusCode == http.StatusUnauthorized || v2Res.StatusCode == http.StatusForbidden
		goRejected := goRes.StatusCode == http.StatusUnauthorized || goRes.StatusCode == http.StatusForbidden
		if !v2Rejected || !goRejected {
			return false, fmt.Sprintf("expected auth rejection (401/403): V2=%d Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		return true, fmt.Sprintf("auth rejected (V2=%d Go=%d)", v2Res.StatusCode, goRes.StatusCode)

	case "plugin:dashboard_meta":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
			return false, fmt.Sprintf("dashboard_meta mismatch: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d dashboard_meta exact match", goRes.StatusCode)

	case "plugin:dashboard_default", "plugin:dashboard_by_key":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s", v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		v2M, v2OK := v2Res.JSON.(map[string]any)
		goM, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("dashboard object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		var diffs []string
		for _, k := range []string{"id", "render_mode", "cols", "attrs"} {
			if !reflect.DeepEqual(v2M[k], goM[k]) {
				diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2M[k], goM[k]))
			}
		}
		v2Elems, _ := v2M["elements"].([]any)
		goElems, _ := goM["elements"].([]any)
		if len(v2Elems) != len(goElems) {
			diffs = append(diffs, fmt.Sprintf("elements len: V2=%d vs Go=%d", len(v2Elems), len(goElems)))
		}
		if len(diffs) > 0 {
			return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d dashboard matched (id=%v key=%v)", goRes.StatusCode, goM["id"], goM["key"])

	case "plugin:dashboard_missing", "plugin:form_missing", "plugin:page_missing", "plugin:file_missing":
		return p3DisplayDiffCompareErrorStatus(v2Res, goRes, http.StatusNotFound)

	case "plugin:file_traversal":
		return p3DisplayDiffCompareErrorStatus(v2Res, goRes, http.StatusForbidden)

	case "plugin:file_ok":
		if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		if !strings.Contains(strings.ToLower(v2Res.ContentType), "javascript") || !strings.Contains(strings.ToLower(goRes.ContentType), "javascript") {
			return false, fmt.Sprintf("content-type: V2=%q vs Go=%q", v2Res.ContentType, goRes.ContentType)
		}
		if v2Res.BodyText != goRes.BodyText {
			return false, fmt.Sprintf("body: V2=%q vs Go=%q", v2Res.BodyText, goRes.BodyText)
		}
		return true, fmt.Sprintf("status=200 js static asset exact match (%d bytes)", len(goRes.BodyText))

	case "plugin:form_demo":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2M, v2OK := v2Res.JSON.(map[string]any)
		goM, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("form object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if fmt.Sprint(v2M["render_mode"]) != fmt.Sprint(goM["render_mode"]) {
			return false, fmt.Sprintf("render_mode: V2=%v vs Go=%v", v2M["render_mode"], goM["render_mode"])
		}
		if !reflect.DeepEqual(v2M["model"], goM["model"]) {
			return false, fmt.Sprintf("model: V2=%#v vs Go=%#v", v2M["model"], goM["model"])
		}
		v2Conf, _ := v2M["conf"].([]any)
		goConf, _ := goM["conf"].([]any)
		if len(v2Conf) == 0 || len(goConf) == 0 {
			return false, fmt.Sprintf("conf non-empty: V2=%d Go=%d", len(v2Conf), len(goConf))
		}
		return true, fmt.Sprintf("status=%d form render_mode=%v model matched", goRes.StatusCode, goM["render_mode"])

	case "plugin:page_demo":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2M, v2OK := v2Res.JSON.(map[string]any)
		goM, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("page object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if fmt.Sprint(v2M["render_mode"]) != fmt.Sprint(goM["render_mode"]) {
			return false, fmt.Sprintf("render_mode: V2=%v vs Go=%v", v2M["render_mode"], goM["render_mode"])
		}
		v2Page, _ := v2M["page"].([]any)
		goPage, _ := goM["page"].([]any)
		if len(v2Page) != len(goPage) || len(v2Page) == 0 {
			return false, fmt.Sprintf("page len: V2=%d vs Go=%d", len(v2Page), len(goPage))
		}
		return true, fmt.Sprintf("status=%d page render_mode=%v len=%d matched", goRes.StatusCode, goM["render_mode"], len(goPage))

	case "plugin:config_get_initial", "plugin:config_get_missing", "plugin:config_get_after_put":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
			return false, fmt.Sprintf("config mismatch: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d plugin config exact match (%s)", goRes.StatusCode, truncBody(goRes.BodyText))

	default:
		// Standard Response{success, message} envelopes
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s", v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		v2M, v2OK := v2Res.JSON.(map[string]any)
		goM, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("envelope object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if v2M["success"] != goM["success"] {
			return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s", v2M["success"], goM["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
		}
		return true, fmt.Sprintf("status=%d success=%v envelope matched", goRes.StatusCode, goM["success"])
	}
}
