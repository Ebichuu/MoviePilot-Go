package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subtitle"
)

const (
	searchMediaDiffAPIToken       = "parity-sm-api-token-2026"
	searchMediaDiffJWTSecret      = "parity-sm-jwt-secret-2026"
	searchMediaDiffResourceSecret = "parity-sm-resource-secret-2026"
)

type searchMediaDiffProbeInput struct {
	Module         string            `json:"module"`
	APIToken       string            `json:"api_token"`
	JWTSecret      string            `json:"jwt_secret"`
	ResourceSecret string            `json:"resource_secret"`
	TMDBURL        string            `json:"tmdb_url,omitempty"`
	DoubanURL      string            `json:"douban_url,omitempty"`
	BangumiURL     string            `json:"bangumi_url,omitempty"`
	IndexerURL     string            `json:"indexer_url,omitempty"`
	Requests       []APIProbeRequest `json:"requests"`
}

type searchMediaDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
}

// ============================================================================
// Shared Local Fake External Servers (TMDB / Douban / Bangumi / Indexer+Sub)
// ============================================================================

type searchMediaDiffFakeServers struct {
	tmdb    *httptest.Server
	douban  *httptest.Server
	bangumi *httptest.Server
	indexer *httptest.Server
}

func newSearchMediaDiffFakeServers() *searchMediaDiffFakeServers {
	s := &searchMediaDiffFakeServers{}
	s.tmdb = httptest.NewServer(http.HandlerFunc(searchMediaDiffHandleTMDB))
	s.douban = httptest.NewServer(http.HandlerFunc(searchMediaDiffHandleDouban))
	s.bangumi = httptest.NewServer(http.HandlerFunc(searchMediaDiffHandleBangumi))
	s.indexer = httptest.NewServer(http.HandlerFunc(searchMediaDiffHandleIndexer))
	return s
}

func (s *searchMediaDiffFakeServers) Close() {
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
	if s.indexer != nil {
		s.indexer.Close()
	}
}

func searchMediaDiffWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func searchMediaDiffHandleTMDB(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))

	// Dummy image bytes for local scrape / obtain_images calls.
	if strings.HasPrefix(p, "/t/p/") {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9})
		return
	}

	duneSummary := map[string]any{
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
	dune2Summary := map[string]any{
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
	dune3Summary := map[string]any{
		"id":                999003,
		"media_type":        "movie",
		"title":             "沙丘：救世主",
		"original_title":    "Dune: Messiah",
		"original_language": "en",
		"release_date":      "2026-12-18",
		"overview":          "保罗统治帝国十二年后的故事。",
		"poster_path":       "/dune3_poster.jpg",
		"backdrop_path":     "/dune3_backdrop.jpg",
		"vote_average":      7.9,
		"vote_count":        100,
		"popularity":        60.0,
		"genre_ids":         []int{878},
		"adult":             false,
	}
	andorSummary := map[string]any{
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

	switch p {
	case "/3/search/multi":
		results := []any{}
		if strings.Contains(q, "dune") || strings.Contains(q, "沙丘") {
			results = append(results, duneSummary, dune2Summary)
		}
		if strings.Contains(q, "andor") || strings.Contains(q, "安多") {
			results = append(results, andorSummary)
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/search/movie":
		results := []any{}
		if strings.Contains(q, "dune") || strings.Contains(q, "沙丘") {
			results = append(results, duneSummary)
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/search/tv":
		results := []any{}
		if strings.Contains(q, "andor") || strings.Contains(q, "安多") {
			results = append(results, andorSummary)
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/search/collection":
		results := []any{}
		if strings.Contains(q, "dune") || strings.Contains(q, "沙丘") {
			results = append(results, map[string]any{
				"id":                726871,
				"name":              "沙丘系列",
				"original_name":     "Dune Collection",
				"original_language": "en",
				"overview":          "丹尼斯·维伦纽瓦执导的沙丘科幻电影系列。",
				"poster_path":       "/dune_col.jpg",
				"backdrop_path":     "/dune_col_bg.jpg",
				"adult":             false,
			})
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/search/person":
		results := []any{}
		if strings.Contains(q, "timothee") || strings.Contains(q, "chalamet") || strings.Contains(q, "甜茶") {
			results = append(results, map[string]any{
				"id":                   1190668,
				"name":                 "Timothée Chalamet",
				"original_name":        "Timothée Chalamet",
				"gender":               2,
				"known_for_department": "Acting",
				"popularity":           88.4,
				"profile_path":         "/chalamet.jpg",
			})
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": results, "total_pages": 1, "total_results": len(results),
		})
	case "/3/movie/438631":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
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
			"tagline":           "恐惧是思维的杀手。",
			"adult":             false,
			"genres": []map[string]any{
				{"id": 878, "name": "科幻"},
				{"id": 12, "name": "冒险"},
			},
			"production_countries": []map[string]any{
				{"iso_3166_1": "US", "name": "United States of America"},
			},
			"belongs_to_collection": map[string]any{
				"id":   726871,
				"name": "沙丘系列",
			},
			"external_ids": map[string]any{"imdb_id": "tt1160419"},
			"alternative_titles": map[string]any{
				"titles": []map[string]any{
					{"iso_3166_1": "US", "title": "Dune: Part One"},
					{"iso_3166_1": "CN", "title": "沙丘"},
				},
			},
			"translations": map[string]any{
				"translations": []map[string]any{
					{"iso_3166_1": "US", "iso_639_1": "en", "data": map[string]any{"title": "Dune"}},
					{"iso_3166_1": "CN", "iso_639_1": "zh", "data": map[string]any{"title": "沙丘"}},
				},
			},
			"credits": map[string]any{
				"cast": []map[string]any{
					{"id": 1190668, "name": "Timothée Chalamet", "character": "Paul Atreides", "profile_path": "/chalamet.jpg", "gender": 2, "order": 0},
					{"id": 933238, "name": "Rebecca Ferguson", "character": "Lady Jessica", "profile_path": "/ferguson.jpg", "gender": 1, "order": 1},
				},
				"crew": []map[string]any{
					{"id": 137427, "name": "Denis Villeneuve", "job": "Director", "department": "Directing", "profile_path": "/villeneuve.jpg"},
				},
			},
			"casts": map[string]any{
				"cast": []map[string]any{
					{"id": 1190668, "name": "Timothée Chalamet", "character": "Paul Atreides", "profile_path": "/chalamet.jpg", "gender": 2, "order": 0},
					{"id": 933238, "name": "Rebecca Ferguson", "character": "Lady Jessica", "profile_path": "/ferguson.jpg", "gender": 1, "order": 1},
				},
				"crew": []map[string]any{
					{"id": 137427, "name": "Denis Villeneuve", "job": "Director", "department": "Directing", "profile_path": "/villeneuve.jpg"},
				},
			},
			"release_dates": map[string]any{"results": []any{}},
		})
	case "/3/movie/438631/external_ids":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"id": 438631, "imdb_id": "tt1160419"})
	case "/3/movie/438631/images":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":        438631,
			"posters":   []map[string]any{{"file_path": "/dune_poster.jpg", "vote_average": 5.5, "vote_count": 10}},
			"backdrops": []map[string]any{{"file_path": "/dune_backdrop.jpg", "vote_average": 5.5, "vote_count": 10}},
			"logos":     []map[string]any{{"file_path": "/dune_logo.png", "vote_average": 5.5, "vote_count": 10}},
		})
	case "/3/movie/438631/similar":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": []any{dune2Summary}, "total_pages": 1, "total_results": 1,
		})
	case "/3/movie/438631/recommendations":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": []any{dune2Summary, dune3Summary}, "total_pages": 1, "total_results": 2,
		})
	case "/3/movie/438631/credits":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id": 438631,
			"cast": []map[string]any{
				{"id": 1190668, "name": "Timothée Chalamet", "original_name": "Timothée Chalamet", "character": "Paul Atreides", "profile_path": "/chalamet.jpg", "gender": 2},
				{"id": 933238, "name": "Rebecca Ferguson", "original_name": "Rebecca Ferguson", "character": "Lady Jessica", "profile_path": "/ferguson.jpg", "gender": 1},
			},
			"crew": []map[string]any{
				{"id": 137427, "name": "Denis Villeneuve", "job": "Director", "profile_path": "/villeneuve.jpg"},
			},
		})
	case "/3/tv/83867":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":                 83867,
			"name":               "安多",
			"original_name":      "Andor",
			"original_language":  "en",
			"first_air_date":     "2022-09-21",
			"last_air_date":      "2025-05-13",
			"overview":           "卡西安·安多踏上反抗帝国的道路。",
			"poster_path":        "/andor_poster.jpg",
			"backdrop_path":      "/andor_backdrop.jpg",
			"vote_average":       8.3,
			"vote_count":         1850,
			"popularity":         95.2,
			"episode_run_time":   []int{45},
			"number_of_seasons":  2,
			"number_of_episodes": 24,
			"origin_country":     []string{"US"},
			"status":             "Ended",
			"adult":              false,
			"genres": []map[string]any{
				{"id": 10765, "name": "Sci-Fi & Fantasy"},
				{"id": 18, "name": "剧情"},
			},
			"seasons": []map[string]any{
				{"season_number": 0, "episode_count": 1, "name": "特别篇", "air_date": "2022-09-01", "overview": "幕后特辑", "poster_path": "/andor_s0.jpg", "vote_average": 7.5},
				{"season_number": 1, "episode_count": 12, "name": "第 1 季", "air_date": "2022-09-21", "overview": "第一季剧情", "poster_path": "/andor_s1.jpg", "vote_average": 8.4},
				{"season_number": 2, "episode_count": 12, "name": "第 2 季", "air_date": "2025-04-22", "overview": "第二季剧情", "poster_path": "/andor_s2.jpg", "vote_average": 8.6},
			},
			"episode_groups": map[string]any{
				"results": []map[string]any{
					{"id": "eg-83867-1", "name": "Story Arcs", "description": "Grouped by narrative arcs", "episode_count": 4, "group_count": 2, "type": 6},
				},
			},
			"external_ids": map[string]any{"imdb_id": "tt9253284", "tvdb_id": 391005},
			"translations": map[string]any{
				"translations": []map[string]any{
					{"iso_3166_1": "US", "iso_639_1": "en", "data": map[string]any{"name": "Andor"}},
					{"iso_3166_1": "CN", "iso_639_1": "zh", "data": map[string]any{"name": "安多"}},
				},
			},
			"credits": map[string]any{
				"cast": []map[string]any{
					{"id": 8688, "name": "Diego Luna", "character": "Cassian Andor", "profile_path": "/luna.jpg", "gender": 2},
				},
				"crew": []map[string]any{},
			},
		})
	case "/3/tv/83867/external_ids":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"id": 83867, "imdb_id": "tt9253284", "tvdb_id": 391005})
	case "/3/tv/83867/images":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":        83867,
			"posters":   []map[string]any{{"file_path": "/andor_poster.jpg", "vote_average": 5.5, "vote_count": 10}},
			"backdrops": []map[string]any{{"file_path": "/andor_backdrop.jpg", "vote_average": 5.5, "vote_count": 10}},
			"logos":     []map[string]any{{"file_path": "/andor_logo.png", "vote_average": 5.5, "vote_count": 10}},
		})
	case "/3/tv/83867/episode_groups":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id": 83867,
			"results": []map[string]any{
				{"id": "eg-83867-1", "name": "Story Arcs", "description": "Grouped by narrative arcs", "episode_count": 4, "group_count": 2, "type": 6},
			},
		})
	case "/3/tv/episode_group/eg-83867-1":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":   "eg-83867-1",
			"name": "Story Arcs",
			"groups": []map[string]any{
				{
					"id": "grp-1", "name": "Ferrix Arc", "order": 1,
					"episodes": []map[string]any{
						{"id": 1001, "name": "Kassa", "episode_number": 1, "season_number": 1, "order": 0, "air_date": "2022-09-21", "overview": "Episode 1 overview", "runtime": 42, "still_path": "/ep1.jpg", "vote_average": 7.9},
						{"id": 1002, "name": "That Would Be Me", "episode_number": 2, "season_number": 1, "order": 1, "air_date": "2022-09-21", "overview": "Episode 2 overview", "runtime": 38, "still_path": "/ep2.jpg", "vote_average": 7.8},
					},
				},
				{
					"id": "grp-2", "name": "Aldhani Arc", "order": 2,
					"episodes": []map[string]any{
						{"id": 1003, "name": "Aldhani", "episode_number": 4, "season_number": 1, "order": 0, "air_date": "2022-09-28", "overview": "Episode 4 overview", "runtime": 49, "still_path": "/ep4.jpg", "vote_average": 8.4},
						{"id": 1004, "name": "The Eye", "episode_number": 6, "season_number": 1, "order": 1, "air_date": "2022-10-12", "overview": "Episode 6 overview", "runtime": 54, "still_path": "/ep6.jpg", "vote_average": 9.1},
					},
				},
			},
		})
	case "/3/tv/83867/season/1":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":            3001,
			"season_number": 1,
			"name":          "第 1 季",
			"air_date":      "2022-09-21",
			"episodes": []map[string]any{
				{"id": 1001, "episode_number": 1, "season_number": 1, "episode_type": "standard", "name": "Kassa", "air_date": "2022-09-21", "overview": "Episode 1 overview", "runtime": 42, "still_path": "/ep1.jpg", "vote_average": 7.9, "crew": []any{}, "guest_stars": []any{}},
				{"id": 1002, "episode_number": 2, "season_number": 1, "episode_type": "standard", "name": "That Would Be Me", "air_date": "2022-09-21", "overview": "Episode 2 overview", "runtime": 38, "still_path": "/ep2.jpg", "vote_average": 7.8, "crew": []any{}, "guest_stars": []any{}},
			},
		})
	case "/3/tv/83867/similar":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": []any{andorSummary}, "total_pages": 1, "total_results": 1,
		})
	case "/3/tv/83867/recommendations":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"page": 1, "results": []any{andorSummary}, "total_pages": 1, "total_results": 1,
		})
	case "/3/tv/83867/credits":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id": 83867,
			"cast": []map[string]any{
				{"id": 8688, "name": "Diego Luna", "original_name": "Diego Luna", "character": "Cassian Andor", "profile_path": "/luna.jpg", "gender": 2},
			},
			"crew": []map[string]any{},
		})
	case "/3/collection/726871":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":    726871,
			"name":  "沙丘系列",
			"parts": []any{duneSummary, dune2Summary, dune3Summary},
		})
	case "/3/person/1190668":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":                   1190668,
			"name":                 "Timothée Chalamet",
			"also_known_as":        []string{"提莫西·查拉梅", "甜茶"},
			"biography":            "American and French actor.",
			"birthday":             "1995-12-27",
			"deathday":             nil,
			"gender":               2,
			"imdb_id":              "nm3154303",
			"known_for_department": "Acting",
			"place_of_birth":       "New York City, New York, USA",
			"popularity":           88.4,
			"profile_path":         "/chalamet.jpg",
		})
	case "/3/person/1190668/combined_credits":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":   1190668,
			"cast": []any{dune2Summary, andorSummary, duneSummary},
			"crew": []any{},
		})
	case "/3/person/1190668/movie_credits":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":   1190668,
			"cast": []any{duneSummary, dune2Summary},
			"crew": []any{},
		})
	case "/3/person/1190668/tv_credits":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":   1190668,
			"cast": []any{andorSummary},
			"crew": []any{},
		})
	default:
		searchMediaDiffWriteJSON(w, http.StatusNotFound, map[string]any{
			"success":        false,
			"status_code":    34,
			"status_message": "The resource you requested could not be found.",
		})
	}
}

func searchMediaDiffHandleDouban(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/api/v2")
	switch p {
	case "/movie/3001114":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":             "3001114",
			"type":           "movie",
			"title":          "沙丘",
			"original_title": "Dune",
			"year":           "2021",
			"intro":          "天赋异禀的少年保罗·厄崔迪被命运指引前往宇宙中最危险的星球。",
			"cover_url":      "https://img.doubanio.local/dune.jpg",
			"pic":            map[string]any{"large": "https://img.doubanio.local/dune.jpg", "normal": "https://img.doubanio.local/dune_s.jpg"},
			"rating":         map[string]any{"value": 7.7, "count": 320000},
			"aka":            []string{"沙丘瀚战", "Dune: Part One"},
			"genres":         []string{"剧情", "科幻", "冒险"},
			"countries":      []string{"美国", "加拿大"},
			"pubdate":        []string{"2021-10-22(中国大陆)"},
			"durations":      []string{"155分钟"},
			"directors": []map[string]any{
				{"id": "1027577", "name": "丹尼斯·维伦纽瓦", "roles": []string{"导演"}, "avatar": map[string]any{"large": "https://img.doubanio.local/dv.jpg"}},
			},
			"actors": []map[string]any{
				{"id": "1316132", "name": "提莫西·查拉梅", "character": "饰 保罗·厄崔迪", "roles": []string{"演员"}, "avatar": map[string]any{"large": "https://img.doubanio.local/tc.jpg"}},
			},
		})
	case "/movie/3001114/photos":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"photos": []map[string]any{
				{"image": map[string]any{"large": map[string]any{"url": "https://img.doubanio.local/dune_bg.jpg"}}},
			},
		})
	case "/movie/3001114/celebrities":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"directors": []map[string]any{
				{
					"id":         "1027577",
					"uri":        "douban://douban.com/celebrity/1027577?subject_id=1027577",
					"name":       "丹尼斯·维伦纽瓦",
					"latin_name": "Denis Villeneuve",
					"character":  "导演",
					"avatar":     map[string]any{"large": "https://img.doubanio.local/dv.jpg", "normal": "https://img.doubanio.local/dv_s.jpg"},
				},
			},
			"actors": []map[string]any{
				{
					"id":         "1316132",
					"uri":        "douban://douban.com/celebrity/1316132?subject_id=1316132",
					"name":       "提莫西·查拉梅",
					"latin_name": "Timothée Chalamet",
					"character":  "饰 保罗·厄崔迪",
					"avatar":     map[string]any{"large": "https://img.doubanio.local/tc.jpg", "normal": "https://img.doubanio.local/tc_s.jpg"},
				},
			},
		})
	case "/movie/3001114/recommendations":
		searchMediaDiffWriteJSON(w, http.StatusOK, []map[string]any{
			{
				"id":            "35651343",
				"type":          "movie",
				"title":         "沙丘2",
				"year":          "2024",
				"card_subtitle": "2024 / 美国 / 科幻 冒险",
				"pic":           map[string]any{"large": "https://img.doubanio.local/dune2.jpg", "normal": "https://img.doubanio.local/dune2_s.jpg"},
				"rating":        map[string]any{"value": 8.2},
			},
		})
	case "/elessar/subject/1316132", "/celebrity/1316132":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":          "1316132",
			"title":       "提莫西·查拉梅",
			"latin_title": "Timothée Chalamet",
			"cover_img":   map[string]any{"url": "https://img.doubanio.local/l/public/tc.jpg"},
			"extra": map[string]any{
				"short_info": "美国演员，代表作《沙丘》。",
				"info": [][]string{
					{"性别", "男"},
					{"星座", "摩羯座"},
				},
			},
			"modules": []map[string]any{
				{"type": "work_collections", "payload": map[string]any{"id": "wc-1316132"}},
			},
		})
	case "/elessar/work_collections/wc-1316132/works":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"works": []map[string]any{
				{
					"subject": map[string]any{
						"id":            "3001114",
						"type":          "movie",
						"title":         "沙丘",
						"year":          "2021",
						"card_subtitle": "2021 / 美国 / 科幻",
						"pic":           map[string]any{"large": "https://img.doubanio.local/dune.jpg", "normal": "https://img.doubanio.local/dune_s.jpg"},
						"rating":        map[string]any{"value": 7.7},
					},
				},
			},
		})
	case "/search/weixin":
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		items := []any{}
		if strings.Contains(q, "dune") || strings.Contains(q, "沙丘") {
			items = append(items, map[string]any{
				"type_name": "电影",
				"target": map[string]any{
					"id": "3001114", "type": "movie", "title": "沙丘", "year": "2021",
					"pic":    map[string]any{"large": "https://img.doubanio.local/dune.jpg"},
					"rating": map[string]any{"value": 7.7},
				},
			})
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"items": items})
	default:
		searchMediaDiffWriteJSON(w, http.StatusNotFound, map[string]any{"msg": "not_found"})
	}
}

func searchMediaDiffHandleBangumi(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	frierenSubject := map[string]any{
		"id":             400602,
		"type":           2,
		"name":           "葬送のフリーレン",
		"name_cn":        "葬送的芙莉莲",
		"summary":        "打倒魔王之后，精灵魔法使芙莉莲踏上了理解人类的旅途。",
		"date":           "2023-09-29",
		"air_date":       "2023-09-29",
		"eps":            28,
		"total_episodes": 28,
		"images": map[string]any{
			"large":  "https://lain.bgm.local/frieren_l.jpg",
			"common": "https://lain.bgm.local/frieren_c.jpg",
			"medium": "https://lain.bgm.local/frieren_m.jpg",
		},
		"rating": map[string]any{"score": 8.6, "total": 18000},
		"tags":   []map[string]any{{"name": "奇幻", "count": 5000}},
	}
	relatedSubject := map[string]any{
		"id":             400603,
		"type":           2,
		"name":           "葬送のフリーレン 第2期",
		"name_cn":        "葬送的芙莉莲 第二季",
		"summary":        "芙莉莲续篇。",
		"date":           "2026-01-16",
		"air_date":       "2026-01-16",
		"eps":            12,
		"total_episodes": 12,
		"images": map[string]any{
			"large":  "https://lain.bgm.local/frieren2_l.jpg",
			"common": "https://lain.bgm.local/frieren2_c.jpg",
		},
		"rating": map[string]any{"score": 8.8, "total": 2000},
		"score":  8.8,
	}

	switch {
	case p == "/v0/subjects/400602":
		searchMediaDiffWriteJSON(w, http.StatusOK, frierenSubject)
	case p == "/v0/subjects/400602/characters":
		searchMediaDiffWriteJSON(w, http.StatusOK, []map[string]any{
			{
				"id":   99001,
				"name": "フリーレン",
				"actors": []map[string]any{
					{
						"id":     12568,
						"name":   "種﨑敦美",
						"type":   1,
						"images": map[string]any{"large": "https://lain.bgm.local/p_l.jpg", "medium": "https://lain.bgm.local/p_m.jpg"},
					},
				},
			},
		})
	case p == "/v0/subjects/400602/persons":
		searchMediaDiffWriteJSON(w, http.StatusOK, []map[string]any{
			{
				"id":       12568,
				"name":     "種﨑敦美",
				"type":     1,
				"relation": "声优",
				"career":   []string{"フリーレン"},
				"images":   map[string]any{"large": "https://lain.bgm.local/p_l.jpg", "medium": "https://lain.bgm.local/p_m.jpg"},
			},
		})
	case p == "/v0/subjects/400602/subjects":
		searchMediaDiffWriteJSON(w, http.StatusOK, []any{relatedSubject})
	case p == "/v0/persons/12568":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"id":        12568,
			"name":      "種﨑敦美",
			"type":      1,
			"summary":   "日本女性声优，代表作《葬送的芙莉莲》。",
			"birth_day": 27,
			"gender":    "female",
			"career":    []string{"seiyu"},
			"images":    map[string]any{"large": "https://lain.bgm.local/p_l.jpg", "medium": "https://lain.bgm.local/p_m.jpg"},
		})
	case p == "/v0/persons/12568/subjects":
		searchMediaDiffWriteJSON(w, http.StatusOK, []any{frierenSubject})
	case p == "/v0/search/subjects":
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"data": []any{frierenSubject}})
	case strings.HasPrefix(p, "/search/subject/"):
		kw := strings.ToLower(strings.TrimPrefix(p, "/search/subject/"))
		if strings.Contains(kw, "frieren") || strings.Contains(kw, "芙莉莲") {
			searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"list": []any{frierenSubject}})
		} else {
			searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"list": []any{}})
		}
	default:
		searchMediaDiffWriteJSON(w, http.StatusNotFound, map[string]any{"title": "Not Found"})
	}
}

func searchMediaDiffHandleIndexer(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/torrents.php":
		kw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search")))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if kw != "" && !strings.Contains(kw, "dune") && !strings.Contains(kw, "沙丘") && !strings.Contains(kw, "tt1160419") {
			_, _ = w.Write([]byte(`<html><body><table class="torrents"><tbody><tr><th>Title</th></tr></tbody></table></body></html>`))
			return
		}
		html := `<html><head><title>ParityPT Torrents</title></head><body>
<table class="torrents">
<tbody>
<tr><th>Cat</th><th>Title</th><th>Date</th><th>Size</th><th>Seeders</th><th>Leechers</th><th>Snatched</th></tr>
<tr>
  <td class="rowfollow">Movies</td>
  <td class="rowfollow">
    <table class="torrentname"><tr><td>
      <a title="Dune.2021.2160p.WEB-DL.DDP5.1.H.265-PARITY" href="details.php?id=5001"><b>Dune.2021.2160p.WEB-DL.DDP5.1.H.265-PARITY</b></a>
      <img class="pro_free" src="/pic/free.gif" alt="Free" />
      <br/><span class="sub-desc">沙丘 / 2021 4K HDR 国英双语</span>
      <span class="torrent-tag">4K</span><span class="torrent-tag">免费</span>
      <a href="https://www.imdb.com/title/tt1160419/">IMDb</a>
      <a href="download.php?id=5001">Download</a>
    </td></tr></table>
  </td>
  <td class="rowfollow col-date"><span title="2026-01-15 12:00:00">2026-01-15 12:00:00</span></td>
  <td class="rowfollow col-size">18.5 GB</td>
  <td class="rowfollow col-seeders">120</td>
  <td class="rowfollow col-leechers">5</td>
  <td class="rowfollow col-grabs">860</td>
</tr>
</tbody>
</table></body></html>`
		_, _ = w.Write([]byte(html))

	case "/subtitles.php":
		kw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search")))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if kw != "" && !strings.Contains(kw, "dune") && !strings.Contains(kw, "沙丘") && !strings.Contains(kw, "tt1160419") {
			_, _ = w.Write([]byte(`<html><body><table class="subtitles"><tbody><tr><th>Title</th></tr></tbody></table></body></html>`))
			return
		}
		html := `<html><head><title>ParityPT Subtitles</title></head><body>
<table class="subtitles">
<tbody>
<tr><th>Lang</th><th>Title</th><th>Size</th><th>Date</th><th>Hits</th><th>Uploader</th></tr>
<tr>
  <td class="sub-lang">zh-cn</td>
  <td>
    <a class="sub-title" href="downloadsub.php?torrentid=5001&amp;subid=7001" data-subid="7001" data-filename="Dune.2021.zh-cn.srt">Dune.2021.2160p.WEB-DL.zh-cn.srt</a>
    <span class="sub-desc">沙丘 简英双语字幕</span>
    <a class="sub-detail" href="details.php?id=5001">Details</a>
  </td>
  <td class="sub-size">128 KB</td>
  <td class="sub-date">2026-01-16 08:30:00</td>
  <td class="sub-grabs">342</td>
  <td class="sub-uploader">SubGroupA</td>
</tr>
</tbody>
</table></body></html>`
		_, _ = w.Write([]byte(html))

	case "/api/v1/subtitles":
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))
		tmdbID := strings.TrimSpace(r.URL.Query().Get("tmdb_id"))
		imdbID := strings.TrimSpace(r.URL.Query().Get("imdb_id"))
		matched := tmdbID == "438631" || imdbID == "1160419" ||
			strings.Contains(q, "dune") || strings.Contains(q, "沙丘")
		if !matched {
			searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{"data": []any{}})
			return
		}
		searchMediaDiffWriteJSON(w, http.StatusOK, map[string]any{
			"data": []map[string]any{
				{
					"id": "7001",
					"attributes": map[string]any{
						"subtitle_id":    "7001",
						"language":       "zh-cn",
						"download_count": 342,
						"release":        "Dune.2021.2160p.WEB-DL.zh-cn.srt",
						"upload_date":    "2026-01-16 08:30:00",
						"url":            "http://127.0.0.1/details.php?id=5001",
						"uploader":       map[string]any{"name": "SubGroupA"},
						"files": []map[string]any{
							{"file_id": 7001, "file_name": "Dune.2021.zh-cn.srt"},
						},
					},
				},
			},
		})
	default:
		http.NotFound(w, r)
	}
}

// ============================================================================
// Lightweight ManualScraper for Go POST /api/v1/media/scrape/{storage}
// ============================================================================

type searchMediaDiffManualScraper struct {
	mu      sync.Mutex
	scraped []string
}

func (s *searchMediaDiffManualScraper) ScrapeMovieNFO(_ context.Context, tmdbID int, mediaPath string) error {
	s.mu.Lock()
	s.scraped = append(s.scraped, fmt.Sprintf("movie:%d:%s", tmdbID, mediaPath))
	s.mu.Unlock()
	ext := filepath.Ext(mediaPath)
	nfoPath := strings.TrimSuffix(mediaPath, ext) + ".nfo"
	return os.WriteFile(nfoPath, []byte(fmt.Sprintf("<movie><tmdbid>%d</tmdbid></movie>", tmdbID)), 0o644)
}

func (s *searchMediaDiffManualScraper) ScrapeMovieImages(_ context.Context, _ int, _ string) error {
	return nil
}

func (s *searchMediaDiffManualScraper) ScrapeTVShowNFO(_ context.Context, tmdbID int, mediaPath string) error {
	s.mu.Lock()
	s.scraped = append(s.scraped, fmt.Sprintf("tv:%d:%s", tmdbID, mediaPath))
	s.mu.Unlock()
	return os.WriteFile(mediaPath, []byte(fmt.Sprintf("<tvshow><tmdbid>%d</tmdbid></tvshow>", tmdbID)), 0o644)
}

func (s *searchMediaDiffManualScraper) ScrapeTVShowImages(_ context.Context, _ int, _ string) error {
	return nil
}

func (s *searchMediaDiffManualScraper) ScrapeEpisodeNFO(_ context.Context, _ int, _, _ int, _ string) error {
	return nil
}

func (s *searchMediaDiffManualScraper) ScrapeEpisodeImages(_ context.Context, _ int, _, _ int, _ string) error {
	return nil
}

// ============================================================================
// Shared Probe Inputs (Search & Media)
// ============================================================================

func searchMediaDiffMintTokens() (accessToken, resourceToken string, err error) {
	authSvc := auth.NewService(nil, searchMediaDiffJWTSecret, searchMediaDiffResourceSecret, time.Hour)
	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	accessToken, err = authSvc.AccessToken(admin)
	if err != nil {
		return "", "", err
	}
	resourceToken, err = authSvc.ResourceToken(admin, 30*time.Minute)
	if err != nil {
		return "", "", err
	}
	return accessToken, resourceToken, nil
}

func searchMediaDiffSearchInput(servers *searchMediaDiffFakeServers) (searchMediaDiffProbeInput, error) {
	_, resourceToken, err := searchMediaDiffMintTokens()
	if err != nil {
		return searchMediaDiffProbeInput{}, err
	}
	apiHeaders := map[string]string{"X-API-KEY": searchMediaDiffAPIToken}
	sseHeaders := map[string]string{"Cookie": "MoviePilot=" + resourceToken}
	postHeaders := map[string]string{
		"X-API-KEY":    searchMediaDiffAPIToken,
		"Content-Type": "application/json",
	}
	emptyObjB64 := base64.StdEncoding.EncodeToString([]byte(`{}`))

	return searchMediaDiffProbeInput{
		Module:         "search",
		APIToken:       searchMediaDiffAPIToken,
		JWTSecret:      searchMediaDiffJWTSecret,
		ResourceSecret: searchMediaDiffResourceSecret,
		TMDBURL:        servers.tmdb.URL,
		DoubanURL:      servers.douban.URL,
		BangumiURL:     servers.bangumi.URL,
		IndexerURL:     servers.indexer.URL,
		Requests: []APIProbeRequest{
			{
				ID:      "search:last_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/last",
				Headers: apiHeaders,
			},
			{
				ID:      "search:last_context_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/last/context",
				Headers: apiHeaders,
			},
			{
				ID:      "search:title_hit",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/title?keyword=Dune",
				Headers: apiHeaders,
			},
			{
				ID:      "search:last_after_title",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/last",
				Headers: apiHeaders,
			},
			{
				ID:      "search:last_context_after_title",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/last/context",
				Headers: apiHeaders,
			},
			{
				ID:      "search:title_miss",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/title?keyword=NoSuchMovieXYZ999",
				Headers: apiHeaders,
			},
			{
				ID:      "search:title_bad_sites",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/title?keyword=Dune&sites=99999",
				Headers: apiHeaders,
			},
			{
				ID:     "search:title_stream_unauth",
				Method: http.MethodGet,
				Path:   "/api/v1/search/title/stream?keyword=Dune",
			},
			{
				ID:      "search:title_stream",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/title/stream?keyword=Dune",
				Headers: sseHeaders,
			},
			{
				ID:      "search:media_tmdb_hit",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/media/themoviedb:438631?mtype=" + url.QueryEscape("电影") + "&title=Dune&year=2021",
				Headers: apiHeaders,
			},
			{
				ID:      "search:media_invalid_id",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/media/themoviedb:notanumber",
				Headers: apiHeaders,
			},
			{
				ID:      "search:media_stream",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/media/themoviedb:438631/stream?mtype=" + url.QueryEscape("电影") + "&title=Dune&year=2021",
				Headers: sseHeaders,
			},
			{
				ID:      "search:subtitle_title_hit",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/subtitle/title?keyword=Dune",
				Headers: apiHeaders,
			},
			{
				ID:      "search:subtitle_title_miss",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/subtitle/title?keyword=NoSuchSubXYZ999",
				Headers: apiHeaders,
			},
			{
				ID:      "search:subtitle_title_stream",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/subtitle/title/stream?keyword=Dune",
				Headers: sseHeaders,
			},
			{
				ID:      "search:subtitle_media_hit",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/subtitle/media/themoviedb:438631?mtype=" + url.QueryEscape("电影") + "&title=Dune&year=2021",
				Headers: apiHeaders,
			},
			{
				ID:      "search:subtitle_media_stream",
				Method:  http.MethodGet,
				Path:    "/api/v1/search/subtitle/media/themoviedb:438631/stream?mtype=" + url.QueryEscape("电影") + "&title=Dune&year=2021",
				Headers: sseHeaders,
			},
			{
				ID:         "search:recommend_disabled",
				Method:     http.MethodPost,
				Path:       "/api/v1/search/recommend",
				Headers:    postHeaders,
				BodyBase64: emptyObjB64,
			},
		},
	}, nil
}

func searchMediaDiffMediaInput(servers *searchMediaDiffFakeServers, scrapeFilePath string) (searchMediaDiffProbeInput, error) {
	accessToken, _, err := searchMediaDiffMintTokens()
	if err != nil {
		return searchMediaDiffProbeInput{}, err
	}
	bearerHeaders := map[string]string{"Authorization": "Bearer " + accessToken}
	postBearerHeaders := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Content-Type":  "application/json",
	}

	movieCN := url.PathEscape("电影")
	tvCN := url.PathEscape("电视剧")
	movieQ := url.QueryEscape("电影")
	tvQ := url.QueryEscape("电视剧")

	scrapeMissingPathB64 := base64.StdEncoding.EncodeToString([]byte(`{"storage":"local","type":"file","path":""}`))
	scrapeNoSourceB64 := base64.StdEncoding.EncodeToString([]byte(`{"storage":"local","type":"file","path":"/tmp/nonexistent-dune.mkv"}`))
	scrapeRealPayload, _ := json.Marshal(map[string]any{
		"storage": "local",
		"type":    "file",
		"name":    filepath.Base(scrapeFilePath),
		"path":    scrapeFilePath,
	})
	scrapeRealB64 := base64.StdEncoding.EncodeToString(scrapeRealPayload)

	catConfigPayload := `{"movie":{"华语电影":{"original_language":"zh,cn,bo,za"},"外语电影":null},"tv":{"国漫":{"genre_ids":"16","origin_country":"CN,TW,HK"},"欧美剧":null}}`
	catConfigB64 := base64.StdEncoding.EncodeToString([]byte(catConfigPayload))

	return searchMediaDiffProbeInput{
		Module:         "media",
		APIToken:       searchMediaDiffAPIToken,
		JWTSecret:      searchMediaDiffJWTSecret,
		ResourceSecret: searchMediaDiffResourceSecret,
		TMDBURL:        servers.tmdb.URL,
		DoubanURL:      servers.douban.URL,
		BangumiURL:     servers.bangumi.URL,
		IndexerURL:     servers.indexer.URL,
		Requests: []APIProbeRequest{
			// --- Media endpoints (13 endpoints) ---
			{
				ID:      "media:recognize_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize?title=Dune.2021.2160p.WEB-DL.H265-GROUP.mkv",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:recognize_tv_custom_words",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize?title=Andor.S01E01.1080p.WEB-DL.mkv&custom_words=WEB-DL",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:recognize_miss",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize?title=NonExistentQuantumMovie9999.2099.mkv",
				Headers: bearerHeaders,
			},
			{
				ID:     "media:recognize2_valid_token",
				Method: http.MethodGet,
				Path:   "/api/v1/media/recognize2?title=Dune.2021.2160p.WEB-DL.mkv&token=" + searchMediaDiffAPIToken,
			},
			{
				ID:     "media:recognize2_bad_token",
				Method: http.MethodGet,
				Path:   "/api/v1/media/recognize2?title=Dune.2021.mkv&token=wrong-token",
			},
			{
				ID:      "media:recognize_file_hit",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize_file?path=/downloads/Dune.2021.2160p.WEB-DL.mkv",
				Headers: bearerHeaders,
			},
			{
				ID:     "media:recognize_file2_valid_token",
				Method: http.MethodGet,
				Path:   "/api/v1/media/recognize_file2?path=/downloads/Dune.2021.2160p.WEB-DL.mkv&token=" + searchMediaDiffAPIToken,
			},
			{
				ID:      "media:search_media",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/search?title=Dune&type=media&page=1&count=8&source=themoviedb",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:search_collection",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/search?title=Dune&type=collection&page=1&count=8&source=themoviedb",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:search_person",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/search?title=Timothee&type=person&page=1&count=8&source=themoviedb",
				Headers: bearerHeaders,
			},
			{
				ID:         "media:scrape_missing_path",
				Method:     http.MethodPost,
				Path:       "/api/v1/media/scrape/local",
				Headers:    postBearerHeaders,
				BodyBase64: scrapeMissingPathB64,
			},
			{
				ID:         "media:scrape_id_without_source",
				Method:     http.MethodPost,
				Path:       "/api/v1/media/scrape/local?media_id=438631",
				Headers:    postBearerHeaders,
				BodyBase64: scrapeNoSourceB64,
			},
			{
				ID:         "media:scrape_local_file",
				Method:     http.MethodPost,
				Path:       "/api/v1/media/scrape/local?media_source=themoviedb&media_id=438631&type_name=" + movieQ,
				Headers:    postBearerHeaders,
				BodyBase64: scrapeRealB64,
			},
			{
				ID:      "media:category_config_get",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/category/config",
				Headers: bearerHeaders,
			},
			{
				ID:         "media:category_config_save",
				Method:     http.MethodPost,
				Path:       "/api/v1/media/category/config",
				Headers:    postBearerHeaders,
				BodyBase64: catConfigB64,
			},
			{
				ID:      "media:category_list",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/category",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:groups",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/groups/83867",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:group_seasons",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/group/seasons/eg-83867-1",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:seasons_all",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/seasons?mediaid=themoviedb:83867",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:seasons_single",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/seasons?mediaid=themoviedb:83867&season=1",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:seasons_special_zero",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/seasons?mediaid=themoviedb:83867&season=0",
				Headers: bearerHeaders,
			},
			{
				ID:      "media:detail_tmdb_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/themoviedb:438631?type_name=" + movieQ,
				Headers: bearerHeaders,
			},
			{
				ID:      "media:detail_tmdb_tv",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/themoviedb:83867?type_name=" + tvQ,
				Headers: bearerHeaders,
			},
			{
				ID:      "media:detail_douban_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/douban:3001114?type_name=" + movieQ,
				Headers: bearerHeaders,
			},
			{
				ID:      "media:detail_bangumi_tv",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/bangumi:400602?type_name=" + tvQ,
				Headers: bearerHeaders,
			},
			{
				ID:      "media:detail_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/themoviedb:999999?type_name=" + movieQ,
				Headers: bearerHeaders,
			},

			// --- TMDB endpoints (11 endpoints) ---
			{
				ID:      "tmdb:seasons",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/seasons/83867",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:season_episodes",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/83867/1",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:season_episodes_group",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/83867/1?episode_group=eg-83867-1",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:similar_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/similar/438631/" + movieCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:similar_tv",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/similar/83867/" + tvCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:recommend_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/recommend/438631/" + movieCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:recommend_tv",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/recommend/83867/" + tvCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:collection_p1",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/collection/726871?page=1&count=2",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:collection_p2",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/collection/726871?page=2&count=2",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:credits_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/credits/438631/" + movieCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:credits_tv",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/credits/83867/" + tvCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:person",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/person/1190668",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:person_credits",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/person/credits/1190668?page=1",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:cache_list",
				Method:  http.MethodGet,
				Path:    "/api/v1/tmdb/cache",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:cache_delete_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/tmdb/cache/nonexistent-cache-key",
				Headers: bearerHeaders,
			},
			{
				ID:      "tmdb:cache_clear",
				Method:  http.MethodDelete,
				Path:    "/api/v1/tmdb/cache",
				Headers: bearerHeaders,
			},

			// --- Douban endpoints (5 endpoints) ---
			{
				ID:      "douban:detail",
				Method:  http.MethodGet,
				Path:    "/api/v1/douban/3001114",
				Headers: bearerHeaders,
			},
			{
				ID:      "douban:credits_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/douban/credits/3001114/" + movieCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "douban:recommend_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/douban/recommend/3001114/" + movieCN,
				Headers: bearerHeaders,
			},
			{
				ID:      "douban:person",
				Method:  http.MethodGet,
				Path:    "/api/v1/douban/person/1316132",
				Headers: bearerHeaders,
			},
			{
				ID:      "douban:person_credits",
				Method:  http.MethodGet,
				Path:    "/api/v1/douban/person/credits/1316132?page=1",
				Headers: bearerHeaders,
			},

			// --- Bangumi endpoints (5 endpoints) ---
			{
				ID:      "bangumi:detail",
				Method:  http.MethodGet,
				Path:    "/api/v1/bangumi/400602",
				Headers: bearerHeaders,
			},
			{
				ID:      "bangumi:credits",
				Method:  http.MethodGet,
				Path:    "/api/v1/bangumi/credits/400602?page=1&count=20",
				Headers: bearerHeaders,
			},
			{
				ID:      "bangumi:recommend",
				Method:  http.MethodGet,
				Path:    "/api/v1/bangumi/recommend/400602?page=1&count=20",
				Headers: bearerHeaders,
			},
			{
				ID:      "bangumi:person",
				Method:  http.MethodGet,
				Path:    "/api/v1/bangumi/person/12568",
				Headers: bearerHeaders,
			},
			{
				ID:      "bangumi:person_credits",
				Method:  http.MethodGet,
				Path:    "/api/v1/bangumi/person/credits/12568?page=1&count=20",
				Headers: bearerHeaders,
			},
		},
	}, nil
}

// ============================================================================
// Probe Runners (Python V2 & Go)
// ============================================================================

func searchMediaDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input searchMediaDiffProbeInput) (searchMediaDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_search_media.py")
	if _, err := os.Stat(probeScript); err != nil {
		return searchMediaDiffProbeOutput{}, "", fmt.Errorf("probe_api_search_media.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return searchMediaDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return searchMediaDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp searchMediaDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return searchMediaDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_search_media output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), truncBody(stdout.String()),
			)
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if resp.Traceback != "" {
			detail += "\n" + resp.Traceback
		}
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resp, resolvedPy, fmt.Errorf("probe_api_search_media.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

// searchMediaDiffLocalIndexerAdapter queries the shared local fake NexusPHP HTTP
// server directly over 127.0.0.1 (bypassing production SSRF private-IP rejection)
// and parses the exact same HTML response that Python V2's SiteSpider parses.
type searchMediaDiffLocalIndexerAdapter struct {
	id      int
	name    string
	baseURL string
	client  *http.Client
}

func (a *searchMediaDiffLocalIndexerAdapter) Name() string { return a.name }
func (a *searchMediaDiffLocalIndexerAdapter) SiteID() int  { return a.id }

func (a *searchMediaDiffLocalIndexerAdapter) Search(ctx context.Context, query indexer.Query) ([]indexer.Resource, error) {
	endpoint := strings.TrimRight(a.baseURL, "/") + "/torrents.php?incldead=1&search=" + url.QueryEscape(strings.TrimSpace(query.Keyword))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return nil, err
	}
	var out []indexer.Resource
	doc.Find("table.torrents tr").Each(func(_ int, row *goquery.Selection) {
		link := row.Find("table.torrentname a[href*='details.php']").First()
		if link.Length() == 0 {
			return
		}
		title := strings.TrimSpace(link.AttrOr("title", link.Text()))
		if title == "" {
			return
		}
		detailHref := strings.TrimSpace(link.AttrOr("href", ""))
		dlHref := strings.TrimSpace(row.Find("a[href*='download.php']").First().AttrOr("href", ""))
		desc := strings.TrimSpace(row.Find("span.sub-desc").First().Text())
		var labels []string
		row.Find("span.torrent-tag").Each(func(_ int, s *goquery.Selection) {
			if t := strings.TrimSpace(s.Text()); t != "" {
				labels = append(labels, t)
			}
		})
		imdbID := ""
		if href, ok := row.Find("a[href*='imdb.com/title/']").First().Attr("href"); ok {
			parts := strings.Split(strings.Trim(href, "/"), "/")
			if len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1], "tt") {
				imdbID = parts[len(parts)-1]
			}
		}
		var seeders, peers, grabs int
		_, _ = fmt.Sscanf(strings.TrimSpace(row.Find("td.col-seeders").Text()), "%d", &seeders)
		_, _ = fmt.Sscanf(strings.TrimSpace(row.Find("td.col-leechers").Text()), "%d", &peers)
		_, _ = fmt.Sscanf(strings.TrimSpace(row.Find("td.col-grabs").Text()), "%d", &grabs)
		pubTime, _ := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(row.Find("td.col-date span").AttrOr("title", "")))
		dlFactor := 1.0
		if row.Find("img.pro_free").Length() > 0 {
			dlFactor = 0.0
		}
		ulFactor := 1.0
		out = append(out, indexer.Resource{
			SiteID:               a.id,
			Site:                 a.name,
			Title:                title,
			Description:          desc,
			DetailURL:            strings.TrimRight(a.baseURL, "/") + "/" + strings.TrimLeft(detailHref, "/"),
			DownloadURL:          strings.TrimRight(a.baseURL, "/") + "/" + strings.TrimLeft(dlHref, "/"),
			DownloadID:           base64.RawURLEncoding.EncodeToString([]byte(dlHref)),
			SizeBytes:            int64(18.5 * 1024 * 1024 * 1024),
			Seeders:              seeders,
			Peers:                peers,
			Grabs:                grabs,
			PublishedAt:          pubTime,
			IMDBID:               imdbID,
			Labels:               labels,
			Category:             "电影",
			DownloadVolumeFactor: &dlFactor,
			UploadVolumeFactor:   &ulFactor,
		})
	})
	return out, nil
}

func searchMediaDiffRunGoProbe(input searchMediaDiffProbeInput) (searchMediaDiffProbeOutput, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-sm-diff-*")
	if err != nil {
		return searchMediaDiffProbeOutput{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	metaHTTP, err := metadata.NewHTTPClient(8, 10*time.Second, 4<<20)
	if err != nil {
		return searchMediaDiffProbeOutput{}, fmt.Errorf("new metadata http client: %w", err)
	}
	defer metaHTTP.CloseIdleConnections()

	var providers []metadata.Provider
	if input.TMDBURL != "" {
		providers = append(providers, metadata.NewTMDB(metaHTTP, input.TMDBURL, "parity-tmdb-key"))
	}
	if input.DoubanURL != "" {
		providers = append(providers, metadata.NewDouban(metaHTTP, input.DoubanURL+"/api/v2", "parity-douban-key", "parity-douban-secret"))
	}
	if input.BangumiURL != "" {
		providers = append(providers, metadata.NewBangumi(metaHTTP, input.BangumiURL, ""))
	}

	memCache := metadata.NewMemoryCache(500)
	metaCoord, err := metadata.NewCoordinator(providers, metadata.Options{
		Cache:          memCache,
		CacheTTL:       5 * time.Minute,
		RequestTimeout: 10 * time.Second,
		MaxResults:     50,
	})
	if err != nil {
		return searchMediaDiffProbeOutput{}, fmt.Errorf("new metadata coordinator: %w", err)
	}

	var searchCoord *indexer.Coordinator
	var searchAdapters []indexer.Adapter
	var subCoord *subtitle.Coordinator

	if input.IndexerURL != "" {
		localAdapter := &searchMediaDiffLocalIndexerAdapter{
			id:      1,
			name:    "ParityPT",
			baseURL: input.IndexerURL,
			client:  &http.Client{Timeout: 10 * time.Second},
		}
		searchAdapters = []indexer.Adapter{localAdapter}
		searchCoord, err = indexer.NewCoordinator(4)
		if err != nil {
			return searchMediaDiffProbeOutput{}, fmt.Errorf("new indexer coordinator: %w", err)
		}
		defer searchCoord.Close()

		openSub, err := subtitle.NewOpenSubtitlesProvider(subtitle.OpenSubtitlesConfig{
			BaseURL: input.IndexerURL + "/api/v1",
			APIKey:  "parity-sub-key",
			Client:  &http.Client{Timeout: 10 * time.Second},
		})
		if err != nil {
			return searchMediaDiffProbeOutput{}, fmt.Errorf("new opensubtitles provider: %w", err)
		}
		subCoord = subtitle.NewCoordinator(&http.Client{Timeout: 10 * time.Second}, []string{"zh-cn"}, openSub)
	}

	catSvc := metadata.NewCategoryService(tmpDir)
	envSettings := newAPIDiffEnvSettings(map[string]any{
		"RECOGNIZE_SOURCE": "themoviedb",
		"SEARCH_SOURCE":    "themoviedb,douban,bangumi",
	})
	authSvc := auth.NewService(nil, input.JWTSecret, input.ResourceSecret, time.Hour)
	router := httpapi.NewRouter(httpapi.Dependencies{
		Auth:                authSvc,
		Users:               apiDiffUserLookup{},
		EnvironmentSettings: envSettings,
		Metadata:            metaCoord,
		Categories:          catSvc,
		Search:              searchCoord,
		SearchAdapters:      searchAdapters,
		Subtitle:            subCoord,
		Scraper:             &searchMediaDiffManualScraper{},
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         tmpDir,
			MaxRequestBody:    4 << 20,
			RequestTimeout:    10 * time.Second,
			Location:          time.UTC,
		},
	})

	results := make(map[string]APIProbeResponse, len(input.Requests))
	for _, spec := range input.Requests {
		var bodyReader *bytes.Reader
		if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return searchMediaDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(spec.Method, spec.Path, bodyReader)
		for k, v := range spec.Headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		bodyText := rec.Body.String()
		ct := rec.Header().Get("Content-Type")
		var parsed any
		isJSON := false
		if strings.TrimSpace(bodyText) != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
			if err := json.Unmarshal([]byte(bodyText), &parsed); err == nil {
				isJSON = true
			}
		}
		results[spec.ID] = APIProbeResponse{
			StatusCode:  rec.Code,
			ContentType: ct,
			BodyText:    bodyText,
			IsJSON:      isJSON,
			JSON:        parsed,
		}
	}

	return searchMediaDiffProbeOutput{OK: true, Results: results}, nil
}

// ============================================================================
// Top-Level Evaluators (matching diff_api.go signature)
// ============================================================================

func evaluateAPISearchDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_search"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for API search differential evaluation")
	}

	servers := newSearchMediaDiffFakeServers()
	defer servers.Close()

	input, err := searchMediaDiffSearchInput(servers)
	if err != nil {
		return stats, err
	}
	v2Out, _, err := searchMediaDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := searchMediaDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go search API differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_search", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := searchMediaDiffCompareSearch(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}
	return stats, nil
}

func evaluateAPIMediaDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_media"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for API media differential evaluation")
	}

	servers := newSearchMediaDiffFakeServers()
	defer servers.Close()

	scrapeDir, err := os.MkdirTemp("", "mp-sm-diff-scrape-*")
	if err != nil {
		return stats, fmt.Errorf("create scrape temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(scrapeDir) }()
	scrapeFile := filepath.Join(scrapeDir, "Dune.2021.2160p.WEB-DL.mkv")
	if err := os.WriteFile(scrapeFile, []byte("fake-video-content"), 0o644); err != nil {
		return stats, fmt.Errorf("create fake video file: %w", err)
	}

	input, err := searchMediaDiffMediaInput(servers, scrapeFile)
	if err != nil {
		return stats, err
	}
	v2Out, _, err := searchMediaDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := searchMediaDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go media API differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_media", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := searchMediaDiffCompareMedia(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}
	return stats, nil
}

// ============================================================================
// Comparators: Search
// ============================================================================

func searchMediaDiffCompareSearch(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "search:last_empty":
		return compareExactJSON(v2Res, goRes)

	case "search:last_context_empty":
		return searchMediaDiffCompareLastContext(v2Res, goRes, false)

	case "search:title_hit", "search:media_tmdb_hit":
		return searchMediaDiffCompareSearchContextsEnvelope(v2Res, goRes, id == "search:media_tmdb_hit")

	case "search:last_after_title":
		return searchMediaDiffCompareSearchContextsArray(v2Res, goRes)

	case "search:last_context_after_title":
		return searchMediaDiffCompareLastContext(v2Res, goRes, true)

	case "search:title_miss", "search:title_bad_sites", "search:media_invalid_id", "search:subtitle_title_miss":
		return searchMediaDiffCompareFailureResponse(v2Res, goRes)

	case "search:title_stream_unauth":
		return searchMediaDiffCompareAuthRejected(v2Res, goRes)

	case "search:title_stream", "search:media_stream":
		return searchMediaDiffCompareSSEStream(v2Res, goRes, "torrent")

	case "search:subtitle_title_hit", "search:subtitle_media_hit":
		return searchMediaDiffCompareSubtitlesEnvelope(v2Res, goRes)

	case "search:subtitle_title_stream", "search:subtitle_media_stream":
		return searchMediaDiffCompareSSEStream(v2Res, goRes, "subtitle")

	case "search:recommend_disabled":
		return searchMediaDiffCompareRecommendDisabled(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func searchMediaDiffCompareAuthRejected(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if goRes.StatusCode != http.StatusUnauthorized && goRes.StatusCode != http.StatusForbidden {
		return false, fmt.Sprintf("expected 401/403, got %d", goRes.StatusCode)
	}
	return true, fmt.Sprintf("status=%d unauthorized stream rejected identically", goRes.StatusCode)
}

func searchMediaDiffCompareFailureResponse(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s",
			v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if v2Map["success"] != false || goMap["success"] != false {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v (want false)", v2Map["success"], goMap["success"]))
	}
	if strings.TrimSpace(fmt.Sprint(goMap["message"])) == "" {
		diffs = append(diffs, "go message is empty")
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=false matched (V2=%q Go=%q)", goRes.StatusCode, v2Map["message"], goMap["message"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareLastContext(v2Res, goRes APIProbeResponse, expectResults bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if v2Data == nil || goData == nil {
		diffs = append(diffs, fmt.Sprintf("data object missing: V2=%T Go=%T", v2Map["data"], goMap["data"]))
	} else {
		if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
			diffs = append(diffs, fmt.Sprintf("data keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData)))
		}
		v2Params, _ := v2Data["params"].(map[string]any)
		goParams, _ := goData["params"].(map[string]any)
		if v2Params == nil || goParams == nil {
			diffs = append(diffs, fmt.Sprintf("params object: V2=%T vs Go=%T", v2Data["params"], goData["params"]))
		} else if expectResults {
			// Check V2 frontend contract keys on params when populated.
			for _, key := range []string{"keyword", "type", "area", "title", "year", "season", "episode", "sites", "result_type"} {
				if _, hasV2 := v2Params[key]; hasV2 {
					if _, hasGo := goParams[key]; !hasGo {
						diffs = append(diffs, fmt.Sprintf("params missing key %q in Go (V2=%v Go=%v)", key, sortedMapKeys(v2Params), sortedMapKeys(goParams)))
					}
				}
			}
			if fmt.Sprint(v2Params["keyword"]) != fmt.Sprint(goParams["keyword"]) {
				diffs = append(diffs, fmt.Sprintf("params.keyword: V2=%q vs Go=%q", v2Params["keyword"], goParams["keyword"]))
			}
		}
		v2Results, v2ROK := v2Data["results"].([]any)
		goResults, goROK := goData["results"].([]any)
		if !v2ROK || !goROK {
			diffs = append(diffs, fmt.Sprintf("results array: V2=%T vs Go=%T", v2Data["results"], goData["results"]))
		} else if expectResults && (len(v2Results) == 0 || len(goResults) == 0) {
			diffs = append(diffs, fmt.Sprintf("results count: V2=%d vs Go=%d (want >0)", len(v2Results), len(goResults)))
		} else if !expectResults && (len(v2Results) != 0 || len(goResults) != 0) {
			diffs = append(diffs, fmt.Sprintf("results count: V2=%d vs Go=%d (want 0)", len(v2Results), len(goResults)))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d last/context shape & params matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareSearchContextsEnvelope(v2Res, goRes APIProbeResponse, expectMediaInfo bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s", v2Map["success"], goMap["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Items, v2ArrOK := v2Map["data"].([]any)
	goItems, goArrOK := goMap["data"].([]any)
	if !v2ArrOK || !goArrOK {
		return false, fmt.Sprintf("data array: V2=%T vs Go=%T", v2Map["data"], goMap["data"])
	}
	if len(v2Items) == 0 || len(goItems) == 0 {
		return false, fmt.Sprintf("item count: V2=%d vs Go=%d (want >0)", len(v2Items), len(goItems))
	}
	if itemDiffs := searchMediaDiffCheckContextItem(v2Items[0], goItems[0], expectMediaInfo); len(itemDiffs) > 0 {
		diffs = append(diffs, itemDiffs...)
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d items(V2=%d Go=%d) torrent & meta context matched", goRes.StatusCode, len(v2Items), len(goItems))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareSearchContextsArray(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Items, v2OK := v2Res.JSON.([]any)
	goItems, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Items) == 0 || len(goItems) == 0 {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d (want >0)", len(v2Items), len(goItems))
	}
	if diffs := searchMediaDiffCheckContextItem(v2Items[0], goItems[0], false); len(diffs) > 0 {
		return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d array(V2=%d Go=%d) matched", goRes.StatusCode, len(v2Items), len(goItems))
}

func searchMediaDiffCheckContextItem(v2Raw, goRaw any, expectMediaInfo bool) []string {
	var diffs []string
	v2Ctx, v2OK := v2Raw.(map[string]any)
	goCtx, goOK := goRaw.(map[string]any)
	if !v2OK || !goOK {
		return []string{fmt.Sprintf("context object: V2=%T vs Go=%T", v2Raw, goRaw)}
	}
	for _, key := range []string{"meta_info", "torrent_info", "media_info", "resource_source", "match_source", "candidate_recognized", "media_info_is_target"} {
		if _, ok := goCtx[key]; !ok {
			diffs = append(diffs, fmt.Sprintf("context missing key %q", key))
		}
	}
	v2T, _ := v2Ctx["torrent_info"].(map[string]any)
	goT, _ := goCtx["torrent_info"].(map[string]any)
	if v2T == nil || goT == nil {
		diffs = append(diffs, fmt.Sprintf("torrent_info object: V2=%T Go=%T", v2Ctx["torrent_info"], goCtx["torrent_info"]))
	} else {
		for _, k := range []string{"title", "site", "site_name", "size", "seeders", "peers", "grabs", "downloadvolumefactor", "uploadvolumefactor", "volume_factor", "labels", "enclosure", "page_url"} {
			if _, ok := goT[k]; !ok {
				diffs = append(diffs, fmt.Sprintf("torrent_info missing key %q", k))
			}
		}
		if fmt.Sprint(v2T["title"]) != fmt.Sprint(goT["title"]) {
			diffs = append(diffs, fmt.Sprintf("torrent_info.title: V2=%q vs Go=%q", v2T["title"], goT["title"]))
		}
		if fmt.Sprint(v2T["seeders"]) != fmt.Sprint(goT["seeders"]) {
			diffs = append(diffs, fmt.Sprintf("torrent_info.seeders: V2=%v vs Go=%v", v2T["seeders"], goT["seeders"]))
		}
	}
	v2M, _ := v2Ctx["meta_info"].(map[string]any)
	goM, _ := goCtx["meta_info"].(map[string]any)
	if v2M == nil || goM == nil {
		diffs = append(diffs, fmt.Sprintf("meta_info object: V2=%T Go=%T", v2Ctx["meta_info"], goCtx["meta_info"]))
	} else {
		if !strings.EqualFold(fmt.Sprint(v2M["year"]), fmt.Sprint(goM["year"])) {
			diffs = append(diffs, fmt.Sprintf("meta_info.year: V2=%v vs Go=%v", v2M["year"], goM["year"]))
		}
	}
	if expectMediaInfo {
		v2MI, _ := v2Ctx["media_info"].(map[string]any)
		goMI, _ := goCtx["media_info"].(map[string]any)
		if v2MI == nil || goMI == nil {
			diffs = append(diffs, fmt.Sprintf("media_info expected non-nil: V2=%T Go=%T", v2Ctx["media_info"], goCtx["media_info"]))
		} else {
			for _, k := range []string{"tmdb_info", "douban_info", "bangumi_info", "anilist_info", "season_years", "content_rating", "logo_path", "hk_title", "tw_title", "sg_title"} {
				if _, ok := goMI[k]; !ok {
					diffs = append(diffs, fmt.Sprintf("media_info missing key %q in Go", k))
				}
			}
			if fmt.Sprint(v2MI["tmdb_id"]) != fmt.Sprint(goMI["tmdb_id"]) {
				diffs = append(diffs, fmt.Sprintf("media_info.tmdb_id: V2=%v vs Go=%v", v2MI["tmdb_id"], goMI["tmdb_id"]))
			}
		}
	}
	return diffs
}

func searchMediaDiffCompareSubtitlesEnvelope(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s", v2Map["success"], goMap["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Items, v2Arr := v2Map["data"].([]any)
	goItems, goArr := goMap["data"].([]any)
	if !v2Arr || !goArr || len(v2Items) == 0 || len(goItems) == 0 {
		return false, fmt.Sprintf("data items: V2=(ok=%v len=%d) vs Go=(ok=%v len=%d)", v2Arr, len(v2Items), goArr, len(goItems))
	}
	v2Sub, _ := v2Items[0].(map[string]any)
	goSub, _ := goItems[0].(map[string]any)
	for _, k := range []string{"site", "site_name", "title", "enclosure", "language", "subtitle_id", "file_name", "episode_list"} {
		if _, ok := goSub[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("subtitle missing key %q", k))
		}
	}
	if fmt.Sprint(v2Sub["title"]) != fmt.Sprint(goSub["title"]) {
		diffs = append(diffs, fmt.Sprintf("subtitle.title: V2=%q vs Go=%q", v2Sub["title"], goSub["title"]))
	}
	if !strings.EqualFold(fmt.Sprint(v2Sub["language"]), fmt.Sprint(goSub["language"])) {
		diffs = append(diffs, fmt.Sprintf("subtitle.language: V2=%q vs Go=%q", v2Sub["language"], goSub["language"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d subtitles(V2=%d Go=%d) matched", goRes.StatusCode, len(v2Items), len(goItems))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffParseSSEEvents(body string) []map[string]any {
	var events []map[string]any
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if raw == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err == nil {
			events = append(events, obj)
		}
	}
	return events
}

func searchMediaDiffCompareSSEStream(v2Res, goRes APIProbeResponse, kind string) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d (want 200)", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "text/event-stream") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "text/event-stream") {
		diffs = append(diffs, fmt.Sprintf("content_type: V2=%q vs Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	v2Evs := searchMediaDiffParseSSEEvents(v2Res.BodyText)
	goEvs := searchMediaDiffParseSSEEvents(goRes.BodyText)
	if len(v2Evs) == 0 || len(goEvs) == 0 {
		diffs = append(diffs, fmt.Sprintf("sse event count: V2=%d vs Go=%d", len(v2Evs), len(goEvs)))
	}
	checkStream := func(side string, evs []map[string]any) (hasDone bool, itemCount int) {
		for _, e := range evs {
			t := fmt.Sprint(e["type"])
			if t == "done" {
				hasDone = true
			}
			if arr, ok := e["items"].([]any); ok {
				if t == "replace" {
					itemCount = len(arr)
				} else {
					itemCount += len(arr)
				}
			}
		}
		if !hasDone {
			diffs = append(diffs, fmt.Sprintf("%s SSE stream missing done event", side))
		}
		if itemCount == 0 {
			diffs = append(diffs, fmt.Sprintf("%s SSE stream emitted 0 %s items", side, kind))
		}
		return hasDone, itemCount
	}
	_, v2Count := checkStream("V2", v2Evs)
	_, goCount := checkStream("Go", goEvs)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 SSE %s stream matched (V2=%d events/%d items, Go=%d events/%d items)", kind, len(v2Evs), v2Count, len(goEvs), goCount)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareRecommendDisabled(v2Res, goRes APIProbeResponse) (bool, string) {
	// AI recommend is an AI-excluded capability in Go (returns honest Response{success:false} or disabled).
	// Both V2 (with AI_AGENT_ENABLE=false) and Go return HTTP 200 JSON Response envelope.
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if _, hasS := v2Map["success"]; !hasS {
		return false, "V2 missing success key"
	}
	if _, hasS := goMap["success"]; !hasS {
		return false, "Go missing success key"
	}
	return true, fmt.Sprintf("status=200 AI-excluded recommend envelope verified (V2=%s Go=%s)", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

// ============================================================================
// Comparators: Media / TMDB / Douban / Bangumi
// ============================================================================

func searchMediaDiffCompareMedia(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "media:recognize_movie", "media:recognize_tv_custom_words", "media:recognize2_valid_token",
		"media:recognize_file_hit", "media:recognize_file2_valid_token":
		return searchMediaDiffCompareRecognizeHit(v2Res, goRes, strings.Contains(id, "recognize_file"))

	case "media:recognize_miss":
		return compareMediaRecognizeTitle(v2Res, goRes)

	case "media:recognize2_bad_token":
		return compareErrorEnvelope(v2Res, goRes)

	case "media:search_media", "media:search_collection":
		return searchMediaDiffCompareMediaInfoList(v2Res, goRes)

	case "media:search_person":
		return searchMediaDiffCompareMediaPersonList(v2Res, goRes)

	case "media:scrape_missing_path", "media:scrape_id_without_source":
		return searchMediaDiffCompareFailureResponse(v2Res, goRes)

	case "media:scrape_local_file":
		return searchMediaDiffCompareSuccessResponse(v2Res, goRes)

	case "media:category_config_get":
		return searchMediaDiffCompareCategoryConfig(v2Res, goRes)

	case "media:category_config_save":
		return searchMediaDiffCompareSuccessResponse(v2Res, goRes)

	case "media:category_list":
		return compareExactJSON(v2Res, goRes)

	case "media:groups":
		return searchMediaDiffCompareGroups(v2Res, goRes)

	case "media:group_seasons", "media:seasons_all", "media:seasons_single", "media:seasons_special_zero", "tmdb:seasons":
		return searchMediaDiffCompareSeasonsList(v2Res, goRes)

	case "media:detail_tmdb_movie", "media:detail_tmdb_tv", "media:detail_douban_movie", "media:detail_bangumi_tv",
		"douban:detail", "bangumi:detail":
		return searchMediaDiffCompareMediaInfoObject(v2Res, goRes, false)

	case "media:detail_missing":
		return searchMediaDiffCompareMediaInfoObject(v2Res, goRes, true)

	case "tmdb:season_episodes", "tmdb:season_episodes_group":
		return searchMediaDiffCompareEpisodesList(v2Res, goRes)

	case "tmdb:similar_movie", "tmdb:similar_tv", "tmdb:recommend_movie", "tmdb:recommend_tv",
		"tmdb:collection_p1", "tmdb:collection_p2", "tmdb:person_credits",
		"douban:recommend_movie", "douban:person_credits",
		"bangumi:recommend", "bangumi:person_credits":
		return searchMediaDiffCompareMediaInfoList(v2Res, goRes)

	case "tmdb:credits_movie", "tmdb:credits_tv", "douban:credits_movie", "bangumi:credits":
		return searchMediaDiffCompareMediaPersonList(v2Res, goRes)

	case "tmdb:person", "douban:person", "bangumi:person":
		return searchMediaDiffCompareMediaPersonObject(v2Res, goRes)

	case "tmdb:cache_list":
		return searchMediaDiffCompareTMDBCacheList(v2Res, goRes)

	case "tmdb:cache_delete_missing":
		return searchMediaDiffCompareFailureResponse(v2Res, goRes)

	case "tmdb:cache_clear":
		return searchMediaDiffCompareSuccessResponse(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func searchMediaDiffCompareSuccessResponse(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s",
			v2Map["success"], goMap["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d success=true matched", goRes.StatusCode)
}

func searchMediaDiffCompareRecognizeHit(v2Res, goRes APIProbeResponse, isFile bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("top_keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	v2Meta, _ := v2Map["meta_info"].(map[string]any)
	goMeta, _ := goMap["meta_info"].(map[string]any)
	if v2Meta == nil || goMeta == nil {
		diffs = append(diffs, fmt.Sprintf("meta_info: V2=%T vs Go=%T", v2Map["meta_info"], goMap["meta_info"]))
	} else {
		if isFile && (v2Meta["isfile"] != true || goMeta["isfile"] != true) {
			diffs = append(diffs, fmt.Sprintf("meta_info.isfile: V2=%v vs Go=%v", v2Meta["isfile"], goMeta["isfile"]))
		}
		for _, k := range []string{"name", "type"} {
			if !strings.EqualFold(fmt.Sprint(v2Meta[k]), fmt.Sprint(goMeta[k])) {
				diffs = append(diffs, fmt.Sprintf("meta_info.%s: V2=%v vs Go=%v", k, v2Meta[k], goMeta[k]))
			}
		}
	}
	v2MI, _ := v2Map["media_info"].(map[string]any)
	goMI, _ := goMap["media_info"].(map[string]any)
	if v2MI == nil || goMI == nil {
		diffs = append(diffs, fmt.Sprintf("media_info: V2=%T vs Go=%T", v2Map["media_info"], goMap["media_info"]))
	} else {
		diffs = append(diffs, searchMediaDiffCompareMediaInfoMaps(v2MI, goMI, false)...)
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d recognize context + media_info matched (title=%v tmdb_id=%v)", goRes.StatusCode, goMI["title"], goMI["tmdb_id"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareMediaInfoMaps(v2MI, goMI map[string]any, expectEmpty bool) []string {
	var diffs []string
	// Strictly compare ALL MediaInfo keys returned by V2 and Go with ZERO skipped keys:
	// 58 keys for schemas.MediaInfo endpoints and 68 keys for raw MediaInfo.to_dict() endpoints.
	v2Keys := sortedMapKeys(v2MI)
	goKeys := sortedMapKeys(goMI)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("media_info keys mismatch: missing_in_go=%v extra_in_go=%v",
			searchMediaDiffKeyDiff(v2Keys, goKeys), searchMediaDiffKeyDiff(goKeys, v2Keys)))
	}
	if expectEmpty {
		for _, k := range []string{"source", "title", "type", "tmdb_id"} {
			if v2MI[k] != nil || goMI[k] != nil {
				diffs = append(diffs, fmt.Sprintf("empty.%s: V2=%v vs Go=%v", k, v2MI[k], goMI[k]))
			}
		}
		return diffs
	}
	// Core display fields used by Vue frontend MediaDetailView / MediaCard.
	for _, k := range []string{"source", "type", "title", "year", "title_year"} {
		if fmt.Sprint(v2MI[k]) != fmt.Sprint(goMI[k]) {
			// For collections, V2 leaves year=null and title_year=title.
			if k == "year" && v2MI[k] == nil && goMI[k] == nil {
				continue
			}
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2MI[k], goMI[k]))
		}
	}
	// Source-specific ID field parity.
	switch fmt.Sprint(v2MI["source"]) {
	case "themoviedb":
		if fmt.Sprint(v2MI["tmdb_id"]) != fmt.Sprint(goMI["tmdb_id"]) {
			diffs = append(diffs, fmt.Sprintf("tmdb_id: V2=%#v vs Go=%#v", v2MI["tmdb_id"], goMI["tmdb_id"]))
		}
		if fmt.Sprint(v2MI["collection_id"]) != fmt.Sprint(goMI["collection_id"]) && v2MI["collection_id"] != nil && fmt.Sprint(v2MI["type"]) == "系列" {
			diffs = append(diffs, fmt.Sprintf("collection_id: V2=%#v vs Go=%#v", v2MI["collection_id"], goMI["collection_id"]))
		}
	case "douban":
		if fmt.Sprint(v2MI["douban_id"]) != fmt.Sprint(goMI["douban_id"]) {
			diffs = append(diffs, fmt.Sprintf("douban_id: V2=%#v vs Go=%#v", v2MI["douban_id"], goMI["douban_id"]))
		}
	case "bangumi":
		if fmt.Sprint(v2MI["bangumi_id"]) != fmt.Sprint(goMI["bangumi_id"]) {
			diffs = append(diffs, fmt.Sprintf("bangumi_id: V2=%#v vs Go=%#v", v2MI["bangumi_id"], goMI["bangumi_id"]))
		}
	}
	// Array fields must never be null (Vue frontend calls .map / [0]).
	for _, arrKey := range []string{"names", "actors", "directors", "genres", "episode_run_time", "season_info", "genre_ids", "origin_country", "production_countries", "episode_groups"} {
		if _, ok := goMI[arrKey].([]any); !ok {
			diffs = append(diffs, fmt.Sprintf("%s in Go is %T (want JSON array)", arrKey, goMI[arrKey]))
		}
	}
	if _, ok := goMI["seasons"].(map[string]any); !ok {
		diffs = append(diffs, fmt.Sprintf("seasons in Go is %T (want JSON object)", goMI["seasons"]))
	}
	// When V2 returns raw MediaInfo.to_dict() (68 keys), verify the 10 extra fields' shapes/values.
	if v2SY, hasSY := v2MI["season_years"]; hasSY {
		goSY, ok := goMI["season_years"].(map[string]any)
		if !ok {
			diffs = append(diffs, fmt.Sprintf("season_years in Go is %T (want JSON object)", goMI["season_years"]))
		} else if !reflect.DeepEqual(v2SY, goSY) {
			diffs = append(diffs, fmt.Sprintf("season_years: V2=%#v vs Go=%#v", v2SY, goSY))
		}
		for _, rawKey := range []string{"tmdb_info", "douban_info", "bangumi_info", "anilist_info"} {
			if !reflect.DeepEqual(v2MI[rawKey], goMI[rawKey]) {
				diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", rawKey, v2MI[rawKey], goMI[rawKey]))
			}
		}
		for _, optKey := range []string{"hk_title", "tw_title", "sg_title", "logo_path", "content_rating"} {
			if !reflect.DeepEqual(v2MI[optKey], goMI[optKey]) {
				diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", optKey, v2MI[optKey], goMI[optKey]))
			}
		}
	}
	return diffs
}

func searchMediaDiffCompareMediaInfoObject(v2Res, goRes APIProbeResponse, expectEmpty bool) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2MI, v2OK := v2Res.JSON.(map[string]any)
	goMI, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	diffs := searchMediaDiffCompareMediaInfoMaps(v2MI, goMI, expectEmpty)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d MediaInfo (%d keys) matched (source=%v title=%v)", goRes.StatusCode, len(goMI), goMI["source"], goMI["title"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareMediaInfoList(v2Res, goRes APIProbeResponse) (bool, string) {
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
		for _, d := range searchMediaDiffCompareMediaInfoMaps(v2M, goM, false) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		firstKeys := 0
		if m, ok := goArr[0].(map[string]any); ok {
			firstKeys = len(m)
		}
		return true, fmt.Sprintf("status=%d len=%d MediaInfo (%d keys) list matched", goRes.StatusCode, len(goArr), firstKeys)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareMediaPersonMaps(v2P, goP map[string]any) []string {
	var diffs []string
	if fmt.Sprint(v2P["source"]) != fmt.Sprint(goP["source"]) {
		diffs = append(diffs, fmt.Sprintf("source: V2=%#v vs Go=%#v", v2P["source"], goP["source"]))
	}
	if fmt.Sprint(v2P["id"]) != fmt.Sprint(goP["id"]) {
		diffs = append(diffs, fmt.Sprintf("id: V2=%#v vs Go=%#v", v2P["id"], goP["id"]))
	}
	if fmt.Sprint(v2P["name"]) != fmt.Sprint(goP["name"]) {
		diffs = append(diffs, fmt.Sprintf("name: V2=%#v vs Go=%#v", v2P["name"], goP["name"]))
	}
	if v2Char := strings.TrimSpace(fmt.Sprint(v2P["character"])); v2P["character"] != nil && v2Char != "" {
		if strings.TrimSpace(fmt.Sprint(goP["character"])) != v2Char {
			diffs = append(diffs, fmt.Sprintf("character: V2=%#v vs Go=%#v", v2P["character"], goP["character"]))
		}
	}
	if v2Bio := strings.TrimSpace(fmt.Sprint(v2P["biography"])); v2P["biography"] != nil && v2Bio != "" {
		if strings.TrimSpace(fmt.Sprint(goP["biography"])) != v2Bio {
			diffs = append(diffs, fmt.Sprintf("biography: V2=%#v vs Go=%#v", v2P["biography"], goP["biography"]))
		}
	}
	// Check avatar / profile_path / images presence based on source.
	switch fmt.Sprint(v2P["source"]) {
	case "themoviedb":
		if v2P["profile_path"] != nil && fmt.Sprint(v2P["profile_path"]) != fmt.Sprint(goP["profile_path"]) {
			diffs = append(diffs, fmt.Sprintf("profile_path: V2=%#v vs Go=%#v", v2P["profile_path"], goP["profile_path"]))
		}
	case "douban":
		if v2P["avatar"] != nil && goP["avatar"] == nil {
			diffs = append(diffs, fmt.Sprintf("avatar missing in Go (V2=%#v)", v2P["avatar"]))
		}
	case "bangumi":
		if v2Imgs, ok := v2P["images"].(map[string]any); ok && len(v2Imgs) > 0 {
			if goImgs, ok := goP["images"].(map[string]any); !ok || len(goImgs) == 0 {
				diffs = append(diffs, fmt.Sprintf("images missing in Go (V2=%#v Go=%#v)", v2P["images"], goP["images"]))
			}
		}
	}
	return diffs
}

func searchMediaDiffCompareMediaPersonObject(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2P, v2OK := v2Res.JSON.(map[string]any)
	goP, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	diffs := searchMediaDiffCompareMediaPersonMaps(v2P, goP)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d MediaPerson matched (source=%v id=%v name=%v)", goRes.StatusCode, goP["source"], goP["id"], goP["name"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareMediaPersonList(v2Res, goRes APIProbeResponse) (bool, string) {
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
		return false, "expected non-empty MediaPerson list"
	}
	var diffs []string
	for i := range v2Arr {
		v2P, _ := v2Arr[i].(map[string]any)
		goP, _ := goArr[i].(map[string]any)
		if v2P == nil || goP == nil {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T Go=%T", i, v2Arr[i], goArr[i]))
			continue
		}
		for _, d := range searchMediaDiffCompareMediaPersonMaps(v2P, goP) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d MediaPerson list matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareSeasonsList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	var diffs []string
	for i := range v2Arr {
		v2S, _ := v2Arr[i].(map[string]any)
		goS, _ := goArr[i].(map[string]any)
		if !reflect.DeepEqual(sortedMapKeys(v2S), sortedMapKeys(goS)) {
			diffs = append(diffs, fmt.Sprintf("[%d].keys: V2=%v vs Go=%v", i, sortedMapKeys(v2S), sortedMapKeys(goS)))
		}
		for _, k := range []string{"season_number", "episode_count", "air_date", "name"} {
			if fmt.Sprint(v2S[k]) != fmt.Sprint(goS[k]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, k, v2S[k], goS[k]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d seasons matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareEpisodesList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) || len(v2Arr) == 0 {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	var diffs []string
	for i := range v2Arr {
		v2E, _ := v2Arr[i].(map[string]any)
		goE, _ := goArr[i].(map[string]any)
		for _, k := range []string{"episode_number", "season_number", "name", "air_date", "overview", "still_path", "vote_average"} {
			if fmt.Sprint(v2E[k]) != fmt.Sprint(goE[k]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, k, v2E[k], goE[k]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d episodes matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffCompareGroups(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) || len(v2Arr) == 0 {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2G, _ := v2Arr[0].(map[string]any)
	goG, _ := goArr[0].(map[string]any)
	if fmt.Sprint(v2G["id"]) != fmt.Sprint(goG["id"]) || fmt.Sprint(v2G["name"]) != fmt.Sprint(goG["name"]) {
		return false, fmt.Sprintf("group[0]: V2=%#v vs Go=%#v", v2G, goG)
	}
	return true, fmt.Sprintf("status=%d len=%d episode groups matched", goRes.StatusCode, len(goArr))
}

func searchMediaDiffCompareCategoryConfig(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
		return false, fmt.Sprintf("category config keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData))
	}
	return true, fmt.Sprintf("status=%d category config shape (%v) matched", goRes.StatusCode, sortedMapKeys(goData))
}

func searchMediaDiffCompareTMDBCacheList(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if v2Data == nil || goData == nil {
		diffs = append(diffs, fmt.Sprintf("data object: V2=%T Go=%T", v2Map["data"], goMap["data"]))
	} else {
		if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
			diffs = append(diffs, fmt.Sprintf("data keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData)))
		}
		v2Items, v2Arr := v2Data["data"].([]any)
		goItems, goArr := goData["data"].([]any)
		if !v2Arr || !goArr {
			diffs = append(diffs, fmt.Sprintf("data.data array: V2=%T Go=%T", v2Data["data"], goData["data"]))
		} else if len(v2Items) == 0 || len(goItems) == 0 {
			diffs = append(diffs, fmt.Sprintf("cache entry count: V2=%d Go=%d (want >0)", len(v2Items), len(goItems)))
		} else {
			v2Item, _ := v2Items[0].(map[string]any)
			goItem, _ := goItems[0].(map[string]any)
			if !reflect.DeepEqual(sortedMapKeys(v2Item), sortedMapKeys(goItem)) {
				diffs = append(diffs, fmt.Sprintf("cache item keys: V2=%v vs Go=%v", sortedMapKeys(v2Item), sortedMapKeys(goItem)))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d tmdb cache envelope & item keys matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func searchMediaDiffKeyDiff(a, b []string) []string {
	setB := make(map[string]struct{}, len(b))
	for _, k := range b {
		setB[k] = struct{}{}
	}
	var out []string
	for _, k := range a {
		if _, ok := setB[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
