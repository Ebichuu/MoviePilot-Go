package downloader

import (
	"context"
	"errors"
	"math"
	"strings"
)

var (
	_ TaskInspector        = (*Transmission)(nil)
	_ TaskContentInspector = (*Transmission)(nil)
)

// InspectTask returns one bounded, secret-free Transmission task observation.
// An exact deterministic label is preferred; the known hash is used as a
// fallback when a user removed the label from Transmission.
func (t *Transmission) InspectTask(ctx context.Context, label, torrentHash string) (Task, bool, error) {
	if ctx == nil || t == nil || t.client == nil || t.queryPermit == nil {
		return Task{}, false, errors.New("Transmission 任务对账失败")
	}
	if err := ctx.Err(); err != nil {
		return Task{}, false, err
	}
	label = strings.TrimSpace(label)
	if label != "" && !moviePilotTaskTagPattern.MatchString(label) {
		return Task{}, false, errors.New("Transmission 标签无效")
	}
	normalizedHash := ""
	if strings.TrimSpace(torrentHash) != "" {
		var err error
		normalizedHash, err = normalizeTorrentHash(torrentHash)
		if err != nil {
			return Task{}, false, err
		}
	}
	if label == "" && normalizedHash == "" {
		return Task{}, false, errors.New("Transmission 任务标识无效")
	}

	if label != "" {
		torrents, err := t.torrentGet(ctx, nil)
		if err != nil {
			return Task{}, false, t.inspectTaskError(ctx, err)
		}
		for _, torrent := range torrents {
			if !transmissionTorrentHasLabel(torrent, label) ||
				transmissionTorrentHasConflictingMoviePilotLabel(torrent, label) ||
				(normalizedHash != "" && !transmissionTorrentMatchesHash(torrent, normalizedHash)) {
				continue
			}
			if task, ok := inspectedTransmissionTorrent(torrent, label, normalizedHash); ok {
				return task, true, nil
			}
		}
	}

	if normalizedHash == "" {
		return Task{}, false, nil
	}
	torrents, err := t.torrentGet(ctx, []string{normalizedHash})
	if err != nil {
		return Task{}, false, t.inspectTaskError(ctx, err)
	}
	for _, torrent := range torrents {
		if !transmissionTorrentMatchesHash(torrent, normalizedHash) ||
			(label != "" && transmissionTorrentHasConflictingMoviePilotLabel(torrent, label)) {
			continue
		}
		if task, ok := inspectedTransmissionTorrent(torrent, label, normalizedHash); ok {
			return task, true, nil
		}
	}
	return Task{}, false, nil
}

// InspectTaskContent returns a completed Transmission task together with its
// selected, completed files relative to the task's download directory.
func (t *Transmission) InspectTaskContent(
	ctx context.Context,
	label string,
	torrentHash string,
) (TaskContent, bool, error) {
	task, found, err := t.InspectTask(ctx, label, torrentHash)
	if err != nil || !found {
		return TaskContent{}, found, err
	}
	if task.State != TaskStateCompleted {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
	}

	normalizedHash, err := normalizeTorrentHash(task.Hash)
	if err != nil {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, err)
	}
	task.Hash = normalizedHash
	files, err := t.ListTorrentFiles(ctx, normalizedHash)
	if err != nil {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, err)
	}
	if len(files) == 0 || len(files) > maxTaskContentFiles {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
	}

	content := TaskContent{
		Task:  task,
		Files: make([]TaskContentFile, 0, len(files)),
	}
	seenPaths := make(map[string]struct{}, len(files))
	var totalSize int64
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return TaskContent{}, false, err
		}
		if file.Priority <= 0 {
			continue
		}
		if file.Progress != 1 {
			return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
		}
		relativePath, ok := safeTaskContentRelativePath(file.Name)
		if !ok || file.Size < 0 || totalSize > math.MaxInt64-file.Size {
			return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
		}
		if _, duplicate := seenPaths[relativePath]; duplicate {
			return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
		}
		seenPaths[relativePath] = struct{}{}
		totalSize += file.Size
		content.Files = append(content.Files, TaskContentFile{
			RelativePath: relativePath,
			SizeBytes:    file.Size,
		})
	}
	if len(content.Files) == 0 {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, nil)
	}

	verifiedTask, stillFound, err := t.InspectTask(ctx, label, normalizedHash)
	if err != nil || !stillFound {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, err)
	}
	verifiedHash, err := normalizeTorrentHash(verifiedTask.Hash)
	if err != nil || verifiedHash != task.Hash ||
		verifiedTask.SavePath != task.SavePath ||
		verifiedTask.ContentPath != task.ContentPath ||
		verifiedTask.State != TaskStateCompleted {
		return TaskContent{}, false, t.inspectTaskContentError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return TaskContent{}, false, err
	}
	return content, true, nil
}

func (t *Transmission) inspectTaskError(ctx context.Context, _ error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return errors.New("Transmission 任务对账失败")
}

func (t *Transmission) inspectTaskContentError(ctx context.Context, _ error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return errors.New("Transmission 任务内容查询失败")
}

func transmissionTorrentHasLabel(torrent transmissionTorrent, label string) bool {
	for _, tag := range torrent.Labels {
		if strings.TrimSpace(tag) == label {
			return true
		}
	}
	return false
}

func transmissionTorrentHasConflictingMoviePilotLabel(torrent transmissionTorrent, expected string) bool {
	for _, tag := range torrent.Labels {
		candidate := strings.TrimSpace(tag)
		if moviePilotTaskTagPattern.MatchString(candidate) && candidate != expected {
			return true
		}
	}
	return false
}

func transmissionTorrentMatchesHash(torrent transmissionTorrent, normalized string) bool {
	candidate, err := normalizeTorrentHash(torrent.HashString)
	return err == nil && candidate == normalized
}

func inspectedTransmissionTorrent(torrent transmissionTorrent, label, fallbackHash string) (Task, bool) {
	hash, err := normalizeTorrentHash(torrent.HashString)
	if err != nil {
		hash, err = normalizeTorrentHash(fallbackHash)
		if err != nil {
			return Task{}, false
		}
	}
	tags := strings.Join(torrent.Labels, ",")
	if label == "" {
		label, _ = moviePilotTaskLabel(tags)
	}
	return Task{
		Hash:            hash,
		Title:           torrent.Name,
		SizeBytes:       nonNegativeInt64(torrent.TotalSize),
		ProgressPercent: progressPercent(torrent.PercentDone),
		State:           normalizeTransmissionTaskState(torrent.Status, torrent.PercentDone),
		Label:           label,
		Tags:            tags,
		SavePath:        torrent.DownloadDir,
		ContentPath:     qBContentPath("", torrent.DownloadDir, torrent.Name),
	}, true
}
