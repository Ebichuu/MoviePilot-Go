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

func TestListCompletedIntentTargetPathsTxFiltersMediaTypeAndTVSeason(t *testing.T) {
	store := newDownloadIntentPlanIntegrationStore(t)
	owner := "resub-edge-owner"
	insertDownloadIntentIntegrationUsers(t, store, owner)
	siteID := insertDownloadIntentPlanIntegrationSite(t, store, "resub-edge-site")
	ctx := t.Context()

	// 1. Seed a completed TV show with TMDB ID "77777" containing BOTH Season 1 and Season 2 files.
	tvMedia := organization.MediaContext{
		Source:      "tmdb",
		MediaID:     "77777",
		TitleYear:   "Collision Show (2024)",
		MediaType:   "电视剧",
		Category:    "国产剧",
		VoteAverage: 8.5,
		PosterURL:   "https://image.example/poster.jpg",
		BackdropURL: "https://image.example/backdrop.jpg",
	}
	tvIntent := mustDatabaseDownloadIntent(t, owner, "tv-77777-completed")
	if _, err := store.CreateDownloadIntent(ctx, owner, tvIntent); err != nil {
		t.Fatalf("CreateDownloadIntent(tv): %v", err)
	}
	if _, err := store.CreateDownloadIntentPlan(ctx, owner, downloadIntentPlanIntegrationFixture(tvIntent.ID, siteID, "tv-77777-completed")); err != nil {
		t.Fatalf("CreateDownloadIntentPlan(tv): %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `UPDATE download_intents SET state='completed', torrent_hash=$2 WHERE id=$1`, tvIntent.ID, strings.Repeat("b", 40)); err != nil {
		t.Fatalf("complete tv intent: %v", err)
	}
	tvInput := organization.SuccessInput{
		IntentID:     tvIntent.ID,
		Version:      1,
		Username:     owner,
		Background:   true,
		Media:        tvMedia,
		ResourceTerm: "1080p",
		Episodes:     []organization.Episode{{Season: 1, Episode: 1}, {Season: 1, Episode: 2}, {Season: 2, Episode: 1}},
	}
	createDownloadSuccessInputIntegration(t, store, owner, tvInput)

	root := t.TempDir()
	s1e1Target := filepath.Join(root, "library", "Season 1", "S01E01.mkv")
	s1e2Target := filepath.Join(root, "library", "Season 1", "S01E02.mkv")
	s2Target := filepath.Join(root, "library", "Season 2", "S02E01.mkv")
	orgPlan, err := organizer.BuildPlan(filepath.Join(root, "library"), []organizer.Operation{
		organizationTestOperation(filepath.Join(root, "downloads", "s01e01.mkv"), s1e1Target, organizer.Copy),
		organizationTestOperation(filepath.Join(root, "downloads", "s01e02.mkv"), s1e2Target, organizer.Copy),
		organizationTestOperation(filepath.Join(root, "downloads", "s02e01.mkv"), s2Target, organizer.Copy),
	})
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	groupOne, err := organization.BuildGroupKey(tvMedia, 1)
	if err != nil {
		t.Fatalf("BuildGroupKey(1): %v", err)
	}
	groupTwo, err := organization.BuildGroupKey(tvMedia, 2)
	if err != nil {
		t.Fatalf("BuildGroupKey(2): %v", err)
	}
	batchID := uuid.NewSHA1(tvIntent.ID, []byte(orgPlan.ID))
	snapshots := []organization.SuccessSnapshot{
		{
			BatchID: batchID, IntentID: tvIntent.ID, GroupKey: groupOne,
			Version: 1, Username: owner, NeedNotify: true, Background: true, Media: tvMedia,
			Files: []organization.FileFact{
				{
					Ordinal: 0, Role: "video", SizeBytes: orgPlan.Operations[0].ExpectedSize,
					Season: 1, Episodes: []int{1}, ResourceTerm: "1080p",
				},
				{
					Ordinal: 1, Role: "video", SizeBytes: orgPlan.Operations[1].ExpectedSize,
					Season: 1, Episodes: []int{2}, ResourceTerm: "1080p",
				},
			},
		},
		{
			BatchID: batchID, IntentID: tvIntent.ID, GroupKey: groupTwo,
			Version: 1, Username: owner, NeedNotify: true, Background: true, Media: tvMedia,
			Files: []organization.FileFact{{
				Ordinal: 2, Role: "video", SizeBytes: orgPlan.Operations[2].ExpectedSize,
				Season: 2, Episodes: []int{1}, ResourceTerm: "1080p",
			}},
		},
	}
	batch, err := store.CreateOrganizationBatch(ctx, owner, tvIntent.ID, filepath.Join(root, "downloads"), orgPlan, snapshots)
	if err != nil {
		t.Fatalf("CreateOrganizationBatch: %v", err)
	}
	claimed, claimedOK, err := store.ClaimOrganizationBatch(ctx, batch.ID, time.Now().UTC(), time.Minute)
	if err != nil || !claimedOK || claimed.LeaseToken == uuid.Nil {
		t.Fatalf("ClaimOrganizationBatch: ok=%v token=%v err=%v", claimedOK, claimed.LeaseToken, err)
	}
	leaseToken := claimed.LeaseToken
	claimedFiles, err := store.ClaimOrganizationFiles(ctx, batch.ID, leaseToken, 4)
	if err != nil {
		t.Fatalf("ClaimOrganizationFiles: %v", err)
	}
	for _, f := range claimedFiles {
		if err := store.CompleteOrganizationFile(ctx, batch.ID, leaseToken, f.ID); err != nil {
			t.Fatalf("CompleteOrganizationFile(%d): %v", f.ID, err)
		}
	}

	// 2. New movie intent sharing the SAME TMDB numeric ID "77777" (different media_type="电影").
	// Must NOT match the TV show's target paths.
	movieIntent := mustDatabaseDownloadIntent(t, owner, "movie-77777-resub")
	if _, err := store.CreateDownloadIntent(ctx, owner, movieIntent); err != nil {
		t.Fatalf("CreateDownloadIntent(movie): %v", err)
	}
	if _, err := store.CreateDownloadIntentPlan(ctx, owner, downloadIntentPlanIntegrationFixture(movieIntent.ID, siteID, "movie-77777-resub")); err != nil {
		t.Fatalf("CreateDownloadIntentPlan(movie): %v", err)
	}
	movieMedia := tvMedia
	movieMedia.TitleYear = "Collision Movie (2024)"
	movieMedia.MediaType = "电影"
	movieMedia.Category = "华语电影"
	createDownloadSuccessInputIntegration(t, store, owner, organization.SuccessInput{
		IntentID:     movieIntent.ID,
		Version:      1,
		Username:     owner,
		Background:   true,
		Media:        movieMedia,
		ResourceTerm: "1080p",
	})

	// 3. New TV intent targeting ONLY S01E01 of TMDB "77777".
	// Must ONLY return S01E01's target path (NOT S01E02 in same season and NOT Season 2),
	// so deleting only S01E01 allows re-downloading S01E01 even when S01E02 & S02 remain on disk.
	tvS1Intent := mustDatabaseDownloadIntent(t, owner, "tv-77777-s1-resub")
	if _, err := store.CreateDownloadIntent(ctx, owner, tvS1Intent); err != nil {
		t.Fatalf("CreateDownloadIntent(tvS1): %v", err)
	}
	if _, err := store.CreateDownloadIntentPlan(ctx, owner, downloadIntentPlanIntegrationFixture(tvS1Intent.ID, siteID, "tv-77777-s1-resub")); err != nil {
		t.Fatalf("CreateDownloadIntentPlan(tvS1): %v", err)
	}
	createDownloadSuccessInputIntegration(t, store, owner, organization.SuccessInput{
		IntentID:     tvS1Intent.ID,
		Version:      1,
		Username:     owner,
		Background:   true,
		Media:        tvMedia,
		ResourceTerm: "1080p",
		Episodes:     []organization.Episode{{Season: 1, Episode: 1}},
	})

	// 4. New TV intent targeting Season 3 of TMDB "77777" (not yet organized).
	// Must return empty paths so Season 3 is never blocked by Season 1/2.
	tvS3Intent := mustDatabaseDownloadIntent(t, owner, "tv-77777-s3-resub")
	if _, err := store.CreateDownloadIntent(ctx, owner, tvS3Intent); err != nil {
		t.Fatalf("CreateDownloadIntent(tvS3): %v", err)
	}
	if _, err := store.CreateDownloadIntentPlan(ctx, owner, downloadIntentPlanIntegrationFixture(tvS3Intent.ID, siteID, "tv-77777-s3-resub")); err != nil {
		t.Fatalf("CreateDownloadIntentPlan(tvS3): %v", err)
	}
	createDownloadSuccessInputIntegration(t, store, owner, organization.SuccessInput{
		IntentID:     tvS3Intent.ID,
		Version:      1,
		Username:     owner,
		Background:   true,
		Media:        tvMedia,
		ResourceTerm: "1080p",
		Episodes:     []organization.Episode{{Season: 3, Episode: 1}},
	})

	tx, err := store.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin query tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	movieTargets, err := store.ListCompletedIntentTargetPathsTx(ctx, tx, movieIntent.ID)
	if err != nil {
		t.Fatalf("ListCompletedIntentTargetPathsTx(movie): %v", err)
	}
	if len(movieTargets) != 0 {
		t.Fatalf("same-TMDB-ID movie matched TV paths: got %v, want empty", movieTargets)
	}

	tvS1Targets, err := store.ListCompletedIntentTargetPathsTx(ctx, tx, tvS1Intent.ID)
	if err != nil {
		t.Fatalf("ListCompletedIntentTargetPathsTx(tv S1): %v", err)
	}
	wantS1 := []string{s1e1Target}
	if !slices.Equal(tvS1Targets, wantS1) {
		t.Fatalf("tv S01E01 targets = %v, want %v (must not include S01E02 or Season 2)", tvS1Targets, wantS1)
	}

	tvS3Targets, err := store.ListCompletedIntentTargetPathsTx(ctx, tx, tvS3Intent.ID)
	if err != nil {
		t.Fatalf("ListCompletedIntentTargetPathsTx(tv S3): %v", err)
	}
	if len(tvS3Targets) != 0 {
		t.Fatalf("tv S3 targets = %v, want empty", tvS3Targets)
	}
}
