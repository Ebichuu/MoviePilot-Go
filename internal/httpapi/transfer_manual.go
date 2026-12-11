package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

// manualTransferHistory 对应 V2 `POST /transfer/manual/history`：
// 1. 当请求体携带 V2 `fileitem` / `fileitems` / `logid` / `logids` 时，返回 `{success:true, data:{history_count, reorganize}}`；
// 2. 无请求体时兼容直接读取整理历史列表。
func (d Dependencies) manualTransferHistory(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if trimmed := strings.TrimSpace(string(rawBody)); trimmed != "" {
			var v2Req v2ManualHistoryRequest
			if err := json.Unmarshal([]byte(trimmed), &v2Req); err == nil &&
				(v2Req.FileItem != nil || len(v2Req.FileItems) > 0 || v2Req.LogID > 0 || len(v2Req.LogIDs) > 0) {
				d.handleV2ManualTransferHistory(w, r, v2Req)
				return
			}
		}
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("count")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	records, err := d.Store.ListManualOrganizationHistory(r.Context(), limit)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取整理历史失败：" + err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(records))
	for _, record := range records {
		item := map[string]any{
			"source_path": record.SourcePath,
			"target_path": record.TargetPath,
			"mode":        record.Mode,
			"state":       record.State,
			"success":     record.State == "completed",
			"updated_at":  record.UpdatedAt.Format("2006-01-02 15:04:05"),
		}
		if record.LastError != "" {
			item["errmsg"] = record.LastError
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, items)
}

// manualTransfer 对应 V2 `POST /transfer/manual`：
// 1. 支持 V2 前端 ReorganizeDialog 完整协议（fileitem/fileitems/logid/preview/background/自动目录与模板命名）；
// 2. 兼容直接传入 source_path + target_path 的单文件整理请求；
// 本地存储支持 copy/move/hardlink/symlink（不可变计划 + SHA-256 校验 + overwrite_mode）、刮削与刷新媒体库；
// 同远端存储优先调用 storage.FileTransferer（如 115 Move/Copy），跨存储走流式读写。
func (d Dependencies) manualTransfer(w http.ResponseWriter, r *http.Request) {
	rawBody, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if readErr != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	var v2Req v2ManualTransferRequest
	dec := json.NewDecoder(strings.NewReader(string(rawBody)))
	dec.UseNumber()
	if err := dec.Decode(&v2Req); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	if v2Req.isV2DialogRequest() {
		d.handleV2ManualTransfer(w, r, v2Req)
		return
	}

	source := strings.TrimSpace(string(v2Req.SourcePath))
	target := strings.TrimSpace(string(v2Req.TargetPath))
	if source == "" || target == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "source_path 与 target_path 不能为空"})
		return
	}
	storageName := strings.TrimSpace(string(v2Req.Storage))
	if storageName == "" {
		storageName = "local"
	}
	targetStorage := strings.TrimSpace(string(v2Req.TargetStorage))
	if targetStorage == "" {
		targetStorage = storageName
	}
	if !d.ensureManageStoragePath(w, r, storageName, source) {
		return
	}
	if !d.ensureManageStoragePath(w, r, targetStorage, target) {
		return
	}
	modeStr := strings.ToLower(strings.TrimSpace(string(v2Req.TransferType)))
	if modeStr == "" {
		modeStr = "move"
	}
	overwriteMode := strings.ToLower(strings.TrimSpace(string(v2Req.OverwriteMode)))

	if !strings.EqualFold(storageName, targetStorage) {
		if err := d.executeCrossStorageTransfer(r.Context(), storageName, targetStorage, source, target, modeStr); err != nil {
			d.recordManualTransferFailure(r, source, target, modeStr, err.Error(), true)
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "跨存储整理失败：" + err.Error()})
			return
		}
	} else {
		// 本地普通目录作为 source_path 传入时，对齐 V2 语义复用目录展开整理流程，不再报「目标不是普通文件」。
		if strings.EqualFold(storageName, "local") {
			candidateSource := d.resolveLocalStoragePath(source)
			if info, statErr := os.Stat(candidateSource); statErr == nil && info.IsDir() && !organization.IsBluRayDir(candidateSource) {
				dirReq := v2Req
				dirReq.FileItem = &v2ManualFileItem{
					Storage: dtFlexString(storageName),
					Path:    dtFlexString(source),
					Type:    dtFlexString("dir"),
				}
				dirReq.TargetStorage = dtFlexString(targetStorage)
				dirReq.TargetPath = dtFlexString(target)
				dirReq.TransferType = dtFlexString(modeStr)
				dirReq.OverwriteMode = dtFlexString(overwriteMode)
				d.handleV2ManualTransfer(w, r, dirReq)
				return
			}
		}
		// 本地存储且源文件/蓝光原盘目录在本地磁盘存在时，统一走共享整理管线（含 BDMV、字幕音轨随迁、洗版删旧）。
		useLocalOrganizer := false
		resolvedSource := source
		var orgMode organizer.Mode
		if strings.EqualFold(storageName, "local") {
			if parsedMode, ok := parseManualTransferMode(modeStr); ok {
				orgMode = parsedMode
				candidateSource := d.resolveLocalStoragePath(source)
				if info, statErr := os.Stat(candidateSource); statErr == nil && (info.Mode().IsRegular() || organization.IsBluRayDir(candidateSource)) {
					useLocalOrganizer = true
					resolvedSource = candidateSource
				}
			}
		}

		if useLocalOrganizer {
			var size int64
			if info, statErr := os.Stat(resolvedSource); statErr == nil && info.Mode().IsRegular() {
				size = info.Size()
			}
			resolvedTarget := d.resolveLocalStoragePath(target)
			if resolvedTarget == "" {
				resolvedTarget = target
			}
			// 对齐 V2 语义：当 target_path 是已存在的本地目录（或以路径分隔符结尾）时，自动拼接源文件名；
			// 若源文件无视频扩展名，通过文件头魔数补齐推断扩展名。
			if targetInfo, targetStatErr := os.Stat(resolvedTarget); (targetStatErr == nil && targetInfo.IsDir()) ||
				strings.HasSuffix(target, "/") || strings.HasSuffix(target, `\`) {
				baseName := filepath.Base(resolvedSource)
				if inferredExt := organization.DetectVideoExtension(resolvedSource); inferredExt != "" {
					baseName += inferredExt
				}
				resolvedTarget = filepath.Join(resolvedTarget, baseName)
			}
			taskCtx, cancel := context.WithCancel(r.Context())
			taskID := d.TransferTracker.Start(source, target, storageName, targetStorage, string(orgMode), size, cancel)
			defer func() {
				cancel()
				d.TransferTracker.Finish(taskID)
			}()
			claims, _ := claimsFromContext(r.Context())
			var emit organization.TransferEventEmitter
			if d.PublishEvent != nil {
				emit = func(eventType string, payload map[string]any) {
					d.PublishEvent(eventType, claims.Username, payload)
				}
			}
			res, execErr := organization.ExecuteLocalTransfer(taskCtx, organization.TransferRequest{
				EntryPoint:    "manual_transfer",
				SourcePath:    resolvedSource,
				TargetPath:    resolvedTarget,
				Mode:          orgMode,
				OverwriteMode: overwriteMode,
				EmitEvent:     emit,
				OnProgress: func(n int64) {
					d.TransferTracker.UpdateBytes(taskID, n)
				},
			})
			if execErr != nil {
				d.recordManualTransferFailure(r, source, target, string(orgMode), execErr.Error(), false)
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "整理失败：" + execErr.Error()})
				return
			}
			if res.TargetPath != "" {
				target = res.TargetPath
			}
			modeStr = string(orgMode)
		} else {
			provider := d.storageProvider()
			if provider == nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置存储，无法手动整理"})
				return
			}
			var (
				done bool
				err  error
			)
			if transferer, ok := provider.(storage.FileTransferer); ok && !strings.EqualFold(storageName, "local") {
				if strings.EqualFold(modeStr, "copy") {
					done, err = transferer.Copy(r.Context(), storageName, source, target)
				} else {
					done, err = transferer.Move(r.Context(), storageName, source, target)
				}
			} else {
				done, err = provider.Rename(r.Context(), storageName, source, target, false)
			}
			if err != nil {
				d.recordManualTransferFailure(r, source, target, modeStr, err.Error(), true)
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "整理失败：" + err.Error()})
				return
			}
			if !done {
				d.recordManualTransferFailure(r, source, target, modeStr, "存储未执行该操作", true)
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "整理失败：存储未执行该操作"})
				return
			}
		}
	}

	if d.Store != nil {
		if recordErr := d.Store.RecordManualOrganizationWithMode(r.Context(), source, target, modeStr); recordErr != nil && d.Logger != nil {
			d.Logger.Warn("手动整理记录写入失败", "error", recordErr)
		}
	}

	scraped := false
	scrapeEnabled := v2Req.Scrape.Val != nil && *v2Req.Scrape.Val
	tmdbIDVal, _ := strconv.Atoi(anyToTrimmedString(v2Req.TMDBID))
	if scrapeEnabled && d.Scraper != nil {
		if _, _, err := d.scrapeStoragePath(r.Context(), targetStorage, target, false, string(v2Req.MediaType), tmdbIDVal); err != nil {
			if d.Logger != nil {
				d.Logger.Warn("手动整理后刮削失败", "storage", targetStorage, "target", target, "error", err)
			}
		} else {
			scraped = true
		}
	}

	refreshed := false
	refreshEnabled := v2Req.RefreshMediaServer.Val != nil && *v2Req.RefreshMediaServer.Val
	if refreshEnabled && d.MediaServerRefresher != nil {
		if err := RefreshMediaServersForPaths(r.Context(), d.MediaServerRefresher, []string{target}); err != nil {
			if d.Logger != nil {
				d.Logger.Warn("手动整理后刷新媒体库失败", "error", err)
			}
		} else {
			refreshed = true
		}
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("organization.completed", claims.Username, map[string]any{
			"source":         "manual_transfer",
			"source_path":    source,
			"target_path":    target,
			"storage":        storageName,
			"target_storage": targetStorage,
			"mode":           modeStr,
			"scraped":        scraped,
			"refreshed":      refreshed,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "整理完成",
		"data": map[string]any{
			"source_path":         source,
			"target_path":         target,
			"storage":             storageName,
			"target_storage":      targetStorage,
			"mode":                modeStr,
			"scraped":             scraped,
			"refreshed":           refreshed,
			"refresh_mediaserver": refreshed,
		},
	})
}

func (d Dependencies) executeCrossStorageTransfer(
	ctx context.Context,
	srcStorage, dstStorage, source, target, mode string,
) error {
	provider := d.storageProvider()
	if provider == nil {
		return errors.New("未配置存储提供方")
	}
	opener, hasOpener := provider.(storage.FileOpener)
	writer, hasWriter := provider.(storage.FileWriter)
	if !hasOpener || !hasWriter {
		return errors.New("当前存储注册表不支持跨存储流式读写")
	}

	taskCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	providerSource := d.normalizeLocalProviderPath(srcStorage, source)
	providerTarget := d.normalizeLocalProviderPath(dstStorage, target)

	var (
		rc         io.ReadCloser
		totalBytes int64 = -1
		err        error
	)
	rc, _, err = opener.Open(taskCtx, srcStorage, providerSource)
	if err != nil && strings.EqualFold(srcStorage, "local") {
		if f, openErr := os.Open(d.resolveLocalStoragePath(source)); openErr == nil {
			if info, statErr := f.Stat(); statErr == nil && info.Mode().IsRegular() {
				rc = f
				totalBytes = info.Size()
				err = nil
			} else {
				_ = f.Close()
			}
		}
	}
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	if totalBytes < 0 {
		if stater, ok := rc.(interface{ Stat() (os.FileInfo, error) }); ok {
			if info, statErr := stater.Stat(); statErr == nil {
				totalBytes = info.Size()
			}
		}
	}

	taskID := d.TransferTracker.Start(source, target, srcStorage, dstStorage, mode, totalBytes, cancel)
	defer d.TransferTracker.Finish(taskID)

	stream := io.Reader(rc)
	if d.TransferTracker != nil {
		stream = &progressReader{reader: rc, tracker: d.TransferTracker, taskID: taskID}
	}

	if err := writer.Write(taskCtx, dstStorage, providerTarget, stream, totalBytes); err != nil {
		return err
	}
	if strings.EqualFold(mode, "move") {
		_ = rc.Close()
		if _, delErr := provider.Delete(taskCtx, srcStorage, providerSource); delErr != nil && strings.EqualFold(srcStorage, "local") {
			_ = os.Remove(d.resolveLocalStoragePath(source))
		}
	}
	return nil
}

// normalizeLocalProviderPath 对 local 存储剥离 V2 前端传入的单斜杠虚拟根前缀（保留 "//" UNC 拦截），
// 或将已落在 StorageLocalPath 下的绝对路径还原为存储内相对路径，避免在 Linux 下被 LocalProvider 拒绝。
func (d Dependencies) normalizeLocalProviderPath(storageName, rawPath string) string {
	trimmedStorage := strings.TrimSpace(storageName)
	trimmedPath := strings.TrimSpace(rawPath)
	if trimmedStorage != "" && !strings.EqualFold(trimmedStorage, "local") {
		return trimmedPath
	}
	if root := strings.TrimSpace(d.Config.StorageLocalPath); root != "" && trimmedPath != "" {
		cleanRoot := filepath.Clean(root)
		cleanPath := filepath.Clean(trimmedPath)
		if cleanPath != cleanRoot && strings.HasPrefix(cleanPath, cleanRoot+string(filepath.Separator)) {
			if rel, err := filepath.Rel(cleanRoot, cleanPath); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				return filepath.ToSlash(rel)
			}
		}
	}
	if strings.HasPrefix(trimmedPath, "/") && !strings.HasPrefix(trimmedPath, "//") {
		return strings.TrimLeft(trimmedPath, "/")
	}
	return trimmedPath
}

func (d Dependencies) recordManualTransferFailure(r *http.Request, source, target, mode, errMsg string, emitEvent bool) {
	if emitEvent && d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("transfer.failed", claims.Username, map[string]any{
			"source":      "manual_transfer",
			"source_path": source,
			"target_path": target,
			"mode":        mode,
			"error":       errMsg,
		})
	}
	if d.Store == nil {
		return
	}
	if recErr := d.Store.RecordFailedOrganization(r.Context(), source, target, mode, errMsg); recErr != nil && d.Logger != nil {
		d.Logger.Warn("手动整理失败记录写入失败", "error", recErr)
	}
}

func parseManualTransferMode(raw string) (organizer.Mode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "copy":
		return organizer.Copy, true
	case "move":
		return organizer.Move, true
	case "link", "hardlink":
		return organizer.Hardlink, true
	case "softlink", "symlink":
		return organizer.Symlink, true
	default:
		return "", false
	}
}

// manualTransferTargetPath 对应 V2 `POST /transfer/manual/target-path`：
// 1. 当请求体携带 V2 `ManualTransferItem`（fileitem/fileitems/logid/logids）时，按 V2 目录配置匹配目的路径；
// 2. 否则兼容传统 `source_path`/`filename` 命名模板目标路径计算。
func (d Dependencies) manualTransferTargetPath(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请提供源文件路径（source_path 或 filename）"})
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请提供有效的目标路径计算参数"})
		return
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请提供源文件路径（source_path 或 filename）"})
		return
	}
	var v2Req v2ManualTargetPathRequest
	if err := json.Unmarshal([]byte(trimmed), &v2Req); err == nil &&
		(v2Req.FileItem != nil || len(v2Req.FileItems) > 0 || v2Req.LogID > 0 || len(v2Req.LogIDs) > 0) {
		d.handleV2ManualTransferTargetPath(w, r, v2Req)
		return
	}
	var body struct {
		SourcePath dtFlexString `json:"source_path"`
		Filename   dtFlexString `json:"filename"`
		TargetRoot dtFlexString `json:"target_path"`
		MediaType  dtFlexString `json:"media_type"`
		TypeName   dtFlexString `json:"type_name"`
		Title      dtFlexString `json:"title"`
		Year       dtFlexString `json:"year"`
		Category   dtFlexString `json:"category"`
		Season     dtFlexInt    `json:"season"`
		Episode    dtFlexInt    `json:"episode"`
		TMDBID     dtFlexString `json:"tmdbid"`
		MediaID    dtFlexString `json:"media_id"`
		Template   dtFlexString `json:"template"`
	}
	if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请提供有效的目标路径计算参数"})
		return
	}
	source := strings.TrimSpace(string(body.SourcePath))
	if source == "" {
		source = strings.TrimSpace(string(body.Filename))
	}
	if source == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "source_path 与 filename 不能同时为空"})
		return
	}
	if strings.TrimSpace(string(body.SourcePath)) != "" {
		srcStorage, srcPath := splitTransferStorageAndPath(strings.TrimSpace(string(body.SourcePath)))
		if !d.ensureManageStoragePath(w, r, srcStorage, srcPath) {
			return
		}
	}
	if strings.TrimSpace(string(body.TargetRoot)) != "" {
		dstStorage, dstPath := splitTransferStorageAndPath(strings.TrimSpace(string(body.TargetRoot)))
		if !d.ensureManageStoragePath(w, r, dstStorage, dstPath) {
			return
		}
	}

	mediaType := strings.TrimSpace(string(body.MediaType))
	if mediaType == "" {
		mediaType = strings.TrimSpace(string(body.TypeName))
	}
	var episodes []int
	if int(body.Episode) > 0 {
		episodes = []int{int(body.Episode)}
	}
	tmdbIDStr := strings.TrimSpace(string(body.TMDBID))
	if tmdbIDStr == "" {
		tmdbIDStr = strings.TrimSpace(string(body.MediaID))
	}

	templates := d.namingTemplates()
	relative, err := organization.RenderRelativeTarget(organization.NamingInput{
		SourcePath:       source,
		MediaType:        mediaType,
		Title:            string(body.Title),
		Year:             string(body.Year),
		Category:         string(body.Category),
		Season:           int(body.Season),
		Episodes:         episodes,
		TMDBID:           tmdbIDStr,
		ExplicitTemplate: string(body.Template),
	}, templates)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "计算目标路径失败：" + err.Error()})
		return
	}

	fullTarget := relative
	if root := strings.TrimSpace(string(body.TargetRoot)); root != "" {
		cleanedRoot := strings.TrimRight(strings.ReplaceAll(root, `\`, "/"), "/")
		fullTarget = path.Join(cleanedRoot, relative)
	}

	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data: map[string]any{
			"target_path":   fullTarget,
			"relative_path": relative,
		},
	})
}

func (d Dependencies) namingTemplates() organization.NamingTemplates {
	templates := organization.NamingTemplates{
		Movie: d.Config.MovieRenameFormat,
		TV:    d.Config.TVRenameFormat,
	}
	if provider, ok := d.EnvironmentSettings.(interface{ RenameFormats() (string, string) }); ok && provider != nil {
		movieFmt, tvFmt := provider.RenameFormats()
		if movieFmt != "" {
			templates.Movie = movieFmt
		}
		if tvFmt != "" {
			templates.TV = tvFmt
		}
	}
	return templates
}

// resolveLocalStoragePath 将前端文件管理器或手动整理传入的本地路径（可能带单前导 `/` 虚拟根、不带前导 `/` 或相对于 StorageLocalPath）解析为真实文件系统路径。
func (d Dependencies) resolveLocalStoragePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx := strings.Index(trimmed, ":"); idx >= 2 && isSubtitleStorageScheme(trimmed[:idx]) {
		if !strings.EqualFold(strings.TrimSpace(trimmed[:idx]), "local") {
			// 明确属于远端存储前缀（如 u115:/...）时绝不能拼到本地根目录下解析。
			return ""
		}
		trimmed = strings.TrimSpace(trimmed[idx+1:])
	}
	if trimmed == "" {
		return ""
	}
	if _, err := os.Stat(trimmed); err == nil {
		return trimmed
	}
	root := strings.TrimSpace(d.Config.StorageLocalPath)
	relPart := strings.TrimLeft(strings.ReplaceAll(trimmed, `\`, "/"), "/")
	canJoinRoot := !filepath.IsAbs(trimmed) || (strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//"))
	if root != "" && relPart != "" && canJoinRoot {
		cleanRoot := filepath.Clean(root)
		cleanTrimmed := filepath.Clean(trimmed)
		alreadyUnderRoot := cleanTrimmed == cleanRoot || strings.HasPrefix(cleanTrimmed, cleanRoot+string(filepath.Separator))
		if !alreadyUnderRoot {
			joined := filepath.Join(cleanRoot, filepath.FromSlash(relPart))
			if _, err := os.Stat(joined); err == nil {
				return joined
			}
		}
	}
	if !strings.HasPrefix(trimmed, "/") && !filepath.IsAbs(trimmed) && relPart != "" {
		prefixed := "/" + relPart
		if _, err := os.Stat(prefixed); err == nil {
			return prefixed
		}
	}
	if root != "" && relPart != "" && canJoinRoot {
		cleanRoot := filepath.Clean(root)
		cleanTrimmed := filepath.Clean(trimmed)
		alreadyUnderRoot := cleanTrimmed == cleanRoot || strings.HasPrefix(cleanTrimmed, cleanRoot+string(filepath.Separator))
		if !alreadyUnderRoot {
			return filepath.Join(cleanRoot, filepath.FromSlash(relPart))
		}
	}
	return trimmed
}

var _ = storage.ErrUnsupportedStorage
