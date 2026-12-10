package jobs

import (
	"math/rand/v2"
	"strings"
	"time"
)

const (
	// V2 app/scheduler.py:593 + app/utils/timer.py:117 爬虫模式订阅刷新默认参数：
	// 启动时从 07:00 起每次累加随机 20–40 分钟，跨过 23 点或午夜即停（最多 32 次），
	// 生成的固定时/分列表每日沿用，仅在重启或 CONFIG_WATCH 配置变更时重新生成。
	SubscribeModeSpider        = "spider"
	SubscribeModeRSS           = "rss"
	DefaultSpiderNumExecutions = 32
	DefaultSpiderBeginHour     = 7
	DefaultSpiderEndHour       = 23
	DefaultSpiderMinInterval   = 20 * time.Minute
	DefaultSpiderMaxInterval   = 40 * time.Minute
)

// SpiderClockSlot 表示爬虫模式每日固定沿用的触发时刻（对应 V2 cron(hour=..., minute=...)）。
type SpiderClockSlot struct {
	Hour   int
	Minute int
}

// NormalizeSubscribeMode 将运行期订阅模式规范化为 "spider" 或 "rss"（对齐 V2 config.py:327）。
func NormalizeSubscribeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SubscribeModeRSS:
		return SubscribeModeRSS
	default:
		return SubscribeModeSpider
	}
}

// GenerateSpiderSchedule 严格复刻 V2 `TimerUtils.random_scheduler(num_executions=32)`：
//   - 从 07:00 开始，每次往后累加随机 20–40 分钟（randint(20, 40)，含两端）
//   - 若累加后小时数 > 23 或小时数小于上一次（跨过午夜），立即停止且本次不计入
//   - 最多生成 32 个时间点，不强制凑满 32 次，最后一次可落在 22:00–23:59
func GenerateSpiderSchedule(randIntn func(int) int) []SpiderClockSlot {
	if randIntn == nil {
		randIntn = rand.IntN
	}
	const (
		numExec   = DefaultSpiderNumExecutions
		beginHour = DefaultSpiderBeginHour
		endHour   = DefaultSpiderEndHour
		minStep   = int(DefaultSpiderMinInterval / time.Minute)
		maxStep   = int(DefaultSpiderMaxInterval / time.Minute)
	)
	span := maxStep - minStep + 1
	slots := make([]SpiderClockSlot, 0, numExec)
	curMinutes := beginHour * 60
	for range numExec {
		step := minStep + randIntn(span)
		lastHour := curMinutes / 60
		nextMinutes := curMinutes + step
		if nextMinutes >= 24*60 {
			break
		}
		nextHour := nextMinutes / 60
		if nextHour > endHour || nextHour < lastHour {
			break
		}
		curMinutes = nextMinutes
		slots = append(slots, SpiderClockSlot{
			Hour:   curMinutes / 60,
			Minute: curMinutes % 60,
		})
	}
	return slots
}

// SpiderRandomSchedule 实现 river.PeriodicSchedule：
// 构造时按 V2 规则生成一次固定时/分列表，之后每天沿用同一套时间，
// 直到进程重启或 V2 CONFIG_WATCH 配置项变更时重建。
type SpiderRandomSchedule struct {
	loc   *time.Location
	slots []SpiderClockSlot
}

// NewSpiderRandomSchedule 创建爬虫模式固定日内随机时刻调度器。
func NewSpiderRandomSchedule(loc *time.Location) *SpiderRandomSchedule {
	return newSpiderRandomScheduleWithRand(loc, nil)
}

func newSpiderRandomScheduleWithRand(loc *time.Location, randIntn func(int) int) *SpiderRandomSchedule {
	if loc == nil {
		loc = time.Local
	}
	return &SpiderRandomSchedule{
		loc:   loc,
		slots: GenerateSpiderSchedule(randIntn),
	}
}

// Slots 返回本次运行固定沿用的每日时/分触发列表副本。
func (s *SpiderRandomSchedule) Slots() []SpiderClockSlot {
	if s == nil {
		return nil
	}
	out := make([]SpiderClockSlot, len(s.slots))
	copy(out, s.slots)
	return out
}

// Next 返回严格晚于 currentTime 的下一次固定时/分执行时刻（实现 river.PeriodicSchedule）。
func (s *SpiderRandomSchedule) Next(currentTime time.Time) time.Time {
	if s == nil || len(s.slots) == 0 {
		return currentTime.Add(rssSweepInterval)
	}
	localNow := currentTime.In(s.loc)
	year, month, day := localNow.Date()

	for _, slot := range s.slots {
		candidate := time.Date(year, month, day, slot.Hour, slot.Minute, 0, 0, s.loc)
		if candidate.After(localNow) {
			return candidate
		}
	}

	// 今日固定时刻已全部执行完，返回明日首个固定时/分（次日沿用完全相同的一套时/分）。
	first := s.slots[0]
	return time.Date(year, month, day+1, first.Hour, first.Minute, 0, 0, s.loc)
}
