package httpapi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// tmdbPassthrough 把「透传 TMDB 形状」的接口统一实现：拿底层 TMDB 供应商直接请求
// V2 对应的 REST 路径，原始 JSON 原样返回。
func (d Dependencies) tmdbPassthrough(
	w http.ResponseWriter, r *http.Request,
	build func(*http.Request) (string, url.Values),
) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("themoviedb")
	tmdb, assertOK := provider.(*metadata.TMDB)
	if !ok || !assertOK || tmdb == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 TMDB 数据源"})
		return
	}
	path, query := build(r)
	result, err := tmdb.Raw(r.Context(), path, query)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("TMDB 透传失败", "path", path, "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "TMDB 请求失败，请检查网络与凭据"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func tmdbMediaType(typeName string) string {
	switch strings.ToLower(strings.TrimSpace(typeName)) {
	case strings.ToLower(string(media.TypeTV)), "tv":
		return "tv"
	default:
		return "movie"
	}
}

const tmdbMediaListPageSize = 20

// tmdbCollection 对应 V2 `GET /tmdb/collection/{collection_id}`，返回 `List[MediaInfo]`（支持 page/count 分页）。
func (d Dependencies) tmdbCollection(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	collectionID := strings.TrimSpace(chi.URLParam(r, "collection_id"))
	if collectionID == "" {
		writeJSON(w, http.StatusOK, items)
		return
	}
	client, ok := d.tmdbClient()
	if !ok {
		writeJSON(w, http.StatusOK, items)
		return
	}
	path := "collection/" + collectionID
	raw, err := client.Raw(r.Context(), path, nil)
	if err != nil {
		d.logTMDBAuxError(r, path, err)
		writeJSON(w, http.StatusOK, items)
		return
	}
	all := tmdbRawSliceToMediaInfos(raw["parts"], "movie", false)
	page := creditsPageFromRequest(r)
	count := parseHistoryInt(r.URL.Query().Get("count"), tmdbMediaListPageSize, 1, 100)
	writeJSON(w, http.StatusOK, paginateMaps(all, page, count))
}

// tmdbCreditsPageSize 是演职员分页大小，与 V2 的 count=24 一致。
const tmdbCreditsPageSize = 24

// tmdbCredits 对应 V2 `GET /tmdb/credits/{tmdbid}/{type_name}`。
//
// 这个接口不能像其它 TMDB 接口那样原样透传：V2 返回的是 `List[MediaPerson]`
// （只含 cast，每条补 source=themoviedb，id 为数值型，profile_path 相对路径）。前端
// PersonCardListView 是把响应当数组 concat 进列表的，透传 TMDB 的
// `{id, cast, crew}` 对象会让整张演员卡片渲染成空白。
func (d Dependencies) tmdbCredits(w http.ResponseWriter, r *http.Request) {
	persons := []map[string]any{}
	tmdbID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "tmdbid")))
	if err != nil || tmdbID <= 0 {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	kind := creditsMediaType(chi.URLParam(r, "type_name"))
	if kind == "" {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	client, ok := d.tmdbClient()
	if !ok {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	list, callErr := client.Credits(r.Context(), kind, tmdbID, creditsPageFromRequest(r), tmdbCreditsPageSize)
	if callErr != nil {
		// V2 在模块内部吞掉异常返回空表；这里同样降级为空表，但留下日志便于排查。
		slog.WarnContext(r.Context(), "TMDB 演职员查询失败", "tmdbid", tmdbID, "type", kind, "error", callErr)
		writeJSON(w, http.StatusOK, persons)
		return
	}
	for _, item := range list {
		var personID any = item.ID
		if n, convErr := strconv.Atoi(strings.TrimSpace(item.ID)); convErr == nil {
			personID = n
		}
		entry := map[string]any{
			"source":    item.Source,
			"id":        personID,
			"type":      item.Type,
			"name":      item.Name,
			"character": item.Character,
		}
		if item.ProfilePath != "" {
			entry["profile_path"] = item.ProfilePath
		}
		persons = append(persons, entry)
	}
	writeJSON(w, http.StatusOK, persons)
}

// tmdbClient 取当前生效的 TMDB 客户端；未配置密钥时 ok 为 false。
func (d Dependencies) tmdbClient() (*metadata.TMDB, bool) {
	if d.Metadata == nil {
		return nil, false
	}
	provider, ok := d.Metadata.Provider("themoviedb")
	if !ok {
		return nil, false
	}
	client, assertOK := provider.(*metadata.TMDB)
	if !assertOK || client == nil {
		return nil, false
	}
	return client, true
}

// creditsMediaType 把前端传来的类型名换成 TMDB 的 movie/tv。
// 中文（电影/电视剧）和英文（movie/tv）都接受，避免前端两种取值任一种落空。
func creditsMediaType(typeName string) string {
	switch strings.ToLower(strings.TrimSpace(typeName)) {
	case "电影", "movie":
		return "movie"
	case "电视剧", "tv":
		return "tv"
	default:
		return ""
	}
}

// creditsPageFromRequest 读取 page 参数，非法值按第 1 页处理（V2 默认 page=1）。
func creditsPageFromRequest(r *http.Request) int {
	page, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	if err != nil || page < 1 {
		return 1
	}
	return page
}

// tmdbPerson 对应 V2 `GET /tmdb/person/{person_id}`：在 TMDB 原始人物详情基础上补齐 `source="themoviedb"` 与默认 `type=1`。
func (d Dependencies) tmdbPerson(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("themoviedb")
	tmdb, assertOK := provider.(*metadata.TMDB)
	if !ok || !assertOK || tmdb == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 TMDB 数据源"})
		return
	}
	path := "person/" + chi.URLParam(r, "person_id")
	result, err := tmdb.Raw(r.Context(), path, nil)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("TMDB 透传失败", "path", path, "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "TMDB 请求失败，请检查网络与凭据"})
		return
	}
	if result != nil {
		if _, hasSource := result["source"]; !hasSource {
			result["source"] = "themoviedb"
		}
		if _, hasType := result["type"]; !hasType {
			result["type"] = 1
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// tmdbPersonCredits 对应 V2 `GET /tmdb/person/credits/{person_id}`，返回 `List[MediaInfo]`。
func (d Dependencies) tmdbPersonCredits(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	personID := strings.TrimSpace(chi.URLParam(r, "person_id"))
	if personID == "" {
		writeJSON(w, http.StatusOK, items)
		return
	}
	client, ok := d.tmdbClient()
	if !ok {
		writeJSON(w, http.StatusOK, items)
		return
	}
	path := "person/" + personID + "/combined_credits"
	raw, err := client.Raw(r.Context(), path, nil)
	if err != nil {
		d.logTMDBAuxError(r, path, err)
		writeJSON(w, http.StatusOK, items)
		return
	}
	all := tmdbRawSliceToMediaInfos(raw["cast"], "movie", true)
	page := creditsPageFromRequest(r)
	start := (page - 1) * tmdbMediaListPageSize
	if start >= len(all) {
		writeJSON(w, http.StatusOK, items)
		return
	}
	end := start + tmdbMediaListPageSize
	if end > len(all) {
		end = len(all)
	}
	writeJSON(w, http.StatusOK, all[start:end])
}

// tmdbRecommend 对应 V2 `GET /tmdb/recommend/{tmdbid}/{type_name}`，返回 `List[MediaInfo]`。
func (d Dependencies) tmdbRecommend(w http.ResponseWriter, r *http.Request) {
	d.tmdbMediaListEndpoint(w, r, "recommendations")
}

// tmdbSimilar 对应 V2 `GET /tmdb/similar/{tmdbid}/{type_name}`，返回 `List[MediaInfo]`。
func (d Dependencies) tmdbSimilar(w http.ResponseWriter, r *http.Request) {
	d.tmdbMediaListEndpoint(w, r, "similar")
}

func (d Dependencies) tmdbMediaListEndpoint(w http.ResponseWriter, r *http.Request, suffix string) {
	items := []map[string]any{}
	tmdbID := strings.TrimSpace(chi.URLParam(r, "tmdbid"))
	if tmdbID == "" {
		writeJSON(w, http.StatusOK, items)
		return
	}
	client, ok := d.tmdbClient()
	if !ok {
		writeJSON(w, http.StatusOK, items)
		return
	}
	mediaType := tmdbMediaType(chi.URLParam(r, "type_name"))
	page := strconv.Itoa(creditsPageFromRequest(r))
	path := mediaType + "/" + tmdbID + "/" + suffix
	raw, err := client.Raw(r.Context(), path, url.Values{"page": []string{page}})
	if err != nil {
		d.logTMDBAuxError(r, path, err)
		writeJSON(w, http.StatusOK, items)
		return
	}
	writeJSON(w, http.StatusOK, tmdbRawSliceToMediaInfos(raw["results"], mediaType, false))
}

func (d Dependencies) logTMDBAuxError(r *http.Request, path string, err error) {
	if d.Logger != nil {
		d.Logger.Warn("TMDB 请求失败", "path", path, "error", err)
	} else {
		slog.WarnContext(r.Context(), "TMDB 请求失败", "path", path, "error", err)
	}
}

func tmdbRawSliceToMediaInfos(rawList any, fallbackType string, dedupe bool) []map[string]any {
	entries, ok := rawList.([]any)
	if !ok || len(entries) == 0 {
		return []map[string]any{}
	}
	result := make([]map[string]any, 0, len(entries))
	var seen map[string]struct{}
	if dedupe {
		seen = make(map[string]struct{}, len(entries))
	}
	for _, entry := range entries {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		info, key, ok := tmdbRawObjectToMediaInfo(obj, fallbackType)
		if !ok {
			continue
		}
		if seen != nil {
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
		}
		result = append(result, info)
	}
	return result
}

func tmdbRawObjectToMediaInfo(obj map[string]any, fallbackType string) (map[string]any, string, bool) {
	id, ok := anyToInt(obj["id"])
	if !ok || id <= 0 {
		return nil, "", false
	}
	kind := strings.ToLower(strings.TrimSpace(anyToTrimmedString(obj["media_type"])))
	if kind == "" {
		kind = fallbackType
	}
	if kind != "movie" && kind != "tv" {
		return nil, "", false
	}
	title, _ := obj["title"].(string)
	original, _ := obj["original_title"].(string)
	date, _ := obj["release_date"].(string)
	if kind == "tv" {
		if tvName, _ := obj["name"].(string); tvName != "" {
			title = tvName
		}
		if tvOrig, _ := obj["original_name"].(string); tvOrig != "" {
			original = tvOrig
		}
		if tvDate, _ := obj["first_air_date"].(string); tvDate != "" {
			date = tvDate
		}
	}
	year := 0
	if trimmedDate := strings.TrimSpace(date); len(trimmedDate) >= 4 {
		if parsedYear, err := strconv.Atoi(trimmedDate[:4]); err == nil && parsedYear > 0 {
			year = parsedYear
		}
	}
	posterPath, _ := obj["poster_path"].(string)
	posterPath = strings.TrimSpace(posterPath)
	if posterPath != "" && !strings.HasPrefix(posterPath, "http://") && !strings.HasPrefix(posterPath, "https://") {
		posterPath = "https://image.tmdb.org/t/p/w500" + posterPath
	}
	backdropPath, _ := obj["backdrop_path"].(string)
	backdropPath = strings.TrimSpace(backdropPath)
	if backdropPath != "" && !strings.HasPrefix(backdropPath, "http://") && !strings.HasPrefix(backdropPath, "https://") {
		backdropPath = "https://image.tmdb.org/t/p/original" + backdropPath
	}
	overview, _ := obj["overview"].(string)
	origLang, _ := obj["original_language"].(string)
	var voteAvg float64
	if vf, ok := obj["vote_average"].(float64); ok {
		voteAvg = vf
	}
	var genreIDs []int
	if rawGenres, ok := obj["genre_ids"].([]any); ok {
		genreIDs = make([]int, 0, len(rawGenres))
		for _, g := range rawGenres {
			if gid, ok := anyToInt(g); ok {
				genreIDs = append(genreIDs, gid)
			}
		}
	}
	var originCountries []string
	if rawCountries, ok := obj["origin_country"].([]any); ok {
		originCountries = make([]string, 0, len(rawCountries))
		for _, c := range rawCountries {
			if cs, ok := c.(string); ok && strings.TrimSpace(cs) != "" {
				originCountries = append(originCountries, strings.TrimSpace(cs))
			}
		}
	}
	item := metadata.Media{
		Source:           "themoviedb",
		ID:               strconv.Itoa(id),
		Type:             kind,
		Title:            title,
		OriginalTitle:    original,
		OriginalLanguage: origLang,
		Year:             year,
		ReleaseDate:      strings.TrimSpace(date),
		Overview:         overview,
		PosterURL:        posterPath,
		BackdropURL:      backdropPath,
		VoteAverage:      voteAvg,
		GenreIDs:         genreIDs,
		OriginCountries:  originCountries,
	}
	return v2MediaInfo(item, 0), kind + ":" + strconv.Itoa(id), true
}

var _ = strings.TrimSpace
