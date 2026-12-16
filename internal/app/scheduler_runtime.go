package app

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const (
	defaultWallpaperScheduleInterval       = 30 * time.Minute
	defaultAutoSubscribeScheduleInterval   = time.Hour
	defaultSubscribeSearchScheduleInterval = 24 * time.Hour
	defaultCookieCloudScheduleInterval     = 24 * time.Hour
	defaultSiteDataScheduleInterval        = 6 * time.Hour
	defaultPluginScheduleInterval          = 6 * time.Hour
	defaultCustomTriggeredHoldDuration     = 2500 * time.Millisecond
)

// schedulerConfigWatchEnvKeys 对齐 V2 app/scheduler.py:281-299 的 CONFIG_WATCH（忽略 AI 两项；
// MediaServers 变更由 ReloadMediaServers 单独触发重建）。
var schedulerConfigWatchEnvKeys = []string{
	"DEV",
	"COOKIECLOUD_INTERVAL",
	"MEDIASERVER_SYNC_INTERVAL",
	"SUBSCRIBE_SEARCH",
	"SUBSCRIBE_SEARCH_INTERVAL",
	"SUBSCRIBE_MODE",
	"SUBSCRIBE_RSS_INTERVAL",
	"SITEDATA_REFRESH_INTERVAL",
	"DATA_CLEANUP_ENABLE",
	"DATA_CLEANUP_MESSAGE_DAYS",
	"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS",
	"DATA_CLEANUP_SITE_USERDATA_DAYS",
	"DATA_CLEANUP_TRANSFER_HISTORY_DAYS",
	"USAGE_STATISTIC_SHARE",
}

// schedulerConfigWatchFingerprint 计算 V2 Scheduler.CONFIG_WATCH 关注项的稳定指纹，
// 仅当这些键发生变化时才触发订阅刷新调度重建（与 V2 on_config_changed -> init 一致）。
func schedulerConfigWatchFingerprint(snap map[string]any) string {
	var b strings.Builder
	for _, key := range schedulerConfigWatchEnvKeys {
		b.WriteString(key)
		b.WriteByte('=')
		if snap != nil {
			if v, ok := snap[key]; ok {
				_, _ = fmt.Fprintf(&b, "%T:%v", v, v)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

type schedulerMediaServerLister interface {
	EnabledServerNames() []string
}

type directoryMonitorRunner interface {
	TriggerScan(context.Context) error
	ScheduleInfo(now time.Time, loc *time.Location) (httpapi.ScheduleInfo, bool)
}

type directoryMonitorProgressReader interface {
	ScanProgress(now time.Time) (httpapi.ScheduleProgress, bool)
}

type customTaskState struct {
	runningCount int
	holdUntil    time.Time
	value        float64
	text         string
	nextRunAt    time.Time
}

type schedulerRuntimeExtras struct {
	EnvSettings           *config.EnvironmentSettings
	Store                 *database.Store
	Metadata              *metadata.Coordinator
	Discover              *metadata.Discover
	EventBus              *events.Bus
	Plugins               *pluginengine.Registry
	Workflows             *workflowRuntime
	WallpaperRefresh      func(context.Context) (int, error)
	ActiveSubscribeSearch func(context.Context) (int, error)
	Logger                *slog.Logger
}

// schedulerRuntime 把标准 V2 核心后台服务、已启用插件与定时工作流投影到 `/dashboard/schedule`，
// 并把 `GET /system/runscheduler?jobid=...` 与 `/dashboard/schedule/{id}/progress` 映射到真实执行逻辑。
// Go 内部的 River outbox 补偿扫描（媒体入库确认、刮削恢复、通知漏投恢复、对账与租约恢复等）
// 保持在后台静默运行，不再塞入面向用户的服务列表。
type schedulerRuntime struct {
	jobs         *jobs.Manager
	cookieCloud  httpapi.CookieCloudSyncer
	mediaServers schedulerMediaServerLister
	dirMonitor   directoryMonitorRunner
	location     *time.Location

	envSettings           *config.EnvironmentSettings
	store                 *database.Store
	metadata              *metadata.Coordinator
	discover              *metadata.Discover
	eventBus              *events.Bus
	plugins               *pluginengine.Registry
	workflows             *workflowRuntime
	wallpaperRefresh      func(context.Context) (int, error)
	activeSubscribeSearch func(context.Context) (int, error)
	logger                *slog.Logger

	startedAt              time.Time
	nowFn                  func() time.Time
	holdDuration           time.Duration
	baseCtx                context.Context
	subscribeSearchRunning atomic.Bool

	taskMu sync.RWMutex
	tasks  map[string]*customTaskState
}

func newSchedulerRuntime(
	manager *jobs.Manager,
	cookieCloud httpapi.CookieCloudSyncer,
	mediaServers schedulerMediaServerLister,
	dirMonitor directoryMonitorRunner,
	loc *time.Location,
) *schedulerRuntime {
	if manager == nil && cookieCloud == nil && dirMonitor == nil {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}
	return &schedulerRuntime{
		jobs:         manager,
		cookieCloud:  cookieCloud,
		mediaServers: mediaServers,
		dirMonitor:   dirMonitor,
		location:     loc,
		startedAt:    time.Now().UTC(),
		nowFn:        time.Now,
		holdDuration: defaultCustomTriggeredHoldDuration,
		tasks:        make(map[string]*customTaskState, 12),
	}
}

func (s *schedulerRuntime) Configure(extras schedulerRuntimeExtras) {
	if s == nil {
		return
	}
	s.envSettings = extras.EnvSettings
	s.store = extras.Store
	s.metadata = extras.Metadata
	s.discover = extras.Discover
	s.eventBus = extras.EventBus
	s.plugins = extras.Plugins
	s.workflows = extras.Workflows
	s.wallpaperRefresh = extras.WallpaperRefresh
	s.activeSubscribeSearch = extras.ActiveSubscribeSearch
	s.logger = extras.Logger
}

func (s *schedulerRuntime) currentTime() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Start 启动非 River 托管的真实周期后台服务（随机壁纸缓存、CookieCloud同步、订阅全量搜索、启用插件巡检）
// 并动态同步 `SITEDATA_REFRESH_INTERVAL` 等运行时配置。
func (s *schedulerRuntime) Start(ctx context.Context) {
	if s == nil || ctx == nil {
		return
	}
	s.baseCtx = ctx
	now := s.currentTime()
	s.syncSiteDataRefreshInterval()
	s.armPeriodicNextRun("random_wallpager", defaultWallpaperScheduleInterval, now)
	if ccInterval := s.cookieCloudInterval(); ccInterval > 0 {
		// 对齐 V2 scheduler.py:533：CookieCloud 首次同步在启动后 5 分钟触发，后续按 COOKIECLOUD_INTERVAL 周期执行。
		s.armPeriodicNextRun("cookiecloud", 5*time.Minute, now)
	}
	if subInterval := s.subscribeSearchInterval(); subInterval > 0 {
		s.armPeriodicNextRun("subscribe_search", subInterval, now)
	}
	s.armPeriodicNextRun("new_subscribe_search", defaultNewSubscribeSearchInterval, now)
	s.armPeriodicNextRun("subscribe_tmdb", defaultSubscribeTMDBInterval, now)
	s.armPeriodicNextRun("subscribe_follow", defaultSubscribeFollowInterval, now)
	// 对齐 V2 scheduler.py:724 / 703：订阅日历缓存首次在启动后 2 分钟，推荐缓存首次在启动后 5 秒。
	s.armPeriodicNextRun("subscribe_calendar_cache", 2*time.Minute, now)
	s.armPeriodicNextRun("recommend_refresh", 5*time.Second, now)
	if s.isDataCleanupEnabled() {
		s.armPeriodicNextRun("data_cleanup", defaultDataCleanupInterval, now)
	}
	s.armPeriodicNextRun("plugin:"+pluginengine.PluginAutoSubscribe, defaultAutoSubscribeScheduleInterval, now)
	s.armPeriodicNextRun("plugin:"+pluginengine.PluginSiteStatistic, s.siteDataRefreshInterval(), now)

	// 对齐 V2 scheduler.py:649：启动后延迟 1 秒预热一次登录壁纸缓存，不阻塞主启动路径。
	if s.wallpaperRefresh != nil && s.isWallpaperEnabled() {
		go func() {
			timer := time.NewTimer(1 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if s.isWallpaperEnabled() {
					s.executeWallpaperRefresh(ctx, false)
				}
			}
		}()
	}

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case tickNow := <-ticker.C:
				s.tickPeriodicServices(ctx, tickNow)
			}
		}
	}()
}

func (s *schedulerRuntime) tickPeriodicServices(ctx context.Context, now time.Time) {
	if s == nil || ctx.Err() != nil {
		return
	}
	s.syncSiteDataRefreshInterval()

	if s.wallpaperRefresh != nil && s.isWallpaperEnabled() {
		if s.shouldFirePeriodic("random_wallpager", defaultWallpaperScheduleInterval, now) {
			go s.executeWallpaperRefresh(ctx, false)
		}
	}

	if s.cookieCloud != nil {
		if interval := s.cookieCloudInterval(); interval > 0 {
			if s.shouldFirePeriodic("cookiecloud", interval, now) {
				go func() {
					runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
					defer cancel()
					_, _ = s.runCookieCloudSync(runCtx, false)
				}()
			}
		}
	}

	if s.isSubscribeSearchEnabled() {
		if interval := s.subscribeSearchInterval(); interval > 0 {
			if s.shouldFirePeriodic("subscribe_search", interval, now) {
				go s.executeSubscribeSearch(ctx, false)
			}
		}
	}

	if s.shouldFirePeriodic("new_subscribe_search", defaultNewSubscribeSearchInterval, now) {
		go func() { _ = s.executeNewSubscribeSearch(ctx, false) }()
	}
	if s.shouldFirePeriodic("subscribe_tmdb", defaultSubscribeTMDBInterval, now) {
		go func() { _ = s.executeSubscribeTMDBRefresh(ctx, false) }()
	}
	if s.shouldFirePeriodic("subscribe_follow", defaultSubscribeFollowInterval, now) {
		go func() { _ = s.executeSubscribeFollow(ctx, false) }()
	}
	if s.isDataCleanupEnabled() && s.shouldFirePeriodic("data_cleanup", defaultDataCleanupInterval, now) {
		go func() { _ = s.executeDataCleanup(ctx, false) }()
	}
	if s.shouldFirePeriodic("subscribe_calendar_cache", defaultSubscribeCalendarCacheInterval, now) {
		go func() { _ = s.executeSubscribeCalendarCache(ctx, false) }()
	}
	if s.shouldFirePeriodic("recommend_refresh", defaultRecommendRefreshInterval, now) {
		go func() { _ = s.executeRecommendRefresh(ctx, false) }()
	}

	if s.plugins != nil {
		for _, plugin := range s.plugins.List() {
			if !isScheduledPluginActive(plugin) {
				continue
			}
			// site_signin 与 cloud_backup 由 River PeriodicJob 调度，其余启用插件在此统一按周期巡检。
			if plugin.ID == pluginengine.PluginSiteSignIn || plugin.ID == pluginengine.PluginCloudBackup {
				continue
			}
			interval := s.pluginPeriodicInterval(plugin)
			if interval <= 0 {
				continue
			}
			taskID := "plugin:" + plugin.ID
			if s.shouldFirePeriodic(taskID, interval, now) {
				pid := plugin.ID
				pname := plugin.Name
				go s.executePluginAction(ctx, pid, pname, false)
			}
		}
	}
}

func (s *schedulerRuntime) syncSiteDataRefreshInterval() {
	if s == nil || s.jobs == nil || s.envSettings == nil {
		return
	}
	desired := s.siteDataRefreshInterval()
	if desired > 0 && s.jobs.SiteUserDataRefreshInterval() != desired {
		if err := s.jobs.SetSiteUserDataRefreshInterval(desired); err != nil && s.logger != nil {
			s.logger.Warn("同步站点数据刷新周期失败", "interval", desired.String(), "error", err)
		}
	}
}

// ListSchedules 投影面向用户的标准 MoviePilot V2 服务、已启用插件与定时工作流。
func (s *schedulerRuntime) ListSchedules(ctx context.Context) []httpapi.ScheduleInfo {
	if s == nil {
		return []httpapi.ScheduleInfo{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.currentTime()
	s.syncSiteDataRefreshInterval()

	riverByID := make(map[string]jobs.ScheduledJob, 12)
	var mediaServerJobs []jobs.ScheduledJob
	if s.jobs != nil {
		for _, job := range s.jobs.ScheduledJobs(now) {
			if strings.HasPrefix(job.ID, "mediaserver_sync:") {
				mediaServerJobs = append(mediaServerJobs, job)
				continue
			}
			riverByID[job.ID] = job
		}
	}

	items := make([]httpapi.ScheduleInfo, 0, 12)

	// 1. 订阅刷新 (subscribe_refresh) —— 对齐 V2 scheduler.py：spider 模式显示"订阅刷新"，rss 模式显示"RSS订阅刷新"
	if rssJob, ok := riverByID["subscribe_refresh"]; ok {
		name := strings.TrimSpace(rssJob.Name)
		if name == "" {
			name = "订阅刷新"
		}
		items = append(items, httpapi.ScheduleInfo{
			ID:       "subscribe_refresh",
			Name:     name,
			Provider: "[系统]",
			Status:   rssJob.Status,
			NextRun:  formatScheduleNextRun(now, rssJob.NextRun, s.location),
		})
	}

	// 2. 订阅搜索 (subscribe_search) —— 严格按 SUBSCRIBE_SEARCH 开关展示
	if s.isSubscribeSearchEnabled() {
		status := "等待"
		if s.isCustomTaskRunning("subscribe_search", now) || (s.jobs != nil && s.jobs.IsJobRunning("subscribe_search", now)) {
			status = "正在运行"
		}
		nextAt := s.nextPeriodicRun("subscribe_search", s.subscribeSearchInterval(), now)
		items = append(items, httpapi.ScheduleInfo{
			ID:       "subscribe_search",
			Name:     "订阅搜索",
			Provider: "[系统]",
			Status:   status,
			NextRun:  formatScheduleNextRun(now, nextAt, s.location),
		})
	}

	// 3. 下载文件整理 (transfer) —— 合并下载对账、整理恢复与目录监控扫描
	if info, ok := s.buildTransferScheduleInfo(now, riverByID); ok {
		items = append(items, info)
	}

	// 4. 站点数据刷新 (sitedata_refresh)
	if siteJob, ok := riverByID["site_refresh"]; ok {
		items = append(items, httpapi.ScheduleInfo{
			ID:       "sitedata_refresh",
			Name:     "站点数据刷新",
			Provider: "[系统]",
			Status:   siteJob.Status,
			NextRun:  formatScheduleNextRun(now, siteJob.NextRun, s.location),
		})
	}

	// 5. 媒体库同步 (mediaserver_sync:<Server>)
	for _, msJob := range mediaServerJobs {
		items = append(items, httpapi.ScheduleInfo{
			ID:       msJob.ID,
			Name:     msJob.Name,
			Provider: "[系统]",
			Status:   msJob.Status,
			NextRun:  formatScheduleNextRun(now, msJob.NextRun, s.location),
		})
	}

	// 6. 随机壁纸缓存 (random_wallpager，对齐 V2 原版 ID 与前端图标表)
	if s.wallpaperRefresh != nil && s.isWallpaperEnabled() {
		status := "等待"
		if s.isCustomTaskRunning("random_wallpager", now) {
			status = "正在运行"
		}
		nextAt := s.nextPeriodicRun("random_wallpager", defaultWallpaperScheduleInterval, now)
		items = append(items, httpapi.ScheduleInfo{
			ID:       "random_wallpager",
			Name:     "随机壁纸缓存",
			Provider: "[系统]",
			Status:   status,
			NextRun:  formatScheduleNextRun(now, nextAt, s.location),
		})
	}

	// 7. 缓存清理 (clear_cache)
	if cleanJob, ok := riverByID["cleanup_sweep"]; ok {
		items = append(items, httpapi.ScheduleInfo{
			ID:       "clear_cache",
			Name:     "缓存清理",
			Provider: "[系统]",
			Status:   cleanJob.Status,
			NextRun:  formatScheduleNextRun(now, cleanJob.NextRun, s.location),
		})
	}

	// 8. CookieCloud同步 (cookiecloud) —— 仅在配置启用时展示
	if s.cookieCloud != nil {
		if interval := s.cookieCloudInterval(); interval > 0 {
			status := "等待"
			if s.isCustomTaskRunning("cookiecloud", now) {
				status = "正在运行"
			}
			nextAt := s.nextPeriodicRun("cookiecloud", interval, now)
			items = append(items, httpapi.ScheduleInfo{
				ID:       "cookiecloud",
				Name:     "CookieCloud同步",
				Provider: "[系统]",
				Status:   status,
				NextRun:  formatScheduleNextRun(now, nextAt, s.location),
			})
		}
	}

	// 8.5 新增订阅搜索 / 订阅元数据更新 / 关注的订阅分享 / 数据表清理 / 订阅日历缓存 / 推荐缓存（对齐 V2 scheduler.py）
	for _, spec := range []struct {
		id       string
		name     string
		interval time.Duration
		enabled  bool
	}{
		{"new_subscribe_search", "新增订阅搜索", defaultNewSubscribeSearchInterval, s.store != nil},
		{"subscribe_tmdb", "订阅元数据更新", defaultSubscribeTMDBInterval, s.store != nil && s.metadata != nil},
		{"subscribe_follow", "关注的订阅分享", defaultSubscribeFollowInterval, s.store != nil},
		{"data_cleanup", "数据表清理", defaultDataCleanupInterval, s.store != nil && s.isDataCleanupEnabled()},
		{"subscribe_calendar_cache", "订阅日历缓存", defaultSubscribeCalendarCacheInterval, s.store != nil && s.metadata != nil},
		{"recommend_refresh", "推荐缓存", defaultRecommendRefreshInterval, s.discover != nil},
	} {
		if !spec.enabled {
			continue
		}
		status := "等待"
		if s.isCustomTaskRunning(spec.id, now) {
			status = "正在运行"
		}
		nextAt := s.nextPeriodicRun(spec.id, spec.interval, now)
		items = append(items, httpapi.ScheduleInfo{
			ID:       spec.id,
			Name:     spec.name,
			Provider: "[系统]",
			Status:   status,
			NextRun:  formatScheduleNextRun(now, nextAt, s.location),
		})
	}

	// 9. 已安装且启用的内置插件定时任务
	if s.plugins != nil {
		for _, plugin := range s.plugins.List() {
			if !isScheduledPluginActive(plugin) {
				continue
			}
			if info, ok := s.buildPluginScheduleInfo(plugin, now, riverByID); ok {
				items = append(items, info)
			}
		}
	}

	// 10. 已启用的定时工作流 (trigger_type == "timer" && state != "P")
	if s.workflows != nil && s.workflows.store != nil {
		if wfs, err := s.workflows.store.ListEnabledTimerWorkflows(ctx); err == nil {
			for _, wf := range wfs {
				if wf.State == workflow.StatePaused || strings.TrimSpace(wf.Timer) == "" {
					continue
				}
				jobID := fmt.Sprintf("workflow:%d", wf.ID)
				status := "等待"
				if wf.State == workflow.StateRunning || s.isCustomTaskRunning(jobID, now) {
					status = "正在运行"
				}
				nextAt := nextWorkflowCronTime(wf.Timer, now.In(s.location))
				items = append(items, httpapi.ScheduleInfo{
					ID:       jobID,
					Name:     wf.Name,
					Provider: "[工作流]",
					Status:   status,
					NextRun:  formatScheduleNextRun(now, nextAt, s.location),
				})
			}
		}
	}

	return items
}

func (s *schedulerRuntime) buildTransferScheduleInfo(
	now time.Time,
	riverByID map[string]jobs.ScheduledJob,
) (httpapi.ScheduleInfo, bool) {
	_, hasReconcile := riverByID["download_reconcile"]
	_, hasSweep := riverByID["transfer_sweep"]
	var dmInfo httpapi.ScheduleInfo
	hasDM := false
	if s.dirMonitor != nil {
		dmInfo, hasDM = s.dirMonitor.ScheduleInfo(now, s.location)
	}
	if !hasReconcile && !hasSweep && !hasDM {
		return httpapi.ScheduleInfo{}, false
	}

	running := s.isCustomTaskRunning("transfer", now)
	var earliest time.Time
	if job, ok := riverByID["download_reconcile"]; ok {
		if job.Status == "正在运行" {
			running = true
		}
		if !job.NextRun.IsZero() && (earliest.IsZero() || job.NextRun.Before(earliest)) {
			earliest = job.NextRun
		}
	}
	if job, ok := riverByID["transfer_sweep"]; ok {
		if job.Status == "正在运行" {
			running = true
		}
		if !job.NextRun.IsZero() && (earliest.IsZero() || job.NextRun.Before(earliest)) {
			earliest = job.NextRun
		}
	}
	if hasDM && dmInfo.Status == "正在运行" {
		running = true
	}

	status := "等待"
	if running {
		status = "正在运行"
	}
	nextRun := ""
	if !earliest.IsZero() {
		nextRun = formatScheduleNextRun(now, earliest, s.location)
	} else if hasDM {
		nextRun = dmInfo.NextRun
	}
	return httpapi.ScheduleInfo{
		ID:       "transfer",
		Name:     "下载文件整理",
		Provider: "[系统]",
		Status:   status,
		NextRun:  nextRun,
	}, true
}

func (s *schedulerRuntime) buildPluginScheduleInfo(
	plugin pluginengine.Plugin,
	now time.Time,
	riverByID map[string]jobs.ScheduledJob,
) (httpapi.ScheduleInfo, bool) {
	switch plugin.ID {
	case pluginengine.PluginSiteSignIn:
		if job, ok := riverByID["site_signin"]; ok {
			status := job.Status
			if s.isCustomTaskRunning("plugin:"+plugin.ID, now) {
				status = "正在运行"
			}
			return httpapi.ScheduleInfo{
				ID:       "plugin:" + plugin.ID,
				Name:     "站点自动签到",
				Provider: plugin.Name,
				Status:   status,
				NextRun:  formatScheduleNextRun(now, job.NextRun, s.location),
			}, true
		}
	case pluginengine.PluginCloudBackup:
		if job, ok := riverByID["backup_sweep"]; ok {
			status := job.Status
			if s.isCustomTaskRunning("plugin:"+plugin.ID, now) {
				status = "正在运行"
			}
			return httpapi.ScheduleInfo{
				ID:       "plugin:" + plugin.ID,
				Name:     "系统自动备份",
				Provider: plugin.Name,
				Status:   status,
				NextRun:  formatScheduleNextRun(now, job.NextRun, s.location),
			}, true
		}
	}

	interval := s.pluginPeriodicInterval(plugin)
	if interval <= 0 {
		return httpapi.ScheduleInfo{}, false
	}
	taskID := "plugin:" + plugin.ID
	status := "等待"
	if s.isCustomTaskRunning(taskID, now) {
		status = "正在运行"
	}
	taskName := plugin.Name
	switch plugin.ID {
	case pluginengine.PluginSiteStatistic:
		taskName = "站点数据统计刷新"
	case pluginengine.PluginAutoSubscribe:
		taskName = "自动订阅助手巡检"
	}
	nextAt := s.nextPeriodicRun(taskID, interval, now)
	return httpapi.ScheduleInfo{
		ID:       taskID,
		Name:     taskName,
		Provider: plugin.Name,
		Status:   status,
		NextRun:  formatScheduleNextRun(now, nextAt, s.location),
	}, true
}

// RunScheduler 将 V2 服务 ID（含别名、`mediaserver_sync:<Server>`、`plugin:<id>`、`workflow:<id>`）映射到真实执行逻辑。
func (s *schedulerRuntime) RunScheduler(ctx context.Context, jobID string) (bool, error) {
	ok, err := s.runSchedulerInner(ctx, jobID)
	if err != nil {
		s.emitSystemError(strings.TrimSpace(jobID), err)
	}
	return ok, err
}

func (s *schedulerRuntime) runSchedulerInner(ctx context.Context, jobID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return false, nil
	}
	lower := strings.ToLower(id)

	if strings.HasPrefix(lower, "mediaserver_sync:") {
		rawServer := strings.TrimSpace(id[len("mediaserver_sync:"):])
		if rawServer == "" || s.jobs == nil {
			return false, nil
		}
		server := s.resolveMediaServerName(rawServer)
		return true, s.jobs.EnqueueMediaServerSync(ctx, server)
	}

	if strings.HasPrefix(lower, "plugin:") {
		pluginID := strings.TrimSpace(id[len("plugin:"):])
		return s.triggerPluginSchedule(ctx, pluginID)
	}

	if strings.HasPrefix(lower, "workflow:") {
		rawWFID := strings.TrimSpace(id[len("workflow:"):])
		wfID, err := strconv.Atoi(rawWFID)
		if err != nil || wfID <= 0 || s.workflows == nil || s.workflows.store == nil {
			return false, nil
		}
		wf, found, getErr := s.workflows.store.GetWorkflow(ctx, wfID)
		if getErr != nil || !found {
			return false, getErr
		}
		taskID := fmt.Sprintf("workflow:%d", wfID)
		s.markCustomTaskTriggered(taskID, fmt.Sprintf("正在准备执行工作流: %s...", wf.Name))
		go func() {
			runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			s.beginCustomTask(taskID, 20, fmt.Sprintf("正在执行工作流: %s...", wf.Name))
			ok, msg := s.workflows.RunWorkflowWithTrigger(runCtx, wfID, true, "timer")
			if !ok && strings.TrimSpace(msg) != "" {
				s.finishCustomTask(taskID, "工作流执行结束: "+msg)
				return
			}
			s.finishCustomTask(taskID, fmt.Sprintf("工作流执行完成: %s", wf.Name))
		}()
		return true, nil
	}

	switch lower {
	case "probe", "site_probe":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueProbe(ctx)

	case "cookiecloud":
		if s.cookieCloud != nil {
			_, err := s.runCookieCloudSync(ctx, true)
			return true, err
		}
		if s.jobs != nil {
			return true, s.jobs.EnqueueProbe(ctx)
		}
		return false, nil

	case "organization", "organize", "transfer", "transfer_sweep":
		triggered := false
		if s.dirMonitor != nil {
			_ = s.dirMonitor.TriggerScan(ctx)
			triggered = true
		}
		if s.jobs != nil {
			_ = s.jobs.EnqueueDownloadReconcile(ctx)
			err := s.jobs.EnqueueOrganizationSweep(ctx)
			s.markCustomTaskTriggered("transfer", "正在扫描下载任务与待整理目录...")
			return true, err
		}
		if triggered {
			s.markCustomTaskTriggered("transfer", "正在扫描待整理目录...")
		}
		return triggered, nil

	case "directory_monitor", "monitor":
		if s.dirMonitor == nil {
			return false, nil
		}
		return true, s.dirMonitor.TriggerScan(ctx)

	case "subscribe_refresh", "rss", "rss_sweep":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueRSSSweep(ctx, time.Now().UTC())

	case "subscribe_search", "subscribe":
		if s.isSubscribeSearchEnabled() && s.activeSubscribeSearch != nil {
			s.markCustomTaskTriggered("subscribe_search", "正在准备搜索所有活动订阅...")
			runParent := s.baseCtx
			if runParent == nil {
				runParent = context.Background()
			}
			go s.executeSubscribeSearch(runParent, true)
			if s.jobs != nil {
				_ = s.jobs.EnqueueSubscriptionSearchSweep(ctx)
			}
			return true, nil
		}
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueSubscriptionSearchSweep(ctx)

	case "site_refresh", "site_userdata", "userdata_refresh", "sitedata_refresh":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueSiteUserDataRefresh(ctx)

	case "site_signin", "signin":
		if s.plugins != nil {
			if snap, err := s.plugins.Get(pluginengine.PluginSiteSignIn); err == nil && snap.Installed && snap.Enabled {
				return s.triggerPluginSchedule(ctx, pluginengine.PluginSiteSignIn)
			}
		}
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueSiteSigninSweep(ctx)

	case "mediaserver_sync":
		if s.jobs == nil || s.mediaServers == nil {
			return false, nil
		}
		servers := s.mediaServers.EnabledServerNames()
		if len(servers) == 0 {
			return false, nil
		}
		for _, server := range servers {
			if err := s.jobs.EnqueueMediaServerSync(ctx, server); err != nil {
				return true, err
			}
		}
		return true, nil

	case "random_wallpager", "random_wallpapers", "wallpaper", "wallpapers":
		if s.wallpaperRefresh == nil {
			return false, nil
		}
		s.markCustomTaskTriggered("random_wallpager", "正在准备刷新随机壁纸缓存...")
		go s.executeWallpaperRefresh(context.Background(), true)
		return true, nil

	case "download_reconcile", "reconcile":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueDownloadReconcile(ctx)

	case "media_index_sweep", "media_index":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueMediaIndexSweep(ctx)

	case "scrape", "scrape_sweep":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueScrapeSweep(ctx)

	case "notification_sweep":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueNotificationSweep(ctx)

	case "backup", "backup_sweep", "cloud_backup":
		if s.plugins != nil {
			if snap, err := s.plugins.Get(pluginengine.PluginCloudBackup); err == nil && snap.Installed && snap.Enabled {
				return s.triggerPluginSchedule(ctx, pluginengine.PluginCloudBackup)
			}
		}
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueBackupSweep(ctx, "", 7)

	case "new_subscribe_search":
		s.markCustomTaskTriggered("new_subscribe_search", "正在准备搜索新增订阅...")
		go func() { _ = s.executeNewSubscribeSearch(context.Background(), true) }()
		return true, nil

	case "subscribe_tmdb":
		s.markCustomTaskTriggered("subscribe_tmdb", "正在准备更新订阅元数据...")
		go func() { _ = s.executeSubscribeTMDBRefresh(context.Background(), true) }()
		return true, nil

	case "subscribe_follow":
		s.markCustomTaskTriggered("subscribe_follow", "正在检查关注的订阅分享...")
		go func() { _ = s.executeSubscribeFollow(context.Background(), true) }()
		return true, nil

	case "data_cleanup":
		s.markCustomTaskTriggered("data_cleanup", "正在准备清理过期数据表...")
		go func() { _ = s.executeDataCleanup(context.Background(), true) }()
		return true, nil

	case "subscribe_calendar_cache":
		s.markCustomTaskTriggered("subscribe_calendar_cache", "正在准备刷新订阅日历缓存...")
		go func() { _ = s.executeSubscribeCalendarCache(context.Background(), true) }()
		return true, nil

	case "recommend_refresh":
		s.markCustomTaskTriggered("recommend_refresh", "正在准备刷新推荐缓存...")
		go func() { _ = s.executeRecommendRefresh(context.Background(), true) }()
		return true, nil

	case "cleanup", "cleanup_sweep", "clear_cache":
		if s.jobs == nil {
			return false, nil
		}
		return true, s.jobs.EnqueueCleanupSweep(ctx)
	}

	// 允许直接传已启用插件的 ID（如 `auto_subscribe`、`site_statistic`）
	if s.plugins != nil {
		if _, err := s.plugins.Get(lower); err == nil {
			return s.triggerPluginSchedule(ctx, lower)
		}
	}

	return false, nil
}

func (s *schedulerRuntime) triggerPluginSchedule(ctx context.Context, pluginID string) (bool, error) {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid == "" {
		return false, nil
	}
	switch pid {
	case pluginengine.PluginSiteSignIn:
		if s.jobs != nil {
			s.markCustomTaskTriggered("plugin:"+pid, "正在准备执行站点自动签到...")
			return true, s.jobs.EnqueueSiteSigninSweep(ctx)
		}
	case pluginengine.PluginCloudBackup:
		if s.plugins != nil {
			if _, err := s.plugins.Get(pid); err == nil {
				s.markCustomTaskTriggered("plugin:"+pid, "正在准备执行系统自动备份...")
				_, runErr := s.plugins.Run(ctx, pid, pluginengine.ActionRun, nil)
				if runErr == nil {
					return true, nil
				}
				if s.jobs == nil {
					return true, runErr
				}
			}
		}
		if s.jobs != nil {
			s.markCustomTaskTriggered("plugin:"+pid, "正在准备执行系统自动备份...")
			return true, s.jobs.EnqueueBackupSweep(ctx, "", 7)
		}
	}

	if s.plugins == nil {
		return false, nil
	}
	snap, err := s.plugins.Get(pid)
	if err != nil {
		return false, nil
	}
	s.markCustomTaskTriggered("plugin:"+pid, fmt.Sprintf("正在准备运行插件: %s...", snap.Name))
	go s.executePluginAction(context.Background(), pid, snap.Name, true)
	return true, nil
}

func (s *schedulerRuntime) runCookieCloudSync(ctx context.Context, manual bool) (string, error) {
	s.beginCustomTask("cookiecloud", 20, "正在同步 CookieCloud 站点凭据...")
	msg, err := s.cookieCloud.SyncCookieCloud(ctx)
	if err != nil {
		s.finishCustomTaskWithMode("cookiecloud", "CookieCloud 同步失败", manual)
		return "", err
	}
	doneText := "CookieCloud 同步完成"
	if trimmed := strings.TrimSpace(msg); trimmed != "" {
		doneText = trimmed
	}
	s.finishCustomTaskWithMode("cookiecloud", doneText, manual)
	return msg, nil
}

func (s *schedulerRuntime) executeWallpaperRefresh(parentCtx context.Context, manual bool) {
	if s == nil || s.wallpaperRefresh == nil {
		return
	}
	runCtx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()
	s.beginCustomTask("random_wallpager", 25, "正在拉取并缓存随机登录壁纸...")
	count, err := s.wallpaperRefresh(runCtx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("刷新随机壁纸缓存失败", "error", err)
		}
		s.finishCustomTaskWithMode("random_wallpager", "随机壁纸缓存刷新失败", manual)
		return
	}
	s.finishCustomTaskWithMode("random_wallpager", fmt.Sprintf("随机壁纸缓存完成（已缓存 %d 张壁纸）", count), manual)
}

func (s *schedulerRuntime) executeSubscribeSearch(parentCtx context.Context, manual bool) {
	if s == nil || s.activeSubscribeSearch == nil {
		return
	}
	if !s.subscribeSearchRunning.CompareAndSwap(false, true) {
		if s.logger != nil {
			s.logger.Info("订阅搜索正在执行中，跳过重复触发")
		}
		return
	}
	defer s.subscribeSearchRunning.Store(false)
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	s.beginCustomTask("subscribe_search", 15, "正在检索所有活动订阅资源...")
	count, err := s.activeSubscribeSearch(parentCtx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("执行全量订阅搜索失败", "error", err)
		}
		s.finishCustomTaskWithMode("subscribe_search", "订阅搜索执行结束", manual)
		return
	}
	s.finishCustomTaskWithMode("subscribe_search", fmt.Sprintf("订阅搜索完成（已检查 %d 个订阅）", count), manual)
}

func (s *schedulerRuntime) executePluginAction(parentCtx context.Context, pluginID, pluginName string, manual bool) {
	if s == nil || s.plugins == nil {
		return
	}
	taskID := "plugin:" + pluginID
	runCtx, cancel := context.WithTimeout(parentCtx, 5*time.Minute)
	defer cancel()
	s.beginCustomTask(taskID, 20, fmt.Sprintf("正在运行插件任务: %s...", pluginName))
	res, err := s.plugins.Run(runCtx, pluginID, pluginengine.ActionRun, nil)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("插件定时任务执行失败", "plugin", pluginID, "error", err)
		}
		s.finishCustomTaskWithMode(taskID, fmt.Sprintf("%s 执行失败", pluginName), manual)
		return
	}
	msg := strings.TrimSpace(res.Message)
	if msg == "" {
		msg = fmt.Sprintf("%s 执行完成", pluginName)
	}
	s.finishCustomTaskWithMode(taskID, msg, manual)
}

// ScheduleProgress 查询指定后台服务（含别名、`mediaserver_sync:<Server>`、`plugin:<id>`、`workflow:<id>`）的实时进度。
func (s *schedulerRuntime) ScheduleProgress(ctx context.Context, jobID string) (httpapi.ScheduleProgress, bool) {
	if s == nil {
		return httpapi.ScheduleProgress{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	id := strings.TrimSpace(jobID)
	if id == "" {
		return httpapi.ScheduleProgress{}, false
	}
	now := s.currentTime()
	lower := strings.ToLower(id)

	if strings.HasPrefix(lower, "mediaserver_sync:") {
		rawServer := strings.TrimSpace(id[len("mediaserver_sync:"):])
		if rawServer == "" || s.jobs == nil {
			return httpapi.ScheduleProgress{}, false
		}
		server := s.resolveMediaServerName(rawServer)
		prog, ok := s.jobs.JobProgress("mediaserver_sync:"+server, now)
		if !ok {
			return httpapi.ScheduleProgress{}, false
		}
		return httpapi.ScheduleProgress{Enable: prog.Enable, Value: prog.Value, Text: prog.Text}, true
	}

	if strings.HasPrefix(lower, "plugin:") {
		pid := strings.ToLower(strings.TrimSpace(id[len("plugin:"):]))
		return s.pluginProgress(pid, now)
	}

	if strings.HasPrefix(lower, "workflow:") {
		rawWFID := strings.TrimSpace(id[len("workflow:"):])
		wfID, err := strconv.Atoi(rawWFID)
		if err != nil || wfID <= 0 || s.workflows == nil || s.workflows.store == nil {
			return httpapi.ScheduleProgress{}, false
		}
		wf, found, getErr := s.workflows.store.GetWorkflow(ctx, wfID)
		if getErr != nil || !found {
			return httpapi.ScheduleProgress{}, false
		}
		taskID := fmt.Sprintf("workflow:%d", wfID)
		if wf.State == workflow.StateRunning {
			text := "正在执行工作流: " + wf.Name
			if strings.TrimSpace(wf.CurrentAction) != "" {
				text = fmt.Sprintf("正在执行工作流 %s (%s)...", wf.Name, wf.CurrentAction)
			}
			return httpapi.ScheduleProgress{Enable: true, Value: 50, Text: text}, true
		}
		if prog, ok := s.customTaskSnapshot(taskID, now); ok {
			return prog, true
		}
		return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true
	}

	switch lower {
	case "directory_monitor", "monitor":
		return s.directoryMonitorProgress(now)

	case "cookiecloud":
		if s.cookieCloud == nil {
			return httpapi.ScheduleProgress{}, false
		}
		if prog, ok := s.customTaskSnapshot("cookiecloud", now); ok {
			return prog, true
		}
		return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true

	case "random_wallpager", "random_wallpapers", "wallpaper", "wallpapers":
		if s.wallpaperRefresh == nil {
			return httpapi.ScheduleProgress{}, false
		}
		if prog, ok := s.customTaskSnapshot("random_wallpager", now); ok {
			return prog, true
		}
		return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true

	case "subscribe_search", "subscribe":
		if prog, ok := s.customTaskSnapshot("subscribe_search", now); ok && prog.Enable {
			return prog, true
		}
		if s.jobs != nil {
			if prog, ok := s.jobs.JobProgress("subscribe_search", now); ok {
				return httpapi.ScheduleProgress{Enable: prog.Enable, Value: prog.Value, Text: prog.Text}, true
			}
		}
		if s.isSubscribeSearchEnabled() {
			return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true
		}
		return httpapi.ScheduleProgress{}, false

	case "organization", "organize", "transfer", "transfer_sweep":
		if s.jobs != nil {
			if prog, ok := s.jobs.JobProgress("download_reconcile", now); ok && prog.Enable {
				return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
			}
			if prog, ok := s.jobs.JobProgress("transfer_sweep", now); ok && prog.Enable {
				return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
			}
		}
		if dmProg, dmOK := s.directoryMonitorProgress(now); dmOK && dmProg.Enable {
			return dmProg, true
		}
		if prog, ok := s.customTaskSnapshot("transfer", now); ok && prog.Enable {
			return prog, true
		}
		if s.jobs != nil {
			if prog, ok := s.jobs.JobProgress("transfer_sweep", now); ok {
				return httpapi.ScheduleProgress{Enable: prog.Enable, Value: prog.Value, Text: prog.Text}, true
			}
		}
		if dmProg, dmOK := s.directoryMonitorProgress(now); dmOK {
			return dmProg, true
		}
		return httpapi.ScheduleProgress{}, false

	case "mediaserver_sync":
		if s.jobs == nil {
			return httpapi.ScheduleProgress{}, false
		}
		if prog, ok := s.jobs.JobProgress("mediaserver_sync", now); ok && prog.Enable {
			return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
		}
		if s.mediaServers != nil {
			servers := s.mediaServers.EnabledServerNames()
			for _, server := range servers {
				if prog, ok := s.jobs.JobProgress("mediaserver_sync:"+server, now); ok && prog.Enable {
					return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
				}
			}
			if len(servers) > 0 {
				return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true
			}
		}
		return httpapi.ScheduleProgress{}, false
	}

	canonical := canonicalRiverScheduleID(lower)
	if canonical != "" && s.jobs != nil {
		if prog, ok := s.jobs.JobProgress(canonical, now); ok {
			return httpapi.ScheduleProgress{
				Enable: prog.Enable,
				Value:  prog.Value,
				Text:   prog.Text,
			}, true
		}
	}

	if s.plugins != nil {
		if prog, ok := s.pluginProgress(lower, now); ok {
			return prog, true
		}
	}

	return httpapi.ScheduleProgress{}, false
}

func (s *schedulerRuntime) pluginProgress(pluginID string, now time.Time) (httpapi.ScheduleProgress, bool) {
	if pluginID == "" {
		return httpapi.ScheduleProgress{}, false
	}
	switch pluginID {
	case pluginengine.PluginSiteSignIn:
		if s.jobs != nil {
			if prog, ok := s.jobs.JobProgress("site_signin", now); ok && prog.Enable {
				return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
			}
		}
	case pluginengine.PluginCloudBackup:
		if s.jobs != nil {
			if prog, ok := s.jobs.JobProgress("backup_sweep", now); ok && prog.Enable {
				return httpapi.ScheduleProgress{Enable: true, Value: prog.Value, Text: prog.Text}, true
			}
		}
	}
	if prog, ok := s.customTaskSnapshot("plugin:"+pluginID, now); ok {
		return prog, true
	}
	if s.plugins != nil {
		if _, err := s.plugins.Get(pluginID); err == nil {
			return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true
		}
	}
	return httpapi.ScheduleProgress{}, false
}

func (s *schedulerRuntime) resolveMediaServerName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if s != nil && s.mediaServers != nil {
		for _, candidate := range s.mediaServers.EnabledServerNames() {
			if strings.EqualFold(strings.TrimSpace(candidate), trimmed) {
				return strings.TrimSpace(candidate)
			}
		}
	}
	return trimmed
}

func (s *schedulerRuntime) directoryMonitorProgress(now time.Time) (httpapi.ScheduleProgress, bool) {
	if s == nil || s.dirMonitor == nil {
		return httpapi.ScheduleProgress{}, false
	}
	if reader, ok := s.dirMonitor.(directoryMonitorProgressReader); ok {
		return reader.ScanProgress(now)
	}
	info, ok := s.dirMonitor.ScheduleInfo(now, s.location)
	if !ok {
		return httpapi.ScheduleProgress{}, false
	}
	if info.Status == "正在运行" {
		return httpapi.ScheduleProgress{Enable: true, Value: 50, Text: "正在扫描监控目录..."}, true
	}
	return httpapi.ScheduleProgress{Enable: false, Value: 0, Text: ""}, true
}

func (s *schedulerRuntime) taskLocked(taskID string) *customTaskState {
	if s.tasks == nil {
		s.tasks = make(map[string]*customTaskState, 12)
	}
	st, ok := s.tasks[taskID]
	if !ok {
		st = &customTaskState{}
		s.tasks[taskID] = st
	}
	return st
}

func (s *schedulerRuntime) markCustomTaskTriggered(taskID, text string) {
	if s == nil || taskID == "" {
		return
	}
	now := s.currentTime()
	s.taskMu.Lock()
	st := s.taskLocked(taskID)
	if s.holdDuration > 0 {
		st.holdUntil = now.Add(s.holdDuration)
	}
	if st.runningCount == 0 {
		st.value = 10
		if strings.TrimSpace(text) != "" {
			st.text = strings.TrimSpace(text)
		}
	}
	s.taskMu.Unlock()
}

func (s *schedulerRuntime) beginCustomTask(taskID string, value float64, text string) {
	if s == nil || taskID == "" {
		return
	}
	s.taskMu.Lock()
	st := s.taskLocked(taskID)
	st.runningCount++
	if value > 0 {
		st.value = value
	}
	if strings.TrimSpace(text) != "" {
		st.text = strings.TrimSpace(text)
	}
	s.taskMu.Unlock()
}

func (s *schedulerRuntime) finishCustomTask(taskID, text string) {
	s.finishCustomTaskWithMode(taskID, text, false)
}

func (s *schedulerRuntime) finishCustomTaskWithMode(taskID, text string, manualHold bool) {
	if s == nil || taskID == "" {
		return
	}
	now := s.currentTime()
	s.taskMu.Lock()
	st := s.taskLocked(taskID)
	if st.runningCount > 0 {
		st.runningCount--
	}
	if st.runningCount == 0 {
		st.value = 100
		if manualHold && s.holdDuration > 0 {
			hold := now.Add(s.holdDuration)
			if hold.After(st.holdUntil) {
				st.holdUntil = hold
			}
		}
	}
	if strings.TrimSpace(text) != "" {
		st.text = strings.TrimSpace(text)
	}
	s.taskMu.Unlock()
}

func (s *schedulerRuntime) isCustomTaskRunning(taskID string, now time.Time) bool {
	snap, ok := s.customTaskSnapshot(taskID, now)
	return ok && snap.Enable
}

func (s *schedulerRuntime) customTaskSnapshot(taskID string, now time.Time) (httpapi.ScheduleProgress, bool) {
	if s == nil || taskID == "" {
		return httpapi.ScheduleProgress{}, false
	}
	s.taskMu.RLock()
	defer s.taskMu.RUnlock()
	st, ok := s.tasks[taskID]
	if !ok {
		return httpapi.ScheduleProgress{}, false
	}
	active := st.runningCount > 0 || (!st.holdUntil.IsZero() && now.Before(st.holdUntil))
	return httpapi.ScheduleProgress{
		Enable: active,
		Value:  st.value,
		Text:   st.text,
	}, true
}

func (s *schedulerRuntime) armPeriodicNextRun(taskID string, interval time.Duration, now time.Time) {
	if s == nil || interval <= 0 {
		return
	}
	s.taskMu.Lock()
	st := s.taskLocked(taskID)
	if st.nextRunAt.IsZero() {
		st.nextRunAt = now.Add(interval)
	}
	s.taskMu.Unlock()
}

func (s *schedulerRuntime) nextPeriodicRun(taskID string, interval time.Duration, now time.Time) time.Time {
	if interval <= 0 {
		return time.Time{}
	}
	if s == nil {
		return now.Add(interval)
	}
	s.taskMu.RLock()
	var nextAt time.Time
	if st, ok := s.tasks[taskID]; ok {
		nextAt = st.nextRunAt
	}
	s.taskMu.RUnlock()
	if !nextAt.IsZero() && nextAt.After(now) {
		return nextAt
	}
	base := s.startedAt
	if base.IsZero() || now.Before(base) {
		return now.Add(interval)
	}
	steps := now.Sub(base)/interval + 1
	return base.Add(steps * interval)
}

func (s *schedulerRuntime) shouldFirePeriodic(taskID string, interval time.Duration, now time.Time) bool {
	if s == nil || interval <= 0 {
		return false
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	st := s.taskLocked(taskID)
	if st.nextRunAt.IsZero() {
		st.nextRunAt = now.Add(interval)
		return false
	}
	if now.Before(st.nextRunAt) {
		return false
	}
	st.nextRunAt = now.Add(interval)
	return st.runningCount == 0
}

func (s *schedulerRuntime) envSnapshot() map[string]any {
	if s == nil || s.envSettings == nil {
		return nil
	}
	return s.envSettings.Snapshot()
}

func (s *schedulerRuntime) isSubscribeSearchEnabled() bool {
	snap := s.envSnapshot()
	if snap == nil {
		return false
	}
	return envAnyBool(snap["SUBSCRIBE_SEARCH"], false)
}

func (s *schedulerRuntime) subscribeSearchInterval() time.Duration {
	snap := s.envSnapshot()
	hours := envAnyInt64(snap["SUBSCRIBE_SEARCH_INTERVAL"], 24)
	if hours <= 0 {
		return defaultSubscribeSearchScheduleInterval
	}
	return time.Duration(hours) * time.Hour
}

func (s *schedulerRuntime) siteDataRefreshInterval() time.Duration {
	snap := s.envSnapshot()
	hours := envAnyInt64(snap["SITEDATA_REFRESH_INTERVAL"], int64(jobs.DefaultSiteUserDataRefreshHours))
	if hours <= 0 {
		return defaultSiteDataScheduleInterval
	}
	return time.Duration(hours) * time.Hour
}

func (s *schedulerRuntime) cookieCloudInterval() time.Duration {
	snap := s.envSnapshot()
	if snap == nil {
		return defaultCookieCloudScheduleInterval
	}
	if _, exists := snap["COOKIECLOUD_INTERVAL"]; !exists {
		return defaultCookieCloudScheduleInterval
	}
	minutes := envAnyInt64(snap["COOKIECLOUD_INTERVAL"], 1440)
	if minutes <= 0 {
		return 0
	}
	return time.Duration(minutes) * time.Minute
}

func (s *schedulerRuntime) isWallpaperEnabled() bool {
	snap := s.envSnapshot()
	if snap == nil {
		return true
	}
	raw, exists := snap["WALLPAPER"]
	if !exists {
		return true
	}
	if raw == nil {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
	switch mode {
	case "", "none", "off", "false":
		return false
	default:
		return true
	}
}

func (s *schedulerRuntime) pluginPeriodicInterval(plugin pluginengine.Plugin) time.Duration {
	if hours := pluginConfigInt(plugin.Config, "interval_hours"); hours > 0 {
		return time.Duration(hours) * time.Hour
	}
	switch plugin.ID {
	case pluginengine.PluginAutoSubscribe:
		return defaultAutoSubscribeScheduleInterval
	case pluginengine.PluginSiteStatistic:
		return s.siteDataRefreshInterval()
	default:
		return defaultPluginScheduleInterval
	}
}

func isScheduledPluginActive(plugin pluginengine.Plugin) bool {
	if !plugin.Installed || !plugin.Enabled {
		return false
	}
	hasRun := false
	for _, act := range plugin.Actions {
		if act == pluginengine.ActionRun {
			hasRun = true
			break
		}
	}
	if !hasRun {
		return false
	}
	if rawEnabled, exists := plugin.Config["enabled"]; exists {
		if enabled, ok := rawEnabled.(bool); ok && !enabled {
			return false
		}
	}
	return true
}

func envAnyBool(v any, fallback bool) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		trimmed := strings.ToLower(strings.TrimSpace(typed))
		if trimmed == "true" || trimmed == "1" || trimmed == "yes" {
			return true
		}
		if trimmed == "false" || trimmed == "0" || trimmed == "no" || trimmed == "" {
			return false
		}
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	}
	return fallback
}

func envAnyInt64(v any, fallback int64) int64 {
	switch typed := v.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func canonicalRiverScheduleID(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "subscribe_refresh", "rss", "rss_sweep":
		return "subscribe_refresh"
	case "subscribe_search", "subscribe":
		return "subscribe_search"
	case "download_reconcile", "reconcile":
		return "download_reconcile"
	case "media_index_sweep", "media_index":
		return "media_index_sweep"
	case "scrape", "scrape_sweep":
		return "scrape_sweep"
	case "notification_sweep":
		return "notification_sweep"
	case "site_refresh", "site_userdata", "userdata_refresh", "sitedata_refresh":
		return "site_refresh"
	case "site_signin", "signin":
		return "site_signin"
	case "backup", "backup_sweep", "cloud_backup":
		return "backup_sweep"
	case "new_subscribe_search", "subscribe_tmdb", "subscribe_follow", "data_cleanup", "subscribe_calendar_cache", "recommend_refresh":
		return id
	case "cleanup", "cleanup_sweep", "clear_cache":
		return "cleanup_sweep"
	default:
		return ""
	}
}

// formatScheduleNextRun 对齐原版 MoviePilot V2 `StringUtils.str_secends` 时间差格式（不含“后”后缀），
// 同时满足桌面端「下一次执行时间」表格列与移动端 `mobileWaitingAfter`（`{time}之后` / `In {time}`）模板。
func formatScheduleNextRun(now, next time.Time, _ *time.Location) string {
	if next.IsZero() {
		return ""
	}
	diff := next.Sub(now)
	if diff <= 0 {
		return "1秒"
	}
	totalSec := int64(diff.Round(time.Second) / time.Second)
	if totalSec <= 0 {
		totalSec = 1
	}
	days := totalSec / 86400
	rem := totalSec % 86400
	hours := rem / 3600
	rem %= 3600
	minutes := rem / 60
	seconds := rem % 60

	var b strings.Builder
	if days > 0 {
		fmt.Fprintf(&b, "%d天", days)
	}
	if hours > 0 {
		fmt.Fprintf(&b, "%d小时", hours)
	}
	if minutes > 0 {
		fmt.Fprintf(&b, "%d分", minutes)
	}
	if seconds > 0 && days == 0 && hours == 0 {
		fmt.Fprintf(&b, "%d秒", seconds)
	}
	if b.Len() == 0 {
		return "1秒"
	}
	return b.String()
}

// nextWorkflowCronTime 计算给定 Cron 表达式在 `from` 之后的下一次触发时刻。
func nextWorkflowCronTime(expr string, from time.Time) time.Time {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return time.Time{}
	}
	cand := from.Truncate(time.Minute).Add(time.Minute)
	// 先按分钟扫描 8 天窗口（覆盖全部每分钟/每小时/每日/每周任务）。
	const fastMinutes = 8 * 24 * 60
	for i := 0; i < fastMinutes; i++ {
		if matchWorkflowCron(expr, cand) {
			return cand
		}
		cand = cand.Add(time.Minute)
	}
	// 对月度/年度低频 Cron 继续按小时与分钟推进最多 366 天。
	limit := from.Add(366 * 24 * time.Hour)
	for cand.Before(limit) {
		if matchWorkflowCron(expr, cand) {
			return cand
		}
		cand = cand.Add(15 * time.Minute)
	}
	return time.Time{}
}
