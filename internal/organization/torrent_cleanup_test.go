package organization

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
)

type stubMoveCleanupClient struct {
	task  downloader.Task
	found bool
	files []downloader.TorrentFile
}

func (c stubMoveCleanupClient) InspectControlTask(context.Context, string) (downloader.Task, bool, error) {
	return c.task, c.found, nil
}

func (c stubMoveCleanupClient) ListTorrentFiles(context.Context, string) ([]downloader.TorrentFile, error) {
	return c.files, nil
}

func TestCanDeleteMovedTorrent(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	sibDir := filepath.Join(tmp, "Show")
	if err := os.MkdirAll(sibDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep2 := filepath.Join(sibDir, "Show.S01E02.mkv")
	if err := os.WriteFile(ep2, []byte("still-here"), 0o644); err != nil {
		t.Fatal(err)
	}

	clientWithSibling := stubMoveCleanupClient{
		found: true,
		task: downloader.Task{
			Hash:            "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Title:           "Show",
			State:           downloader.TaskStateCompleted,
			ProgressPercent: 100,
			Tags:            "MOVIEPILOT",
			SavePath:        tmp,
			ContentPath:     sibDir,
		},
		files: []downloader.TorrentFile{
			{Index: 0, Name: "Show/Show.S01E01.mkv", Size: 10, Priority: 1},
			{Index: 1, Name: "Show/Show.S01E02.mkv", Size: 10, Priority: 1},
		},
	}
	if CanDeleteMovedTorrent(context.Background(), clientWithSibling, clientWithSibling.task.Hash, "MOVIEPILOT", nil) {
		t.Fatal("expected false when non-excluded sibling media file still exists on disk")
	}

	// Exclude the remaining sibling file -> now safe to delete.
	if !CanDeleteMovedTorrent(context.Background(), clientWithSibling, clientWithSibling.task.Hash, "MOVIEPILOT", []string{"S01E02"}) {
		t.Fatal("expected true when only excluded sibling file remains")
	}

	// Remove sibling file -> safe to delete even without exclude words.
	if err := os.Remove(ep2); err != nil {
		t.Fatal(err)
	}
	if !CanDeleteMovedTorrent(context.Background(), clientWithSibling, clientWithSibling.task.Hash, "MOVIEPILOT", nil) {
		t.Fatal("expected true when all media files are gone from disk")
	}
}
