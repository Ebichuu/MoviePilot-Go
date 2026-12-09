package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// mediaGroups 对应 V2 `GET /media/groups/{tmdbid}`：返回 TMDB 的剧集组列表。
func (d Dependencies) mediaGroups(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	provider, ok := d.Metadata.Provider("themoviedb")
	tmdb, assertOK := provider.(*metadata.TMDB)
	if !ok || !assertOK || tmdb == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	result, err := tmdb.Raw(r.Context(), "tv/"+chi.URLParam(r, "tmdbid")+"/episode_groups", nil)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	groups, _ := result["results"].([]any)
	if groups == nil {
		groups = []any{}
	}
	writeJSON(w, http.StatusOK, groups)
}

// mediaGroupSeasons 对应 V2 `GET /media/group/seasons/{episode_group}`：返回剧集组的季列表（`List[MediaSeason]`）。
func (d Dependencies) mediaGroupSeasons(w http.ResponseWriter, r *http.Request) {
	seasons := []map[string]any{}
	episodeGroup := strings.TrimSpace(chi.URLParam(r, "episode_group"))
	if d.Metadata == nil || episodeGroup == "" {
		writeJSON(w, http.StatusOK, seasons)
		return
	}
	provider, ok := d.Metadata.Provider("themoviedb")
	tmdb, assertOK := provider.(*metadata.TMDB)
	if !ok || !assertOK || tmdb == nil {
		writeJSON(w, http.StatusOK, seasons)
		return
	}
	result, err := tmdb.Raw(r.Context(), "tv/episode_group/"+episodeGroup, nil)
	if err != nil {
		writeJSON(w, http.StatusOK, seasons)
		return
	}
	rawGroups, ok := result["groups"].([]any)
	if !ok {
		writeJSON(w, http.StatusOK, seasons)
		return
	}
	for idx, entry := range rawGroups {
		group, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		seasonNumber, hasOrder := anyToInt(group["order"])
		if !hasOrder {
			seasonNumber = idx + 1
		}
		name, _ := group["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			name = fmt.Sprintf("第 %d 季", seasonNumber)
		}
		rawEpisodes, _ := group["episodes"].([]any)
		var airDate any
		for _, epEntry := range rawEpisodes {
			epMap, ok := epEntry.(map[string]any)
			if !ok {
				continue
			}
			if ad, _ := epMap["air_date"].(string); strings.TrimSpace(ad) != "" {
				airDate = strings.TrimSpace(ad)
				break
			}
		}
		seasons = append(seasons, map[string]any{
			"air_date":      airDate,
			"episode_count": len(rawEpisodes),
			"name":          name,
			"overview":      nil,
			"poster_path":   nil,
			"season_number": seasonNumber,
			"vote_average":  nil,
		})
	}
	writeJSON(w, http.StatusOK, seasons)
}
