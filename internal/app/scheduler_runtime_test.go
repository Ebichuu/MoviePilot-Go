package app

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

type fakeCookieCloudSyncer struct {
	called int
}

func (f *fakeCookieCloudSyncer) SyncCookieCloud(_ context.Context) (string, error) {
	f.called++
	return "CookieCloud 同步成功", nil
}

type fakeDirMonitorRunner struct {
	triggered int
}

func (f *fakeDirMonitorRunner) TriggerScan(_ context.Context) error {
	f.triggered++
	return nil
}

func (f *fakeDirMonitorRunner) ScheduleInfo(_ time.Time, _ *time.Location) (httpapi.ScheduleInfo, bool) {
	return httpapi.ScheduleInfo{
		ID:       "directory_monitor",
		Name:     "目录监控整理",
		Provider: "[系统]",
		Status:   "等待",
		NextRun:  "1分",
	}, true
}

type fakeTimerWorkflowStore struct {
	items []workflow.Workflow
}

func (f *fakeTimerWorkflowStore) ListWorkflows(context.Context) ([]workflow.Workflow, error) {
	return f.items, nil
}
func (f *fakeTimerWorkflowStore) GetWorkflow(_ context.Context, id int) (workflow.Workflow, bool, error) {
	for _, wf := range f.items {
		if wf.ID == id {
			return wf, true, nil
		}
	}
	return workflow.Workflow{}, false, nil
}
func (f *fakeTimerWorkflowStore) GetWorkflowByName(context.Context, string) (workflow.Workflow, bool, error) {
	return workflow.Workflow{}, false, nil
}
func (f *fakeTimerWorkflowStore) CreateWorkflow(context.Context, workflow.Workflow) (int, error) {
	return 0, nil
}
func (f *fakeTimerWorkflowStore) UpdateWorkflow(context.Context, workflow.Workflow) (bool, error) {
	return false, nil
}
func (f *fakeTimerWorkflowStore) DeleteWorkflow(context.Context, int) (bool, error) {
	return false, nil
}
func (f *fakeTimerWorkflowStore) DeleteWorkflowCache(context.Context, int) error { return nil }
func (f *fakeTimerWorkflowStore) SetWorkflowState(context.Context, int, string) error {
	return nil
}
func (f *fakeTimerWorkflowStore) StartWorkflow(context.Context, int) error { return nil }
func (f *fakeTimerWorkflowStore) SucceedWorkflow(context.Context, int, string, string) error {
	return nil
}
func (f *fakeTimerWorkflowStore) FailWorkflow(context.Context, int, string, string) error {
	return nil
}
func (f *fakeTimerWorkflowStore) ResetWorkflow(context.Context, int, bool) error { return nil }
func (f *fakeTimerWorkflowStore) StepWorkflow(context.Context, int, string, map[string]any, map[string]any) error {
	return nil
}
func (f *fakeTimerWorkflowStore) ListEnabledEventWorkflows(context.Context) ([]workflow.Workflow, error) {
	return nil, nil
}
func (f *fakeTimerWorkflowStore) ListEnabledTimerWorkflows(context.Context) ([]workflow.Workflow, error) {
	var out []workflow.Workflow
	for _, wf := range f.items {
		if wf.TriggerType == workflow.TriggerTimer && wf.State != workflow.StatePaused {
			out = append(out, wf)
		}
	}
	return out, nil
}

func TestSchedulerRuntimeListAndRun(t *testing.T) {
	t.Parallel()

	cc := &fakeCookieCloudSyncer{}
	dm := &fakeDirMonitorRunner{}
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	runtime := newSchedulerRuntime(nil, cc, nil, dm, time.UTC)
	runtime.nowFn = func() time.Time { return now }

	schedules := runtime.ListSchedules(context.Background())
	if len(schedules) != 2 {
		t.Fatalf("ListSchedules() len = %d, want 2: %+v", len(schedules), schedules)
	}
	if schedules[0].ID != "transfer" || schedules[0].Name != "下载文件整理" || schedules[0].Provider != "[系统]" {
		t.Fatalf("transfer schedule = %+v", schedules[0])
	}
	if schedules[1].ID != "cookiecloud" || schedules[1].Name != "CookieCloud同步" || schedules[1].Provider != "[系统]" {
		t.Fatalf("cookiecloud schedule = %+v", schedules[1])
	}

	ok, err := runtime.RunScheduler(context.Background(), "cookiecloud")
	if err != nil || !ok || cc.called != 1 {
		t.Fatalf("cookiecloud run ok=%v err=%v called=%d", ok, err, cc.called)
	}
	// 刚触发完在保持窗口内应显示正在运行与 100% 进度，推进时间后恢复等待。
	if prog, found := runtime.ScheduleProgress(context.Background(), "cookiecloud"); !found || !prog.Enable || prog.Value != 100 {
		t.Fatalf("cookiecloud active hold progress=(%+v, %v)", prog, found)
	}
	now = now.Add(5 * time.Second)
	if prog, found := runtime.ScheduleProgress(context.Background(), "cookiecloud"); !found || prog.Enable || prog.Value != 100 {
		t.Fatalf("cookiecloud post-hold progress=(%+v, %v)", prog, found)
	}

	ok, err = runtime.RunScheduler(context.Background(), "transfer")
	if err != nil || !ok || dm.triggered != 1 {
		t.Fatalf("transfer run ok=%v err=%v triggered=%d", ok, err, dm.triggered)
	}

	ok, err = runtime.RunScheduler(context.Background(), "directory_monitor")
	if err != nil || !ok || dm.triggered != 2 {
		t.Fatalf("directory_monitor run ok=%v err=%v triggered=%d", ok, err, dm.triggered)
	}

	ok, err = runtime.RunScheduler(context.Background(), "unknown_job_xyz")
	if err != nil || ok {
		t.Fatalf("unknown job ok=%v err=%v, want false, nil", ok, err)
	}
	if _, found := runtime.ScheduleProgress(context.Background(), "unknown_job_xyz"); found {
		t.Fatal("expected unknown_job_xyz progress found=false")
	}
}

func TestSchedulerRuntimeV2FilteringPluginsWorkflowsAndTriggers(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	envSettings := config.NewEnvironmentSettings(config.Config{
		ConfigDir: filepath.Join(tmpDir, "cfg"),
		Wallpaper: "tmdb",
	}, nil)

	var asaRuns atomic.Int32
	var wallpaperRuns atomic.Int32
	var activeSearchRuns atomic.Int32

	pluginReg := pluginengine.NewRegistry(pluginengine.NewMemoryStore())
	err := pluginReg.RegisterAll([]pluginengine.Definition{
		{
			Manifest: pluginengine.Manifest{ID: pluginengine.PluginAutoSubscribe, Name: "自动订阅助手", Version: "0.2.14"},
			Actions: map[string]pluginengine.ActionFunc{
				pluginengine.ActionRun: func(context.Context, pluginengine.RunInput) (pluginengine.Result, error) {
					asaRuns.Add(1)
					return pluginengine.Result{Message: "自动订阅巡检完成"}, nil
				},
			},
		},
		{
			Manifest: pluginengine.Manifest{ID: pluginengine.PluginSiteSignIn, Name: "站点自动签到", Version: "1.0.0"},
			Actions: map[string]pluginengine.ActionFunc{
				pluginengine.ActionRun: func(context.Context, pluginengine.RunInput) (pluginengine.Result, error) {
					return pluginengine.Result{Message: "签到完成"}, nil
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	// 只安装并启用 auto_subscribe，保持 site_signin 未安装。
	if err := pluginReg.Install(context.Background(), pluginengine.PluginAutoSubscribe); err != nil {
		t.Fatalf("Install auto_subscribe: %v", err)
	}
	if err := pluginReg.Enable(context.Background(), pluginengine.PluginAutoSubscribe); err != nil {
		t.Fatalf("Enable auto_subscribe: %v", err)
	}

	wfStore := &fakeTimerWorkflowStore{
		items: []workflow.Workflow{
			{ID: 1, Name: "最新电影订阅", Timer: "0 8 * * *", TriggerType: workflow.TriggerTimer, State: "S"},
			{ID: 2, Name: "暂停工作流", Timer: "*/20 * * * *", TriggerType: workflow.TriggerTimer, State: workflow.StatePaused},
		},
	}
	wfRT := newWorkflowRuntime(wfStore, nil, nil, nil, nil)

	dm := &fakeDirMonitorRunner{}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, loc)
	rt := newSchedulerRuntime(nil, nil, nil, dm, loc)
	rt.nowFn = func() time.Time { return now }
	rt.Configure(schedulerRuntimeExtras{
		EnvSettings: envSettings,
		Plugins:     pluginReg,
		Workflows:   wfRT,
		WallpaperRefresh: func(context.Context) (int, error) {
			wallpaperRuns.Add(1)
			return 8, nil
		},
		ActiveSubscribeSearch: func(context.Context) (int, error) {
			activeSearchRuns.Add(1)
			return 3, nil
		},
	})

	// SUBSCRIBE_SEARCH 默认为 false，不应展示 subscribe_search，也不应展示未安装的 site_signin 和已暂停的工作流 #2。
	list := rt.ListSchedules(context.Background())
	byID := make(map[string]httpapi.ScheduleInfo, len(list))
	for _, item := range list {
		byID[item.ID] = item
	}
	if _, exists := byID["subscribe_search"]; exists {
		t.Fatalf("SUBSCRIBE_SEARCH=false 时不应展示 subscribe_search: %+v", list)
	}
	if _, exists := byID["plugin:site_signin"]; exists {
		t.Fatalf("未启用插件不应出现在服务列表中: %+v", list)
	}
	if _, exists := byID["workflow:2"]; exists {
		t.Fatalf("已暂停工作流不应出现在服务列表中: %+v", list)
	}
	for _, expectedID := range []string{"transfer", "random_wallpager", "plugin:auto_subscribe", "workflow:1"} {
		if info, ok := byID[expectedID]; !ok || info.NextRun == "" {
			t.Fatalf("缺少标准服务 %s 或 next_run 为空: %+v", expectedID, list)
		}
	}
	if byID["workflow:1"].NextRun != "7小时" {
		t.Fatalf("workflow:1 NextRun = %q, want 7小时", byID["workflow:1"].NextRun)
	}

	// 开启 SUBSCRIBE_SEARCH=true 后应立即展示 subscribe_search，且触发运行可命中全量搜索。
	if _, err := envSettings.Update(context.Background(), map[string]any{"SUBSCRIBE_SEARCH": true}); err != nil {
		t.Fatalf("enable SUBSCRIBE_SEARCH: %v", err)
	}
	listAfter := rt.ListSchedules(context.Background())
	foundSearch := false
	for _, item := range listAfter {
		if item.ID == "subscribe_search" {
			foundSearch = true
		}
	}
	if !foundSearch {
		t.Fatalf("SUBSCRIBE_SEARCH=true 时应展示 subscribe_search: %+v", listAfter)
	}

	// 验证手动触发壁纸预热（含 random_wallpapers 别名）与插件巡检。
	if ok, err := rt.RunScheduler(context.Background(), "random_wallpapers"); !ok || err != nil {
		t.Fatalf("RunScheduler(random_wallpapers) = (%v, %v)", ok, err)
	}
	if ok, err := rt.RunScheduler(context.Background(), "plugin:auto_subscribe"); !ok || err != nil {
		t.Fatalf("RunScheduler(plugin:auto_subscribe) = (%v, %v)", ok, err)
	}
	if ok, err := rt.RunScheduler(context.Background(), "subscribe_search"); !ok || err != nil {
		t.Fatalf("RunScheduler(subscribe_search) = (%v, %v)", ok, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if wallpaperRuns.Load() == 1 && asaRuns.Load() == 1 && activeSearchRuns.Load() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if wallpaperRuns.Load() != 1 || asaRuns.Load() != 1 || activeSearchRuns.Load() != 1 {
		t.Fatalf("async runs: wallpaper=%d asa=%d search=%d", wallpaperRuns.Load(), asaRuns.Load(), activeSearchRuns.Load())
	}

	if prog, ok := rt.ScheduleProgress(context.Background(), "random_wallpager"); !ok || !prog.Enable {
		t.Fatalf("random_wallpager progress during hold = (%+v, %v)", prog, ok)
	}
	now = now.Add(5 * time.Second)
	if prog, ok := rt.ScheduleProgress(context.Background(), "random_wallpager"); !ok || prog.Enable || prog.Value != 100 {
		t.Fatalf("random_wallpager progress after hold = (%+v, %v)", prog, ok)
	}
}

func TestFormatScheduleNextRunV2Parity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		offset time.Duration
		want   string
	}{
		{0, "1秒"},
		{45 * time.Second, "45秒"},
		{24*time.Minute + 15*time.Second, "24分15秒"},
		{30 * time.Minute, "30分"},
		{5*time.Hour + 40*time.Minute + 20*time.Second, "5小时40分"},
		{6 * time.Hour, "6小时"},
		{26 * time.Hour, "1天2小时"},
	}
	for _, tc := range cases {
		if got := formatScheduleNextRun(now, now.Add(tc.offset), time.UTC); got != tc.want {
			t.Fatalf("offset=%v got=%q, want %q", tc.offset, got, tc.want)
		}
	}
}

func TestSchedulerConfigWatchFingerprint(t *testing.T) {
	t.Parallel()

	base := map[string]any{
		"SUBSCRIBE_MODE":            "spider",
		"SUBSCRIBE_RSS_INTERVAL":    int64(30),
		"COOKIECLOUD_INTERVAL":      int64(1440),
		"SITEDATA_REFRESH_INTERVAL": int64(6),
		"PROXY_HOST":                "http://127.0.0.1:7890",
	}
	fpBase := schedulerConfigWatchFingerprint(base)

	// 修改非 CONFIG_WATCH 键不应触发指纹变化。
	unrelated := map[string]any{
		"SUBSCRIBE_MODE":            "spider",
		"SUBSCRIBE_RSS_INTERVAL":    int64(30),
		"COOKIECLOUD_INTERVAL":      int64(1440),
		"SITEDATA_REFRESH_INTERVAL": int64(6),
		"PROXY_HOST":                "http://127.0.0.1:10808",
		"TMDB_IMAGE_DOMAIN":         "image.tmdb.org",
	}
	if got := schedulerConfigWatchFingerprint(unrelated); got != fpBase {
		t.Fatalf("unrelated key changed CONFIG_WATCH fingerprint")
	}

	// 修改 V2 CONFIG_WATCH 中任意关注项均应触发指纹变化。
	for _, tc := range []struct {
		key string
		val any
	}{
		{"SUBSCRIBE_MODE", "rss"},
		{"SUBSCRIBE_RSS_INTERVAL", int64(15)},
		{"COOKIECLOUD_INTERVAL", int64(720)},
		{"MEDIASERVER_SYNC_INTERVAL", int64(12)},
		{"SUBSCRIBE_SEARCH", true},
		{"DATA_CLEANUP_ENABLE", true},
		{"USAGE_STATISTIC_SHARE", false},
	} {
		mutated := map[string]any{
			"SUBSCRIBE_MODE":            "spider",
			"SUBSCRIBE_RSS_INTERVAL":    int64(30),
			"COOKIECLOUD_INTERVAL":      int64(1440),
			"SITEDATA_REFRESH_INTERVAL": int64(6),
		}
		mutated[tc.key] = tc.val
		if got := schedulerConfigWatchFingerprint(mutated); got == fpBase {
			t.Fatalf("changing CONFIG_WATCH key %s did not change fingerprint", tc.key)
		}
	}
}
