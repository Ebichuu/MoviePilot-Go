package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const (
	subscribeShareCacheTTL  = 30 * time.Minute
	subscribeShareMaxCache  = 64
	subscribeShareMaxBytes  = 4 << 20
	followSubscribersCfgKey = "FollowSubscribers"
)

// subscribeShareServerBaseURL 默认指向 MoviePilot 官方共享服务端（与 V2 `settings.MP_SERVER_HOST` 对齐）；
// 本地存储集成测试可将其置空以保持离线确定性。
var subscribeShareServerBaseURL = "https://movie-pilot.org"

type subscribeShareCacheEntry struct {
	raw       []byte
	fetchedAt time.Time
}

type subscribeShareCache struct {
	mu      sync.Mutex
	entries map[string]subscribeShareCacheEntry
}

var defaultSubscribeShareCache = &subscribeShareCache{
	entries: make(map[string]subscribeShareCacheEntry),
}

func (c *subscribeShareCache) get(key string, now time.Time) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.Sub(entry.fetchedAt) >= subscribeShareCacheTTL {
		return nil, false
	}
	return append([]byte(nil), entry.raw...), true
}

func (c *subscribeShareCache) set(key string, raw []byte, now time.Time) {
	if len(raw) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= subscribeShareMaxCache {
		for k, v := range c.entries {
			if now.Sub(v.fetchedAt) >= subscribeShareCacheTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= subscribeShareMaxCache {
			for k := range c.entries {
				delete(c.entries, k)
				break
			}
		}
	}
	c.entries[key] = subscribeShareCacheEntry{
		raw:       append([]byte(nil), raw...),
		fetchedAt: now,
	}
}

func (c *subscribeShareCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]subscribeShareCacheEntry)
}

func newShareKey() string {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buffer)
}

func subscribeShareV2(share database.SubscribeShare) map[string]any {
	season := any(nil)
	if share.Season != nil {
		season = *share.Season
	}
	return map[string]any{
		"id":           share.ID,
		"share_key":    share.ShareKey,
		"username":     share.Username,
		"title":        share.Title,
		"media_type":   share.MediaType,
		"year":         share.Year,
		"season":       season,
		"media_source": share.MediaSource,
		"media_id":     share.MediaID,
		"tmdbid":       share.MediaID,
		"sites":        share.Sites,
		"filter":       share.Filter,
		"description":  share.Description,
		"poster":       share.Poster,
		"follow_count": share.FollowCount,
		"created_at":   share.CreatedAt.Format(time.RFC3339),
	}
}

func readShareID(r *http.Request) int64 {
	value := strings.TrimSpace(r.URL.Query().Get("share_id"))
	if value == "" {
		var body struct {
			ShareID json.Number `json:"share_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			value = body.ShareID.String()
		}
	}
	id, _ := strconv.ParseInt(value, 10, 64)
	return id
}

func (d Dependencies) fetchUpstreamSubscribeShareList(ctx context.Context, path string, params url.Values) ([]map[string]any, error) {
	base := strings.TrimRight(strings.TrimSpace(subscribeShareServerBaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("upstream disabled")
	}
	endpoint := base + path
	cacheKey := path
	if len(params) > 0 {
		encoded := params.Encode()
		endpoint += "?" + encoded
		cacheKey += "?" + encoded
	}
	now := time.Now()
	if raw, ok := defaultSubscribeShareCache.get(cacheKey, now); ok {
		var cached []map[string]any
		if err := json.Unmarshal(raw, &cached); err == nil {
			return cached, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")

	resp, err := popularSubscribeHTTPClient(d.Config.ProxyHost).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("movie-pilot.org 返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, subscribeShareMaxBytes))
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		defaultSubscribeShareCache.set(cacheKey, raw, now)
	}
	return items, nil
}

func (d Dependencies) postUpstreamSubscribeShare(ctx context.Context, payload map[string]any) (bool, string) {
	base := strings.TrimRight(strings.TrimSpace(subscribeShareServerBaseURL), "/")
	if base == "" {
		return false, "远端订阅分享服务未配置"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, "序列化分享数据失败"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/subscribe/share", bytes.NewReader(body))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := popularSubscribeHTTPClient(d.Config.ProxyHost).Do(req)
	if err != nil {
		return false, "连接分享服务器失败：" + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil && (parsed.Success || parsed.Message != "") {
		if parsed.Success {
			defaultSubscribeShareCache.clear()
		}
		return parsed.Success, parsed.Message
	}
	if resp.StatusCode == http.StatusOK {
		defaultSubscribeShareCache.clear()
		return true, ""
	}
	return false, fmt.Sprintf("分享服务器返回 HTTP %d", resp.StatusCode)
}

func (d Dependencies) deleteUpstreamSubscribeShare(ctx context.Context, shareID int64, shareUID string) (bool, string) {
	base := strings.TrimRight(strings.TrimSpace(subscribeShareServerBaseURL), "/")
	if base == "" {
		return false, "远端订阅分享服务未配置"
	}
	endpoint := fmt.Sprintf("%s/subscribe/share/%d?share_uid=%s", base, shareID, url.QueryEscape(shareUID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")

	resp, err := popularSubscribeHTTPClient(d.Config.ProxyHost).Do(req)
	if err != nil {
		return false, "连接分享服务器失败：" + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil && (parsed.Success || parsed.Message != "") {
		if parsed.Success {
			defaultSubscribeShareCache.clear()
		}
		return parsed.Success, parsed.Message
	}
	if resp.StatusCode == http.StatusOK {
		defaultSubscribeShareCache.clear()
		return true, ""
	}
	return false, fmt.Sprintf("分享服务器返回 HTTP %d", resp.StatusCode)
}

func (d Dependencies) notifyUpstreamSubscribeFork(shareID int64) {
	base := strings.TrimRight(strings.TrimSpace(subscribeShareServerBaseURL), "/")
	if base == "" || shareID <= 0 {
		return
	}
	proxyHost := d.Config.ProxyHost
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		endpoint := fmt.Sprintf("%s/subscribe/fork/%d", base, shareID)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		resp, err := popularSubscribeHTTPClient(proxyHost).Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
}

// createSubscribeShare 对应 V2 `POST /subscribe/share`：
// 前端携带 share_title/share_comment/share_user 时转发至 MoviePilot 社区分享服务端；
// 仅携带 subscribe_id/description 时落本地 subscribe_shares 表。
func (d Dependencies) createSubscribeShare(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	var body struct {
		SubscribeID  json.Number `json:"subscribe_id"`
		Description  string      `json:"description"`
		ShareTitle   string      `json:"share_title"`
		ShareComment string      `json:"share_comment"`
		ShareUser    string      `json:"share_user"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	subscribeID, err := body.SubscribeID.Int64()
	if err != nil || subscribeID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "subscribe_id 无效"})
		return
	}
	items, err := d.Store.ListSubscriptions(r.Context(), claims.Username, claims.SuperUser)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取订阅失败：" + err.Error()})
		return
	}
	var matched *database.Subscription
	for index := range items {
		if items[index].ID == subscribeID {
			matched = &items[index]
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "订阅不存在"})
		return
	}

	if strings.TrimSpace(body.ShareTitle) != "" && strings.TrimSpace(subscribeShareServerBaseURL) != "" {
		payload := map[string]any{
			"share_title":   strings.TrimSpace(body.ShareTitle),
			"share_comment": strings.TrimSpace(body.ShareComment),
			"share_user":    strings.TrimSpace(body.ShareUser),
			"share_uid":     claims.Username,
			"name":          matched.Name,
			"year":          matched.Year,
			"type":          matched.MediaType,
			"media_source":  matched.MediaSource,
			"media_id":      matched.MediaID,
		}
		if matched.Season != nil {
			payload["season"] = *matched.Season
		}
		if strings.EqualFold(matched.MediaSource, "themoviedb") || strings.EqualFold(matched.MediaSource, "tmdb") {
			if tid, convErr := strconv.Atoi(strings.TrimSpace(matched.MediaID)); convErr == nil && tid > 0 {
				payload["tmdbid"] = tid
			}
		} else if strings.EqualFold(matched.MediaSource, "douban") {
			payload["doubanid"] = strings.TrimSpace(matched.MediaID)
		} else if strings.EqualFold(matched.MediaSource, "bangumi") {
			if bid, convErr := strconv.Atoi(strings.TrimSpace(matched.MediaID)); convErr == nil && bid > 0 {
				payload["bangumiid"] = bid
			}
		}
		for _, k := range []string{
			"keyword", "poster", "backdrop", "vote", "description", "filter", "include", "exclude",
			"quality", "resolution", "effect", "sites", "best_version", "custom_words",
			"media_category", "filter_groups", "total_episode", "start_episode", "episode_group",
		} {
			if val, exists := matched.Config[k]; exists && val != nil {
				payload[k] = val
			}
		}
		okRemote, msgRemote := d.postUpstreamSubscribeShare(r.Context(), payload)
		writeJSON(w, http.StatusOK, Response{Success: okRemote, Message: msgRemote})
		return
	}

	sites := []int{}
	if raw, exists := matched.Config["sites"]; exists {
		switch value := raw.(type) {
		case []any:
			for _, item := range value {
				if number, isNumber := item.(float64); isNumber {
					sites = append(sites, int(number))
				}
			}
		case []int:
			sites = append(sites, value...)
		}
	}
	filter := ""
	if raw, exists := matched.Config["filter"]; exists {
		if text, isText := raw.(string); isText {
			filter = text
		}
	}
	poster := ""
	if raw, exists := matched.Config["poster"]; exists {
		if text, isText := raw.(string); isText {
			poster = text
		}
	}
	created, err := d.Store.CreateSubscribeShare(r.Context(), database.SubscribeShare{
		ShareKey:    newShareKey(),
		Username:    claims.Username,
		Title:       matched.Name,
		MediaType:   matched.MediaType,
		Year:        matched.Year,
		Season:      matched.Season,
		MediaSource: matched.MediaSource,
		MediaID:     matched.MediaID,
		Sites:       sites,
		Filter:      filter,
		Description: strings.TrimSpace(body.Description),
		Poster:      poster,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "创建分享失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "分享创建成功",
		"data":    subscribeShareV2(created),
	})
}

// listSubscribeShares 对应 V2 `GET /subscribe/shares`：
// 优先拉取 MoviePilot 社区订阅分享列表（带 30 分钟缓存与筛选参数透传），离线/未启用远端时回退本地分享。
func (d Dependencies) listSubscribeShares(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}

	if strings.TrimSpace(subscribeShareServerBaseURL) != "" {
		q := r.URL.Query()
		page, count := mediaPage(r, 30)
		params := url.Values{}
		params.Set("page", strconv.Itoa(page))
		params.Set("count", strconv.Itoa(count))
		for _, key := range []string{"name", "genre_id", "min_rating", "max_rating", "sort_type"} {
			if v := strings.TrimSpace(q.Get(key)); v != "" {
				params.Set(key, v)
			}
		}
		if upstream, err := d.fetchUpstreamSubscribeShareList(r.Context(), "/subscribe/shares", params); err == nil {
			if upstream == nil {
				upstream = []map[string]any{}
			}
			writeJSON(w, http.StatusOK, upstream)
			return
		} else {
			d.logRecommendError(r.Context(), "subscribe_shares", err)
		}
	}

	shares, err := d.Store.ListSubscribeShares(r.Context(), claims.Username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取分享失败：" + err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(shares))
	for _, share := range shares {
		items = append(items, subscribeShareV2(share))
	}
	writeJSON(w, http.StatusOK, items)
}

// deleteSubscribeShare 对应 V2 `DELETE /subscribe/share/{share_id}`。
func (d Dependencies) deleteSubscribeShare(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	shareID, _ := strconv.ParseInt(chi.URLParam(r, "share_id"), 10, 64)
	if shareID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_id 无效"})
		return
	}
	if shareUID := strings.TrimSpace(r.URL.Query().Get("share_uid")); shareUID != "" && strings.TrimSpace(subscribeShareServerBaseURL) != "" {
		okRemote, msgRemote := d.deleteUpstreamSubscribeShare(r.Context(), shareID, shareUID)
		writeJSON(w, http.StatusOK, Response{Success: okRemote, Message: msgRemote})
		return
	}
	removed, err := d.Store.DeleteSubscribeShare(r.Context(), claims.Username, shareID)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "删除分享失败：" + err.Error()})
		return
	}
	if !removed {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "分享不存在或无权删除"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "分享已删除"})
}

// subscribeShareStatistics 对应 V2 `GET /subscribe/share/statistics`：
// 返回 V2 `List[schemas.SubscribeShareStatistics]`（`[{share_user, share_count, total_reuse_count}]`）。
func (d Dependencies) subscribeShareStatistics(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if strings.TrimSpace(subscribeShareServerBaseURL) != "" {
		if upstream, err := d.fetchUpstreamSubscribeShareList(r.Context(), "/subscribe/share/statistics", nil); err == nil {
			if upstream == nil {
				upstream = []map[string]any{}
			}
			writeJSON(w, http.StatusOK, upstream)
			return
		} else {
			d.logRecommendError(r.Context(), "subscribe_share_statistics", err)
		}
	}
	shares, err := d.Store.ListSubscribeShares(r.Context(), claims.Username)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if len(shares) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	follows := int64(0)
	for _, share := range shares {
		follows += share.FollowCount
	}
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"share_user":        claims.Username,
			"share_count":       len(shares),
			"total_reuse_count": follows,
		},
	})
}

func (d Dependencies) loadFollowSubscribers(ctx context.Context) []string {
	if d.Store == nil {
		return []string{}
	}
	var raw []string
	found, err := d.Store.GetSetting(ctx, followSubscribersCfgKey, &raw)
	if err != nil || !found || len(raw) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// listSubscribeFollows 对应 V2 `GET /subscribe/follow`：
// 若本地有按 share_id 关注的记录则兼容返回，否则返回 V2 `FollowSubscribers`（`List[str]`）。
func (d Dependencies) listSubscribeFollows(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if followedUIDs := d.loadFollowSubscribers(r.Context()); len(followedUIDs) > 0 {
		writeJSON(w, http.StatusOK, followedUIDs)
		return
	}
	shares, err := d.Store.ListSubscribeFollows(r.Context(), claims.Username)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取关注失败：" + err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(shares))
	for _, share := range shares {
		items = append(items, subscribeShareV2(share))
	}
	writeJSON(w, http.StatusOK, items)
}

// followSubscribeShare 对应 V2 `POST /subscribe/follow`：
// 支持 V2 `share_uid`（持久化至 `FollowSubscribers`）及本地 `share_id`。
func (d Dependencies) followSubscribeShare(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	if shareUID := strings.TrimSpace(r.URL.Query().Get("share_uid")); shareUID != "" {
		subscribers := d.loadFollowSubscribers(r.Context())
		exists := false
		for _, item := range subscribers {
			if item == shareUID {
				exists = true
				break
			}
		}
		if !exists {
			subscribers = append(subscribers, shareUID)
			if err := d.Store.SetSetting(r.Context(), followSubscribersCfgKey, subscribers, false); err != nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "关注失败：" + err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, Response{Success: true, Message: "已关注该分享人"})
		return
	}
	shareID := readShareID(r)
	if shareID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_id 无效"})
		return
	}
	if _, err := d.Store.FollowSubscribeShare(r.Context(), claims.Username, shareID); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "关注失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "已关注该分享"})
}

// unfollowSubscribeShare 对应 V2 `DELETE /subscribe/follow`：
// 支持 V2 `share_uid`（从 `FollowSubscribers` 移除）及本地 `share_id`。
func (d Dependencies) unfollowSubscribeShare(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	if shareUID := strings.TrimSpace(r.URL.Query().Get("share_uid")); shareUID != "" {
		subscribers := d.loadFollowSubscribers(r.Context())
		filtered := make([]string, 0, len(subscribers))
		changed := false
		for _, item := range subscribers {
			if item == shareUID {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if changed {
			if err := d.Store.SetSetting(r.Context(), followSubscribersCfgKey, filtered, false); err != nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "取消关注失败：" + err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, Response{Success: true, Message: "已取消关注"})
		return
	}
	shareID := readShareID(r)
	if shareID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_id 无效"})
		return
	}
	removed, err := d.Store.UnfollowSubscribeShare(r.Context(), claims.Username, shareID)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "取消关注失败：" + err.Error()})
		return
	}
	if !removed {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "尚未关注该分享"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "已取消关注"})
}

// forkSubscribeShare 对应 V2 `POST /subscribe/fork`：
// 支持前端直接提交完整社区 `SubscribeShare` 对象复用订阅并回传复用计数，同时兼容本地 `share_id`。
func (d Dependencies) forkSubscribeShare(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未登录"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}

	rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var payload map[string]any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		_ = json.Unmarshal(rawBody, &payload)
	}

	// 1. V2 社区分享复用：请求体包含 name 字段（完整 SubscribeShare JSON）。
	if payload != nil {
		if name, _ := payload["name"].(string); strings.TrimSpace(name) != "" {
			mediaType, _ := payload["type"].(string)
			if strings.TrimSpace(mediaType) == "" {
				mediaType = "电视剧"
			}
			year := anyToTrimmedString(payload["year"])
			var seasonPtr *int
			if s, ok := anyToInt(payload["season"]); ok && s > 0 {
				seasonPtr = &s
			}
			mediaSource := strings.TrimSpace(anyToTrimmedString(payload["media_source"]))
			mediaID := strings.TrimSpace(anyToTrimmedString(payload["media_id"]))
			if mediaSource == "" || mediaID == "" {
				if tid, ok := anyToInt(payload["tmdbid"]); ok && tid > 0 {
					mediaSource, mediaID = "themoviedb", strconv.Itoa(tid)
				} else if did := strings.TrimSpace(anyToTrimmedString(payload["doubanid"])); did != "" {
					mediaSource, mediaID = "douban", did
				} else if bid, ok := anyToInt(payload["bangumiid"]); ok && bid > 0 {
					mediaSource, mediaID = "bangumi", strconv.Itoa(bid)
				} else if aid, ok := anyToInt(payload["anilistid"]); ok && aid > 0 {
					mediaSource, mediaID = "anilist", strconv.Itoa(aid)
				}
			}
			cfg := map[string]any{}
			for _, k := range []string{
				"keyword", "poster", "backdrop", "vote", "description", "filter", "include", "exclude",
				"quality", "resolution", "effect", "sites", "best_version", "custom_words",
				"media_category", "filter_groups", "total_episode", "start_episode", "episode_group",
				"tmdbid", "doubanid", "bangumiid", "anilistid", "save_path", "downloader",
			} {
				if val, exists := payload[k]; exists && val != nil {
					cfg[k] = val
				}
			}
			id, err := d.Store.CreateSubscription(r.Context(), database.NewSubscription{
				Username:    claims.Username,
				Name:        strings.TrimSpace(name),
				MediaType:   strings.TrimSpace(mediaType),
				Year:        year,
				Season:      seasonPtr,
				MediaSource: mediaSource,
				MediaID:     mediaID,
				State:       subscription.PendingSearch,
				Config:      cfg,
			})
			if err != nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "创建订阅失败：" + err.Error()})
				return
			}
			if remoteShareID, ok := anyToInt(payload["id"]); ok && remoteShareID > 0 {
				d.notifyUpstreamSubscribeFork(int64(remoteShareID))
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"success": true,
				"message": "已将分享转为订阅",
				"data":    map[string]any{"id": id},
			})
			return
		}
	}

	// 2. 兼容本地 share_id（query 或 JSON body）。
	shareIDStr := strings.TrimSpace(r.URL.Query().Get("share_id"))
	var shareID int64
	if shareIDStr != "" {
		shareID, _ = strconv.ParseInt(shareIDStr, 10, 64)
	} else if payload != nil {
		if sid, ok := anyToInt(payload["share_id"]); ok {
			shareID = int64(sid)
		}
	}
	if shareID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_id 无效"})
		return
	}
	share, err := d.Store.GetSubscribeShare(r.Context(), shareID)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "分享不存在"})
		return
	}
	config := map[string]any{"sites": share.Sites}
	if share.Filter != "" {
		config["filter"] = share.Filter
	}
	id, err := d.Store.CreateSubscription(r.Context(), database.NewSubscription{
		Username:    claims.Username,
		Name:        share.Title,
		MediaType:   share.MediaType,
		Year:        share.Year,
		Season:      share.Season,
		MediaSource: share.MediaSource,
		MediaID:     share.MediaID,
		State:       subscription.PendingSearch,
		Config:      config,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "创建订阅失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "已将分享转为订阅",
		"data":    map[string]any{"id": id},
	})
}

func anyToTrimmedString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case json.Number:
		return strings.TrimSpace(t.String())
	default:
		return ""
	}
}

func anyToInt(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	default:
		return 0, false
	}
}

// checkSubscribeShare 对应 V2 `GET /subscribe/check`，按 share_key 查分享。
func (d Dependencies) checkSubscribeShare(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("share_key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("sharekey"))
	}
	if key == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_key 不能为空"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	share, err := d.Store.GetSubscribeShareByKey(r.Context(), key)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "分享不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": subscribeShareV2(share)})
}

// refreshSubscribeShare 对应 V2 `GET /subscribe/refresh`：
// 携带 share_id 时返回该分享最新状态；未携带 share_id 且装配了调度器时，对齐 V2 触发全量订阅刷新（RSS 扫描）。
func (d Dependencies) refreshSubscribeShare(w http.ResponseWriter, r *http.Request) {
	shareID := readShareID(r)
	if shareID <= 0 {
		if d.Scheduler != nil {
			claims, ok := claimsFromContext(r.Context())
			if ok && !claims.SuperUser {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "订阅不存在"})
				return
			}
			if _, err := d.Scheduler.RunScheduler(r.Context(), "subscribe_refresh"); err != nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "刷新订阅失败：" + err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, Response{Success: true, Message: "已触发订阅刷新"})
			return
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "share_id 无效"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储未配置"})
		return
	}
	share, err := d.Store.GetSubscribeShare(r.Context(), shareID)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "分享不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": subscribeShareV2(share)})
}

// subscribeFileList 对应 V2 `GET /subscribe/files/{subscribe_id}`：
// 从 download_files 与 download_intents 里按订阅读真实文件清单。
func (d Dependencies) subscribeFileList(w http.ResponseWriter, r *http.Request) {
	subscribeID, err := strconv.ParseInt(chi.URLParam(r, "subscribe_id"), 10, 64)
	if err != nil || subscribeID <= 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	files, listErr := d.Store.ListSubscriptionDownloadFiles(r.Context(), subscribeID)
	if listErr != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取订阅文件失败：" + listErr.Error()})
		return
	}
	items := make([]map[string]any, 0, len(files))
	for _, file := range files {
		items = append(items, map[string]any{
			"path":         file.Path,
			"size":         file.SizeBytes,
			"selected":     file.Selected,
			"torrent_hash": file.TorrentHash,
			"state":        file.IntentState,
		})
	}
	writeJSON(w, http.StatusOK, items)
}
