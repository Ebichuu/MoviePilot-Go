package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const (
	// DefaultTorrentTag matches MoviePilot V2 settings.TORRENT_TAG.
	DefaultTorrentTag = "MOVIEPILOT"
	// TransferredTorrentTag matches MoviePilot V2 transferred marker tag ("已整理").
	TransferredTorrentTag = "已整理"
)

// TorrentFile describes one file inside a torrent task reported by a downloader.
type TorrentFile struct {
	Index    int
	Name     string
	Size     int64
	Priority int
	Progress float64
}

// TorrentFileLister lists files inside a torrent identified by Info Hash.
type TorrentFileLister interface {
	ListTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error)
}

// TorrentTagger adds tags/labels to a torrent identified by Info Hash.
type TorrentTagger interface {
	AddTags(ctx context.Context, hash string, tags []string) error
}

// TorrentDeleter removes a torrent task with an explicit deleteFiles flag:
// deleteFiles=false removes only the torrent entry (preserving local files on disk);
// deleteFiles=true removes both the torrent entry and its downloaded files.
type TorrentDeleter interface {
	DeleteTorrent(ctx context.Context, hash string, deleteFiles bool) error
}

// TransferClient is the unified downloader contract required by completed-download
// transfer and delete-linkage workflows across both qBittorrent and Transmission.
type TransferClient interface {
	CompletedTaskLister
	TaskController
	TorrentFileLister
	TorrentTagger
	TorrentDeleter
}

var (
	_ TorrentDeleter    = (*QBittorrent)(nil)
	_ TorrentTagger     = (*QBittorrent)(nil)
	_ TorrentFileLister = (*QBittorrent)(nil)
	_ TransferClient    = (*QBittorrent)(nil)

	_ TorrentDeleter    = (*Transmission)(nil)
	_ TorrentTagger     = (*Transmission)(nil)
	_ TorrentFileLister = (*Transmission)(nil)
	_ TransferClient    = (*Transmission)(nil)
)

// HasTag reports whether target appears as a comma-separated tag in tagsCSV.
func HasTag(tagsCSV, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, part := range strings.Split(tagsCSV, ",") {
		if strings.TrimSpace(part) == target {
			return true
		}
	}
	return false
}

func cleanTorrentTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	cleaned := make([]string, 0, len(tags))
	for _, raw := range tags {
		for _, part := range strings.Split(raw, ",") {
			tag := strings.TrimSpace(part)
			if tag == "" {
				continue
			}
			if _, dup := seen[tag]; dup {
				continue
			}
			seen[tag] = struct{}{}
			cleaned = append(cleaned, tag)
		}
	}
	return cleaned
}

func mergeTorrentTags(existing, additions []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(additions))
	merged := make([]string, 0, len(existing)+len(additions))
	for _, list := range [][]string{existing, additions} {
		for _, raw := range list {
			tag := strings.TrimSpace(raw)
			if tag == "" {
				continue
			}
			if _, dup := seen[tag]; dup {
				continue
			}
			seen[tag] = struct{}{}
			merged = append(merged, tag)
		}
	}
	return merged
}

// DeleteTorrent removes a torrent from qBittorrent via POST /api/v2/torrents/delete
// with explicit deleteFiles=true|false semantics.
func (q *QBittorrent) DeleteTorrent(ctx context.Context, torrentHash string, deleteFiles bool) error {
	if ctx == nil || q == nil || q.client == nil || q.queryPermit == nil {
		return errors.New("qBittorrent 删除下载任务失败")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return errInvalidControlTask
	}
	err = q.withQueryPermit(ctx, func() error {
		return q.client.DeleteTorrentsCtx(ctx, []string{strings.ToLower(hash)}, deleteFiles)
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("qBittorrent 删除下载任务失败")
	}
	return nil
}

// AddTags appends one or more tags to a qBittorrent torrent via POST /api/v2/torrents/addTags.
func (q *QBittorrent) AddTags(ctx context.Context, torrentHash string, tags []string) error {
	if ctx == nil || q == nil || q.client == nil || q.queryPermit == nil {
		return errors.New("qBittorrent 添加种子标签失败")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return errInvalidControlTask
	}
	cleaned := cleanTorrentTags(tags)
	if len(cleaned) == 0 {
		return nil
	}
	err = q.withQueryPermit(ctx, func() error {
		return q.client.AddTagsCtx(ctx, []string{strings.ToLower(hash)}, strings.Join(cleaned, ","))
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("qBittorrent 添加种子标签失败")
	}
	return nil
}

// ListTorrentFiles queries GET /api/v2/torrents/files for one torrent.
func (q *QBittorrent) ListTorrentFiles(ctx context.Context, torrentHash string) ([]TorrentFile, error) {
	if ctx == nil || q == nil || q.client == nil || q.queryPermit == nil {
		return nil, errors.New("qBittorrent 文件查询不可用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return nil, errInvalidControlTask
	}
	files, err := q.getFilesInformation(ctx, strings.ToLower(hash))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("qBittorrent 文件查询失败")
	}
	if files == nil {
		return []TorrentFile{}, nil
	}
	limit := min(len(*files), maxTaskContentFiles)
	out := make([]TorrentFile, 0, limit)
	for i := 0; i < limit; i++ {
		f := (*files)[i]
		prog := float64(f.Progress)
		if math.IsNaN(prog) || prog < 0 {
			prog = 0
		} else if prog > 1 {
			prog = 1
		}
		out = append(out, TorrentFile{
			Index:    f.Index,
			Name:     f.Name,
			Size:     nonNegativeInt64(f.Size),
			Priority: f.Priority,
			Progress: prog,
		})
	}
	return out, nil
}

// DeleteTorrent removes a torrent from Transmission via torrent-remove with
// explicit "delete-local-data": deleteFiles semantics.
func (t *Transmission) DeleteTorrent(ctx context.Context, torrentHash string, deleteFiles bool) error {
	if ctx == nil || t == nil || t.client == nil || t.queryPermit == nil {
		return errors.New("Transmission 删除下载任务失败")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return errInvalidControlTask
	}
	if _, err := t.call(ctx, "torrent-remove", map[string]any{
		"ids":               []string{strings.ToLower(hash)},
		"delete-local-data": deleteFiles,
	}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("Transmission 删除下载任务失败")
	}
	return nil
}

// AddTags merges tags into a Transmission torrent's labels via torrent-get + torrent-set,
// preserving existing labels (such as MOVIEPILOT) while deduplicating additions.
func (t *Transmission) AddTags(ctx context.Context, torrentHash string, tags []string) error {
	if ctx == nil || t == nil || t.client == nil || t.queryPermit == nil {
		return errors.New("Transmission 添加种子标签失败")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return errInvalidControlTask
	}
	cleaned := cleanTorrentTags(tags)
	if len(cleaned) == 0 {
		return nil
	}
	lowerHash := strings.ToLower(hash)
	torrents, err := t.torrentGet(ctx, []string{lowerHash})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("Transmission 添加种子标签失败")
	}
	var existing []string
	found := false
	for _, torrent := range torrents {
		candidate, hashErr := normalizeTorrentHash(torrent.HashString)
		if hashErr == nil && candidate == hash {
			existing = torrent.Labels
			found = true
			break
		}
	}
	if !found {
		return errors.New("Transmission 种子不存在")
	}
	merged := mergeTorrentTags(existing, cleaned)
	if _, err := t.call(ctx, "torrent-set", map[string]any{
		"ids":    []string{lowerHash},
		"labels": merged,
	}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("Transmission 添加种子标签失败")
	}
	return nil
}

type transmissionTorrentFileInfo struct {
	Name           string `json:"name"`
	Length         int64  `json:"length"`
	BytesCompleted int64  `json:"bytesCompleted"`
}

type transmissionTorrentFileStat struct {
	Wanted   bool `json:"wanted"`
	Priority int  `json:"priority"`
}

type transmissionTorrentFilesPayload struct {
	Torrents []struct {
		HashString string                        `json:"hashString"`
		Files      []transmissionTorrentFileInfo `json:"files"`
		FileStats  []transmissionTorrentFileStat `json:"fileStats"`
	} `json:"torrents"`
}

// ListTorrentFiles queries Transmission torrent-get for one torrent's files and fileStats.
func (t *Transmission) ListTorrentFiles(ctx context.Context, torrentHash string) ([]TorrentFile, error) {
	if ctx == nil || t == nil || t.client == nil || t.queryPermit == nil {
		return nil, errors.New("Transmission 文件查询不可用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hash, err := normalizeTorrentHash(torrentHash)
	if err != nil {
		return nil, errInvalidControlTask
	}
	raw, err := t.call(ctx, "torrent-get", map[string]any{
		"ids":    []string{strings.ToLower(hash)},
		"fields": []string{"hashString", "files", "fileStats"},
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("Transmission 文件查询失败")
	}
	var payload transmissionTorrentFilesPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errors.New("Transmission 文件清单解析失败")
	}
	if len(payload.Torrents) == 0 {
		return []TorrentFile{}, nil
	}
	selected := payload.Torrents[0]
	for _, candidate := range payload.Torrents {
		if candidateHash, hashErr := normalizeTorrentHash(candidate.HashString); hashErr == nil && candidateHash == hash {
			selected = candidate
			break
		}
	}
	limit := min(len(selected.Files), maxTaskContentFiles)
	out := make([]TorrentFile, 0, limit)
	for i := 0; i < limit; i++ {
		f := selected.Files[i]
		priority := 1
		if i < len(selected.FileStats) {
			if !selected.FileStats[i].Wanted {
				priority = 0
			} else if selected.FileStats[i].Priority > 0 {
				priority = 2
			}
		}
		var prog float64
		if f.Length > 0 {
			prog = float64(nonNegativeInt64(f.BytesCompleted)) / float64(f.Length)
			if prog > 1 {
				prog = 1
			}
		} else if f.BytesCompleted >= 0 {
			prog = 1
		}
		out = append(out, TorrentFile{
			Index:    i,
			Name:     f.Name,
			Size:     nonNegativeInt64(f.Length),
			Priority: priority,
			Progress: prog,
		})
	}
	return out, nil
}
