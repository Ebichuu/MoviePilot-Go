package organization

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

// DeleteReplacedFiles 在洗版（BestVersion）或覆盖整理产生新版本目标文件时，
// 安全清理被替代的旧版本视频及其关联字幕/NFO 文件（严格跳过当前新 targetPath 自身）。
func DeleteReplacedFiles(targetPath string, previousTargets []string) ([]string, error) {
	cleanTarget := filepath.Clean(strings.TrimSpace(targetPath))
	if cleanTarget == "" || cleanTarget == "." {
		return nil, nil
	}
	targetParsed := media.ParsePath(cleanTarget, media.Options{})
	candidates := make(map[string]struct{})

	for _, prev := range previousTargets {
		p := filepath.Clean(strings.TrimSpace(prev))
		if p != "" && p != "." && !samePathFold(p, cleanTarget) {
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
		// 同步清理旧视频的配套字幕、音轨与单集 NFO
		oldStem := strings.TrimSuffix(oldPath, filepath.Ext(oldPath))
		_ = os.Remove(oldStem + ".nfo")
		for _, comp := range FindCompanionFiles(oldPath, oldPath) {
			_ = os.Remove(comp.SourcePath)
		}
	}
	return deleted, firstErr
}

func isSameEpisodeOrMovie(a, b media.ParseResult) bool {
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
