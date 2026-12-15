package httpapi

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

const (
	transferHistoryHiddenSettingKey = "TransferHistoryHidden"
	snapshotHistoryIDBase           = 1_000_000
	maxHiddenTransferKeys           = 2000
)

var transferHistoryHiddenMu sync.Mutex

// TransferHistoryStore 抽象整理历史查询与失败记录清理接口，生产态由 `*database.Store` 实现。
type TransferHistoryStore interface {
	ListTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) ([]database.TransferHistoryEntry, error)
	CountTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) (int, error)
	DeleteFailedTransferHistory(context.Context, int64) (bool, error)
}

// DownloadFileDeleteStore 是可选能力：删除整理源文件时同步清理关联下载文件记录（对齐 V2 DownloadFiles.delete_by_fullpath）。
type DownloadFileDeleteStore interface {
	DeleteDownloadFileByPath(ctx context.Context, fullPath string) error
}

type persistedTransferHistoryHidden struct {
	ClearedBefore time.Time       `json:"cleared_before,omitempty"`
	HiddenIDs     map[int]bool    `json:"hidden_ids,omitempty"`
	HiddenKeys    map[string]bool `json:"hidden_keys,omitempty"`
}

// transferHistoryFileItem 对应 V2 `schemas.FileItem` 子集，供整理历史列表与最近入库卡片读取文件大小和路径。
type transferHistoryFileItem struct {
	Storage   string `json:"storage"`
	Type      string `json:"type"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Basename  string `json:"basename"`
	Extension string `json:"extension"`
	Size      int64  `json:"size"`
}

// transferHistoryItem 对应 V2 `schemas.TransferHistory`，覆盖成功与失败整理记录。
type transferHistoryItem struct {
	ID           int                      `json:"id"`
	Src          *string                  `json:"src"`
	Dest         *string                  `json:"dest"`
	SrcStorage   string                   `json:"src_storage"`
	DestStorage  string                   `json:"dest_storage"`
	SrcFileItem  *transferHistoryFileItem `json:"src_fileitem"`
	DestFileItem *transferHistoryFileItem `json:"dest_fileitem"`
	Mode         *string                  `json:"mode"`
	Type         string                   `json:"type"`
	Category     string                   `json:"category"`
	Title        string                   `json:"title"`
	Year         string                   `json:"year"`
	TMDBID       *int                     `json:"tmdbid"`
	MediaSource  string                   `json:"media_source"`
	MediaID      string                   `json:"media_id"`
	Seasons      string                   `json:"seasons"`
	Episodes     string                   `json:"episodes"`
	Image        string                   `json:"image"`
	Status       bool                     `json:"status"`
	ErrMsg       *string                  `json:"errmsg"`
	Date         string                   `json:"date"`
	Username     string                   `json:"username"`
}

func (d Dependencies) transferHistoryRepo() TransferHistoryStore {
	if d.TransferHistory != nil {
		return d.TransferHistory
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

// transferHistory 对应 V2 `GET /history/transfer`：合并成功快照与失败整理记录，
// 自动过滤前端已软删除或一键清空隐藏的视图条目，支持 `status=true/false` 与 `title=成功/失败/关键词` 筛选。
func (d Dependencies) transferHistory(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := parseHistoryInt(query.Get("page"), 1, 1, 1000)
	count := parseHistoryInt(query.Get("count"), 30, 1, 200)
	title := strings.TrimSpace(query.Get("title"))
	var statusFilter *bool
	if title == "成功" {
		title = ""
		ok := true
		statusFilter = &ok
	} else if title == "失败" {
		title = ""
		ok := false
		statusFilter = &ok
	}
	if raw := strings.TrimSpace(query.Get("status")); raw != "" {
		if wanted, err := strconv.ParseBool(raw); err == nil {
			statusFilter = &wanted
		}
	}
	repo := d.transferHistoryRepo()
	if repo == nil {
		writeSuccess(w, map[string]any{"list": []transferHistoryItem{}, "total": 0})
		return
	}

	mediaTypeFilter := strings.TrimSpace(query.Get("type"))
	periodFilter := strings.ToLower(strings.TrimSpace(query.Get("period")))
	stateFilter := strings.ToLower(strings.TrimSpace(query.Get("state")))
	if stateFilter == "success" {
		ok := true
		statusFilter = &ok
	} else if stateFilter == "fail" || stateFilter == "failed" {
		ok := false
		statusFilter = &ok
	}

	hidden := d.loadTransferHistoryHidden(r.Context())
	hasHiddenFilter := !hidden.ClearedBefore.IsZero() || len(hidden.HiddenIDs) > 0 || len(hidden.HiddenKeys) > 0
	hasExtraFilter := mediaTypeFilter != "" || periodFilter != "" || stateFilter == "pending"

	if !hasHiddenFilter && !hasExtraFilter {
		filter := database.TransferHistoryFilter{
			Title:  title,
			Status: statusFilter,
			Limit:  count,
			Offset: (page - 1) * count,
		}
		entries, err := repo.ListTransferHistoryFiltered(r.Context(), filter)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "查询整理记录失败")
			return
		}
		total, err := repo.CountTransferHistoryFiltered(r.Context(), filter)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "查询整理记录失败")
			return
		}
		items := make([]transferHistoryItem, 0, len(entries))
		for index, entry := range entries {
			id := transferHistoryStableID(entry, (page-1)*count+index+1)
			item := newTransferHistoryItemInLocation(entry, id, d.Config.Location)
			d.enrichTransferHistoryItem(r.Context(), entry, &item)
			items = append(items, item)
		}
		writeSuccess(w, map[string]any{"list": items, "total": total})
		return
	}

	entries, err := repo.ListTransferHistoryFiltered(r.Context(), database.TransferHistoryFilter{
		Title:  title,
		Status: statusFilter,
		Limit:  500,
		Offset: 0,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询整理记录失败")
		return
	}
	loc := d.Config.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	todayStr := now.Format("2006-01-02")
	yesterdayStr := now.AddDate(0, 0, -1).Format("2006-01-02")
	sevenDaysAgo := now.AddDate(0, 0, -7).Format("2006-01-02")
	thirtyDaysAgo := now.AddDate(0, 0, -30).Format("2006-01-02")

	summaryTodayOK, summaryFail, summaryPending := 0, 0, 0
	visible := make([]transferHistoryItem, 0, len(entries))
	for index, entry := range entries {
		id := transferHistoryStableID(entry, index+1)
		item := newTransferHistoryItemInLocation(entry, id, loc)
		d.enrichTransferHistoryItem(r.Context(), entry, &item)
		if hasHiddenFilter && isTransferEntryHidden(entry, item, hidden) {
			continue
		}
		if item.Status && strings.HasPrefix(item.Date, todayStr) {
			summaryTodayOK++
		} else if !item.Status {
			summaryFail++
		}
		if item.TMDBID == nil || *item.TMDBID <= 0 {
			summaryPending++
		}
		if mediaTypeFilter != "" && !strings.EqualFold(item.Type, mediaTypeFilter) {
			continue
		}
		if stateFilter == "pending" && item.TMDBID != nil && *item.TMDBID > 0 {
			continue
		}
		if periodFilter != "" && len(item.Date) >= 10 {
			dStr := item.Date[:10]
			switch periodFilter {
			case "today":
				if dStr != todayStr {
					continue
				}
			case "yesterday":
				if dStr != yesterdayStr {
					continue
				}
			case "7d":
				if dStr < sevenDaysAgo {
					continue
				}
			case "30d":
				if dStr < thirtyDaysAgo {
					continue
				}
			case "older":
				if dStr >= thirtyDaysAgo {
					continue
				}
			}
		}
		visible = append(visible, item)
	}
	total := len(visible)
	summary := map[string]int{
		"today_success": summaryTodayOK,
		"fail":          summaryFail,
		"pending":       summaryPending,
	}
	start := (page - 1) * count
	if start >= total {
		writeSuccess(w, map[string]any{"list": []transferHistoryItem{}, "total": total, "summary": summary})
		return
	}
	end := start + count
	if end > total {
		end = total
	}
	writeSuccess(w, map[string]any{"list": visible[start:end], "total": total, "summary": summary})
}

func transferHistoryStableID(entry database.TransferHistoryEntry, fallback int) int {
	if entry.FileID > 0 {
		return int(entry.FileID)
	}
	if entry.BatchID != uuid.Nil || strings.TrimSpace(entry.GroupKey) != "" {
		h := fnv.New32a()
		_, _ = io.WriteString(h, entry.BatchID.String())
		_, _ = io.WriteString(h, "|")
		_, _ = io.WriteString(h, strings.TrimSpace(entry.GroupKey))
		return int(h.Sum32()&0x3fffffff) + snapshotHistoryIDBase
	}
	return fallback
}

func transferHistoryCompositeKey(src, dest, date string) string {
	s := strings.TrimSpace(src)
	d := strings.TrimSpace(dest)
	dt := strings.TrimSpace(date)
	if s == "" && d == "" {
		return ""
	}
	return s + "|" + d + "|" + dt
}

func isTransferEntryHidden(entry database.TransferHistoryEntry, item transferHistoryItem, hidden persistedTransferHistoryHidden) bool {
	if !hidden.ClearedBefore.IsZero() && !entry.CreatedAt.IsZero() && !entry.CreatedAt.After(hidden.ClearedBefore) {
		return true
	}
	if item.ID > 0 && hidden.HiddenIDs[item.ID] {
		return true
	}
	src, dest := "", ""
	if item.Src != nil {
		src = *item.Src
	}
	if item.Dest != nil {
		dest = *item.Dest
	}
	if key := transferHistoryCompositeKey(src, dest, item.Date); key != "" && hidden.HiddenKeys[key] {
		return true
	}
	if pathKey := transferHistoryCompositeKey(src, dest, ""); pathKey != "" && hidden.HiddenKeys[pathKey] {
		return true
	}
	return false
}

func (d Dependencies) loadTransferHistoryHidden(ctx context.Context) persistedTransferHistoryHidden {
	var state persistedTransferHistoryHidden
	if store := d.userConfigStore(); store != nil {
		_, _ = store.GetSetting(ctx, transferHistoryHiddenSettingKey, &state)
	}
	return state
}

func newTransferHistoryItem(entry database.TransferHistoryEntry, id int) transferHistoryItem {
	return newTransferHistoryItemInLocation(entry, id, nil)
}

func newTransferHistoryItemInLocation(entry database.TransferHistoryEntry, id int, loc *time.Location) transferHistoryItem {
	rawTitle := strings.TrimSpace(entry.TitleYear)
	mediaType := normalizeV2MediaTypeLabel(entry.MediaType)
	if entry.Failed && rawTitle == entry.SourcePath && entry.SourcePath != "" {
		rawTitle = path.Base(strings.ReplaceAll(entry.SourcePath, `\`, "/"))
	} else if entry.Manual && rawTitle == entry.TargetPath && entry.TargetPath != "" {
		parsed := media.Parse(path.Base(strings.ReplaceAll(entry.TargetPath, `\`, "/")), media.Options{})
		if parsed.Name() != "" {
			if parsed.Year != "" {
				rawTitle = parsed.Name() + " (" + parsed.Year + ")"
			} else {
				rawTitle = parsed.Name()
			}
		} else {
			rawTitle = path.Base(strings.ReplaceAll(entry.TargetPath, `\`, "/"))
		}
		if mediaType == "" && parsed.Type != "" && parsed.Type != media.TypeUnknown {
			mediaType = normalizeV2MediaTypeLabel(string(parsed.Type))
		}
	}
	if rawTitle == "" {
		fallbackPath := strings.TrimSpace(entry.SourcePath)
		if fallbackPath == "" {
			fallbackPath = strings.TrimSpace(entry.TargetPath)
		}
		if fallbackPath != "" {
			_, cleanFallback := splitTransferStorageAndPath(fallbackPath)
			base := path.Base(strings.ReplaceAll(cleanFallback, `\`, "/"))
			parsed := media.Parse(base, media.Options{})
			if strings.TrimSpace(parsed.Name()) != "" {
				if strings.TrimSpace(parsed.Year) != "" {
					rawTitle = strings.TrimSpace(parsed.Name()) + " (" + strings.TrimSpace(parsed.Year) + ")"
				} else {
					rawTitle = strings.TrimSpace(parsed.Name())
				}
			} else if base != "" && base != "." && base != "/" {
				rawTitle = base
			}
			if mediaType == "" && parsed.Type != "" && parsed.Type != media.TypeUnknown {
				mediaType = normalizeV2MediaTypeLabel(string(parsed.Type))
			}
		}
	}
	title, year := splitTitleYear(rawTitle)
	if year == "" {
		year = inferTransferHistoryYear(entry)
	}

	var totalSize int64
	for _, fact := range entry.FileFacts {
		if fact.SizeBytes > 0 {
			totalSize += fact.SizeBytes
		}
	}
	srcStorage, srcClean := splitTransferStorageAndPath(entry.SourcePath)
	destStorage, destClean := splitTransferStorageAndPath(entry.TargetPath)

	createdAt := entry.CreatedAt
	if loc != nil && !createdAt.IsZero() {
		createdAt = createdAt.In(loc)
	}
	item := transferHistoryItem{
		ID:           id,
		Src:          nullableNonEmptyString(entry.SourcePath),
		Dest:         nullableNonEmptyString(entry.TargetPath),
		SrcStorage:   srcStorage,
		DestStorage:  destStorage,
		SrcFileItem:  buildTransferHistoryFileItem(srcStorage, srcClean, totalSize),
		DestFileItem: buildTransferHistoryFileItem(destStorage, destClean, totalSize),
		Mode:         nullableNonEmptyString(entry.Mode),
		Type:         mediaType,
		Category:     entry.Category,
		Title:        title,
		Year:         year,
		MediaSource:  entry.MediaSource,
		MediaID:      entry.MediaID,
		Seasons:      transferHistorySeasons(entry),
		Episodes:     transferHistoryEpisodes(entry),
		Image:        entry.PosterURL,
		Status:       !entry.Failed,
		ErrMsg:       nullableNonEmptyString(entry.ErrMsg),
		Date:         createdAt.Format("2006-01-02 15:04:05"),
		Username:     entry.Username,
	}
	if entry.MediaSource == "themoviedb" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(entry.MediaID)); err == nil {
			item.TMDBID = &parsed
		}
	}
	return item
}

func splitTransferStorageAndPath(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "local", ""
	}
	if idx := strings.Index(trimmed, ":"); idx >= 2 && isSubtitleStorageScheme(trimmed[:idx]) {
		st := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		if st == "" {
			st = "local"
		}
		return st, strings.TrimSpace(trimmed[idx+1:])
	}
	return "local", trimmed
}

func buildTransferHistoryFileItem(storageName, cleanPath string, sizeBytes int64) *transferHistoryFileItem {
	if cleanPath == "" {
		return nil
	}
	if storageName == "" {
		storageName = "local"
	}
	slashed := strings.ReplaceAll(cleanPath, `\`, "/")
	name := path.Base(strings.TrimRight(slashed, "/"))
	if name == "." || name == "/" {
		name = cleanPath
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	extClean := strings.TrimPrefix(ext, ".")
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	return &transferHistoryFileItem{
		Storage:   storageName,
		Type:      "file",
		Path:      cleanPath,
		Name:      name,
		Basename:  base,
		Extension: extClean,
		Size:      sizeBytes,
	}
}

func (d Dependencies) enrichTransferHistoryItem(ctx context.Context, entry database.TransferHistoryEntry, item *transferHistoryItem) {
	if item == nil {
		return
	}
	if strings.TrimSpace(item.Image) != "" {
		item.Image = resolveTMDBArtworkURL(item.Image, d.effectiveTMDBImageDomain(ctx))
	}
	needSrcSize := item.SrcFileItem != nil && item.SrcFileItem.Size <= 0 && strings.EqualFold(item.SrcStorage, "local")
	needDestSize := item.DestFileItem != nil && item.DestFileItem.Size <= 0 && strings.EqualFold(item.DestStorage, "local")
	if !needSrcSize && !needDestSize {
		return
	}
	var statSize int64
	if needSrcSize {
		if info, err := os.Stat(d.resolveLocalStoragePath(item.SrcFileItem.Path)); err == nil && info.Mode().IsRegular() {
			statSize = info.Size()
		}
	}
	if statSize <= 0 && needDestSize {
		if info, err := os.Stat(d.resolveLocalStoragePath(item.DestFileItem.Path)); err == nil && info.Mode().IsRegular() {
			statSize = info.Size()
		}
	}
	if statSize > 0 {
		if needSrcSize {
			item.SrcFileItem.Size = statSize
		}
		if needDestSize {
			item.DestFileItem.Size = statSize
		}
	}
	_ = entry
}

func nullableNonEmptyString(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

// splitTitleYear 把 `沙丘 (2021)` 拆成标题与年份；没有年份后缀时原样返回。
func splitTitleYear(value string) (string, string) {
	value = strings.TrimSpace(value)
	open := strings.LastIndex(value, "(")
	if open < 0 || !strings.HasSuffix(value, ")") {
		return value, ""
	}
	year := strings.TrimSpace(value[open+1 : len(value)-1])
	if _, err := strconv.Atoi(year); err != nil || len(year) != 4 {
		return value, ""
	}
	return strings.TrimSpace(value[:open]), year
}

func inferTransferHistoryYear(entry database.TransferHistoryEntry) string {
	for _, rawPath := range []string{entry.TargetPath, entry.SourcePath} {
		_, cleanPath := splitTransferStorageAndPath(rawPath)
		slashed := strings.Trim(strings.ReplaceAll(cleanPath, `\`, "/"), "/")
		if slashed == "" {
			continue
		}
		segments := strings.Split(slashed, "/")
		for i := len(segments) - 1; i >= 0; i-- {
			seg := strings.TrimSpace(segments[i])
			if seg == "" || seg == "." {
				continue
			}
			if _, y := splitTitleYear(seg); len(y) == 4 {
				return y
			}
			parsed := media.Parse(seg, media.Options{})
			if y := strings.TrimSpace(parsed.Year); len(y) == 4 {
				if _, err := strconv.Atoi(y); err == nil {
					return y
				}
			}
		}
	}
	return ""
}

func transferHistorySeasons(entry database.TransferHistoryEntry) string {
	seasons := map[int]struct{}{}
	for _, fact := range entry.FileFacts {
		if fact.Season > 0 {
			seasons[fact.Season] = struct{}{}
		}
	}
	if len(seasons) == 0 {
		return ""
	}
	values := make([]int, 0, len(seasons))
	for season := range seasons {
		values = append(values, season)
	}
	sort.Ints(values)
	parts := make([]string, 0, len(values))
	for _, season := range values {
		parts = append(parts, "S"+pad2(season))
	}
	return strings.Join(parts, ",")
}

func transferHistoryEpisodes(entry database.TransferHistoryEntry) string {
	episodes := map[int]struct{}{}
	for _, fact := range entry.FileFacts {
		for _, episode := range fact.Episodes {
			if episode > 0 {
				episodes[episode] = struct{}{}
			}
		}
	}
	if len(episodes) == 0 {
		return ""
	}
	values := make([]int, 0, len(episodes))
	for episode := range episodes {
		values = append(values, episode)
	}
	sort.Ints(values)
	parts := make([]string, 0, len(values))
	for _, episode := range values {
		parts = append(parts, "E"+pad2(episode))
	}
	return strings.Join(parts, ",")
}

func pad2(value int) string {
	if value < 10 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func parseHistoryInt(raw string, fallback, min, max int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// emptyTransferHistory 保留无存储时的静态降级入口（供最小单测直接调用）。
func emptyTransferHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "整理记录来自组织成功快照（幂等事实），不支持清空",
	})
}

// emptyTransferHistory 对应 V2 `GET /api/v1/history/empty/transfer`：
// 通过设置 `ClearedBefore` 视图隐藏水位线一键清空前端可见整理历史，同时保留底层 `organization_success_snapshots` 幂等防重事实。
func (d Dependencies) emptyTransferHistory(w http.ResponseWriter, r *http.Request) {
	settingStore := d.userConfigStore()
	if settingStore == nil {
		emptyTransferHistory(w, r)
		return
	}

	transferHistoryHiddenMu.Lock()
	state := persistedTransferHistoryHidden{
		ClearedBefore: time.Now().UTC(),
		HiddenIDs:     make(map[int]bool),
		HiddenKeys:    make(map[string]bool),
	}
	err := settingStore.SetSetting(r.Context(), transferHistoryHiddenSettingKey, state, false)
	transferHistoryHiddenMu.Unlock()

	if err != nil {
		writeError(w, http.StatusInternalServerError, "清空整理记录失败")
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true, Message: "整理历史已清空",
	})
}

// deleteTransferHistory 保留无依赖降级入口（供最小测试直接调用）。
func deleteTransferHistory(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).deleteTransferHistory(w, r)
}

// deleteTransferHistory 对应 V2 `DELETE /api/v1/history/transfer?deletesrc=&deletedest=`：
// - 失败/手动无快照记录：物理删除失败记录并记入软隐藏；
// - 自动整理成功记录：保留底层 `organization_success_snapshots` 幂等防重快照，在历史视图中软隐藏；
// - 可选根据 `deletesrc=true` / `deletedest=true` 清理对应源/目标媒体文件。
func (d Dependencies) deleteTransferHistory(w http.ResponseWriter, r *http.Request) {
	repo := d.transferHistoryRepo()
	settingStore := d.userConfigStore()
	if repo == nil && settingStore == nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "整理记录来自组织成功快照（幂等事实），不支持删除单条记录",
		})
		return
	}

	var payload struct {
		ID   dtFlexInt64  `json:"id"`
		Src  dtFlexString `json:"src"`
		Dest dtFlexString `json:"dest"`
		Date dtFlexString `json:"date"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload)
	}
	payloadID := int64(payload.ID)
	payloadSrc := string(payload.Src)
	payloadDest := string(payload.Dest)
	payloadDate := string(payload.Date)
	if payloadID <= 0 {
		if rawID := strings.TrimSpace(r.URL.Query().Get("id")); rawID != "" {
			if parsed, err := strconv.ParseInt(rawID, 10, 64); err == nil && parsed > 0 {
				payloadID = parsed
			}
		}
	}

	compositeKey := transferHistoryCompositeKey(payloadSrc, payloadDest, payloadDate)
	pathOnlyKey := transferHistoryCompositeKey(payloadSrc, payloadDest, "")
	if payloadID <= 0 && compositeKey == "" && pathOnlyKey == "" {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "整理记录来自组织成功快照（幂等事实），不支持删除单条记录",
		})
		return
	}

	// 0. 按 V2 契约先查库确认记录存在，并补齐源路径/目标路径/下载 Hash（允许前端仅传 {"id": N}）。
	effectiveSrc := strings.TrimSpace(payloadSrc)
	effectiveDest := strings.TrimSpace(payloadDest)
	downloadHash := ""
	if repo != nil && payloadID > 0 {
		entry, found := d.findVisibleTransferHistoryByID(r.Context(), repo, payloadID)
		if !found {
			writeJSON(w, http.StatusOK, Response{
				Success: false, Message: "记录不存在",
			})
			return
		}
		if effectiveSrc == "" {
			effectiveSrc = strings.TrimSpace(entry.SourcePath)
		}
		if effectiveDest == "" {
			effectiveDest = strings.TrimSpace(entry.TargetPath)
		}
		downloadHash = strings.TrimSpace(entry.DownloadHash)
		if compositeKey == "" {
			compositeKey = transferHistoryCompositeKey(effectiveSrc, effectiveDest, payloadDate)
		}
		if pathOnlyKey == "" {
			pathOnlyKey = transferHistoryCompositeKey(effectiveSrc, effectiveDest, "")
		}
	}

	// 1. 可选按前端勾选清理目标媒体库文件与源文件（对齐 V2 app/api/endpoints/history.py:235-255）。
	if isTruthyQuery(r, "deletedest") && effectiveDest != "" {
		_ = d.tryDeleteTransferHistoryFile(r.Context(), effectiveDest)
	}
	if isTruthyQuery(r, "deletesrc") && effectiveSrc != "" {
		if !d.tryDeleteTransferHistoryFile(r.Context(), effectiveSrc) {
			writeJSON(w, http.StatusOK, Response{
				Success: false, Message: effectiveSrc + " 删除失败",
			})
			return
		}
		// 同步清理关联下载文件记录
		_, cleanSrc := splitTransferStorageAndPath(effectiveSrc)
		if cleanSrc == "" {
			cleanSrc = effectiveSrc
		}
		posixSrc := strings.ReplaceAll(cleanSrc, `\`, "/")
		if dfStore, ok := repo.(DownloadFileDeleteStore); ok && dfStore != nil {
			_ = dfStore.DeleteDownloadFileByPath(r.Context(), posixSrc)
		} else if d.Store != nil {
			_ = d.Store.DeleteDownloadFileByPath(r.Context(), posixSrc)
		}
		if d.PublishEvent != nil {
			claims, _ := claimsFromContext(r.Context())
			d.PublishEvent("downloadfile.deleted", claims.Username, map[string]any{
				"src":  effectiveSrc,
				"hash": downloadHash,
			})
		}
	}

	// 2. 失败记录或无成功快照的手动记录：优先尝试物理清理 organization_files 行
	physicallyDeleted := false
	if repo != nil && payloadID > 0 && payloadID < snapshotHistoryIDBase {
		deleted, delErr := repo.DeleteFailedTransferHistory(r.Context(), payloadID)
		if delErr != nil {
			writeError(w, http.StatusInternalServerError, "删除整理失败记录失败")
			return
		}
		physicallyDeleted = deleted
	}

	// 3. 写入软隐藏状态（成功快照底层不删库，防止保种文件被重复整理，但前端历史视图永久隐藏）
	if settingStore != nil {
		transferHistoryHiddenMu.Lock()
		state := d.loadTransferHistoryHidden(r.Context())
		if state.HiddenIDs == nil {
			state.HiddenIDs = make(map[int]bool)
		}
		if state.HiddenKeys == nil {
			state.HiddenKeys = make(map[string]bool)
		}
		if payloadID > 0 {
			state.HiddenIDs[int(payloadID)] = true
		}
		if compositeKey != "" {
			state.HiddenKeys[compositeKey] = true
		}
		if pathOnlyKey != "" {
			state.HiddenKeys[pathOnlyKey] = true
		}
		trimHiddenTransferState(&state)
		err := settingStore.SetSetting(r.Context(), transferHistoryHiddenSettingKey, state, false)
		transferHistoryHiddenMu.Unlock()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "保存整理记录删除状态失败")
			return
		}
		if d.PublishEvent != nil {
			claims, _ := claimsFromContext(r.Context())
			d.PublishEvent("history.deleted", claims.Username, map[string]any{"id": payloadID, "src": effectiveSrc, "dest": effectiveDest})
		}
		writeSuccess(w, map[string]any{"deleted": payloadID})
		return
	}

	if physicallyDeleted {
		if d.PublishEvent != nil {
			claims, _ := claimsFromContext(r.Context())
			d.PublishEvent("history.deleted", claims.Username, map[string]any{"id": payloadID, "src": effectiveSrc, "dest": effectiveDest})
		}
		writeSuccess(w, map[string]any{"deleted": payloadID})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "整理记录来自组织成功快照（幂等事实），不支持删除单条记录",
	})
}

func (d Dependencies) findVisibleTransferHistoryByID(ctx context.Context, repo TransferHistoryStore, targetID int64) (database.TransferHistoryEntry, bool) {
	if repo == nil || targetID <= 0 {
		return database.TransferHistoryEntry{}, false
	}
	entries, err := repo.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 500})
	if err != nil {
		return database.TransferHistoryEntry{}, false
	}
	hidden := d.loadTransferHistoryHidden(ctx)
	for idx, entry := range entries {
		id := transferHistoryStableID(entry, idx+1)
		item := newTransferHistoryItemInLocation(entry, id, d.Config.Location)
		if isTransferEntryHidden(entry, item, hidden) {
			continue
		}
		if (entry.FileID > 0 && entry.FileID == targetID) || int64(id) == targetID {
			return entry, true
		}
	}
	return database.TransferHistoryEntry{}, false
}

// transferHistoryPathPartsCount 对应 Python `len(Path(p).parts)`：根目录或一级路径（<=2）拒绝删除。
func transferHistoryPathPartsCount(raw string) int {
	slashed := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if slashed == "" {
		return 0
	}
	parts := 0
	if strings.HasPrefix(slashed, "/") {
		parts++
		slashed = strings.TrimLeft(slashed, "/")
	} else if len(slashed) >= 2 && slashed[1] == ':' {
		// Windows 盘符根（如 C:/foo -> 盘符算 1 段）
		parts++
		slashed = strings.TrimLeft(slashed[2:], "/")
	}
	for _, seg := range strings.Split(slashed, "/") {
		if seg != "" && seg != "." {
			parts++
		}
	}
	return parts
}

func (d Dependencies) tryDeleteTransferHistoryFile(ctx context.Context, rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return false
	}
	if idx := strings.Index(trimmed, ":"); idx >= 2 && isSubtitleStorageScheme(trimmed[:idx]) {
		stName := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		remotePath := strings.TrimSpace(trimmed[idx+1:])
		if stName != "local" {
			if d.Storage == nil || remotePath == "" || transferHistoryPathPartsCount(remotePath) <= 2 {
				return false
			}
			ok, err := d.Storage.Delete(ctx, stName, remotePath)
			return err == nil && ok
		}
		trimmed = remotePath
	}
	// 对齐 V2 StorageChain.delete_media_file：根目录或一级路径（len(parts) <= 2）不允许删除。
	if transferHistoryPathPartsCount(trimmed) <= 2 {
		return false
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return false
		}
	}
	cleaned := filepath.Clean(d.resolveLocalStoragePath(trimmed))
	if cleaned == "." || cleaned == "/" || cleaned == `\` {
		return false
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		if os.IsNotExist(err) {
			// 对齐 V2 LocalStorage.delete：目标文件已不存在时视为删除成功。
			return true
		}
		return false
	}
	if info.IsDir() {
		return os.RemoveAll(cleaned) == nil
	}
	return os.Remove(cleaned) == nil
}

func trimHiddenTransferState(state *persistedTransferHistoryHidden) {
	if state == nil {
		return
	}
	if len(state.HiddenIDs) > maxHiddenTransferKeys {
		excess := len(state.HiddenIDs) - maxHiddenTransferKeys
		for k := range state.HiddenIDs {
			delete(state.HiddenIDs, k)
			excess--
			if excess <= 0 {
				break
			}
		}
	}
	if len(state.HiddenKeys) > maxHiddenTransferKeys {
		excess := len(state.HiddenKeys) - maxHiddenTransferKeys
		for k := range state.HiddenKeys {
			delete(state.HiddenKeys, k)
			excess--
			if excess <= 0 {
				break
			}
		}
	}
}

// deleteDownloadHistory 保留无依赖降级入口（供最小单测直接调用），生产路由走 `d.deleteDownloadHistory`。
func deleteDownloadHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "下载历史来自下载器，请在下载器中删除任务",
	})
}
