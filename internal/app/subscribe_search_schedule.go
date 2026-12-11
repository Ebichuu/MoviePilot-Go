package app

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const (
	subscribeSearchMinDelay       = 60 * time.Second
	subscribeSearchMaxDelay       = 300 * time.Second
	subscribeSearchMinAge         = time.Minute
	subscribeSearchPerItemTimeout = 5 * time.Minute
)

type activeSubscribeSearchStore interface {
	ListSubscriptions(ctx context.Context, username string, admin bool) ([]database.Subscription, error)
	GetAccessibleActiveSubscription(ctx context.Context, username string, id int64, admin bool) (database.Subscription, error)
}

type activeSubscribeSearchRunner struct {
	store             activeSubscribeSearchStore
	enqueuePending    func(context.Context) error
	searchOne         func(context.Context, string, int64) error
	bootstrapUsername string
	logger            *slog.Logger
	nowFn             func() time.Time
	delayFn           func() time.Duration
	sleepFn           func(context.Context, time.Duration) error
}

func defaultSubscribeSearchDelay() time.Duration {
	span := int(subscribeSearchMaxDelay/time.Second) - int(subscribeSearchMinDelay/time.Second) + 1
	return subscribeSearchMinDelay + time.Duration(rand.IntN(span))*time.Second
}

func defaultSubscribeSearchSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isPeriodicSearchEligible(sub database.Subscription) bool {
	if strings.EqualFold(strings.TrimSpace(sub.V2State), "S") {
		return false
	}
	return sub.InternalState == subscription.Active || sub.InternalState == subscription.PendingIdentification
}

// Run executes the periodic active subscription search loop following Neo cd06a1c1:
// each eligible subscription sleeps a random 60-300s WITHOUT holding any lock,
// wakes up to reload the latest subscription state from PostgreSQL, and skips
// any subscription that was completed, deleted, paused, or otherwise changed.
func (r activeSubscribeSearchRunner) Run(ctx context.Context) (int, error) {
	if r.store == nil || r.searchOne == nil {
		return 0, nil
	}
	nowFn := r.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	delayFn := r.delayFn
	if delayFn == nil {
		delayFn = defaultSubscribeSearchDelay
	}
	sleepFn := r.sleepFn
	if sleepFn == nil {
		sleepFn = defaultSubscribeSearchSleep
	}

	subs, listErr := r.store.ListSubscriptions(ctx, "", true)
	if listErr != nil {
		return 0, listErr
	}
	pendingCount := 0
	var activeSubs []database.Subscription
	for _, sub := range subs {
		switch {
		case sub.InternalState == subscription.PendingSearch && !strings.EqualFold(strings.TrimSpace(sub.V2State), "S"):
			pendingCount++
		case isPeriodicSearchEligible(sub):
			activeSubs = append(activeSubs, sub)
		}
	}
	if pendingCount > 0 && r.enqueuePending != nil {
		if err := r.enqueuePending(ctx); err != nil && len(activeSubs) == 0 {
			return pendingCount, err
		}
		if len(activeSubs) == 0 {
			return pendingCount, nil
		}
	}

	checked := 0
	for _, sub := range activeSubs {
		if ctx.Err() != nil {
			return checked, ctx.Err()
		}
		if !sub.CreatedAt.IsZero() && nowFn().Sub(sub.CreatedAt) < subscribeSearchMinAge {
			if r.logger != nil {
				r.logger.Debug("订阅新增小于 1 分钟，暂不定时搜索", "subscription_id", sub.ID, "name", sub.Name)
			}
			continue
		}

		delay := delayFn()
		if delay > 0 {
			if r.logger != nil {
				r.logger.Info("订阅搜索随机休眠后继续", "subscription_id", sub.ID, "name", sub.Name, "sleep_seconds", int(delay/time.Second))
			}
			if err := sleepFn(ctx, delay); err != nil {
				return checked, err
			}
		}

		latest, getErr := r.store.GetAccessibleActiveSubscription(ctx, "", sub.ID, true)
		if getErr != nil {
			if errors.Is(getErr, database.ErrSubscriptionNotFound) {
				if r.logger != nil {
					r.logger.Info("订阅在等待期间已完成或删除，跳过搜索", "subscription_id", sub.ID, "name", sub.Name)
				}
				continue
			}
			if ctx.Err() != nil {
				return checked, ctx.Err()
			}
			if r.logger != nil {
				r.logger.Warn("订阅搜索休眠后重新读取失败，跳过本条", "subscription_id", sub.ID, "error", getErr)
			}
			continue
		}
		if !isPeriodicSearchEligible(latest) {
			if r.logger != nil {
				r.logger.Info("订阅在等待期间状态变更，跳过搜索",
					"subscription_id", latest.ID,
					"name", latest.Name,
					"internal_state", latest.InternalState,
					"v2_state", latest.V2State,
				)
			}
			continue
		}

		owner := strings.TrimSpace(latest.Username)
		if owner == "" {
			owner = r.bootstrapUsername
		}
		subCtx, cancel := context.WithTimeout(ctx, subscribeSearchPerItemTimeout)
		_ = r.searchOne(subCtx, owner, latest.ID)
		cancel()
		checked++
	}
	return checked, nil
}
