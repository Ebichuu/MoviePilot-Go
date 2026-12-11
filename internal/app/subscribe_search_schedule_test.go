package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

type stubActiveSubSearchStore struct {
	list   []database.Subscription
	latest map[int64]database.Subscription
}

func (s *stubActiveSubSearchStore) ListSubscriptions(context.Context, string, bool) ([]database.Subscription, error) {
	return append([]database.Subscription(nil), s.list...), nil
}

func (s *stubActiveSubSearchStore) GetAccessibleActiveSubscription(_ context.Context, _ string, id int64, _ bool) (database.Subscription, error) {
	sub, ok := s.latest[id]
	if !ok {
		return database.Subscription{}, database.ErrSubscriptionNotFound
	}
	return sub, nil
}

func TestDefaultSubscribeSearchDelayRange(t *testing.T) {
	t.Parallel()
	for range 200 {
		d := defaultSubscribeSearchDelay()
		if d < subscribeSearchMinDelay || d > subscribeSearchMaxDelay {
			t.Fatalf("delay = %v, want within [%v, %v]", d, subscribeSearchMinDelay, subscribeSearchMaxDelay)
		}
	}
}

func TestActiveSubscribeSearchRunnerSleepsReloadsAndSkipsChanged(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * time.Minute)

	subKeep := database.Subscription{ID: 1, Name: "Keep", Username: "alice", InternalState: subscription.Active, V2State: "R", CreatedAt: old}
	subDeleted := database.Subscription{ID: 2, Name: "Deleted", Username: "alice", InternalState: subscription.Active, V2State: "R", CreatedAt: old}
	subPaused := database.Subscription{ID: 3, Name: "Paused", Username: "alice", InternalState: subscription.Active, V2State: "R", CreatedAt: old}
	subTooNew := database.Subscription{ID: 4, Name: "TooNew", Username: "alice", InternalState: subscription.Active, V2State: "R", CreatedAt: now.Add(-20 * time.Second)}
	subAlreadyPaused := database.Subscription{ID: 5, Name: "AlreadyPaused", Username: "alice", InternalState: subscription.Paused, V2State: "S", CreatedAt: old}

	store := &stubActiveSubSearchStore{
		list: []database.Subscription{subKeep, subDeleted, subPaused, subTooNew, subAlreadyPaused},
		latest: map[int64]database.Subscription{
			1: subKeep,
			// 2 deleted during sleep
			3: {ID: 3, Name: "Paused", Username: "alice", InternalState: subscription.Paused, V2State: "S", CreatedAt: old},
			4: subTooNew,
		},
	}

	var slept []time.Duration
	var searched []int64
	runner := activeSubscribeSearchRunner{
		store:             store,
		bootstrapUsername: "admin",
		nowFn:             func() time.Time { return now },
		delayFn:           func() time.Duration { return 75 * time.Second },
		sleepFn: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
		searchOne: func(_ context.Context, _ string, id int64) error {
			searched = append(searched, id)
			return nil
		},
	}

	checked, err := runner.Run(t.Context())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if checked != 1 {
		t.Fatalf("checked = %d, want 1", checked)
	}
	if len(slept) != 3 {
		t.Fatalf("sleep count = %d, want 3 (Keep, Deleted, Paused; skipping TooNew and AlreadyPaused)", len(slept))
	}
	if len(searched) != 1 || searched[0] != 1 {
		t.Fatalf("searched IDs = %v, want [1]", searched)
	}
}

func TestActiveSubscribeSearchRunnerCancelsDuringSleep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	sub := database.Subscription{ID: 10, Name: "CancelMe", Username: "alice", InternalState: subscription.Active, V2State: "R", CreatedAt: now.Add(-time.Hour)}
	store := &stubActiveSubSearchStore{
		list:   []database.Subscription{sub},
		latest: map[int64]database.Subscription{10: sub},
	}

	ctx, cancel := context.WithCancel(t.Context())
	searched := 0
	runner := activeSubscribeSearchRunner{
		store:   store,
		nowFn:   func() time.Time { return now },
		delayFn: func() time.Duration { return 2 * time.Minute },
		sleepFn: func(sleepCtx context.Context, _ time.Duration) error {
			cancel()
			return sleepCtx.Err()
		},
		searchOne: func(context.Context, string, int64) error {
			searched++
			return nil
		},
	}

	checked, err := runner.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	if checked != 0 || searched != 0 {
		t.Fatalf("checked=%d searched=%d, want 0", checked, searched)
	}
}
