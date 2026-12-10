package jobs

import (
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

const (
	// V2 app/scheduler.py:593 + app/utils/timer.py:117 爬虫模式订阅刷新默认参数：
	// 每日 32 次随机执行，限定在 07:00–23:00 之间（夜间不执行），相邻间隔 20–40 分钟。
	SubscribeModeSpider        = "spider"
	SubscribeModeRSS           = "rss"
	DefaultSpiderNumExecutions = 32
	DefaultSpiderBeginHour     = 7
	DefaultSpiderEndHour       = 23
	DefaultSpiderMinInterval   = 20 * time.Minute
	DefaultSpiderMaxInterval   = 40 * time.Minute
)

// NormalizeSubscribeMode 将运行期订阅模式规范化为 "spider" 或 "rss"（对齐 V2 config.py:327）。
func NormalizeSubscribeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SubscribeModeRSS:
		return SubscribeModeRSS
	default:
		return SubscribeModeSpider
	}
}

// GenerateSpiderDailySchedule 按 V2 `TimerUtils.random_scheduler(num_executions=32)` 语义
// 为指定日期生成每日随机执行时间点：
//   - 数量固定为 32 次
//   - 所有时间点均落在当地时区 07:00–23:00 之间（夜间 23:01–06:59 不执行）
//   - 相邻两次执行间隔随机取 20–40 分钟（含两端）
//   - 时间严格递增，按日重新随机生成
func GenerateSpiderDailySchedule(day time.Time, loc *time.Location, randIntn func(int) int) []time.Time {
	if loc == nil {
		loc = time.Local
	}
	if randIntn == nil {
		randIntn = rand.IntN
	}
	localDay := day.In(loc)
	year, month, date := localDay.Date()

	const (
		numExec      = DefaultSpiderNumExecutions
		beginMinutes = DefaultSpiderBeginHour * 60
		endMinutes   = DefaultSpiderEndHour * 60
		minStep      = int(DefaultSpiderMinInterval / time.Minute)
		maxStep      = int(DefaultSpiderMaxInterval / time.Minute)
		// targetMinEnd 使末次触发自然落在 22:00–23:00 之间，避免随机游走过早结束或越过 23:00。
		targetMinEnd = endMinutes - 60
	)

	slots := make([]time.Time, 0, numExec)
	cur := beginMinutes
	for i := range numExec {
		remaining := numExec - 1 - i
		lo := max(minStep, targetMinEnd-cur-remaining*maxStep)
		hi := min(maxStep, endMinutes-cur-remaining*minStep)
		if hi < lo {
			hi = lo
		}
		step := lo
		if span := hi - lo + 1; span > 1 {
			step = lo + randIntn(span)
		}
		cur += step
		slots = append(slots, time.Date(year, month, date, cur/60, cur%60, 0, 0, loc))
	}
	return slots
}

type spiderDayKey struct {
	year  int
	month time.Month
	day   int
}

func makeSpiderDayKey(t time.Time) spiderDayKey {
	y, m, d := t.Date()
	return spiderDayKey{year: y, month: m, day: d}
}

// SpiderRandomSchedule 实现 river.PeriodicSchedule，在 SUBSCRIBE_MODE=spider 下
// 每日按 07:00–23:00、32 次、间隔 20–40 分钟重新生成随机触发时刻，并缓存当日与次日计划，
// 保证 `/dashboard/schedule` 展示的下次执行时间稳定且与实际触发点一致。
type SpiderRandomSchedule struct {
	loc      *time.Location
	randIntn func(int) int

	mu    sync.Mutex
	plans map[spiderDayKey][]time.Time
}

// NewSpiderRandomSchedule 创建使用指定时区的爬虫模式每日随机调度器。
func NewSpiderRandomSchedule(loc *time.Location) *SpiderRandomSchedule {
	return newSpiderRandomScheduleWithRand(loc, nil)
}

func newSpiderRandomScheduleWithRand(loc *time.Location, randIntn func(int) int) *SpiderRandomSchedule {
	if loc == nil {
		loc = time.Local
	}
	return &SpiderRandomSchedule{
		loc:      loc,
		randIntn: randIntn,
		plans:    make(map[spiderDayKey][]time.Time, 2),
	}
}

// Next 返回严格晚于 currentTime 的下一次随机执行时间（实现 river.PeriodicSchedule）。
func (s *SpiderRandomSchedule) Next(currentTime time.Time) time.Time {
	if s == nil {
		return currentTime.Add(rssSweepInterval)
	}
	localNow := currentTime.In(s.loc)

	s.mu.Lock()
	defer s.mu.Unlock()

	todaySlots := s.slotsLocked(localNow)
	for _, slot := range todaySlots {
		if slot.After(localNow) {
			return slot
		}
	}

	// 今日 32 次均已执行完（例如 23:00 之后）：生成并缓存明日计划，返回明日首个 07:xx 触发时刻。
	tomorrow := time.Date(localNow.Year(), localNow.Month(), localNow.Day()+1, 0, 0, 0, 0, s.loc)
	tomorrowSlots := s.slotsLocked(tomorrow)
	if len(tomorrowSlots) > 0 {
		return tomorrowSlots[0]
	}
	return tomorrow.Add(DefaultSpiderBeginHour * time.Hour)
}

// DaySlots 返回指定日期已缓存（或新生成）的 32 个随机触发时刻副本。
func (s *SpiderRandomSchedule) DaySlots(day time.Time) []time.Time {
	if s == nil {
		return nil
	}
	localDay := day.In(s.loc)
	s.mu.Lock()
	defer s.mu.Unlock()
	slots := s.slotsLocked(localDay)
	out := make([]time.Time, len(slots))
	copy(out, slots)
	return out
}

func (s *SpiderRandomSchedule) slotsLocked(localDay time.Time) []time.Time {
	key := makeSpiderDayKey(localDay)
	if existing, ok := s.plans[key]; ok {
		return existing
	}
	// 仅保留最近 2 天（当日与次日），防止长时间运行占用内存。
	if len(s.plans) >= 2 {
		todayKey := makeSpiderDayKey(localDay)
		for k := range s.plans {
			if k != todayKey {
				delete(s.plans, k)
			}
		}
	}
	slots := GenerateSpiderDailySchedule(localDay, s.loc, s.randIntn)
	s.plans[key] = slots
	return slots
}
