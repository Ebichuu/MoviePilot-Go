package httpapi

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

const (
	subArtworkPositiveTTL     = 6 * time.Hour
	subArtworkNegativeTTL     = 3 * time.Minute
	subArtworkMaxCacheEntries = 2048
	subArtworkLookupTimeout   = 4 * time.Second
	subArtworkMaxConcurrency  = 4
)

type resolvedSubscriptionArtwork struct {
	Poster      string
	Backdrop    string
	Vote        float64
	Description string
	TotalEp     int
	found       bool
	expiresAt   time.Time
}

type subscriptionArtworkMemo struct {
	mu      sync.RWMutex
	entries map[string]resolvedSubscriptionArtwork
}

var globalSubscriptionArtworkMemo = &subscriptionArtworkMemo{
	entries: make(map[string]resolvedSubscriptionArtwork),
}

func (m *subscriptionArtworkMemo) get(key string, now time.Time) (resolvedSubscriptionArtwork, bool) {
	m.mu.RLock()
	entry, ok := m.entries[key]
	m.mu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		return resolvedSubscriptionArtwork{}, false
	}
	return entry, true
}

func (m *subscriptionArtworkMemo) set(key string, entry resolvedSubscriptionArtwork, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) >= subArtworkMaxCacheEntries {
		for k, v := range m.entries {
			if !now.Before(v.expiresAt) {
				delete(m.entries, k)
			}
		}
		if len(m.entries) >= subArtworkMaxCacheEntries {
			for k := range m.entries {
				delete(m.entries, k)
				break
			}
		}
	}
	m.entries[key] = entry
}

// enrichNewSubscriptionConfig 在创建订阅（前端点击订阅 / Seerr 联动）时从元数据层补齐海报、背景图、评分与简介，
// 对齐原版 V2 `SubscribeChain.async_add` 的入库富化行为（前端 `useMediaSubscribe` 创建订阅时不会携带 poster/backdrop）。
// 返回元数据解析到的当季总集数（无数据时为 0），供创建接口校验 start_episode 是否超界。
func (d Dependencies) enrichNewSubscriptionConfig(
	ctx context.Context,
	mediaSource, mediaID, mediaType, name, year string,
	season *int,
	configValue map[string]any,
) int {
	if configValue == nil {
		return 0
	}
	populateSubscriptionIdentityAliases(mediaSource, mediaID, configValue)

	poster, _ := configValue["poster"].(string)
	backdrop, _ := configValue["backdrop"].(string)
	tmdbImgDomain := d.effectiveTMDBImageDomain(ctx)
	if poster != "" {
		configValue["poster"] = rewriteTMDBImageHost(poster, tmdbImgDomain)
	}
	if backdrop != "" {
		configValue["backdrop"] = rewriteTMDBImageHost(backdrop, tmdbImgDomain)
	}
	needLookup := strings.TrimSpace(poster) == "" || strings.TrimSpace(backdrop) == ""
	if !needLookup && isTVSubscriptionType(mediaType) {
		if curTotal, _ := configIntVal(configValue["total_episode"]); curTotal <= 0 {
			needLookup = true
		} else if startEp, _ := configIntVal(configValue["start_episode"]); startEp > 0 {
			needLookup = true
		}
	}
	resolvedTotalEp := 0
	if needLookup {
		if art, ok := d.resolveSubscriptionArtwork(ctx, mediaSource, mediaID, mediaType, name, year, season); ok {
			if strings.TrimSpace(poster) == "" && art.Poster != "" {
				configValue["poster"] = rewriteTMDBImageHost(strings.ReplaceAll(art.Poster, "/original/", "/w500/"), tmdbImgDomain)
			}
			if strings.TrimSpace(backdrop) == "" && art.Backdrop != "" {
				configValue["backdrop"] = rewriteTMDBImageHost(strings.ReplaceAll(art.Backdrop, "/original/", "/w500/"), tmdbImgDomain)
			}
			if existingVote, hasVote := configValue["vote"]; !hasVote || existingVote == nil || existingVote == float64(0) || existingVote == 0 {
				if art.Vote > 0 {
					configValue["vote"] = art.Vote
				}
			}
			if existingDesc, _ := configValue["description"].(string); strings.TrimSpace(existingDesc) == "" && art.Description != "" {
				configValue["description"] = art.Description
			}
			if isTVSubscriptionType(mediaType) && art.TotalEp > 0 {
				resolvedTotalEp = art.TotalEp
				if curTotal, _ := configIntVal(configValue["total_episode"]); curTotal <= 0 {
					configValue["total_episode"] = art.TotalEp
				}
			}
		}
	}
	// 对齐 V2 `SubscribeChain.async_add`：新建电视剧订阅尚未有下载事实时，缺省 lack_episode 等于 total_episode，
	// 避免刚创建的订阅被前端误显示为 100% 已完成。
	if isTVSubscriptionType(mediaType) {
		if totalEp, _ := configIntVal(configValue["total_episode"]); totalEp > 0 {
			if curLack, hasLack := configIntVal(configValue["lack_episode"]); !hasLack || curLack <= 0 {
				configValue["lack_episode"] = totalEp
			}
		}
	}
	return resolvedTotalEp
}

// projectSingleSubscriptionV2 投影单条订阅并按需回填缺失的 poster / backdrop。
func (d Dependencies) projectSingleSubscriptionV2(ctx context.Context, item database.Subscription) map[string]any {
	views := d.projectSubscriptionsV2(ctx, []database.Subscription{item}, false)
	if len(views) == 0 {
		return item.V2()
	}
	return views[0]
}

// projectSubscriptionsV2 投影订阅列表（活动订阅或完成历史），对历史遗留缺少 poster/backdrop 的记录并发回填并异步持久化到数据库。
func (d Dependencies) projectSubscriptionsV2(
	ctx context.Context,
	items []database.Subscription,
	history bool,
) []map[string]any {
	result := make([]map[string]any, len(items))
	tmdbImgDomain := d.effectiveTMDBImageDomain(ctx)

	type missingTarget struct {
		idx  int
		item database.Subscription
	}
	var missing []missingTarget

	for i, item := range items {
		var view map[string]any
		if history {
			view = item.V2History()
		} else {
			view = item.V2()
		}
		populateSubscriptionIdentityAliases(item.MediaSource, item.MediaID, view)

		poster := artworkStringField(view, "poster")
		backdrop := artworkStringField(view, "backdrop")
		if poster != "" {
			view["poster"] = rewriteTMDBImageHost(poster, tmdbImgDomain)
		}
		if backdrop != "" {
			view["backdrop"] = rewriteTMDBImageHost(backdrop, tmdbImgDomain)
		}
		normalizeSubscriptionViewV2(view, item, history)
		result[i] = view

		if d.Metadata != nil && (strings.TrimSpace(poster) == "" || (strings.TrimSpace(backdrop) == "" && strings.EqualFold(item.MediaSource, "themoviedb"))) {
			missing = append(missing, missingTarget{idx: i, item: item})
		}
	}

	if len(missing) == 0 || d.Metadata == nil {
		return result
	}

	sem := make(chan struct{}, subArtworkMaxConcurrency)
	var wg sync.WaitGroup
	for _, target := range missing {
		wg.Add(1)
		go func(t missingTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			art, ok := d.resolveSubscriptionArtwork(
				ctx,
				t.item.MediaSource,
				t.item.MediaID,
				t.item.MediaType,
				t.item.Name,
				t.item.Year,
				t.item.Season,
			)
			if !ok {
				return
			}

			view := result[t.idx]
			patch := make(map[string]any, 4)

			if artworkStringField(view, "poster") == "" && art.Poster != "" {
				p := rewriteTMDBImageHost(strings.ReplaceAll(art.Poster, "/original/", "/w500/"), tmdbImgDomain)
				view["poster"] = p
				patch["poster"] = p
			}
			if artworkStringField(view, "backdrop") == "" && art.Backdrop != "" {
				b := rewriteTMDBImageHost(strings.ReplaceAll(art.Backdrop, "/original/", "/w500/"), tmdbImgDomain)
				view["backdrop"] = b
				patch["backdrop"] = b
			}
			if existingVote, hasVote := view["vote"]; (!hasVote || existingVote == nil || existingVote == float64(0) || existingVote == 0) && art.Vote > 0 {
				view["vote"] = art.Vote
				patch["vote"] = art.Vote
			}
			if artworkStringField(view, "description") == "" && art.Description != "" {
				view["description"] = art.Description
				patch["description"] = art.Description
			}

			if len(patch) > 0 && d.Store != nil && t.item.ID > 0 {
				writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				_ = d.Store.BackfillSubscriptionMetadataConfig(writeCtx, t.item.ID, patch)
				cancel()
			}
		}(target)
	}
	wg.Wait()
	return result
}

func (d Dependencies) resolveSubscriptionArtwork(
	ctx context.Context,
	mediaSource, mediaID, mediaType, name, year string,
	season *int,
) (resolvedSubscriptionArtwork, bool) {
	if d.Metadata == nil {
		return resolvedSubscriptionArtwork{}, false
	}

	normSource := strings.ToLower(strings.TrimSpace(mediaSource))
	if normSource == "tmdb" {
		normSource = "themoviedb"
	}
	normID := strings.TrimSpace(mediaID)
	normName := strings.TrimSpace(name)
	normYear := strings.TrimSpace(year)
	seasonNum := 0
	if season != nil && *season > 0 {
		seasonNum = *season
	}

	cacheKey := fmt.Sprintf("%s|%s|%s|%s|%s|%d", normSource, normID, strings.TrimSpace(mediaType), normName, normYear, seasonNum)
	now := time.Now()
	if cached, hit := globalSubscriptionArtworkMemo.get(cacheKey, now); hit {
		return cached, cached.found
	}

	lookupCtx, cancel := context.WithTimeout(ctx, subArtworkLookupTimeout)
	defer cancel()

	qType := "movie"
	if isTVSubscriptionType(mediaType) {
		qType = "tv"
	}
	yearInt, _ := strconv.Atoi(normYear)

	var out resolvedSubscriptionArtwork
	applyMedia := func(m metadata.Media) {
		if out.Poster == "" && strings.TrimSpace(m.PosterURL) != "" {
			out.Poster = strings.TrimSpace(m.PosterURL)
		}
		if out.Backdrop == "" && strings.TrimSpace(m.BackdropURL) != "" {
			out.Backdrop = strings.TrimSpace(m.BackdropURL)
		}
		if out.Vote == 0 && m.VoteAverage > 0 {
			out.Vote = m.VoteAverage
		}
		if out.Description == "" && strings.TrimSpace(m.Overview) != "" {
			out.Description = strings.TrimSpace(m.Overview)
		}
		if qType == "tv" && out.TotalEp == 0 {
			targetSeason := seasonNum
			if targetSeason <= 0 {
				targetSeason = 1
			}
			for _, si := range m.SeasonInfo {
				if si.SeasonNumber == targetSeason && si.EpisodeCount > 0 {
					out.TotalEp = si.EpisodeCount
					break
				}
			}
			if out.TotalEp == 0 && m.NumberOfSeasons <= 1 && m.NumberOfEpisodes > 0 {
				out.TotalEp = m.NumberOfEpisodes
			}
		}
	}

	// 1. 按精确 media_source + media_id 拉取详情
	if normSource != "" && normID != "" {
		detailID := normID
		if normSource == "themoviedb" && !strings.Contains(detailID, ":") {
			detailID = qType + ":" + detailID
		}
		if item, err := d.Metadata.Detail(lookupCtx, normSource, detailID); err == nil {
			applyMedia(item)
		}
	}

	// 2. 若仍缺海报，或非 TMDB 源缺少横版背景图（如豆瓣/Bangumi 只有竖版封面），按标题+年份补充查询
	if (out.Poster == "" || out.Backdrop == "") && normName != "" {
		preferSource := ""
		if out.Poster != "" && out.Backdrop == "" && normSource != "themoviedb" {
			preferSource = "themoviedb"
		}
		if res, err := d.Metadata.Search(lookupCtx, metadata.Query{
			Keyword: normName,
			Year:    yearInt,
			Type:    qType,
			Source:  preferSource,
		}); err == nil {
			for _, match := range res.Matches {
				m := match.Media
				if yearInt > 0 && m.Year > 0 && m.Year != yearInt {
					continue
				}
				applyMedia(m)
				if out.Poster != "" && out.Backdrop != "" {
					break
				}
			}
			// 年份可能存在 ±1 年上映差（如电影节首映 vs 院线定档），仍无海报时放宽年份匹配首条结果
			if out.Poster == "" && len(res.Matches) > 0 {
				applyMedia(res.Matches[0].Media)
			}
		}
	}

	// 3. 若拿到海报、背景图或当季总集数均视为有效命中
	if out.Poster != "" || out.Backdrop != "" || out.TotalEp > 0 {
		out.found = true
		out.expiresAt = now.Add(subArtworkPositiveTTL)
	} else {
		out.found = false
		out.expiresAt = now.Add(subArtworkNegativeTTL)
	}
	globalSubscriptionArtworkMemo.set(cacheKey, out, now)
	return out, out.found
}

func populateSubscriptionIdentityAliases(mediaSource, mediaID string, target map[string]any) {
	src := strings.ToLower(strings.TrimSpace(mediaSource))
	id := strings.TrimSpace(mediaID)
	if src == "" || id == "" || target == nil {
		return
	}
	if src == "tmdb" {
		src = "themoviedb"
	}
	switch src {
	case "themoviedb":
		if _, exists := target["tmdbid"]; !exists || target["tmdbid"] == nil || target["tmdbid"] == 0 {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				target["tmdbid"] = n
			}
		}
	case "douban":
		if artworkStringField(target, "doubanid") == "" {
			target["doubanid"] = id
		}
	case "bangumi":
		if _, exists := target["bangumiid"]; !exists || target["bangumiid"] == nil || target["bangumiid"] == 0 {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				target["bangumiid"] = n
			}
		}
	case "anilist":
		if _, exists := target["anilistid"]; !exists || target["anilistid"] == nil || target["anilistid"] == 0 {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				target["anilistid"] = n
			}
		}
	}
}

// normalizeSubscriptionViewV2 ensures every V2 `schemas.Subscribe` field is present
// with matching null/zero/collection defaults for both active subscriptions and history.
func normalizeSubscriptionViewV2(view map[string]any, item database.Subscription, history bool) {
	if view == nil {
		return
	}
	// Optional string fields: ensure key exists and serialize empty "" as JSON null (matching V2 Optional[str] = None).
	for _, key := range []string{
		"keyword", "doubanid", "mediaid", "poster", "backdrop", "description",
		"filter", "include", "exclude", "quality", "resolution", "effect",
		"downloader", "save_path", "custom_words", "media_category", "episode_group",
	} {
		val, exists := view[key]
		if !exists || val == nil {
			view[key] = nil
			continue
		}
		if s, ok := val.(string); ok && s == "" {
			view[key] = nil
		}
	}
	// Optional nullable non-string fields: ensure key exists with nil default.
	for _, key := range []string{
		"tmdbid", "bangumiid", "anilistid", "season", "completed_episode",
		"current_priority", "episode_priority",
	} {
		if _, exists := view[key]; !exists {
			view[key] = nil
		}
	}
	// Integer defaults matching V2 models.Subscribe / models.SubscribeHistory column defaults.
	for _, key := range []string{"best_version", "best_version_full", "search_imdbid", "total_episode", "start_episode"} {
		if v, exists := view[key]; !exists || v == nil {
			view[key] = 0
		}
	}
	// vote: active Subscribe defaults to 0.0; SubscribeHistory leaves unset vote as null.
	if v, exists := view["vote"]; !exists || v == nil {
		if history {
			view["vote"] = nil
		} else {
			view["vote"] = 0.0
		}
	}
	// Collection defaults: preserve explicit null (e.g. POST without sites/filter_groups matching V2 SubscribeChain.async_add).
	if _, exists := view["sites"]; !exists {
		view["sites"] = []int{}
	}
	if _, exists := view["filter_groups"]; !exists {
		view["filter_groups"] = []string{}
	}
	// History vs active-specific V2 ORM semantics.
	if history {
		view["state"] = nil
		view["last_update"] = nil
		view["note"] = nil
		if _, exists := view["lack_episode"]; !exists || view["lack_episode"] == nil {
			view["lack_episode"] = 0
		}
	} else {
		if _, hasNote := item.Config["note"]; !hasNote {
			view["note"] = nil
		}
		if item.MediaType == "电影" {
			if _, hasLack := item.Config["lack_episode"]; !hasLack {
				view["lack_episode"] = nil
			}
		}
	}
}

func (d Dependencies) effectiveTMDBImageDomain(ctx context.Context) string {
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["TMDB_IMAGE_DOMAIN"]; ok && raw != nil {
			if s := strings.TrimSpace(fmt.Sprint(raw)); s != "" {
				return s
			}
		}
	}
	if store := d.userConfigStore(); store != nil {
		var saved string
		if found, err := store.GetSetting(ctx, "TMDB_IMAGE_DOMAIN", &saved); err == nil && found && strings.TrimSpace(saved) != "" {
			return strings.TrimSpace(saved)
		}
	}
	if s := strings.TrimSpace(d.Config.TMDBImageDomain); s != "" {
		return s
	}
	return "image.tmdb.org"
}

func rewriteTMDBImageHost(rawURL, imageDomain string) string {
	trimmed := strings.TrimSpace(rawURL)
	domain := strings.TrimSpace(imageDomain)
	if trimmed == "" || domain == "" || strings.EqualFold(domain, "image.tmdb.org") {
		return trimmed
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		return "https://" + strings.TrimRight(domain, "/") + "/t/p/w500" + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "image.tmdb.org") {
		return trimmed
	}
	if strings.Contains(domain, "://") {
		if dp, dErr := url.Parse(domain); dErr == nil && dp.Host != "" {
			parsed.Scheme = dp.Scheme
			parsed.Host = dp.Host
			return parsed.String()
		}
	}
	parsed.Host = strings.TrimRight(domain, "/")
	return parsed.String()
}

func artworkStringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func configIntVal(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}
