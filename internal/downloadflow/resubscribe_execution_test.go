package downloadflow

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
)

type resubTestStore struct {
	*handlerTestStore
	subID int64
}

func (s *resubTestStore) GetDownloadIntentSubscriptionID(
	_ context.Context,
	_ string,
	_ uuid.UUID,
) (int64, bool, error) {
	if s.subID <= 0 {
		return 0, false, nil
	}
	return s.subID, true, nil
}

func TestHandlerExecuteIntentWithMetainfoAcceptsResubscribeCandidate(t *testing.T) {
	t.Parallel()

	fixture := newHandlerFixture(t, downloader.IntentPlanned, "resource-resub-movie")
	const subID int64 = 15

	ref := SourceReference{
		SiteID:          fixture.store.plan.SiteID,
		ResolverKind:    fixture.store.plan.ResolverKind,
		ResolverVersion: fixture.store.plan.ResolverVersion,
		ResourceID:      fixture.store.plan.ResourceID,
		DownloaderID:    fixture.store.plan.DownloaderID,
	}
	resubCandidate, err := ref.ResubscribeCandidate(fixture.store.plan.SavePath, fixture.store.plan.Paused, subID)
	if err != nil {
		t.Fatalf("ResubscribeCandidate: %v", err)
	}
	resubIntent, err := downloader.NewIntent(fixture.args.Username, resubCandidate)
	if err != nil {
		t.Fatalf("NewIntent: %v", err)
	}
	fixture.store.intent = resubIntent
	fixture.store.plan.IntentID = resubIntent.ID
	fixture.args.IntentID = resubIntent.ID

	resubStore := &resubTestStore{handlerTestStore: fixture.store, subID: subID}
	handler, err := NewHandler(resubStore, fixture.handler.resolvers, fixture.handler.submitters)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	got, err := handler.ExecuteIntentWithMetainfo(
		t.Context(),
		fixture.args.Username,
		resubIntent.ID,
		validHandlerMetainfo(t),
	)
	if err != nil || got.Outcome != IntentExecutionAccepted {
		t.Fatalf("ExecuteIntentWithMetainfo(resub) = %#v, %v; want IntentExecutionAccepted", got, err)
	}
	if fixture.submitter.addCalls.Load() != 1 {
		t.Fatalf("addCalls = %d, want 1", fixture.submitter.addCalls.Load())
	}
}
