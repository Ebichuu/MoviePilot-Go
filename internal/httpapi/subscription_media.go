package httpapi

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// mediaKeyParam 读取媒体键路径参数并做一次百分号解码。chi 在匹配路由时不做解码，
// 而前端（axios）会把 `themoviedb:278` 编码成 `themoviedb%3A278`，不还原就永远匹配不到。
func mediaKeyParam(r *http.Request, name string) string {
	raw := chi.URLParam(r, name)
	if decoded, err := url.PathUnescape(raw); err == nil {
		return decoded
	}
	return raw
}

// subscriptionByMedia 对应 V2 `GET /subscribe/media/{mediaid}`：按媒体键
// （themoviedb:550、douban:1292052、bangumi:253、anilist:21）查询当前用户可见的订阅。
// 推荐/发现页的每张卡片都会调用它判断“是否已订阅”，因此未命中时必须返回空订阅对象
// 而不是 404。
func (d Dependencies) subscriptionByMedia(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	source, mediaID, ok := splitMediaKey(mediaKeyParam(r, "mediaid"))
	if !ok {
		writeJSON(w, http.StatusOK, emptySubscription())
		return
	}
	season := 0
	if value := strings.TrimSpace(r.URL.Query().Get("season")); value != "" {
		season, _ = strconv.Atoi(value)
	}
	items, err := d.Store.ListSubscriptions(r.Context(), claims.Username, claims.SuperUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询订阅失败")
		return
	}
	for _, item := range items {
		if !strings.EqualFold(item.MediaSource, source) || item.MediaID != mediaID {
			continue
		}
		if season > 0 && item.Season != nil && *item.Season != season {
			continue
		}
		writeJSON(w, http.StatusOK, d.projectSingleSubscriptionV2(r.Context(), item))
		return
	}
	writeJSON(w, http.StatusOK, emptySubscription())
}

// listUserSubscriptions 对应 V2 `GET /subscribe/user/{username}`：管理员可查任意
// 用户，普通用户只能查自己，越权查询返回空数组。
func (d Dependencies) listUserSubscriptions(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	username := strings.TrimSpace(chi.URLParam(r, "username"))
	if !claims.SuperUser && username != claims.Username {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := d.Store.ListSubscriptions(r.Context(), username, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询订阅失败")
		return
	}
	writeJSON(w, http.StatusOK, d.projectSubscriptionsV2(r.Context(), items, false))
}

// splitMediaKey 解析 V2 的媒体键，并把 tmdb 归一到 themoviedb。
func splitMediaKey(value string) (string, string, bool) {
	parts := strings.SplitN(strings.TrimSpace(value), ":", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", "", false
	}
	source := strings.ToLower(strings.TrimSpace(parts[0]))
	if source == "tmdb" {
		source = "themoviedb"
	}
	if source == "" {
		return "", "", false
	}
	return source, parts[1], true
}

// emptySubscription 返回 V2 空订阅对象：对齐 V2 `Subscribe()` 经 `schemas.Subscribe` 序列化后的全部 44 个字段（全为 null）。
func emptySubscription() map[string]any {
	return map[string]any{
		"id":                nil,
		"name":              nil,
		"year":              nil,
		"type":              nil,
		"keyword":           nil,
		"tmdbid":            nil,
		"doubanid":          nil,
		"bangumiid":         nil,
		"anilistid":         nil,
		"mediaid":           nil,
		"media_source":      nil,
		"media_id":          nil,
		"season":            nil,
		"poster":            nil,
		"backdrop":          nil,
		"vote":              nil,
		"description":       nil,
		"filter":            nil,
		"include":           nil,
		"exclude":           nil,
		"quality":           nil,
		"resolution":        nil,
		"effect":            nil,
		"total_episode":     nil,
		"start_episode":     nil,
		"lack_episode":      nil,
		"completed_episode": nil,
		"note":              nil,
		"state":             nil,
		"last_update":       nil,
		"username":          nil,
		"sites":             nil,
		"downloader":        nil,
		"best_version":      nil,
		"best_version_full": nil,
		"current_priority":  nil,
		"episode_priority":  nil,
		"save_path":         nil,
		"search_imdbid":     nil,
		"date":              nil,
		"custom_words":      nil,
		"media_category":    nil,
		"filter_groups":     nil,
		"episode_group":     nil,
	}
}
