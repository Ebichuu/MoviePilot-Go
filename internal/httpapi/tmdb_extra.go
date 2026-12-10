package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// tmdbSeasons 对应 V2 `GET /tmdb/seasons/{tmdbid}`：返回该剧集的季列表。
func (d Dependencies) tmdbSeasons(w http.ResponseWriter, r *http.Request) {
	tmdbID := chi.URLParam(r, "tmdbid")
	if rawSeasons, ok := d.tmdbRawSeasons(r, tmdbID, -1, false); ok {
		writeJSON(w, http.StatusOK, rawSeasons)
		return
	}
	writeJSON(w, http.StatusOK, d.tmdbSeasonList(r, tmdbID, -1))
}

// tmdbRawSeasons 直接从 TMDB `/3/tv/{id}` 提取完整季元数据（含 name/overview/poster_path/vote_average），
// 对齐 V2 `TmdbSeason` / `MediaSeason`。仅当 TMDB 原生客户端可用时返回 ok=true。
func (d Dependencies) tmdbRawSeasons(r *http.Request, tmdbID string, filterSeason int, hasFilter bool) ([]map[string]any, bool) {
	cleanID := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tmdbID), "tv:"), "movie:")
	if cleanID == "" {
		return nil, false
	}
	client, ok := d.tmdbClient()
	if !ok {
		return nil, false
	}
	raw, err := client.Raw(r.Context(), "tv/"+cleanID, nil)
	if err != nil {
		return nil, false
	}
	rawSeasons, ok := raw["seasons"].([]any)
	if !ok {
		return nil, false
	}
	seasons := make([]map[string]any, 0, len(rawSeasons))
	for _, entry := range rawSeasons {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		sn, hasSN := anyToInt(obj["season_number"])
		if !hasSN {
			continue
		}
		if hasFilter && filterSeason >= 0 && sn != filterSeason {
			continue
		}
		epCount, _ := anyToInt(obj["episode_count"])
		seasons = append(seasons, map[string]any{
			"air_date":      obj["air_date"],
			"episode_count": epCount,
			"name":          obj["name"],
			"overview":      obj["overview"],
			"poster_path":   obj["poster_path"],
			"season_number": sn,
			"vote_average":  obj["vote_average"],
		})
	}
	return seasons, true
}

// tmdbSeasonDetail 对应 V2 `GET /tmdb/{tmdbid}/{season}`：返回指定季的剧集列表（List[TmdbEpisode]）。
func (d Dependencies) tmdbSeasonDetail(w http.ResponseWriter, r *http.Request) {
	empty := []map[string]any{}
	tmdbID := strings.TrimSpace(chi.URLParam(r, "tmdbid"))
	season, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "season")))
	if tmdbID == "" || err != nil || season < 0 || season > maxMetadataSeason {
		writeJSON(w, http.StatusOK, empty)
		return
	}

	if episodeGroup := strings.TrimSpace(r.URL.Query().Get("episode_group")); episodeGroup != "" {
		if client, ok := d.tmdbClient(); ok {
			if raw, rawErr := client.Raw(r.Context(), "tv/episode_group/"+episodeGroup, nil); rawErr == nil {
				if episodes, found := extractTMDBEpisodeGroupSeason(raw, season); found {
					writeJSON(w, http.StatusOK, episodes)
					return
				}
			}
		}
	}

	if client, ok := d.tmdbClient(); ok {
		if raw, rawErr := client.Raw(r.Context(), fmt.Sprintf("tv/%s/season/%d", tmdbID, season), nil); rawErr == nil {
			if rawEpisodes, ok := raw["episodes"].([]any); ok {
				writeJSON(w, http.StatusOK, normalizeTMDBEpisodeSlice(rawEpisodes, season))
				return
			}
		}
	}

	list := d.tmdbSeasonList(r, tmdbID, season)
	if len(list) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	epCount, _ := anyToInt(list[0]["episode_count"])
	airDate, _ := list[0]["air_date"].(string)
	if epCount <= 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	if epCount > maxMetadataEpisodes {
		epCount = maxMetadataEpisodes
	}
	episodes := make([]map[string]any, 0, epCount)
	for i := 1; i <= epCount; i++ {
		episodes = append(episodes, map[string]any{
			"episode_number": i,
			"season_number":  season,
			"name":           fmt.Sprintf("第 %d 集", i),
			"air_date":       airDate,
			"overview":       "",
			"still_path":     "",
			"vote_average":   0.0,
		})
	}
	writeJSON(w, http.StatusOK, episodes)
}

func extractTMDBEpisodeGroupSeason(raw map[string]any, season int) ([]map[string]any, bool) {
	groups, ok := raw["groups"].([]any)
	if !ok {
		return nil, false
	}
	for idx, entry := range groups {
		group, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		order, hasOrder := anyToInt(group["order"])
		if !hasOrder {
			order = idx + 1
		}
		if order != season {
			continue
		}
		rawEpisodes, _ := group["episodes"].([]any)
		return normalizeTMDBEpisodeSlice(rawEpisodes, season), true
	}
	return nil, false
}

func normalizeTMDBEpisodeSlice(rawEpisodes []any, season int) []map[string]any {
	episodes := make([]map[string]any, 0, len(rawEpisodes))
	for idx, entry := range rawEpisodes {
		ep, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		out := make(map[string]any, len(ep)+7)
		for k, v := range ep {
			out[k] = v
		}
		epNum, hasEp := anyToInt(ep["episode_number"])
		if hasOrder, okOrd := anyToInt(ep["order"]); okOrd && hasOrder >= 0 && (!hasEp || ep["order"] != nil) {
			if _, explicitOrder := ep["order"]; explicitOrder {
				epNum = hasOrder + 1
				hasEp = true
			}
		}
		if !hasEp || epNum <= 0 {
			epNum = idx + 1
		}
		seasonNum, hasSeason := anyToInt(ep["season_number"])
		if !hasSeason || seasonNum < 0 {
			seasonNum = season
		}
		name, _ := ep["name"].(string)
		if strings.TrimSpace(name) == "" {
			name = fmt.Sprintf("第 %d 集", epNum)
		}
		airDate, _ := ep["air_date"].(string)
		overview, _ := ep["overview"].(string)
		stillPath, _ := ep["still_path"].(string)
		var voteAvg float64
		if vf, ok := ep["vote_average"].(float64); ok {
			voteAvg = vf
		}
		out["episode_number"] = epNum
		out["season_number"] = seasonNum
		out["name"] = name
		out["air_date"] = airDate
		out["overview"] = overview
		out["still_path"] = stillPath
		out["vote_average"] = voteAvg
		episodes = append(episodes, out)
	}
	return episodes
}

func (d Dependencies) tmdbSeasonList(r *http.Request, tmdbID string, season int) []map[string]any {
	seasons := []map[string]any{}
	if d.Metadata == nil || strings.TrimSpace(tmdbID) == "" {
		return seasons
	}
	item, err := d.Metadata.Detail(r.Context(), "themoviedb", typedMetadataID("themoviedb", tmdbID, media.TypeTV))
	if err != nil {
		return seasons
	}
	for _, info := range item.SeasonInfo {
		if season >= 0 && info.SeasonNumber != season {
			continue
		}
		seasons = append(seasons, map[string]any{
			"air_date": info.AirDate, "episode_count": info.EpisodeCount,
			"name": fmt.Sprintf("第 %d 季", info.SeasonNumber), "overview": nil,
			"poster_path": item.PosterURL, "season_number": info.SeasonNumber,
			"vote_average": nil,
		})
	}
	return seasons
}

// tmdbCache 保留无依赖降级函数（供最小测试直接调用）。
func tmdbCache(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).tmdbCache(w, r)
}

// tmdbCacheClear 保留无依赖降级函数。
func tmdbCacheClear(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).tmdbCacheClear(w, r)
}

// tmdbCacheDelete 保留无依赖降级函数。
func tmdbCacheDelete(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).tmdbCacheDelete(w, r)
}

type v2TMDBCacheItem struct {
	Key          string `json:"key"`
	Title        string `json:"title"`
	Year         string `json:"year"`
	MediaType    string `json:"media_type"`
	TMDBID       int    `json:"tmdb_id"`
	PosterPath   string `json:"poster_path"`
	BackdropPath string `json:"backdrop_path"`
}

// tmdbCache 对应 V2 `GET /api/v1/tmdb/cache`：返回 TMDB 识别与详情缓存统计及列表。
func (d Dependencies) tmdbCache(w http.ResponseWriter, _ *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data: map[string]any{
				"count":                    0,
				"recognized":               0,
				"unrecognized":             0,
				"shared_recognized":        0,
				"shared_recognize_enabled": false,
				"data":                     []v2TMDBCacheItem{},
			},
		})
		return
	}
	snap := d.Metadata.ListTMDBCache()
	items := make([]v2TMDBCacheItem, 0, len(snap.Data))
	for _, entry := range snap.Data {
		items = append(items, v2TMDBCacheItem{
			Key:          entry.Key,
			Title:        entry.Title,
			Year:         entry.Year,
			MediaType:    entry.MediaType,
			TMDBID:       entry.TMDBID,
			PosterPath:   entry.PosterPath,
			BackdropPath: "",
		})
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data: map[string]any{
			"count":                    snap.Count,
			"recognized":               snap.Recognized,
			"unrecognized":             snap.Unrecognized,
			"shared_recognized":        snap.SharedRecognized,
			"shared_recognize_enabled": snap.SharedRecognizeEnabled,
			"data":                     items,
		},
	})
}

// tmdbCacheClear 对应 V2 `DELETE /api/v1/tmdb/cache`：清空全部 TMDB 识别缓存。
func (d Dependencies) tmdbCacheClear(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: true, Message: "TMDB缓存已清空"})
		return
	}
	deleted, err := d.Metadata.ClearTMDBCache(r.Context())
	if err != nil && d.Logger != nil {
		d.Logger.Warn("清理底层 TMDB 缓存失败", "request_id", requestID(r.Context()), "error", err)
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "TMDB缓存已清空",
		Data:    map[string]any{"deleted": deleted},
	})
}

// tmdbCacheDelete 对应 V2 `DELETE /api/v1/tmdb/cache/{cache_key}`：删除指定 TMDB 缓存条目。
func (d Dependencies) tmdbCacheDelete(w http.ResponseWriter, r *http.Request) {
	rawKey := chi.URLParam(r, "*")
	if rawKey == "" {
		rawKey = chi.URLParam(r, "cache_key")
	}
	if unescaped, err := url.PathUnescape(rawKey); err == nil {
		rawKey = unescaped
	}
	rawKey = strings.TrimSpace(rawKey)
	if d.Metadata == nil || rawKey == "" {
		writeJSON(w, http.StatusOK, Response{Success: true})
		return
	}
	deleted, err := d.Metadata.DeleteTMDBCache(r.Context(), rawKey)
	if err != nil && d.Logger != nil {
		d.Logger.Warn("删除底层 TMDB 缓存键失败", "request_id", requestID(r.Context()), "key", rawKey, "error", err)
	}
	if !deleted {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: "TheMovieDb 识别缓存不存在",
			Data:    map[string]any{"deleted": false},
		})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "TheMovieDb 识别缓存删除成功",
		Data:    map[string]any{"deleted": deleted},
	})
}

var _ = metadata.Media{}
