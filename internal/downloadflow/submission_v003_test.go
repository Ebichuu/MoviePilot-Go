package downloadflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
)

func TestSubmissionServiceReturnsAlreadyCompletedForCompletedIntent(t *testing.T) {
	t.Parallel()

	intent, err := downloader.NewIntent("alice", downloader.Candidate{
		Key:         "sintel-dup-candidate",
		DownloadURL: "http://localsite/files/sintel.torrent",
		SavePath:    "/downloads",
	})
	if err != nil {
		t.Fatal(err)
	}
	completedIntent := intent
	completedIntent.State = downloader.IntentCompleted

	plan := database.DownloadIntentPlan{
		IntentID:        intent.ID,
		SiteID:          1,
		DownloaderID:    "11111111-1111-4111-8111-111111111111",
		ResolverKind:    "declarative-json",
		ResolverVersion: 1,
		ResourceID:      "res-sintel",
		SavePath:        "/downloads",
	}
	successInput := submissionTestSuccessInput("alice", intent.ID)

	t.Run("completed intent short-circuits before success-input conflict", func(t *testing.T) {
		var calls []string
		tx := &submissionTestTx{calls: &calls}
		successInputCalls := 0
		store := &subscriptionSubmissionTestStore{
			submissionTestStore: &submissionTestStore{
				calls: &calls,
				createIntent: func(context.Context, pgx.Tx, string, downloader.Intent) (downloader.Intent, error) {
					return completedIntent, nil
				},
				createSuccessInput: func(context.Context, pgx.Tx, string, organization.SuccessInput) (organization.SuccessInput, error) {
					successInputCalls++
					return organization.SuccessInput{}, database.ErrDownloadIntentSuccessInputConflict
				},
			},
		}
		service, err := NewSubmissionService(&submissionTestTransactions{tx: tx, calls: &calls}, store, &submissionTestEnqueuer{calls: &calls})
		if err != nil {
			t.Fatal(err)
		}

		_, stageErr := service.StageSubscriptionTargetEpisodes(
			t.Context(), "alice", 10, time.Now().UTC(), intent, plan, successInput, nil,
		)
		if !errors.Is(stageErr, ErrDownloadIntentAlreadyCompleted) {
			t.Fatalf("StageSubscriptionTargetEpisodes() error = %v, want ErrDownloadIntentAlreadyCompleted", stageErr)
		}
		if successInputCalls != 0 {
			t.Fatalf("CreateDownloadIntentSuccessInputTx calls = %d, want 0", successInputCalls)
		}
		if tx.rollbackCalls != 1 {
			t.Fatalf("tx.rollbackCalls = %d, want 1", tx.rollbackCalls)
		}
	})

	t.Run("in-flight success-input conflict returns ErrDownloadPlanConflict", func(t *testing.T) {
		var calls []string
		tx := &submissionTestTx{calls: &calls}
		inFlight := intent
		inFlight.State = downloader.IntentDownloading
		store := &subscriptionSubmissionTestStore{
			submissionTestStore: &submissionTestStore{
				calls: &calls,
				createIntent: func(context.Context, pgx.Tx, string, downloader.Intent) (downloader.Intent, error) {
					return inFlight, nil
				},
				createPlan: func(_ context.Context, _ pgx.Tx, _ string, p database.DownloadIntentPlan) (database.DownloadIntentPlan, error) {
					return p, nil
				},
				createSuccessInput: func(context.Context, pgx.Tx, string, organization.SuccessInput) (organization.SuccessInput, error) {
					return organization.SuccessInput{IntentID: uuid.New()}, nil
				},
			},
		}
		service, err := NewSubmissionService(&submissionTestTransactions{tx: tx, calls: &calls}, store, &submissionTestEnqueuer{calls: &calls})
		if err != nil {
			t.Fatal(err)
		}

		_, stageErr := service.StageSubscriptionTargetEpisodes(
			t.Context(), "alice", 10, time.Now().UTC(), intent, plan, successInput, nil,
		)
		if !errors.Is(stageErr, ErrDownloadPlanConflict) {
			t.Fatalf("StageSubscriptionTargetEpisodes() error = %v, want ErrDownloadPlanConflict", stageErr)
		}
		if tx.rollbackCalls != 1 {
			t.Fatalf("tx.rollbackCalls = %d, want 1", tx.rollbackCalls)
		}
	})
}

type submissionArtifactCheckStore struct {
	*subscriptionSubmissionTestStore
	targets []string
}

func (s *submissionArtifactCheckStore) ListCompletedIntentTargetPathsTx(
	_ context.Context,
	_ pgx.Tx,
	_ uuid.UUID,
) ([]string, error) {
	return s.targets, nil
}

func TestSubmissionServiceDistinguishesDeletedArtifactsFromExistingMedia(t *testing.T) {
	t.Parallel()

	intent, err := downloader.NewIntent("alice", downloader.Candidate{
		Key:         "sintel-resub-candidate",
		DownloadURL: "http://localsite/files/sintel.torrent",
		SavePath:    "/downloads",
	})
	if err != nil {
		t.Fatal(err)
	}
	completedIntent := intent
	completedIntent.State = downloader.IntentCompleted

	plan := database.DownloadIntentPlan{
		IntentID:        intent.ID,
		SiteID:          1,
		DownloaderID:    "11111111-1111-4111-8111-111111111111",
		ResolverKind:    "declarative-json",
		ResolverVersion: 1,
		ResourceID:      "res-sintel",
		SavePath:        "/downloads",
	}
	successInput := submissionTestSuccessInput("alice", intent.ID)

	tmpDir := t.TempDir()
	existingFile := filepath.Join(tmpDir, "Sintel.mkv")
	if err := os.WriteFile(existingFile, []byte("mkv"), 0o600); err != nil {
		t.Fatal(err)
	}
	deletedFile := filepath.Join(tmpDir, "DeletedSintel.mkv")

	t.Run("deleted local artifact returns ErrDownloadIntentArtifactsMissing so resubscription can redownload", func(t *testing.T) {
		var calls []string
		tx := &submissionTestTx{calls: &calls}
		store := &submissionArtifactCheckStore{
			subscriptionSubmissionTestStore: &subscriptionSubmissionTestStore{
				submissionTestStore: &submissionTestStore{
					calls: &calls,
					createIntent: func(context.Context, pgx.Tx, string, downloader.Intent) (downloader.Intent, error) {
						return completedIntent, nil
					},
				},
			},
			targets: []string{deletedFile},
		}
		service, err := NewSubmissionService(&submissionTestTransactions{tx: tx, calls: &calls}, store, &submissionTestEnqueuer{calls: &calls})
		if err != nil {
			t.Fatal(err)
		}
		_, stageErr := service.StageSubscriptionTargetEpisodes(
			t.Context(), "alice", 20, time.Now().UTC(), intent, plan, successInput, nil,
		)
		if !errors.Is(stageErr, ErrDownloadIntentArtifactsMissing) {
			t.Fatalf("stageErr = %v, want ErrDownloadIntentArtifactsMissing", stageErr)
		}
	})

	t.Run("deleted video with remaining subtitle and nfo still returns ErrDownloadIntentArtifactsMissing", func(t *testing.T) {
		var calls []string
		tx := &submissionTestTx{calls: &calls}
		subFile := filepath.Join(tmpDir, "DeletedSintel.srt")
		nfoFile := filepath.Join(tmpDir, "DeletedSintel.nfo")
		if err := os.WriteFile(subFile, []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nfoFile, []byte("<movie/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		store := &submissionArtifactCheckStore{
			subscriptionSubmissionTestStore: &subscriptionSubmissionTestStore{
				submissionTestStore: &submissionTestStore{
					calls: &calls,
					createIntent: func(context.Context, pgx.Tx, string, downloader.Intent) (downloader.Intent, error) {
						return completedIntent, nil
					},
				},
			},
			targets: []string{deletedFile, subFile, nfoFile},
		}
		service, err := NewSubmissionService(&submissionTestTransactions{tx: tx, calls: &calls}, store, &submissionTestEnqueuer{calls: &calls})
		if err != nil {
			t.Fatal(err)
		}
		_, stageErr := service.StageSubscriptionTargetEpisodes(
			t.Context(), "alice", 22, time.Now().UTC(), intent, plan, successInput, nil,
		)
		if !errors.Is(stageErr, ErrDownloadIntentArtifactsMissing) {
			t.Fatalf("stageErr = %v, want ErrDownloadIntentArtifactsMissing", stageErr)
		}
	})

	t.Run("existing local artifact still returns ErrDownloadIntentAlreadyCompleted", func(t *testing.T) {
		var calls []string
		tx := &submissionTestTx{calls: &calls}
		store := &submissionArtifactCheckStore{
			subscriptionSubmissionTestStore: &subscriptionSubmissionTestStore{
				submissionTestStore: &submissionTestStore{
					calls: &calls,
					createIntent: func(context.Context, pgx.Tx, string, downloader.Intent) (downloader.Intent, error) {
						return completedIntent, nil
					},
				},
			},
			targets: []string{existingFile},
		}
		service, err := NewSubmissionService(&submissionTestTransactions{tx: tx, calls: &calls}, store, &submissionTestEnqueuer{calls: &calls})
		if err != nil {
			t.Fatal(err)
		}
		_, stageErr := service.StageSubscriptionTargetEpisodes(
			t.Context(), "alice", 21, time.Now().UTC(), intent, plan, successInput, nil,
		)
		if !errors.Is(stageErr, ErrDownloadIntentAlreadyCompleted) {
			t.Fatalf("stageErr = %v, want ErrDownloadIntentAlreadyCompleted", stageErr)
		}
	})
}
