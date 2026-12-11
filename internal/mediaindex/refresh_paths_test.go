package mediaindex

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

type pathRefreshingServerFake struct {
	mediaIndexServerFake
	refreshedPaths [][]string
	pathRefreshErr error
}

func (f *pathRefreshingServerFake) RefreshPaths(_ context.Context, paths []string) error {
	f.refreshedPaths = append(f.refreshedPaths, append([]string(nil), paths...))
	return f.pathRefreshErr
}

func TestServiceRefreshPrefersPathRefresherWithRemotePaths(t *testing.T) {
	t.Parallel()
	requestID := uuid.New()
	now := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	store := newMediaIndexStoreFake(requestID, "plex-1", now)
	server := &pathRefreshingServerFake{}
	registry := &registryFake{ref: store.request.Server, server: server}
	service, err := NewService(store, store, store, registry, &localVerifierFake{valid: true})
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return now }

	if err := service.Handle(context.Background(), requestID); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if server.refreshes != 0 {
		t.Fatalf("RefreshAll() called %d times, want 0 when PathRefresher is implemented", server.refreshes)
	}
	want := [][]string{{"/emby/show/episode.mkv"}}
	if !reflect.DeepEqual(server.refreshedPaths, want) {
		t.Fatalf("RefreshPaths() = %#v, want %#v", server.refreshedPaths, want)
	}
	if !store.refreshRecorded {
		t.Fatal("expected RecordRefresh to be recorded")
	}
}
