package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/subscriptionflow"
)

// ============================================================================
// FLOW 2: Subscription Scheduled Refresh & RSS Check (`diff_bg_subscribe_refresh_rss`)
// Executes the REAL production pipeline wired in internal/app/app.go:
//   indexer.NewAdapterFromConfig -> indexer.NewRegistry
//   downloader.NewQBittorrent -> downloader.NewTorrentBytesSubmitter -> downloadflow.NewSubmitterRegistry
//   downloadflow.NewSubmissionService + downloadflow.NewHandler
//   subscriptionflow.NewHandler + subscriptionflow.NewRSSHandler
// ============================================================================

type bgPipeDiffSubSnapshot struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	State           string `json:"state"`
	LackEpisode     int    `json:"lack_episode"`
	BestVersion     int    `json:"best_version"`
	CurrentPriority *int   `json:"current_priority"`
	Note            []int  `json:"note"`
}

type bgPipeDiffSubPassSnapshot struct {
	Subscribes []bgPipeDiffSubSnapshot `json:"subscribes"`
}

type bgPipeDiffSubRefreshResult struct {
	Passes      []bgPipeDiffSubPassSnapshot `json:"passes"`
	Pass1Pushed []string                    `json:"pass1_pushed"`
	Pass2Pushed []string                    `json:"pass2_pushed"`
}

const bgSubRSSDefaultUsername = "admin"

// bgSubRSSCatalogResolver implements BOTH subscriptionflow.MediaDetailResolver
// and subscriptionflow.RSSMediaRecognizer against the shared offline fixture
// catalog (matching probe_bg_pipelines.py's offline media catalog 1:1).
type bgSubRSSCatalogResolver struct {
	byTMDB  map[string]metadata.Media
	byTitle map[string]metadata.Media
}

func newBGSubRSSCatalogResolver(catalog []map[string]any) *bgSubRSSCatalogResolver {
	r := &bgSubRSSCatalogResolver{
		byTMDB:  make(map[string]metadata.Media, len(catalog)),
		byTitle: make(map[string]metadata.Media, len(catalog)*2),
	}
	for _, entry := range catalog {
		m := metadata.Media{
			Source: "themoviedb",
			Title:  fmt.Sprintf("%v", entry["title"]),
		}
		if ot, ok := entry["original_title"].(string); ok {
			m.OriginalTitle = ot
		}
		if rawType, ok := entry["type"].(string); ok {
			if rawType == "电视剧" || strings.EqualFold(rawType, "tv") {
				m.Type = "tv"
			} else {
				m.Type = "movie"
			}
		}
		if rawYear, ok := entry["year"].(string); ok {
			if y, err := strconv.Atoi(strings.TrimSpace(rawYear)); err == nil {
				m.Year = y
			}
		}
		if rawID, ok := entry["tmdbid"].(int); ok && rawID > 0 {
			m.ID = strconv.Itoa(rawID)
		}
		if names, ok := entry["names"].([]string); ok {
			m.Aliases = append([]string(nil), names...)
		}
		if seasons, ok := entry["seasons"].(map[string][]int); ok {
			seasonNums := make([]int, 0, len(seasons))
			for sk := range seasons {
				if sn, err := strconv.Atoi(sk); err == nil {
					seasonNums = append(seasonNums, sn)
				}
			}
			sort.Ints(seasonNums)
			for _, sn := range seasonNums {
				eps := seasons[strconv.Itoa(sn)]
				m.SeasonInfo = append(m.SeasonInfo, metadata.SeasonInfo{
					SeasonNumber: sn,
					EpisodeCount: len(eps),
				})
				if sn == 1 && m.EpisodeCount == 0 {
					m.EpisodeCount = len(eps)
				}
			}
		}
		if m.ID != "" {
			r.byTMDB[m.Type+":"+m.ID] = m
			r.byTMDB[m.ID] = m
		}
		for _, name := range append([]string{m.Title, m.OriginalTitle}, m.Aliases...) {
			key := strings.ToLower(strings.TrimSpace(name))
			if key != "" {
				r.byTitle[key] = m
			}
		}
	}
	return r
}

func (r *bgSubRSSCatalogResolver) Detail(_ context.Context, _ string, id string) (metadata.Media, error) {
	key := strings.TrimSpace(id)
	if m, ok := r.byTMDB[key]; ok {
		return m, nil
	}
	return metadata.Media{}, errors.New("media detail not found")
}

func (r *bgSubRSSCatalogResolver) Recognize(_ context.Context, query metadata.Query) (metadata.Match, bool, error) {
	key := strings.ToLower(strings.TrimSpace(query.Keyword))
	if m, ok := r.byTitle[key]; ok {
		if query.Type != "" && !strings.EqualFold(query.Type, m.Type) {
			return metadata.Match{}, false, nil
		}
		return metadata.Match{Media: m}, true, nil
	}
	return metadata.Match{}, false, nil
}

type bgSubRSSExistingEpisodesSource struct {
	byTMDB map[string][]subscription.Episode
}

func (s *bgSubRSSExistingEpisodesSource) FindExistingEpisodes(_ context.Context, query subscriptionflow.ExistingEpisodesQuery) ([]subscription.Episode, error) {
	if s == nil {
		return nil, nil
	}
	eps := s.byTMDB[strings.TrimSpace(query.MediaID)]
	return append([]subscription.Episode(nil), eps...), nil
}

type bgSubRSSNoopSearcher struct{}

func (*bgSubRSSNoopSearcher) Search(context.Context, []indexer.Adapter, indexer.Query, func(indexer.Event)) ([]indexer.Resource, error) {
	return nil, nil
}

type bgSubRSSPollEnqueuer struct {
	mu    sync.Mutex
	polls []jobs.RSSPollArgs
}

func (e *bgSubRSSPollEnqueuer) EnqueueRSSPoll(_ context.Context, args jobs.RSSPollArgs) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.polls = append(e.polls, args)
	return nil
}

func (e *bgSubRSSPollEnqueuer) EnqueueRSSMatch(_ context.Context, _ time.Time, _ []int) error {
	return nil
}

func (e *bgSubRSSPollEnqueuer) DrainPolls() []jobs.RSSPollArgs {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := append([]jobs.RSSPollArgs(nil), e.polls...)
	e.polls = nil
	return out
}

type bgSubRSSNoopDownloadEnqueuer struct{}

func (*bgSubRSSNoopDownloadEnqueuer) EnqueueDownloadTx(context.Context, pgx.Tx, jobs.DownloadArgs) error {
	return nil
}

type bgSubRSSFakeTx struct {
	pgx.Tx
}

func (*bgSubRSSFakeTx) Commit(ctx context.Context) error   { return ctx.Err() }
func (*bgSubRSSFakeTx) Rollback(ctx context.Context) error { return ctx.Err() }

type bgSubRSSFakeTxBeginner struct{}

func (*bgSubRSSFakeTxBeginner) Begin(_ context.Context) (pgx.Tx, error) {
	return &bgSubRSSFakeTx{}, nil
}

// ============================================================================
// Production-Contract In-Memory Store Backing subscriptionflow + downloadflow
// Mirrors internal/database SQL & state-machine contracts 1:1.
// ============================================================================

type bgSubRSSEpisodeRow struct {
	id       int64
	subID    int64
	season   int
	episode  int
	state    subscription.SubscriptionEpisodeState
	intentID *uuid.UUID
	updated  time.Time
}

type bgSubRSSIntentRecord struct {
	username     string
	intent       downloader.Intent
	plan         database.DownloadIntentPlan
	successInput organization.SuccessInput
	subID        *int64
}

type bgSubRSSMemStore struct {
	mu               sync.Mutex
	clock            time.Time
	subs             map[int64]*database.Subscription
	subCurrentIntent map[int64]*uuid.UUID
	episodes         map[int64]map[subscription.Episode]*bgSubRSSEpisodeRow
	nextEpRowID      int64
	cursors          map[int64]*database.RSSCursor
	rssItems         []database.RSSItem
	nextRSSItemID    int64
	settings         map[string]any
	downloaders      []downloadconfig.Downloader
	intents          map[uuid.UUID]*bgSubRSSIntentRecord
	priorityRules    []string
	siteUploads      map[string]float64
	siteOrders       map[int]int
}

func newBGSubRSSMemStore(
	downloaderID string,
	savePosix string,
	seedSubs []database.Subscription,
) *bgSubRSSMemStore {
	baseTime := time.Now().UTC().Add(-1 * time.Hour)
	s := &bgSubRSSMemStore{
		clock:            baseTime,
		subs:             make(map[int64]*database.Subscription, len(seedSubs)),
		subCurrentIntent: make(map[int64]*uuid.UUID),
		episodes:         make(map[int64]map[subscription.Episode]*bgSubRSSEpisodeRow),
		cursors:          make(map[int64]*database.RSSCursor),
		intents:          make(map[uuid.UUID]*bgSubRSSIntentRecord),
		priorityRules:    []string{"torrent", "site", "seeder"},
		siteUploads:      map[string]float64{},
		siteOrders:       map[int]int{1: 1, 2: 2},
		downloaders: []downloadconfig.Downloader{
			{
				ID:      downloaderID,
				Name:    "qBittorrent",
				Type:    "qbittorrent",
				Default: true,
				Enabled: true,
			},
		},
		settings: map[string]any{
			"RssSites": []int{1, 2},
			"UserFilterRuleGroups": []subscription.V2FilterRuleGroup{
				{Name: "BVGroup", RuleString: "4K > 1080P > 720P"},
			},
			"Directories": []downloadconfig.Directory{
				{
					Name:           bgPipeDiffStrPtr("dl"),
					Storage:        bgPipeDiffStrPtr("local"),
					DownloadPath:   bgPipeDiffStrPtr(savePosix),
					Priority:       bgPipeDiffIntPtr(1),
					MonitorType:    bgPipeDiffStrPtr("downloader"),
					TransferType:   bgPipeDiffStrPtr("copy"),
					LibraryStorage: bgPipeDiffStrPtr("local"),
					LibraryPath:    bgPipeDiffStrPtr(savePosix + "/lib"),
				},
			},
		},
	}
	for _, sub := range seedSubs {
		cp := bgSubRSSCloneSubscription(sub)
		if cp.CreatedAt.IsZero() {
			cp.CreatedAt = baseTime
		}
		if cp.UpdatedAt.IsZero() {
			cp.UpdatedAt = baseTime
		}
		s.subs[cp.ID] = &cp
	}
	return s
}

func (s *bgSubRSSMemStore) nextTimestampLocked() time.Time {
	s.clock = s.clock.Add(time.Millisecond)
	return s.clock
}

// AdvanceTimeForNextPass shifts all stored cursor/item/subscription timestamps
// backward by delta to simulate time elapsing between scheduled RSS passes
// without modifying any production clocks.
func (s *bgSubRSSMemStore) AdvanceTimeForNextPass(delta time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cursors {
		c.NextPollAt = c.NextPollAt.Add(-delta)
		c.UpdatedAt = c.UpdatedAt.Add(-delta)
	}
	for i := range s.rssItems {
		s.rssItems[i].FirstSeenAt = s.rssItems[i].FirstSeenAt.Add(-delta)
		s.rssItems[i].LastSeenAt = s.rssItems[i].LastSeenAt.Add(-delta)
		s.rssItems[i].UpdatedAt = s.rssItems[i].UpdatedAt.Add(-delta)
	}
	for _, sub := range s.subs {
		sub.UpdatedAt = sub.UpdatedAt.Add(-delta)
	}
}

func (s *bgSubRSSMemStore) SnapshotActiveSubscribes() []bgPipeDiffSubSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.subs))
	for id, sub := range s.subs {
		if sub.CompletedAt != nil || sub.InternalState == subscription.Completed {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]bgPipeDiffSubSnapshot, 0, len(ids))
	for _, id := range ids {
		sub := s.subs[id]
		note := bgSubRSSConfigInts(sub.Config["note"])
		sort.Ints(note)
		if note == nil {
			note = []int{}
		}
		lack, _ := bgSubRSSAnyInt(sub.Config["lack_episode"])
		bestInt := 0
		if bgSubRSSIsBestVersion(sub.Config) {
			bestInt = 1
		}
		var curPri *int
		if p, ok := bgSubRSSAnyInt(sub.Config["current_priority"]); ok {
			v := p
			curPri = &v
		}
		out = append(out, bgPipeDiffSubSnapshot{
			ID:              sub.ID,
			Name:            sub.Name,
			Type:            sub.MediaType,
			State:           sub.V2State,
			LackEpisode:     lack,
			BestVersion:     bestInt,
			CurrentPriority: curPri,
			Note:            note,
		})
	}
	return out
}

// --- RSSStore methods ---

func (s *bgSubRSSMemStore) GetSubscriptionRSSSites(_ context.Context) (database.SubscriptionRSSSitesSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := database.SubscriptionRSSSitesSnapshot{SiteSelections: [][]int{}}
	for _, sub := range s.subs {
		if sub.CompletedAt != nil {
			continue
		}
		snap.HasSubscriptions = true
		if sub.V2State == "R" || sub.V2State == "P" {
			sites := bgSubRSSConfigInts(sub.Config["sites"])
			sort.Ints(sites)
			snap.SiteSelections = append(snap.SiteSelections, sites)
		}
	}
	return snap, nil
}

func (s *bgSubRSSMemStore) GetSetting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	val, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (s *bgSubRSSMemStore) EnsureRSSCursor(_ context.Context, siteID int64, endpoint string) (database.RSSCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.cursors[siteID]; ok && existing.Endpoint == endpoint {
		return *existing, nil
	}
	c := &database.RSSCursor{
		SiteID:     siteID,
		Endpoint:   endpoint,
		NextPollAt: time.Now().UTC().Add(-time.Minute),
		UpdatedAt:  time.Now().UTC(),
	}
	s.cursors[siteID] = c
	return *c, nil
}

func (s *bgSubRSSMemStore) ListDueRSSCursors(_ context.Context, now time.Time, limit int) ([]database.RSSCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []database.RSSCursor
	for _, c := range s.cursors {
		if !c.NextPollAt.After(now.UTC()) && (c.LeaseExpiresAt == nil || !c.LeaseExpiresAt.After(now.UTC())) {
			out = append(out, *c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SiteID < out[j].SiteID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *bgSubRSSMemStore) TryAcquireRSSLease(_ context.Context, siteID int64, endpoint string, now time.Time, leaseDuration time.Duration) (database.RSSCursor, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[siteID]
	if !ok || c.Endpoint != endpoint {
		return database.RSSCursor{}, false, database.ErrRSSCursorNotFound
	}
	if c.LeaseExpiresAt != nil && c.LeaseExpiresAt.After(now.UTC()) {
		return database.RSSCursor{}, false, database.ErrRSSLeaseConflict
	}
	if c.NextPollAt.After(now.UTC()) {
		return database.RSSCursor{}, false, nil
	}
	token := uuid.New()
	exp := now.UTC().Add(leaseDuration)
	nowUTC := now.UTC()
	c.LeaseToken = token
	c.LeaseExpiresAt = &exp
	c.LastAttemptAt = &nowUTC
	c.UpdatedAt = nowUTC
	return *c, true, nil
}

func (s *bgSubRSSMemStore) CommitRSSPoll(_ context.Context, siteID int64, endpoint string, token uuid.UUID, result database.RSSPollResult, nextPollAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[siteID]
	if !ok || c.Endpoint != endpoint || c.LeaseToken != token {
		return database.ErrRSSLeaseConflict
	}
	if result.ReplaceCache {
		kept := s.rssItems[:0]
		for _, it := range s.rssItems {
			if it.SiteID != siteID {
				kept = append(kept, it)
			}
		}
		s.rssItems = kept
	}
	// Historical signature dedup mirroring database/rss_cursor.go
	cachedSig := make(map[string]struct{})
	for _, it := range s.rssItems {
		if it.SiteID != siteID {
			continue
		}
		cachedSig[it.Title+bgSubRSSResourceDescription(it.Resource)] = struct{}{}
	}
	for _, item := range result.Items {
		sig := item.Title + bgSubRSSResourceDescription(item.Resource)
		if !result.ReplaceCache {
			if _, dup := cachedSig[sig]; dup {
				continue
			}
			cachedSig[sig] = struct{}{}
		}
		s.nextRSSItemID++
		obs := result.ObservedAt.UTC()
		s.rssItems = append(s.rssItems, database.RSSItem{
			ID:                      s.nextRSSItemID,
			SiteID:                  siteID,
			ItemKey:                 item.ItemKey,
			GUID:                    item.GUID,
			DownloadID:              item.DownloadID,
			ResourceSecret:          item.ResourceSecret,
			DetailURL:               item.DetailURL,
			DownloadURL:             item.DownloadURL,
			Title:                   item.Title,
			RecognizedMediaTitle:    item.RecognizedMediaTitle,
			MediaRecognizeFailCount: item.MediaRecognizeFailCount,
			PublishedAt:             item.PublishedAt,
			Resource:                append(json.RawMessage(nil), item.Resource...),
			FirstSeenAt:             obs,
			LastSeenAt:              obs,
			State:                   "pending",
			UpdatedAt:               obs,
		})
	}
	c.ETag = result.ETag
	c.LastModified = result.LastModified
	c.NextPollAt = nextPollAt.UTC()
	nowUTC := time.Now().UTC()
	c.LastSuccessAt = &nowUTC
	c.FailureCount = 0
	c.LastError = ""
	c.LeaseToken = uuid.Nil
	c.LeaseExpiresAt = nil
	c.UpdatedAt = nowUTC
	return nil
}

func (s *bgSubRSSMemStore) ListRSSCacheSignatures(_ context.Context, siteID int64) (map[string]struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]struct{})
	for _, it := range s.rssItems {
		if it.SiteID == siteID {
			out[it.Title+bgSubRSSResourceDescription(it.Resource)] = struct{}{}
		}
	}
	return out, nil
}

func (s *bgSubRSSMemStore) FailRSSPoll(_ context.Context, siteID int64, endpoint string, token uuid.UUID, retryAt time.Time, stableErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[siteID]
	if !ok || c.Endpoint != endpoint || c.LeaseToken != token {
		return database.ErrRSSLeaseConflict
	}
	c.NextPollAt = retryAt.UTC()
	c.FailureCount++
	c.LastError = stableErr
	c.LeaseToken = uuid.Nil
	c.LeaseExpiresAt = nil
	return nil
}

func (s *bgSubRSSMemStore) RecoverExpiredRSSLeases(_ context.Context, now time.Time, _ int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recovered := 0
	for _, c := range s.cursors {
		if c.LeaseExpiresAt != nil && !c.LeaseExpiresAt.After(now.UTC()) {
			c.LeaseToken = uuid.Nil
			c.LeaseExpiresAt = nil
			recovered++
		}
	}
	return recovered, nil
}

func (s *bgSubRSSMemStore) RSSPollRoundReady(_ context.Context, cutoff time.Time, expectedSiteIDs []int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, siteID := range expectedSiteIDs {
		c, ok := s.cursors[siteID]
		if !ok || !c.NextPollAt.After(cutoff.UTC()) || c.LeaseToken != uuid.Nil || c.LeaseExpiresAt != nil {
			return false, nil
		}
	}
	return true, nil
}

func (s *bgSubRSSMemStore) ListRSSCacheSnapshot(_ context.Context, siteID int64, cutoff time.Time) ([]database.RSSItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []database.RSSItem
	for _, it := range s.rssItems {
		if it.SiteID == siteID && !it.FirstSeenAt.After(cutoff.UTC()) {
			out = append(out, it)
		}
	}
	if len(out) > 100 {
		out = out[len(out)-100:]
	}
	return out, nil
}

func (s *bgSubRSSMemStore) UpdateRSSItemMediaRecognition(_ context.Context, itemID int64, canonicalTitle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rssItems {
		if s.rssItems[i].ID == itemID {
			if strings.TrimSpace(canonicalTitle) != "" {
				s.rssItems[i].RecognizedMediaTitle = strings.TrimSpace(canonicalTitle)
				s.rssItems[i].MediaRecognizeFailCount = 0
			} else {
				s.rssItems[i].MediaRecognizeFailCount++
			}
			return nil
		}
	}
	return nil
}

func (s *bgSubRSSMemStore) TrimRSSCacheItems(_ context.Context, siteID int64, _ int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var siteIdx []int
	for i, it := range s.rssItems {
		if it.SiteID == siteID {
			siteIdx = append(siteIdx, i)
		}
	}
	if len(siteIdx) <= 100 {
		return 0, nil
	}
	dropCount := len(siteIdx) - 100
	dropSet := make(map[int]struct{}, dropCount)
	for _, idx := range siteIdx[:dropCount] {
		dropSet[idx] = struct{}{}
	}
	kept := make([]database.RSSItem, 0, len(s.rssItems)-dropCount)
	for i, it := range s.rssItems {
		if _, drop := dropSet[i]; !drop {
			kept = append(kept, it)
		}
	}
	s.rssItems = kept
	return dropCount, nil
}

func (s *bgSubRSSMemStore) ListSubscriptionsForRSS(
	_ context.Context,
	cutoff time.Time,
	afterUpdatedAt time.Time,
	afterID int64,
	limit int,
) ([]database.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []database.Subscription
	for _, sub := range s.subs {
		if sub.CompletedAt != nil || strings.TrimSpace(sub.MediaType) == "" {
			continue
		}
		if s.subCurrentIntent[sub.ID] != nil {
			continue
		}
		if sub.UpdatedAt.After(cutoff.UTC()) {
			continue
		}
		// Exact mirror of database/subscription_rss.go subscriptionRSSBaseSQL:
		// (internal_state='pending_identification' AND v2_state='P')
		// OR (internal_state IN (R-states) AND v2_state='R')
		okP := sub.InternalState == subscription.PendingIdentification && sub.V2State == "P"
		okR := sub.V2State == "R" && (sub.InternalState == subscription.Active ||
			sub.InternalState == subscription.Acquired ||
			sub.InternalState == subscription.Downloading ||
			sub.InternalState == subscription.PendingOrganization ||
			sub.InternalState == subscription.Organizing ||
			sub.InternalState == subscription.PendingIndex ||
			sub.InternalState == subscription.Indexed)
		if !okP && !okR {
			continue
		}
		if !afterUpdatedAt.IsZero() {
			if sub.UpdatedAt.Before(afterUpdatedAt) || (sub.UpdatedAt.Equal(afterUpdatedAt) && sub.ID <= afterID) {
				continue
			}
		}
		out = append(out, bgSubRSSCloneSubscription(*sub))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// --- TargetStore & optional subscriptionflow store methods ---

func (s *bgSubRSSMemStore) GetActiveSubscription(_ context.Context, username string, id int64) (database.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.Subscription{}, database.ErrSubscriptionNotFound
	}
	return bgSubRSSCloneSubscription(*sub), nil
}

func (s *bgSubRSSMemStore) GetOwnedSubscription(_ context.Context, username string, id int64) (database.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username {
		return database.Subscription{}, database.ErrSubscriptionNotFound
	}
	return bgSubRSSCloneSubscription(*sub), nil
}

func (s *bgSubRSSMemStore) ListSubscriptionsForPreciseSearch(context.Context, time.Time, time.Time, int64, int) ([]database.Subscription, error) {
	return nil, nil
}

func (s *bgSubRSSMemStore) CompareAndSwapSubscriptionPreciseSearchState(_ context.Context, username string, id int64, next subscription.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	if sub.InternalState != subscription.PendingSearch {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	v2State, err := subscription.V2State(next)
	if err != nil {
		return database.ErrInvalidSubscriptionPreciseSearch
	}
	sub.InternalState = next
	sub.V2State = v2State
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

func (s *bgSubRSSMemStore) CompareAndSwapSubscriptionPreciseSearchStateAt(
	_ context.Context,
	username string,
	id int64,
	next subscription.State,
	expectedUpdatedAt time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	// Exact mirror of database/subscription_precise_search.go compareAndSwapSubscriptionPreciseSearchStateAtSQL:
	// WHERE id=$1 AND username=$2 AND completed_at IS NULL AND internal_state='pending_search' AND updated_at=$6
	if sub.InternalState != subscription.PendingSearch || !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	v2State, err := subscription.V2State(next)
	if err != nil {
		return database.ErrInvalidSubscriptionPreciseSearch
	}
	sub.InternalState = next
	sub.V2State = v2State
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

func (s *bgSubRSSMemStore) UpsertSubscriptionEpisodes(_ context.Context, username string, subscriptionID int64, episodes []subscription.Episode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionEpisodeNotFound
	}
	if s.episodes[subscriptionID] == nil {
		s.episodes[subscriptionID] = make(map[subscription.Episode]*bgSubRSSEpisodeRow)
	}
	for _, ep := range episodes {
		if _, exists := s.episodes[subscriptionID][ep]; !exists {
			s.nextEpRowID++
			s.episodes[subscriptionID][ep] = &bgSubRSSEpisodeRow{
				id:      s.nextEpRowID,
				subID:   subscriptionID,
				season:  ep.Season,
				episode: ep.Episode,
				state:   subscription.SubscriptionEpisodeMissing,
				updated: s.nextTimestampLocked(),
			}
		}
	}
	return nil
}

func (s *bgSubRSSMemStore) ListSubscriptionEpisodes(
	_ context.Context,
	username string,
	subscriptionID int64,
	states []subscription.SubscriptionEpisodeState,
	limit int,
) ([]subscription.SubscriptionEpisode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username {
		return nil, database.ErrSubscriptionEpisodeNotFound
	}
	want := make(map[subscription.SubscriptionEpisodeState]struct{}, len(states))
	for _, st := range states {
		want[st] = struct{}{}
	}
	var out []subscription.SubscriptionEpisode
	for _, row := range s.episodes[subscriptionID] {
		if _, ok := want[row.state]; !ok {
			continue
		}
		out = append(out, subscription.SubscriptionEpisode{
			ID:               row.id,
			SubscriptionID:   row.subID,
			Season:           row.season,
			Episode:          row.episode,
			State:            row.state,
			DownloadIntentID: row.intentID,
			UpdatedAt:        row.updated,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *bgSubRSSMemStore) ReconcileSubscriptionTarget(_ context.Context, input database.SubscriptionTargetReconcile) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[input.SubscriptionID]
	if !ok || sub.Username != input.Username || sub.CompletedAt != nil {
		return time.Time{}, database.ErrSubscriptionTargetNotFound
	}
	if !sub.UpdatedAt.Equal(input.ExpectedUpdatedAt.UTC()) {
		return time.Time{}, database.ErrSubscriptionTargetConflict
	}
	if s.episodes[sub.ID] == nil {
		s.episodes[sub.ID] = make(map[subscription.Episode]*bgSubRSSEpisodeRow)
	}
	requested := make(map[subscription.Episode]struct{}, len(input.Target.TargetEpisodes))
	for _, ep := range input.Target.TargetEpisodes {
		requested[ep] = struct{}{}
	}
	changed := false
	if sub.Season == nil || *sub.Season != input.Target.Snapshot.Season {
		sn := input.Target.Snapshot.Season
		sub.Season = &sn
		changed = true
	}
	for ep, row := range s.episodes[sub.ID] {
		if row.intentID == nil {
			if _, keep := requested[ep]; !keep {
				delete(s.episodes[sub.ID], ep)
				changed = true
			}
		}
	}
	for _, ep := range input.Target.TargetEpisodes {
		if _, exists := s.episodes[sub.ID][ep]; !exists {
			s.nextEpRowID++
			s.episodes[sub.ID][ep] = &bgSubRSSEpisodeRow{
				id:      s.nextEpRowID,
				subID:   sub.ID,
				season:  ep.Season,
				episode: ep.Episode,
				state:   subscription.SubscriptionEpisodeMissing,
				updated: s.nextTimestampLocked(),
			}
			changed = true
		}
	}
	// Apply snapshot patch (mirroring database/subscription_target_reconcile.go)
	if sub.Config == nil {
		sub.Config = make(map[string]any)
	}
	patch := map[string]any{
		"total_episode":        input.Target.Snapshot.TotalEpisode,
		"start_episode":        input.Target.Snapshot.StartEpisode,
		"manual_total_episode": input.Target.Snapshot.ManualTotalEpisode,
		"lack_episode":         input.Target.Snapshot.LackEpisode,
		"note":                 append([]int(nil), input.Target.Snapshot.Note...),
		"current_priority":     input.Target.Snapshot.CurrentPriority,
		"episode_priority":     input.Target.Snapshot.EpisodePriority,
	}
	beforeJSON, _ := json.Marshal(sub.Config)
	for k, v := range patch {
		sub.Config[k] = v
	}
	afterJSON, _ := json.Marshal(sub.Config)
	if string(beforeJSON) != string(afterJSON) {
		changed = true
	}
	if changed {
		sub.UpdatedAt = s.nextTimestampLocked()
	}
	return sub.UpdatedAt.UTC(), nil
}

func (s *bgSubRSSMemStore) ListSubscriptionEpisodesForTarget(
	_ context.Context,
	username string,
	subscriptionID int64,
	expectedUpdatedAt time.Time,
	targetEpisodes []subscription.Episode,
	states []subscription.SubscriptionEpisodeState,
	limit int,
) ([]subscription.SubscriptionEpisode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return nil, database.ErrSubscriptionTargetNotFound
	}
	if !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return nil, database.ErrSubscriptionTargetConflict
	}
	wantEp := make(map[subscription.Episode]struct{}, len(targetEpisodes))
	for _, ep := range targetEpisodes {
		wantEp[ep] = struct{}{}
	}
	wantState := make(map[subscription.SubscriptionEpisodeState]struct{}, len(states))
	for _, st := range states {
		wantState[st] = struct{}{}
	}
	var out []subscription.SubscriptionEpisode
	for ep, row := range s.episodes[subscriptionID] {
		if _, ok := wantEp[ep]; !ok {
			continue
		}
		if _, ok := wantState[row.state]; !ok {
			continue
		}
		out = append(out, subscription.SubscriptionEpisode{
			ID:               row.id,
			SubscriptionID:   row.subID,
			Season:           row.season,
			Episode:          row.episode,
			State:            row.state,
			DownloadIntentID: row.intentID,
			UpdatedAt:        row.updated,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *bgSubRSSMemStore) LoadDownloaders(_ context.Context) ([]downloadconfig.Downloader, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]downloadconfig.Downloader(nil), s.downloaders...), len(s.downloaders) > 0, nil
}

func (s *bgSubRSSMemStore) LoadV2CandidateSortInputs(_ context.Context) ([]string, map[string]float64, map[int]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.priorityRules...), s.siteUploads, s.siteOrders, nil
}

func (s *bgSubRSSMemStore) CompleteSatisfiedTVSubscription(_ context.Context, username string, id int64, expectedState subscription.State, expectedUpdatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	if sub.InternalState != expectedState || !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	now := s.nextTimestampLocked()
	sub.InternalState = subscription.Completed
	sub.V2State, _ = subscription.V2State(subscription.Completed)
	sub.Config["lack_episode"] = 0
	sub.CompletedAt = &now
	sub.UpdatedAt = now
	return nil
}

func (s *bgSubRSSMemStore) CompleteSatisfiedMovieSubscription(_ context.Context, username string, id int64, expectedState subscription.State, expectedUpdatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	if sub.InternalState != expectedState || !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	now := s.nextTimestampLocked()
	sub.InternalState = subscription.Completed
	sub.V2State, _ = subscription.V2State(subscription.Completed)
	sub.CompletedAt = &now
	sub.UpdatedAt = now
	return nil
}

func (s *bgSubRSSMemStore) CompleteSatisfiedBestVersionTVSubscription(_ context.Context, username string, id int64, expectedState subscription.State, expectedUpdatedAt time.Time) error {
	return s.CompleteSatisfiedTVSubscription(context.Background(), username, id, expectedState, expectedUpdatedAt)
}

func (s *bgSubRSSMemStore) RecordEmptyTVSubscriptionProgress(_ context.Context, username string, id int64, expectedState subscription.State, expectedUpdatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[id]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	if sub.InternalState != expectedState || !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	sub.Config["lack_episode"] = 0
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

// --- downloadflow SubmissionStore / SubscriptionSubmissionStore / RSSSubscriptionSubmissionStore ---

func (s *bgSubRSSMemStore) CreateDownloadIntentTx(_ context.Context, _ pgx.Tx, username string, intent downloader.Intent) (downloader.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.intents[intent.ID]; ok {
		return existing.intent, nil
	}
	s.intents[intent.ID] = &bgSubRSSIntentRecord{
		username: username,
		intent:   intent,
	}
	return intent, nil
}

func (s *bgSubRSSMemStore) CreateDownloadIntentPlanTx(_ context.Context, _ pgx.Tx, username string, plan database.DownloadIntentPlan) (database.DownloadIntentPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[plan.IntentID]
	if !ok || rec.username != username {
		return database.DownloadIntentPlan{}, database.ErrDownloadIntentNotFound
	}
	rec.plan = plan
	return plan, nil
}

func (s *bgSubRSSMemStore) CreateDownloadIntentSuccessInputTx(_ context.Context, _ pgx.Tx, username string, input organization.SuccessInput) (organization.SuccessInput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[input.IntentID]
	if !ok || rec.username != username {
		return organization.SuccessInput{}, database.ErrDownloadIntentNotFound
	}
	rec.successInput = input
	return input, nil
}

func (s *bgSubRSSMemStore) VerifySubscriptionTargetVersionTx(_ context.Context, _ pgx.Tx, username string, subscriptionID int64, expectedUpdatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionTargetNotFound
	}
	if !sub.UpdatedAt.Equal(expectedUpdatedAt.UTC()) {
		return database.ErrSubscriptionTargetConflict
	}
	return nil
}

func (s *bgSubRSSMemStore) BindDownloadIntentSubscriptionTx(_ context.Context, _ pgx.Tx, username string, intentID uuid.UUID, subscriptionID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrDownloadIntentSubscriptionBindingNotFound
	}
	rec, ok := s.intents[intentID]
	if !ok || rec.username != username {
		return database.ErrDownloadIntentSubscriptionBindingNotFound
	}
	if cur := s.subCurrentIntent[subscriptionID]; cur != nil && *cur != intentID {
		return database.ErrDownloadIntentSubscriptionBindingConflict
	}
	idCopy := intentID
	subIDCopy := subscriptionID
	s.subCurrentIntent[subscriptionID] = &idCopy
	rec.subID = &subIDCopy
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

func (s *bgSubRSSMemStore) CompareAndSwapSubscriptionPreciseSearchStateTx(ctx context.Context, _ pgx.Tx, username string, id int64, next subscription.State) error {
	return s.CompareAndSwapSubscriptionPreciseSearchState(ctx, username, id, next)
}

func (s *bgSubRSSMemStore) CompareAndSwapSubscriptionRSSStateTx(_ context.Context, _ pgx.Tx, username string, subscriptionID int64, expected subscription.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionNotFound
	}
	if sub.InternalState != expected {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	next := expected
	if expected == subscription.Active {
		next = subscription.Acquired
	}
	v2State, err := subscription.V2State(next)
	if err != nil {
		return database.ErrInvalidSubscriptionPreciseSearch
	}
	sub.InternalState = next
	sub.V2State = v2State
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

func (s *bgSubRSSMemStore) BindSubscriptionEpisodesTx(_ context.Context, _ pgx.Tx, username string, subscriptionID int64, intentID uuid.UUID, episodes []subscription.Episode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return database.ErrSubscriptionEpisodeNotFound
	}
	if s.episodes[subscriptionID] == nil {
		s.episodes[subscriptionID] = make(map[subscription.Episode]*bgSubRSSEpisodeRow)
	}
	idCopy := intentID
	for _, ep := range episodes {
		row, exists := s.episodes[subscriptionID][ep]
		if !exists {
			s.nextEpRowID++
			row = &bgSubRSSEpisodeRow{id: s.nextEpRowID, subID: subscriptionID, season: ep.Season, episode: ep.Episode}
			s.episodes[subscriptionID][ep] = row
		}
		row.state = subscription.SubscriptionEpisodeAcquired
		row.intentID = &idCopy
		row.updated = s.nextTimestampLocked()
	}
	return nil
}

func (s *bgSubRSSMemStore) VerifySubscriptionEpisodesBoundToIntentTx(_ context.Context, _ pgx.Tx, _ string, subscriptionID int64, intentID uuid.UUID, episodes []subscription.Episode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ep := range episodes {
		row := s.episodes[subscriptionID][ep]
		if row == nil || row.intentID == nil || *row.intentID != intentID {
			return database.ErrSubscriptionPreciseSearchStateConflict
		}
	}
	return nil
}

func (s *bgSubRSSMemStore) VerifyTVBestVersionSubmissionTx(_ context.Context, _ pgx.Tx, username string, subscriptionID int64, _ uuid.UUID, _ []subscription.Episode) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok || sub.Username != username || sub.CompletedAt != nil {
		return false, database.ErrSubscriptionNotFound
	}
	return bgSubRSSIsBestVersion(sub.Config), nil
}

func (s *bgSubRSSMemStore) VerifyTVBestVersionSubmissionReplayTx(_ context.Context, _ pgx.Tx, _ string, _ int64, _ uuid.UUID, _ []subscription.Episode, _ subscription.State) error {
	return nil
}

// --- downloadflow IntentStore + DownloadAcceptanceStore ---

func (s *bgSubRSSMemStore) GetDownloadIntent(_ context.Context, username string, id uuid.UUID) (downloader.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[id]
	if !ok || rec.username != username {
		return downloader.Intent{}, database.ErrDownloadIntentNotFound
	}
	return rec.intent, nil
}

func (s *bgSubRSSMemStore) GetDownloadIntentPlan(_ context.Context, username string, id uuid.UUID) (database.DownloadIntentPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[id]
	if !ok || rec.username != username {
		return database.DownloadIntentPlan{}, database.ErrDownloadIntentPlanNotFound
	}
	return rec.plan, nil
}

func (s *bgSubRSSMemStore) CompareAndSwapDownloadIntent(
	_ context.Context,
	username string,
	id uuid.UUID,
	fromStates []downloader.IntentState,
	next downloader.IntentState,
	torrentHash string,
) (downloader.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[id]
	if !ok || rec.username != username {
		return downloader.Intent{}, database.ErrDownloadIntentNotFound
	}
	allowed := false
	for _, st := range fromStates {
		if rec.intent.State == st {
			allowed = true
			break
		}
	}
	if !allowed {
		return downloader.Intent{}, database.ErrDownloadIntentStateConflict
	}
	updated := rec.intent
	if strings.TrimSpace(torrentHash) != "" {
		var err error
		updated, err = updated.WithTorrentHash(torrentHash)
		if err != nil {
			return downloader.Intent{}, err
		}
	}
	var err error
	updated, err = updated.Transition(next)
	if err != nil {
		return downloader.Intent{}, err
	}
	rec.intent = updated
	return updated, nil
}

func (s *bgSubRSSMemStore) TransitionSubscriptionEpisodesByIntent(
	_ context.Context,
	username string,
	intentID uuid.UUID,
	fromStates []subscription.SubscriptionEpisodeState,
	next subscription.SubscriptionEpisodeState,
) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[intentID]
	if !ok || rec.username != username || rec.subID == nil {
		return 0, nil
	}
	want := make(map[subscription.SubscriptionEpisodeState]struct{}, len(fromStates))
	for _, st := range fromStates {
		want[st] = struct{}{}
	}
	var count int64
	for _, row := range s.episodes[*rec.subID] {
		if row.intentID != nil && *row.intentID == intentID {
			if _, ok := want[row.state]; ok {
				row.state = next
				row.updated = s.nextTimestampLocked()
				count++
			}
		}
	}
	return count, nil
}

func (s *bgSubRSSMemStore) CompareAndSwapSubscriptionStateByIntent(
	_ context.Context,
	username string,
	intentID uuid.UUID,
	current subscription.State,
	next subscription.State,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[intentID]
	if !ok || rec.username != username || rec.subID == nil {
		return nil
	}
	sub := s.subs[*rec.subID]
	if sub == nil || sub.InternalState != current {
		return database.ErrSubscriptionPreciseSearchStateConflict
	}
	v2State, _ := subscription.V2State(next)
	sub.InternalState = next
	sub.V2State = v2State
	sub.UpdatedAt = s.nextTimestampLocked()
	return nil
}

func (s *bgSubRSSMemStore) RecoverSubscriptionDownloadIntent(
	_ context.Context,
	username string,
	intentID uuid.UUID,
	fromStates []downloader.IntentState,
	_ *time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[intentID]
	if !ok || rec.username != username {
		return database.ErrDownloadIntentNotFound
	}
	for _, st := range fromStates {
		if rec.intent.State == st {
			if failed, err := rec.intent.Transition(downloader.IntentFailed); err == nil {
				rec.intent = failed
			}
			break
		}
	}
	if rec.subID != nil {
		sub := s.subs[*rec.subID]
		if sub != nil {
			if cur := s.subCurrentIntent[sub.ID]; cur != nil && *cur == intentID {
				s.subCurrentIntent[sub.ID] = nil
				if sub.InternalState != subscription.PendingIdentification {
					sub.InternalState = subscription.PendingSearch
					sub.V2State = "N"
				}
				sub.UpdatedAt = s.nextTimestampLocked()
			}
		}
		for _, row := range s.episodes[*rec.subID] {
			if row.intentID != nil && *row.intentID == intentID {
				row.state = subscription.SubscriptionEpisodeMissing
				row.intentID = nil
				row.updated = s.nextTimestampLocked()
			}
		}
	}
	return nil
}

// AcceptDownloadIntent mirrors internal/database/download_intent_acceptance.go
// + download_intent_acceptance_movie.go + download_intent_acceptance_tv.go +
// download_intent_acceptance_progress.go 1:1.
func (s *bgSubRSSMemStore) AcceptDownloadIntent(
	ctx context.Context,
	username string,
	id uuid.UUID,
	torrentHash string,
) (downloader.Intent, bool, error) {
	return s.acceptDownloadIntent(ctx, username, id, torrentHash, false)
}

func (s *bgSubRSSMemStore) AcceptDownloadIntentAndFinishSearch(
	ctx context.Context,
	username string,
	id uuid.UUID,
	torrentHash string,
) (downloader.Intent, bool, error) {
	return s.acceptDownloadIntent(ctx, username, id, torrentHash, true)
}

func (s *bgSubRSSMemStore) acceptDownloadIntent(
	_ context.Context,
	username string,
	id uuid.UUID,
	torrentHash string,
	finishSearch bool,
) (downloader.Intent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.intents[id]
	if !ok || rec.username != username {
		return downloader.Intent{}, false, database.ErrDownloadIntentNotFound
	}
	normHash, err := downloader.NormalizeTorrentHash(torrentHash)
	if err != nil {
		return downloader.Intent{}, false, database.ErrInvalidDownloadIntent
	}
	accepted, err := rec.intent.WithTorrentHash(normHash)
	if err != nil {
		return downloader.Intent{}, false, database.ErrDownloadIntentPersistence
	}
	accepted, err = accepted.Transition(downloader.IntentDownloading)
	if err != nil {
		return downloader.Intent{}, false, database.ErrDownloadIntentPersistence
	}
	rec.intent = accepted

	if rec.subID == nil {
		return accepted, true, nil
	}
	sub := s.subs[*rec.subID]
	if sub == nil {
		return accepted, false, database.ErrDownloadIntentPersistence
	}

	// Consume bound episodes (mirroring consumeDownloadIntentEpisodesSQL)
	var consumed []subscription.Episode
	for _, row := range s.episodes[sub.ID] {
		if row.intentID != nil && *row.intentID == id &&
			(row.state == subscription.SubscriptionEpisodeAcquired || row.state == subscription.SubscriptionEpisodeDownloading) {
			row.state = subscription.SubscriptionEpisodeIndexed
			row.updated = s.nextTimestampLocked()
			consumed = append(consumed, subscription.Episode{Season: row.season, Episode: row.episode})
		}
	}

	isTV := strings.EqualFold(strings.TrimSpace(sub.MediaType), "tv") || strings.TrimSpace(sub.MediaType) == "电视剧"
	bestVer := bgSubRSSIsBestVersion(sub.Config)

	now := s.nextTimestampLocked()
	s.subCurrentIntent[sub.ID] = nil

	if !isTV {
		// Movie settlement (mirroring database/download_intent_acceptance_movie.go + progress.go)
		patch, patchErr := database.BuildMovieAcceptanceProgressPatchForParity(sub.Config, rec.plan.MoviePriority)
		if patchErr != nil {
			return downloader.Intent{}, false, patchErr
		}
		for k, v := range patch {
			sub.Config[k] = v
		}
		next := subscription.Completed
		if bestVer {
			var pri *int
			if rec.plan.MoviePriority != nil {
				p := *rec.plan.MoviePriority
				pri = &p
			} else if cur, ok := bgSubRSSAnyInt(sub.Config["current_priority"]); ok {
				pri = &cur
			}
			if !subscription.MovieBestVersionComplete(true, pri) {
				next = subscription.Active
			}
		}
		if sub.InternalState == subscription.PendingIdentification {
			next = subscription.PendingIdentification
		}
		sub.InternalState = next
		sub.V2State, _ = subscription.V2State(next)
		if next == subscription.Completed {
			sub.CompletedAt = &now
		}
		sub.UpdatedAt = now
		return accepted, true, nil
	}

	// TV settlement (mirroring database/download_intent_acceptance_tv.go + download_intent_acceptance.go)
	seasonNum := 1
	if sub.Season != nil {
		seasonNum = *sub.Season
	}
	totalEp, _ := bgSubRSSAnyInt(sub.Config["total_episode"])
	startEp, _ := bgSubRSSAnyInt(sub.Config["start_episode"])
	if startEp < 1 {
		startEp = 1
	}
	noteSet := make(map[int]struct{})
	for _, n := range bgSubRSSConfigInts(sub.Config["note"]) {
		noteSet[n] = struct{}{}
	}
	actual := rec.plan.TVCoverage
	if actual == nil {
		actual = consumed
	}
	for _, ep := range actual {
		noteSet[ep.Episode] = struct{}{}
	}
	orderedNote := make([]int, 0, len(noteSet))
	for n := range noteSet {
		orderedNote = append(orderedNote, n)
	}
	sort.Ints(orderedNote)

	// Count missing episodes mirroring database/download_intent_acceptance.go:
	// target episodes whose subscription_episodes row is absent or 'missing'
	// AND not covered by accepted coverage or already recorded in note!
	missingCount := 0
	for epNum := startEp; epNum <= totalEp; epNum++ {
		if _, inNote := noteSet[epNum]; inNote {
			continue
		}
		row := s.episodes[sub.ID][subscription.Episode{Season: seasonNum, Episode: epNum}]
		if row == nil || row.state == subscription.SubscriptionEpisodeMissing {
			missingCount++
		}
	}

	sub.Config["note"] = orderedNote
	sub.Config["lack_episode"] = missingCount
	next := subscription.PendingSearch
	if missingCount == 0 && !bestVer {
		next = subscription.Completed
	} else if finishSearch && !bestVer && next == subscription.PendingSearch {
		next = subscription.Active
	}
	if sub.InternalState == subscription.PendingIdentification {
		next = subscription.PendingIdentification
	}
	sub.InternalState = next
	sub.V2State, _ = subscription.V2State(next)
	if next == subscription.Completed {
		sub.CompletedAt = &now
	}
	sub.UpdatedAt = now
	return accepted, true, nil
}

// --- Store Helpers ---

func bgSubRSSCloneSubscription(in database.Subscription) database.Subscription {
	cp := in
	if in.Season != nil {
		s := *in.Season
		cp.Season = &s
	}
	if in.CompletedAt != nil {
		t := *in.CompletedAt
		cp.CompletedAt = &t
	}
	if in.Config != nil {
		raw, _ := json.Marshal(in.Config)
		cfg := make(map[string]any)
		_ = json.Unmarshal(raw, &cfg)
		cp.Config = cfg
	}
	return cp
}

func bgSubRSSResourceDescription(raw json.RawMessage) string {
	var doc struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(raw, &doc)
	return doc.Description
}

func bgSubRSSIsBestVersion(cfg map[string]any) bool {
	v, ok := cfg["best_version"]
	if !ok || v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	n, ok := bgSubRSSAnyInt(v)
	return ok && n != 0
}

func bgSubRSSAnyInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		n := int(t)
		return n, t == float64(n)
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func bgSubRSSConfigInts(v any) []int {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case []int:
		return append([]int(nil), t...)
	case []any:
		out := make([]int, 0, len(t))
		for _, item := range t {
			if n, ok := bgSubRSSAnyInt(item); ok {
				out = append(out, n)
			}
		}
		return out
	default:
		return nil
	}
}

// ============================================================================
// Fixtures, Real Go Runner, Live V2 Runner, and Differential Evaluator
// ============================================================================

func bgPipeDiffBuildRSSFixtures(loc *time.Location) ([]bgPipeDiffRSSFeedItem, []bgPipeDiffRSSFeedItem, []map[string]any) {
	now := time.Now().In(loc)
	pub := func(minsAgo int) string {
		return now.Add(-time.Duration(minsAgo) * time.Minute).Format(time.RFC1123Z)
	}
	const gb = 1024 * 1024 * 1024

	site1 := []bgPipeDiffRSSFeedItem{
		// Active TV #1 (Three Body S01, note=[1,2], total=4 -> needs E03, E04)
		{ID: "tb_e01", Title: "Three.Body.S01E01.1080p.WEB-DL.x264-GRP", Description: "三体 第一集", Size: 2 * gb, PubDateRFC: pub(50)},
		{ID: "tb_e03", Title: "Three.Body.S01E03.1080p.WEB-DL.x264-GRP", Description: "三体 第三集", Size: 2 * gb, PubDateRFC: pub(40)},
		{ID: "tb_e04", Title: "Three.Body.S01E04.1080p.WEB-DL.x264-GRP", Description: "三体 第四集", Size: 2 * gb, PubDateRFC: pub(35)},
		{ID: "tb_e03_cam", Title: "Three.Body.S01E03.HDCAM.x264-BAD", Description: "枪版", Size: 1 * gb, PubDateRFC: pub(30)},
		{ID: "tb_s02e01", Title: "Three.Body.S02E01.1080p.WEB-DL.x264-GRP", Description: "三体 第二季", Size: 2 * gb, PubDateRFC: pub(28)},
		// Active TV #2 (Andor S01, note=[1], total=6 -> RSS has E02 only -> partial progress)
		{ID: "andor_e02", Title: "Andor.S01E02.1080p.WEB-DL.x264-GRP", Description: "安多 第二集", Size: 2 * gb, PubDateRFC: pub(25)},
		// Paused TV #3 (state=S) -> must skip
		{ID: "paused_e01", Title: "PausedShow.S01E01.1080p.WEB-DL.x264-GRP", Description: "暂停剧", Size: 2 * gb, PubDateRFC: pub(20)},
		// Pending movie #4 (state=N) -> must skip in RSS refresh
		{ID: "pending_mv", Title: "PendingMovie.2024.1080p.BluRay.x264-GRP", Description: "待搜索电影", Size: 4 * gb, PubDateRFC: pub(18)},
		// Best-version movie #5 (Inception 2010, best_version=1, current_priority=99 -> 2160p=100 upgrades & completes!)
		{ID: "inc_720p", Title: "Inception.2010.720p.BluRay.x264-GRP", Description: "720p lower", Size: 3 * gb, PubDateRFC: pub(15)},
		{ID: "inc_2160p", Title: "Inception.2010.2160p.UHD.BluRay.x265.HDR-GRP", Description: "4K top priority", Size: 12 * gb, PubDateRFC: pub(12)},
		// Best-version movie #6 (Dune 2021, best_version=1, current_priority=98 -> 1080p=99 upgrades & kept with note=[1]!)
		{ID: "dune_1080p", Title: "Dune.2021.1080p.WEB-DL.x264-GRP", Description: "1080p mid priority", Size: 6 * gb, PubDateRFC: pub(10)},
		// Site-restricted movie #7 (sites=[2] -> site1 item must NOT be picked!)
		{ID: "site_rest_mv", Title: "SiteRestricted.2023.1080p.BluRay.x264-GRP", Description: "only on site1", Size: 4 * gb, PubDateRFC: pub(8)},
		// PendingIdentification TV #8 (state=P, total=2 -> RSS downloads E01 & E02, stays P without completing!)
		{ID: "pend_id_e01", Title: "PendingIdentShow.S01E01.1080p.WEB-DL.x264-GRP", Description: "待识别剧 第一集", Size: 2 * gb, PubDateRFC: pub(7)},
		{ID: "pend_id_e02", Title: "PendingIdentShow.S01E02.1080p.WEB-DL.x264-GRP", Description: "待识别剧 第二集", Size: 2 * gb, PubDateRFC: pub(6)},
		// Library-assisted TV #9 (state=R, total=3, exist_episodes=[1,2] in media server -> RSS fills E03 & completes!)
		{ID: "lib_show_e03", Title: "LibraryAssistedShow.S01E03.1080p.WEB-DL.x264-GRP", Description: "媒体库辅助剧 第三集", Size: 2 * gb, PubDateRFC: pub(4)},
	}
	site2 := []bgPipeDiffRSSFeedItem{
		{ID: "s2_unrelated", Title: "UnrelatedDoc.2020.1080p.WEB-DL.x264-GRP", Description: "unrelated", Size: 2 * gb, PubDateRFC: pub(5)},
	}

	catalog := []map[string]any{
		{"type": "电视剧", "title": "Three Body", "original_title": "Three Body", "year": "2023", "tmdbid": 154516, "names": []string{"Three Body", "三体"}, "seasons": map[string][]int{"1": {1, 2, 3, 4}}},
		{"type": "电视剧", "title": "Andor", "original_title": "Andor", "year": "2022", "tmdbid": 83867, "names": []string{"Andor", "安多"}, "seasons": map[string][]int{"1": {1, 2, 3, 4, 5, 6}}},
		{"type": "电视剧", "title": "PausedShow", "original_title": "PausedShow", "year": "2024", "tmdbid": 91001, "names": []string{"PausedShow"}, "seasons": map[string][]int{"1": {1, 2}}},
		{"type": "电影", "title": "PendingMovie", "original_title": "PendingMovie", "year": "2024", "tmdbid": 91002, "names": []string{"PendingMovie"}},
		{"type": "电影", "title": "Inception", "original_title": "Inception", "year": "2010", "tmdbid": 27205, "names": []string{"Inception", "盗梦空间"}},
		{"type": "电影", "title": "Dune", "original_title": "Dune", "year": "2021", "tmdbid": 438631, "names": []string{"Dune", "沙丘"}},
		{"type": "电影", "title": "SiteRestricted", "original_title": "SiteRestricted", "year": "2023", "tmdbid": 91003, "names": []string{"SiteRestricted"}},
		{"type": "电视剧", "title": "PendingIdentShow", "original_title": "PendingIdentShow", "year": "2024", "tmdbid": 91004, "names": []string{"PendingIdentShow"}, "seasons": map[string][]int{"1": {1, 2}}},
		{"type": "电视剧", "title": "LibraryAssistedShow", "original_title": "LibraryAssistedShow", "year": "2024", "tmdbid": 91005, "names": []string{"LibraryAssistedShow"}, "seasons": map[string][]int{"1": {1, 2, 3}}},
	}
	return site1, site2, catalog
}

func bgPipeDiffRunGoSubscribeRSS(
	fakeQB *bgPipeDiffFakeQBServer,
	fakeRSS *bgPipeDiffFakeRSSServer,
	saveDir string,
) (bgPipeDiffSubRefreshResult, error) {
	_, _, catalog := bgPipeDiffBuildRSSFixtures(bgPipeDiffLocation())
	return bgSubRSSRunGoRealPipeline(fakeQB, fakeRSS, catalog, saveDir)
}

func bgSubRSSRunGoRealPipeline(
	fakeQB *bgPipeDiffFakeQBServer,
	fakeRSS *bgPipeDiffFakeRSSServer,
	catalog []map[string]any,
	saveDir string,
) (bgPipeDiffSubRefreshResult, error) {
	ctx := context.Background()
	fakeQB.Reset(nil, nil)
	savePosix := filepath.ToSlash(saveDir)

	// 1. Wire REAL production indexer HTTP client + declarative RSS adapters + siteRegistry
	idxHTTP, err := indexer.NewHTTPClient(4, 15*time.Second, 8<<20)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("indexer.NewHTTPClient: %w", err)
	}
	idxHTTP.SetAllowPrivateHosts(true)

	siteSpecs := []struct {
		id      int
		name    string
		rssPath string
	}{
		{id: 1, name: "SiteAlpha", rssPath: "/rss/site1.xml"},
		{id: 2, name: "SiteBeta", rssPath: "/rss/site2.xml"},
	}
	adapters := make([]indexer.Adapter, 0, len(siteSpecs))
	for _, spec := range siteSpecs {
		ad, adErr := indexer.NewAdapterFromConfig(idxHTTP, spec.id, spec.name, fakeRSS.URL(), "declarative", map[string]any{
			"id":       spec.id,
			"name":     spec.name,
			"base_url": fakeRSS.URL(),
			"format":   "rss",
			"rss_path": spec.rssPath,
		})
		if adErr != nil {
			return bgPipeDiffSubRefreshResult{}, fmt.Errorf("NewAdapterFromConfig(%s): %w", spec.name, adErr)
		}
		adapters = append(adapters, ad)
	}
	siteRegistry := indexer.NewRegistry(adapters)

	// 2. Wire REAL production qBittorrent client + TorrentBytesSubmitter + SubmitterRegistry
	const downloaderID = "11111111-1111-4111-8111-111111111111"
	qbClient, err := downloader.NewQBittorrent(downloader.QBittorrentConfig{
		URL:             fakeQB.URL(),
		Username:        "admin",
		Password:        "parity-password",
		Timeout:         10 * time.Second,
		MaxConnsPerHost: 4,
	})
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("downloader.NewQBittorrent: %w", err)
	}
	defer qbClient.CloseIdleConnections()
	if err := qbClient.Connect(ctx); err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("qbClient.Connect: %w", err)
	}
	submitterRegistry, err := downloadflow.NewSubmitterRegistry(map[string]downloadflow.TorrentSubmitter{
		downloaderID: downloader.NewTorrentBytesSubmitter(qbClient),
	})
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("downloadflow.NewSubmitterRegistry: %w", err)
	}

	// 3. Seed subscriptions matching V2's exact 7-subscription scenario
	seedSubs := []database.Subscription{
		{
			ID: 1, Username: bgSubRSSDefaultUsername, Name: "Three Body", Year: "2023",
			MediaType: string(media.TypeTV), Season: bgPipeDiffIntPtr(1),
			MediaSource: "themoviedb", MediaID: "154516",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"total_episode": 4, "start_episode": 1, "lack_episode": 2,
				"note": []int{1, 2}, "exclude": "CAM|TS|枪版",
				"save_path": savePosix, "aliases": []string{"三体"},
			},
		},
		{
			ID: 2, Username: bgSubRSSDefaultUsername, Name: "Andor", Year: "2022",
			MediaType: string(media.TypeTV), Season: bgPipeDiffIntPtr(1),
			MediaSource: "themoviedb", MediaID: "83867",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"total_episode": 6, "start_episode": 1, "lack_episode": 5,
				"note": []int{1}, "save_path": savePosix, "aliases": []string{"安多"},
			},
		},
		{
			ID: 3, Username: bgSubRSSDefaultUsername, Name: "PausedShow", Year: "2024",
			MediaType: string(media.TypeTV), Season: bgPipeDiffIntPtr(1),
			MediaSource: "themoviedb", MediaID: "91001",
			InternalState: subscription.Paused, V2State: "S",
			Config: map[string]any{
				"total_episode": 2, "start_episode": 1, "lack_episode": 2,
				"save_path": savePosix,
			},
		},
		{
			ID: 4, Username: bgSubRSSDefaultUsername, Name: "PendingMovie", Year: "2024",
			MediaType:   string(media.TypeMovie),
			MediaSource: "themoviedb", MediaID: "91002",
			InternalState: subscription.PendingSearch, V2State: "N",
			Config: map[string]any{
				"save_path": savePosix,
			},
		},
		{
			ID: 5, Username: bgSubRSSDefaultUsername, Name: "Inception", Year: "2010",
			MediaType:   string(media.TypeMovie),
			MediaSource: "themoviedb", MediaID: "27205",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"best_version": 1, "current_priority": 99,
				"filter_groups": []string{"BVGroup"}, "save_path": savePosix,
			},
		},
		{
			ID: 6, Username: bgSubRSSDefaultUsername, Name: "Dune", Year: "2021",
			MediaType:   string(media.TypeMovie),
			MediaSource: "themoviedb", MediaID: "438631",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"best_version": 1, "current_priority": 98,
				"filter_groups": []string{"BVGroup"}, "save_path": savePosix,
			},
		},
		{
			ID: 7, Username: bgSubRSSDefaultUsername, Name: "SiteRestricted", Year: "2023",
			MediaType:   string(media.TypeMovie),
			MediaSource: "themoviedb", MediaID: "91003",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"sites": []int{2}, "save_path": savePosix,
			},
		},
		{
			ID: 8, Username: bgSubRSSDefaultUsername, Name: "PendingIdentShow", Year: "2024",
			MediaType: string(media.TypeTV), Season: bgPipeDiffIntPtr(1),
			MediaSource: "themoviedb", MediaID: "91004",
			InternalState: subscription.PendingIdentification, V2State: "P",
			Config: map[string]any{
				"total_episode": 2, "start_episode": 1, "lack_episode": 2,
				"save_path": savePosix,
			},
		},
		{
			ID: 9, Username: bgSubRSSDefaultUsername, Name: "LibraryAssistedShow", Year: "2024",
			MediaType: string(media.TypeTV), Season: bgPipeDiffIntPtr(1),
			MediaSource: "themoviedb", MediaID: "91005",
			InternalState: subscription.Active, V2State: "R",
			Config: map[string]any{
				"total_episode": 3, "start_episode": 1, "lack_episode": 3,
				"save_path": savePosix,
			},
		},
	}

	memStore := newBGSubRSSMemStore(downloaderID, savePosix, seedSubs)

	// 4. Wire REAL production downloadflow.SubmissionService + downloadflow.Handler
	submissionService, err := downloadflow.NewSubmissionService(
		&bgSubRSSFakeTxBeginner{},
		memStore,
		&bgSubRSSNoopDownloadEnqueuer{},
	)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("downloadflow.NewSubmissionService: %w", err)
	}
	downloadHandler, err := downloadflow.NewHandler(
		memStore,
		siteRegistry,
		submitterRegistry,
	)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("downloadflow.NewHandler: %w", err)
	}

	// 5. Wire REAL production subscriptionflow.NewHandler + subscriptionflow.NewRSSHandler
	//    (mirroring internal/app/app.go:507-549!)
	catalogResolver := newBGSubRSSCatalogResolver(catalog)
	subHandler, err := subscriptionflow.NewHandler(
		memStore,
		&bgSubRSSNoopSearcher{},
		siteRegistry,
		submissionService,
		downloadHandler,
	)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("subscriptionflow.NewHandler: %w", err)
	}
	subHandler.SetMediaDetailResolver(catalogResolver)
	subHandler.SetExistingEpisodesSource(&bgSubRSSExistingEpisodesSource{
		byTMDB: map[string][]subscription.Episode{
			"91005": {{Season: 1, Episode: 1}, {Season: 1, Episode: 2}},
		},
	})

	pollEnqueuer := &bgSubRSSPollEnqueuer{}
	rssHandler, err := subscriptionflow.NewRSSHandler(
		memStore,
		subHandler,
		siteRegistry,
		pollEnqueuer,
		30*time.Minute,
	)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("subscriptionflow.NewRSSHandler: %w", err)
	}
	rssHandler.SetMediaRecognizer(catalogResolver)

	// 6. Execute 2 full production RSS sweep -> poll -> match passes
	var result bgPipeDiffSubRefreshResult
	for pass := 1; pass <= 2; pass++ {
		if pass > 1 {
			memStore.AdvanceTimeForNextPass(31 * time.Minute)
		}
		cutoff := time.Now().UTC()
		state, sweepErr := rssHandler.HandleRSSSweep(ctx, cutoff, jobs.RSSSweepState{})
		if errors.Is(sweepErr, jobs.ErrRSSSweepPending) {
			for _, pollArgs := range pollEnqueuer.DrainPolls() {
				if pollErr := rssHandler.HandleRSSPoll(ctx, pollArgs); pollErr != nil {
					return bgPipeDiffSubRefreshResult{}, fmt.Errorf("pass %d HandleRSSPoll(site=%d): %w", pass, pollArgs.SiteID, pollErr)
				}
			}
			_, sweepErr = rssHandler.HandleRSSSweep(ctx, cutoff, state)
		}
		if sweepErr != nil {
			return bgPipeDiffSubRefreshResult{}, fmt.Errorf("pass %d HandleRSSSweep: %w", pass, sweepErr)
		}

		adds := fakeQB.ResetAddCallsOnly()
		pushed := make([]string, 0, len(adds))
		for _, a := range adds {
			pushed = append(pushed, a.TorrentName)
		}
		sort.Strings(pushed)
		if pass == 1 {
			result.Pass1Pushed = pushed
		} else {
			result.Pass2Pushed = pushed
		}
		result.Passes = append(result.Passes, bgPipeDiffSubPassSnapshot{
			Subscribes: memStore.SnapshotActiveSubscribes(),
		})
	}
	return result, nil
}

func bgPipeDiffRunV2SubscribeRSS(
	repoRoot, v2Root, v2Python string,
	fakeQB *bgPipeDiffFakeQBServer,
	fakeRSS *bgPipeDiffFakeRSSServer,
	catalog []map[string]any,
	saveDir string,
) (bgPipeDiffSubRefreshResult, error) {
	fakeQB.Reset(nil, nil)
	savePosix := filepath.ToSlash(saveDir)

	seedSites := []map[string]any{
		{"id": 1, "name": "SiteAlpha", "domain": "site-alpha.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site1.xml", "pri": 1},
		{"id": 2, "name": "SiteBeta", "domain": "site-beta.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site2.xml", "pri": 2},
	}
	seedIndexers := map[string]map[string]any{
		"site-alpha.local": {"id": 1, "name": "SiteAlpha", "domain": "site-alpha.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site1.xml", "pri": 1, "public": false},
		"site-beta.local":  {"id": 2, "name": "SiteBeta", "domain": "site-beta.local", "url": fakeRSS.URL(), "rss": fakeRSS.URL() + "/rss/site2.xml", "pri": 2, "public": false},
	}
	seedSubs := []map[string]any{
		{"id": 1, "name": "Three Body", "year": "2023", "type": "电视剧", "tmdbid": 154516, "season": 1, "total_episode": 4, "start_episode": 1, "lack_episode": 2, "state": "R", "note": []int{1, 2}, "exclude": "CAM|TS|枪版", "save_path": savePosix},
		{"id": 2, "name": "Andor", "year": "2022", "type": "电视剧", "tmdbid": 83867, "season": 1, "total_episode": 6, "start_episode": 1, "lack_episode": 5, "state": "R", "note": []int{1}, "save_path": savePosix},
		{"id": 3, "name": "PausedShow", "year": "2024", "type": "电视剧", "tmdbid": 91001, "season": 1, "total_episode": 2, "start_episode": 1, "lack_episode": 2, "state": "S", "save_path": savePosix},
		{"id": 4, "name": "PendingMovie", "year": "2024", "type": "电影", "tmdbid": 91002, "state": "N", "save_path": savePosix},
		{"id": 5, "name": "Inception", "year": "2010", "type": "电影", "tmdbid": 27205, "state": "R", "best_version": 1, "current_priority": 99, "filter_groups": []string{"BVGroup"}, "save_path": savePosix},
		{"id": 6, "name": "Dune", "year": "2021", "type": "电影", "tmdbid": 438631, "state": "R", "best_version": 1, "current_priority": 98, "filter_groups": []string{"BVGroup"}, "save_path": savePosix},
		{"id": 7, "name": "SiteRestricted", "year": "2023", "type": "电影", "tmdbid": 91003, "state": "R", "sites": []int{2}, "save_path": savePosix},
		{"id": 8, "name": "PendingIdentShow", "year": "2024", "type": "电视剧", "tmdbid": 91004, "season": 1, "total_episode": 2, "start_episode": 1, "lack_episode": 2, "state": "P", "save_path": savePosix},
		{"id": 9, "name": "LibraryAssistedShow", "year": "2024", "type": "电视剧", "tmdbid": 91005, "season": 1, "total_episode": 3, "start_episode": 1, "lack_episode": 3, "state": "R", "save_path": savePosix},
	}

	payload := map[string]any{
		"flow":            "subscribe_refresh_rss",
		"qb_url":          fakeQB.URL(),
		"torrent_tag":     "MOVIEPILOT",
		"passes":          2,
		"seed_sites":      seedSites,
		"seed_indexers":   seedIndexers,
		"seed_subscribes": seedSubs,
		"media_catalog":   catalog,
		"exist_episodes": map[string]map[string][]int{
			"91005": {"1": {1, 2}},
		},
		"seed_settings": map[string]any{
			"RssSites": []int{1, 2},
			"UserFilterRuleGroups": []map[string]any{
				{"name": "BVGroup", "rule_string": "4K > 1080P > 720P", "media_type": "", "category": ""},
			},
			"TorrentsPriority": "torrent",
			"Directories": []map[string]any{
				{
					"name": "dl", "storage": "local", "download_path": savePosix, "priority": 1,
					"monitor_type": "downloader", "transfer_type": "copy",
					"library_storage": "local", "library_path": savePosix + "/lib",
				},
			},
		},
	}

	env, err := bgPipeDiffRunV2Probe(repoRoot, v2Root, v2Python, payload)
	if err != nil {
		return bgPipeDiffSubRefreshResult{}, err
	}
	var out bgPipeDiffSubRefreshResult
	if err := json.Unmarshal(env.Result, &out); err != nil {
		return bgPipeDiffSubRefreshResult{}, fmt.Errorf("unmarshal v2 subscribe result: %w", err)
	}
	_, _, adds, _ := fakeQB.Snapshot()
	pushed := make([]string, 0, len(adds))
	for _, a := range adds {
		pushed = append(pushed, a.TorrentName)
	}
	sort.Strings(pushed)
	out.Pass1Pushed = pushed
	out.Pass2Pushed = []string{}
	return out, nil
}

// evaluateBGSubscribeRefreshRSSDifferential runs live Python V2 SubscribeChain.refresh
// against the REAL production Go subscriptionflow.NewRSSHandler + subscriptionflow.NewHandler
// + downloadflow.Handler + downloader.QBittorrent pipeline.
func evaluateBGSubscribeRefreshRSSDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_bg_subscribe_refresh_rss"}
	loc := bgPipeDiffLocation()
	site1, site2, catalog := bgPipeDiffBuildRSSFixtures(loc)

	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeRSS := newBGPipeDiffFakeRSSServer(site1, site2)
	defer fakeRSS.Close()

	tmpSave, err := os.MkdirTemp("", "mp-bg-sub-save-*")
	if err != nil {
		return stats, err
	}
	defer os.RemoveAll(tmpSave)

	v2Res, err := bgPipeDiffRunV2SubscribeRSS(repoRoot, v2Root, v2Python, fakeQB, fakeRSS, catalog, tmpSave)
	if err != nil {
		return stats, err
	}
	goRes, err := bgSubRSSRunGoRealPipeline(fakeQB, fakeRSS, catalog, tmpSave)
	if err != nil {
		return stats, err
	}

	// 1. Total torrents pushed to fake qBittorrent across pass 1 + pass 2
	goTotalPushed := append(append([]string(nil), goRes.Pass1Pushed...), goRes.Pass2Pushed...)
	sort.Strings(goTotalPushed)
	pushOK := reflect.DeepEqual(v2Res.Pass1Pushed, goTotalPushed)
	bgPipeDiffRecordCheck(&stats, addResult, "qbittorrent_pushed_torrents_exact_set", pushOK,
		fmt.Sprintf("v2=%v go=%v", v2Res.Pass1Pushed, goTotalPushed))

	// 2. Pass 2 duplicate-download prevention (zero duplicate pushes)
	dupOK := len(goRes.Pass2Pushed) == 0 && len(v2Res.Passes) == 2 && len(goRes.Passes) == 2 &&
		reflect.DeepEqual(v2Res.Passes[0], v2Res.Passes[1]) && reflect.DeepEqual(goRes.Passes[0], goRes.Passes[1])
	bgPipeDiffRecordCheck(&stats, addResult, "second_refresh_zero_duplicate_downloads", dupOK,
		fmt.Sprintf("go_pass2_pushed=%v v2_stable=%v go_stable=%v",
			goRes.Pass2Pushed,
			len(v2Res.Passes) == 2 && reflect.DeepEqual(v2Res.Passes[0], v2Res.Passes[1]),
			len(goRes.Passes) == 2 && reflect.DeepEqual(goRes.Passes[0], goRes.Passes[1]),
		))

	// 3. Pass 1 Subscribe DB state snapshot parity
	pass1OK := len(v2Res.Passes) >= 1 && len(goRes.Passes) >= 1 &&
		reflect.DeepEqual(v2Res.Passes[0], goRes.Passes[0])
	bgPipeDiffRecordCheck(&stats, addResult, "pass1_subscribe_db_state_parity", pass1OK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.Passes[0], goRes.Passes[0]))

	// 4. Pass 2 Subscribe DB state snapshot parity
	pass2OK := len(v2Res.Passes) >= 2 && len(goRes.Passes) >= 2 &&
		reflect.DeepEqual(v2Res.Passes[1], goRes.Passes[1])
	bgPipeDiffRecordCheck(&stats, addResult, "pass2_subscribe_db_state_parity", pass2OK,
		fmt.Sprintf("v2=%+v go=%+v", v2Res.Passes[1], goRes.Passes[1]))

	// 5. Per-subscription behavioral assertions verified against both V2 and Go
	indexByID := func(rows []bgPipeDiffSubSnapshot) map[int64]bgPipeDiffSubSnapshot {
		m := make(map[int64]bgPipeDiffSubSnapshot, len(rows))
		for _, r := range rows {
			m[r.ID] = r
		}
		return m
	}
	v2Map := indexByID(v2Res.Passes[0].Subscribes)
	goMap := indexByID(goRes.Passes[0].Subscribes)

	// Sub #1 (Three Body): completed and deleted in both
	_, v2Has1 := v2Map[1]
	_, goHas1 := goMap[1]
	bgPipeDiffRecordCheck(&stats, addResult, "active_tv_three_body_completed_and_removed", !v2Has1 && !goHas1,
		fmt.Sprintf("v2_present=%v go_present=%v", v2Has1, goHas1))

	// Sub #2 (Andor): partial fill note=[1,2], lack_episode=4, state=R
	v2Andor, goAndor := v2Map[2], goMap[2]
	andorOK := reflect.DeepEqual(v2Andor, goAndor) && reflect.DeepEqual(goAndor.Note, []int{1, 2}) && goAndor.LackEpisode == 4 && goAndor.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "active_tv_andor_partial_episode_mutation", andorOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Andor, goAndor))

	// Sub #3 (PausedShow): untouched state=S
	v2Paused, goPaused := v2Map[3], goMap[3]
	pausedOK := reflect.DeepEqual(v2Paused, goPaused) && goPaused.State == "S"
	bgPipeDiffRecordCheck(&stats, addResult, "paused_subscribe_skipped", pausedOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Paused, goPaused))

	// Sub #4 (PendingMovie): untouched state=N
	v2Pending, goPending := v2Map[4], goMap[4]
	pendingOK := reflect.DeepEqual(v2Pending, goPending) && goPending.State == "N"
	bgPipeDiffRecordCheck(&stats, addResult, "pending_new_subscribe_skipped_by_rss", pendingOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Pending, goPending))

	// Sub #5 (Inception best_version=1): 2160p priority=100 upgraded & completed/removed
	_, v2Has5 := v2Map[5]
	_, goHas5 := goMap[5]
	bgPipeDiffRecordCheck(&stats, addResult, "movie_best_version_top_priority_completed", !v2Has5 && !goHas5,
		fmt.Sprintf("v2_present=%v go_present=%v", v2Has5, goHas5))

	// Sub #6 (Dune best_version=1): upgraded current_priority 98 -> 99, note=[1], kept alive
	v2Dune, goDune := v2Map[6], goMap[6]
	duneOK := reflect.DeepEqual(v2Dune, goDune) && goDune.CurrentPriority != nil && *goDune.CurrentPriority == 99 && reflect.DeepEqual(goDune.Note, []int{1}) && goDune.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "movie_best_version_mid_priority_upgraded_and_kept", duneOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Dune, goDune))

	// Sub #7 (SiteRestricted): untouched, site1 item ignored
	v2Rest, goRest := v2Map[7], goMap[7]
	restOK := reflect.DeepEqual(v2Rest, goRest) && goRest.State == "R"
	bgPipeDiffRecordCheck(&stats, addResult, "site_whitelist_rule_respected", restOK,
		fmt.Sprintf("v2=%+v go=%+v", v2Rest, goRest))

	// Sub #8 (PendingIdentShow state=P): downloaded E01 & E02, note=[1,2], lack=0, MUST stay P!
	v2PendID, goPendID := v2Map[8], goMap[8]
	pendIDOK := reflect.DeepEqual(v2PendID, goPendID) && goPendID.State == "P" && reflect.DeepEqual(goPendID.Note, []int{1, 2}) && goPendID.LackEpisode == 0
	bgPipeDiffRecordCheck(&stats, addResult, "pending_identification_p_downloads_without_completing", pendIDOK,
		fmt.Sprintf("v2=%+v go=%+v", v2PendID, goPendID))

	// Sub #9 (LibraryAssistedShow): exist_episodes=[1,2] + RSS E03 -> completed and removed
	_, v2Has9 := v2Map[9]
	_, goHas9 := goMap[9]
	bgPipeDiffRecordCheck(&stats, addResult, "library_assisted_tv_completed_and_removed", !v2Has9 && !goHas9,
		fmt.Sprintf("v2_present=%v go_present=%v", v2Has9, goHas9))

	return stats, nil
}
