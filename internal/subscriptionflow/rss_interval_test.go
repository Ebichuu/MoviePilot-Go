package subscriptionflow

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

func TestRSSPerSiteIntervalOneMinuteVsThirtyMinutes(t *testing.T) {
	t.Parallel()

	if jobs.RSSSweepCheckInterval != time.Minute {
		t.Fatalf("RSSSweepCheckInterval = %s, want 1m", jobs.RSSSweepCheckInterval)
	}

	start := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	current := start
	nowFn := func() time.Time { return current }

	target := subscriptionFlowTarget()
	target.InternalState = subscription.Active
	target.Config["sites"] = []any{float64(101), float64(102)}

	store := newMultiSiteRSSIntervalStore(target, nowFn)
	site1 := &perSiteIntervalRSSAdapter{
		rssFlowAdapter: rssFlowAdapter{
			subscriptionFlowAdapter: subscriptionFlowAdapter{
				id: 101, name: "fast-site", kind: "declarative-rss", version: 1,
			},
			key: "sha256:site-101-interval-1m",
		},
		interval: 1 * time.Minute,
		now:      nowFn,
	}
	site2 := &perSiteIntervalRSSAdapter{
		rssFlowAdapter: rssFlowAdapter{
			subscriptionFlowAdapter: subscriptionFlowAdapter{
				id: 102, name: "slow-site", kind: "declarative-rss", version: 1,
			},
			key: "sha256:site-102-interval-30m",
		},
		interval: 30 * time.Minute,
		now:      nowFn,
	}

	adapters := subscriptionFlowAdapters{site1, site2}
	enqueuer := &rssFlowEnqueuer{}
	base := mustSubscriptionFlowHandler(
		t,
		store,
		&subscriptionFlowSearcher{},
		adapters,
		&subscriptionFlowSubmission{},
	)
	handler, err := NewRSSHandler(store, base, adapters, enqueuer, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	handler.now = nowFn

	for minute := 0; minute <= 30; minute++ {
		current = start.Add(time.Duration(minute) * jobs.RSSSweepCheckInterval)
		enqueuer.args = nil
		beforeSite1 := len(site1.fetchTimes)
		beforeSite2 := len(site2.fetchTimes)

		state, err := handler.HandleRSSSweep(t.Context(), current, jobs.RSSSweepState{})
		if !errors.Is(err, jobs.ErrRSSSweepPending) {
			t.Fatalf("minute %d initial sweep error = %v, want ErrRSSSweepPending", minute, err)
		}

		polledSiteIDs := make([]int, 0, len(enqueuer.args))
		for _, pollArgs := range enqueuer.args {
			polledSiteIDs = append(polledSiteIDs, pollArgs.SiteID)
			if pollErr := handler.HandleRSSPoll(t.Context(), pollArgs); pollErr != nil {
				t.Fatalf("minute %d HandleRSSPoll(site=%d) error = %v", minute, pollArgs.SiteID, pollErr)
			}
		}

		// Re-run sweep to verify the round barrier completes once due polls finish.
		enqueuer.args = nil
		if _, err := handler.HandleRSSSweep(t.Context(), current, state); err != nil {
			t.Fatalf("minute %d completion sweep error = %v, want nil", minute, err)
		}
		if len(enqueuer.args) != 0 {
			t.Fatalf("minute %d completion sweep re-enqueued %+v, want none", minute, enqueuer.args)
		}

		wantPolled := []int{101}
		if minute == 0 || minute == 30 {
			wantPolled = []int{101, 102}
		}
		if len(polledSiteIDs) != len(wantPolled) {
			t.Fatalf("minute %d polled site IDs = %v, want %v", minute, polledSiteIDs, wantPolled)
		}
		for i := range wantPolled {
			if polledSiteIDs[i] != wantPolled[i] {
				t.Fatalf("minute %d polled site IDs = %v, want %v", minute, polledSiteIDs, wantPolled)
			}
		}

		if got := len(site1.fetchTimes) - beforeSite1; got != 1 {
			t.Fatalf("minute %d site 101 fetches = %d, want 1", minute, got)
		}
		wantSite2Delta := 0
		if minute == 0 || minute == 30 {
			wantSite2Delta = 1
		}
		if got := len(site2.fetchTimes) - beforeSite2; got != wantSite2Delta {
			t.Fatalf("minute %d site 102 fetches = %d, want %d", minute, got, wantSite2Delta)
		}
	}

	if len(site1.fetchTimes) != 31 {
		t.Fatalf("site 101 (rss_interval=1m) total fetches = %d, want 31", len(site1.fetchTimes))
	}
	if len(site2.fetchTimes) != 2 {
		t.Fatalf("site 102 (rss_interval=30m) total fetches = %d, want 2", len(site2.fetchTimes))
	}
	if !site2.fetchTimes[0].Equal(start) || !site2.fetchTimes[1].Equal(start.Add(30*time.Minute)) {
		t.Fatalf("site 102 fetch times = %v, want [%s %s]", site2.fetchTimes, start, start.Add(30*time.Minute))
	}
}

type perSiteIntervalRSSAdapter struct {
	rssFlowAdapter
	interval   time.Duration
	now        func() time.Time
	fetchTimes []time.Time
}

func (a *perSiteIntervalRSSAdapter) RSSInterval() time.Duration { return a.interval }

func (a *perSiteIntervalRSSAdapter) FetchRSS(context.Context, sitesvc.RSSRequest) (sitesvc.RSSResult, error) {
	a.fetchTimes = append(a.fetchTimes, a.now().UTC())
	return sitesvc.RSSResult{Items: []sitesvc.RSSItem{}}, nil
}

type multiSiteRSSIntervalStore struct {
	*rssFlowStore
	now     func() time.Time
	cursors map[int64]database.RSSCursor
}

func newMultiSiteRSSIntervalStore(target database.Subscription, now func() time.Time) *multiSiteRSSIntervalStore {
	base := newRSSFlowStore(target)
	base.rssSitesSnapshot = database.SubscriptionRSSSitesSnapshot{
		HasSubscriptions: true,
		SiteSelections:   [][]int{{101, 102}},
	}
	return &multiSiteRSSIntervalStore{
		rssFlowStore: base,
		now:          now,
		cursors:      make(map[int64]database.RSSCursor),
	}
}

func (s *multiSiteRSSIntervalStore) EnsureRSSCursor(_ context.Context, siteID int64, endpoint string) (database.RSSCursor, error) {
	if existing, ok := s.cursors[siteID]; ok && existing.Endpoint == endpoint {
		return existing, nil
	}
	cursor := database.RSSCursor{
		SiteID:     siteID,
		Endpoint:   endpoint,
		NextPollAt: s.now().UTC(),
	}
	s.cursors[siteID] = cursor
	return cursor, nil
}

func (s *multiSiteRSSIntervalStore) ListDueRSSCursors(_ context.Context, cutoff time.Time, limit int) ([]database.RSSCursor, error) {
	due := make([]database.RSSCursor, 0, len(s.cursors))
	cutoffUTC := cutoff.UTC()
	for _, cursor := range s.cursors {
		if cursor.NextPollAt.After(cutoffUTC) {
			continue
		}
		if cursor.LeaseExpiresAt != nil && cursor.LeaseExpiresAt.After(cutoffUTC) {
			continue
		}
		due = append(due, cursor)
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].NextPollAt.Equal(due[j].NextPollAt) {
			return due[i].NextPollAt.Before(due[j].NextPollAt)
		}
		return due[i].SiteID < due[j].SiteID
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	return due, nil
}

func (s *multiSiteRSSIntervalStore) TryAcquireRSSLease(
	_ context.Context,
	siteID int64,
	endpoint string,
	now time.Time,
	leaseDuration time.Duration,
) (database.RSSCursor, bool, error) {
	cursor, ok := s.cursors[siteID]
	if !ok || cursor.Endpoint != endpoint {
		return database.RSSCursor{}, false, database.ErrRSSCursorNotFound
	}
	nowUTC := now.UTC()
	if cursor.NextPollAt.After(nowUTC) {
		return cursor, false, nil
	}
	if cursor.LeaseExpiresAt != nil && cursor.LeaseExpiresAt.After(nowUTC) {
		return database.RSSCursor{}, false, database.ErrRSSLeaseConflict
	}
	expiresAt := nowUTC.Add(leaseDuration)
	cursor.LeaseToken = uuid.New()
	cursor.LeaseExpiresAt = &expiresAt
	s.cursors[siteID] = cursor
	return cursor, true, nil
}

func (s *multiSiteRSSIntervalStore) CommitRSSPoll(
	_ context.Context,
	siteID int64,
	endpoint string,
	leaseToken uuid.UUID,
	_ database.RSSPollResult,
	nextPollAt time.Time,
) error {
	cursor, ok := s.cursors[siteID]
	if !ok || cursor.Endpoint != endpoint || cursor.LeaseToken != leaseToken {
		return database.ErrRSSLeaseConflict
	}
	cursor.NextPollAt = nextPollAt.UTC()
	cursor.LeaseToken = uuid.Nil
	cursor.LeaseExpiresAt = nil
	s.cursors[siteID] = cursor
	return nil
}

func (s *multiSiteRSSIntervalStore) RSSPollRoundReady(_ context.Context, cutoff time.Time, expectedSiteIDs []int64) (bool, error) {
	cutoffUTC := cutoff.UTC()
	for _, siteID := range expectedSiteIDs {
		cursor, ok := s.cursors[siteID]
		if !ok {
			return false, nil
		}
		if !cursor.NextPollAt.After(cutoffUTC) || cursor.LeaseToken != uuid.Nil || cursor.LeaseExpiresAt != nil {
			return false, nil
		}
	}
	return true, nil
}

var (
	_ RSSIntervalSource = (*perSiteIntervalRSSAdapter)(nil)
	_ RSSStore          = (*multiSiteRSSIntervalStore)(nil)
)
