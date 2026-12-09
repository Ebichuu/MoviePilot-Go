package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

const (
	downloadHistoryArchiveSettingKey = "DownloadHistoryArchive"
	maxArchivedDownloadHistoryItems  = 1000
	maxDeletedDownloadHistoryKeys    = 2000
)

var downloadHistoryArchiveMu sync.Mutex

// downloadHistoryItem 对齐 V2 `DownloadHistory`（供前端 `DownloadHistoryDialog` 渲染海报、站点标签与删除操作）。
type downloadHistoryItem struct {
	ID           int     `json:"id"`
	Path         *string `json:"path"`
	Type         *string `json:"type"`
	Title        *string `json:"title"`
	Year         *string `json:"year"`
	Seasons      *string `json:"seasons"`
	Episodes     *string `json:"episodes"`
	Image        *string `json:"image"`
	Poster       *string `json:"poster,omitempty"`
	DownloadHash *string `json:"download_hash"`
	TorrentName  *string `json:"torrent_name"`
	TorrentSite  *string `json:"torrent_site"`
	Username     *string `json:"username"`
	Date         *string `json:"date"`
	Note         any     `json:"note"`
	Size         int64   `json:"size"`
}

type archivedDownloadHistoryEntry struct {
	Key         string              `json:"key"`
	Downloader  string              `json:"downloader,omitempty"`
	CompletedAt time.Time           `json:"completed_at"`
	Item        downloadHistoryItem `json:"item"`
}

type persistedDownloadHistoryState struct {
	NextID  int                            `json:"next_id"`
	Entries []archivedDownloadHistoryEntry `json:"entries"`
	Deleted map[string]bool                `json:"deleted"`
}

// historyStringPointer 返回字符串指针，用于 V2 的可空字段。
func historyStringPointer(value string) *string { return &value }

// downloadHistory 对应 V2 `GET /history/download`：
// 结合下载器已完成任务与本地持久化归档，补全站点名/海报并过滤前端已软删除的记录，按完成时间倒序分页返回。
func (d Dependencies) downloadHistory(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := parseHistoryInt(query.Get("page"), 1, 1, 1000)
	count := parseHistoryInt(query.Get("count"), 30, 1, 200)
	filterName := strings.TrimSpace(query.Get("name"))

	source, hasLiveSource := d.DownloadTasks.(DownloadHistorySource)
	settingStore := d.userConfigStore()
	if !hasLiveSource && settingStore == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}

	var (
		tasks   []NamedDownloadTask
		liveErr error
	)
	if hasLiveSource {
		tasks, liveErr = source.ListDownloadHistory(r.Context(), filterName)
	}

	// 无设置存储时保持纯实时投影语义（与既有单测完全兼容）。
	if settingStore == nil {
		if liveErr != nil {
			writeError(w, http.StatusInternalServerError, "查询下载历史失败")
			return
		}
		owners := d.resolveDownloadHistoryOwners(r.Context(), tasks)
		sortNamedDownloadTasks(tasks)
		start := (page - 1) * count
		if start > len(tasks) {
			start = len(tasks)
		}
		items := make([]downloadHistoryItem, 0, count)
		for offset := start; offset < len(tasks) && len(items) < count; offset++ {
			item := newDownloadHistoryItem(offset+1, tasks[offset], owners)
			d.rewriteDownloadHistoryImages(r.Context(), &item)
			items = append(items, item)
		}
		writeJSON(w, http.StatusOK, items)
		return
	}

	downloadHistoryArchiveMu.Lock()
	state := loadDownloadHistoryState(r.Context(), settingStore)
	if liveErr != nil && len(state.Entries) == 0 {
		downloadHistoryArchiveMu.Unlock()
		writeError(w, http.StatusInternalServerError, "查询下载历史失败")
		return
	}

	if liveErr == nil && len(tasks) > 0 {
		owners := d.resolveDownloadHistoryOwners(r.Context(), tasks)
		if mergeLiveTasksIntoDownloadArchive(&state, tasks, owners) {
			_ = saveDownloadHistoryState(r.Context(), settingStore, state)
		}
	}
	visible := filterAndSortArchivedDownloads(state, filterName)
	downloadHistoryArchiveMu.Unlock()

	start := (page - 1) * count
	if start >= len(visible) {
		writeJSON(w, http.StatusOK, []downloadHistoryItem{})
		return
	}
	items := make([]downloadHistoryItem, 0, count)
	for offset := start; offset < len(visible) && len(items) < count; offset++ {
		item := visible[offset].Item
		d.rewriteDownloadHistoryImages(r.Context(), &item)
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, items)
}

// deleteDownloadHistory 对应 V2 `DELETE /api/v1/history/download`：
// 在 MoviePilot 本地历史归档中软删除并屏蔽该记录，不触碰下载器内的保种任务。
func (d Dependencies) deleteDownloadHistory(w http.ResponseWriter, r *http.Request) {
	settingStore := d.userConfigStore()
	if settingStore == nil {
		deleteDownloadHistory(w, r)
		return
	}

	var req struct {
		ID           dtFlexInt    `json:"id"`
		DownloadHash dtFlexString `json:"download_hash"`
		TorrentName  dtFlexString `json:"torrent_name"`
		Path         dtFlexString `json:"path"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	}
	reqID := int(req.ID)
	reqHash := strings.TrimSpace(string(req.DownloadHash))
	reqTorrentName := string(req.TorrentName)
	reqPath := string(req.Path)
	if reqID <= 0 {
		if qid, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("id"))); err == nil && qid > 0 {
			reqID = qid
		}
	}
	if reqHash == "" {
		reqHash = strings.TrimSpace(r.URL.Query().Get("download_hash"))
		if reqHash == "" {
			reqHash = strings.TrimSpace(r.URL.Query().Get("hash"))
		}
	}

	key := downloadHistoryIdentityKey(reqHash, reqTorrentName, reqPath)
	if reqID <= 0 && key == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "缺少要删除的下载历史标识"})
		return
	}

	downloadHistoryArchiveMu.Lock()
	state := loadDownloadHistoryState(r.Context(), settingStore)
	if state.Deleted == nil {
		state.Deleted = make(map[string]bool)
	}

	matched := false
	remaining := make([]archivedDownloadHistoryEntry, 0, len(state.Entries))
	for _, entry := range state.Entries {
		idMatch := reqID > 0 && entry.Item.ID == reqID
		keyMatch := key != "" && entry.Key == key
		hashMatch := reqHash != "" && entry.Item.DownloadHash != nil &&
			strings.EqualFold(strings.TrimSpace(*entry.Item.DownloadHash), reqHash)
		if idMatch || keyMatch || hashMatch {
			matched = true
			if entry.Key != "" {
				state.Deleted[entry.Key] = true
			}
			if entry.Item.ID > 0 {
				state.Deleted["id:"+strconv.Itoa(entry.Item.ID)] = true
			}
			continue
		}
		remaining = append(remaining, entry)
	}
	state.Entries = remaining
	if key != "" {
		state.Deleted[key] = true
		matched = true
	}
	if reqID > 0 {
		state.Deleted["id:"+strconv.Itoa(reqID)] = true
		matched = true
	}
	trimDeletedDownloadKeys(state.Deleted)
	err := saveDownloadHistoryState(r.Context(), settingStore, state)
	downloadHistoryArchiveMu.Unlock()

	if err != nil {
		writeError(w, http.StatusInternalServerError, "删除下载历史失败")
		return
	}
	if !matched {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "下载历史记录不存在"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "删除下载历史成功"})
}

func (d Dependencies) resolveDownloadHistoryOwners(ctx context.Context, tasks []NamedDownloadTask) map[string]database.DownloadIntentOwner {
	owners := map[string]database.DownloadIntentOwner{}
	if store := d.downloadIntentOwnerStore(); store != nil {
		if labels := downloadTaskLabels(tasks); len(labels) > 0 {
			if resolved, err := store.ListDownloadIntentOwners(ctx, labels); err == nil {
				owners = resolved
			}
		}
	}
	return owners
}

func (d Dependencies) rewriteDownloadHistoryImages(ctx context.Context, item *downloadHistoryItem) {
	if item == nil {
		return
	}
	domain := d.effectiveTMDBImageDomain(ctx)
	if item.Image != nil && *item.Image != "" {
		rewritten := rewriteTMDBImageHost(*item.Image, domain)
		item.Image = historyStringPointer(rewritten)
	}
	if item.Poster != nil && *item.Poster != "" {
		rewritten := rewriteTMDBImageHost(*item.Poster, domain)
		item.Poster = historyStringPointer(rewritten)
	}
}

func sortNamedDownloadTasks(tasks []NamedDownloadTask) {
	sort.SliceStable(tasks, func(i, j int) bool {
		left, right := tasks[i].Task.CompletedAt, tasks[j].Task.CompletedAt
		if left.Equal(right) {
			return tasks[i].Task.Title < tasks[j].Task.Title
		}
		return left.After(right)
	})
}

func loadDownloadHistoryState(ctx context.Context, store UserConfigStore) persistedDownloadHistoryState {
	var state persistedDownloadHistoryState
	if store != nil {
		_, _ = store.GetSetting(ctx, downloadHistoryArchiveSettingKey, &state)
	}
	if state.Deleted == nil {
		state.Deleted = make(map[string]bool)
	}
	if state.NextID < 1 {
		maxID := 0
		for _, e := range state.Entries {
			if e.Item.ID > maxID {
				maxID = e.Item.ID
			}
		}
		state.NextID = maxID + 1
	}
	return state
}

func saveDownloadHistoryState(ctx context.Context, store UserConfigStore, state persistedDownloadHistoryState) error {
	if store == nil {
		return nil
	}
	return store.SetSetting(ctx, downloadHistoryArchiveSettingKey, state, false)
}

func mergeLiveTasksIntoDownloadArchive(
	state *persistedDownloadHistoryState,
	tasks []NamedDownloadTask,
	owners map[string]database.DownloadIntentOwner,
) bool {
	if state == nil || len(tasks) == 0 {
		return false
	}
	byKey := make(map[string]int, len(state.Entries))
	for idx, entry := range state.Entries {
		if entry.Key != "" {
			byKey[entry.Key] = idx
		}
	}

	dirty := false
	sorted := append([]NamedDownloadTask(nil), tasks...)
	sortNamedDownloadTasks(sorted)

	for _, named := range sorted {
		pathVal := strings.TrimSpace(named.Task.ContentPath)
		if pathVal == "" {
			pathVal = strings.TrimSpace(named.Task.SavePath)
		}
		key := downloadHistoryIdentityKey(named.Task.Hash, named.Task.Title, pathVal)
		if key == "" {
			continue
		}
		if state.Deleted[key] {
			continue
		}

		if existingIdx, exists := byKey[key]; exists {
			existing := &state.Entries[existingIdx]
			fresh := newDownloadHistoryItem(existing.Item.ID, named, owners)
			if existing.Item.TorrentSite == nil && fresh.TorrentSite != nil {
				existing.Item.TorrentSite = fresh.TorrentSite
				dirty = true
			}
			if existing.Item.Image == nil && fresh.Image != nil {
				existing.Item.Image = fresh.Image
				existing.Item.Poster = fresh.Poster
				dirty = true
			}
			if existing.Item.Username == nil && fresh.Username != nil {
				existing.Item.Username = fresh.Username
				dirty = true
			}
			if existing.Item.Seasons == nil && fresh.Seasons != nil {
				existing.Item.Seasons = fresh.Seasons
				dirty = true
			}
			if existing.Item.Episodes == nil && fresh.Episodes != nil {
				existing.Item.Episodes = fresh.Episodes
				dirty = true
			}
			if existing.CompletedAt.IsZero() && !named.Task.CompletedAt.IsZero() {
				existing.CompletedAt = named.Task.CompletedAt
				existing.Item.Date = fresh.Date
				dirty = true
			}
			continue
		}

		id := state.NextID
		state.NextID++
		item := newDownloadHistoryItem(id, named, owners)
		byKey[key] = len(state.Entries)
		state.Entries = append(state.Entries, archivedDownloadHistoryEntry{
			Key:         key,
			Downloader:  strings.TrimSpace(named.Downloader),
			CompletedAt: named.Task.CompletedAt,
			Item:        item,
		})
		dirty = true
	}

	if dirty {
		sort.SliceStable(state.Entries, func(i, j int) bool {
			left, right := state.Entries[i].CompletedAt, state.Entries[j].CompletedAt
			if left.Equal(right) {
				lt, rt := "", ""
				if state.Entries[i].Item.TorrentName != nil {
					lt = *state.Entries[i].Item.TorrentName
				}
				if state.Entries[j].Item.TorrentName != nil {
					rt = *state.Entries[j].Item.TorrentName
				}
				return lt < rt
			}
			return left.After(right)
		})
		if len(state.Entries) > maxArchivedDownloadHistoryItems {
			state.Entries = state.Entries[:maxArchivedDownloadHistoryItems]
		}
	}
	return dirty
}

func filterAndSortArchivedDownloads(state persistedDownloadHistoryState, filterName string) []archivedDownloadHistoryEntry {
	needle := strings.ToLower(strings.TrimSpace(filterName))
	out := make([]archivedDownloadHistoryEntry, 0, len(state.Entries))
	for _, entry := range state.Entries {
		if entry.Key != "" && state.Deleted[entry.Key] {
			continue
		}
		if entry.Item.ID > 0 && state.Deleted["id:"+strconv.Itoa(entry.Item.ID)] {
			continue
		}
		if needle != "" {
			dlMatch := strings.EqualFold(entry.Downloader, needle) || strings.Contains(strings.ToLower(entry.Downloader), needle)
			titleMatch := entry.Item.Title != nil && strings.Contains(strings.ToLower(*entry.Item.Title), needle)
			torrentMatch := entry.Item.TorrentName != nil && strings.Contains(strings.ToLower(*entry.Item.TorrentName), needle)
			if !dlMatch && !titleMatch && !torrentMatch {
				continue
			}
		}
		out = append(out, entry)
	}
	sort.SliceStable(out, func(i, j int) bool {
		left, right := out[i].CompletedAt, out[j].CompletedAt
		if left.Equal(right) {
			lt, rt := "", ""
			if out[i].Item.TorrentName != nil {
				lt = *out[i].Item.TorrentName
			}
			if out[j].Item.TorrentName != nil {
				rt = *out[j].Item.TorrentName
			}
			return lt < rt
		}
		return left.After(right)
	})
	return out
}

func downloadHistoryIdentityKey(hash, torrentName, pathVal string) string {
	if h := strings.ToLower(strings.TrimSpace(hash)); h != "" {
		return "hash:" + h
	}
	name := strings.TrimSpace(torrentName)
	p := strings.TrimSpace(pathVal)
	if name == "" && p == "" {
		return ""
	}
	return "name:" + name + "|" + p
}

func trimDeletedDownloadKeys(deleted map[string]bool) {
	if len(deleted) <= maxDeletedDownloadHistoryKeys {
		return
	}
	excess := len(deleted) - maxDeletedDownloadHistoryKeys
	for k := range deleted {
		delete(deleted, k)
		excess--
		if excess <= 0 {
			break
		}
	}
}

// newDownloadHistoryItem 把下载器任务投影成 V2 下载历史字段：标题/年份/季集来自
// 种子名解析与订阅意图上下文，归属用户/站点名/海报来自确定性标签对应的下载意图记录。
func newDownloadHistoryItem(id int, named NamedDownloadTask, owners map[string]database.DownloadIntentOwner) downloadHistoryItem {
	task := named.Task
	parsed := media.Parse(task.Title, media.Options{})
	item := downloadHistoryItem{ID: id, Size: task.SizeBytes}

	owner, hasOwner := owners[strings.TrimSpace(task.Label)]

	title := strings.TrimSpace(owner.MediaTitle)
	if title == "" {
		title = strings.TrimSpace(parsed.Name())
	}
	if title == "" {
		title = strings.TrimSpace(task.Title)
	}
	if title != "" {
		item.Title = historyStringPointer(title)
	}

	year := strings.TrimSpace(owner.MediaYear)
	if year == "" {
		year = strings.TrimSpace(parsed.Year)
	}
	if year != "" {
		item.Year = historyStringPointer(year)
	}

	if ownerType := normalizeV2MediaTypeLabel(owner.MediaType); ownerType != "" {
		item.Type = historyStringPointer(ownerType)
	} else if mediaType := downloadHistoryMediaType(parsed, task.Title); mediaType != media.TypeUnknown {
		item.Type = historyStringPointer(string(mediaType))
	}

	if season := strings.TrimSpace(parsed.Season()); season != "" {
		item.Seasons = historyStringPointer(season)
	} else if owner.Season > 0 {
		item.Seasons = historyStringPointer("S" + pad2(owner.Season))
	}
	if episode := strings.TrimSpace(parsed.Episode()); episode != "" {
		item.Episodes = historyStringPointer(episode)
	}

	contentPath := strings.TrimSpace(task.ContentPath)
	if contentPath != "" && (item.Seasons == nil || item.Episodes == nil) {
		base := path.Base(strings.ReplaceAll(contentPath, `\`, "/"))
		if base != "" && base != "." && base != "/" {
			cpParsed := media.Parse(base, media.Options{})
			if item.Seasons == nil {
				if s := strings.TrimSpace(cpParsed.Season()); s != "" {
					item.Seasons = historyStringPointer(s)
				}
			}
			if item.Episodes == nil {
				if ep := strings.TrimSpace(cpParsed.Episode()); ep != "" {
					item.Episodes = historyStringPointer(ep)
				}
			}
		}
	}

	pathVal := contentPath
	if pathVal == "" {
		pathVal = strings.TrimSpace(task.SavePath)
	}
	if pathVal != "" {
		item.Path = historyStringPointer(pathVal)
	}
	if hash := strings.TrimSpace(task.Hash); hash != "" {
		item.DownloadHash = historyStringPointer(hash)
	}
	if name := strings.TrimSpace(task.Title); name != "" {
		item.TorrentName = historyStringPointer(name)
	}
	if hasOwner {
		if username := strings.TrimSpace(owner.Username); username != "" {
			item.Username = historyStringPointer(username)
		}
		if siteName := strings.TrimSpace(owner.SiteName); siteName != "" {
			item.TorrentSite = historyStringPointer(siteName)
		}
		poster := strings.TrimSpace(owner.Poster)
		if poster == "" {
			poster = strings.TrimSpace(owner.Backdrop)
		}
		if poster != "" {
			item.Image = historyStringPointer(poster)
			item.Poster = historyStringPointer(poster)
		}
	}
	if !task.CompletedAt.IsZero() {
		item.Date = historyStringPointer(task.CompletedAt.UTC().Format(time.RFC3339))
	}
	return item
}

// downloadHistoryTVPackRE 匹配「整季包」特征的种子名，用于在解析器给不出类型时
// 把整季资源归到电视剧。
var downloadHistoryTVPackRE = regexp.MustCompile(`(?i)(全集|全季|第[一二三四五六七八九十0-9]+季|complete|season\s*\d+)`)

// downloadHistoryMediaType 判定下载记录的类型。
func downloadHistoryMediaType(parsed media.ParseResult, torrentName string) media.MediaType {
	if parsed.Type != media.TypeUnknown {
		return parsed.Type
	}
	if downloadHistoryTVPackRE.MatchString(torrentName) {
		return media.TypeTV
	}
	return media.TypeMovie
}
