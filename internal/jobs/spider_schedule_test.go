package jobs

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestGenerateSpiderDailyScheduleInvariants(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	day := time.Date(2026, 12, 11, 10, 0, 0, 0, loc)
	windowStart := time.Date(2026, 12, 11, DefaultSpiderBeginHour, 0, 0, 0, loc)
	windowEnd := time.Date(2026, 12, 11, DefaultSpiderEndHour, 0, 0, 0, loc)

	for seed := uint64(1); seed <= 500; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		slots := GenerateSpiderDailySchedule(day, loc, rng.IntN)

		if len(slots) != DefaultSpiderNumExecutions {
			t.Fatalf("seed=%d len(slots) = %d, want %d", seed, len(slots), DefaultSpiderNumExecutions)
		}
		for i, slot := range slots {
			if slot.Before(windowStart) || slot.After(windowEnd) {
				t.Fatalf("seed=%d slot[%d]=%v out of [07:00, 23:00]", seed, i, slot)
			}
			if slot.Hour() < DefaultSpiderBeginHour || slot.Hour() > DefaultSpiderEndHour ||
				(slot.Hour() == DefaultSpiderEndHour && slot.Minute() > 0) {
				t.Fatalf("seed=%d slot[%d]=%v falls in forbidden nighttime window", seed, i, slot)
			}
			if i == 0 {
				firstGap := slot.Sub(windowStart)
				if firstGap < DefaultSpiderMinInterval || firstGap > DefaultSpiderMaxInterval {
					t.Fatalf("seed=%d first slot gap = %v, want [20m, 40m]", seed, firstGap)
				}
				continue
			}
			gap := slot.Sub(slots[i-1])
			if gap < DefaultSpiderMinInterval || gap > DefaultSpiderMaxInterval {
				t.Fatalf("seed=%d gap[%d]=%v (%v -> %v), want [20m, 40m]", seed, i, gap, slots[i-1], slot)
			}
		}
	}
}

func TestSpiderRandomScheduleDailyRegenerationAndNightSkip(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	rng := rand.New(rand.NewPCG(42, 99))
	sched := newSpiderRandomScheduleWithRand(loc, rng.IntN)

	// 1. 凌晨 02:30 查询：应跳到当日 07:20–07:40 的首次触发点，夜间不执行。
	night := time.Date(2026, 12, 11, 2, 30, 0, 0, loc)
	first := sched.Next(night)
	day1Slots := sched.DaySlots(night)
	if len(day1Slots) != DefaultSpiderNumExecutions {
		t.Fatalf("day1 slots = %d, want %d", len(day1Slots), DefaultSpiderNumExecutions)
	}
	if !first.Equal(day1Slots[0]) {
		t.Fatalf("Next(02:30) = %v, want first slot %v", first, day1Slots[0])
	}

	// 2. 从首个时间点逐次推进，应严格遍历完当日全部 32 个时间点。
	cur := first
	for i := 1; i < len(day1Slots); i++ {
		next := sched.Next(cur)
		if !next.Equal(day1Slots[i]) {
			t.Fatalf("step %d: Next(%v) = %v, want %v", i, cur, next, day1Slots[i])
		}
		cur = next
	}

	// 3. 当日末次触发后（23:05），应跳过整个夜间并返回明日首个 07:xx 时间点，且连续查询保持稳定。
	lateNight := time.Date(2026, 12, 11, 23, 5, 0, 0, loc)
	nextMorning1 := sched.Next(lateNight)
	nextMorning2 := sched.Next(lateNight.Add(time.Minute))
	if !nextMorning1.Equal(nextMorning2) {
		t.Fatalf("repeated Next() after 23:00 drifted: %v vs %v", nextMorning1, nextMorning2)
	}
	if nextMorning1.Day() != 12 || nextMorning1.Hour() != 7 {
		t.Fatalf("Next(23:05) = %v, want next day 07:xx", nextMorning1)
	}

	// 4. 每日重新生成：次日的 32 个时分组合应与前一日独立随机生成。
	day2Slots := sched.DaySlots(nextMorning1)
	if len(day2Slots) != DefaultSpiderNumExecutions {
		t.Fatalf("day2 slots = %d, want %d", len(day2Slots), DefaultSpiderNumExecutions)
	}
	sameOffsets := true
	for i := range day1Slots {
		if day1Slots[i].Hour() != day2Slots[i].Hour() || day1Slots[i].Minute() != day2Slots[i].Minute() {
			sameOffsets = false
			break
		}
	}
	if sameOffsets {
		t.Fatal("day2 spider schedule unexpectedly repeated identical hour:minute slots as day1")
	}
}

func TestScheduledJobsProjectionSpiderVsRSSMode(t *testing.T) {
	t.Parallel()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	rng := rand.New(rand.NewPCG(7, 13))
	spider := newSpiderRandomScheduleWithRand(loc, rng.IntN)
	now := time.Date(2026, 12, 11, 23, 10, 0, 0, loc)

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
