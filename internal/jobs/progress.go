package jobs

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"
)

const defaultTriggeredHoldDuration = 3 * time.Second

// JobProgress 表示单个后台调度任务的实时运行状态与进度快照，
// 对应前端 `GET /api/v1/dashboard/schedule/{job_id}/progress` 的 `data` 结构。
type JobProgress struct {
	Enable    bool
	Value     float64
	Text      string
	UpdatedAt time.Time
}

type progressReporterKey struct{}

// ProgressReporterFunc 是在任务上下文中上报阶段百分比（0..100）和状态说明的回调。
type ProgressReporterFunc func(value float64, text string)

// WithProgressReporter 将进度上报回调注入到上下文中，供业务 handler 细粒度回报阶段进度。
func WithProgressReporter(ctx context.Context, fn ProgressReporterFunc) context.Context {
	if ctx == nil || fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressReporterKey{}, fn)
}

// ReportProgress 在支持进度追踪的任务上下文中更新当前任务百分比与文案；无追踪器时安全忽略。
func ReportProgress(ctx context.Context, value float64, text string) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(progressReporterKey{}).(ProgressReporterFunc); ok && fn != nil {
		fn(value, text)
	}
}

func withTrackerProgress(ctx context.Context, tracker *progressTracker, jobID string) context.Context {
	if ctx == nil || tracker == nil || strings.TrimSpace(jobID) == "" {
		return ctx
	}
	return WithProgressReporter(ctx, func(value float64, text string) {
		tracker.update(jobID, value, text)
	})
}

type progressEntry struct {
	runningCount   int
	triggeredUntil time.Time
	value          float64
	text           string
	updatedAt      time.Time
}

type progressTracker struct {
	mu      sync.RWMutex
	entries map[string]*progressEntry
}

func newProgressTracker() *progressTracker {
	return &progressTracker{
		entries: make(map[string]*progressEntry, 16),
	}
}

func clampProgressValue(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, -1) || v < 0 {
		return 0
	}
	if math.IsInf(v, 1) || v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func canonicalProgressID(jobID string) string {
	trimmed := strings.TrimSpace(jobID)
	switch strings.ToLower(trimmed) {
	case "sitedata_refresh", "site_userdata", "userdata_refresh":
		return "site_refresh"
	case "clear_cache", "cleanup":
		return "cleanup_sweep"
	case "cloud_backup", "backup":
		return "backup_sweep"
	default:
		return trimmed
	}
}

func (p *progressTracker) entryLocked(jobID string) *progressEntry {
	jobID = canonicalProgressID(jobID)
	entry, ok := p.entries[jobID]
	if !ok {
		entry = &progressEntry{}
		p.entries[jobID] = entry
	}
	return entry
}

func (p *progressTracker) markTriggered(jobID, text string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entryLocked(id)
	entry.triggeredUntil = now.Add(defaultTriggeredHoldDuration)
	if entry.runningCount == 0 {
		entry.value = 5
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			entry.text = trimmed
		}
	}
	entry.updatedAt = now
}

func (p *progressTracker) begin(jobID string, value float64, text string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entryLocked(id)
	entry.runningCount++
	if value <= 0 {
		value = 10
	}
	entry.value = clampProgressValue(value)
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		entry.text = trimmed
	}
	entry.updatedAt = now
}

func (p *progressTracker) update(jobID string, value float64, text string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entryLocked(id)
	if entry.runningCount == 0 && (entry.triggeredUntil.IsZero() || now.After(entry.triggeredUntil)) {
		entry.triggeredUntil = now.Add(defaultTriggeredHoldDuration)
	}
	clamped := clampProgressValue(value)
	if clamped >= 100 && entry.runningCount > 0 {
		clamped = 99
	}
	entry.value = clamped
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		entry.text = trimmed
	}
	entry.updatedAt = now
}

func (p *progressTracker) hold(jobID string, duration time.Duration, value float64, text string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entryLocked(id)
	if entry.runningCount > 0 {
		entry.runningCount--
	}
	if duration <= 0 {
		duration = defaultTriggeredHoldDuration
	}
	entry.triggeredUntil = now.Add(duration)
	entry.value = clampProgressValue(value)
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		entry.text = trimmed
	}
	entry.updatedAt = now
}

func (p *progressTracker) finish(jobID, text string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entryLocked(id)
	if entry.runningCount > 0 {
		entry.runningCount--
	}
	if entry.runningCount == 0 {
		entry.value = 100
	}
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		entry.text = trimmed
	}
	entry.updatedAt = now
}

func (p *progressTracker) snapshot(jobID string, now time.Time) (JobProgress, bool) {
	if p == nil {
		return JobProgress{}, false
	}
	id := canonicalProgressID(jobID)
	if id == "" {
		return JobProgress{}, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	entry, ok := p.entries[id]
	if !ok {
		return JobProgress{}, false
	}
	active := entry.runningCount > 0 || (!entry.triggeredUntil.IsZero() && now.Before(entry.triggeredUntil))
	return JobProgress{
		Enable:    active,
		Value:     entry.value,
		Text:      entry.text,
		UpdatedAt: entry.updatedAt,
	}, true
}

func (m *Manager) ensureProgressTracker() *progressTracker {
	if m == nil {
		return nil
	}
	m.progressInitOnce.Do(func() {
		if m.progress == nil {
			m.progress = newProgressTracker()
		}
	})
	return m.progress
}

// BeginJobProgress 标记指定调度任务进入运行态并记录初始百分比与文案。
func (m *Manager) BeginJobProgress(jobID string, value float64, text string) {
	if tracker := m.ensureProgressTracker(); tracker != nil {
		tracker.begin(jobID, value, text)
	}
}

// UpdateJobProgress 更新指定调度任务的实时进度百分比与阶段文案。
func (m *Manager) UpdateJobProgress(jobID string, value float64, text string) {
	if tracker := m.ensureProgressTracker(); tracker != nil {
		tracker.update(jobID, value, text)
	}
}

// FinishJobProgress 结束指定调度任务的运行态，将进度置为 100%。
func (m *Manager) FinishJobProgress(jobID, text string) {
	if tracker := m.ensureProgressTracker(); tracker != nil {
		tracker.finish(jobID, text)
	}
}

// IsJobRunning 判断指定调度任务当前是否处于运行态或刚触发待调度窗口。
func (m *Manager) IsJobRunning(jobID string, now time.Time) bool {
	if m == nil || m.progress == nil {
		return false
	}
	snap, ok := m.progress.snapshot(jobID, now)
	return ok && snap.Enable
}

// JobProgress 查询指定调度任务的实时进度快照；若任务 ID 已注册但尚未执行，返回 Enable=false 的零态。
func (m *Manager) JobProgress(jobID string, now time.Time) (JobProgress, bool) {
	if m == nil {
		return JobProgress{}, false
	}
	id := canonicalProgressID(jobID)
	if id == "" {
		return JobProgress{}, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	if m.progress != nil {
		if snap, ok := m.progress.snapshot(id, now); ok {
			return snap, true
		}
	}
	if m.HasScheduledJob(id) {
		return JobProgress{Enable: false, Value: 0, Text: ""}, true
	}
	return JobProgress{}, false
}

// HasScheduledJob 判断给定调度任务 ID 是否对应当前已注册的周期任务。
func (m *Manager) HasScheduledJob(jobID string) bool {
	if m == nil {
		return false
	}
	id := canonicalProgressID(jobID)
	if id == "" {
		return false
	}
	for _, item := range m.ScheduledJobs(time.Now()) {
		if item.ID == id {
			return true
		}
	}
	return false
}
