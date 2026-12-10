package jobs

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

func TestGenerateSpiderScheduleMatchesV2AccumulationRule(t *testing.T) {
	t.Parallel()

	sawUnder32 := false
	sawAfter2300 := false
	for seed := uint64(1); seed <= 500; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		slots := GenerateSpiderSchedule(rng.IntN)

		if len(slots) == 0 || len(slots) > DefaultSpiderNumExecutions {
			t.Fatalf("seed=%d len(slots) = %d, want 1..%d", seed, len(slots), DefaultSpiderNumExecutions)
		}
		if len(slots) < DefaultSpiderNumExecutions {
			sawUnder32 = true
		}

		prevMinutes := DefaultSpiderBeginHour * 60
		for i, slot := range slots {
			if slot.Hour < DefaultSpiderBeginHour || slot.Hour > DefaultSpiderEndHour || slot.Minute < 0 || slot.Minute >= 60 {
				t.Fatalf("seed=%d slot[%d]=%+v out of valid [07:00..23:59]", seed, i, slot)
			}
			curMinutes := slot.Hour*60 + slot.Minute
			if curMinutes <= DefaultSpiderBeginHour*60 {
				t.Fatalf("seed=%d slot[%d]=%+v must be strictly after 07:00", seed, i, slot)
			}
			if curMinutes >= 24*60 {
				t.Fatalf("seed=%d slot[%d]=%+v crossed midnight", seed, i, slot)
			}
			gap := curMinutes - prevMinutes
			if gap < int(DefaultSpiderMinInterval/time.Minute) || gap > int(DefaultSpiderMaxInterval/time.Minute) {
				t.Fatalf("seed=%d gap[%d]=%dm (prev=%d cur=%d), want [20, 40]", seed, i, gap, prevMinutes, curMinutes)
			}
			if slot.Hour == 23 && slot.Minute > 0 {
				sawAfter2300 = true
			}
			prevMinutes = curMinutes
		}
	}
	if !sawUnder32 {
		t.Fatal("expected pure V2 accumulation to occasionally produce fewer than 32 slots when crossing midnight")
	}
	if !sawAfter2300 {
		t.Fatal("expected pure V2 accumulation to occasionally produce slots in 23:01..23:59")
	}

	// 极端边界验证：每次固定累加 40 分钟，从 07:00 起第 25 次落在 23:40，第 26 次跨午夜（00:20）停止。
	maxStepSlots := GenerateSpiderSchedule(func(n int) int { return n - 1 })
	if len(maxStepSlots) != 25 {
		t.Fatalf("constant +40m len = %d, want 25", len(maxStepSlots))
	}
	last := maxStepSlots[len(maxStepSlots)-1]
	if last.Hour != 23 || last.Minute != 40 {
		t.Fatalf("constant +40m last slot = %02d:%02d, want 23:40", last.Hour, last.Minute)
	}
}

func TestSpiderRandomScheduleReusesExactSlotsAcrossDays(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	rng := rand.New(rand.NewPCG(42, 99))
	sched := newSpiderRandomScheduleWithRand(loc, rng.IntN)
	fixedSlots := sched.Slots()
	if len(fixedSlots) == 0 || len(fixedSlots) > DefaultSpiderNumExecutions {
		t.Fatalf("fixedSlots len = %d, want 1..%d", len(fixedSlots), DefaultSpiderNumExecutions)
	}

	collectDay := func(year int, month time.Month, day int) []SpiderClockSlot {
		cur := time.Date(year, month, day, 0, 0, 0, 0, loc)
		var out []SpiderClockSlot
		for {
			next := sched.Next(cur)
			if next.Year() != year || next.Month() != month || next.Day() != day {
				break
			}
			out = append(out, SpiderClockSlot{Hour: next.Hour(), Minute: next.Minute()})
			cur = next
		}
		return out
	}

	day1 := collectDay(2026, 12, 11)
	day2 := collectDay(2026, 12, 12)
	day3 := collectDay(2026, 12, 13)

	if !reflect.DeepEqual(day1, fixedSlots) {
		t.Fatalf("day1 slots = %v, want fixedSlots %v", day1, fixedSlots)
	}
	if !reflect.DeepEqual(day2, day1) {
		t.Fatalf("day2 slots = %v, want identical to day1 %v", day2, day1)
	}
	if !reflect.DeepEqual(day3, day1) {
		t.Fatalf("day3 slots = %v, want identical to day1 %v", day3, day1)
	}
}

func TestSetSubscribeRefreshScheduleRegeneratesOnModeOrConfigChange(t *testing.T) {
	t.Parallel()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	bundle := newFakePeriodicJobBundle(10)
	mgr := &Manager{
		rssSweepEnabled:       true,
		rssPeriodicJobs:       bundle,
		rssPeriodicHandle:     10,
		rssPeriodicRegistered: true,
		rssPeriodicInterval:   30 * time.Minute,
	}

	// 1. 初始化为 spider 模式，生成第一套固定时/分列表。
	if err := mgr.SetSubscribeRefreshSchedule(SubscribeModeSpider, 30*time.Minute, loc); err != nil {
		t.Fatalf("SetSubscribeRefreshSchedule(spider) error = %v", err)
	}
	firstSlots := mgr.SubscribeSpiderSlots()
	if len(firstSlots) == 0 || len(firstSlots) > DefaultSpiderNumExecutions {
		t.Fatalf("firstSlots len = %d", len(firstSlots))
	}

	// 2. 切换为 rss 模式再切回 spider 模式，应重新生成一套新时刻表。
	if err := mgr.SetSubscribeRefreshSchedule(SubscribeModeRSS, 15*time.Minute, loc); err != nil {
		t.Fatalf("SetSubscribeRefreshSchedule(rss) error = %v", err)
	}
	if got := mgr.SubscribeSpiderSlots(); got != nil {
		t.Fatalf("rss mode SubscribeSpiderSlots = %v, want nil", got)
	}
	if err := mgr.SetSubscribeRefreshSchedule(SubscribeModeSpider, 15*time.Minute, loc); err != nil {
		t.Fatalf("SetSubscribeRefreshSchedule(spider again) error = %v", err)
	}
	secondSlots := mgr.SubscribeSpiderSlots()
	if len(secondSlots) == 0 || len(secondSlots) > DefaultSpiderNumExecutions {
		t.Fatalf("secondSlots len = %d", len(secondSlots))
	}

	// 3. 在 spider 模式下再次触发配置重建（模拟 CONFIG_WATCH 变更），应重新生成新时刻表。
	changed := !reflect.DeepEqual(firstSlots, secondSlots)
	for attempt := 0; attempt < 5 && !changed; attempt++ {
		if err := mgr.SetSubscribeRefreshSchedule(SubscribeModeSpider, 15*time.Minute, loc); err != nil {
			t.Fatalf("regenerate spider schedule error = %v", err)
		}
		if !reflect.DeepEqual(firstSlots, mgr.SubscribeSpiderSlots()) {
			changed = true
		}
	}
	if !changed {
		t.Fatal("SetSubscribeRefreshSchedule did not regenerate spider slots on config change")
	}
}

func TestScheduledJobsProjectionSpiderVsRSSMode(t *testing.T) {
	t.Parallel()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	rng := rand.New(rand.NewPCG(7, 13))
	spider := newSpiderRandomScheduleWithRand(loc, rng.IntN)
	now := time.Date(2026, 12, 11, 23, 55, 0, 0, loc)

	spiderMgr := &Manager{
		startedAt:           now.Add(-time.Hour),
		rssSweepEnabled:     true,
		rssSubscribeMode:    SubscribeModeSpider,
		rssSpiderSchedule:   spider,
		rssPeriodicInterval: 30 * time.Minute,
	}
	spiderJobs := spiderMgr.ScheduledJobs(now)
	if len(spiderJobs) != 1 {
		t.Fatalf("spider ScheduledJobs len = %d, want 1", len(spiderJobs))
	}
	if spiderJobs[0].ID != "subscribe_refresh" || spiderJobs[0].Name != "订阅刷新" {
		t.Fatalf("spider job = %+v, want ID=subscribe_refresh Name=订阅刷新", spiderJobs[0])
	}
	wantSpiderNext := spider.Next(now)
	if !spiderJobs[0].NextRun.Equal(wantSpiderNext) {
		t.Fatalf("spider NextRun = %v, want %v", spiderJobs[0].NextRun, wantSpiderNext)
	}

	rssMgr := &Manager{
		startedAt:           now.Add(-20 * time.Minute),
		rssSweepEnabled:     true,
		rssSubscribeMode:    SubscribeModeRSS,
		rssPeriodicInterval: 30 * time.Minute,
	}
	rssJobs := rssMgr.ScheduledJobs(now)
	if len(rssJobs) != 1 {
		t.Fatalf("rss ScheduledJobs len = %d, want 1", len(rssJobs))
	}
	if rssJobs[0].ID != "subscribe_refresh" || rssJobs[0].Name != "RSS订阅刷新" {
		t.Fatalf("rss job = %+v, want ID=subscribe_refresh Name=RSS订阅刷新", rssJobs[0])
	}
	wantRSSNext := now.Add(10 * time.Minute)
	if !rssJobs[0].NextRun.Equal(wantRSSNext) {
		t.Fatalf("rss NextRun = %v, want %v", rssJobs[0].NextRun, wantRSSNext)
	}
}
