package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxTrackedTMDBCacheEntries = 1000

// CacheDeleter 是可选的缓存按需失效接口（*cache.Redis 与 *MemoryCache 均已实现）。
type CacheDeleter interface {
	Delete(ctx context.Context, keys ...string) error
}

// MemoryCache 提供无 Redis 部署下的有界进程内 TTL JSON 缓存与按键删除能力。
type MemoryCache struct {
	mu         sync.RWMutex
	maxEntries int
	items      map[string]memoryCacheItem
}

type memoryCacheItem struct {
	payload   []byte
	expiresAt time.Time
	updatedAt time.Time
}

// NewMemoryCache 创建有界进程内 JSON 缓存。
func NewMemoryCache(maxEntries int) *MemoryCache {
	if maxEntries <= 0 {
		maxEntries = maxTrackedTMDBCacheEntries
	}
	return &MemoryCache{
		maxEntries: maxEntries,
		items:      make(map[string]memoryCacheItem),
	}
}

// GetJSON 读取未过期的缓存条目。
func (m *MemoryCache) GetJSON(_ context.Context, key string, target any) (bool, error) {
	if m == nil {
		return false, nil
	}
	now := time.Now()
	m.mu.RLock()
	item, ok := m.items[key]
	m.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if !now.Before(item.expiresAt) {
		m.mu.Lock()
		if cur, still := m.items[key]; still && !now.Before(cur.expiresAt) {
			delete(m.items, key)
		}
		m.mu.Unlock()
		return false, nil
	}
	if err := json.Unmarshal(item.payload, target); err != nil {
		return false, err
	}
	return true, nil
}

// SetJSON 写入带 TTL 的缓存条目，超限时淘汰最旧条目。
func (m *MemoryCache) SetJSON(_ context.Context, key string, value any, ttl time.Duration) error {
	if m == nil || ttl <= 0 {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = make(map[string]memoryCacheItem)
	}
	if _, exists := m.items[key]; !exists && len(m.items) >= m.maxEntries {
		m.evictLocked(now)
	}
	m.items[key] = memoryCacheItem{
		payload:   encoded,
		expiresAt: now.Add(ttl),
		updatedAt: now,
	}
	return nil
}

// Delete 删除指定缓存键。
func (m *MemoryCache) Delete(_ context.Context, keys ...string) error {
	if m == nil || len(keys) == 0 {
		return nil
	}
	m.mu.Lock()
	for _, k := range keys {
		delete(m.items, k)
	}
	m.mu.Unlock()
	return nil
}

func (m *MemoryCache) evictLocked(now time.Time) {
	for k, v := range m.items {
		if !now.Before(v.expiresAt) {
			delete(m.items, k)
		}
	}
	if len(m.items) < m.maxEntries {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for k, v := range m.items {
		if oldestKey == "" || v.updatedAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.updatedAt
		}
	}
	if oldestKey != "" {
		delete(m.items, oldestKey)
	}
}

// TMDBCacheEntry 对齐 V2 前端 `RecognitionCachePanel` 单行数据结构。
// 注意前端过滤直接调用 `key/title/year` 的 `.toLowerCase()`，因此字符串字段永不为 nil。
type TMDBCacheEntry struct {
	Key        string `json:"key"`
	Title      string `json:"title"`
	Year       string `json:"year"`
	MediaType  string `json:"media_type"`
	TMDBID     int    `json:"tmdb_id"`
	PosterPath string `json:"poster_path"`

	storageKeys []string
	updatedAt   time.Time
	expiresAt   time.Time
}

// TMDBCacheSnapshot 对齐 V2 `GET /api/v1/tmdb/cache` 响应 data 结构。
type TMDBCacheSnapshot struct {
	Count                  int              `json:"count"`
	Recognized             int              `json:"recognized"`
	Unrecognized           int              `json:"unrecognized"`
	SharedRecognized       int              `json:"shared_recognized"`
	SharedRecognizeEnabled bool             `json:"shared_recognize_enabled"`
	Data                   []TMDBCacheEntry `json:"data"`
}

type tmdbCacheTracker struct {
	mu      sync.Mutex
	entries map[string]TMDBCacheEntry
}

func (t *tmdbCacheTracker) record(entry TMDBCacheEntry, ttl time.Duration) {
	if entry.Key == "" || ttl <= 0 {
		return
	}
	now := time.Now()
	entry.updatedAt = now
	entry.expiresAt = now.Add(ttl)

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[string]TMDBCacheEntry)
	}
	if existing, ok := t.entries[entry.Key]; ok {
		entry.storageKeys = mergeStorageKeys(existing.storageKeys, entry.storageKeys)
	} else if len(t.entries) >= maxTrackedTMDBCacheEntries {
		t.evictLocked(now)
	}
	t.entries[entry.Key] = entry
}

func (t *tmdbCacheTracker) evictLocked(now time.Time) {
	for k, v := range t.entries {
		if !now.Before(v.expiresAt) {
			delete(t.entries, k)
		}
	}
	if len(t.entries) < maxTrackedTMDBCacheEntries {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for k, v := range t.entries {
		if oldestKey == "" || v.updatedAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.updatedAt
		}
	}
	if oldestKey != "" {
		delete(t.entries, oldestKey)
	}
}

func (t *tmdbCacheTracker) snapshot(now time.Time) TMDBCacheSnapshot {
	if now.IsZero() {
		now = time.Now()
	}
	t.mu.Lock()
	items := make([]TMDBCacheEntry, 0, len(t.entries))
	for k, v := range t.entries {
		if !now.Before(v.expiresAt) {
			delete(t.entries, k)
			continue
		}
		items = append(items, v)
	}
	t.mu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if items[i].updatedAt.Equal(items[j].updatedAt) {
			return items[i].Key < items[j].Key
		}
		return items[i].updatedAt.After(items[j].updatedAt)
	})

	recognized := 0
	unrecognized := 0
	for i := range items {
		if items[i].TMDBID > 0 {
			recognized++
		} else {
			unrecognized++
		}
	}
	return TMDBCacheSnapshot{
		Count:                  len(items),
		Recognized:             recognized,
		Unrecognized:           unrecognized,
		SharedRecognized:       0,
		SharedRecognizeEnabled: false,
		Data:                   items,
	}
}

func (t *tmdbCacheTracker) remove(key string) ([]string, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[key]
	if !ok {
		return nil, false
	}
	delete(t.entries, key)
	return entry.storageKeys, true
}

func (t *tmdbCacheTracker) clear() ([]string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := len(t.entries)
	var keys []string
	seen := make(map[string]struct{})
	for _, entry := range t.entries {
		for _, sk := range entry.storageKeys {
			if sk == "" {
				continue
			}
			if _, dup := seen[sk]; !dup {
				seen[sk] = struct{}{}
				keys = append(keys, sk)
			}
		}
	}
	t.entries = make(map[string]TMDBCacheEntry)
	return keys, count
}

func mergeStorageKeys(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, k := range append(append([]string(nil), a...), b...) {
		if k == "" {
			continue
		}
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

func parseTMDBNumericID(item Media) int {
	for _, raw := range []string{item.TMDBID, item.ID} {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if idx := strings.LastIndex(s, ":"); idx >= 0 {
			s = strings.TrimSpace(s[idx+1:])
		}
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func buildTMDBSearchCacheKey(query Query) string {
	var parts []string
	if query.Type != "" {
		if query.Type == "tv" {
			parts = append(parts, "[电视剧]")
		} else if query.Type == "movie" {
			parts = append(parts, "[电影]")
		}
	}
	parts = append(parts, strings.TrimSpace(query.Keyword))
	if query.Year > 0 {
		parts = append(parts, fmt.Sprintf("(%d)", query.Year))
	}
	return strings.Join(parts, " ")
}

func (c *Coordinator) recordTMDBSearchEntry(query Query, storageKey string, items []Media) {
	if c == nil {
		return
	}
	displayKey := buildTMDBSearchCacheKey(query)
	if displayKey == "" {
		return
	}
	var best *Media
	bestScore := -1
	for i := range items {
		it := items[i]
		it.Source = "themoviedb"
		if !typeMatches(query.Type, it.Type) {
			continue
		}
		sc := scoreMedia(query, it)
		if sc > bestScore {
			bestScore = sc
			best = &it
		}
	}

	entry := TMDBCacheEntry{
		Key:         displayKey,
		MediaType:   normalizeMediaType(query.Type),
		storageKeys: []string{storageKey},
	}
	if query.Year > 0 {
		entry.Year = strconv.Itoa(query.Year)
	}
	if best != nil {
		entry.Title = strings.TrimSpace(best.Title)
		if best.Year > 0 {
			entry.Year = strconv.Itoa(best.Year)
		}
		if mt := normalizeMediaType(best.Type); mt != "" {
			entry.MediaType = mt
		}
		entry.TMDBID = parseTMDBNumericID(*best)
		entry.PosterPath = strings.TrimSpace(best.PosterURL)
	}
	ttl := c.cacheTTL
	if best == nil || entry.TMDBID == 0 {
		ttl = c.emptyCacheTTL()
	}
	c.tmdbTracker.record(entry, ttl)
}

func (c *Coordinator) recordTMDBDetailEntry(id, storageKey string, item Media) {
	if c == nil {
		return
	}
	tmdbID := parseTMDBNumericID(item)
	mt := normalizeMediaType(item.Type)
	displayKey := "tmdb:" + strings.TrimSpace(id)
	yearStr := ""
	if item.Year > 0 {
		yearStr = strconv.Itoa(item.Year)
	}
	c.tmdbTracker.record(TMDBCacheEntry{
		Key:         displayKey,
		Title:       strings.TrimSpace(item.Title),
		Year:        yearStr,
		MediaType:   mt,
		TMDBID:      tmdbID,
		PosterPath:  strings.TrimSpace(item.PosterURL),
		storageKeys: []string{storageKey},
	}, c.cacheTTL)
}

// ListTMDBCache 返回当前所有未过期的 TMDB 识别与详情缓存快照。
func (c *Coordinator) ListTMDBCache() TMDBCacheSnapshot {
	if c == nil {
		return TMDBCacheSnapshot{Data: []TMDBCacheEntry{}}
	}
	return c.tmdbTracker.snapshot(time.Now())
}

// DeleteTMDBCache 删除单条 TMDB 识别缓存，并同步使底层 Redis/内存缓存失效。
func (c *Coordinator) DeleteTMDBCache(ctx context.Context, key string) (bool, error) {
	if c == nil {
		return false, nil
	}
	storageKeys, removed := c.tmdbTracker.remove(key)
	if deleter, ok := c.cache.(CacheDeleter); ok && len(storageKeys) > 0 {
		if err := deleter.Delete(ctx, storageKeys...); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// ClearTMDBCache 清空所有已追踪的 TMDB 识别与详情缓存，并同步清理底层缓存键。
func (c *Coordinator) ClearTMDBCache(ctx context.Context) (int, error) {
	if c == nil {
		return 0, nil
	}
	storageKeys, count := c.tmdbTracker.clear()
	if deleter, ok := c.cache.(CacheDeleter); ok && len(storageKeys) > 0 {
		if err := deleter.Delete(ctx, storageKeys...); err != nil {
			return count, err
		}
	}
	return count, nil
}
