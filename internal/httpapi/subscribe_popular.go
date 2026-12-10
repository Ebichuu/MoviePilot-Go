package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultSubscribeStatisticURL = "https://movie-pilot.org/subscribe/statistic"
	popularSubscribeCacheTTL     = 30 * time.Minute
	popularSubscribeMaxCache     = 64
	popularSubscribeMaxBytes     = 4 << 20
)

type popularSubscribeCacheEntry struct {
	items     []popularSubscribeRecord
	fetchedAt time.Time
}

type popularSubscribeCache struct {
	mu      sync.Mutex
	entries map[string]popularSubscribeCacheEntry
}

var defaultPopularSubscribeCache = &popularSubscribeCache{
	entries: make(map[string]popularSubscribeCacheEntry),
}

func (c *popularSubscribeCache) get(key string, now time.Time) ([]popularSubscribeRecord, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.Sub(entry.fetchedAt) >= popularSubscribeCacheTTL {
		return nil, false
	}
	return append([]popularSubscribeRecord(nil), entry.items...), true
}

func (c *popularSubscribeCache) set(key string, items []popularSubscribeRecord, now time.Time) {
	if len(items) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= popularSubscribeMaxCache {
		for k, v := range c.entries {
			if now.Sub(v.fetchedAt) >= popularSubscribeCacheTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= popularSubscribeMaxCache {
			for k := range c.entries {
				delete(c.entries, k)
				break
			}
		}
	}
	c.entries[key] = popularSubscribeCacheEntry{
		items:     append([]popularSubscribeRecord(nil), items...),
		fetchedAt: now,
	}
}

type popularSubscribeRecord struct {
	Name        string   `json:"name"`
	Year        *string  `json:"year"`
	Type        string   `json:"type"`
	MediaSource *string  `json:"media_source"`
	MediaID     *string  `json:"media_id"`
	GenreIDs    *string  `json:"genre_ids"`
	Season      *int     `json:"season"`
	Poster      *string  `json:"poster"`
	Backdrop    *string  `json:"backdrop"`
	Vote        *float64 `json:"vote"`
	Description *string  `json:"description"`
	Count       int      `json:"count"`
	TMDBID      *int     `json:"tmdbid"`
	DoubanID    *string  `json:"doubanid"`
	BangumiID   *int     `json:"bangumiid"`
	AniListID   *int     `json:"anilistid"`
	IMDBID      *string  `json:"imdbid"`
	TVDBID      *int     `json:"tvdbid"`
}

// popularSubscribes 对应 V2 `GET /api/v1/subscribe/popular`（app/api/endpoints/subscribe.py），
// 从 MoviePilot 服务端拉取用户共享的电影/电视剧热门订阅统计并映射为 V2 `List[schemas.MediaInfo]`。
func (d Dependencies) popularSubscribes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	stype := strings.TrimSpace(q.Get("stype"))
	if stype == "" {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	page, count := mediaPage(r, 30)

	params := url.Values{}
	params.Set("stype", stype)
	params.Set("page", strconv.Itoa(page))
	params.Set("count", strconv.Itoa(count))
	for _, key := range []string{"genre_id", "min_rating", "max_rating", "sort_type"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			params.Set(key, v)
		}
	}
	minSub, _ := strconv.Atoi(strings.TrimSpace(q.Get("min_sub")))

	records, err := d.fetchPopularSubscribes(r.Context(), params)
	if err != nil {
		d.logRecommendError(r.Context(), "subscribe_popular", err)
		writeJSON(w, http.StatusOK, []any{})
		return
	}

	result := make([]map[string]any, 0, len(records))
	for _, sub := range records {
		if minSub > 0 && sub.Count < minSub {
			continue
		}
		result = append(result, popularRecordToMediaInfo(sub))
	}
	writeJSON(w, http.StatusOK, result)
}

func (d Dependencies) fetchPopularSubscribes(ctx context.Context, params url.Values) ([]popularSubscribeRecord, error) {
	base := d.effectiveMPServerBaseURL(ctx)
	if base == "" {
		return nil, fmt.Errorf("upstream disabled")
	}
	queryStr := params.Encode()
	cacheKey := base + "|" + queryStr
	now := time.Now()
	if cached, ok := defaultPopularSubscribeCache.get(cacheKey, now); ok {
		return cached, nil
	}

	endpoint := base + "/subscribe/statistic?" + queryStr
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")

	client := popularSubscribeHTTPClient(d.Config.ProxyHost)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("movie-pilot.org 返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, popularSubscribeMaxBytes))
	if err != nil {
		return nil, err
	}
	var records []popularSubscribeRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	defaultPopularSubscribeCache.set(cacheKey, records, now)
	return records, nil
}

func popularSubscribeHTTPClient(proxyHost string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if raw := strings.TrimSpace(proxyHost); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
	}
}

func popularRecordToMediaInfo(sub popularSubscribeRecord) map[string]any {
	info := v2MediaInfoDefaults()
	info["type"] = sub.Type

	title := sub.Name
	if sub.Season != nil && *sub.Season != 1 && sub.TMDBID != nil && *sub.TMDBID > 0 {
		title = fmt.Sprintf("%s 第%s季", title, seasonToChinese(*sub.Season))
	}
	info["title"] = title

	year := derefString(sub.Year)
	info["year"] = year
	if year != "" {
		info["title_year"] = fmt.Sprintf("%s (%s)", title, year)
	} else {
		info["title_year"] = title
	}

	if sub.TMDBID != nil && *sub.TMDBID > 0 {
		info["tmdb_id"] = *sub.TMDBID
	}
	if sub.DoubanID != nil && strings.TrimSpace(*sub.DoubanID) != "" {
		info["douban_id"] = *sub.DoubanID
	}
	if sub.BangumiID != nil && *sub.BangumiID > 0 {
		info["bangumi_id"] = *sub.BangumiID
	}
	if sub.AniListID != nil && *sub.AniListID > 0 {
		info["anilist_id"] = *sub.AniListID
	}
	if sub.TVDBID != nil && *sub.TVDBID > 0 {
		info["tvdb_id"] = *sub.TVDBID
	}
	if sub.IMDBID != nil && strings.TrimSpace(*sub.IMDBID) != "" {
		info["imdb_id"] = *sub.IMDBID
	}
	if sub.MediaSource != nil && strings.TrimSpace(*sub.MediaSource) != "" {
		info["source"] = *sub.MediaSource
		info["mediaid_prefix"] = *sub.MediaSource
	}
	if sub.MediaID != nil && strings.TrimSpace(*sub.MediaID) != "" {
		info["media_id"] = *sub.MediaID
	}
	if sub.Season != nil {
		info["season"] = *sub.Season
	}
	if sub.Description != nil {
		info["overview"] = *sub.Description
	}
	if sub.Vote != nil {
		info["vote_average"] = *sub.Vote
	}
	if sub.Poster != nil {
		info["poster_path"] = *sub.Poster
	}
	if sub.Backdrop != nil {
		info["backdrop_path"] = *sub.Backdrop
	}
	info["popularity"] = sub.Count
	if sub.GenreIDs != nil && strings.TrimSpace(*sub.GenreIDs) != "" {
		parts := strings.Split(*sub.GenreIDs, ",")
		ids := make([]int, 0, len(parts))
		for _, p := range parts {
			if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				ids = append(ids, n)
			}
		}
		info["genre_ids"] = ids
	}
	return info
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

// seasonToChinese 对齐 V2 `cn2an.an2cn(season, "low")`，将常见季数转为中文小写数字。
func seasonToChinese(n int) string {
	if n <= 0 || n >= 100 {
		return strconv.Itoa(n)
	}
	digits := [...]string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	if n < 10 {
		return digits[n]
	}
	tens, ones := n/10, n%10
	var b strings.Builder
	if tens > 1 {
		b.WriteString(digits[tens])
	}
	b.WriteString("十")
	if ones > 0 {
		b.WriteString(digits[ones])
	}
	return b.String()
}
