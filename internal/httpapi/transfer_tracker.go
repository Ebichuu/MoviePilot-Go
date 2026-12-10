package httpapi

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

// TransferJobMediaView 对齐 V2 `TransferJob.media`（供前端 `TransferQueueDialog` 渲染标题、海报与跳转详情）。
type TransferJobMediaView struct {
	MediaIDPrefix string `json:"mediaid_prefix"`
	Source        string `json:"source"`
	MediaID       string `json:"media_id"`
	TMDBID        int    `json:"tmdb_id,omitempty"`
	TitleYear     string `json:"title_year"`
	Title         string `json:"title"`
	Year          string `json:"year,omitempty"`
	Type          string `json:"type,omitempty"`
	PosterPath    string `json:"poster_path,omitempty"`
}

// TransferJobFileItemView 对齐 V2 `TransferJobTask.fileitem`（供前端计算 `md5(fileitem.path)` 轮询进度及取消任务）。
type TransferJobFileItemView struct {
	Storage   string `json:"storage"`
	Type      string `json:"type"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Basename  string `json:"basename"`
	Extension string `json:"extension"`
	Size      int64  `json:"size"`
}

// TransferJobTaskView 对齐 V2 `TransferJobTask`。
type TransferJobTaskView struct {
	FileItem      TransferJobFileItemView `json:"fileitem"`
	TargetStorage string                  `json:"target_storage"`
	TargetPath    string                  `json:"target_path"`
	TransferType  string                  `json:"transfer_type"`
	State         string                  `json:"state"`
}

// TransferTaskView 描述单条进行中/排队中的整理任务（同时对齐 V2 `TransferJob` 嵌套结构与扁平实时进度字段）。
type TransferTaskView struct {
	ID               string                `json:"id"`
	Source           string                `json:"source"`
	Target           string                `json:"target"`
	Storage          string                `json:"storage"`
	TargetStorage    string                `json:"target_storage"`
	Mode             string                `json:"mode"`
	State            string                `json:"state"` // "running" | "waiting"
	TotalBytes       int64                 `json:"total_bytes"`
	TransferredBytes int64                 `json:"transferred_bytes"`
	Percent          float64               `json:"percent"`
	Title            string                `json:"title"`
	StartedAt        string                `json:"started_at"`
	Media            TransferJobMediaView  `json:"media"`
	Season           *int                  `json:"season"`
	Tasks            []TransferJobTaskView `json:"tasks"`
}

type trackedTransferTask struct {
	id            string
	source        string
	target        string
	storage       string
	targetStorage string
	mode          string
	state         string
	totalBytes    int64
	transferred   int64
	startedAt     time.Time
	cancel        context.CancelFunc
	media         *TransferJobMediaView
	season        *int
}

// TransferTracker 线程安全地跟踪运行中与排队中的文件整理任务及实时进度。
type TransferTracker struct {
	mu    sync.RWMutex
	seq   atomic.Int64
	tasks map[string]*trackedTransferTask
	order []string
}

// NewTransferTracker 创建实时整理进度跟踪器。
func NewTransferTracker() *TransferTracker {
	return &TransferTracker{
		tasks: make(map[string]*trackedTransferTask),
	}
}

// Start 注册一条运行中的整理任务并返回其唯一 ID。
func (t *TransferTracker) Start(
	source, target, srcStorage, dstStorage, mode string,
	totalBytes int64,
	cancel context.CancelFunc,
) string {
	if t == nil {
		return ""
	}
	id := "tr-" + strconv.FormatInt(t.seq.Add(1), 10)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tasks == nil {
		t.tasks = make(map[string]*trackedTransferTask)
	}
	t.tasks[id] = &trackedTransferTask{
		id:            id,
		source:        source,
		target:        target,
		storage:       srcStorage,
		targetStorage: dstStorage,
		mode:          mode,
		state:         "running",
		totalBytes:    totalBytes,
		startedAt:     time.Now(),
		cancel:        cancel,
	}
	t.order = append(t.order, id)
	return id
}

// SetMedia 为已启动的整理任务补充媒体展示上下文（海报、标题年份、季号）。
func (t *TransferTracker) SetMedia(id string, m TransferJobMediaView, season *int) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if task, ok := t.tasks[id]; ok {
		cp := m
		task.media = &cp
		if season != nil {
			sv := *season
			task.season = &sv
		}
	}
}

// UpdateBytes 更新指定任务已传输字节数。
func (t *TransferTracker) UpdateBytes(id string, transferred int64) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if task, ok := t.tasks[id]; ok {
		task.transferred = transferred
	}
}

// Finish 结束并从活动队列中移除指定任务。
func (t *TransferTracker) Finish(id string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tasks, id)
	filtered := t.order[:0]
	for _, existing := range t.order {
		if existing != id {
			filtered = append(filtered, existing)
		}
	}
	t.order = filtered
}

// Cancel 按任务 ID 或源路径取消并移除任务。
func (t *TransferTracker) Cancel(idOrPath string) bool {
	if t == nil {
		return false
	}
	key := strings.TrimSpace(idOrPath)
	if key == "" {
		return false
	}
	t.mu.Lock()
	var target *trackedTransferTask
	if task, ok := t.tasks[key]; ok {
		target = task
	} else {
		normKey := strings.ReplaceAll(key, `\`, "/")
		for _, task := range t.tasks {
			if task.source == key || task.target == key ||
				strings.ReplaceAll(task.source, `\`, "/") == normKey ||
				strings.ReplaceAll(task.target, `\`, "/") == normKey {
				target = task
				break
			}
		}
	}
	if target == nil {
		t.mu.Unlock()
		return false
	}
	cancel := target.cancel
	delete(t.tasks, target.id)
	filtered := t.order[:0]
	for _, existing := range t.order {
		if existing != target.id {
			filtered = append(filtered, existing)
		}
	}
	t.order = filtered
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	return true
}

// List 返回所有排队/运行中的任务快照（runningOnly=true 时仅返回运行中任务）。
func (t *TransferTracker) List(runningOnly bool) []TransferTaskView {
	if t == nil {
		return []TransferTaskView{}
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]TransferTaskView, 0, len(t.order))
	for _, id := range t.order {
		task, ok := t.tasks[id]
		if !ok {
			continue
		}
		if runningOnly && task.state != "running" {
			continue
		}
		pct := 0.0
		if task.totalBytes > 0 {
			pct = float64(task.transferred) * 100 / float64(task.totalBytes)
			if pct > 100 {
				pct = 100
			}
		}
		baseName := filepath.Base(task.source)
		mediaView, seasonPtr := buildTrackedTaskMedia(task)
		fileItem := buildTrackedTaskFileItem(task.storage, task.source, task.totalBytes)
		out = append(out, TransferTaskView{
			ID:               task.id,
			Source:           task.source,
			Target:           task.target,
			Storage:          task.storage,
			TargetStorage:    task.targetStorage,
			Mode:             task.mode,
			State:            task.state,
			TotalBytes:       task.totalBytes,
			TransferredBytes: task.transferred,
			Percent:          pct,
			Title:            baseName,
			StartedAt:        task.startedAt.Format("2006-01-02 15:04:05"),
			Media:            mediaView,
			Season:           seasonPtr,
			Tasks: []TransferJobTaskView{{
				FileItem:      fileItem,
				TargetStorage: task.targetStorage,
				TargetPath:    task.target,
				TransferType:  task.mode,
				State:         task.state,
			}},
		})
	}
	return out
}

func buildTrackedTaskMedia(task *trackedTransferTask) (TransferJobMediaView, *int) {
	var seasonPtr *int
	if task.season != nil {
		sv := *task.season
		seasonPtr = &sv
	}
	if task.media != nil {
		m := *task.media
		if m.TitleYear == "" {
			if m.Title != "" && m.Year != "" {
				m.TitleYear = m.Title + " (" + m.Year + ")"
			} else {
				m.TitleYear = m.Title
			}
		}
		if m.MediaIDPrefix == "" && m.Source != "" {
			m.MediaIDPrefix = m.Source
		}
		return m, seasonPtr
	}
	slashed := strings.ReplaceAll(task.source, `\`, "/")
	base := path.Base(slashed)
	parsed := media.Parse(base, media.Options{})
	title := strings.TrimSpace(parsed.Name())
	if title == "" {
		title = base
	}
	year := strings.TrimSpace(parsed.Year)
	titleYear := title
	if year != "" {
		titleYear = title + " (" + year + ")"
	}
	if seasonPtr == nil && parsed.BeginSeason > 0 {
		sv := parsed.BeginSeason
		seasonPtr = &sv
	}
	mtype := ""
	if parsed.Type != "" && parsed.Type != media.TypeUnknown {
		mtype = string(parsed.Type)
	}
	return TransferJobMediaView{
		MediaIDPrefix: "themoviedb",
		Source:        "themoviedb",
		Title:         title,
		Year:          year,
		TitleYear:     titleYear,
		Type:          mtype,
	}, seasonPtr
}

func buildTrackedTaskFileItem(storageName, sourcePath string, sizeBytes int64) TransferJobFileItemView {
	st := strings.TrimSpace(storageName)
	if st == "" {
		st = "local"
	}
	slashed := strings.ReplaceAll(sourcePath, `\`, "/")
	name := path.Base(slashed)
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	return TransferJobFileItemView{
		Storage:   st,
		Type:      "file",
		Path:      sourcePath,
		Name:      name,
		Basename:  base,
		Extension: strings.TrimPrefix(ext, "."),
		Size:      sizeBytes,
	}
}

func transferPathMD5(raw string) string {
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func isMD5Hex(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// Progress 返回当前活动整理任务的汇总或按文件 MD5 定位的单任务进度（对齐 V2 `/system/progress/{process_type}`）。
func (t *TransferTracker) Progress(processType string) (percent float64, text string, active bool) {
	items := t.List(true)
	if len(items) == 0 {
		return 0, "", false
	}
	pt := strings.ToLower(strings.TrimSpace(processType))
	if pt != "" && pt != "filetransfer" && pt != "transfer" && pt != "all" {
		if isMD5Hex(pt) {
			for _, it := range items {
				if transferPathMD5(it.Source) == pt || transferPathMD5(strings.ReplaceAll(it.Source, `\`, "/")) == pt {
					return it.Percent, fmt.Sprintf("正在整理 %s (%s -> %s)", it.Title, it.Storage, it.TargetStorage), true
				}
			}
		}
		return 0, "", false
	}
	var totalBytes, doneBytes int64
	for _, it := range items {
		totalBytes += it.TotalBytes
		doneBytes += it.TransferredBytes
	}
	if totalBytes > 0 {
		percent = float64(doneBytes) * 100 / float64(totalBytes)
		if percent > 100 {
			percent = 100
		}
	}
	first := items[0]
	if len(items) == 1 {
		text = fmt.Sprintf("正在整理 %s (%s -> %s)", first.Title, first.Storage, first.TargetStorage)
	} else {
		text = fmt.Sprintf("正在整理 %s 等 %d 个文件", first.Title, len(items))
	}
	return percent, text, true
}

// progressReader 包装 io.Reader，在流式拷贝过程中实时向 TransferTracker 上报字节进度。
type progressReader struct {
	reader  io.Reader
	tracker *TransferTracker
	taskID  string
	read    int64
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.read += int64(n)
		r.tracker.UpdateBytes(r.taskID, r.read)
	}
	return n, err
}

func (d Dependencies) transferQueueList(w http.ResponseWriter, _ *http.Request) {
	if d.TransferTracker == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, d.TransferTracker.List(false))
}

// transferNowList 对应 V2 `GET /api/v1/transfer/now`（app/api/endpoints/transfer.py:613-619）：
// 立即触发一次下载器文件整理并返回 `Response{Success: true}`。
func (d Dependencies) transferNowList(w http.ResponseWriter, r *http.Request) {
	if d.Scheduler != nil {
		_, _ = d.Scheduler.RunScheduler(r.Context(), "transfer")
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) removeTransferQueueItem(w http.ResponseWriter, r *http.Request) {
	if d.TransferTracker == nil {
		writeJSON(w, http.StatusOK, Response{Success: true})
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("id"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("path"))
	}
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("source"))
	}
	if key == "" && r.Body != nil {
		var body struct {
			ID       dtFlexString `json:"id"`
			Path     dtFlexString `json:"path"`
			Source   dtFlexString `json:"source"`
			FileItem *struct {
				Path dtFlexString `json:"path"`
			} `json:"fileitem"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err == nil {
			for _, candidate := range []string{
				strings.TrimSpace(string(body.ID)),
				strings.TrimSpace(string(body.Path)),
				strings.TrimSpace(string(body.Source)),
			} {
				if candidate != "" {
					key = candidate
					break
				}
			}
			if key == "" && body.FileItem != nil {
				key = strings.TrimSpace(string(body.FileItem.Path))
			}
		}
	}
	if key != "" {
		_ = d.TransferTracker.Cancel(key)
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) systemProgress(w http.ResponseWriter, r *http.Request) {
	processType := strings.TrimSpace(chi.URLParam(r, "process_type"))
	snapshot := func() map[string]any {
		if d.TransferTracker != nil {
			if pct, text, active := d.TransferTracker.Progress(processType); active {
				return map[string]any{
					"enable": true,
					"value":  pct,
					"text":   text,
					"data":   map[string]any{},
				}
			}
		}
		return map[string]any{
			"enable": false,
			"value":  0,
			"text":   "",
			"data":   map[string]any{},
		}
	}

	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher, canFlush := w.(http.Flusher)
		writeFrame := func() bool {
			payload, err := json.Marshal(snapshot())
			if err != nil {
				return false
			}
			if _, err := w.Write([]byte("data: " + string(payload) + "\n\n")); err != nil {
				return false
			}
			if canFlush {
				flusher.Flush()
			}
			return true
		}
		if !writeFrame() {
			return
		}
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if !writeFrame() {
					return
				}
			}
		}
	}

	if d.TransferTracker != nil {
		if pct, text, active := d.TransferTracker.Progress(processType); active {
			writeJSON(w, http.StatusOK, Response{
				Success: true,
				Data: map[string]any{
					"value":  pct,
					"text":   text,
					"enable": true,
				},
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, Response{
		Success: false,
		Message: "没有正在执行的任务",
		Data:    map[string]any{},
	})
}
