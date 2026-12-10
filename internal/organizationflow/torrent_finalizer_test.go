package organizationflow

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

type taggingPlanningSubmitterFake struct {
	planningSubmitterFake
	addedTags []string
}

func (s *taggingPlanningSubmitterFake) AddTags(_ context.Context, _ string, tags []string) error {
	s.addedTags = append(s.addedTags, tags...)
	return nil
}

type stubHistoryLookup struct {
	transferred map[string]bool
}

func (l stubHistoryLookup) HasSuccessfulTransferSource(_ context.Context, sourcePath string) (bool, error) {
	return l.transferred[filepath.Clean(sourcePath)], nil
}

func TestPlanningServiceSkipsAlreadyTaggedTorrent(t *testing.T) {
	t.Parallel()
	fixture := newPlanningFixture(t)
	fixture.content.Task.Tags = "MOVIEPILOT, " + downloader.TransferredTorrentTag

	store := &planningStoreFake{
		intent:      fixture.intent,
		directories: fixture.directories,
		createBatch: database.OrganizationBatch{ID: uuid.New(), IntentID: fixture.intent.ID},
	}
	submitter := &taggingPlanningSubmitterFake{
		planningSubmitterFake: planningSubmitterFake{content: fixture.content, found: true},
	}
	enqueuer := &planningEnqueuerFake{}
	service := newPlanningServiceForTest(t, store, fixture.downloaderID, submitter, enqueuer)

	if err := service.HandleDownloadCompleted(t.Context(), fixture.target); err != nil {
		t.Fatalf("HandleDownloadCompleted() error = %v", err)
	}
	if len(enqueuer.args) != 0 {
		t.Fatalf("already-tagged torrent should not enqueue batch, got %+v", enqueuer.args)
	}
	if len(submitter.addedTags) != 0 {
		t.Fatalf("already-tagged torrent should not re-tag, got %v", submitter.addedTags)
	}
}

func TestPlanningServiceSkipsAlreadyTransferredHistoryAndBackfillsTag(t *testing.T) {
	t.Parallel()
	fixture := newPlanningFixture(t)
	source := filepath.Join(fixture.content.Task.SavePath, filepath.FromSlash(fixture.content.Files[0].RelativePath))

	store := &planningStoreFake{
		intent:      fixture.intent,
		directories: fixture.directories,
		createBatch: database.OrganizationBatch{ID: uuid.New(), IntentID: fixture.intent.ID},
	}
	submitter := &taggingPlanningSubmitterFake{
		planningSubmitterFake: planningSubmitterFake{content: fixture.content, found: true},
	}
	enqueuer := &planningEnqueuerFake{}
	service := newPlanningServiceForTest(t, store, fixture.downloaderID, submitter, enqueuer)
	service.SetTransferHistoryLookup(stubHistoryLookup{
		transferred: map[string]bool{filepath.Clean(source): true},
	})

	if err := service.HandleDownloadCompleted(t.Context(), fixture.target); err != nil {
		t.Fatalf("HandleDownloadCompleted() error = %v", err)
	}
	if len(enqueuer.args) != 0 {
		t.Fatalf("already-transferred torrent should not enqueue batch, got %+v", enqueuer.args)
	}
	wantTags := []string{downloader.TransferredTorrentTag}
	if !reflect.DeepEqual(submitter.addedTags, wantTags) {
		t.Fatalf("backfilled tags = %v, want %v", submitter.addedTags, wantTags)
	}
}

type stubFinalizerSubmitter struct {
	planningSubmitterFake
	task       downloader.Task
	files      []downloader.TorrentFile
	addedTags  []string
	deleted    bool
	deleteData bool
}

func (s *stubFinalizerSubmitter) InspectControlTask(context.Context, string) (downloader.Task, bool, error) {
	return s.task, true, nil
}
func (s *stubFinalizerSubmitter) ListTorrentFiles(context.Context, string) ([]downloader.TorrentFile, error) {
	return s.files, nil
}
func (s *stubFinalizerSubmitter) AddTags(_ context.Context, _ string, tags []string) error {
	s.addedTags = append(s.addedTags, tags...)
	return nil
}
func (s *stubFinalizerSubmitter) DeleteTorrent(_ context.Context, _ string, deleteFiles bool) error {
	s.deleted = true
	s.deleteData = deleteFiles
	return nil
}

type stubIntentLocator struct {
	downloaderID string
	hash         string
}

func (l stubIntentLocator) ResolveIntentTorrent(context.Context, uuid.UUID) (string, string, bool, error) {
	return l.downloaderID, l.hash, true, nil
}

type finalizerExecStoreStub struct {
	batch             database.OrganizationBatch
	claimed           bool
	pages             [][]database.OrganizationFile
	pageIdx           int
	completeRequestID uuid.UUID
}

func (s *finalizerExecStoreStub) ClaimOrganizationBatch(context.Context, uuid.UUID, time.Time, time.Duration) (database.OrganizationBatch, bool, error) {
	return s.batch, s.claimed, nil
}
func (s *finalizerExecStoreStub) RenewOrganizationBatchLease(context.Context, uuid.UUID, uuid.UUID, time.Time, time.Duration) error {
	return nil
}
func (s *finalizerExecStoreStub) ClaimOrganizationFiles(context.Context, uuid.UUID, uuid.UUID, int) ([]database.OrganizationFile, error) {
	if s.pageIdx >= len(s.pages) {
		return nil, nil
	}
	page := s.pages[s.pageIdx]
	s.pageIdx++
	return page, nil
}
func (s *finalizerExecStoreStub) CompleteOrganizationFile(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return nil
}
func (s *finalizerExecStoreStub) FailOrganizationFile(context.Context, uuid.UUID, uuid.UUID, int64, string) error {
	return nil
}
func (s *finalizerExecStoreStub) FailOrganizationBatch(context.Context, uuid.UUID, uuid.UUID, time.Time, string) error {
	return nil
}
func (s *finalizerExecStoreStub) CompleteOrganizationBatchForIndexing(context.Context, uuid.UUID, uuid.UUID, mediaindex.CompletionPlan) (uuid.UUID, bool, error) {
	return s.completeRequestID, true, nil
}
func (s *finalizerExecStoreStub) RecoverExpiredOrganizationLeases(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}
func (s *finalizerExecStoreStub) ListDueOrganizationBatchIDs(context.Context, time.Time, int) ([]uuid.UUID, error) {
	return nil, nil
}

type finalizerNoopEnqueuer struct{}

func (finalizerNoopEnqueuer) EnqueueOrganization(context.Context, OrganizationArgs) error { return nil }
func (finalizerNoopEnqueuer) EnqueueMediaIndex(context.Context, MediaIndexArgs) error     { return nil }
func (finalizerNoopEnqueuer) MediaIndexCompletionPlan(context.Context, organizer.Plan) (mediaindex.CompletionPlan, error) {
	return mediaindex.CompletionPlan{}, nil
}

func TestHandlerFinalizeBatchTorrentTagsAndCleansUpMoveMode(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	libRoot := filepath.Join(tmp, "library")
	srcFile := filepath.Join(dlRoot, "MoveMovie.2024.1080p.mkv")
	dstFile := filepath.Join(libRoot, "MoveMovie (2024)", "MoveMovie (2024) - 1080p.mkv")
	writePlannerFile(t, srcFile, "move-bytes")

	size, sha, err := organizer.FingerprintFile(t.Context(), srcFile)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := organizer.BuildPlan(libRoot, []organizer.Operation{{
		Source:         srcFile,
		Target:         dstFile,
		Mode:           organizer.Move,
		ExpectedSize:   size,
		ExpectedSHA256: sha,
	}})
	if err != nil {
		t.Fatal(err)
	}

	batchID := uuid.New()
	intentID := uuid.New()
	leaseToken := uuid.New()
	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const dlID = "dl-tr-1"

	store := &finalizerExecStoreStub{
		batch: database.OrganizationBatch{
			ID:         batchID,
			IntentID:   intentID,
			State:      OrganizationBatchOrganizing,
			SourceRoot: dlRoot,
			Plan:       plan,
			LeaseToken: leaseToken,
		},
		claimed: true,
		pages: [][]database.OrganizationFile{{
			{
				ID:             1,
				BatchID:        batchID,
				Ordinal:        0,
				SourcePath:     srcFile,
				TargetPath:     dstFile,
				Mode:           organizer.Move,
				ExpectedSize:   size,
				ExpectedSHA256: sha,
				State:          OrganizationFileOrganizing,
			},
		}},
		completeRequestID: uuid.New(),
	}
	submitter := &stubFinalizerSubmitter{
		task: downloader.Task{
			Hash:            hash,
			Title:           "MoveMovie.2024.1080p.mkv",
			State:           downloader.TaskStateCompleted,
			ProgressPercent: 100,
			Tags:            "MOVIEPILOT",
			SavePath:        dlRoot,
			ContentPath:     srcFile,
		},
		files: []downloader.TorrentFile{
			{Index: 0, Name: "MoveMovie.2024.1080p.mkv", Size: size, Priority: 1, Progress: 1},
		},
	}

	noop := finalizerNoopEnqueuer{}
	handler, err := NewHandler(store, noop, noop, noop)
	if err != nil {
		t.Fatal(err)
	}
	handler.now = func() time.Time { return time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) }
	handler.SetTorrentFinalizer(
		stubIntentLocator{downloaderID: dlID, hash: hash},
		planningSubmitterProvider{downloaderID: dlID, submitter: submitter},
		nil,
		func() string { return "MOVIEPILOT" },
	)

	if err := handler.HandleOrganization(t.Context(), OrganizationArgs{BatchID: batchID}); err != nil {
		t.Fatalf("HandleOrganization() error = %v", err)
	}
	if !reflect.DeepEqual(submitter.addedTags, []string{downloader.TransferredTorrentTag}) {
		t.Fatalf("addedTags = %v, want [%s]", submitter.addedTags, downloader.TransferredTorrentTag)
	}
	if !submitter.deleted || !submitter.deleteData {
		t.Fatalf("move-mode cleanup should delete torrent with deleteFiles=true, got deleted=%v deleteData=%v",
			submitter.deleted, submitter.deleteData)
	}
}
