package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// mediaSearch 对应 V2 `GET /media/search?title=&type=media|collection|person`。
// 支持媒体、TMDB 合集（collection）与人物（person）搜索，按页码与数量截断返回。
func (d Dependencies) mediaSearch(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	title := strings.TrimSpace(query.Get("title"))
	searchType := strings.ToLower(strings.TrimSpace(query.Get("type")))
	if searchType == "" {
		searchType = "media"
	}
	if title == "" || d.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	page := parseHistoryInt(query.Get("page"), 1, 1, 1000)
	count := parseHistoryInt(query.Get("count"), 8, 1, 50)
	requestedSource := strings.TrimSpace(query.Get("source"))

	switch searchType {
	case "collection":
		if requestedSource != "" && !strings.EqualFold(requestedSource, "themoviedb") && !strings.EqualFold(requestedSource, "tmdb") {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		client, ok := d.tmdbClient()
		if !ok {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		raw, err := client.Raw(r.Context(), "search/collection", url.Values{"query": {title}, "page": {"1"}})
		if err != nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		entries, _ := raw["results"].([]any)
		all := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			obj, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			id, ok := anyToInt(obj["id"])
			if !ok || id <= 0 {
				continue
			}
			name, _ := obj["name"].(string)
			origName, _ := obj["original_name"].(string)
			overview, _ := obj["overview"].(string)
			origLang, _ := obj["original_language"].(string)
			poster, _ := obj["poster_path"].(string)
			if poster != "" && !strings.HasPrefix(poster, "http://") && !strings.HasPrefix(poster, "https://") {
				poster = "https://image.tmdb.org/t/p/w500" + poster
			}
			backdrop, _ := obj["backdrop_path"].(string)
			if backdrop != "" && !strings.HasPrefix(backdrop, "http://") && !strings.HasPrefix(backdrop, "https://") {
				backdrop = "https://image.tmdb.org/t/p/original" + backdrop
			}
			info := v2MediaInfoToDictDefaults()
			info["source"] = "themoviedb"
			info["type"] = "系列"
			info["title"] = name
			info["title_year"] = name
			info["original_title"] = origName
			info["original_name"] = origName
			info["original_language"] = origLang
			info["overview"] = overview
			info["poster_path"] = optionalText(poster)
			info["backdrop_path"] = optionalText(backdrop)
			info["tmdb_id"] = id
			info["collection_id"] = id
			info["mediaid_prefix"] = "themoviedb"
			info["media_id"] = strconv.Itoa(id)
			if v, _ := obj["hk_title"].(string); strings.TrimSpace(v) != "" {
				info["hk_title"] = strings.TrimSpace(v)
			}
			if v, _ := obj["tw_title"].(string); strings.TrimSpace(v) != "" {
				info["tw_title"] = strings.TrimSpace(v)
			}
			if v, _ := obj["sg_title"].(string); strings.TrimSpace(v) != "" {
				info["sg_title"] = strings.TrimSpace(v)
			}
			if v, _ := obj["logo_path"].(string); strings.TrimSpace(v) != "" {
				info["logo_path"] = strings.TrimSpace(v)
			}
			if v, _ := obj["content_rating"].(string); strings.TrimSpace(v) != "" {
				info["content_rating"] = strings.TrimSpace(v)
			}
			all = append(all, info)
		}
		writeJSON(w, http.StatusOK, paginateMaps(all, page, count))
		return

	case "person":
		if requestedSource != "" && !strings.EqualFold(requestedSource, "themoviedb") && !strings.EqualFold(requestedSource, "tmdb") {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		client, ok := d.tmdbClient()
		if !ok {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		raw, err := client.Raw(r.Context(), "search/person", url.Values{"query": {title}, "page": {"1"}})
		if err != nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		entries, _ := raw["results"].([]any)
		all := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			obj, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			id, ok := anyToInt(obj["id"])
			if !ok || id <= 0 {
				continue
			}
			person := map[string]any{
				"source":               "themoviedb",
				"id":                   id,
				"type":                 1,
				"name":                 obj["name"],
				"original_name":        obj["original_name"],
				"profile_path":         obj["profile_path"],
				"gender":               obj["gender"],
				"known_for_department": obj["known_for_department"],
				"popularity":           obj["popularity"],
				"images":               map[string]any{},
				"also_known_as":        []string{},
			}
			all = append(all, person)
		}
		writeJSON(w, http.StatusOK, paginateMaps(all, page, count))
		return

	case "media":
		result, err := d.Metadata.Search(r.Context(), metadata.Query{
			Keyword: title,
			Source:  requestedSource,
		})
		if err != nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		start := (page - 1) * count
		items := make([]map[string]any, 0, count)
		for index := start; index < len(result.Matches) && len(items) < count; index++ {
			items = append(items, v2MediaInfoToDict(result.Matches[index].Media, 0))
		}
		writeJSON(w, http.StatusOK, items)
		return

	default:
		writeJSON(w, http.StatusOK, []any{})
		return
	}
}

func paginateMaps(items []map[string]any, page, count int) []map[string]any {
	if page < 1 {
		page = 1
	}
	if count < 1 {
		count = 20
	}
	start := (page - 1) * count
	if start >= len(items) {
		return []map[string]any{}
	}
	end := min(start+count, len(items))
	return items[start:end]
}

// mediaDetail 对应 V2 `GET /media/{mediaid}?type_name=电影|电视剧&title=&year=`：
// 先按 `source:id` 直查数据源，失败且带 title 时退回按标题识别，
// 仍无结果时返回全空的 MediaInfo（V2 同样返回 `schemas.MediaInfo()`）。
func (d Dependencies) mediaDetail(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	mediaID := strings.TrimSpace(mediaKeyParam(r, "mediaid"))
	typeName := strings.TrimSpace(query.Get("type_name"))
	title := strings.TrimSpace(query.Get("title"))
	year := strings.TrimSpace(query.Get("year"))

	mediaType := media.TypeUnknown
	switch typeName {
	case "电影":
		mediaType = media.TypeMovie
	case "电视剧":
		mediaType = media.TypeTV
	}

	var item metadata.Media
	found := false
	if d.Metadata != nil {
		if source, id, ok := splitMediaKey(mediaID); ok {
			if resolved, err := d.Metadata.Detail(
				r.Context(), source, typedMetadataID(source, id, mediaType),
			); err == nil {
				item, found = resolved, true
			}
		}
		if !found && title != "" {
			parsed := media.Parse(title, media.Options{})
			if year != "" {
				parsed.Year = year
			}
			if mediaType != media.TypeUnknown {
				parsed.Type = mediaType
			}
			if resolved, ok, err := d.identifyMedia(r.Context(), parsed, "", title); err == nil && ok {
				item, found = resolved, true
			}
			// 中文名在 TMDB 上常与原名不同，识别不中时按电视剧结果回退，
			// 避免「能搜到但拿不到季信息」。
			if !found && d.Metadata != nil {
				if result, searchErr := d.Metadata.Search(r.Context(), metadata.Query{Keyword: title}); searchErr == nil {
					for _, match := range result.Matches {
						if match.Media.Type != string(media.TypeTV) && !strings.EqualFold(match.Media.Type, "tv") {
							continue
						}
						if detail, detailErr := d.Metadata.Detail(r.Context(), match.Media.Source, typedMetadataID(match.Media.Source, match.Media.ID, media.TypeTV)); detailErr == nil {
							item, found = detail, true
						}
						break
					}
				}
			}
		}
	}
	if !found {
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	writeJSON(w, http.StatusOK, v2MediaInfo(item, 0))
}

// emptyMediaInfo 返回 V2 空 MediaInfo：字段齐全但全部为空，前端据此显示「未识别」。
//
// 数组类字段必须给空数组（`episode_run_time`/`genres`/`names` 等），否则详情页模板
// 直接下标或遍历时抛异常，整页空白。
func emptyMediaInfo() map[string]any {
	info := v2MediaInfoDefaults()
	info["source"] = nil
	info["type"] = nil
	info["title"] = nil
	info["en_title"] = nil
	info["year"] = nil
	info["original_title"] = nil
	info["overview"] = nil
	info["poster_path"] = nil
	info["names"] = []string{}
	info["mediaid_prefix"] = nil
	info["media_id"] = nil
	info["seasons"] = map[string]any{}
	info["season_info"] = []any{}
	info["title_year"] = nil
	return info
}

// mediaRecognizeFile 对应 V2 `GET /media/recognize_file?path=`：按文件路径识别媒体信息，
// 返回与 V2 `schemas.Context` 对齐的顶层 8 键上下文，其中 `meta_info.isfile=true` 且保留原始文件名 `title`。
func (d Dependencies) mediaRecognizeFile(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeError(w, http.StatusBadRequest, "path不能为空")
		return
	}
	baseName := filepath.Base(strings.ReplaceAll(path, "\\", "/"))
	parsed := media.ParsePath(path, d.mediaParseOptions(r.Context(), nil))
	metaInfo := v2MetaInfo(parsed, baseName, "")
	metaInfo["isfile"] = true
	metaInfo["en_title"] = strings.TrimSpace(parsed.Name())
	metaInfo["year"] = strings.TrimSpace(parsed.Year)
	metaInfo["season"] = strings.TrimSpace(parsed.Season())
	metaInfo["episode"] = strings.TrimSpace(parsed.Episode())
	metaInfo["type"] = string(parsed.Type)
	metaInfo["original_name"] = strings.TrimSpace(parsed.OriginalName)
	metaInfo["path"] = path
	var mediaInfo any
	matchSource := "unknown"
	candidateRecognized := false
	if d.Metadata != nil {
		if item, found, err := d.identifyMedia(r.Context(), parsed, r.URL.Query().Get("source"), parsed.Name()); err == nil && found {
			mediaInfo = v2MediaInfo(item, parsed.BeginSeason)
			candidateRecognized = true
			if parsed.MediaID != "" {
				matchSource = metadataMatchSource(item.Source)
			} else {
				matchSource = "title"
			}
		}
	}
	writeJSON(w, http.StatusOK, v2Context(metaInfo, mediaInfo, matchSource, candidateRecognized))
}

// mediaSeasons 对应 V2 `GET /media/seasons?mediaid=&title=&year=&season=`：
// 返回 V2 `MediaSeason[]`。TMDB 来源优先保留上游季名称、简介、海报与评分；
// 其他来源或无原生季表时回退到统一 SeasonInfo 投影，支持 season=0（特别篇）精确筛选。
func (d Dependencies) mediaSeasons(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	title := strings.TrimSpace(query.Get("title"))
	year := strings.TrimSpace(query.Get("year"))
	mediaKey := strings.TrimSpace(query.Get("mediaid"))
	rawSeason := strings.TrimSpace(query.Get("season"))
	hasSeason := rawSeason != ""
	season := parseHistoryInt(rawSeason, -1, 0, maxMetadataSeason)

	if mediaKey != "" {
		if source, id, ok := splitMediaKey(mediaKey); ok && (strings.EqualFold(source, "themoviedb") || strings.EqualFold(source, "tmdb")) {
			if rawSeasons, okRaw := d.tmdbRawSeasons(r, id, season, hasSeason); okRaw {
				writeJSON(w, http.StatusOK, rawSeasons)
				return
			}
		}
	}

	var item metadata.Media
	found := false
	if d.Metadata != nil {
		if source, id, ok := splitMediaKey(mediaKey); ok {
			if resolved, err := d.Metadata.Detail(
				r.Context(), source, typedMetadataID(source, id, media.TypeTV),
			); err == nil {
				item, found = resolved, true
			}
		}
		if !found && title != "" {
			// 季信息只有 TMDB 提供：标题识别优先走 themoviedb，避免命中没有季表的源。
			if result, searchErr := d.Metadata.Search(r.Context(), metadata.Query{Keyword: title, Source: "themoviedb"}); searchErr == nil {
				for _, match := range result.Matches {
					detail, detailErr := d.Metadata.Detail(r.Context(), match.Media.Source, typedMetadataID(match.Media.Source, match.Media.ID, media.TypeTV))
					if detailErr == nil && len(detail.SeasonInfo) > 0 {
						item, found = detail, true
						break
					}
				}
			}
			parsed := media.Parse(title, media.Options{})
			parsed.Type = media.TypeTV
			if year != "" {
				parsed.Year = year
			}
			if resolved, ok, err := d.identifyMedia(r.Context(), parsed, "", title); err == nil && ok {
				item, found = resolved, true
			}
			// 中文名在 TMDB 上常与原名不同，识别不中时按电视剧结果回退，
			// 避免「能搜到但拿不到季信息」。
			if !found && d.Metadata != nil {
				if result, searchErr := d.Metadata.Search(r.Context(), metadata.Query{Keyword: title}); searchErr == nil {
					for _, match := range result.Matches {
						if match.Media.Type != string(media.TypeTV) && !strings.EqualFold(match.Media.Type, "tv") {
							continue
						}
						if detail, detailErr := d.Metadata.Detail(r.Context(), match.Media.Source, typedMetadataID(match.Media.Source, match.Media.ID, media.TypeTV)); detailErr == nil {
							item, found = detail, true
						}
						break
					}
				}
			}
		}
	}

	if found && strings.EqualFold(item.Source, "themoviedb") && item.ID != "" {
		if rawSeasons, okRaw := d.tmdbRawSeasons(r, item.ID, season, hasSeason); okRaw {
			writeJSON(w, http.StatusOK, rawSeasons)
			return
		}
	}

	// 搜索结果只有基础信息，季列表要再取一次详情。
	if found && len(item.SeasonInfo) == 0 && item.ID != "" && d.Metadata != nil {
		if detail, detailErr := d.Metadata.Detail(r.Context(), item.Source, typedMetadataID(item.Source, item.ID, media.TypeTV)); detailErr == nil {
			item = detail
		}
	}
	seasons := make([]map[string]any, 0, len(item.SeasonInfo))
	if found {
		for _, info := range item.SeasonInfo {
			if hasSeason && season >= 0 && info.SeasonNumber != season {
				continue
			}
			seasons = append(seasons, map[string]any{
				"air_date": info.AirDate, "episode_count": info.EpisodeCount,
				"name": fmt.Sprintf("第 %d 季", info.SeasonNumber), "overview": nil,
				"poster_path": item.PosterURL, "season_number": info.SeasonNumber,
				"vote_average": nil,
			})
		}
	}
	writeJSON(w, http.StatusOK, seasons)
}
