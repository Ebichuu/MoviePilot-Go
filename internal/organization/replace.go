package organization

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

// DeleteReplacedFiles 在洗版（overwrite_mode == "latest"）产生新版本目标文件时，
// 安全清理被替代的旧版本视频文件（严格跳过当前新 targetPath 自身）。
// 对齐 V2 transhandler.__delete_version_files：
//   - 仅删除视频文件（RMT_MEDIAEXT / IsVideoFilename），保留字幕、音轨与 NFO（V2 issue #5449）；
//   - 多 Part 文件（Part1/Part2、CD1/CD2 等）互不误删（V2 issue #5862）。
func DeleteReplacedFiles(targetPath string, previousTargets []string) ([]string, error) {
	cleanTarget := filepath.Clean(strings.TrimSpace(targetPath))
	if cleanTarget == "" || cleanTarget == "." {
		return nil, nil
	}
	targetParsed := media.ParsePath(cleanTarget, media.Options{})
	candidates := make(map[string]struct{})

	for _, prev := range previousTargets {
		p := filepath.Clean(strings.TrimSpace(prev))
		if p != "" && p != "." && !samePathFold(p, cleanTarget) && IsVideoFilename(p) {
			candidates[p] = struct{}{}
		}
	}

	// 同目录自动发现同片/同季同集的旧版本视频（例如 1080p 被 2160p 洗版替换，文件名因分辨率不同而未覆盖）。
	targetDir := filepath.Dir(cleanTarget)
	if entries, err := os.ReadDir(targetDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !IsVideoFilename(entry.Name()) {
				continue
			}
			full := filepath.Clean(filepath.Join(targetDir, entry.Name()))
			if samePathFold(full, cleanTarget) {
				continue
			}
			candParsed := media.ParsePath(full, media.Options{})
			if isSameEpisodeOrMovie(targetParsed, candParsed) {
				candidates[full] = struct{}{}
			}
		}
	}

	var deleted []string
	var firstErr error
	for oldPath := range candidates {
		if !IsVideoFilename(oldPath) {
			continue
		}
		if _, err := os.Stat(oldPath); err != nil {
			continue
		}
		if err := os.Remove(oldPath); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		deleted = append(deleted, oldPath)
	}
	return deleted, firstErr
}

func isSameEpisodeOrMovie(a, b media.ParseResult) bool {
	partA := strings.TrimSpace(a.Part)
	partB := strings.TrimSpace(b.Part)
	if partA != "" && partB != "" && !strings.EqualFold(partA, partB) {
		return false
	}
	if a.Type == media.TypeTV || b.Type == media.TypeTV || a.BeginEpisode > 0 || b.BeginEpisode > 0 {
		return a.BeginEpisode > 0 && b.BeginEpisode > 0 &&
			a.BeginSeason == b.BeginSeason && a.BeginEpisode == b.BeginEpisode
	}
	nameA := strings.ToLower(strings.TrimSpace(a.Name()))
	nameB := strings.ToLower(strings.TrimSpace(b.Name()))
	if nameA == "" || nameB == "" {
		return false
	}
	return nameA == nameB && (a.Year == "" || b.Year == "" || a.Year == b.Year)
}

func samePathFold(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}
