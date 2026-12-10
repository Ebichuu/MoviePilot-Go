package httpapi

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	defaultLoggingTailLines = 50
	maxLoggingTailLines     = 2000
	loggingHeartbeatPeriod  = 15 * time.Second
	loggingPollPeriod       = 500 * time.Millisecond
	logDownloadMaxFiles     = 10
	logTailReadWindowBytes  = 100 * 1024
)

var logDownloadNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// systemLogging 保留无依赖降级入口（供最小路由测试直接调用）。
func systemLogging(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).systemLogging(w, r)
}

// systemLoggingDownload 保留无依赖降级入口。
func systemLoggingDownload(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).systemLoggingDownload(w, r)
}

// systemLogging 对应 V2 `GET /system/logging`：
// - 优先支持 `<ConfigDir>/logs/<logfile>` 真实磁盘日志文件（严格路径穿越与 `.log` 后缀校验，不存在返回 404）；
// - 无磁盘文件但装配了内存日志缓冲且请求默认 `moviepilot.log` 时回退到内存缓冲；
// - 两者均未配置时返回空数组（兼容最小无依赖桩测试）；
// - `length=-1` 返回 `text/plain` 倒序日志；
// - 其他情况以 V2 兼容的 SSE (`text/event-stream`) 先推最近 `max(length, 50)` 行，再实时推送新日志。
func (d Dependencies) systemLogging(w http.ResponseWriter, r *http.Request) {
	hasConfigDir := strings.TrimSpace(d.Config.ConfigDir) != ""
	if d.LogBuffer == nil && !hasConfigDir {
		writeJSON(w, http.StatusOK, []any{})
		return
	}

	logfile := strings.TrimSpace(r.URL.Query().Get("logfile"))
	if logfile == "" {
		logfile = "moviepilot.log"
	}

	length := defaultLoggingTailLines
	if raw := strings.TrimSpace(r.URL.Query().Get("length")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			length = parsed
		}
	}

	if hasConfigDir {
		logRoot := filepath.Join(strings.TrimSpace(d.Config.ConfigDir), "logs")
		resolved, safe := resolveSafeLogFilePath(logRoot, logfile)
		if !safe {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		if info, err := os.Stat(resolved); err == nil && !info.IsDir() {
			serveDiskLog(w, r, resolved, length)
			return
		}
		if d.LogBuffer == nil || !strings.EqualFold(filepath.ToSlash(logfile), "moviepilot.log") {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
	} else {
		if !isSafeLogRelativeName(logfile) {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		if !strings.EqualFold(filepath.ToSlash(logfile), "moviepilot.log") {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
	}

	if length == -1 {
		lines := d.LogBuffer.All()
		reversed := make([]string, len(lines))
		for i := range lines {
			reversed[i] = lines[len(lines)-1-i]
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if len(reversed) > 0 {
			_, _ = w.Write([]byte(strings.Join(reversed, "\n") + "\n"))
		}
		return
	}

	if length <= 0 {
		length = defaultLoggingTailLines
	}
	if length > maxLoggingTailLines {
		length = maxLoggingTailLines
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)

	// 先订阅再读历史，避免在切换瞬间漏掉新日志。
	liveCh, unsubscribe := d.LogBuffer.Subscribe(128)
	defer unsubscribe()

	history := d.LogBuffer.Tail(length)
	for _, line := range history {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", sanitizeSSELine(line)); err != nil {
			return
		}
	}
	if canFlush {
		flusher.Flush()
	}

	ticker := time.NewTicker(loggingHeartbeatPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case line, ok := <-liveCh:
			if !ok {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", sanitizeSSELine(line)); err != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
	}
}

func serveDiskLog(w http.ResponseWriter, r *http.Request, logPath string, length int) {
	if length == -1 {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("读取日志文件失败: " + err.Error()))
			return
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		parts := strings.Split(text, "\n")
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Join(parts, "\n")))
		return
	}

	tailCount := length
	if tailCount < defaultLoggingTailLines {
		tailCount = defaultLoggingTailLines
	}
	if tailCount > maxLoggingTailLines {
		tailCount = maxLoggingTailLines
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)

	initialLines, offset := readDiskLogTail(logPath, tailCount)
	for _, line := range initialLines {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", sanitizeSSELine(line)); err != nil {
			return
		}
	}
	if canFlush {
		flusher.Flush()
	}

	pollTicker := time.NewTicker(loggingPollPeriod)
	defer pollTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pollTicker.C:
			info, err := os.Stat(logPath)
			if err != nil || info.Size() <= offset {
				continue
			}
			f, err := os.Open(logPath)
			if err != nil {
				continue
			}
			if _, err := f.Seek(offset, io.SeekStart); err == nil {
				chunk, readErr := io.ReadAll(io.LimitReader(f, logTailReadWindowBytes))
				_ = f.Close()
				if readErr == nil && len(chunk) > 0 {
					offset += int64(len(chunk))
					for _, rawLine := range strings.Split(strings.ReplaceAll(string(chunk), "\r\n", "\n"), "\n") {
						trimmed := strings.TrimSpace(rawLine)
						if trimmed == "" {
							continue
						}
						if _, err := fmt.Fprintf(w, "data: %s\n\n", sanitizeSSELine(trimmed)); err != nil {
							return
						}
					}
					if canFlush {
						flusher.Flush()
					}
				}
			} else {
				_ = f.Close()
			}
		}
	}
}

func readDiskLogTail(logPath string, maxLines int) ([]string, int64) {
	info, err := os.Stat(logPath)
	if err != nil {
		return nil, 0
	}
	fileSize := info.Size()
	f, err := os.Open(logPath)
	if err != nil {
		return nil, fileSize
	}
	defer func() { _ = f.Close() }()

	var raw []byte
	if fileSize > logTailReadWindowBytes {
		startPos := fileSize - logTailReadWindowBytes
		if _, err := f.Seek(startPos, io.SeekStart); err != nil {
			return nil, fileSize
		}
		raw, err = io.ReadAll(f)
		if err != nil {
			return nil, fileSize
		}
		if idx := bytes.IndexByte(raw, '\n'); idx >= 0 {
			raw = raw[idx+1:]
		}
	} else {
		raw, err = io.ReadAll(f)
		if err != nil {
			return nil, fileSize
		}
	}

	var nonEmpty []string
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}
	return nonEmpty, fileSize
}

func isSafeLogRelativeName(logfile string) bool {
	if logfile == "" || strings.ContainsRune(logfile, '\x00') {
		return false
	}
	if strings.HasPrefix(logfile, "/") || strings.HasPrefix(logfile, `\`) || filepath.IsAbs(logfile) {
		return false
	}
	cleaned := path.Clean(strings.ReplaceAll(logfile, `\`, "/"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return false
	}
	return strings.EqualFold(path.Ext(cleaned), ".log")
}

func resolveSafeLogFilePath(logRoot, logfile string) (string, bool) {
	if !isSafeLogRelativeName(logfile) {
		return "", false
	}
	absRoot, err := filepath.Abs(logRoot)
	if err != nil {
		return "", false
	}
	candidate := filepath.Join(absRoot, filepath.FromSlash(strings.ReplaceAll(logfile, `\`, "/")))
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absRoot, absCandidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	if evalRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		if evalCand, err := filepath.EvalSymlinks(absCandidate); err == nil {
			if evalRel, err := filepath.Rel(evalRoot, evalCand); err != nil || evalRel == ".." || strings.HasPrefix(evalRel, ".."+string(filepath.Separator)) {
				return "", false
			}
		}
	}
	return absCandidate, true
}

// systemLoggingDownload 对应 V2 `GET /system/logging/download/{name}`：
//   - 当配置了 `ConfigDir` 时，对齐 V2 `_build_log_zip_response`：校验 `^[A-Za-z0-9_-]+$`，
//     打包主程序或插件滚动日志为 `application/zip` 下载，非法或不存在返回 HTTP 404；
//   - 仅装配内存日志缓冲且未配置 `ConfigDir` 时导出内存缓冲文本；
//   - 均未配置时保持原无依赖降级响应。
func (d Dependencies) systemLoggingDownload(w http.ResponseWriter, r *http.Request) {
	hasConfigDir := strings.TrimSpace(d.Config.ConfigDir) != ""
	if d.LogBuffer == nil && !hasConfigDir {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "日志文件不存在"})
		return
	}

	rawName := strings.TrimSpace(chi.URLParam(r, "name"))
	if hasConfigDir {
		normalized := strings.ToLower(rawName)
		if normalized == "" || !logDownloadNamePattern.MatchString(normalized) {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		logRoot := filepath.Join(strings.TrimSpace(d.Config.ConfigDir), "logs")
		files, ok := collectNamedLogFiles(logRoot, normalized)
		if !ok || len(files) == 0 {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		zipBytes, zipStem, err := buildLogZipData(logRoot, normalized, files)
		if err != nil {
			writeError(w, http.StatusNotFound, "Not Found")
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, zipStem))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipBytes)
		return
	}

	name := path.Base(rawName)
	if name == "" || name == "." || name == "/" || strings.ContainsAny(name, `/\:"<>|*?`) {
		name = "moviepilot.log"
	} else if !strings.HasSuffix(strings.ToLower(name), ".log") {
		name += ".log"
	}
	lines := d.LogBuffer.All()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.WriteHeader(http.StatusOK)
	if len(lines) > 0 {
		_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
	}
}

func collectNamedLogFiles(logRoot, normalizedName string) ([]string, bool) {
	logDir := logRoot
	logPrefix := "moviepilot.log"
	if normalizedName != "moviepilot" {
		logDir = filepath.Join(logRoot, "plugins")
		logPrefix = normalizedName + ".log"
	}
	dirInfo, err := os.Stat(logDir)
	if err != nil || !dirInfo.IsDir() {
		return nil, false
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil, false
	}

	type backupFile struct {
		path    string
		modTime time.Time
	}
	var currentPath string
	var backups []backupFile
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		full := filepath.Join(logDir, name)
		if name == logPrefix {
			currentPath = full
		} else if strings.HasPrefix(name, logPrefix+".") {
			info, statErr := entry.Info()
			if statErr != nil {
				continue
			}
			backups = append(backups, backupFile{path: full, modTime: info.ModTime()})
		}
	}
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].modTime.After(backups[j].modTime)
	})

	var files []string
	if currentPath != "" {
		files = append(files, currentPath)
	}
	for _, b := range backups {
		files = append(files, b.path)
	}
	if len(files) > logDownloadMaxFiles {
		files = files[:logDownloadMaxFiles]
	}
	return files, len(files) > 0
}

func buildLogZipData(logRoot, normalizedName string, files []string) ([]byte, string, error) {
	absRoot, err := filepath.Abs(logRoot)
	if err != nil {
		return nil, "", err
	}
	evalRoot, rootEvalErr := filepath.EvalSymlinks(absRoot)

	zipStem := fmt.Sprintf("%s-logs-%s", normalizedName, time.Now().Format("20060102-150405"))
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, filePath := range files {
		absFile, err := filepath.Abs(filePath)
		if err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		if rel, err := filepath.Rel(absRoot, absFile); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			_ = zw.Close()
			return nil, "", os.ErrPermission
		}
		if rootEvalErr == nil {
			if evalFile, err := filepath.EvalSymlinks(absFile); err == nil {
				if evalRel, err := filepath.Rel(evalRoot, evalFile); err != nil || evalRel == ".." || strings.HasPrefix(evalRel, ".."+string(filepath.Separator)) {
					_ = zw.Close()
					return nil, "", os.ErrPermission
				}
			}
		}
		data, err := os.ReadFile(absFile)
		if err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		w, err := zw.Create(zipStem + "/" + filepath.Base(absFile))
		if err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), zipStem, nil
}

func sanitizeSSELine(line string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(line)
}

// transferAIRedo 对应 V2 `POST /history/transfer/ai-redo`：需要用 LLM 重新命名。
// 本项目未接入 LLM 路由，明确拒绝而不是伪造结果。
func transferAIRedo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 AI 模型，无法执行 AI 重命名"})
}

// transferAIHistoryRedo 对应 V2 `POST /history/transfer/{history_id}/ai-redo`。同上。
func transferAIHistoryRedo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 AI 模型，无法执行 AI 重命名"})
}
