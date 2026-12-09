package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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

const maxAutoDownloadTrackedEpisodes = 5000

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

	// 以下钩子仅在单元测试中按需注入，生产态为 nil 时自动走真实运行时依赖。
	detailFn           func(ctx context.Context, source, id string) (metadata.Media, error)
	existingEpisodesFn func(ctx context.Context, query subscriptionflow.ExistingEpisodesQuery) ([]subscription.Episode, error)
	createSubFn        func(ctx context.Context, input database.NewSubscription) (int64, error)
	downloadOneFn      func(ctx context.Context, userID int64, username string, candidate telegrambot.MediaCandidate, torrent telegrambot.TorrentCandidate, savePath string) (string, error)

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
	if s == nil || (s.mediaServers == nil && s.existingEpisodesFn == nil) {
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
		episodes, err := s.findExistingEpisodes(ctx, subscriptionflow.ExistingEpisodesQuery{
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
	if s.mediaServers == nil {
		return false, "", nil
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
	if s == nil || (s.store == nil && s.createSubFn == nil) {
		return "", errors.New("订阅存储未就绪")
	}
	owner := s.resolveOwner(ctx, username)
	if owner == "" {
		return "", errors.New("未找到可用的管理员账号")
	}
	cfg := map[string]any{
		"best_version": bestVersion,
	}
	s.enrichTelegramSubscriptionArtwork(ctx, candidate, cfg)
	var season *int
	if candidate.Type == "电视剧" {
		v := candidate.Season
		if v <= 0 {
			v = 1
		}
		season = &v
	}
	mediaSource, mediaID, state := telegramSubscriptionIdentity(candidate)
	id, err := s.createSubscription(ctx, database.NewSubscription{
		Username:    owner,
		Name:        candidate.Title,
		MediaType:   candidate.Type,
		Year:        candidate.Year,
		Season:      season,
		MediaSource: mediaSource,
		MediaID:     mediaID,
		State:       state,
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
	owner := s.resolveOwner(ctx, username)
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

// AutoDownload 复刻 V2 `downloadchain.batch_download`（Telegram `download:0`「🤖 自动选择下载」）：
//   - 电影：按做种数降序依次尝试下载，全部失败时自动回退添加电影订阅；
//   - 电视剧：结合 TMDB 当季总集数与媒体库已有集数计算缺失集，优先尝试整季合集（无已存在集时），
//     再按互补集数贪心批量提交多集/单集种子，若仍有剩余未出/未命中集则自动补建带 `note` 的防重订阅。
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

	if candidate.Type != "电视剧" {
		return s.autoDownloadMovie(ctx, userID, username, candidate, torrents, savePath)
	}
	return s.autoDownloadTVSeason(ctx, userID, username, candidate, torrents, savePath)
}

func (s *telegramMediaServices) autoDownloadMovie(
	ctx context.Context,
	userID int64,
	username string,
	candidate telegrambot.MediaCandidate,
	torrents []telegrambot.TorrentCandidate,
	savePath string,
) (string, error) {
	ordered := append([]telegrambot.TorrentCandidate(nil), torrents...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Seeders > ordered[j].Seeders
	})

	var firstErr error
	for _, item := range ordered {
		msg, err := s.downloadOne(ctx, userID, username, candidate, item, savePath)
		if err == nil {
			return msg, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}

	if subID, subErr := s.createFallbackSubscription(ctx, username, candidate, 0, 0, 0, nil, savePath); subErr == nil && subID > 0 {
		return fmt.Sprintf("当前资源下载未成功，已自动添加订阅：%s（#%d）", candidate.Title, subID), nil
	}
	if firstErr != nil {
		return "", firstErr
	}
	return "", errors.New("没有可下载的资源")
}

type parsedTVTorrentCandidate struct {
	torrent  telegrambot.TorrentCandidate
	episodes []int
	tried    bool
}

func (s *telegramMediaServices) autoDownloadTVSeason(
	ctx context.Context,
	userID int64,
	username string,
	candidate telegrambot.MediaCandidate,
	torrents []telegrambot.TorrentCandidate,
	savePath string,
) (string, error) {
	season := candidate.Season
	if season <= 0 {
		season = 1
	}

	totalEpisodes := s.resolveSeasonTotalEpisodes(ctx, candidate.TMDBID, season)
	existingSet := s.resolveExistingSeasonEpisodes(ctx, candidate, season)

	missingSet := make(map[int]struct{})
	if totalEpisodes > 0 {
		for ep := 1; ep <= totalEpisodes; ep++ {
			if _, exists := existingSet[ep]; !exists {
				missingSet[ep] = struct{}{}
			}
		}
		if len(missingSet) == 0 {
			return fmt.Sprintf("%s 第 %d 季共 %d 集媒体库已全部存在，无需重复下载", candidate.Title, season, totalEpisodes), nil
		}
	}

	var packs []parsedTVTorrentCandidate
	var episodeCands []parsedTVTorrentCandidate
	for _, t := range torrents {
		parsed := media.Parse(t.Title, media.Options{})
		if parsed.BeginSeason > 0 && !intSliceContains(parsed.SeasonList(), season) {
			continue
		}
		eps, err := parsed.EpisodeList()
		if err != nil {
			continue
		}
		if len(eps) == 0 {
			packs = append(packs, parsedTVTorrentCandidate{torrent: t})
		} else {
			episodeCands = append(episodeCands, parsedTVTorrentCandidate{torrent: t, episodes: eps})
		}
	}
	sort.SliceStable(packs, func(i, j int) bool {
		return packs[i].torrent.Seeders > packs[j].torrent.Seeders
	})

	var (
		downloadedTitles []string
		lastDownloadMsg  string
		firstDownloadErr error
		coveredSet       = make(map[int]struct{})
		fullPackGrabbed  bool
	)

	// 第一阶段：若当前季媒体库尚无任何单集，优先尝试高做种整季合集包。
	if len(existingSet) == 0 && len(packs) > 0 {
		for idx := range packs {
			packs[idx].tried = true
			msg, err := s.downloadOne(ctx, userID, username, candidate, packs[idx].torrent, savePath)
			if err != nil {
				if firstDownloadErr == nil {
					firstDownloadErr = err
				}
				continue
			}
			downloadedTitles = append(downloadedTitles, packs[idx].torrent.Title)
			lastDownloadMsg = msg
			fullPackGrabbed = true
			for ep := 1; ep <= totalEpisodes; ep++ {
				coveredSet[ep] = struct{}{}
			}
			clear(missingSet)
			break
		}
	}

	// 第二阶段：贪心互补挑选多集/单集种子，覆盖缺失集且尽量避免重复覆盖。
	if !fullPackGrabbed && (totalEpisodes == 0 || len(missingSet) > 0) {
		for {
			bestIdx := -1
			bestOverlap := 0
			bestMinEp := 0
			bestNewNeeded := 0
			bestSeeders := -1

			for idx := range episodeCands {
				if episodeCands[idx].tried {
					continue
				}
				newNeeded, overlap, minEp := scoreEpisodeCandidate(episodeCands[idx].episodes, totalEpisodes, existingSet, coveredSet, missingSet)
				if newNeeded <= 0 {
					continue
				}
				if isBetterEpisodeCandidate(
					bestIdx,
					overlap, minEp, newNeeded, episodeCands[idx].torrent.Seeders,
					bestOverlap, bestMinEp, bestNewNeeded, bestSeeders,
				) {
					bestIdx = idx
					bestOverlap = overlap
					bestMinEp = minEp
					bestNewNeeded = newNeeded
					bestSeeders = episodeCands[idx].torrent.Seeders
				}
			}

			if bestIdx < 0 {
				break
			}

			episodeCands[bestIdx].tried = true
			msg, err := s.downloadOne(ctx, userID, username, candidate, episodeCands[bestIdx].torrent, savePath)
			if err != nil {
				if firstDownloadErr == nil {
					firstDownloadErr = err
				}
				continue
			}
			downloadedTitles = append(downloadedTitles, episodeCands[bestIdx].torrent.Title)
			lastDownloadMsg = msg
			for _, ep := range episodeCands[bestIdx].episodes {
				if ep >= 1 && ep <= maxAutoDownloadTrackedEpisodes {
					coveredSet[ep] = struct{}{}
					delete(missingSet, ep)
				}
			}
			if totalEpisodes > 0 && len(missingSet) == 0 {
				break
			}
		}
	}

	// 兜底：若媒体库已有部分集导致跳过了第一阶段，但站点仅有整季合集而无任何可用分集，尝试整季合集避免落空。
	if !fullPackGrabbed && len(downloadedTitles) == 0 && len(packs) > 0 {
		for idx := range packs {
			if packs[idx].tried {
				continue
			}
			packs[idx].tried = true
			msg, err := s.downloadOne(ctx, userID, username, candidate, packs[idx].torrent, savePath)
			if err != nil {
				if firstDownloadErr == nil {
					firstDownloadErr = err
				}
				continue
			}
			downloadedTitles = append(downloadedTitles, packs[idx].torrent.Title)
			lastDownloadMsg = msg
			fullPackGrabbed = true
			for ep := 1; ep <= totalEpisodes; ep++ {
				coveredSet[ep] = struct{}{}
			}
			clear(missingSet)
			break
		}
	}

	needFallbackSub := !fullPackGrabbed && ((totalEpisodes > 0 && len(missingSet) > 0) || len(downloadedTitles) == 0)
	var fallbackSubID int64
	if needFallbackSub {
		noteEpisodes := sortedIntSetUnion(existingSet, coveredSet)
		subID, subErr := s.createFallbackSubscription(
			ctx, username, candidate, season, totalEpisodes, len(missingSet), noteEpisodes, savePath,
		)
		if subErr == nil && subID > 0 {
			fallbackSubID = subID
		}
	}

	if len(downloadedTitles) > 0 {
		if fallbackSubID > 0 {
			return fmt.Sprintf(
				"已自动择优提交 %d 个下载任务（覆盖 %d 集），剩余 %d 集已自动添加补全订阅：%s 第 %d 季（#%d）",
				len(downloadedTitles), len(coveredSet), len(missingSet), candidate.Title, season, fallbackSubID,
			), nil
		}
		if len(downloadedTitles) == 1 && lastDownloadMsg != "" {
			return lastDownloadMsg, nil
		}
		return fmt.Sprintf(
			"已自动互补提交 %d 个下载任务（共覆盖 %d 集）：%s",
			len(downloadedTitles), len(coveredSet), strings.Join(downloadedTitles, "、"),
		), nil
	}

	if fallbackSubID > 0 {
		return fmt.Sprintf(
			"当前暂无匹配的缺失剧集资源可下载，已自动添加订阅：%s 第 %d 季（#%d）",
			candidate.Title, season, fallbackSubID,
		), nil
	}
	if firstDownloadErr != nil {
		return "", firstDownloadErr
	}
	return "", errors.New("未找到匹配当前季缺失剧集的可下载资源")
}

func scoreEpisodeCandidate(
	episodes []int,
	totalEpisodes int,
	existingSet map[int]struct{},
	coveredSet map[int]struct{},
	missingSet map[int]struct{},
) (newNeeded int, overlap int, minNewEp int) {
	seenInTorrent := make(map[int]struct{}, len(episodes))
	for _, ep := range episodes {
		if ep < 1 || ep > maxAutoDownloadTrackedEpisodes {
			continue
		}
		if _, dup := seenInTorrent[ep]; dup {
			continue
		}
		seenInTorrent[ep] = struct{}{}

		_, inExisting := existingSet[ep]
		_, inCovered := coveredSet[ep]
		if inExisting || inCovered {
			overlap++
			continue
		}
		needed := true
		if totalEpisodes > 0 {
			_, needed = missingSet[ep]
		}
		if needed {
			newNeeded++
			if minNewEp == 0 || ep < minNewEp {
				minNewEp = ep
			}
		}
	}
	return newNeeded, overlap, minNewEp
}

func isBetterEpisodeCandidate(
	currentBestIdx int,
	overlap, minNewEp, newNeeded, seeders int,
	bestOverlap, bestMinNewEp, bestNewNeeded, bestSeeders int,
) bool {
	if currentBestIdx < 0 {
		return true
	}
	// 1. 优先选零重叠互补种子；
	// 2. 在零重叠候选内从最早缺失集依次向右推进，避免中间留洞导致后续被迫重复下载重叠分集；
	// 3. 起点相同时优先单次覆盖集数更多、重叠更少、做种数更高的种子。
	candZeroOverlap := overlap == 0
	bestZeroOverlap := bestOverlap == 0
	if candZeroOverlap != bestZeroOverlap {
		return candZeroOverlap
	}
	if candZeroOverlap && minNewEp != bestMinNewEp {
		return minNewEp < bestMinNewEp
	}
	if newNeeded != bestNewNeeded {
		return newNeeded > bestNewNeeded
	}
	if overlap != bestOverlap {
		return overlap < bestOverlap
	}
	if minNewEp != bestMinNewEp {
		return minNewEp < bestMinNewEp
	}
	return seeders > bestSeeders
}

func (s *telegramMediaServices) resolveSeasonTotalEpisodes(ctx context.Context, tmdbID, season int) int {
	if s == nil || tmdbID <= 0 {
		return 0
	}
	var (
		detail metadata.Media
		err    error
	)
	if s.detailFn != nil {
		detail, err = s.detailFn(ctx, "themoviedb", "tv:"+strconv.Itoa(tmdbID))
	} else if s.metadata != nil {
		detail, err = s.metadata.Detail(ctx, "themoviedb", "tv:"+strconv.Itoa(tmdbID))
	} else {
		return 0
	}
	if err != nil {
		return 0
	}
	for _, si := range detail.SeasonInfo {
		if si.SeasonNumber == season && si.EpisodeCount > 0 {
			if si.EpisodeCount > maxAutoDownloadTrackedEpisodes {
				return maxAutoDownloadTrackedEpisodes
			}
			return si.EpisodeCount
		}
	}
	if len(detail.SeasonInfo) == 0 && season == 1 && detail.NumberOfSeasons <= 1 && detail.NumberOfEpisodes > 0 {
		if detail.NumberOfEpisodes > maxAutoDownloadTrackedEpisodes {
			return maxAutoDownloadTrackedEpisodes
		}
		return detail.NumberOfEpisodes
	}
	return 0
}

func (s *telegramMediaServices) resolveExistingSeasonEpisodes(
	ctx context.Context,
	candidate telegrambot.MediaCandidate,
	season int,
) map[int]struct{} {
	out := make(map[int]struct{})
	if s == nil {
		return out
	}
	mediaSource := ""
	mediaID := ""
	if candidate.TMDBID > 0 {
		mediaSource = "themoviedb"
		mediaID = strconv.Itoa(candidate.TMDBID)
	}
	episodes, err := s.findExistingEpisodes(ctx, subscriptionflow.ExistingEpisodesQuery{
		Title:       candidate.Title,
		Year:        strings.TrimSpace(candidate.Year),
		MediaSource: mediaSource,
		MediaID:     mediaID,
	})
	if err != nil {
		return out
	}
	for _, ep := range episodes {
		if ep.Season == season && ep.Episode >= 1 && ep.Episode <= maxAutoDownloadTrackedEpisodes {
			out[ep.Episode] = struct{}{}
		}
	}
	return out
}

func (s *telegramMediaServices) findExistingEpisodes(
	ctx context.Context,
	query subscriptionflow.ExistingEpisodesQuery,
) ([]subscription.Episode, error) {
	if s.existingEpisodesFn != nil {
		return s.existingEpisodesFn(ctx, query)
	}
	if s.mediaServers == nil {
		return nil, nil
	}
	return s.mediaServers.FindExistingEpisodes(ctx, query)
}

func (s *telegramMediaServices) downloadOne(
	ctx context.Context,
	userID int64,
	username string,
	candidate telegrambot.MediaCandidate,
	torrent telegrambot.TorrentCandidate,
	savePath string,
) (string, error) {
	if s != nil && s.downloadOneFn != nil {
		return s.downloadOneFn(ctx, userID, username, candidate, torrent, savePath)
	}
	return s.DownloadTorrent(ctx, userID, username, candidate, torrent, savePath)
}

func (s *telegramMediaServices) createFallbackSubscription(
	ctx context.Context,
	username string,
	candidate telegrambot.MediaCandidate,
	season int,
	totalEpisodes int,
	lackEpisodes int,
	noteEpisodes []int,
	savePath string,
) (int64, error) {
	if s == nil || (s.store == nil && s.createSubFn == nil) {
		return 0, errors.New("订阅存储未就绪")
	}
	owner := s.resolveOwner(ctx, username)
	if owner == "" {
		return 0, errors.New("未找到可用的管理员账号")
	}
	cfg := map[string]any{
		"best_version": false,
	}
	if totalEpisodes > 0 {
		cfg["total_episode"] = totalEpisodes
		cfg["lack_episode"] = lackEpisodes
	}
	if len(noteEpisodes) > 0 {
		cfg["note"] = noteEpisodes
	}
	if trimmedPath := strings.TrimSpace(savePath); trimmedPath != "" {
		cfg["save_path"] = trimmedPath
	}
	s.enrichTelegramSubscriptionArtwork(ctx, candidate, cfg)

	var seasonPtr *int
	if candidate.Type == "电视剧" {
		v := season
		if v <= 0 {
			v = 1
		}
		seasonPtr = &v
	}
	mediaSource, mediaID, state := telegramSubscriptionIdentity(candidate)
	return s.createSubscription(ctx, database.NewSubscription{
		Username:    owner,
		Name:        candidate.Title,
		MediaType:   candidate.Type,
		Year:        candidate.Year,
		Season:      seasonPtr,
		MediaSource: mediaSource,
		MediaID:     mediaID,
		State:       state,
		Config:      cfg,
	})
}

func (s *telegramMediaServices) createSubscription(ctx context.Context, input database.NewSubscription) (int64, error) {
	if s.createSubFn != nil {
		return s.createSubFn(ctx, input)
	}
	if s.store == nil {
		return 0, errors.New("订阅存储未就绪")
	}
	return s.store.CreateSubscription(ctx, input)
}

func (s *telegramMediaServices) enrichTelegramSubscriptionArtwork(
	ctx context.Context,
	candidate telegrambot.MediaCandidate,
	cfg map[string]any,
) {
	if s == nil || cfg == nil || candidate.TMDBID <= 0 {
		return
	}
	prefix := "movie:"
	if candidate.Type == "电视剧" {
		prefix = "tv:"
	}
	detailID := prefix + strconv.Itoa(candidate.TMDBID)
	var (
		detail metadata.Media
		err    error
	)
	if s.detailFn != nil {
		detail, err = s.detailFn(ctx, "themoviedb", detailID)
	} else if s.metadata != nil {
		detail, err = s.metadata.Detail(ctx, "themoviedb", detailID)
	} else {
		return
	}
	if err != nil {
		return
	}
	if strings.TrimSpace(detail.PosterURL) != "" {
		cfg["poster"] = strings.TrimSpace(detail.PosterURL)
	}
	if strings.TrimSpace(detail.BackdropURL) != "" {
		cfg["backdrop"] = strings.TrimSpace(detail.BackdropURL)
	}
	if strings.TrimSpace(detail.Overview) != "" {
		cfg["description"] = strings.TrimSpace(detail.Overview)
	}
	if detail.VoteAverage > 0 {
		cfg["vote"] = detail.VoteAverage
	}
}

func (s *telegramMediaServices) resolveOwner(ctx context.Context, username string) string {
	owner := firstNonEmpty(username, s.username)
	if owner == "" && s.store != nil {
		owner = telegramOwnerUsername(ctx, s.store)
	}
	return owner
}

func telegramSubscriptionIdentity(candidate telegrambot.MediaCandidate) (string, string, subscription.State) {
	if candidate.TMDBID > 0 {
		return "themoviedb", strconv.Itoa(candidate.TMDBID), subscription.PendingSearch
	}
	return "", "", subscription.PendingIdentification
}

func intSliceContains(list []int, target int) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func sortedIntSetUnion(sets ...map[int]struct{}) []int {
	merged := make(map[int]struct{})
	for _, set := range sets {
		for v := range set {
			merged[v] = struct{}{}
		}
	}
	if len(merged) == 0 {
		return nil
	}
	out := make([]int, 0, len(merged))
	for v := range merged {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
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
