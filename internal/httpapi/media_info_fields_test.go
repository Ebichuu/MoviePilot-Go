package httpapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// TestV2MediaInfoKeepsFrontendRequiredFields 锁住详情页模板依赖的字段形状。
//
// 前端 `media-AFq9rljV.js` 里写的是 `media.runtime || media.episode_run_time[0]`
// 以及 `media.genres.map(...)`：字段缺省或为 null 时前者抛 TypeError、后者抛 TypeError，
// Vue 渲染中断、整页空白（2026-11-20 用户反馈「点电影进去后面又是空白」）。
// 所以这些键必须存在且是空数组/0，而不是省略。
func TestV2MediaInfoKeepsFrontendRequiredFields(t *testing.T) {
	item := metadata.Media{
		Source: "douban", ID: "36915988", Type: "movie",
		Title: "饥饿游戏：收获日出", Year: 2026,
	}
	assertMediaInfoFrontendFields(t, "v2MediaInfo", v2MediaInfo(item, 0))
	assertMediaInfoFrontendFields(t, "emptyMediaInfo", emptyMediaInfo())
}

// TestV2MediaInfoFillsKnownMetadata 确认数据源给到的字段真的用上了，而不是一律留空。
func TestV2MediaInfoFillsKnownMetadata(t *testing.T) {
	item := metadata.Media{
		Source: "themoviedb", ID: "movie:693134", Type: "movie", Title: "沙丘2",
		OriginalTitle: "Dune: Part Two", OriginalLanguage: "en", Year: 2024,
		BackdropURL: "https://image.example/backdrop.jpg", VoteAverage: 8.2,
		OriginCountries: []string{"US"}, ProductionCountries: []string{"US"},
		GenreIDs: []int{878, 12},
	}
	info := v2MediaInfo(item, 0)
	if info["backdrop_path"] != item.BackdropURL {
		t.Fatalf("backdrop_path = %v，应为 %q", info["backdrop_path"], item.BackdropURL)
	}
	if info["vote_average"] != 8.2 {
		t.Fatalf("vote_average = %v，应为 8.2", info["vote_average"])
	}
	if info["original_language"] != "en" {
		t.Fatalf("original_language = %v", info["original_language"])
	}
	if info["tmdb_id"] != 693134 {
		t.Fatalf("tmdb_id = %v，应为 693134", info["tmdb_id"])
	}
	ids, ok := info["genre_ids"].([]int)
	if !ok || len(ids) != 2 {
		t.Fatalf("genre_ids = %v", info["genre_ids"])
	}
}

func assertMediaInfoFrontendFields(t *testing.T, name string, info map[string]any) {
	t.Helper()
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("%s 序列化失败: %v", name, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("%s 反序列化失败: %v", name, err)
	}
	for _, key := range []string{
		"episode_run_time", "genres", "names", "season_info", "genre_ids",
		"origin_country", "production_countries", "production_companies",
		"spoken_languages", "networks", "actors", "directors", "created_by",
		"languages", "release_dates", "episode_groups",
	} {
		value, ok := decoded[key]
		if !ok {
			t.Fatalf("%s 缺字段 %q：前端会直接遍历，缺省即空白页", name, key)
		}
		if _, isArray := value.([]any); !isArray {
			t.Fatalf("%s 的 %q 必须是数组，实际 %T(%v)", name, key, value, value)
		}
	}
	if _, ok := decoded["vote_average"].(float64); !ok {
		t.Fatalf("%s 的 vote_average 必须是数值，实际 %T(%v)", name, decoded["vote_average"], decoded["vote_average"])
	}
	for _, key := range []string{"runtime", "number_of_seasons", "number_of_episodes", "vote_count", "popularity"} {
		value, ok := decoded[key]
		if !ok {
			t.Fatalf("%s 缺字段 %q", name, key)
		}
		if value != nil {
			if _, isNumber := value.(float64); !isNumber {
				t.Fatalf("%s 的 %q 必须是数值或 null，实际 %T(%v)", name, key, value, value)
			}
		}
	}
	// V2 `schemas.MediaInfo` 一共 58 个字段，少一个前端就可能读到 undefined。
	if len(decoded) != 58 {
		t.Fatalf("%s 字段数 = %d，应为 V2 的 58 个", name, len(decoded))
	}
}

func TestV2MediaInfoToDictIncludesAll68Fields(t *testing.T) {
	extra10 := []string{
		"anilist_info", "bangumi_info", "content_rating", "douban_info",
		"hk_title", "logo_path", "season_years", "sg_title", "tmdb_info", "tw_title",
	}

	// 1. 默认空字典必须包含全部 68 个键（58 + 10），且类型与 V2 MediaInfo.to_dict() 完全对齐。
	rawDefaults, err := json.Marshal(v2MediaInfoToDictDefaults())
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	var decodedDefaults map[string]any
	if err := json.Unmarshal(rawDefaults, &decodedDefaults); err != nil {
		t.Fatalf("unmarshal defaults: %v", err)
	}
	if len(decodedDefaults) != 68 {
		t.Fatalf("v2MediaInfoToDictDefaults 字段数 = %d，应为 68", len(decodedDefaults))
	}
	for _, k := range extra10 {
		val, exists := decodedDefaults[k]
		if !exists {
			t.Fatalf("v2MediaInfoToDictDefaults 缺少字段 %q", k)
		}
		if k == "season_years" {
			sy, ok := val.(map[string]any)
			if !ok || len(sy) != 0 {
				t.Fatalf("defaults.season_years = %#v，应为空 JSON 对象 {}", val)
			}
		} else if val != nil {
			t.Fatalf("defaults.%s = %#v，应为 null", k, val)
		}
	}

	// 2. TMDB 剧集：填充 5 个标量字段 + season_years，4 个 *_info 保持 null（对齐 V2 to_dict()）。
	tvItem := metadata.Media{
		Source:        "themoviedb",
		ID:            "tv:83867",
		Type:          "tv",
		Title:         "安多",
		Year:          2022,
		HKTitle:       "安道爾",
		TWTitle:       "安道爾",
		SGTitle:       "安多",
		LogoPath:      "https://image.tmdb.org/t/p/original/andor_logo.png",
		ContentRating: "TV-14",
		SeasonInfo: []metadata.SeasonInfo{
			{SeasonNumber: 1, EpisodeCount: 12, AirDate: "2022-09-21"},
			{SeasonNumber: 2, EpisodeCount: 12, AirDate: "2025-04-22"},
		},
	}
	rawTV, err := json.Marshal(v2MediaInfoToDict(tvItem, 0))
	if err != nil {
		t.Fatalf("marshal tv: %v", err)
	}
	var decodedTV map[string]any
	if err := json.Unmarshal(rawTV, &decodedTV); err != nil {
		t.Fatalf("unmarshal tv: %v", err)
	}
	if len(decodedTV) != 68 {
		t.Fatalf("v2MediaInfoToDict(tv) 字段数 = %d，应为 68", len(decodedTV))
	}
	if decodedTV["hk_title"] != "安道爾" || decodedTV["tw_title"] != "安道爾" || decodedTV["sg_title"] != "安多" {
		t.Fatalf("regional titles = hk:%v tw:%v sg:%v", decodedTV["hk_title"], decodedTV["tw_title"], decodedTV["sg_title"])
	}
	if decodedTV["logo_path"] != tvItem.LogoPath || decodedTV["content_rating"] != "TV-14" {
		t.Fatalf("logo_path=%v content_rating=%v", decodedTV["logo_path"], decodedTV["content_rating"])
	}
	for _, rawKey := range []string{"tmdb_info", "douban_info", "bangumi_info", "anilist_info"} {
		if decodedTV[rawKey] != nil {
			t.Fatalf("%s = %#v，V2 to_dict() 固定序列化为 null", rawKey, decodedTV[rawKey])
		}
	}
	sy, ok := decodedTV["season_years"].(map[string]any)
	if !ok || sy["1"] != "2022" || sy["2"] != "2025" || len(sy) != 2 {
		t.Fatalf("season_years = %#v，应为 {\"1\":\"2022\",\"2\":\"2025\"}", decodedTV["season_years"])
	}

	// 3. 豆瓣剧集无 SeasonInfo 时回退到 season -> year；电影保持空对象 {}。
	doubanTV := v2MediaInfoToDict(metadata.Media{Source: "douban", ID: "1", Type: "tv", Title: "某剧", Year: 2024}, 2)
	if dsy, ok := doubanTV["season_years"].(map[string]any); !ok || dsy["2"] != "2024" {
		t.Fatalf("douban tv season_years = %#v", doubanTV["season_years"])
	}
	movie := v2MediaInfoToDict(metadata.Media{Source: "themoviedb", ID: "438631", Type: "movie", Title: "沙丘", Year: 2021}, 0)
	if msy, ok := movie["season_years"].(map[string]any); !ok || len(msy) != 0 {
		t.Fatalf("movie season_years = %#v，应为 {}", movie["season_years"])
	}
}

func TestV2MediaPersonFull25Keys(t *testing.T) {
	wantKeys := []string{
		"also_known_as", "avatar", "biography", "birthday", "career", "character", "credit_id",
		"deathday", "gender", "id", "images", "imdb_id", "known_for_department", "latin_name",
		"name", "original_name", "place_of_birth", "popularity", "profile_path", "relation",
		"roles", "source", "title", "type", "url",
	}
	raw, err := json.Marshal(v2MediaPerson("themoviedb", map[string]any{
		"id":            "1190668",
		"name":          "Timothée Chalamet",
		"profile_path":  "/chalamet.jpg",
		"gender":        2,
		"adult":         false, // 非 schemas.MediaPerson 字段应被剥离
		"unknown_extra": "ignored",
	}))
	if err != nil {
		t.Fatalf("marshal MediaPerson: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal MediaPerson: %v", err)
	}
	if len(decoded) != 25 {
		t.Fatalf("MediaPerson keys = %d, want 25: %#v", len(decoded), decoded)
	}
	for _, k := range wantKeys {
		if _, ok := decoded[k]; !ok {
			t.Fatalf("MediaPerson missing key %q", k)
		}
	}
	if decoded["source"] != "themoviedb" || decoded["id"] != float64(1190668) || decoded["type"] != float64(1) {
		t.Fatalf("MediaPerson core fields mismatch: %#v", decoded)
	}
	for _, arrKey := range []string{"also_known_as", "roles", "career"} {
		if arr, ok := decoded[arrKey].([]any); !ok || len(arr) != 0 {
			t.Fatalf("MediaPerson.%s = %#v, want []", arrKey, decoded[arrKey])
		}
	}
	if imgs, ok := decoded["images"].(map[string]any); !ok || len(imgs) != 0 {
		t.Fatalf("MediaPerson.images = %#v, want {}", decoded["images"])
	}
}

func TestV2MetaInfoFull34Keys(t *testing.T) {
	wantKeys := []string{
		"anilistid", "apply_words", "audio_encode", "bangumiid", "begin_episode", "begin_season",
		"cn_name", "doubanid", "edition", "en_name", "end_episode", "end_season", "episode_group",
		"episode_list", "isfile", "media_id", "media_source", "name", "org_string", "part",
		"resource_effect", "resource_pix", "resource_team", "resource_type", "season_episode",
		"subtitle", "title", "tmdbid", "total_episode", "total_season", "type", "video_encode",
		"web_source", "year",
	}
	parsed := media.Parse("Andor.S01E02.2022.2160p.WEB-DL.DDP5.1.H265-GROUP.mkv", media.Options{
		CustomWords: []string{"WEB-DL => "},
	})
	raw, err := json.Marshal(v2MetaInfo(parsed, "Andor.S01E02.2022.2160p.WEB-DL.DDP5.1.H265-GROUP.mkv", ""))
	if err != nil {
		t.Fatalf("marshal MetaInfo: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal MetaInfo: %v", err)
	}
	if len(decoded) != 34 {
		t.Fatalf("MetaInfo keys = %d, want 34: %#v", len(decoded), decoded)
	}
	for _, k := range wantKeys {
		if _, ok := decoded[k]; !ok {
			t.Fatalf("MetaInfo missing key %q", k)
		}
	}
	if decoded["isfile"] != true || decoded["title"] != "Andor.S01E02.2022.2160p.WEB-DL.DDP5.1.H265-GROUP.mkv" {
		t.Fatalf("isfile/title = %v/%v", decoded["isfile"], decoded["title"])
	}
	if decoded["org_string"] != "Andor.S01E02.2022.2160p..DDP5.1.H265-GROUP" {
		t.Fatalf("org_string = %#v", decoded["org_string"])
	}
	if decoded["season_episode"] != "S01 E02" || decoded["total_season"] != float64(1) || decoded["total_episode"] != float64(1) {
		t.Fatalf("season/episode = %v / %v / %v", decoded["season_episode"], decoded["total_season"], decoded["total_episode"])
	}
	if !reflect.DeepEqual(decoded["episode_list"], []any{float64(2)}) {
		t.Fatalf("episode_list = %#v, want [2]", decoded["episode_list"])
	}
	if decoded["audio_encode"] != "DDP 5.1" || decoded["resource_team"] != nil {
		t.Fatalf("audio_encode/resource_team = %#v / %#v", decoded["audio_encode"], decoded["resource_team"])
	}
	if decoded["cn_name"] != nil || decoded["subtitle"] != nil || decoded["web_source"] != nil {
		t.Fatalf("nullable string defaults = cn:%#v sub:%#v web:%#v", decoded["cn_name"], decoded["subtitle"], decoded["web_source"])
	}
}

func TestV2MediaInfoDetailLinkAndSourceFields(t *testing.T) {
	empty := emptyMediaInfo()
	if empty["runtime"] != nil || empty["number_of_episodes"] != 0 || empty["number_of_seasons"] != 0 {
		t.Fatalf("emptyMediaInfo defaults mismatch: runtime=%#v eps=%#v seasons=%#v",
			empty["runtime"], empty["number_of_episodes"], empty["number_of_seasons"])
	}
	tmdbMovie := v2MediaInfo(metadata.Media{
		Source: "themoviedb", ID: "693134", Type: "movie", Title: "沙丘2", OriginalTitle: "Dune: Part Two", Year: 2024,
	}, 0)
	if tmdbMovie["detail_link"] != "https://www.themoviedb.org/movie/693134" || tmdbMovie["en_title"] != nil {
		t.Fatalf("tmdb detail_link/en_title = %#v / %#v", tmdbMovie["detail_link"], tmdbMovie["en_title"])
	}
	anilistTV := v2MediaInfo(metadata.Media{
		Source: "anilist", ID: "154587", Type: "tv", Title: "葬送のフリーレン",
		EnglishTitle: "Frieren: Beyond Journey's End", Year: 2023,
		ReleaseDate: "2023-09-29", LastAirDate: "2024-03-22", Status: "FINISHED",
		Genres: []string{"Fantasy"}, ProductionCompanies: []string{"MADHOUSE"},
		OriginCountries: []string{"JP"}, OriginalLanguage: "ja",
		Runtime: 24, Popularity: 320000, NumberOfSeasons: 1, NumberOfEpisodes: 28,
	}, 0)
	if anilistTV["detail_link"] != "https://anilist.co/anime/154587" ||
		anilistTV["en_title"] != "Frieren: Beyond Journey's End" ||
		anilistTV["first_air_date"] != "2023-09-29" ||
		anilistTV["last_air_date"] != "2024-03-22" ||
		anilistTV["status"] != "FINISHED" {
		t.Fatalf("anilist rich fields mismatch: %#v", anilistTV)
	}
}
