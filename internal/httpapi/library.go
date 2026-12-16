package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

type rematchUndoMediaItem struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Year     string `json:"year"`
	TMDBID   int64  `json:"tmdbid"`
	ItemType string `json:"item_type"`
	Path     string `json:"path"`
}

type rematchUndoSnapshot struct {
	BatchID     string `json:"batch_id"`
	GroupKey    string `json:"group_key"`
	MediaSource string `json:"media_source"`
	MediaID     string `json:"media_id"`
	TitleYear   string `json:"title_year"`
	MediaType   string `json:"media_type"`
	PosterURL   string `json:"poster_url"`
	BackdropURL string `json:"backdrop_url"`
}

type rematchUndoSubscription struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Year        string `json:"year"`
	MediaSource string `json:"media_source"`
	MediaID     string `json:"media_id"`
}

type rematchUndoRename struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

type rematchUndoRecord struct {
	OldMediaKey   string                    `json:"old_media_key"`
	NewMediaKey   string                    `json:"new_media_key"`
	MediaItems    []rematchUndoMediaItem    `json:"media_items"`
	Snapshots     []rematchUndoSnapshot     `json:"snapshots"`
	Subscriptions []rematchUndoSubscription `json:"subscriptions"`
	Renames       []rematchUndoRename       `json:"renames"`
}

func rematchUndoSettingKey(mediaKey string) string {
	return "MediaRematchUndo:" + strings.TrimSpace(mediaKey)
}

func sanitizeRematchFilenamePart(name string) string {
	replacer := strings.NewReplacer("/", " ", "\\", " ", ":", " ", "*", " ", "?", "", "\"", "", "<", "", ">", "", "|", "")
	return strings.TrimSpace(replacer.Replace(name))
}

// mediaRematch 对应 `POST /api/v1/media/rematch`：
// 真正执行整部作品重新识别（更新 media_server_items、organization_success_snapshots、活跃订阅与可选文件重命名），
// 并持久化回滚快照支持真实撤销（undo=true）。
func (d Dependencies) mediaRematch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	mediaKey := strings.TrimSpace(req.MediaKey)
	if unescaped, err := url.PathUnescape(mediaKey); err == nil {
		mediaKey = strings.TrimSpace(unescaped)
	}
	if mediaKey == "" {
		writeError(w, http.StatusBadRequest, "缺少 media_key 参数")
		return
	}
	if !req.Undo && req.NewTMDBID <= 0 {
		writeError(w, http.StatusBadRequest, "请指定新的 TMDB 编号")
		return
	}

	claims, _ := claimsFromContext(ctx)

	// === 撤销分支 ===
	if req.Undo {
		store := d.userConfigStore()
		var undoRec rematchUndoRecord
		found := false
		if store != nil {
			found, _ = store.GetSetting(ctx, rematchUndoSettingKey(mediaKey), &undoRec)
		}
		if !found {
			writeJSON(w, http.StatusOK, Response{
				Success: false,
				Message: "未找到该作品的改认记录，无法撤销",
			})
			return
		}
		restoredFiles := 0
		for i := len(undoRec.Renames) - 1; i >= 0; i-- {
			rn := undoRec.Renames[i]
			if rn.NewPath != "" && rn.OldPath != "" {
				if err := os.Rename(rn.NewPath, rn.OldPath); err == nil {
					restoredFiles++
				}
			}
		}
		restoredRows := 0
		if d.DB != nil && d.DB.Pool != nil {
			tx, err := d.DB.Pool.Begin(ctx)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "撤销改认失败")
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, it := range undoRec.MediaItems {
				if _, err := tx.Exec(ctx, `UPDATE media_server_items SET title=$2, year=$3, tmdbid=$4, item_type=$5, path=$6 WHERE id=$1`,
					it.ID, it.Title, it.Year, it.TMDBID, it.ItemType, it.Path); err == nil {
					restoredRows++
				}
			}
			for _, sn := range undoRec.Snapshots {
				if _, err := tx.Exec(ctx, `UPDATE organization_success_snapshots SET media_source=$3, media_id=$4, title_year=$5, media_type=$6, poster_url=$7, backdrop_url=$8 WHERE batch_id=$1 AND group_key=$2`,
					sn.BatchID, sn.GroupKey, sn.MediaSource, sn.MediaID, sn.TitleYear, sn.MediaType, sn.PosterURL, sn.BackdropURL); err == nil {
					restoredRows++
				}
			}
			for _, sub := range undoRec.Subscriptions {
				if _, err := tx.Exec(ctx, `UPDATE subscriptions SET title=$2, year=NULLIF($3,''), media_source=NULLIF($4,''), media_id=NULLIF($5,''), updated_at=now() WHERE id=$1`,
					sub.ID, sub.Title, sub.Year, sub.MediaSource, sub.MediaID); err == nil {
					restoredRows++
				}
			}
			if err := tx.Commit(ctx); err != nil {
				writeError(w, http.StatusInternalServerError, "提交撤销事务失败")
				return
			}
		}
		if store != nil {
			_ = store.SetSetting(ctx, rematchUndoSettingKey(mediaKey), map[string]any{}, false)
		}
		if d.PublishEvent != nil {
			d.PublishEvent("media.rematch", claims.Username, map[string]any{
				"media_key": mediaKey, "undo": true, "restored_rows": restoredRows, "restored_files": restoredFiles,
			})
		}
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: fmt.Sprintf("已撤销重新识别（恢复 %d 条记录，%d 个路径）", restoredRows, restoredFiles),
			Data: map[string]any{
				"media_key":      undoRec.OldMediaKey,
				"restored_rows":  restoredRows,
				"restored_files": restoredFiles,
				"undo":           true,
			},
		})
		return
	}

	// === 正式改认分支 ===
	newTMDBStr := strconv.Itoa(req.NewTMDBID)
	newMediaKey := "tmdb:" + newTMDBStr
	newType := strings.TrimSpace(req.NewType)
	newTitle := ""
	newYear := ""
	newPoster := ""
	newBackdrop := ""
	if d.Metadata != nil {
		if meta, ok := d.lookupManualMetadata(ctx, "themoviedb", newTMDBStr, newType); ok {
			newTitle = strings.TrimSpace(meta.Title)
			if meta.Year > 0 {
				newYear = strconv.Itoa(meta.Year)
			}
			if newType == "" && meta.Type != "" {
				newType = normalizeV2MediaTypeLabel(meta.Type)
			}
			newPoster = strings.TrimSpace(meta.PosterURL)
			newBackdrop = strings.TrimSpace(meta.BackdropURL)
		}
	}
	if newType == "" {
		newType = "电视剧"
	}
	newItemType := "Series"
	if newType == "电影" || strings.EqualFold(newType, "movie") {
		newItemType = "Movie"
	}
	newTitleYear := downloadMediaTitleYear(newTitle, newYear)
	if newTitleYear == "" {
		newTitleYear = "TMDB " + newTMDBStr
	}

	// 解析旧 mediaKey（支持 tmdb:123 或 Title:Year）
	var oldTMDBID int64
	oldTitle := ""
	oldYear := ""
	if strings.HasPrefix(strings.ToLower(mediaKey), "tmdb:") {
		oldTMDBID, _ = strconv.ParseInt(strings.TrimSpace(mediaKey[5:]), 10, 64)
	} else if idx := strings.LastIndex(mediaKey, ":"); idx > 0 {
		oldTitle = strings.TrimSpace(mediaKey[:idx])
		oldYear = strings.TrimSpace(mediaKey[idx+1:])
	} else {
		oldTitle = mediaKey
	}

	undoRec := rematchUndoRecord{
		OldMediaKey: mediaKey,
		NewMediaKey: newMediaKey,
	}
	updatedLib, updatedSnaps, updatedSubs, renamedFiles := 0, 0, 0, 0

	if d.DB != nil && d.DB.Pool != nil {
		tx, err := d.DB.Pool.Begin(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "重新识别失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		// 1. 更新 media_server_items
		rows, qErr := tx.Query(ctx, `
			SELECT id, COALESCE(title,''), COALESCE(year,''), COALESCE(tmdbid,0), COALESCE(item_type,''), COALESCE(path,'')
			FROM media_server_items
			WHERE ($1 > 0 AND tmdbid = $1)
			   OR ($1 = 0 AND $2 <> '' AND lower(btrim(COALESCE(title,''))) = lower(btrim($2)) AND ($3 = '' OR COALESCE(year,'') = $3))`,
			oldTMDBID, oldTitle, oldYear)
		if qErr == nil {
			for rows.Next() {
				var it rematchUndoMediaItem
				if scanErr := rows.Scan(&it.ID, &it.Title, &it.Year, &it.TMDBID, &it.ItemType, &it.Path); scanErr == nil {
					undoRec.MediaItems = append(undoRec.MediaItems, it)
				}
			}
			rows.Close()
		}
		for _, it := range undoRec.MediaItems {
			targetTitle := defaultNonEmpty(newTitle, it.Title)
			targetYear := defaultNonEmpty(newYear, it.Year)
			targetPath := it.Path
			if req.RenameFiles && targetPath != "" && targetTitle != "" && targetTitle != it.Title {
				if st, statErr := os.Stat(targetPath); statErr == nil {
					dir := filepath.Dir(targetPath)
					safeBase := sanitizeRematchFilenamePart(downloadMediaTitleYear(targetTitle, targetYear))
					if safeBase != "" {
						var candidate string
						if st.IsDir() {
							candidate = filepath.Join(dir, safeBase)
						} else {
							candidate = filepath.Join(dir, safeBase+filepath.Ext(targetPath))
						}
						if candidate != targetPath {
							if _, existsErr := os.Stat(candidate); os.IsNotExist(existsErr) {
								if renErr := os.Rename(targetPath, candidate); renErr == nil {
									undoRec.Renames = append(undoRec.Renames, rematchUndoRename{OldPath: targetPath, NewPath: candidate})
									targetPath = candidate
									renamedFiles++
								}
							}
						}
					}
				}
			}
			if _, err := tx.Exec(ctx, `
				UPDATE media_server_items
				SET tmdbid=$2, title=$3, year=$4, item_type=$5, path=$6
				WHERE id=$1`,
				it.ID, req.NewTMDBID, targetTitle, targetYear, newItemType, targetPath); err == nil {
				updatedLib++
			}
		}

		// 2. 更新 organization_success_snapshots
		oldIDStr := ""
		if oldTMDBID > 0 {
			oldIDStr = strconv.FormatInt(oldTMDBID, 10)
		}
		sRows, sErr := tx.Query(ctx, `
			SELECT batch_id::text, group_key, media_source, media_id, title_year, media_type, COALESCE(poster_url,''), COALESCE(backdrop_url,'')
			FROM organization_success_snapshots
			WHERE ($1 <> '' AND media_id = $1)
			   OR ($1 = '' AND $2 <> '' AND lower(title_year) LIKE lower($2) || '%')`,
			oldIDStr, oldTitle)
		if sErr == nil {
			for sRows.Next() {
				var sn rematchUndoSnapshot
				if scanErr := sRows.Scan(&sn.BatchID, &sn.GroupKey, &sn.MediaSource, &sn.MediaID, &sn.TitleYear, &sn.MediaType, &sn.PosterURL, &sn.BackdropURL); scanErr == nil {
					undoRec.Snapshots = append(undoRec.Snapshots, sn)
				}
			}
			sRows.Close()
		}
		for _, sn := range undoRec.Snapshots {
			if _, err := tx.Exec(ctx, `
				UPDATE organization_success_snapshots
				SET media_source='themoviedb', media_id=$3, title_year=$4, media_type=$5,
					poster_url=CASE WHEN $6 <> '' THEN $6 ELSE poster_url END,
					backdrop_url=CASE WHEN $7 <> '' THEN $7 ELSE backdrop_url END
				WHERE batch_id=$1::uuid AND group_key=$2`,
				sn.BatchID, sn.GroupKey, newTMDBStr, defaultNonEmpty(newTitleYear, sn.TitleYear), newType, newPoster, newBackdrop); err == nil {
				updatedSnaps++
			}
		}

		// 3. 更新关联活跃订阅（仅限当前用户或管理员）
		subRows, subErr := tx.Query(ctx, `
			SELECT id, title, COALESCE(year,''), COALESCE(media_source,''), COALESCE(media_id,'')
			FROM subscriptions
			WHERE completed_at IS NULL AND ($4 OR username=$3)
			  AND (($1 <> '' AND btrim(COALESCE(media_id,'')) = $1)
			    OR ($1 = '' AND $2 <> '' AND lower(btrim(title)) = lower(btrim($2))))`,
			oldIDStr, oldTitle, claims.Username, claims.SuperUser)
		if subErr == nil {
			for subRows.Next() {
				var sub rematchUndoSubscription
				if scanErr := subRows.Scan(&sub.ID, &sub.Title, &sub.Year, &sub.MediaSource, &sub.MediaID); scanErr == nil {
					undoRec.Subscriptions = append(undoRec.Subscriptions, sub)
				}
			}
			subRows.Close()
		}
		for _, sub := range undoRec.Subscriptions {
			patchMap := map[string]any{"tmdbid": req.NewTMDBID}
			if newPoster != "" {
				patchMap["poster"] = newPoster
			}
			if newBackdrop != "" {
				patchMap["backdrop"] = newBackdrop
			}
			patchJSON, _ := json.Marshal(patchMap)
			if _, err := tx.Exec(ctx, `
				UPDATE subscriptions
				SET title=COALESCE(NULLIF($2,''), title),
					year=COALESCE(NULLIF($3,''), year),
					media_source='themoviedb',
					media_id=$4,
					config=config || $5::jsonb,
					updated_at=now()
				WHERE id=$1`,
				sub.ID, newTitle, newYear, newTMDBStr, patchJSON); err == nil {
				updatedSubs++
			}
		}

		if err := tx.Commit(ctx); err != nil {
			writeError(w, http.StatusInternalServerError, "提交重新识别事务失败")
			return
		}
	}

	if store := d.userConfigStore(); store != nil {
		_ = store.SetSetting(ctx, rematchUndoSettingKey(newMediaKey), undoRec, false)
		_ = store.SetSetting(ctx, rematchUndoSettingKey(mediaKey), undoRec, false)
	}
	if d.PublishEvent != nil {
		d.PublishEvent("media.rematch", claims.Username, map[string]any{
			"media_key":             mediaKey,
			"new_media_key":         newMediaKey,
			"new_tmdbid":            req.NewTMDBID,
			"new_title":             newTitle,
			"updated_library_items": updatedLib,
			"updated_snapshots":     updatedSnaps,
			"updated_subscriptions": updatedSubs,
			"renamed_files":         renamedFiles,
		})
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: fmt.Sprintf("已完成重新识别 → %s（更新媒体库 %d 条、入库记录 %d 条、订阅 %d 条，重命名 %d 项）",
			defaultNonEmpty(newTitleYear, newMediaKey), updatedLib, updatedSnaps, updatedSubs, renamedFiles),
		Data: map[string]any{
			"media_key":             mediaKey,
			"new_media_key":         newMediaKey,
			"new_tmdbid":            req.NewTMDBID,
			"new_title":             newTitle,
			"new_year":              newYear,
			"updated_library_items": updatedLib,
			"updated_snapshots":     updatedSnaps,
			"updated_subscriptions": updatedSubs,
			"renamed_files":         renamedFiles,
		},
	})
}
