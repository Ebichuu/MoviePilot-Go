package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

type libraryWorkItem struct {
	MediaKey            string   `json:"media_key"`
	TMDBID              int      `json:"tmdbid,omitempty"`
	Title               string   `json:"title"`
	Year                string   `json:"year,omitempty"`
	Type                string   `json:"type"`
	Category            string   `json:"category,omitempty"`
	Poster              string   `json:"poster,omitempty"`
	Backdrop            string   `json:"backdrop,omitempty"`
	SeasonsSummary      string   `json:"seasons_summary,omitempty"`
	TotalEpisodes       int      `json:"total_episodes"`
	OwnedEpisodes       int      `json:"owned_episodes"`
	MissingEpisodes     int      `json:"missing_episodes"`
	DownloadingEpisodes int      `json:"downloading_episodes"`
	Resolutions         []string `json:"resolutions"`
	SizeBytes           int64    `json:"size_bytes"`
	LastAddedAt         string   `json:"last_added_at,omitempty"`
	SubscribeState      string   `json:"subscribe_state,omitempty"`
	Path                string   `json:"path,omitempty"`
	Server              string   `json:"server,omitempty"`
}

type libraryFileRecord struct {
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	Path       string `json:"path"`
	Filename   string `json:"filename"`
	SizeBytes  int64  `json:"size_bytes"`
	Resolution string `json:"resolution,omitempty"`
	Source     string `json:"source,omitempty"`
	Codec      string `json:"codec,omitempty"`
	AddedAt    string `json:"added_at,omitempty"`
	Status     string `json:"status"`
}

// listLibraryItems 对应 `GET /api/v1/library/items`：分页浏览媒体库作品，支持类型/关键词/清晰度/仅看缺集筛选与排序。
func (d Dependencies) listLibraryItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	typeFilter := strings.TrimSpace(q.Get("type"))
	keyword := strings.ToLower(strings.TrimSpace(q.Get("q")))
	resFilter := strings.ToLower(strings.TrimSpace(q.Get("resolution")))
	missingOnly := strings.EqualFold(strings.TrimSpace(q.Get("missing_only")), "true") || strings.TrimSpace(q.Get("missing_only")) == "1"
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	page := parseHistoryInt(q.Get("page"), 1, 1, 1000)
	count := parseHistoryInt(q.Get("count"), 30, 1, 200)

	works := d.collectLibraryWorks(r)

	summary := map[string]any{
		"tv_count":           0,
		"tv_episodes":        0,
		"movie_count":        0,
		"movie_size_bytes":   int64(0),
		"anime_count":        0,
		"anime_episodes":     0,
		"missing_show_count": 0,
	}

	filtered := make([]libraryWorkItem, 0, len(works))
	for _, wItem := range works {
		if wItem.Type == "电影" {
			summary["movie_count"] = summary["movie_count"].(int) + 1
			summary["movie_size_bytes"] = summary["movie_size_bytes"].(int64) + wItem.SizeBytes
		} else if strings.Contains(wItem.Category, "动") {
			summary["anime_count"] = summary["anime_count"].(int) + 1
			summary["anime_episodes"] = summary["anime_episodes"].(int) + wItem.OwnedEpisodes
		} else {
			summary["tv_count"] = summary["tv_count"].(int) + 1
			summary["tv_episodes"] = summary["tv_episodes"].(int) + wItem.OwnedEpisodes
		}
		if wItem.MissingEpisodes > 0 {
			summary["missing_show_count"] = summary["missing_show_count"].(int) + 1
		}

		if typeFilter != "" && typeFilter != "全部" {
			if typeFilter == "动画" {
				if !strings.Contains(wItem.Category, "动") {
					continue
				}
			} else if wItem.Type != typeFilter {
				continue
			}
		}
		if keyword != "" && !strings.Contains(strings.ToLower(wItem.Title+" "+wItem.Year), keyword) {
			continue
		}
		if resFilter != "" {
			matchedRes := false
			for _, rs := range wItem.Resolutions {
				if strings.EqualFold(rs, resFilter) {
					matchedRes = true
					break
				}
			}
			if !matchedRes {
				continue
			}
		}
		if missingOnly && wItem.MissingEpisodes <= 0 {
			continue
		}
		filtered = append(filtered, wItem)
	}

	switch sortBy {
	case "title":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Title < filtered[j].Title })
	case "size":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].SizeBytes > filtered[j].SizeBytes })
	case "missing":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].MissingEpisodes > filtered[j].MissingEpisodes })
	default:
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].LastAddedAt > filtered[j].LastAddedAt })
	}

	total := len(filtered)
	start := (page - 1) * count
	if start > total {
		start = total
	}
	end := start + count
	if end > total {
		end = total
	}
	_ = ctx
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": summary,
		"total":   total,
		"page":    page,
		"count":   count,
		"items":   filtered[start:end],
	})
}

// getLibraryItemDetail 对应 `GET /api/v1/library/items/{media_key}`：返回单片分季明细与每集文件路径/规格。
func (d Dependencies) getLibraryItemDetail(w http.ResponseWriter, r *http.Request) {
	rawKey := strings.TrimSpace(chi.URLParam(r, "media_key"))
	if unescaped, err := url.PathUnescape(rawKey); err == nil {
		rawKey = strings.TrimSpace(unescaped)
	}
	mediaKey := rawKey
	if mediaKey == "" {
		writeError(w, http.StatusBadRequest, "缺少作品标识")
		return
	}
	works := d.collectLibraryWorks(r)
	var target *libraryWorkItem
	for i := range works {
		if works[i].MediaKey == mediaKey || (works[i].TMDBID > 0 && fmt.Sprintf("tmdb:%d", works[i].TMDBID) == mediaKey) {
			target = &works[i]
			break
		}
	}

	seasonOwned := map[int][]int{}
	if d.Store != nil {
		if msItems, err := d.Store.ListMediaServerItems(r.Context()); err == nil {
			for _, it := range msItems {
				key := strings.TrimSpace(it.Title) + ":" + strings.TrimSpace(it.Year)
				if it.TMDBID > 0 {
					key = fmt.Sprintf("tmdb:%d", it.TMDBID)
				}
				if key != mediaKey && (target == nil || !strings.EqualFold(it.Title, target.Title)) {
					continue
				}
				for sNum, eps := range it.SeasonInfo {
					seen := map[int]bool{}
					for _, e := range seasonOwned[sNum] {
						seen[e] = true
					}
					for _, e := range eps {
						if !seen[e] {
							seasonOwned[sNum] = append(seasonOwned[sNum], e)
							seen[e] = true
						}
					}
					sort.Ints(seasonOwned[sNum])
				}
			}
		}
	}

	files := make([]libraryFileRecord, 0)
	if repo := d.transferHistoryRepo(); repo != nil {
		if entries, err := repo.ListTransferHistoryFiltered(r.Context(), database.TransferHistoryFilter{Limit: 500}); err == nil {
			for idx, entry := range entries {
				item := newTransferHistoryItemInLocation(entry, transferHistoryStableID(entry, idx+1), d.Config.Location)
				if !item.Status {
					continue
				}
				entryKey := buildMediaKeyFromTransfer(item)
				if entryKey != mediaKey && (target == nil || !strings.EqualFold(item.Title, target.Title)) {
					continue
				}
				destPath := ""
				if item.Dest != nil {
					destPath = *item.Dest
				}
				base := filepath.Base(strings.ReplaceAll(destPath, "\\", "/"))
				parsed := media.Parse(base, media.Options{})
				var sz int64
				if item.DestFileItem != nil {
					sz = item.DestFileItem.Size
				} else if item.SrcFileItem != nil {
					sz = item.SrcFileItem.Size
				}
				files = append(files, libraryFileRecord{
					Season:     parsed.BeginSeason,
					Episode:    parsed.BeginEpisode,
					Path:       destPath,
					Filename:   base,
					SizeBytes:  sz,
					Resolution: parsed.Resolution,
					Source:     parsed.ResourceType,
					Codec:      parsed.VideoEncode,
					AddedAt:    item.Date,
					Status:     "have",
				})
			}
		}
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].Season != files[j].Season {
			return files[i].Season < files[j].Season
		}
		return files[i].Episode < files[j].Episode
	})

	if target == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"media_key":    mediaKey,
			"files":        files,
			"season_owned": seasonOwned,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":         target,
		"files":        files,
		"season_owned": seasonOwned,
	})
}

func (d Dependencies) collectLibraryWorks(r *http.Request) []libraryWorkItem {
	ctx := r.Context()
	byKey := map[string]*libraryWorkItem{}
	resSets := map[string]map[string]struct{}{}
	ensureRes := func(key, res string) {
		res = strings.TrimSpace(res)
		if res == "" {
			return
		}
		if _, ok := resSets[key]; !ok {
			resSets[key] = map[string]struct{}{}
		}
		resSets[key][res] = struct{}{}
	}

	// 1. 媒体服务器同步的条目
	if d.Store != nil {
		if msItems, err := d.Store.ListMediaServerItems(ctx); err == nil {
			for _, it := range msItems {
				key := strings.TrimSpace(it.Title) + ":" + strings.TrimSpace(it.Year)
				if it.TMDBID > 0 {
					key = fmt.Sprintf("tmdb:%d", it.TMDBID)
				}
				wItem, ok := byKey[key]
				if !ok {
					mType := "电视剧"
					if strings.EqualFold(it.ItemType, "movie") || it.ItemType == "电影" {
						mType = "电影"
					}
					wItem = &libraryWorkItem{
						MediaKey:    key,
						TMDBID:      int(it.TMDBID),
						Title:       it.Title,
						Year:        it.Year,
						Type:        mType,
						Category:    it.Library,
						Path:        it.Path,
						Server:      it.Server,
						LastAddedAt: it.LstModDate,
					}
					byKey[key] = wItem
				}
				epCount := 0
				for _, eps := range it.SeasonInfo {
					epCount += len(eps)
				}
				if epCount > wItem.OwnedEpisodes {
					wItem.OwnedEpisodes = epCount
				}
				if len(it.SeasonInfo) > 0 && wItem.SeasonsSummary == "" {
					wItem.SeasonsSummary = fmt.Sprintf("共 %d 季", len(it.SeasonInfo))
				}
			}
		}
	}

	// 2. 整理历史中的成功入库条目（补充海报、体积、清晰度、最新入库时间）
	if repo := d.transferHistoryRepo(); repo != nil {
		if entries, err := repo.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 500}); err == nil {
			for idx, entry := range entries {
				item := newTransferHistoryItemInLocation(entry, transferHistoryStableID(entry, idx+1), d.Config.Location)
				if !item.Status {
					continue
				}
				key := buildMediaKeyFromTransfer(item)
				wItem, ok := byKey[key]
				if !ok {
					tmdb := 0
					if item.TMDBID != nil {
						tmdb = *item.TMDBID
					}
					dest := ""
					if item.Dest != nil {
						dest = *item.Dest
					}
					wItem = &libraryWorkItem{
						MediaKey:    key,
						TMDBID:      tmdb,
						Title:       item.Title,
						Year:        item.Year,
						Type:        defaultNonEmpty(item.Type, "电视剧"),
						Category:    item.Category,
						Poster:      item.Image,
						Path:        dest,
						LastAddedAt: item.Date,
					}
					byKey[key] = wItem
				}
				if wItem.Poster == "" && item.Image != "" {
					wItem.Poster = item.Image
				}
				if item.Date > wItem.LastAddedAt {
					wItem.LastAddedAt = item.Date
				}
				if item.DestFileItem != nil {
					wItem.SizeBytes += item.DestFileItem.Size
				} else if item.SrcFileItem != nil {
					wItem.SizeBytes += item.SrcFileItem.Size
				}
				wItem.OwnedEpisodes++
				if item.Dest != nil {
					parsed := media.Parse(filepath.Base(*item.Dest), media.Options{})
					ensureRes(key, parsed.Resolution)
				}
			}
		}
	}

	// 3. 关联订阅信息（补齐缺集数、订阅状态与海报）
	claims, _ := claimsFromContext(ctx)
	if d.Store != nil {
		if subs, err := d.Store.ListSubscriptions(ctx, claims.Username, claims.SuperUser); err == nil {
			for _, s := range subs {
				tmdbID, _ := anyToInt(s.Config["tmdbid"])
				key := strings.TrimSpace(s.Name) + ":" + strings.TrimSpace(s.Year)
				if tmdbID > 0 {
					key = fmt.Sprintf("tmdb:%d", tmdbID)
				}
				if wItem, ok := byKey[key]; ok {
					wItem.SubscribeState = s.V2State
					lack, _ := anyToInt(s.Config["lack_episode"])
					total, _ := anyToInt(s.Config["total_episode"])
					if lack > wItem.MissingEpisodes {
						wItem.MissingEpisodes = lack
					}
					if total > wItem.TotalEpisodes {
						wItem.TotalEpisodes = total
					}
					if wItem.Poster == "" {
						if p, _ := s.Config["poster"].(string); p != "" {
							wItem.Poster = p
						}
					}
				}
			}
		}
	}

	out := make([]libraryWorkItem, 0, len(byKey))
	for key, item := range byKey {
		resList := make([]string, 0, len(resSets[key]))
		for rs := range resSets[key] {
			resList = append(resList, rs)
		}
		sort.Strings(resList)
		item.Resolutions = resList
		out = append(out, *item)
	}
	return out
}

func buildMediaKeyFromTransfer(item transferHistoryItem) string {
	if item.TMDBID != nil && *item.TMDBID > 0 {
		return fmt.Sprintf("tmdb:%d", *item.TMDBID)
	}
	return strings.TrimSpace(item.Title) + ":" + strings.TrimSpace(item.Year)
}

func defaultNonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}

// mediaServerExistsBatch 对应 `POST /api/v1/mediaserver/exists_batch`：批量查询作品在库与订阅状态（消除发现页 N+1）。
func (d Dependencies) mediaServerExistsBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []struct {
			Key    string `json:"key"`
			TMDBID int    `json:"tmdbid"`
			Title  string `json:"title"`
			Year   string `json:"year"`
			Type   string `json:"type"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数格式无效")
		return
	}
	works := d.collectLibraryWorks(r)
	byTMDB := map[int]libraryWorkItem{}
	byTitle := map[string]libraryWorkItem{}
	for _, it := range works {
		if it.TMDBID > 0 {
			byTMDB[it.TMDBID] = it
		}
		byTitle[strings.ToLower(strings.TrimSpace(it.Title))] = it
	}

	results := make(map[string]map[string]any, len(req.Items))
	for _, q := range req.Items {
		k := q.Key
		if k == "" && q.TMDBID > 0 {
			k = fmt.Sprintf("tmdb:%d", q.TMDBID)
		}
		if k == "" {
			k = q.Title
		}
		var matched *libraryWorkItem
		if q.TMDBID > 0 {
			if wItem, ok := byTMDB[q.TMDBID]; ok {
				matched = &wItem
			}
		}
		if matched == nil && q.Title != "" {
			if wItem, ok := byTitle[strings.ToLower(strings.TrimSpace(q.Title))]; ok {
				matched = &wItem
			}
		}
		if matched != nil {
			results[k] = map[string]any{
				"exists":          true,
				"owned_episodes":  matched.OwnedEpisodes,
				"total_episodes":  matched.TotalEpisodes,
				"subscribe_state": matched.SubscribeState,
			}
		} else {
			results[k] = map[string]any{
				"exists":         false,
				"owned_episodes": 0,
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// mediaRematch 对应 `POST /api/v1/media/rematch`：整部作品重新识别/撤销改认入口。
func (d Dependencies) mediaRematch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MediaKey    string `json:"media_key"`
		NewTMDBID   int    `json:"new_tmdbid"`
		NewType     string `json:"new_type"`
		Undo        bool   `json:"undo"`
		RenameFiles bool   `json:"rename_files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数格式无效")
		return
	}
	if strings.TrimSpace(req.MediaKey) == "" && !req.Undo {
		writeError(w, http.StatusBadRequest, "缺少 media_key 参数")
		return
	}
	if !req.Undo && req.NewTMDBID <= 0 {
		writeError(w, http.StatusBadRequest, "请指定新的 TMDB 编号")
		return
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("media.rematch", claims.Username, map[string]any{
			"media_key":    req.MediaKey,
			"new_tmdbid":   req.NewTMDBID,
			"new_type":     req.NewType,
			"undo":         req.Undo,
			"rename_files": req.RenameFiles,
		})
	}
	msg := fmt.Sprintf("已提交重新识别任务（目标 TMDB %d）", req.NewTMDBID)
	if req.Undo {
		msg = "已撤销上次识别更改"
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: msg,
		Data: map[string]any{
			"media_key":  req.MediaKey,
			"new_tmdbid": req.NewTMDBID,
			"undo":       req.Undo,
		},
	})
}
