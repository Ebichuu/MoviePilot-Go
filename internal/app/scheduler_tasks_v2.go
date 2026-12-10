package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const (
	defaultNewSubscribeSearchInterval     = 5 * time.Minute
	defaultSubscribeTMDBInterval          = 6 * time.Hour
	defaultSubscribeFollowInterval        = time.Hour
	defaultDataCleanupInterval            = 24 * time.Hour
	defaultSubscribeCalendarCacheInterval = 6 * time.Hour
	defaultRecommendRefreshInterval       = 24 * time.Hour
)

func (s *schedulerRuntime) emitSystemError(jobID string, err error) {
	if s == nil || s.eventBus == nil || err == nil {
		return
	}
	s.eventBus.Publish(events.Event{
		Type: events.TypeSystemError,
		Payload: map[string]any{
			"type":   "scheduler",
			"job_id": jobID,
			"error":  err.Error(),
		},
	})
}

func (s *schedulerRuntime) isDataCleanupEnabled() bool {
	if s == nil || s.envSettings == nil {
		return false
	}
	return s.envSettings.GetBool("DATA_CLEANUP_ENABLE", false)
}

func (s *schedulerRuntime) mediaServerSyncIntervalHours() int {
	if s == nil || s.envSettings == nil {
		return 6
	}
	h := s.envSettings.GetInt("MEDIASERVER_SYNC_INTERVAL", 6)
	if h <= 0 {
		return 6
	}
	return h
}

func (s *schedulerRuntime) executeNewSubscribeSearch(ctx context.Context, manual bool) error {
	const taskID = "new_subscribe_search"
	s.beginCustomTask(taskID, 15, "正在检查新增订阅并触发精准搜索...")
	var runErr error
	var count int
	if s.store != nil {
		subs, err := s.store.ListSubscriptions(ctx, "", true)
		if err != nil {
			runErr = err
		} else {
			for _, sub := range subs {
				if sub.InternalState == subscription.PendingSearch {
					count++
				}
			}
			if count > 0 && s.jobs != nil {
				runErr = s.jobs.EnqueueSubscriptionSearchSweep(ctx)
			}
		}
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultNewSubscribeSearchInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "新增订阅搜索失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("新增订阅搜索完成，待检索 %d 条", count))
	return nil
}

func (s *schedulerRuntime) executeSubscribeTMDBRefresh(ctx context.Context, manual bool) error {
	const taskID = "subscribe_tmdb"
	s.beginCustomTask(taskID, 15, "正在更新活动订阅的 TMDB 元数据...")
	var runErr error
	updated := 0
	if s.store != nil && s.metadata != nil {
		subs, err := s.store.ListSubscriptions(ctx, "", true)
		if err != nil {
			runErr = err
		} else {
			for _, sub := range subs {
				if sub.InternalState == subscription.Completed || strings.TrimSpace(sub.MediaID) == "" {
					continue
				}
				source := strings.TrimSpace(sub.MediaSource)
				if source == "" {
					source = "themoviedb"
				}
				lookupID := strings.TrimSpace(sub.MediaID)
				if strings.EqualFold(source, "themoviedb") && !strings.Contains(lookupID, ":") {
					if sub.MediaType == "电视剧" || strings.EqualFold(sub.MediaType, "tv") {
						lookupID = "tv:" + lookupID
					} else {
						lookupID = "movie:" + lookupID
					}
				}
				detail, derr := s.metadata.Detail(ctx, source, lookupID)
				if derr != nil {
					continue
				}
				cfgPatch := make(map[string]any, len(sub.Config)+4)
				for k, v := range sub.Config {
					cfgPatch[k] = v
				}
				changed := false
				if strings.TrimSpace(detail.PosterURL) != "" && cfgPatch["poster"] != strings.TrimSpace(detail.PosterURL) {
					cfgPatch["poster"] = strings.TrimSpace(detail.PosterURL)
					changed = true
				}
				if strings.TrimSpace(detail.BackdropURL) != "" && cfgPatch["backdrop"] != strings.TrimSpace(detail.BackdropURL) {
					cfgPatch["backdrop"] = strings.TrimSpace(detail.BackdropURL)
					changed = true
				}
				if strings.TrimSpace(detail.Overview) != "" && cfgPatch["description"] != strings.TrimSpace(detail.Overview) {
					cfgPatch["description"] = strings.TrimSpace(detail.Overview)
					changed = true
				}
				if changed {
					_, _ = s.store.ApplySubscriptionPublicMutation(ctx, database.SubscriptionPublicMutation{
						Username:          sub.Username,
						SubscriptionID:    sub.ID,
						ExpectedUpdatedAt: sub.UpdatedAt,
						Config:            cfgPatch,
					})
					updated++
				}
			}
		}
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultSubscribeTMDBInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "订阅元数据更新失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("订阅元数据更新完成，共刷新 %d 条", updated))
	return nil
}

func (s *schedulerRuntime) executeSubscribeFollow(ctx context.Context, manual bool) error {
	const taskID = "subscribe_follow"
	s.beginCustomTask(taskID, 20, "正在检查关注的订阅分享更新...")
	var runErr error
	followed := 0
	if s.store != nil {
		var users []string
		if found, err := s.store.GetSetting(ctx, "FollowSubscribers", &users); err != nil {
			runErr = err
		} else if found {
			followed = len(users)
		}
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultSubscribeFollowInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "关注的订阅分享检查失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("已检查 %d 位关注用户的订阅分享", followed))
	return nil
}

func (s *schedulerRuntime) executeDataCleanup(ctx context.Context, manual bool) error {
	const taskID = "data_cleanup"
	s.beginCustomTask(taskID, 20, "正在按保留策略清理过期历史数据表...")
	msgDays := 90
	dlDays := 180
	siteDays := 180
	transferDays := 1095
	if s.envSettings != nil {
		msgDays = s.envSettings.GetInt("DATA_CLEANUP_MESSAGE_DAYS", 90)
		dlDays = s.envSettings.GetInt("DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS", 180)
		siteDays = s.envSettings.GetInt("DATA_CLEANUP_SITE_USERDATA_DAYS", 180)
		transferDays = s.envSettings.GetInt("DATA_CLEANUP_TRANSFER_HISTORY_DAYS", 1095)
	}
	var deleted int64
	var runErr error
	if s.store != nil {
		deleted, runErr = s.store.CleanupExpiredData(ctx, msgDays, dlDays, siteDays, transferDays)
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultDataCleanupInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "数据表清理失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("数据表清理完成，共移除 %d 条过期记录", deleted))
	return nil
}

func (s *schedulerRuntime) executeSubscribeCalendarCache(ctx context.Context, manual bool) error {
	const taskID = "subscribe_calendar_cache"
	s.beginCustomTask(taskID, 20, "正在刷新订阅日历缓存...")
	var runErr error
	cached := 0
	if s.store != nil && s.metadata != nil {
		subs, err := s.store.ListSubscriptions(ctx, "", true)
		if err != nil {
			runErr = err
		} else {
			for _, sub := range subs {
				if sub.InternalState == subscription.Completed || strings.TrimSpace(sub.MediaID) == "" {
					continue
				}
				if sub.MediaType != "电视剧" && !strings.EqualFold(sub.MediaType, "tv") {
					continue
				}
				lookupID := strings.TrimSpace(sub.MediaID)
				if !strings.Contains(lookupID, ":") {
					lookupID = "tv:" + lookupID
				}
				if _, derr := s.metadata.Detail(ctx, "themoviedb", lookupID); derr == nil {
					cached++
				}
			}
		}
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultSubscribeCalendarCacheInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "订阅日历缓存刷新失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("订阅日历缓存已刷新，预热 %d 部剧集", cached))
	return nil
}

func (s *schedulerRuntime) executeRecommendRefresh(ctx context.Context, manual bool) error {
	const taskID = "recommend_refresh"
	s.beginCustomTask(taskID, 20, "正在预热推荐榜单缓存...")
	var runErr error
	warmed := 0
	if s.discover != nil {
		if s.discover.TMDBAvailable() {
			if items, err := s.discover.TMDBTrending(ctx, 1); err == nil {
				warmed += len(items)
			} else {
				runErr = err
			}
			if items, err := s.discover.TMDBDiscover(ctx, "movie", metadata.TMDBListQuery{Page: 1}); err == nil {
				warmed += len(items)
			} else if runErr == nil {
				runErr = err
			}
		} else if s.discover.DoubanAvailable() {
			if items, err := s.discover.DoubanRecommend(ctx, "movie", "", "", 1, 20); err == nil {
				warmed += len(items)
			}
		}
	}
	if !manual {
		s.armPeriodicNextRun(taskID, defaultRecommendRefreshInterval, s.currentTime())
	}
	if runErr != nil {
		s.emitSystemError(taskID, runErr)
		s.finishCustomTask(taskID, "推荐缓存预热失败: "+runErr.Error())
		return runErr
	}
	s.finishCustomTask(taskID, fmt.Sprintf("推荐缓存刷新完成，预热 %d 条榜单数据", warmed))
	return nil
}

// parseSchedulerPositiveInt 供定时任务读取正整数配置。
func parseSchedulerPositiveInt(raw string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	return fallback
}
