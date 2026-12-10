package httpapi

import (
	"context"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

// torrentCacheStore 是种子缓存管理所需的持久化子集，便于测试替身注入。
type torrentCacheStore interface {
	ListTorrentCache(ctx context.Context, limit int) ([]database.TorrentCacheItem, error)
	ClearTorrentCache(ctx context.Context) (int64, error)
	FindTorrentCacheItem(ctx context.Context, domain, torrentHash string) (database.TorrentCacheItem, bool, error)
	DeleteTorrentCacheItem(ctx context.Context, domain, torrentHash string) (bool, error)
	UpdateTorrentCacheRecognition(ctx context.Context, id int64, recognizedTitle string, failCount int) error
}

func (d Dependencies) torrentCacheRepo() torrentCacheStore {
	if d.TorrentCache != nil {
		return d.TorrentCache
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

func (d Dependencies) torrentCachePerSiteLimit() int {
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["BIG_MEMORY_MODE"]; ok {
			switch v := raw.(type) {
			case bool:
				if v {
					return database.BigMemoryRSSCacheItemsPerSite
				}
				return database.DefaultRSSCacheItemsPerSite
			case string:
				trimmed := strings.TrimSpace(v)
				if strings.EqualFold(trimmed, "true") || trimmed == "1" {
					return database.BigMemoryRSSCacheItemsPerSite
				}
				if strings.EqualFold(trimmed, "false") || trimmed == "0" {
					return database.DefaultRSSCacheItemsPerSite
				}
			}
		}
	}
	return database.RSSCacheItemsPerSite()
}

// listTorrentCache 对应 V2 `GET /api/v1/torrent/cache`：按站点上限（常规 100、大内存 200）返回缓存种子列表。
func (d Dependencies) listTorrentCache(w http.ResponseWriter, r *http.Request) {
	repo := d.torrentCacheRepo()
	if repo == nil {
		torrentCacheList(w, r)
		return
	}
	items, err := repo.ListTorrentCache(r.Context(), d.torrentCachePerSiteLimit())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取种子缓存失败")
		return
	}
	posterByTitleYear, posterByTitle := d.cachedTMDBPosters(r.Context())
	domains := make(map[string]struct{})
	data := make([]map[string]any, 0, len(items))
	for _, item := range items {
		domains[item.Domain] = struct{}{}
		parsed := media.Parse(item.Title, media.Options{})
		mediaName := strings.TrimSpace(item.RecognizedMediaTitle)
		if mediaName == "" {
			mediaName = strings.TrimSpace(parsed.Name())
		}
		seasonEp := strings.TrimSpace(parsed.Season() + parsed.Episode())
		mediaType := parsed.Type
		if mediaType == "" || mediaType == media.TypeUnknown {
			if parsed.BeginSeason > 0 || parsed.BeginEpisode > 0 {
				mediaType = media.TypeTV
			} else if mediaName != "" {
				mediaType = media.TypeMovie
			}
		}
		pubdate := ""
		if !item.PublishedAt.IsZero() {
			pubdate = formatTorrentCacheTime(item.PublishedAt, d.Config.Location)
		}
		posterPath := lookupCachedTMDBPoster(posterByTitleYear, posterByTitle, mediaName, strings.TrimSpace(parsed.Year))
		data = append(data, map[string]any{
			"hash":           item.Hash,
			"domain":         item.Domain,
			"title":          item.Title,
			"description":    cleanTorrentCacheDescription(item.Description),
			"size":           item.SizeBytes,
			"pubdate":        pubdate,
			"site_name":      item.SiteName,
			"media_name":     mediaName,
			"media_year":     parsed.Year,
			"media_type":     string(mediaType),
			"season_episode": seasonEp,
			"resource_term":  strings.TrimSpace(parsed.Resolution),
			"enclosure":      item.Enclosure,
			"page_url":       item.PageURL,
			"poster_path":    posterPath,
			"backdrop_path":  "",
		})
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data: map[string]any{
			"count": len(data),
			"sites": len(domains),
			"data":  data,
		},
	})
}

// clearTorrentCache 对应 V2 `DELETE /api/v1/torrent/cache`：清空所有非处理中的缓存条目。
func (d Dependencies) clearTorrentCache(w http.ResponseWriter, r *http.Request) {
	repo := d.torrentCacheRepo()
	if repo == nil {
		successOnly(w, r)
		return
	}
	deleted, err := repo.ClearTorrentCache(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "清空种子缓存失败")
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "种子缓存已清空",
		Data:    map[string]any{"deleted": deleted},
	})
}

// deleteTorrentCacheItem 对应 V2 `DELETE /api/v1/torrent/cache/{domain}/{torrent_hash}`。
func (d Dependencies) deleteTorrentCacheItem(w http.ResponseWriter, r *http.Request) {
	repo := d.torrentCacheRepo()
	if repo == nil {
		successOnly(w, r)
		return
	}
	domain := strings.TrimSpace(chi.URLParam(r, "domain"))
	hash := strings.TrimSpace(chi.URLParam(r, "torrent_hash"))
	deleted, err := repo.DeleteTorrentCacheItem(r.Context(), domain, hash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "删除种子缓存失败")
		return
	}
	if !deleted {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未找到缓存条目"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "缓存条目已删除"})
}

// refreshTorrentCache 对应 V2 `POST /api/v1/torrent/cache/refresh`：触发一次 RSS 增量刷新。
func (d Dependencies) refreshTorrentCache(w http.ResponseWriter, r *http.Request) {
	if d.Scheduler != nil {
		if _, err := d.Scheduler.RunScheduler(r.Context(), "subscribe_refresh"); err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "刷新种子缓存失败"})
			return
		}
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "已触发种子缓存刷新"})
}

// reidentifyTorrentCacheItem 对应 V2 `POST /api/v1/torrent/cache/reidentify/{domain}/{torrent_hash}`：
// 重新识别指定缓存种子的媒体信息，并把识别结果写回 `site_rss_items`。
func (d Dependencies) reidentifyTorrentCacheItem(w http.ResponseWriter, r *http.Request) {
	repo := d.torrentCacheRepo()
	if repo == nil {
		torrentCacheReidentify(w, r)
		return
	}
	domain := strings.TrimSpace(chi.URLParam(r, "domain"))
	hash := strings.TrimSpace(chi.URLParam(r, "torrent_hash"))
	item, found, err := repo.FindTorrentCacheItem(r.Context(), domain, hash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询种子缓存失败")
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未找到缓存条目"})
		return
	}

	query := r.URL.Query()
	titleHint := strings.TrimSpace(query.Get("title"))
	yearHint := strings.TrimSpace(query.Get("year"))
	mediaSource := strings.ToLower(strings.TrimSpace(query.Get("media_source")))
	if mediaSource == "tmdb" {
		mediaSource = "themoviedb"
	}
	mediaID := strings.TrimSpace(query.Get("media_id"))
	if mediaID == "" {
		for _, pair := range []struct {
			param  string
			source string
		}{
			{"tmdbid", "themoviedb"},
			{"doubanid", "douban"},
			{"bangumiid", "bangumi"},
			{"anilistid", "anilist"},
		} {
			if val := strings.TrimSpace(query.Get(pair.param)); val != "" {
				mediaID = val
				if mediaSource == "" {
					mediaSource = pair.source
				}
				break
			}
		}
	}
	mediaID = strings.TrimPrefix(strings.TrimPrefix(mediaID, "movie:"), "tv:")

	parsed := media.Parse(item.Title, media.Options{})
	recognizedTitle := titleHint
	if recognizedTitle == "" {
		recognizedTitle = strings.TrimSpace(parsed.Name())
	}
	year := yearHint
	if year == "" {
		year = parsed.Year
	}
	resolvedType := string(parsed.Type)

	var matched metadata.Media
	var matchedFound bool
	if d.Metadata != nil {
		if mediaID != "" {
			source := mediaSource
			if source == "" {
				source = "themoviedb"
			}
			primaryType := parsed.Type
			if metadataMediaType(primaryType) == "" {
				if parsed.BeginSeason > 0 || parsed.BeginEpisode > 0 {
					primaryType = media.TypeTV
				} else {
					primaryType = media.TypeMovie
				}
			}
			primaryID := typedMetadataID(source, mediaID, primaryType)
			if detail, detailErr := d.Metadata.Detail(r.Context(), source, primaryID); detailErr == nil {
				matched = detail
				matchedFound = true
			} else if source == "themoviedb" || source == "douban" {
				for _, candidatePrefix := range []string{"movie:", "tv:"} {
					altID := candidatePrefix + mediaID
					if altID == primaryID {
						continue
					}
					if detail, altErr := d.Metadata.Detail(r.Context(), source, altID); altErr == nil {
						matched = detail
						matchedFound = true
						break
					}
				}
			}
		} else if recognizedTitle != "" {
			yearInt, _ := strconv.Atoi(strings.TrimSpace(year))
			if results, searchErr := d.Metadata.Search(r.Context(), metadata.Query{
				Keyword: recognizedTitle,
				Year:    yearInt,
				Source:  mediaSource,
			}); searchErr == nil && len(results.Matches) > 0 {
				matched = results.Matches[0].Media
				matchedFound = true
			}
		}
	}
	if matchedFound {
		if strings.TrimSpace(matched.Title) != "" {
			recognizedTitle = strings.TrimSpace(matched.Title)
		}
		if matched.Year > 0 {
			year = strconv.Itoa(matched.Year)
		}
		switch strings.ToLower(strings.TrimSpace(matched.Type)) {
		case "movie":
			resolvedType = string(media.TypeMovie)
		case "tv", "anime":
			resolvedType = string(media.TypeTV)
		}
	}

	failCount := 0
	if recognizedTitle == "" {
		failCount = 1
	}
	if err := repo.UpdateTorrentCacheRecognition(r.Context(), item.ID, recognizedTitle, failCount); err != nil {
		writeError(w, http.StatusInternalServerError, "更新种子识别结果失败")
		return
	}

	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "重新识别完成",
		Data: map[string]any{
			"hash":       item.Hash,
			"domain":     item.Domain,
			"media_name": recognizedTitle,
			"media_year": year,
			"media_type": resolvedType,
			"media_id":   strings.TrimPrefix(strings.TrimPrefix(matched.ID, "movie:"), "tv:"),
			"source":     matched.Source,
		},
	})
}

func formatTorrentCacheTime(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02 15:04:05")
}

var (
	torrentDescBreakTagRe  = regexp.MustCompile(`(?i)<\s*(?:br\s*/?|/p|/div|/li|/tr|/h[1-6])\s*>`)
	torrentDescBlockDropRe = regexp.MustCompile(`(?is)<\s*(?:script|style)\b[^>]*>.*?<\s*/\s*(?:script|style)\s*>`)
	torrentDescAnyTagRe    = regexp.MustCompile(`<[^>]+>`)
	torrentDescSpaceRe     = regexp.MustCompile(`[\t\x0b\f\r \x{3000}]+`)
)

func cleanTorrentCacheDescription(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "<") && !strings.Contains(trimmed, "&") {
		collapsed := strings.TrimSpace(torrentDescSpaceRe.ReplaceAllString(strings.ReplaceAll(trimmed, "\n", " "), " "))
		return truncateRunes(collapsed, 160)
	}
	s := torrentDescBlockDropRe.ReplaceAllString(trimmed, " ")
	s = torrentDescBreakTagRe.ReplaceAllString(s, "\n")
	s = torrentDescAnyTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)

	lines := make([]string, 0, 2)
	for _, rawLine := range strings.Split(s, "\n") {
		line := strings.TrimSpace(torrentDescSpaceRe.ReplaceAllString(rawLine, " "))
		if line == "" {
			continue
		}
		if strings.Trim(line, "-=_*~·•|/:") == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) >= 2 {
			break
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return truncateRunes(strings.Join(lines, " / "), 140)
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return strings.TrimSpace(string(runes[:maxRunes])) + "..."
}

func (d Dependencies) cachedTMDBPosters(ctx context.Context) (map[string]string, map[string]string) {
	if d.Metadata == nil {
		return nil, nil
	}
	snap := d.Metadata.ListTMDBCache()
	if len(snap.Data) == 0 {
		return nil, nil
	}
	domain := d.effectiveTMDBImageDomain(ctx)
	byTitleYear := make(map[string]string, len(snap.Data))
	byTitle := make(map[string]string, len(snap.Data))
	for _, entry := range snap.Data {
		title := strings.ToLower(strings.TrimSpace(entry.Title))
		poster := strings.TrimSpace(entry.PosterPath)
		if title == "" || poster == "" {
			continue
		}
		resolved := resolveTMDBArtworkURL(poster, domain)
		if resolved == "" {
			continue
		}
		if year := strings.TrimSpace(entry.Year); year != "" {
			key := title + "|" + year
			if _, exists := byTitleYear[key]; !exists {
				byTitleYear[key] = resolved
			}
		}
		if _, exists := byTitle[title]; !exists {
			byTitle[title] = resolved
		}
	}
	return byTitleYear, byTitle
}

func lookupCachedTMDBPoster(byTitleYear, byTitle map[string]string, mediaName, year string) string {
	keyTitle := strings.ToLower(strings.TrimSpace(mediaName))
	if keyTitle == "" {
		return ""
	}
	if year != "" && len(byTitleYear) > 0 {
		if poster, ok := byTitleYear[keyTitle+"|"+year]; ok {
			return poster
		}
	}
	if len(byTitle) > 0 {
		if poster, ok := byTitle[keyTitle]; ok {
			return poster
		}
	}
	return ""
}
