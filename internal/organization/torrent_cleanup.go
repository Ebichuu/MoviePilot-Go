package organization

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

// TorrentMoveCleanupClient is the minimal downloader surface required to verify
// whether a completed torrent in move mode can safely be deleted without
// removing any remaining non-excluded media/subtitle/audio files.
type TorrentMoveCleanupClient interface {
	InspectControlTask(ctx context.Context, hash string) (downloader.Task, bool, error)
	ListTorrentFiles(ctx context.Context, hash string) ([]downloader.TorrentFile, error)
}

// CanDeleteMovedTorrent mirrors MoviePilot V2 TransferChain._can_delete_torrent
// (app/chain/transfer.py:4063-4110). It returns true ONLY when:
//  1. The torrent exists in the downloader (and matches requiredTag if non-empty);
//  2. The torrent is 100% completed;
//  3. The torrent reports a non-empty file list; and
//  4. NO non-excluded media/subtitle/audio file of the torrent still exists on disk.
func CanDeleteMovedTorrent(
	ctx context.Context,
	client TorrentMoveCleanupClient,
	hash string,
	requiredTag string,
	excludeWords []string,
) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil || strings.TrimSpace(hash) == "" {
		return false
	}
	task, found, err := client.InspectControlTask(ctx, hash)
	if err != nil || !found {
		return false
	}
	if tag := strings.TrimSpace(requiredTag); tag != "" && !downloader.HasTag(task.Tags, tag) {
		return false
	}
	if task.State != downloader.TaskStateCompleted && task.ProgressPercent < 100 {
		return false
	}
	files, err := client.ListTorrentFiles(ctx, hash)
	if err != nil || len(files) == 0 {
		return false
	}
	contentPath := resolveTaskContentPath(task)
	if contentPath == "" {
		return false
	}
	saveBase := filepath.Dir(contentPath)
	for _, f := range files {
		relName := strings.TrimSpace(f.Name)
		if relName == "" {
			continue
		}
		candidate := filepath.Join(saveBase, filepath.FromSlash(relName))
		if !IsAllowedTransferFile(candidate) {
			continue
		}
		if len(excludeWords) > 0 && media.MatchTransferExclude(filepath.ToSlash(candidate), excludeWords) {
			continue
		}
		if _, statErr := os.Stat(candidate); statErr == nil {
			// A non-excluded sibling media file still exists on disk: preserve the torrent!
			return false
		}
	}
	return true
}

// IsAllowedTransferFile reports whether p has a recognized media, subtitle, or audio extension.
func IsAllowedTransferFile(p string) bool {
	if IsVideoFilename(p) {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(p, `\`, "/")))
	return IsSubExt(ext) || IsAudioExt(ext)
}

func resolveTaskContentPath(t downloader.Task) string {
	if p := strings.TrimSpace(t.ContentPath); p != "" {
		return filepath.Clean(filepath.FromSlash(p))
	}
	sp := strings.TrimSpace(t.SavePath)
	nm := strings.TrimSpace(t.Title)
	if sp == "" || nm == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(filepath.FromSlash(sp), filepath.FromSlash(nm)))
}
