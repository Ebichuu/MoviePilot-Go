package scraper

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// StorageWriter 抽象远端/云盘存储写入契约，避免 scraper 反向依赖 storage 包。
type StorageWriter interface {
	Write(ctx context.Context, storageName, remotePath string, reader io.Reader, size int64) error
}

// LocalArtifactScraper 抽象本地 NFO 与海报/背景图刮削能力。
type LocalArtifactScraper interface {
	ScrapeMovieNFO(ctx context.Context, tmdbID int, moviePath string) error
	ScrapeMovieImages(ctx context.Context, tmdbID int, moviePath string) error
	ScrapeTVShowNFO(ctx context.Context, tmdbID int, showPath string) error
	ScrapeTVShowImages(ctx context.Context, tmdbID int, showPath string) error
	ScrapeEpisodeNFO(ctx context.Context, tmdbID, seasonNumber, episodeNumber int, episodePath string) error
	ScrapeEpisodeImages(ctx context.Context, tmdbID, seasonNumber, episodeNumber int, episodePath string) error
}

// ScrapeRemote 在临时本地目录执行标准 NFO/图片刮削，并将所有生成的元数据与图片产物上传至远端/云盘存储。
func ScrapeRemote(
	ctx context.Context,
	localScraper LocalArtifactScraper,
	writer StorageWriter,
	storageName string,
	remoteTargetPath string,
	isTV bool,
	tmdbID int,
	season int,
	episode int,
) (int, error) {
	if localScraper == nil {
		return 0, errors.New("本地刮削器未配置")
	}
	if writer == nil {
		return 0, errors.New("远端存储不支持写入")
	}
	cleanRemote := strings.ReplaceAll(strings.TrimSpace(remoteTargetPath), `\`, "/")
	if cleanRemote == "" || tmdbID <= 0 {
		return 0, errors.New("远端刮削参数无效")
	}
	tmpRoot, err := os.MkdirTemp("", "mp-remote-scrape-*")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(tmpRoot) }()

	remoteDir := path.Dir(cleanRemote)
	baseName := path.Base(cleanRemote)
	stagedFile := filepath.Join(tmpRoot, baseName)
	if isTV && season > 0 {
		// 保留 Season 子目录结构，便于剧集根目录 tvshow.nfo/poster.jpg 与单集 .nfo 正确落位。
		seasonDir := filepath.Join(tmpRoot, path.Base(remoteDir))
		if mkErr := os.MkdirAll(seasonDir, 0o755); mkErr == nil {
			stagedFile = filepath.Join(seasonDir, baseName)
		}
	}
	if err := os.WriteFile(stagedFile, nil, 0o600); err != nil {
		return 0, err
	}

	if isTV {
		_ = localScraper.ScrapeTVShowNFO(ctx, tmdbID, stagedFile)
		_ = localScraper.ScrapeTVShowImages(ctx, tmdbID, stagedFile)
		if season > 0 && episode > 0 {
			_ = localScraper.ScrapeEpisodeNFO(ctx, tmdbID, season, episode, stagedFile)
			_ = localScraper.ScrapeEpisodeImages(ctx, tmdbID, season, episode, stagedFile)
		}
	} else {
		_ = localScraper.ScrapeMovieNFO(ctx, tmdbID, stagedFile)
		_ = localScraper.ScrapeMovieImages(ctx, tmdbID, stagedFile)
	}

	uploaded := 0
	var firstErr error
	stagedDir := filepath.Dir(stagedFile)
	parentRemoteDir := path.Dir(remoteDir)
	_ = filepath.WalkDir(tmpRoot, func(localPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if filepath.Clean(localPath) == filepath.Clean(stagedFile) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		switch ext {
		case ".nfo", ".jpg", ".jpeg", ".png", ".webp":
		default:
			return nil
		}
		var destRemote string
		if filepath.Clean(filepath.Dir(localPath)) == filepath.Clean(stagedDir) {
			destRemote = path.Join(remoteDir, d.Name())
		} else {
			destRemote = path.Join(parentRemoteDir, d.Name())
		}
		f, openErr := os.Open(localPath)
		if openErr != nil {
			if firstErr == nil {
				firstErr = openErr
			}
			return nil
		}
		var size int64 = -1
		if info, statErr := f.Stat(); statErr == nil {
			size = info.Size()
		}
		wErr := writer.Write(ctx, storageName, destRemote, f, size)
		_ = f.Close()
		if wErr != nil {
			if firstErr == nil {
				firstErr = wErr
			}
			return nil
		}
		uploaded++
		return nil
	})
	return uploaded, firstErr
}
