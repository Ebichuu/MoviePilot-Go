package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

const maxRemoteScrapeListDepth = 4

// ManualScraper 承载单文件或目录的元数据 NFO + 海报/背景图刮削能力。
type ManualScraper interface {
	ScrapeMovieNFO(ctx context.Context, tmdbID int, mediaPath string) error
	ScrapeMovieImages(ctx context.Context, tmdbID int, mediaPath string) error
	ScrapeTVShowNFO(ctx context.Context, tmdbID int, mediaPath string) error
	ScrapeTVShowImages(ctx context.Context, tmdbID int, mediaPath string) error
	ScrapeEpisodeNFO(ctx context.Context, tmdbID, season, episode int, mediaPath string) error
	ScrapeEpisodeImages(ctx context.Context, tmdbID, season, episode int, mediaPath string) error
}

// MediaServerRefresher 在手动整理/刮削后通知媒体服务器刷新媒体库。
type MediaServerRefresher interface {
	RefreshAllMediaServers(ctx context.Context) error
}

// MediaServerPathRefresher 为支持按整理目标文件路径做局部刷新的媒体服务器运行时提供扩展契约
// （如 Plex 按文件所在目录局部刷新，找不到对应媒体库时回落为刷新全部）。
type MediaServerPathRefresher interface {
	RefreshMediaServersByPaths(ctx context.Context, paths []string) error
}

// RefreshMediaServersForPaths 在存在目标路径且运行时支持局部刷新时优先走按路径刷新，
// 否则回退到 RefreshAllMediaServers。
func RefreshMediaServersForPaths(ctx context.Context, refresher MediaServerRefresher, paths []string) error {
	if refresher == nil {
		return nil
	}
	if len(paths) > 0 {
		if pr, ok := refresher.(MediaServerPathRefresher); ok {
			return pr.RefreshMediaServersByPaths(ctx, paths)
		}
	}
	return refresher.RefreshAllMediaServers(ctx)
}

type scrapeFileItemRequest struct {
	Storage dtFlexString `json:"storage"`
	Type    dtFlexString `json:"type"`
	Name    dtFlexString `json:"name"`
	Path    dtFlexString `json:"path"`
}

// scrapeMedia 对应 V2 `POST /api/v1/media/scrape/{storage}`：
// 识别本地或远端存储（115/阿里云盘/SMB/Alist/Rclone）媒体文件与目录，生成并上传 NFO 与海报/背景图。
func (d Dependencies) scrapeMedia(w http.ResponseWriter, r *http.Request) {
	storageName := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "storage")))
	if storageName == "" {
		storageName = "local"
	}
	var item scrapeFileItemRequest
	if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "刮削请求 JSON 无效"})
		return
	}
	if storageName == "" && strings.TrimSpace(string(item.Storage)) != "" {
		storageName = strings.ToLower(strings.TrimSpace(string(item.Storage)))
	}
	targetPath := strings.TrimSpace(string(item.Path))
	if targetPath == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "刮削路径无效"})
		return
	}
	if !d.ensureManageStoragePath(w, r, storageName, targetPath) {
		return
	}
	if d.Scraper == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 TMDB 刮削服务，无法刮削媒体文件"})
		return
	}

	query := r.URL.Query()
	mediaSource := strings.ToLower(strings.TrimSpace(query.Get("media_source")))
	mediaIDStr := strings.TrimSpace(query.Get("media_id"))
	typeName := strings.TrimSpace(query.Get("type_name"))

	if mediaIDStr != "" && mediaSource == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "指定媒体ID时必须同时指定媒体数据源"})
		return
	}
	var explicitTMDBID int
	if mediaIDStr != "" {
		cleanID := mediaIDStr
		if idx := strings.Index(cleanID, ":"); idx > 0 {
			prefix := strings.ToLower(strings.TrimSpace(cleanID[:idx]))
			if prefix == "tmdb" || prefix == "themoviedb" || prefix == "douban" || prefix == "bangumi" || prefix == "anilist" {
				if mediaSource == "" {
					mediaSource = prefix
				}
				cleanID = strings.TrimSpace(cleanID[idx+1:])
			}
		}
		if mediaSource == "themoviedb" || mediaSource == "tmdb" {
			parsedID, err := strconv.Atoi(cleanID)
			if err != nil || parsedID <= 0 {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "媒体ID格式无效"})
				return
			}
			explicitTMDBID = parsedID
		} else {
			if cleanID == "" {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "媒体ID格式无效"})
				return
			}
			if meta, ok := d.lookupManualMetadata(r.Context(), mediaSource, cleanID, typeName); ok {
				if parsedTMDB, tErr := strconv.Atoi(strings.TrimSpace(meta.TMDBID)); tErr == nil && parsedTMDB > 0 {
					explicitTMDBID = parsedTMDB
				} else if strings.TrimSpace(meta.Title) != "" {
					synthetic := media.ParseResult{Year: ""}
					if meta.Year > 0 {
						synthetic = media.Parse(fmt.Sprintf("%s (%d)", meta.Title, meta.Year), media.Options{})
					} else {
						synthetic = media.Parse(meta.Title, media.Options{})
					}
					normHint := normalizeScrapeMediaType(typeName, "")
					if normHint == "" && meta.Type != "" {
						normHint = normalizeScrapeMediaType(meta.Type, "")
					}
					if id, resolvedType, resolveErr := d.resolveScrapeTMDBID(r.Context(), synthetic, normHint); resolveErr == nil && id > 0 {
						explicitTMDBID = id
						if typeName == "" && resolvedType != "" {
							typeName = resolvedType
						}
					}
				}
			}
		}
	}

	var (
		scrapedCount int
		resolvedID   int
		uploaded     int
		scrapeErr    error
	)

	if storageName == "local" {
		resolvedLocal := d.resolveLocalStoragePath(targetPath)
		info, err := os.Stat(resolvedLocal)
		if err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "刮削路径不存在"})
			return
		}
		scrapedCount, resolvedID, scrapeErr = d.scrapeLocalPath(r.Context(), resolvedLocal, info.IsDir(), typeName, explicitTMDBID)
	} else {
		isDir, hasTypeHint := inferRemoteScrapeIsDir(string(item.Type), targetPath)
		scrapedCount, resolvedID, uploaded, scrapeErr = d.scrapeRemoteStoragePath(
			r.Context(), storageName, targetPath, isDir, hasTypeHint, typeName, explicitTMDBID,
		)
	}
	if scrapeErr != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: scrapeErr.Error()})
		return
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("metadata.scrape", claims.Username, map[string]any{
			"storage":       storageName,
			"path":          targetPath,
			"tmdb_id":       resolvedID,
			"scraped_count": scrapedCount,
		})
	}

	name := strings.TrimSpace(string(item.Name))
	if name == "" {
		if storageName == "local" {
			name = filepath.Base(targetPath)
		} else {
			name = path.Base(strings.TrimRight(strings.ReplaceAll(targetPath, `\`, "/"), "/"))
		}
	}
	data := map[string]any{
		"storage": storageName,
		"path":    targetPath,
		"tmdb_id": resolvedID,
		"scraped": scrapedCount,
	}
	if storageName != "local" {
		data["uploaded"] = uploaded
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: name + " 刮削完成",
		Data:    data,
	})
}

// scrapeStoragePath 供手动整理后置钩子统一调用本地或远端单文件/目录刮削。
func (d Dependencies) scrapeStoragePath(
	ctx context.Context,
	storageName string,
	targetPath string,
	isDir bool,
	typeHint string,
	explicitTMDBID int,
) (int, int, error) {
	norm := strings.ToLower(strings.TrimSpace(storageName))
	if norm == "" || norm == "local" {
		return d.scrapeLocalPath(ctx, targetPath, isDir, typeHint, explicitTMDBID)
	}
	count, resolvedID, _, err := d.scrapeRemoteStoragePath(ctx, norm, targetPath, isDir, true, typeHint, explicitTMDBID)
	return count, resolvedID, err
}

func inferRemoteScrapeIsDir(itemType, rawPath string) (isDir bool, hasHint bool) {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "dir", "folder", "directory":
		return true, true
	case "file":
		return false, true
	}
	slash := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(rawPath), `\`, "/"), "/")
	if slash == "" {
		return true, false
	}
	return !organization.IsVideoFilename(path.Base(slash)), false
}

func (d Dependencies) scrapeRemoteStoragePath(
	ctx context.Context,
	storageName string,
	targetPath string,
	isDir bool,
	hasTypeHint bool,
	typeHint string,
	explicitTMDBID int,
) (scrapedCount int, resolvedID int, uploadedCount int, err error) {
	provider := d.storageProvider()
	if provider == nil {
		return 0, 0, 0, fmt.Errorf("暂不支持对 %s 存储执行刮削", storageName)
	}
	if named, ok := provider.(interface{ Names() []string }); ok {
		supported := false
		for _, n := range named.Names() {
			if strings.EqualFold(strings.TrimSpace(n), storageName) {
				supported = true
				break
			}
		}
		if !supported {
			return 0, 0, 0, fmt.Errorf("暂不支持对 %s 存储执行刮削", storageName)
		}
	}
	writer, ok := provider.(storage.FileWriter)
	if !ok {
		return 0, 0, 0, fmt.Errorf("暂不支持对 %s 存储执行刮削", storageName)
	}

	relClean, hasLeadingSlash, normErr := normalizeRemoteScrapePath(targetPath)
	if normErr != nil {
		return 0, 0, 0, normErr
	}

	var remoteVideoRels []string
	if isDir {
		videos, listErr := listRemoteVideosRecursive(
			ctx, provider, storageName, formatRemoteScrapePath(relClean, hasLeadingSlash), maxRemoteScrapeListDepth,
		)
		if listErr != nil {
			if errors.Is(listErr, storage.ErrUnsupportedStorage) {
				return 0, 0, 0, fmt.Errorf("暂不支持对 %s 存储执行刮削", storageName)
			}
			// 若未显式声明 type="dir" 且路径本身是单文件扩展名以外的场景失败，直接汇报目录读取错误。
			if hasTypeHint || !organization.IsVideoFilename(path.Base(relClean)) {
				return 0, 0, 0, fmt.Errorf("读取远端目录失败：%w", listErr)
			}
			isDir = false
		} else {
			remoteVideoRels = videos
		}
	}

	stageRoot, mkErr := os.MkdirTemp("", "mp-remote-scrape-*")
	if mkErr != nil {
		return 0, 0, 0, fmt.Errorf("创建临时刮削目录失败：%w", mkErr)
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()

	stagedTarget := filepath.Join(stageRoot, filepath.FromSlash(relClean))
	stagedPlaceholders := make(map[string]struct{})

	if isDir {
		if err := os.MkdirAll(stagedTarget, 0o755); err != nil {
			return 0, 0, 0, fmt.Errorf("准备临时刮削目录失败：%w", err)
		}
		for _, videoRel := range remoteVideoRels {
			localPlaceholder := filepath.Join(stageRoot, filepath.FromSlash(videoRel))
			if err := os.MkdirAll(filepath.Dir(localPlaceholder), 0o755); err != nil {
				return 0, 0, 0, fmt.Errorf("准备临时视频占位目录失败：%w", err)
			}
			if err := os.WriteFile(localPlaceholder, nil, 0o600); err != nil {
				return 0, 0, 0, fmt.Errorf("写入临时视频占位文件失败：%w", err)
			}
			stagedPlaceholders[filepath.Clean(localPlaceholder)] = struct{}{}
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(stagedTarget), 0o755); err != nil {
			return 0, 0, 0, fmt.Errorf("准备临时文件目录失败：%w", err)
		}
		if err := os.WriteFile(stagedTarget, nil, 0o600); err != nil {
			return 0, 0, 0, fmt.Errorf("写入临时视频占位文件失败：%w", err)
		}
		stagedPlaceholders[filepath.Clean(stagedTarget)] = struct{}{}
	}

	scrapedCount, resolvedID, scrapeErr := d.scrapeLocalPathWithBoundary(
		ctx, stagedTarget, stageRoot, isDir, typeHint, explicitTMDBID,
	)
	if scrapeErr != nil {
		return 0, resolvedID, 0, fmt.Errorf("刮削失败：%w", scrapeErr)
	}

	var generatedFiles []string
	_ = filepath.WalkDir(stageRoot, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}
		cleaned := filepath.Clean(p)
		if _, isPlaceholder := stagedPlaceholders[cleaned]; isPlaceholder {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(entry.Name()), ".tmp") {
			return nil
		}
		generatedFiles = append(generatedFiles, cleaned)
		return nil
	})
	sort.Strings(generatedFiles)

	for _, localFile := range generatedFiles {
		rel, relErr := filepath.Rel(stageRoot, localFile)
		if relErr != nil {
			continue
		}
		remoteDest := formatRemoteScrapePath(filepath.ToSlash(rel), hasLeadingSlash)
		if uploadErr := uploadScrapedFileToStorage(ctx, writer, storageName, remoteDest, localFile); uploadErr != nil {
			if errors.Is(uploadErr, storage.ErrUnsupportedStorage) {
				return scrapedCount, resolvedID, uploadedCount, fmt.Errorf("暂不支持对 %s 存储执行刮削", storageName)
			}
			return scrapedCount, resolvedID, uploadedCount, fmt.Errorf("上传刮削元数据 %s 失败：%w", remoteDest, uploadErr)
		}
		uploadedCount++
	}

	return scrapedCount, resolvedID, uploadedCount, nil
}

func uploadScrapedFileToStorage(
	ctx context.Context,
	writer storage.FileWriter,
	storageName string,
	remoteDest string,
	localFile string,
) error {
	f, err := os.Open(localFile)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return writer.Write(ctx, storageName, remoteDest, f, info.Size())
}

func normalizeRemoteScrapePath(raw string) (relClean string, hasLeadingSlash bool, err error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if trimmed == "" {
		return "", false, errors.New("刮削路径无效")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", false, errors.New("刮削路径无效")
		}
	}
	hasLeadingSlash = strings.HasPrefix(trimmed, "/")
	cleaned := strings.TrimPrefix(path.Clean("/"+trimmed), "/")
	if cleaned == "" || cleaned == "." {
		return "", hasLeadingSlash, errors.New("不能直接对存储根目录执行刮削，请选择具体媒体目录或文件")
	}
	return cleaned, hasLeadingSlash, nil
}

func formatRemoteScrapePath(relSlash string, hasLeadingSlash bool) string {
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(relSlash, `\`, "/")), "/")
	if hasLeadingSlash {
		return "/" + clean
	}
	return clean
}

func listRemoteVideosRecursive(
	ctx context.Context,
	provider storage.Provider,
	storageName string,
	remoteDir string,
	remainingDepth int,
) ([]string, error) {
	items, err := provider.List(ctx, storageName, remoteDir, "", "")
	if err != nil {
		return nil, err
	}
	baseRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(remoteDir, `\`, "/")), "/")
	hasLeadingSlash := strings.HasPrefix(strings.ReplaceAll(remoteDir, `\`, "/"), "/")
	var videos []string
	for _, item := range items {
		itemRel := ""
		if strings.TrimSpace(item.Path) != "" {
			if rel, _, normErr := normalizeRemoteScrapePath(item.Path); normErr == nil {
				itemRel = rel
			}
		}
		if itemRel == "" && strings.TrimSpace(item.Name) != "" {
			itemRel = path.Join(baseRel, strings.TrimSpace(item.Name))
		}
		if itemRel == "" {
			continue
		}
		isSubDir := strings.EqualFold(strings.TrimSpace(item.Type), "dir") ||
			strings.EqualFold(strings.TrimSpace(item.Type), "folder")
		if isSubDir {
			if remainingDepth > 1 {
				subVideos, subErr := listRemoteVideosRecursive(
					ctx, provider, storageName, formatRemoteScrapePath(itemRel, hasLeadingSlash), remainingDepth-1,
				)
				if subErr == nil {
					videos = append(videos, subVideos...)
				}
			}
			continue
		}
		if organization.IsVideoFilename(path.Base(itemRel)) {
			videos = append(videos, itemRel)
		}
	}
	return videos, nil
}

func (d Dependencies) scrapeLocalPath(
	ctx context.Context,
	targetPath string,
	isDir bool,
	typeHint string,
	explicitTMDBID int,
) (int, int, error) {
	count, tmdbID, err := d.scrapeLocalPathWithBoundary(ctx, targetPath, "", isDir, typeHint, explicitTMDBID)
	return count, tmdbID, err
}

func (d Dependencies) scrapeLocalPathWithBoundary(
	ctx context.Context,
	targetPath string,
	boundaryRoot string,
	isDir bool,
	typeHint string,
	explicitTMDBID int,
) (int, int, error) {
	var videos []string
	if isDir {
		_ = filepath.WalkDir(targetPath, func(p string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return nil
			}
			if organization.IsVideoFilename(entry.Name()) {
				videos = append(videos, p)
			}
			return nil
		})
	}

	parseTarget := filepath.Base(targetPath)
	if isScrapeSeasonDir(parseTarget) {
		parent := filepath.Dir(targetPath)
		if parent != targetPath && (boundaryRoot == "" || (isWithinBoundary(boundaryRoot, parent) && filepath.Clean(parent) != filepath.Clean(boundaryRoot))) {
			parseTarget = filepath.Base(parent)
		}
	}
	parsed := media.Parse(parseTarget, media.Options{})
	if strings.TrimSpace(parsed.Name()) == "" && len(videos) > 0 {
		parsed = media.Parse(filepath.Base(videos[0]), media.Options{})
	}
	mediaType := normalizeScrapeMediaType(typeHint, parsed.Type)
	if mediaType == "" && len(videos) > 0 {
		vp := media.Parse(filepath.Base(videos[0]), media.Options{})
		mediaType = normalizeScrapeMediaType("", vp.Type)
	}

	tmdbID := explicitTMDBID
	if tmdbID <= 0 {
		id, resolvedType, err := d.resolveScrapeTMDBID(ctx, parsed, mediaType)
		if err != nil {
			return 0, 0, err
		}
		tmdbID = id
		if resolvedType != "" {
			mediaType = resolvedType
		}
	}

	if !isDir {
		fileParsed := media.Parse(filepath.Base(targetPath), media.Options{})
		if mediaType == "电视剧" {
			showRoot := resolveScrapeTVShowRoot(filepath.Dir(targetPath), boundaryRoot)
			tvShowNFO := filepath.Join(showRoot, "tvshow.nfo")
			if err := d.Scraper.ScrapeTVShowNFO(ctx, tmdbID, tvShowNFO); err != nil {
				return 0, tmdbID, err
			}
			_ = d.Scraper.ScrapeTVShowImages(ctx, tmdbID, tvShowNFO)
			season := max(fileParsed.BeginSeason, max(parsed.BeginSeason, 1))
			ep := fileParsed.BeginEpisode
			if ep > 0 {
				if err := d.Scraper.ScrapeEpisodeNFO(ctx, tmdbID, season, ep, targetPath); err != nil {
					return 0, tmdbID, err
				}
				_ = d.Scraper.ScrapeEpisodeImages(ctx, tmdbID, season, ep, targetPath)
			}
			return 1, tmdbID, nil
		}
		if err := d.Scraper.ScrapeMovieNFO(ctx, tmdbID, targetPath); err != nil {
			return 0, tmdbID, err
		}
		_ = d.Scraper.ScrapeMovieImages(ctx, tmdbID, targetPath)
		return 1, tmdbID, nil
	}

	if mediaType == "电视剧" {
		showRoot := resolveScrapeTVShowRoot(targetPath, boundaryRoot)
		tvShowNFO := filepath.Join(showRoot, "tvshow.nfo")
		if err := d.Scraper.ScrapeTVShowNFO(ctx, tmdbID, tvShowNFO); err != nil {
			return 0, tmdbID, err
		}
		_ = d.Scraper.ScrapeTVShowImages(ctx, tmdbID, tvShowNFO)
		count := 1
		for _, v := range videos {
			vp := media.Parse(filepath.Base(v), media.Options{})
			if vp.BeginEpisode <= 0 {
				continue
			}
			season := max(vp.BeginSeason, 1)
			if err := d.Scraper.ScrapeEpisodeNFO(ctx, tmdbID, season, vp.BeginEpisode, v); err == nil {
				_ = d.Scraper.ScrapeEpisodeImages(ctx, tmdbID, season, vp.BeginEpisode, v)
				count++
			}
		}
		return count, tmdbID, nil
	}

	if len(videos) == 0 {
		movieNFO := filepath.Join(targetPath, "movie.nfo")
		if err := d.Scraper.ScrapeMovieNFO(ctx, tmdbID, movieNFO); err != nil {
			return 0, tmdbID, err
		}
		_ = d.Scraper.ScrapeMovieImages(ctx, tmdbID, movieNFO)
		return 1, tmdbID, nil
	}

	count := 0
	for _, v := range videos {
		if err := d.Scraper.ScrapeMovieNFO(ctx, tmdbID, v); err != nil {
			return count, tmdbID, err
		}
		_ = d.Scraper.ScrapeMovieImages(ctx, tmdbID, v)
		count++
	}
	return count, tmdbID, nil
}

func resolveScrapeTVShowRoot(dir, boundaryRoot string) string {
	cleaned := filepath.Clean(dir)
	if isScrapeSeasonDir(filepath.Base(cleaned)) {
		parent := filepath.Dir(cleaned)
		if parent != cleaned && (boundaryRoot == "" || isWithinBoundary(boundaryRoot, parent)) {
			return parent
		}
	}
	return cleaned
}

func isWithinBoundary(boundaryRoot, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(boundaryRoot), filepath.Clean(candidate))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isScrapeSeasonDir(name string) bool {
	value := strings.ToLower(strings.TrimSpace(name))
	if value == "special" || value == "specials" {
		return true
	}
	if strings.HasPrefix(value, "第") && strings.HasSuffix(value, "季") {
		num := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(value, "第"), "季"))
		if _, err := strconv.Atoi(num); err == nil {
			return true
		}
	}
	for _, prefix := range []string{"season", "s"} {
		if !strings.HasPrefix(value, prefix) {
			continue
		}
		rest := strings.TrimLeft(strings.TrimPrefix(value, prefix), " ._-")
		if rest == "" {
			continue
		}
		if _, err := strconv.Atoi(rest); err == nil {
			return true
		}
	}
	return false
}

func (d Dependencies) resolveScrapeTMDBID(ctx context.Context, parsed media.ParseResult, mediaType string) (int, string, error) {
	if d.Metadata == nil {
		return 0, mediaType, fmt.Errorf("未提供 media_id 且元数据识别服务未初始化")
	}
	keyword := strings.TrimSpace(parsed.Name())
	if keyword == "" {
		return 0, mediaType, fmt.Errorf("无法从文件名解析媒体标题")
	}
	yearInt, _ := strconv.Atoi(strings.TrimSpace(parsed.Year))
	results, err := d.Metadata.Search(ctx, metadata.Query{
		Keyword: keyword,
		Year:    yearInt,
		Source:  "themoviedb",
	})
	if err != nil {
		return 0, mediaType, fmt.Errorf("查询元数据失败: %w", err)
	}
	for _, match := range results.Matches {
		item := match.Media
		if !strings.EqualFold(item.Source, "themoviedb") {
			continue
		}
		id, convErr := strconv.Atoi(strings.TrimSpace(item.ID))
		if convErr != nil || id <= 0 {
			continue
		}
		itemType := "电影"
		if strings.EqualFold(item.Type, "tv") || item.Type == "电视剧" {
			itemType = "电视剧"
		}
		if mediaType != "" && itemType != mediaType {
			continue
		}
		return id, itemType, nil
	}
	for _, match := range results.Matches {
		item := match.Media
		if !strings.EqualFold(item.Source, "themoviedb") {
			continue
		}
		if id, convErr := strconv.Atoi(strings.TrimSpace(item.ID)); convErr == nil && id > 0 {
			itemType := "电影"
			if strings.EqualFold(item.Type, "tv") || item.Type == "电视剧" {
				itemType = "电视剧"
			}
			return id, itemType, nil
		}
	}
	return 0, mediaType, fmt.Errorf("未能识别到对应的 TMDB 媒体信息")
}

func normalizeScrapeMediaType(hint string, parsed media.MediaType) string {
	switch strings.ToLower(strings.TrimSpace(hint)) {
	case "tv", "电视剧":
		return "电视剧"
	case "movie", "电影":
		return "电影"
	}
	if parsed == media.TypeTV {
		return "电视剧"
	}
	if parsed == media.TypeMovie {
		return "电影"
	}
	return ""
}
