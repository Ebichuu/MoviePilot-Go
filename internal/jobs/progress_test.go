package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
)

type progressCaptureSearchHandler struct {
	onRun func(ctx context.Context)
}

func (h progressCaptureSearchHandler) HandleSubscriptionSearch(ctx context.Context, _ time.Time) error {
	ReportProgress(ctx, 55, "正在检索订阅 #12...")
	if h.onRun != nil {
		h.onRun(ctx)
	}
	return nil
}

func TestManagerJobProgressAndScheduleRunningStatus(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	manager := &Manager{
		startedAt:                 now.Add(-5 * time.Minute),
		subscriptionSearchEnabled: true,
		cleanupSweepEnabled:       true,
	}

	// 未运行前，已知调度任务返回 Enable=false，未知任务返回 found=false
	prog, ok := manager.JobProgress("subscribe_search", now)
	if !ok || prog.Enable {
		t.Fatalf("idle subscribe_search progress=(%+v, %v), want Enable=false, ok=true", prog, ok)
	}
	if _, ok := manager.JobProgress("unknown_schedule", now); ok {
		t.Fatal("expected unknown_schedule to return ok=false")
	}

	// 进入运行态后，ScheduledJobs 投影为 "正在运行"，进度接口返回实时百分比与文案
	manager.BeginJobProgress("subscribe_search", 15, "正在准备订阅搜索...")
	manager.UpdateJobProgress("subscribe_search", 42.5, "正在匹配站点资源 (3/7)...")

	items := manager.ScheduledJobs(now)
	var searchJob *ScheduledJob
	for i := range items {
		if items[i].ID == "subscribe_search" {
			searchJob = &items[i]
		}
	}
	if searchJob == nil || searchJob.Status != "正在运行" {
		t.Fatalf("ScheduledJobs subscribe_search=%+v, want Status=正在运行", searchJob)
	}

	prog, ok = manager.JobProgress("subscribe_search", now)
	if !ok || !prog.Enable || prog.Value != 42.5 || prog.Text != "正在匹配站点资源 (3/7)..." {
		t.Fatalf("active progress=(%+v, %v)", prog, ok)
	}

	// 完成后恢复为 "等待"，Enable=false, Value=100
	manager.FinishJobProgress("subscribe_search", "订阅搜索完成")
	prog, ok = manager.JobProgress("subscribe_search", now)
	if !ok || prog.Enable || prog.Value != 100 || prog.Text != "订阅搜索完成" {
		t.Fatalf("finished progress=(%+v, %v)", prog, ok)
	}
	for _, item := range manager.ScheduledJobs(now) {
		if item.ID == "subscribe_search" && item.Status != "等待" {
			t.Fatalf("finished ScheduledJobs status=%q, want 等待", item.Status)
		}
	}
}

func TestWorkerReportsContextProgressDuringWork(t *testing.T) {
	t.Parallel()

	tracker := newProgressTracker()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	var midSnap JobProgress
	var midOK bool
	worker := &subscriptionSearchWorker{
		progress: tracker,
		now:      func() time.Time { return now },
		handler: progressCaptureSearchHandler{
			onRun: func(_ context.Context) {
				midSnap, midOK = tracker.snapshot("subscribe_search", time.Now())
			},
		},
	}

	err := worker.Work(context.Background(), &river.Job[SubscriptionSearchSweepArgs]{
		Args: SubscriptionSearchSweepArgs{Key: subscriptionSearchKey, Cutoff: now},
	})
	if err != nil {
		t.Fatalf("worker.Work: %v", err)
	}
	if !midOK || !midSnap.Enable || midSnap.Value != 55 || midSnap.Text != "正在检索订阅 #12..." {
		t.Fatalf("mid-execution snapshot=(%+v, %v)", midSnap, midOK)
	}

	finalSnap, finalOK := tracker.snapshot("subscribe_search", time.Now())
	if !finalOK || finalSnap.Enable || finalSnap.Value != 100 || finalSnap.Text != "订阅搜索完成" {
		t.Fatalf("post-execution snapshot=(%+v, %v)", finalSnap, finalOK)
	}
}

func TestProgressTrackerPreservesTriggeredHoldAndAliases(t *testing.T) {
	t.Parallel()

	manager := &Manager{
		startedAt:                  time.Now().Add(-10 * time.Minute),
		siteUserDataRefreshEnabled: true,
		cleanupSweepEnabled:        true,
	}

	// V2 前端别名应映射到同一份进度状态。
	if prog, ok := manager.JobProgress("sitedata_refresh", time.Now()); !ok || prog.Enable {
		t.Fatalf("idle sitedata_refresh progress=(%+v, %v)", prog, ok)
	}
	if prog, ok := manager.JobProgress("clear_cache", time.Now()); !ok || prog.Enable {
		t.Fatalf("idle clear_cache progress=(%+v, %v)", prog, ok)
	}

	// 手工触发后即使任务瞬间完成，3 秒窗口内仍应保持 Enable=true 且进度 100%，供前端 1s 轮询感知状态切换。
	tracker := manager.ensureProgressTracker()
	tracker.markTriggered("clear_cache", "正在准备清理缓存...")
	manager.BeginJobProgress("cleanup_sweep", 30, "正在清理缓存...")
	manager.FinishJobProgress("cleanup_sweep", "缓存清理完成")

	withinHold := time.Now().Add(1 * time.Second)
	snap, ok := manager.JobProgress("clear_cache", withinHold)
	if !ok || !snap.Enable || snap.Value != 100 || snap.Text != "缓存清理完成" {
		t.Fatalf("within hold progress=(%+v, %v), want Enable=true Value=100", snap, ok)
	}

	afterHold := time.Now().Add(defaultTriggeredHoldDuration + time.Second)
	snapAfter, okAfter := manager.JobProgress("clear_cache", afterHold)
	if !okAfter || snapAfter.Enable || snapAfter.Value != 100 {
		t.Fatalf("after hold progress=(%+v, %v), want Enable=false Value=100", snapAfter, okAfter)
	}
}
