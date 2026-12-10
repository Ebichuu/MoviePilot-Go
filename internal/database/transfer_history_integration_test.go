//go:build integration

package database

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

// TestTransferHistoryStoreIntegration 用真实的整理批次/快照验证只读历史投影：
// 列表、按用户/标题过滤、总数以及按天/按月统计。
func TestTransferHistoryStoreIntegration(t *testing.T) {
	store := newDownloadIntentPlanIntegrationStore(t)
	const username = "transfer-history-owner"
	insertDownloadIntentIntegrationUsers(t, store, username, "transfer-history-other")
	siteID := insertDownloadIntentPlanIntegrationSite(t, store, "transfer-history-site")

	intent := mustDatabaseDownloadIntent(t, username, "transfer-history-resource")
	if _, err := store.CreateDownloadIntent(t.Context(), username, intent); err != nil {
		t.Fatalf("create download intent: %v", err)
	}
	plan := downloadIntentPlanIntegrationFixture(intent.ID, siteID, "transfer-history-resource")
	if _, err := store.CreateDownloadIntentPlan(t.Context(), username, plan); err != nil {
		t.Fatalf("create download plan: %v", err)
	}
	if _, err := store.db.Pool.Exec(t.Context(), `
		UPDATE download_intents SET state='completed', torrent_hash=$2 WHERE id=$1`,
		intent.ID, strings.Repeat("b", 40)); err != nil {
		t.Fatalf("complete download intent fixture: %v", err)
	}

	input := organization.SuccessInput{
		IntentID: intent.ID, Version: organization.CurrentSuccessVersion,
		Username: username,
		Media: organization.MediaContext{
			Source: "tmdb", MediaID: "42", TitleYear: "History Example (2026)",
			MediaType: "电视剧", Category: "剧情",
		},
		ResourceTerm: "1080p WEB-DL",
		Episodes:     []organization.Episode{{Season: 1, Episode: 1}, {Season: 2, Episode: 1}},
	}
	createDownloadSuccessInputIntegration(t, store, username, input)

	root := t.TempDir()
	organizationPlan, err := organizer.BuildPlan(filepath.Join(root, "library"), []organizer.Operation{
		organizationTestOperation(filepath.Join(root, "downloads", "s01e01.mkv"), filepath.Join(root, "library", "history", "s01e01.mkv"), organizer.Copy),
		organizationTestOperation(filepath.Join(root, "downloads", "s02e01.mkv"), filepath.Join(root, "library", "history", "s02e01.mkv"), organizer.Copy),
	})
	if err != nil {
		t.Fatalf("BuildPlan() error = %v", err)
	}
	groupOne, err := organization.BuildGroupKey(input.Media, 1)
	if err != nil {
		t.Fatalf("BuildGroupKey(1) error = %v", err)
	}
	groupTwo, err := organization.BuildGroupKey(input.Media, 2)
	if err != nil {
		t.Fatalf("BuildGroupKey(2) error = %v", err)
	}
	batchID := uuid.NewSHA1(intent.ID, []byte(organizationPlan.ID))
	snapshots := []organization.SuccessSnapshot{
		{
			BatchID: batchID, IntentID: intent.ID, GroupKey: groupTwo,
			Version: input.Version, Username: username, NeedNotify: true, Media: input.Media,
			Files: []organization.FileFact{{
				Ordinal: 1, Role: "video", SizeBytes: organizationPlan.Operations[1].ExpectedSize,
				Season: 2, Episodes: []int{1}, ResourceTerm: input.ResourceTerm,
			}},
		},
		{
			BatchID: batchID, IntentID: intent.ID, GroupKey: groupOne,
			Version: input.Version, Username: username, NeedNotify: true, Media: input.Media,
			Files: []organization.FileFact{{
				Ordinal: 0, Role: "video", SizeBytes: organizationPlan.Operations[0].ExpectedSize,
				Season: 1, Episodes: []int{1}, ResourceTerm: input.ResourceTerm,
			}},
		},
	}
	if _, err := store.CreateOrganizationBatch(
		t.Context(), username, intent.ID, filepath.Join(root, "downloads"), organizationPlan, snapshots,
	); err != nil {
		t.Fatalf("CreateOrganizationBatch() error = %v", err)
	}
	createOrganizationSuccessSnapshotsIntegration(t, store, username, snapshots)

	entries, err := store.ListTransferHistory(t.Context(), "", "", 0, -5)
	if err != nil {
		t.Fatalf("ListTransferHistory() error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("ListTransferHistory() = %d 条, want 2", len(entries))
	}
	if entries[0].Username != username || entries[0].TitleYear != "History Example (2026)" ||
		entries[0].MediaType != "电视剧" {
		t.Fatalf("历史投影 = %#v", entries[0])
	}
	if len(entries[0].FileFacts) != 1 || entries[0].FileFacts[0].ResourceTerm != "1080p WEB-DL" {
		t.Fatalf("历史文件事实 = %#v", entries[0].FileFacts)
	}

	filtered, err := store.ListTransferHistory(t.Context(), username, "example", 10, 0)
	if err != nil || len(filtered) != 2 {
		t.Fatalf("按标题过滤 = (%d, %v)", len(filtered), err)
	}
	if missing, err := store.ListTransferHistory(t.Context(), username, "不存在的标题", 10, 0); err != nil || len(missing) != 0 {
		t.Fatalf("无匹配过滤 = (%d, %v)", len(missing), err)
	}
	if other, err := store.ListTransferHistory(t.Context(), "transfer-history-other", "", 10, 0); err != nil || len(other) != 0 {
		t.Fatalf("其他用户历史 = (%d, %v)", len(other), err)
	}

	total, err := store.CountTransferHistory(t.Context(), "", "")
	if err != nil || total != 2 {
		t.Fatalf("CountTransferHistory() = (%d, %v)", total, err)
	}
	if total, err := store.CountTransferHistory(t.Context(), "transfer-history-other", ""); err != nil || total != 0 {
		t.Fatalf("其他用户总数 = (%d, %v)", total, err)
	}

	byDay, err := store.CountTransferHistoryByDay(t.Context(), 3)
	if err != nil {
		t.Fatalf("CountTransferHistoryByDay() error = %v", err)
	}
	if len(byDay) != 3 || byDay[2] != 2 || byDay[0] != 0 || byDay[1] != 0 {
		t.Fatalf("CountTransferHistoryByDay(3) = %#v", byDay)
	}
	ignored, err := store.CountTransferHistoryByDay(t.Context(), 0)
	if err != nil || len(ignored) != 7 {
		t.Fatalf("非法 days 归一化 = (%d, %v)", len(ignored), err)
	}

	movies, shows, err := store.CountTransferHistoryMonth(t.Context())
	if err != nil || movies != 0 || shows != 2 {
		t.Fatalf("CountTransferHistoryMonth() = (%d, %d, %v)", movies, shows, err)
	}
}

// TestTransferHistoryTimezoneIntegration 验证按日/按月统计严格使用目标时区，不受 PostgreSQL 会话时区影响：
// 2024-05-10 01:00 Asia/Shanghai (= 2024-05-09 17:00 UTC) 在 Asia/Shanghai 下计入当天，在 UTC 下计入前一天；
// 2024-05-01 01:00 Asia/Shanghai (= 2024-04-30 17:00 UTC) 在 Asia/Shanghai 下计入 5 月，在 UTC 下不计入 5 月。
func TestTransferHistoryTimezoneIntegration(t *testing.T) {
	store := newDownloadIntentPlanIntegrationStore(t)
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation(Asia/Shanghai): %v", err)
	}
	fixedPlus8 := time.FixedZone("CST+8", 8*3600)

	const username = "transfer-tz-owner"
	insertDownloadIntentIntegrationUsers(t, store, username)
	siteID := insertDownloadIntentPlanIntegrationSite(t, store, "transfer-tz-site")

	insertSnapshotAt := func(resourceName, mediaType string, createdAt time.Time) {
		t.Helper()
		intent := mustDatabaseDownloadIntent(t, username, resourceName)
		if _, err := store.CreateDownloadIntent(t.Context(), username, intent); err != nil {
			t.Fatalf("CreateDownloadIntent(%s): %v", resourceName, err)
		}
		plan := downloadIntentPlanIntegrationFixture(intent.ID, siteID, resourceName)
		if _, err := store.CreateDownloadIntentPlan(t.Context(), username, plan); err != nil {
			t.Fatalf("CreateDownloadIntentPlan(%s): %v", resourceName, err)
		}
		if _, err := store.db.Pool.Exec(t.Context(), `
			UPDATE download_intents SET state='completed', torrent_hash=$2 WHERE id=$1`,
			intent.ID, strings.Repeat(resourceName[:1], 40)); err != nil {
			t.Fatalf("complete intent(%s): %v", resourceName, err)
		}

		input := organization.SuccessInput{
			IntentID: intent.ID, Version: organization.CurrentSuccessVersion,
			Username: username,
			Media: organization.MediaContext{
				Source: "tmdb", MediaID: resourceName, TitleYear: resourceName + " (2026)",
				MediaType: mediaType, Category: "剧情",
			},
			ResourceTerm: "1080p WEB-DL",
		}
		createDownloadSuccessInputIntegration(t, store, username, input)

		root := t.TempDir()
		organizationPlan, err := organizer.BuildPlan(filepath.Join(root, "library"), []organizer.Operation{
			organizationTestOperation(
				filepath.Join(root, "downloads", resourceName+".mkv"),
				filepath.Join(root, "library", resourceName+".mkv"),
				organizer.Copy,
			),
		})
		if err != nil {
			t.Fatalf("BuildPlan(%s): %v", resourceName, err)
		}
		groupKey, err := organization.BuildGroupKey(input.Media, 0)
		if err != nil {
			t.Fatalf("BuildGroupKey(%s): %v", resourceName, err)
		}
		batchID := uuid.NewSHA1(intent.ID, []byte(organizationPlan.ID))
		snapshots := []organization.SuccessSnapshot{{
			BatchID: batchID, IntentID: intent.ID, GroupKey: groupKey,
			Version: input.Version, Username: username, NeedNotify: true, Media: input.Media,
			Files: []organization.FileFact{{
				Ordinal: 0, Role: "video", SizeBytes: organizationPlan.Operations[0].ExpectedSize,
				ResourceTerm: input.ResourceTerm,
			}},
		}}
		if _, err := store.CreateOrganizationBatch(
			t.Context(), username, intent.ID, filepath.Join(root, "downloads"), organizationPlan, snapshots,
		); err != nil {
			t.Fatalf("CreateOrganizationBatch(%s): %v", resourceName, err)
		}
		// In this isolated test schema, backdate the snapshot's created_at to the exact boundary instant.
		if _, err := store.db.Pool.Exec(t.Context(), `
			ALTER TABLE organization_success_snapshots DISABLE TRIGGER organization_success_snapshots_immutable`); err != nil {
			t.Fatalf("disable snapshot trigger(%s): %v", resourceName, err)
		}
		_, updateErr := store.db.Pool.Exec(t.Context(), `
			UPDATE organization_success_snapshots SET created_at = $1 WHERE batch_id = $2 AND group_key = $3`,
			createdAt.UTC(), batchID, groupKey)
		if _, enableErr := store.db.Pool.Exec(t.Context(), `
			ALTER TABLE organization_success_snapshots ENABLE TRIGGER organization_success_snapshots_immutable`); enableErr != nil {
			t.Fatalf("enable snapshot trigger(%s): %v", resourceName, enableErr)
		}
		if updateErr != nil {
			t.Fatalf("set snapshot created_at(%s): %v", resourceName, updateErr)
		}
	}

	// 2024-05-10 01:00 Asia/Shanghai == 2024-05-09 17:00 UTC (historical year avoids colliding with live time.Now()).
	earlyDayCST := time.Date(2024, 5, 10, 1, 0, 0, 0, shanghai)
	// 2024-05-01 01:00 Asia/Shanghai == 2024-04-30 17:00 UTC.
	earlyMonthCST := time.Date(2024, 5, 1, 1, 0, 0, 0, shanghai)
	insertSnapshotAt("a-day-boundary", "电影", earlyDayCST)
	insertSnapshotAt("b-month-boundary", "电视剧", earlyMonthCST)

	fixedNow := time.Date(2024, 5, 10, 12, 0, 0, 0, shanghai)

	// Under Asia/Shanghai: 01:00 CST is counted in today (index 2).
	gotCST, err := store.countTransferHistoryByDayAt(t.Context(), 3, fixedNow, shanghai)
	if err != nil {
		t.Fatalf("countTransferHistoryByDayAt(Asia/Shanghai): %v", err)
	}
	if !slices.Equal(gotCST, []int{0, 0, 1}) {
		t.Fatalf("Asia/Shanghai counts = %v, want [0 0 1]", gotCST)
	}

	// Under UTC: 17:00 previous UTC day is counted in yesterday (index 1).
	gotUTC, err := store.countTransferHistoryByDayAt(t.Context(), 3, fixedNow, time.UTC)
	if err != nil {
		t.Fatalf("countTransferHistoryByDayAt(UTC): %v", err)
	}
	if !slices.Equal(gotUTC, []int{0, 1, 0}) {
		t.Fatalf("UTC counts = %v, want [0 1 0]", gotUTC)
	}

	// Under FixedZone(+8): works without PG recognizing the zone name.
	gotFixed, err := store.countTransferHistoryByDayAt(t.Context(), 3, fixedNow, fixedPlus8)
	if err != nil {
		t.Fatalf("countTransferHistoryByDayAt(FixedZone): %v", err)
	}
	if !slices.Equal(gotFixed, []int{0, 0, 1}) {
		t.Fatalf("FixedZone(+8) counts = %v, want [0 0 1]", gotFixed)
	}

	// Store.SetLocation drives the default (loc == nil) path.
	store.SetLocation(shanghai)
	gotStoreDefault, err := store.countTransferHistoryByDayAt(t.Context(), 3, fixedNow, nil)
	if err != nil {
		t.Fatalf("countTransferHistoryByDayAt(store default): %v", err)
	}
	if !slices.Equal(gotStoreDefault, []int{0, 0, 1}) {
		t.Fatalf("store default counts = %v, want [0 0 1]", gotStoreDefault)
	}

	// Monthly counts: earlyMayCST is in May under Asia/Shanghai (1 movie + 1 tv),
	// but in April under UTC (only 1 movie in May).
	moviesCST, showsCST, err := store.countTransferHistoryMonthAt(t.Context(), fixedNow, shanghai)
	if err != nil || moviesCST != 1 || showsCST != 1 {
		t.Fatalf("countTransferHistoryMonthAt(Asia/Shanghai) = (%d, %d, %v), want (1, 1, nil)", moviesCST, showsCST, err)
	}
	moviesUTC, showsUTC, err := store.countTransferHistoryMonthAt(t.Context(), fixedNow, time.UTC)
	if err != nil || moviesUTC != 1 || showsUTC != 0 {
		t.Fatalf("countTransferHistoryMonthAt(UTC) = (%d, %d, %v), want (1, 0, nil)", moviesUTC, showsUTC, err)
	}

	// Public CountTransferHistoryByDayInLocation / CountTransferHistoryMonthInLocation with live timestamp.
	insertSnapshotAt("c-live-now", "电影", time.Now().UTC())
	liveDays, err := store.CountTransferHistoryByDayInLocation(t.Context(), 3, shanghai)
	if err != nil || !slices.Equal(liveDays, []int{0, 0, 1}) {
		t.Fatalf("CountTransferHistoryByDayInLocation(live) = (%v, %v), want ([0 0 1], nil)", liveDays, err)
	}
	liveMovies, liveShows, err := store.CountTransferHistoryMonthInLocation(t.Context(), shanghai)
	if err != nil || liveMovies != 1 || liveShows != 0 {
		t.Fatalf("CountTransferHistoryMonthInLocation(live) = (%d, %d, %v), want (1, 0, nil)", liveMovies, liveShows, err)
	}
}
