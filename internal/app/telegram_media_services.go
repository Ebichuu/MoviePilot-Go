package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/subscriptionflow"
	"github.com/moviepilot-go/moviepilot-go/internal/telegrambot"
)

type cachedTelegramResource struct {
	siteID          int
	siteName        string
	resolverKind    string
	resolverVersion int16
	resource        indexer.Resource
}

// telegramMediaServices 实现 `telegrambot.MediaServices`，把 Telegram 入站交互闭环
// 接到真实的元数据搜索、Emby 查重、站点搜索、订阅持久化、目录匹配和 qB 下载提交链路。
type telegramMediaServices struct {
	metadata     *metadata.Coordinator
	mediaServers *mediaServerRuntime
	search       *indexer.Coordinator
	registry     *indexer.Registry
	store        *database.Store
	submissions  *downloadflow.SubmissionService
	username     string

	mu        sync.RWMutex
	resources map[string]cachedTelegramResource
}

var _ telegrambot.MediaServices = (*telegramMediaServices)(nil)

func newTelegramMediaServices(
	metadataCoordinator *metadata.Coordinator,
	mediaServers *mediaServerRuntime,
	search *indexer.Coordinator,
	registry *indexer.Registry,
	store *database.Store,
	submissions *downloadflow.SubmissionService,
	username string,
) *telegramMediaServices {
	return &telegramMediaServices{
		metadata:     metadataCoordinator,
		mediaServers: mediaServers,
		search:       search,
		registry:     registry,
		store:        store,
		submissions:  submissions,
		username:     strings.TrimSpace(username),
		resources:    make(map[string]cachedTelegramResource),
	}
}

func (s *telegramMediaServices) SearchMedia(ctx context.Context, keyword string) ([]telegrambot.MediaCandidate, error) {
	if s == nil || s.metadata == nil {
		return nil, errors.New("元数据服务未就绪")
	}
	parsed := media.Parse(keyword, media.Options{})
	queryTitle := strings.TrimSpace(parsed.Name())
	if queryTitle == "" {
		queryTitle = strings.TrimSpace(keyword)
	}
	yearNum, _ := strconv.Atoi(strings.TrimSpace(parsed.Year))
	queryType := ""
	switch parsed.Type {
	case media.TypeMovie:
		queryType = "movie"
	case media.TypeTV:
		queryType = "tv"
	}
	res, err := s.metadata.Search(ctx, metadata.Query{
		Keyword: queryTitle,
		Year:    yearNum,
		Type:    queryType,
	})
	if err != nil {
		return nil, err
	}
	out := make([]telegrambot.MediaCandidate, 0, len(res.Matches))
	for _, match := range res.Matches {
		hit := match.Media
		mediaType := "电影"
		if strings.EqualFold(hit.Type, "tv") || hit.Type == string(media.TypeTV) {
			mediaType = "电视剧"
		}
		year := ""
		if hit.Year > 0 {
			year = strconv.Itoa(hit.Year)
		}
		tmdbID := parseCandidateTMDBID(firstNonEmpty(hit.TMDBID, hit.ID))
		season := parsed.BeginSeason
		if mediaType == "电视剧" && season <= 0 {
			season = 1
		}
		out = append(out, telegrambot.MediaCandidate{
			Title:  strings.TrimSpace(hit.Title),
			Year:   year,
			Type:   mediaType,
			TMDBID: tmdbID,
			Season: season,
		})
	}
	return out, nil
}

func (s *telegramMediaServices) CheckMediaExists(
	ctx context.Context,
	candidate telegrambot.MediaCandidate,
) (bool, string, error) {
	if s == nil || s.mediaServers == nil {
		return false, "", nil
	}
	mediaSource := ""
	mediaID := ""
	if candidate.TMDBID > 0 {
		mediaSource = "themoviedb"
		mediaID = strconv.Itoa(candidate.TMDBID)
	}
	if candidate.Type == "电视剧" {
		season := candidate.Season
		if season <= 0 {
			season = 1
		}
		episodes, err := s.mediaServers.FindExistingEpisodes(ctx, subscriptionflow.ExistingEpisodesQuery{
			Title:       candidate.Title,
			Year:        strings.TrimSpace(candidate.Year),
			MediaSource: mediaSource,
			MediaID:     mediaID,
		})
		if err != nil || len(episodes) == 0 {
			return false, "", nil
		}
		count := 0
		for _, ep := range episodes {
			if ep.Season == season {
				count++
			}
		}
		if count == 0 {
			return false, "", nil
		}
		return false, fmt.Sprintf("第 %d 季媒体库已有 %d 集", season, count), nil
	}
	found, err := s.mediaServers.FindExistingMovie(ctx, subscriptionflow.ExistingMovieQuery{
		Title:       candidate.Title,
		Year:        strings.TrimSpace(candidate.Year),
		MediaSource: mediaSource,
		MediaID:     mediaID,
	})
	if err != nil {
		return false, "", nil
	}
	return found, "", nil
}

func (s *telegramMediaServices) SearchTorrents(
	ctx context.Context,
	candidate telegrambot.MediaCandidate,
) ([]telegrambot.TorrentCandidate, error) {
	if s == nil || s.search == nil || s.registry == nil {
		return nil, errors.New("搜索服务未就绪")
	}
	adapters := s.registry.Snapshot()
	if len(adapters) == 0 {
		return nil, errors.New("没有启用的站点")
	}
	adapterMeta := make(map[string]cachedTelegramResource, len(adapters))
	for _, adapter := range adapters {
		var entry cachedTelegramResource
		entry.siteName = strings.TrimSpace(adapter.Name())
		if sid, ok := adapter.(indexer.SiteIDAdapter); ok {
			entry.siteID = sid.SiteID()
		}
		if res, ok := adapter.(indexer.VersionedDownloadResolver); ok {
			entry.resolverKind = res.ResolverKind()
			entry.resolverVersion = res.ResolverVersion()
		}
		adapterMeta[entry.siteName] = entry
	}
	resources, err := s.search.Search(ctx, adapters, indexer.Query{
		Keyword: strings.TrimSpace(candidate.Title),
		Page:    1,
		Limit:   telegramSearchLimit,
	}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]telegrambot.TorrentCandidate, 0, len(resources))
	s.mu.Lock()
	if len(s.resources) > 256 {
		s.resources = make(map[string]cachedTelegramResource, len(resources))
	}
	for _, res := range resources {
		enclosure := firstNonEmpty(res.DownloadID, res.DownloadURL, res.DetailURL)
		if strings.TrimSpace(res.Title) == "" {
			continue
		}
		key := telegramResourceCacheKey(res.Site, res.Title, enclosure)
		meta := adapterMeta[strings.TrimSpace(res.Site)]
		meta.resource = res
		s.resources[key] = meta
		out = append(out, telegrambot.TorrentCandidate{
			Title:     strings.TrimSpace(res.Title),
			Site:      strings.TrimSpace(res.Site),
			Size:      humanSizeBytes(res.SizeBytes),
			Seeders:   res.Seeders,
			URL:       strings.TrimSpace(res.DetailURL),
			Enclosure: enclosure,
		})
	}
	s.mu.Unlock()
	return out, nil
}

func (s *telegramMediaServices) SubscribeMedia(
	ctx context.Context,
	_ int64,
	username string,
	candidate telegrambot.MediaCandidate,
	bestVersion bool,
) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("订阅存储未就绪")
	}
	owner := firstNonEmpty(username, s.username)
	if owner == "" {
		owner = telegramOwnerUsername(ctx, s.store)
	}
	if owner == "" {
		return "", errors.New("未找到可用的管理员账号")
	}
	cfg := map[string]any{
		"best_version": bestVersion,
	}
	var season *int
	if candidate.Type == "电视剧" {
		v := candidate.Season
		if v <= 0 {
			v = 1
		}
		season = &v
	}
	mediaSource := ""
	mediaID := ""
	if candidate.TMDBID > 0 {
		mediaSource = "themoviedb"
		mediaID = strconv.Itoa(candidate.TMDBID)
	}
	id, err := s.store.CreateSubscription(ctx, database.NewSubscription{
		Username:    owner,
		Name:        candidate.Title,
		MediaType:   candidate.Type,
		Year:        candidate.Year,
		Season:      season,
		MediaSource: mediaSource,
		MediaID:     mediaID,
		State:       subscription.PendingSearch,
		Config:      cfg,
	})
	if err != nil {
		return "", err
	}
	mode := "订阅"
	if bestVersion {
		mode = "洗版订阅"
	}
	return fmt.Sprintf("已添加%s：%s（#%d）", mode, candidate.Title, id), nil
}

func (s *telegramMediaServices) DownloadTorrent(
	ctx context.Context,
	_ int64,
	username string,
	candidate telegrambot.MediaCandidate,
	torrent telegrambot.TorrentCandidate,
	savePath string,
) (string, error) {
	if s == nil || s.submissions == nil || s.store == nil {
		return "", errors.New("下载服务未就绪")
	}
	owner := firstNonEmpty(username, s.username)
	if owner == "" {
		owner = telegramOwnerUsername(ctx, s.store)
	}
	if owner == "" {
		return "", errors.New("未找到可用的管理员账号")
	}
	downloaderID, err := s.defaultDownloaderID(ctx)
	if err != nil {
		return "", err
	}
	key := telegramResourceCacheKey(torrent.Site, torrent.Title, torrent.Enclosure)
	s.mu.RLock()
	cached, ok := s.resources[key]
	s.mu.RUnlock()
	if !ok || cached.siteID <= 0 || cached.resolverKind == "" || cached.resolverVersion <= 0 {
		return "", errors.New("该资源缺少可提交的站点解析上下文，请重新搜索")
	}
	downloadID := firstNonEmpty(cached.resource.DownloadID, torrent.Enclosure)
	if downloadID == "" {
		return "", errors.New("资源下载链接无效")
	}
	candidateKey := fmt.Sprintf("site:%d:resource:%s", cached.siteID, downloadID)
	intent, err := downloader.NewIntent(owner, downloader.Candidate{
		Key:      candidateKey,
		SavePath: strings.TrimSpace(savePath),
	})
	if err != nil {
		return "", err
	}
	plan := database.DownloadIntentPlan{
		IntentID:        intent.ID,
		SiteID:          int64(cached.siteID),
		DownloaderID:    downloaderID,
		ResolverKind:    cached.resolverKind,
		ResolverVersion: cached.resolverVersion,
		ResourceID:      downloadID,
		SavePath:        strings.TrimSpace(savePath),
	}
	titleYear := candidate.Title
	if strings.TrimSpace(candidate.Year) != "" {
		titleYear = fmt.Sprintf("%s (%s)", candidate.Title, strings.TrimSpace(candidate.Year))
	}
	mediaID := ""
	mediaSource := ""
	if candidate.TMDBID > 0 {
		mediaSource = "themoviedb"
		mediaID = strconv.Itoa(candidate.TMDBID)
	}
	successInput := organization.SuccessInput{
		IntentID: intent.ID,
		Username: owner,
		Manual:   true,
		Media: organization.MediaContext{
			Source:    mediaSource,
			MediaID:   mediaID,
			TitleYear: titleYear,
			MediaType: firstNonEmpty(candidate.Type, string(media.TypeMovie)),
		},
	}
	id, err := s.submissions.Submit(ctx, owner, intent, plan, successInput)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已提交下载：%s（任务 %s）", torrent.Title, id.String()[:8]), nil
}

func (s *telegramMediaServices) AutoDownload(
	ctx context.Context,
	userID int64,
	username string,
	candidate telegrambot.MediaCandidate,
	torrents []telegrambot.TorrentCandidate,
	savePath string,
) (string, error) {
	if len(torrents) == 0 {
		return "", errors.New("没有可下载的资源")
	}
	best := torrents[0]
	for _, item := range torrents[1:] {
		if item.Seeders > best.Seeders {
			best = item
		}
	}
	return s.DownloadTorrent(ctx, userID, username, candidate, best, savePath)
}

func (s *telegramMediaServices) ListDownloadDirs(
	ctx context.Context,
	candidate telegrambot.MediaCandidate,
) ([]telegrambot.DownloadDirCandidate, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	var raw json.RawMessage
	found, err := s.store.GetSetting(ctx, "Directories", &raw)
	if err != nil || !found {
		return nil, err
	}
	var dirs []struct {
		Name          string `json:"name"`
		DownloadPath  string `json:"download_path"`
		MediaType     string `json:"media_type"`
		MediaCategory string `json:"media_category"`
		Priority      int    `json:"priority"`
	}
	if err := json.Unmarshal(raw, &dirs); err != nil {
		return nil, err
	}
	matched := make([]telegrambot.DownloadDirCandidate, 0, len(dirs))
	for _, dir := range dirs {
		dlPath := strings.TrimSpace(dir.DownloadPath)
		if dlPath == "" {
			continue
		}
		if dir.MediaType != "" && candidate.Type != "" && dir.MediaType != candidate.Type {
			continue
		}
		matched = append(matched, telegrambot.DownloadDirCandidate{
			Name:          strings.TrimSpace(dir.Name),
			Path:          dlPath,
			MediaType:     dir.MediaType,
			MediaCategory: dir.MediaCategory,
			Priority:      dir.Priority,
		})
	}
	if len(matched) > 1 {
		out := make([]telegrambot.DownloadDirCandidate, 0, len(matched)+1)
		out = append(out, telegrambot.DownloadDirCandidate{
			Name:     "自动匹配目录",
			Priority: -1,
			Auto:     true,
		})
		out = append(out, matched...)
		return out, nil
	}
	return matched, nil
}

func (s *telegramMediaServices) defaultDownloaderID(ctx context.Context) (string, error) {
	downloaders, found, err := s.store.LoadDownloaders(ctx)
	if err != nil {
		return "", err
	}
	if !found || len(downloaders) == 0 {
		return "", errors.New("未配置可用下载器")
	}
	for _, dl := range downloaders {
		if dl.Enabled && dl.Default {
			return dl.ID, nil
		}
	}
	for _, dl := range downloaders {
		if dl.Enabled {
			return dl.ID, nil
		}
	}
	return "", errors.New("没有已启用的下载器")
}

func telegramResourceCacheKey(site, title, enclosure string) string {
	return strings.TrimSpace(site) + "\x00" + strings.TrimSpace(title) + "\x00" + strings.TrimSpace(enclosure)
}

func parseCandidateTMDBID(raw string) int {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(cleaned, "movie:")
	cleaned = strings.TrimPrefix(cleaned, "tv:")
	cleaned = strings.TrimPrefix(cleaned, "tmdb:")
	cleaned = strings.TrimPrefix(cleaned, "themoviedb:")
	id, _ := strconv.Atoi(cleaned)
	return id
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func humanSizeBytes(size int64) string {
	if size <= 0 {
		return ""
	}
	const unit = 1024.0
	value := float64(size)
	for _, suffix := range []string{"B", "KB", "MB", "GB", "TB"} {
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
		value /= unit
	}
	return fmt.Sprintf("%.1f PB", value)
}
