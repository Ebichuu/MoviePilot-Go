package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

type v2ManualTransferRequest struct {
	// V2 ReorganizeDialog fields
	FileItem              *storage.Item  `json:"fileitem"`
	FileItems             []storage.Item `json:"fileitems"`
	LogID                 int64          `json:"logid"`
	TargetStorage         string         `json:"target_storage"`
	TargetPath            string         `json:"target_path"`
	TransferType          string         `json:"transfer_type"`
	TypeName              string         `json:"type_name"`
	MediaType             string         `json:"media_type"`
	MediaSource           string         `json:"media_source"`
	MediaID               any            `json:"media_id"`
	TMDBID                any            `json:"tmdbid"`
	DoubanID              string         `json:"doubanid"`
	Season                *int           `json:"season"`
	EpisodeFormat         string         `json:"episode_format"`
	EpisodeDetail         string         `json:"episode_detail"`
	EpisodePart           string         `json:"episode_part"`
	EpisodeOffset         string         `json:"episode_offset"`
	EpisodeGroup          string         `json:"episode_group"`
	MinFilesize           float64        `json:"min_filesize"`
	Scrape                *bool          `json:"scrape"`
	RefreshMediaServer    *bool          `json:"refresh_mediaserver"`
	LibraryTypeFolder     *bool          `json:"library_type_folder"`
	LibraryCategoryFolder *bool          `json:"library_category_folder"`
	OverwriteMode         string         `json:"overwrite_mode"`
	FromHistory           bool           `json:"from_history"`
	Reorganize            bool           `json:"reorganize"`
	Preview               bool           `json:"preview"`

	// Legacy single-file API fields
	SourcePath string `json:"source_path"`
	Storage    string `json:"storage"`
}

func (req v2ManualTransferRequest) isV2DialogRequest() bool {
	if req.LogID > 0 || len(req.FileItems) > 0 || req.Preview {
		return true
	}
	if req.FileItem != nil && (strings.TrimSpace(req.FileItem.Path) != "" || strings.TrimSpace(req.FileItem.Name) != "" || strings.TrimSpace(req.FileItem.Storage) != "") {
		return true
	}
	return false
}

type v2ManualHistoryRequest struct {
	FileItem  *storage.Item  `json:"fileitem"`
	FileItems []storage.Item `json:"fileitems"`
}

type v2PreviewItem struct {
	Source  string `json:"source"`
	Target  string `json:"target"`
	Success bool   `json:"success"`
	Message string `json:"message"`
	Type    string `json:"type,omitempty"`
	Title   string `json:"title,omitempty"`
}

type plannedManualItem struct {
	srcStorage            string
	dstStorage            string
	source                string
	target                string
	mode                  string
	overwriteMode         string
	scrape                bool
	refreshMediaServer    bool
	mediaType             string
	title                 string
	tmdbID                int
	planErr               string
}

func (d Dependencies) handleV2ManualTransferHistory(w http.ResponseWriter, r *http.Request, req v2ManualHistoryRequest) {
	items := collectRequestedFileItems(req.FileItem, req.FileItems)
	if len(items) == 0 || d.Store == nil {
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data: map[string]any{
				"history_count": 0,
				"reorganize":    false,
			},
		})
		return
	}
	records, err := d.Store.ListTransferHistoryFiltered(r.Context(), database.TransferHistoryFilter{Limit: 500})
	if err != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data: map[string]any{
				"history_count": 0,
				"reorganize":    false,
			},
		})
		return
	}
	count := 0
	for _, rec := range records {
		src := normalizeComparePath(rec.SourcePath)
		if src == "" {
			continue
		}
		for _, item := range items {
			p := normalizeComparePath(item.Path)
			if p == "" {
				continue
			}
			if src == p || strings.HasPrefix(src, strings.TrimRight(p, "/")+"/") {
				count++
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data: map[string]any{
			"history_count": count,
			"reorganize":    count > 0,
		},
	})
}

func (d Dependencies) handleV2ManualTransfer(w http.ResponseWriter, r *http.Request, req v2ManualTransferRequest) {
	background := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("background")), "true")
	claims, _ := claimsFromContext(r.Context())

	plans, err := d.buildV2ManualTransferPlans(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	if len(plans) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未找到可整理的媒体文件"})
		return
	}

	// 预览模式：只返回计划目标路径与成败汇总，不执行任何文件副作用。
	if req.Preview {
		previewItems := make([]v2PreviewItem, 0, len(plans))
		successCount, failedCount := 0, 0
		for _, p := range plans {
			ok := p.planErr == "" && p.target != ""
			if ok {
				successCount++
			} else {
				failedCount++
			}
			previewItems = append(previewItems, v2PreviewItem{
				Source:  p.source,
				Target:  p.target,
				Success: ok,
				Message: p.planErr,
				Type:    p.mediaType,
				Title:   p.title,
			})
		}
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data: map[string]any{
				"summary": map[string]any{
					"total":   len(previewItems),
					"success": successCount,
					"failed":  failedCount,
				},
				"items":   previewItems,
				"message": "",
			},
		})
		return
	}

	if background {
		bgCtx := context.WithoutCancel(r.Context())
		go func() {
			_, _, _ = d.executeV2ManualPlans(bgCtx, claims.Username, plans)
		}()
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: fmt.Sprintf("已加入后台整理队列（共 %d 个文件）", len(plans)),
			Data: map[string]any{
				"total":      len(plans),
				"background": true,
			},
		})
		return
	}

	succeeded, failed, firstErr := d.executeV2ManualPlans(r.Context(), claims.Username, plans)
	if succeeded == 0 && failed > 0 {
		msg := "整理失败"
		if firstErr != "" {
			msg = "整理失败：" + firstErr
		}
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: msg,
			Data: map[string]any{
				"total":   len(plans),
				"success": succeeded,
				"failed":  failed,
			},
		})
		return
	}
	msg := "整理完成"
	if failed > 0 {
		msg = fmt.Sprintf("整理完成：成功 %d 个，失败 %d 个（%s）", succeeded, failed, firstErr)
	}
	data := map[string]any{
		"total":   len(plans),
		"success": succeeded,
		"failed":  failed,
	}
	if len(plans) == 1 {
		data["source_path"] = plans[0].source
		data["target_path"] = plans[0].target
		data["storage"] = plans[0].srcStorage
		data["target_storage"] = plans[0].dstStorage
		data["mode"] = plans[0].mode
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: msg,
		Data:    data,
	})
}

func (d Dependencies) buildV2ManualTransferPlans(ctx context.Context, req v2ManualTransferRequest) ([]plannedManualItem, error) {
	items := collectRequestedFileItems(req.FileItem, req.FileItems)

	var historyEntry *database.TransferHistoryEntry
	if req.LogID > 0 && d.Store != nil {
		if entry, ok := d.lookupTransferHistoryByID(ctx, req.LogID); ok {
			historyEntry = &entry
			if len(items) == 0 && strings.TrimSpace(entry.SourcePath) != "" {
				items = append(items, storage.Item{
					Storage: "local",
					Type:    "file",
					Path:    strings.TrimSpace(entry.SourcePath),
					Name:    path.Base(strings.ReplaceAll(strings.TrimSpace(entry.SourcePath), `\`, "/")),
				})
			}
		}
	}
	if len(items) == 0 {
		return nil, errors.New("未选择需要整理的文件或目录")
	}

	directories := d.loadConfiguredDirectories(ctx)
	templates := d.namingTemplates()
	minBytes := int64(req.MinFilesize * 1024 * 1024)

	// 展开目录为具体待整理文件列表。
	type expandedFile struct {
		storageName string
		filePath    string
	}
	expanded := make([]expandedFile, 0, len(items))
	seen := make(map[string]struct{})
	for _, item := range items {
		st := strings.TrimSpace(item.Storage)
		if st == "" {
			st = strings.TrimSpace(req.Storage)
		}
		if st == "" {
			st = "local"
		}
		itemPath := strings.TrimSpace(item.Path)
		if itemPath == "" {
			continue
		}
		if strings.EqualFold(st, "local") {
			resolved := resolveLocalManualPath(itemPath)
			info, statErr := os.Stat(resolved)
			if statErr == nil && info.IsDir() {
				_ = filepath.WalkDir(resolved, func(walkPath string, entry fs.DirEntry, wErr error) error {
					if wErr != nil || entry.IsDir() {
						return nil
					}
					if strings.HasPrefix(entry.Name(), ".") || !organization.IsVideoFilename(entry.Name()) {
						return nil
					}
					if minBytes > 0 {
						if fi, iErr := entry.Info(); iErr == nil && fi.Size() < minBytes {
							return nil
						}
					}
					key := st + ":" + walkPath
					if _, dup := seen[key]; !dup {
						seen[key] = struct{}{}
						expanded = append(expanded, expandedFile{storageName: st, filePath: walkPath})
					}
					return nil
				})
				continue
			}
			key := st + ":" + resolved
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				expanded = append(expanded, expandedFile{storageName: st, filePath: resolved})
			}
			continue
		}

		// 远端存储（如 u115 / alipan / smb / alist）：目录递归展开。
		if strings.EqualFold(strings.TrimSpace(item.Type), "dir") && d.storageProvider() != nil {
			d.walkRemoteFiles(ctx, st, itemPath, minBytes, 0, func(remotePath string) {
				key := st + ":" + remotePath
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					expanded = append(expanded, expandedFile{storageName: st, filePath: remotePath})
				}
			})
			continue
		}
		key := st + ":" + itemPath
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			expanded = append(expanded, expandedFile{storageName: st, filePath: itemPath})
		}
	}
	if len(expanded) == 0 {
		return nil, errors.New("所选目录中未找到符合条件的视频文件")
	}

	// 解析显式媒体标识（media_id / tmdbid / doubanid）并在请求内缓存元数据查询。
	explicitMediaType := strings.TrimSpace(req.TypeName)
	if explicitMediaType == "" {
		explicitMediaType = strings.TrimSpace(req.MediaType)
	}
	if explicitMediaType == "" && historyEntry != nil {
		explicitMediaType = strings.TrimSpace(historyEntry.MediaType)
	}
	mediaSource := strings.ToLower(strings.TrimSpace(req.MediaSource))
	mediaIDStr := anyToTrimmedString(req.MediaID)
	if mediaIDStr == "" {
		mediaIDStr = anyToTrimmedString(req.TMDBID)
		if mediaIDStr != "" && mediaSource == "" {
			mediaSource = "themoviedb"
		}
	}
	if mediaIDStr == "" && strings.TrimSpace(req.DoubanID) != "" {
		mediaIDStr = strings.TrimSpace(req.DoubanID)
		if mediaSource == "" {
			mediaSource = "douban"
		}
	}
	if mediaIDStr == "" && historyEntry != nil && strings.TrimSpace(historyEntry.MediaID) != "" {
		mediaIDStr = strings.TrimSpace(historyEntry.MediaID)
		if mediaSource == "" {
			mediaSource = strings.ToLower(strings.TrimSpace(historyEntry.MediaSource))
		}
	}
	if mediaSource == "" {
		mediaSource = "themoviedb"
	}

	var resolvedMeta *metadata.Media
	if mediaIDStr != "" && d.Metadata != nil {
		if m, ok := d.lookupManualMetadata(ctx, mediaSource, mediaIDStr, explicitMediaType); ok {
			resolvedMeta = &m
		}
	}
	tmdbIDInt := 0
	if mediaSource == "themoviedb" {
		if parsed, err := strconv.Atoi(mediaIDStr); err == nil && parsed > 0 {
			tmdbIDInt = parsed
		}
	}
	offsetInt := parseEpisodeOffset(req.EpisodeOffset)

	plans := make([]plannedManualItem, 0, len(expanded))
	for _, file := range expanded {
		rule, hasRule := matchDirectoryForManualTransfer(file.storageName, file.filePath, explicitMediaType, directories)

		dstStorage := strings.TrimSpace(req.TargetStorage)
		if dstStorage == "" && hasRule && rule.LibraryStorage != nil {
			dstStorage = strings.TrimSpace(*rule.LibraryStorage)
		}
		if dstStorage == "" {
			dstStorage = file.storageName
		}

		targetRoot := strings.TrimSpace(req.TargetPath)
		if targetRoot == "" && hasRule && rule.LibraryPath != nil {
			targetRoot = strings.TrimSpace(*rule.LibraryPath)
		}
		if targetRoot == "" && historyEntry != nil && strings.TrimSpace(historyEntry.TargetPath) != "" {
			targetRoot = path.Dir(strings.ReplaceAll(strings.TrimSpace(historyEntry.TargetPath), `\`, "/"))
		}

		modeStr := strings.ToLower(strings.TrimSpace(req.TransferType))
		if modeStr == "" && hasRule && rule.TransferType != nil {
			modeStr = strings.ToLower(strings.TrimSpace(*rule.TransferType))
		}
		if modeStr == "" {
			modeStr = "move"
		}

		overwriteMode := strings.ToLower(strings.TrimSpace(req.OverwriteMode))
		if overwriteMode == "" && hasRule && rule.OverwriteMode != nil {
			overwriteMode = strings.ToLower(strings.TrimSpace(*rule.OverwriteMode))
		}
		if overwriteMode == "" {
			overwriteMode = "size"
		}

		libTypeFolder := false
		if req.LibraryTypeFolder != nil {
			libTypeFolder = *req.LibraryTypeFolder
		} else if hasRule && rule.LibraryTypeFolder != nil {
			libTypeFolder = *rule.LibraryTypeFolder
		}
		libCategoryFolder := false
		if req.LibraryCategoryFolder != nil {
			libCategoryFolder = *req.LibraryCategoryFolder
		} else if hasRule && rule.LibraryCategoryFolder != nil {
			libCategoryFolder = *rule.LibraryCategoryFolder
		}
		scrape := false
		if req.Scrape != nil {
			scrape = *req.Scrape
		} else if hasRule && rule.Scraping != nil {
			scrape = *rule.Scraping
		}
		refreshMS := true
		if req.RefreshMediaServer != nil {
			refreshMS = *req.RefreshMediaServer
		}

		parsed := media.Parse(path.Base(strings.ReplaceAll(file.filePath, `\`, "/")), media.Options{})
		itemMediaType := explicitMediaType
		if itemMediaType == "" && resolvedMeta != nil && strings.TrimSpace(resolvedMeta.Type) != "" {
			itemMediaType = normalizeV2MediaTypeLabel(resolvedMeta.Type)
		}
		if itemMediaType == "" {
			itemMediaType = string(parsed.Type)
		}
		title := parsed.Name()
		year := parsed.Year
		if resolvedMeta != nil {
			if strings.TrimSpace(resolvedMeta.Title) != "" {
				title = strings.TrimSpace(resolvedMeta.Title)
			}
			if resolvedMeta.Year > 0 {
				year = strconv.Itoa(resolvedMeta.Year)
			}
		} else if historyEntry != nil && strings.TrimSpace(historyEntry.TitleYear) != "" && title == "" {
			ht, hy := splitTitleYear(historyEntry.TitleYear)
			if ht != "" {
				title = ht
			}
			if year == "" && hy != "" {
				year = hy
			}
		}

		season := parsed.BeginSeason
		if req.Season != nil && *req.Season >= 0 {
			season = *req.Season
		}
		parsedEpisodes, _ := parsed.EpisodeList()
		episodes := make([]int, 0, len(parsedEpisodes))
		for _, ep := range parsedEpisodes {
			adjusted := ep + offsetInt
			if adjusted > 0 {
				episodes = append(episodes, adjusted)
			}
		}
		category := ""
		if hasRule && rule.MediaCategory != nil {
			category = strings.TrimSpace(*rule.MediaCategory)
		}

		plan := plannedManualItem{
			srcStorage:         file.storageName,
			dstStorage:         dstStorage,
			source:             file.filePath,
			mode:               modeStr,
			overwriteMode:      overwriteMode,
			scrape:             scrape,
			refreshMediaServer: refreshMS,
			mediaType:          itemMediaType,
			title:              title,
			tmdbID:             tmdbIDInt,
		}
		if targetRoot == "" {
			plan.planErr = "未配置目标媒体库目录，请在设定→目录中配置或手动指定目标路径"
			plans = append(plans, plan)
			continue
		}

		rel, renderErr := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath: file.filePath,
			MediaType:  itemMediaType,
			Title:      title,
			Year:       year,
			Category:   category,
			Season:     season,
			Episodes:   episodes,
			TMDBID:     mediaIDStr,
		}, templates)
		if renderErr != nil {
			plan.planErr = "计算目标路径失败：" + renderErr.Error()
			plans = append(plans, plan)
			continue
		}

		prefix := make([]string, 0, 2)
		if libTypeFolder && itemMediaType != "" && itemMediaType != string(media.TypeUnknown) {
			prefix = append(prefix, itemMediaType)
		}
		if libCategoryFolder && category != "" {
			prefix = append(prefix, category)
		}
		if len(prefix) > 0 {
			rel = path.Join(append(prefix, rel)...)
		}

		if strings.EqualFold(dstStorage, "local") {
			plan.target = filepath.Clean(filepath.Join(targetRoot, filepath.FromSlash(rel)))
		} else {
			plan.target = path.Join(strings.TrimRight(strings.ReplaceAll(targetRoot, `\`, "/"), "/"), rel)
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func (d Dependencies) executeV2ManualPlans(
	ctx context.Context,
	username string,
	plans []plannedManualItem,
) (succeeded int, failed int, firstErr string) {
	shouldRefreshMS := false
	for _, p := range plans {
		if p.planErr != "" {
			failed++
			if firstErr == "" {
				firstErr = p.planErr
			}
			continue
		}
		err := d.executeSingleManualPlan(ctx, p)
		if err != nil {
			failed++
			if firstErr == "" {
				firstErr = err.Error()
			}
			if d.Store != nil {
				_ = d.Store.RecordFailedOrganization(ctx, p.source, p.target, p.mode, err.Error())
			}
			continue
		}
		succeeded++
		if d.Store != nil {
			_ = d.Store.RecordManualOrganizationWithMode(ctx, p.source, p.target, p.mode)
		}
		scraped := false
		if p.scrape && d.Scraper != nil && strings.EqualFold(p.dstStorage, "local") {
			if _, _, serr := d.scrapeLocalPath(ctx, p.target, false, p.mediaType, p.tmdbID); serr == nil {
				scraped = true
			}
		}
		if p.refreshMediaServer {
			shouldRefreshMS = true
		}
		if d.PublishEvent != nil {
			d.PublishEvent("organization.completed", username, map[string]any{
				"source":         "manual_transfer",
				"source_path":    p.source,
				"target_path":    p.target,
				"storage":        p.srcStorage,
				"target_storage": p.dstStorage,
				"mode":           p.mode,
				"scraped":        scraped,
			})
		}
	}
	if succeeded > 0 && shouldRefreshMS && d.MediaServerRefresher != nil {
		_ = d.MediaServerRefresher.RefreshAllMediaServers(ctx)
	}
	return succeeded, failed, firstErr
}

func (d Dependencies) executeSingleManualPlan(ctx context.Context, p plannedManualItem) error {
	if !strings.EqualFold(p.srcStorage, p.dstStorage) {
		return d.executeCrossStorageTransfer(ctx, p.srcStorage, p.dstStorage, p.source, p.target, p.mode)
	}
	if strings.EqualFold(p.srcStorage, "local") {
		orgMode, ok := parseManualTransferMode(p.mode)
		if !ok {
			return fmt.Errorf("不支持的本地整理方式: %s", p.mode)
		}
		size, sum, fpErr := organizer.FingerprintFile(ctx, p.source)
		if fpErr != nil {
			return fpErr
		}
		plan, planErr := organizer.BuildPlan(filepath.Dir(p.target), []organizer.Operation{{
			Source:         p.source,
			Target:         p.target,
			Mode:           orgMode,
			OverwriteMode:  p.overwriteMode,
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}})
		if planErr != nil {
			return planErr
		}
		taskCtx, cancel := context.WithCancel(ctx)
		taskID := d.TransferTracker.Start(p.source, p.target, p.srcStorage, p.dstStorage, string(orgMode), size, cancel)
		defer func() {
			cancel()
			d.TransferTracker.Finish(taskID)
		}()
		if execErr := organizer.ExecuteWithinSourceRoot(taskCtx, filepath.Dir(p.source), plan); execErr != nil {
			return execErr
		}
		d.TransferTracker.UpdateBytes(taskID, size)
		return nil
	}

	// 同远端存储（例如 u115→u115 / alipan→alipan）：优先使用 FileTransferer.Move / Copy。
	provider := d.storageProvider()
	if provider == nil {
		return errors.New("未配置存储，无法手动整理")
	}
	if transferer, ok := provider.(storage.FileTransferer); ok {
		var (
			done bool
			err  error
		)
		if strings.EqualFold(p.mode, "copy") {
			done, err = transferer.Copy(ctx, p.srcStorage, p.source, p.target)
		} else {
			done, err = transferer.Move(ctx, p.srcStorage, p.source, p.target)
		}
		if err != nil {
			return err
		}
		if !done {
			return errors.New("存储未执行该操作")
		}
		return nil
	}
	done, err := provider.Rename(ctx, p.srcStorage, p.source, p.target, false)
	if err != nil {
		return err
	}
	if !done {
		return errors.New("存储未执行该操作")
	}
	return nil
}

func (d Dependencies) walkRemoteFiles(
	ctx context.Context,
	storageName, dirPath string,
	minBytes int64,
	depth int,
	visit func(string),
) {
	if depth > 8 || ctx.Err() != nil {
		return
	}
	provider := d.storageProvider()
	if provider == nil {
		return
	}
	entries, err := provider.List(ctx, storageName, dirPath, "name", "")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.Type == "dir" {
			if strings.HasPrefix(entry.Name, ".") {
				continue
			}
			d.walkRemoteFiles(ctx, storageName, entry.Path, minBytes, depth+1, visit)
			continue
		}
		if strings.HasPrefix(entry.Name, ".") || !organization.IsVideoFilename(entry.Name) {
			continue
		}
		if minBytes > 0 && entry.Size != nil && *entry.Size < minBytes {
			continue
		}
		visit(entry.Path)
	}
}

func (d Dependencies) loadConfiguredDirectories(ctx context.Context) []downloadconfig.Directory {
	if d.Store == nil {
		return nil
	}
	var dirs []downloadconfig.Directory
	if found, err := d.Store.GetSetting(ctx, "Directories", &dirs); err == nil && found {
		return dirs
	}
	return nil
}

func (d Dependencies) lookupTransferHistoryByID(ctx context.Context, logID int64) (database.TransferHistoryEntry, bool) {
	if d.Store == nil || logID <= 0 {
		return database.TransferHistoryEntry{}, false
	}
	entries, err := d.Store.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 500})
	if err != nil {
		return database.TransferHistoryEntry{}, false
	}
	for idx, entry := range entries {
		if entry.Failed && entry.FileID == logID {
			return entry, true
		}
		if int64(idx+1) == logID {
			return entry, true
		}
	}
	return database.TransferHistoryEntry{}, false
}

func (d Dependencies) lookupManualMetadata(ctx context.Context, source, mediaID, mediaType string) (metadata.Media, bool) {
	if d.Metadata == nil || mediaID == "" {
		return metadata.Media{}, false
	}
	var ids []string
	if strings.Contains(mediaID, ":") {
		ids = []string{mediaID}
	} else {
		switch strings.ToLower(strings.TrimSpace(mediaType)) {
		case "电影", "movie":
			ids = []string{"movie:" + mediaID, mediaID}
		case "电视剧", "tv", "series":
			ids = []string{"tv:" + mediaID, mediaID}
		default:
			ids = []string{"movie:" + mediaID, "tv:" + mediaID, mediaID}
		}
	}
	for _, id := range ids {
		if item, err := d.Metadata.Detail(ctx, source, id); err == nil && item.Title != "" {
			return item, true
		}
	}
	return metadata.Media{}, false
}

func matchDirectoryForManualTransfer(
	srcStorage, srcPath, mediaType string,
	dirs []downloadconfig.Directory,
) (downloadconfig.Directory, bool) {
	normSrc := normalizeComparePath(srcPath)
	bestIdx := -1
	bestScore := -1
	for i, dir := range dirs {
		if dir.LibraryPath == nil || strings.TrimSpace(*dir.LibraryPath) == "" {
			continue
		}
		score := 0
		dirStorage := ""
		if dir.Storage != nil {
			dirStorage = strings.TrimSpace(*dir.Storage)
		}
		if dirStorage == "" {
			dirStorage = "local"
		}
		if strings.EqualFold(dirStorage, srcStorage) {
			score += 10
		}
		downPath := ""
		if dir.DownloadPath != nil {
			downPath = *dir.DownloadPath
		}
		normDown := normalizeComparePath(downPath)
		if normDown != "" && (normSrc == normDown || strings.HasPrefix(normSrc, strings.TrimRight(normDown, "/")+"/")) {
			score += 100 + len(normDown)
		}
		if dir.MediaType != nil && strings.TrimSpace(*dir.MediaType) != "" && mediaType != "" {
			if strings.EqualFold(strings.TrimSpace(*dir.MediaType), mediaType) {
				score += 30
			}
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return dirs[bestIdx], true
	}
	return downloadconfig.Directory{}, false
}

func collectRequestedFileItems(single *storage.Item, list []storage.Item) []storage.Item {
	out := make([]storage.Item, 0, len(list)+1)
	if len(list) > 0 {
		for _, item := range list {
			if strings.TrimSpace(item.Path) != "" {
				out = append(out, item)
			}
		}
	}
	if single != nil && strings.TrimSpace(single.Path) != "" {
		dup := false
		for _, existing := range out {
			if existing.Path == single.Path && existing.Storage == single.Storage {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, *single)
		}
	}
	return out
}

func resolveLocalManualPath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	if _, err := os.Stat(cleaned); err == nil {
		return cleaned
	}
	if !strings.HasPrefix(cleaned, "/") && !filepath.IsAbs(cleaned) {
		prefixed := "/" + strings.TrimLeft(cleaned, "/")
		if _, err := os.Stat(prefixed); err == nil {
			return prefixed
		}
	}
	return cleaned
}

func normalizeComparePath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if s == "" {
		return ""
	}
	return strings.TrimRight(s, "/")
}

func normalizeV2MediaTypeLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影":
		return "电影"
	case "tv", "series", "电视剧":
		return "电视剧"
	default:
		return strings.TrimSpace(raw)
	}
}

func parseEpisodeOffset(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	// 支持 "+2" / "-1" / "EP+2" / "EP-1" 常见偏移写法。
	raw = strings.TrimPrefix(strings.ToUpper(raw), "EP")
	raw = strings.TrimSpace(raw)
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return v
}
