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
	"regexp"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

type v2ManualFileItem struct {
	Type         dtFlexString  `json:"type"`
	Name         dtFlexString  `json:"name"`
	Basename     dtFlexString  `json:"basename"`
	Extension    dtFlexString  `json:"extension"`
	Size         dtFlexInt64   `json:"size"`
	ModifyTime   dtFlexFloat64 `json:"modify_time"`
	FileID       dtFlexString  `json:"fileid"`
	ParentFileID dtFlexString  `json:"parent_fileid"`
	Thumbnail    dtFlexString  `json:"thumbnail"`
	Path         dtFlexString  `json:"path"`
	Storage      dtFlexString  `json:"storage"`
}

func (f v2ManualFileItem) toStorageItem() storage.Item {
	var szPtr *int64
	if f.Size > 0 {
		v := int64(f.Size)
		szPtr = &v
	}
	var mtPtr *float64
	if f.ModifyTime > 0 {
		v := float64(f.ModifyTime)
		mtPtr = &v
	}
	return storage.Item{
		Type:         string(f.Type),
		Name:         string(f.Name),
		Basename:     string(f.Basename),
		Extension:    string(f.Extension),
		Size:         szPtr,
		ModifyTime:   mtPtr,
		FileID:       string(f.FileID),
		ParentFileID: string(f.ParentFileID),
		Thumbnail:    string(f.Thumbnail),
		Path:         string(f.Path),
		Storage:      string(f.Storage),
	}
}

type v2ManualTransferRequest struct {
	// V2 ReorganizeDialog fields
	FileItem              *v2ManualFileItem  `json:"fileitem"`
	FileItems             []v2ManualFileItem `json:"fileitems"`
	LogID                 dtFlexInt64        `json:"logid"`
	TargetStorage         dtFlexString       `json:"target_storage"`
	TargetPath            dtFlexString       `json:"target_path"`
	TransferType          dtFlexString       `json:"transfer_type"`
	TypeName              dtFlexString       `json:"type_name"`
	MediaType             dtFlexString       `json:"media_type"`
	MediaSource           dtFlexString       `json:"media_source"`
	MediaID               any                `json:"media_id"`
	TMDBID                any                `json:"tmdbid"`
	DoubanID              dtFlexString       `json:"doubanid"`
	Season                dtFlexOptInt       `json:"season"`
	EpisodeFormat         dtFlexString       `json:"episode_format"`
	EpisodeDetail         dtFlexString       `json:"episode_detail"`
	EpisodePart           dtFlexString       `json:"episode_part"`
	EpisodeOffset         dtFlexString       `json:"episode_offset"`
	EpisodeGroup          dtFlexString       `json:"episode_group"`
	MinFilesize           dtFlexFloat64      `json:"min_filesize"`
	Scrape                dtFlexOptBool      `json:"scrape"`
	RefreshMediaServer    dtFlexOptBool      `json:"refresh_mediaserver"`
	LibraryTypeFolder     dtFlexOptBool      `json:"library_type_folder"`
	LibraryCategoryFolder dtFlexOptBool      `json:"library_category_folder"`
	OverwriteMode         dtFlexString       `json:"overwrite_mode"`
	FromHistory           dtFlexBool         `json:"from_history"`
	Reorganize            dtFlexBool         `json:"reorganize"`
	Preview               dtFlexBool         `json:"preview"`

	// Legacy single-file API fields
	SourcePath dtFlexString `json:"source_path"`
	Storage    dtFlexString `json:"storage"`
}

func (req v2ManualTransferRequest) isV2DialogRequest() bool {
	if req.LogID > 0 || len(req.FileItems) > 0 || bool(req.Preview) {
		return true
	}
	if req.FileItem != nil && (strings.TrimSpace(string(req.FileItem.Path)) != "" || strings.TrimSpace(string(req.FileItem.Name)) != "" || strings.TrimSpace(string(req.FileItem.Storage)) != "") {
		return true
	}
	return false
}

type v2ManualHistoryRequest struct {
	FileItem  *v2ManualFileItem  `json:"fileitem"`
	FileItems []v2ManualFileItem `json:"fileitems"`
	LogID     dtFlexInt64        `json:"logid"`
	LogIDs    []dtFlexInt64      `json:"logids"`
}

type v2ManualTargetPathRequest struct {
	FileItem      *v2ManualFileItem  `json:"fileitem"`
	FileItems     []v2ManualFileItem `json:"fileitems"`
	LogID         dtFlexInt64        `json:"logid"`
	LogIDs        []dtFlexInt64      `json:"logids"`
	TargetStorage dtFlexString       `json:"target_storage"`
}

type v2PreviewItem struct {
	Source       string `json:"source"`
	Target       string `json:"target"`
	Success      bool   `json:"success"`
	Message      string `json:"message"`
	Type         string `json:"type,omitempty"`
	Title        string `json:"title,omitempty"`
	Season       *int   `json:"season,omitempty"`
	Episode      string `json:"episode,omitempty"`
	TargetExists bool   `json:"target_exists,omitempty"`
	TargetSize   int64  `json:"target_size,omitempty"`
	TargetMtime  int64  `json:"target_mtime,omitempty"`
	TargetMeta   string `json:"target_meta,omitempty"`
}

type plannedManualItem struct {
	srcStorage         string
	dstStorage         string
	source             string
	target             string
	mode               string
	overwriteMode      string
	isBluRay           bool
	scrape             bool
	refreshMediaServer bool
	mediaType          string
	title              string
	year               string
	poster             string
	mediaSource        string
	mediaID            string
	season             int
	episodes           []int
	tmdbID             int
	planErr            string
}

func (d Dependencies) resolveV2ManualSourceFileItems(
	ctx context.Context,
	fileItem *v2ManualFileItem,
	fileItems []v2ManualFileItem,
	logID dtFlexInt64,
	logIDs []dtFlexInt64,
) ([]storage.Item, string) {
	if len(logIDs) > 0 {
		out := make([]storage.Item, 0, len(logIDs))
		for _, rawID := range logIDs {
			id := int64(rawID)
			entry, ok := d.lookupTransferHistoryByID(ctx, id)
			if !ok {
				return nil, fmt.Sprintf("整理记录不存在，ID：%d", id)
			}
			rawPath := entry.SourcePath
			if !entry.Failed && strings.Contains(strings.ToLower(entry.Mode), "move") && strings.TrimSpace(entry.TargetPath) != "" {
				rawPath = entry.TargetPath
			}
			st, cleanPath := splitTransferStorageAndPath(rawPath)
			if cleanPath != "" {
				out = append(out, storage.Item{
					Storage: st,
					Type:    "file",
					Path:    cleanPath,
					Name:    path.Base(strings.ReplaceAll(cleanPath, `\`, "/")),
				})
			}
		}
		return out, ""
	}
	if logID > 0 {
		id := int64(logID)
		entry, ok := d.lookupTransferHistoryByID(ctx, id)
		if !ok {
			return nil, fmt.Sprintf("整理记录不存在，ID：%d", id)
		}
		rawPath := entry.SourcePath
		if !entry.Failed && strings.Contains(strings.ToLower(entry.Mode), "move") && strings.TrimSpace(entry.TargetPath) != "" {
			rawPath = entry.TargetPath
		}
		st, cleanPath := splitTransferStorageAndPath(rawPath)
		if cleanPath == "" {
			return nil, ""
		}
		return []storage.Item{{
			Storage: st,
			Type:    "file",
			Path:    cleanPath,
			Name:    path.Base(strings.ReplaceAll(cleanPath, `\`, "/")),
		}}, ""
	}
	return collectRequestedFileItems(fileItem, fileItems), ""
}

func emptyV2ManualTargetPathData() map[string]any {
	return map[string]any{
		"target_storage":          nil,
		"target_path":             nil,
		"transfer_type":           nil,
		"scrape":                  false,
		"library_type_folder":     false,
		"library_category_folder": false,
	}
}

func (d Dependencies) handleV2ManualTransferTargetPath(w http.ResponseWriter, r *http.Request, req v2ManualTargetPathRequest) {
	items, errMsg := d.resolveV2ManualSourceFileItems(r.Context(), req.FileItem, req.FileItems, req.LogID, req.LogIDs)
	if errMsg != "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: errMsg})
		return
	}
	dirs := d.loadConfiguredDirectories(r.Context())
	targetStorage := strings.TrimSpace(string(req.TargetStorage))
	matched := make([]downloadconfig.Directory, 0, len(items))
	for _, item := range items {
		srcStorage := strings.TrimSpace(item.Storage)
		if srcStorage == "" {
			srcStorage = "local"
		}
		if strings.TrimSpace(item.Path) != "" && !d.ensureManageStoragePath(w, r, srcStorage, item.Path) {
			return
		}
		dir, ok := matchV2DirectoryForTargetPath(srcStorage, item.Path, targetStorage, dirs)
		if !ok || dir.LibraryPath == nil || strings.TrimSpace(*dir.LibraryPath) == "" {
			writeJSON(w, http.StatusOK, Response{Success: true, Data: emptyV2ManualTargetPathData()})
			return
		}
		matched = append(matched, dir)
	}
	if len(matched) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: true, Data: emptyV2ManualTargetPathData()})
		return
	}
	first := matched[0]
	firstLibSt := "local"
	if first.LibraryStorage != nil && strings.TrimSpace(*first.LibraryStorage) != "" {
		firstLibSt = strings.TrimSpace(*first.LibraryStorage)
	}
	firstLibPath := normalizeComparePath(*first.LibraryPath)
	for _, dir := range matched[1:] {
		libSt := "local"
		if dir.LibraryStorage != nil && strings.TrimSpace(*dir.LibraryStorage) != "" {
			libSt = strings.TrimSpace(*dir.LibraryStorage)
		}
		libPath := ""
		if dir.LibraryPath != nil {
			libPath = normalizeComparePath(*dir.LibraryPath)
		}
		if !strings.EqualFold(libSt, firstLibSt) || libPath != firstLibPath {
			writeJSON(w, http.StatusOK, Response{Success: true, Data: emptyV2ManualTargetPathData()})
			return
		}
	}
	var transferType any
	if first.TransferType != nil && strings.TrimSpace(*first.TransferType) != "" {
		transferType = strings.TrimSpace(*first.TransferType)
	}
	scrape := first.Scraping != nil && *first.Scraping
	typeFolder := first.LibraryTypeFolder != nil && *first.LibraryTypeFolder
	catFolder := first.LibraryCategoryFolder != nil && *first.LibraryCategoryFolder
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data: map[string]any{
			"target_storage":          firstLibSt,
			"target_path":             strings.TrimSpace(*first.LibraryPath),
			"transfer_type":           transferType,
			"scrape":                  scrape,
			"library_type_folder":     typeFolder,
			"library_category_folder": catFolder,
		},
	})
}

func matchV2DirectoryForTargetPath(
	srcStorage, srcPath, targetStorage string,
	dirs []downloadconfig.Directory,
) (downloadconfig.Directory, bool) {
	if len(dirs) == 0 {
		return downloadconfig.Directory{}, false
	}
	normSrc := normalizeComparePath(srcPath)
	relSrc := strings.TrimPrefix(normSrc, "/")

	// 对齐 V2 DirectoryHelper.get_dir：先筛出源路径归属的子目录配置，若无则回退到全部目录。
	matchingSrc := make([]downloadconfig.Directory, 0, len(dirs))
	for _, dir := range dirs {
		if dir.DownloadPath == nil || strings.TrimSpace(*dir.DownloadPath) == "" {
			continue
		}
		normDown := normalizeComparePath(*dir.DownloadPath)
		relDown := strings.TrimPrefix(normDown, "/")
		if normDown != "" && (normSrc == normDown ||
			strings.HasPrefix(normSrc, normDown+"/") ||
			(relDown != "" && (relSrc == relDown || strings.HasPrefix(relSrc, relDown+"/")))) {
			matchingSrc = append(matchingSrc, dir)
		}
	}
	candidates := dirs
	if len(matchingSrc) > 0 {
		candidates = matchingSrc
	}
	for _, dir := range candidates {
		// 对齐 V2 DirectoryHelper.get_dir: 未启用 monitor_type 的目录不参与整理目的路径匹配。
		if dir.MonitorType == nil || strings.TrimSpace(*dir.MonitorType) == "" {
			continue
		}
		dirStorage := "local"
		if dir.Storage != nil && strings.TrimSpace(*dir.Storage) != "" {
			dirStorage = strings.TrimSpace(*dir.Storage)
		}
		if srcStorage != "" && !strings.EqualFold(dirStorage, srcStorage) {
			continue
		}
		libStorage := "local"
		if dir.LibraryStorage != nil && strings.TrimSpace(*dir.LibraryStorage) != "" {
			libStorage = strings.TrimSpace(*dir.LibraryStorage)
		}
		if targetStorage != "" && !strings.EqualFold(libStorage, targetStorage) {
			continue
		}
		return dir, true
	}
	return downloadconfig.Directory{}, false
}

func (d Dependencies) handleV2ManualTransferHistory(w http.ResponseWriter, r *http.Request, req v2ManualHistoryRequest) {
	items, errMsg := d.resolveV2ManualSourceFileItems(r.Context(), req.FileItem, req.FileItems, req.LogID, req.LogIDs)
	if errMsg != "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: errMsg})
		return
	}
	repo := d.transferHistoryRepo()
	if len(items) == 0 || repo == nil {
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data: map[string]any{
				"history_count": 0,
				"reorganize":    false,
			},
		})
		return
	}
	statusSuccess := true
	records, err := repo.ListTransferHistoryFiltered(r.Context(), database.TransferHistoryFilter{
		Status: &statusSuccess,
		Limit:  500,
	})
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
	hidden := d.loadTransferHistoryHidden(r.Context())
	count := 0
	for idx, rec := range records {
		if rec.Failed {
			continue
		}
		id := transferHistoryStableID(rec, idx+1)
		histItem := newTransferHistoryItemInLocation(rec, id, d.Config.Location)
		if isTransferEntryHidden(rec, histItem, hidden) {
			continue
		}
		_, recClean := splitTransferStorageAndPath(rec.SourcePath)
		src := strings.TrimPrefix(normalizeComparePath(recClean), "/")
		if src == "" {
			continue
		}
		for _, item := range items {
			p := strings.TrimPrefix(normalizeComparePath(item.Path), "/")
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

	if !d.isRequestSuperuser(r) {
		for _, item := range collectRequestedFileItems(req.FileItem, req.FileItems) {
			st := strings.TrimSpace(item.Storage)
			if st == "" {
				st = strings.TrimSpace(string(req.Storage))
			}
			if st == "" {
				st = "local"
			}
			if p := strings.TrimSpace(item.Path); p != "" {
				if !d.ensureManageStoragePath(w, r, st, p) {
					return
				}
			}
		}
		if tp := strings.TrimSpace(string(req.TargetPath)); tp != "" {
			dstSt := strings.TrimSpace(string(req.TargetStorage))
			if dstSt == "" {
				dstSt = "local"
			}
			if !d.ensureManageStoragePath(w, r, dstSt, tp) {
				return
			}
		}
	}

	plans, err := d.buildV2ManualTransferPlans(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	if len(plans) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未找到可整理的媒体文件"})
		return
	}
	if !d.isRequestSuperuser(r) {
		for _, p := range plans {
			if strings.TrimSpace(p.source) != "" && !d.ensureManageStoragePath(w, r, p.srcStorage, p.source) {
				return
			}
			if strings.TrimSpace(p.target) != "" && !d.ensureManageStoragePath(w, r, p.dstStorage, p.target) {
				return
			}
		}
	}

	// 预览模式：只返回计划目标路径与成败汇总，不执行任何文件副作用。
	if bool(req.Preview) {
		previewItems := make([]v2PreviewItem, 0, len(plans))
		successCount, failedCount := 0, 0
		for _, p := range plans {
			ok := p.planErr == "" && p.target != ""
			if ok {
				successCount++
			} else {
				failedCount++
			}
			var seasonPtr *int
			if p.season > 0 {
				sv := p.season
				seasonPtr = &sv
			}
			item := v2PreviewItem{
				Source:  p.source,
				Target:  p.target,
				Success: ok,
				Message: p.planErr,
				Type:    p.mediaType,
				Title:   p.title,
				Season:  seasonPtr,
				Episode: formatPreviewEpisodes(p.episodes),
			}
			if ok && strings.TrimSpace(p.target) != "" && (p.dstStorage == "" || strings.EqualFold(p.dstStorage, "local")) {
				if st, statErr := os.Stat(p.target); statErr == nil && !st.IsDir() {
					item.TargetExists = true
					item.TargetSize = st.Size()
					item.TargetMtime = st.ModTime().Unix()
					parsedTarget := media.Parse(filepath.Base(p.target), media.Options{})
					parts := make([]string, 0, 3)
					if parsedTarget.Resolution != "" {
						parts = append(parts, parsedTarget.Resolution)
					}
					if parsedTarget.ResourceType != "" {
						parts = append(parts, parsedTarget.ResourceType)
					}
					if parsedTarget.VideoEncode != "" {
						parts = append(parts, parsedTarget.VideoEncode)
					}
					item.TargetMeta = strings.Join(parts, " · ")
				}
			}
			previewItems = append(previewItems, item)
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
	// 对齐 V2 app/api/endpoints/transfer.py:389-396：校验 type_name 合法性，非法媒体类型立即拒绝。
	rawTypeName := strings.TrimSpace(string(req.TypeName))
	if rawTypeName != "" {
		switch strings.ToLower(rawTypeName) {
		case "自动", "auto", "none", "电影", "movie", "电视剧", "tv", "series":
		default:
			return nil, fmt.Errorf("不支持的媒体类型：%s", rawTypeName)
		}
	}

	items := collectRequestedFileItems(req.FileItem, req.FileItems)

	var historyEntry *database.TransferHistoryEntry
	if req.LogID > 0 {
		entry, ok := d.lookupTransferHistoryByID(ctx, int64(req.LogID))
		if !ok {
			return nil, fmt.Errorf("整理记录不存在，ID：%d", int64(req.LogID))
		}
		historyEntry = &entry
		if len(items) == 0 && strings.TrimSpace(entry.SourcePath) != "" {
			histStorage, histCleanPath := splitTransferStorageAndPath(entry.SourcePath)
			if histCleanPath != "" {
				items = append(items, storage.Item{
					Storage: histStorage,
					Type:    "file",
					Path:    histCleanPath,
					Name:    path.Base(strings.ReplaceAll(histCleanPath, `\`, "/")),
				})
			}
		}
	}
	if len(items) == 0 {
		return nil, errors.New("未选择需要整理的文件或目录")
	}

	directories := d.loadConfiguredDirectories(ctx)
	excludeWords := LoadTransferExcludeWords(ctx, d.userConfigStore())
	templates := d.namingTemplates()
	minBytes := int64(float64(req.MinFilesize) * 1024 * 1024)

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
			st = strings.TrimSpace(string(req.Storage))
		}
		if st == "" {
			st = "local"
		}
		itemPath := strings.TrimSpace(item.Path)
		if itemPath == "" {
			continue
		}
		if strings.EqualFold(st, "local") {
			resolved := d.resolveLocalStoragePath(itemPath)
			info, statErr := os.Stat(resolved)
			if statErr == nil && info.IsDir() {
				if organization.IsBluRayDir(resolved) {
					key := st + ":" + resolved
					if _, dup := seen[key]; !dup {
						seen[key] = struct{}{}
						expanded = append(expanded, expandedFile{storageName: st, filePath: resolved})
					}
					continue
				}
				_ = filepath.WalkDir(resolved, func(walkPath string, entry fs.DirEntry, wErr error) error {
					if wErr != nil {
						return nil
					}
					if entry.IsDir() {
						if walkPath != resolved && organization.IsBluRayDir(walkPath) {
							key := st + ":" + walkPath
							if _, dup := seen[key]; !dup {
								seen[key] = struct{}{}
								expanded = append(expanded, expandedFile{storageName: st, filePath: walkPath})
							}
							return filepath.SkipDir
						}
						return nil
					}
					if strings.HasPrefix(entry.Name(), ".") || !organization.IsVideoFile(walkPath) {
						return nil
					}
					if media.MatchTransferExclude(walkPath, excludeWords) {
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
				if media.MatchTransferExclude(remotePath, excludeWords) {
					return
				}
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
	explicitMediaType := ""
	switch strings.ToLower(strings.TrimSpace(string(req.TypeName))) {
	case "", "自动", "auto", "none":
	default:
		explicitMediaType = normalizeV2MediaTypeLabel(string(req.TypeName))
	}
	if explicitMediaType == "" {
		explicitMediaType = normalizeV2MediaTypeLabel(string(req.MediaType))
	}
	if explicitMediaType == "" && historyEntry != nil {
		explicitMediaType = normalizeV2MediaTypeLabel(historyEntry.MediaType)
	}
	mediaSource := strings.ToLower(strings.TrimSpace(string(req.MediaSource)))
	if mediaSource == "tmdb" {
		mediaSource = "themoviedb"
	}
	mediaIDStr := anyToTrimmedString(req.MediaID)
	if mediaIDStr == "" {
		mediaIDStr = anyToTrimmedString(req.TMDBID)
		if mediaIDStr != "" && mediaSource == "" {
			mediaSource = "themoviedb"
		}
	}
	if mediaIDStr == "" && strings.TrimSpace(string(req.DoubanID)) != "" {
		mediaIDStr = strings.TrimSpace(string(req.DoubanID))
		if mediaSource == "" {
			mediaSource = "douban"
		}
	}
	if (mediaIDStr == "" || bool(req.FromHistory)) && historyEntry != nil && strings.TrimSpace(historyEntry.MediaID) != "" && mediaIDStr == "" {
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
	offsetInt := parseEpisodeOffset(string(req.EpisodeOffset))
	explicitEpisodes := parseExplicitEpisodeDetail(string(req.EpisodeDetail))
	epFormatRegex := compileEpisodeFormatRegex(string(req.EpisodeFormat))

	plans := make([]plannedManualItem, 0, len(expanded))
	for _, file := range expanded {
		rule, hasRule := matchDirectoryForManualTransfer(file.storageName, file.filePath, explicitMediaType, directories)

		dstStorage := strings.TrimSpace(string(req.TargetStorage))
		if dstStorage == "" && hasRule && rule.LibraryStorage != nil {
			dstStorage = strings.TrimSpace(*rule.LibraryStorage)
		}
		if dstStorage == "" && historyEntry != nil && strings.TrimSpace(historyEntry.TargetPath) != "" {
			histDstSt, _ := splitTransferStorageAndPath(historyEntry.TargetPath)
			if histDstSt != "" {
				dstStorage = histDstSt
			}
		}
		if dstStorage == "" {
			dstStorage = file.storageName
		}

		targetRoot := strings.TrimSpace(string(req.TargetPath))
		if targetRoot == "" && hasRule && rule.LibraryPath != nil {
			targetRoot = strings.TrimSpace(*rule.LibraryPath)
		}
		if targetRoot == "" && historyEntry != nil && strings.TrimSpace(historyEntry.TargetPath) != "" {
			_, histDstClean := splitTransferStorageAndPath(historyEntry.TargetPath)
			if histDstClean != "" {
				targetRoot = path.Dir(strings.ReplaceAll(histDstClean, `\`, "/"))
			}
		}

		modeStr := strings.ToLower(strings.TrimSpace(string(req.TransferType)))
		if modeStr == "" && hasRule && rule.TransferType != nil {
			modeStr = strings.ToLower(strings.TrimSpace(*rule.TransferType))
		}
		if modeStr == "" && historyEntry != nil && strings.TrimSpace(historyEntry.Mode) != "" {
			modeStr = strings.ToLower(strings.TrimSpace(historyEntry.Mode))
		}
		if modeStr == "" {
			modeStr = "move"
		}

		overwriteMode := strings.ToLower(strings.TrimSpace(string(req.OverwriteMode)))
		if overwriteMode == "" && hasRule && rule.OverwriteMode != nil {
			overwriteMode = strings.ToLower(strings.TrimSpace(*rule.OverwriteMode))
		}
		if overwriteMode == "" {
			overwriteMode = "size"
		}

		libTypeFolder := false
		if req.LibraryTypeFolder.Val != nil {
			libTypeFolder = *req.LibraryTypeFolder.Val
		} else if hasRule && rule.LibraryTypeFolder != nil {
			libTypeFolder = *rule.LibraryTypeFolder
		}
		libCategoryFolder := false
		if req.LibraryCategoryFolder.Val != nil {
			libCategoryFolder = *req.LibraryCategoryFolder.Val
		} else if hasRule && rule.LibraryCategoryFolder != nil {
			libCategoryFolder = *rule.LibraryCategoryFolder
		}
		scrape := false
		if req.Scrape.Val != nil {
			scrape = *req.Scrape.Val
		} else if hasRule && rule.Scraping != nil {
			scrape = *rule.Scraping
		}
		refreshMS := true
		if req.RefreshMediaServer.Val != nil {
			refreshMS = *req.RefreshMediaServer.Val
		}

		baseName := path.Base(strings.ReplaceAll(file.filePath, `\`, "/"))
		parsed := media.ParsePath(file.filePath, media.Options{})
		itemMediaType := explicitMediaType
		if itemMediaType == "" && resolvedMeta != nil && strings.TrimSpace(resolvedMeta.Type) != "" {
			itemMediaType = normalizeV2MediaTypeLabel(resolvedMeta.Type)
		}
		if itemMediaType == "" && parsed.Type != "" && parsed.Type != media.TypeUnknown {
			itemMediaType = normalizeV2MediaTypeLabel(string(parsed.Type))
		}
		title := parsed.Name()
		year := parsed.Year
		poster := ""
		if resolvedMeta != nil {
			if strings.TrimSpace(resolvedMeta.Title) != "" {
				title = strings.TrimSpace(resolvedMeta.Title)
			}
			if resolvedMeta.Year > 0 {
				year = strconv.Itoa(resolvedMeta.Year)
			}
			poster = strings.TrimSpace(resolvedMeta.PosterURL)
		} else if historyEntry != nil {
			if strings.TrimSpace(historyEntry.TitleYear) != "" && (title == "" || bool(req.FromHistory)) {
				ht, hy := splitTitleYear(historyEntry.TitleYear)
				if ht != "" {
					title = ht
				}
				if hy != "" {
					year = hy
				}
			}
			poster = strings.TrimSpace(historyEntry.PosterURL)
		}

		season := parsed.BeginSeason
		if req.Season.Val != nil && *req.Season.Val >= 0 {
			season = *req.Season.Val
		} else if bool(req.FromHistory) && historyEntry != nil && season == 0 {
			for _, fact := range historyEntry.FileFacts {
				if fact.Season > 0 {
					season = fact.Season
					break
				}
			}
		}

		var rawEpisodes []int
		if len(explicitEpisodes) > 0 && len(expanded) == 1 {
			rawEpisodes = explicitEpisodes
		} else if epFormatRegex != nil {
			if extracted := extractEpisodesWithRegex(baseName, epFormatRegex); len(extracted) > 0 {
				rawEpisodes = extracted
			}
		}
		if len(rawEpisodes) == 0 {
			rawEpisodes, _ = parsed.EpisodeList()
		}
		if len(rawEpisodes) == 0 && bool(req.FromHistory) && historyEntry != nil && len(expanded) == 1 {
			for _, fact := range historyEntry.FileFacts {
				if len(fact.Episodes) > 0 {
					rawEpisodes = append(rawEpisodes, fact.Episodes...)
					break
				}
			}
		}
		episodes := make([]int, 0, len(rawEpisodes))
		for _, ep := range rawEpisodes {
			adjusted := ep + offsetInt
			if adjusted > 0 {
				episodes = append(episodes, adjusted)
			}
		}
		if (season > 0 || len(episodes) > 0) && itemMediaType == "" {
			itemMediaType = "电视剧"
		}
		category := ""
		if hasRule && rule.MediaCategory != nil {
			category = strings.TrimSpace(*rule.MediaCategory)
		} else if historyEntry != nil && strings.TrimSpace(historyEntry.Category) != "" {
			category = strings.TrimSpace(historyEntry.Category)
		}

		isBluRay := strings.EqualFold(file.storageName, "local") && organization.IsBluRayDir(file.filePath)
		plan := plannedManualItem{
			srcStorage:         file.storageName,
			dstStorage:         dstStorage,
			source:             file.filePath,
			mode:               modeStr,
			overwriteMode:      overwriteMode,
			isBluRay:           isBluRay,
			scrape:             scrape,
			refreshMediaServer: refreshMS,
			mediaType:          itemMediaType,
			title:              title,
			year:               year,
			poster:             poster,
			mediaSource:        mediaSource,
			mediaID:            mediaIDStr,
			season:             season,
			episodes:           episodes,
			tmdbID:             tmdbIDInt,
		}
		if targetRoot == "" {
			plan.planErr = "未配置目标媒体库目录，请在设定→目录中配置或手动指定目标路径"
			plans = append(plans, plan)
			continue
		}

		var (
			rel       string
			renderErr error
		)
		if isBluRay {
			rel, renderErr = organization.RenderBluRayTargetDir(file.filePath, templates)
		} else {
			rel, renderErr = organization.RenderRelativeTarget(organization.NamingInput{
				SourcePath: file.filePath,
				MediaType:  itemMediaType,
				Title:      title,
				Year:       year,
				Category:   category,
				Season:     season,
				Episodes:   episodes,
				TMDBID:     mediaIDStr,
				Part:       strings.TrimSpace(string(req.EpisodePart)),
			}, templates)
		}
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
	var refreshedTargets []string
	for _, p := range plans {
		if p.planErr != "" {
			failed++
			if firstErr == "" {
				firstErr = p.planErr
			}
			continue
		}
		err := d.executeSingleManualPlan(ctx, username, p)
		if err != nil {
			failed++
			if firstErr == "" {
				firstErr = err.Error()
			}
			if d.Store != nil {
				_ = d.Store.RecordFailedOrganization(ctx, p.source, p.target, p.mode, err.Error())
			}
			if !(strings.EqualFold(p.srcStorage, "local") && strings.EqualFold(p.dstStorage, "local")) && d.PublishEvent != nil {
				d.PublishEvent("transfer.failed", username, map[string]any{
					"source":      "manual_transfer_v2",
					"source_path": p.source,
					"target_path": p.target,
					"mode":        p.mode,
					"error":       err.Error(),
				})
			}
			continue
		}
		succeeded++
		if d.Store != nil {
			_ = d.Store.RecordManualOrganizationWithMode(ctx, p.source, p.target, p.mode)
		}
		scraped := false
		if p.scrape && d.Scraper != nil {
			if _, _, serr := d.scrapeStoragePath(ctx, p.dstStorage, p.target, false, p.mediaType, p.tmdbID); serr == nil {
				scraped = true
			}
		}
		if p.refreshMediaServer {
			shouldRefreshMS = true
			if trimmedTarget := strings.TrimSpace(p.target); trimmedTarget != "" {
				refreshedTargets = append(refreshedTargets, trimmedTarget)
			}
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
		_ = RefreshMediaServersForPaths(ctx, d.MediaServerRefresher, refreshedTargets)
	}
	return succeeded, failed, firstErr
}

func (d Dependencies) executeSingleManualPlan(ctx context.Context, username string, p plannedManualItem) error {
	if !strings.EqualFold(p.srcStorage, p.dstStorage) {
		return d.executeCrossStorageTransfer(ctx, p.srcStorage, p.dstStorage, p.source, p.target, p.mode)
	}
	if strings.EqualFold(p.srcStorage, "local") {
		orgMode, ok := parseManualTransferMode(p.mode)
		if !ok {
			return fmt.Errorf("不支持的本地整理方式: %s", p.mode)
		}
		var size int64
		if info, statErr := os.Stat(p.source); statErr == nil && info.Mode().IsRegular() {
			size = info.Size()
		}
		taskCtx, cancel := context.WithCancel(ctx)
		taskID := d.TransferTracker.Start(p.source, p.target, p.srcStorage, p.dstStorage, string(orgMode), size, cancel)
		if d.TransferTracker != nil {
			var seasonPtr *int
			if p.season > 0 {
				sv := p.season
				seasonPtr = &sv
			}
			d.TransferTracker.SetMedia(taskID, TransferJobMediaView{
				MediaIDPrefix: p.mediaSource,
				Source:        p.mediaSource,
				MediaID:       p.mediaID,
				TMDBID:        p.tmdbID,
				Title:         p.title,
				Year:          p.year,
				Type:          p.mediaType,
				PosterPath:    p.poster,
			}, seasonPtr)
		}
		defer func() {
			cancel()
			d.TransferTracker.Finish(taskID)
		}()
		var emit organization.TransferEventEmitter
		if d.PublishEvent != nil {
			emit = func(eventType string, payload map[string]any) {
				d.PublishEvent(eventType, username, payload)
			}
		}
		_, execErr := organization.ExecuteLocalTransfer(taskCtx, organization.TransferRequest{
			EntryPoint:    "manual_transfer_v2",
			SourcePath:    p.source,
			TargetPath:    p.target,
			Mode:          orgMode,
			OverwriteMode: p.overwriteMode,
			EmitEvent:     emit,
			OnProgress: func(n int64) {
				d.TransferTracker.UpdateBytes(taskID, n)
			},
		})
		return execErr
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
	settingStore := d.userConfigStore()
	if settingStore == nil {
		return nil
	}
	var dirs []downloadconfig.Directory
	if found, err := settingStore.GetSetting(ctx, "Directories", &dirs); err == nil && found {
		return dirs
	}
	return nil
}

func (d Dependencies) lookupTransferHistoryByID(ctx context.Context, logID int64) (database.TransferHistoryEntry, bool) {
	repo := d.transferHistoryRepo()
	if repo == nil || logID <= 0 {
		return database.TransferHistoryEntry{}, false
	}
	entries, err := repo.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 500})
	if err != nil {
		return database.TransferHistoryEntry{}, false
	}
	for idx, entry := range entries {
		if entry.FileID > 0 && entry.FileID == logID {
			return entry, true
		}
		if int64(transferHistoryStableID(entry, idx+1)) == logID {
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
		relSrc := strings.TrimPrefix(normSrc, "/")
		relDown := strings.TrimPrefix(normDown, "/")
		if normDown != "" && (normSrc == normDown || strings.HasPrefix(normSrc, strings.TrimRight(normDown, "/")+"/") ||
			(relDown != "" && (relSrc == relDown || strings.HasPrefix(relSrc, strings.TrimRight(relDown, "/")+"/")))) {
			score += 100 + len(normDown)
		}
		if dir.MediaType != nil && strings.TrimSpace(*dir.MediaType) != "" && mediaType != "" {
			if strings.EqualFold(normalizeV2MediaTypeLabel(*dir.MediaType), normalizeV2MediaTypeLabel(mediaType)) {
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

func collectRequestedFileItems(single *v2ManualFileItem, list []v2ManualFileItem) []storage.Item {
	out := make([]storage.Item, 0, len(list)+1)
	if len(list) > 0 {
		for _, rawItem := range list {
			item := rawItem.toStorageItem()
			if strings.TrimSpace(item.Path) != "" {
				out = append(out, item)
			}
		}
	}
	if single != nil {
		item := single.toStorageItem()
		if strings.TrimSpace(item.Path) != "" {
			dup := false
			for _, existing := range out {
				if existing.Path == item.Path && existing.Storage == item.Storage {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, item)
			}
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

func formatPreviewEpisodes(episodes []int) string {
	if len(episodes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(episodes))
	for _, ep := range episodes {
		if ep > 0 {
			parts = append(parts, "E"+pad2(ep))
		}
	}
	return strings.Join(parts, ",")
}

func parseExplicitEpisodeDetail(raw string) []int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	trimmed = strings.TrimPrefix(strings.ToUpper(trimmed), "EP")
	trimmed = strings.TrimPrefix(trimmed, "E")
	var out []int
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if dashIdx := strings.Index(part, "-"); dashIdx > 0 {
			startVal, err1 := strconv.Atoi(strings.TrimSpace(part[:dashIdx]))
			endVal, err2 := strconv.Atoi(strings.TrimSpace(part[dashIdx+1:]))
			if err1 == nil && err2 == nil && startVal > 0 && endVal >= startVal && endVal-startVal < 500 {
				for ep := startVal; ep <= endVal; ep++ {
					out = append(out, ep)
				}
			}
			continue
		}
		if v, err := strconv.Atoi(part); err == nil && v > 0 {
			out = append(out, v)
		}
	}
	return out
}

var episodeTemplatePlaceholderRE = regexp.MustCompile(`\{([A-Za-z_]\w*)\}`)

// compileEpisodeFormatRegex 同时支持 V2 完整模板（如 `{t1} - {ep}{t2}`、`{title} - {ep} [{res}].mkv`）
// 与简写片段模板（如 ` - {ep}`）。
func compileEpisodeFormatRegex(format string) *regexp.Regexp {
	trimmed := strings.TrimSpace(format)
	if trimmed == "" || !strings.Contains(trimmed, "{ep}") {
		return nil
	}
	var b strings.Builder
	b.WriteString("(?i)")
	last := 0
	for _, loc := range episodeTemplatePlaceholderRE.FindAllStringSubmatchIndex(trimmed, -1) {
		b.WriteString(regexp.QuoteMeta(trimmed[last:loc[0]]))
		name := trimmed[loc[2]:loc[3]]
		if strings.EqualFold(name, "ep") {
			b.WriteString(`(?:EP|E)?(\d{1,4})`)
		} else {
			b.WriteString(`.*?`)
		}
		last = loc[1]
	}
	b.WriteString(regexp.QuoteMeta(trimmed[last:]))
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

func extractEpisodesWithRegex(filename string, re *regexp.Regexp) []int {
	if re == nil {
		return nil
	}
	m := re.FindStringSubmatch(filename)
	if len(m) < 2 {
		return nil
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v <= 0 {
		return nil
	}
	return []int{v}
}
