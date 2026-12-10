package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

// SubscribeRSSSite describes one RSS site to refresh.
type SubscribeRSSSite struct {
	ID       int
	Name     string
	Domain   string
	BaseURL  string
	RSSPath  string
	Priority int
	Cookie   string
	UA       string
}

// SubscribeRSSRecord represents a persisted Subscribe record mirrored from V2.
type SubscribeRSSRecord struct {
	ID              int64       `json:"id"`
	Name            string      `json:"name"`
	Year            string      `json:"year"`
	Type            string      `json:"type"` // 电影 / 电视剧
	TMDBID          int         `json:"tmdbid"`
	IMDBID          string      `json:"imdbid"`
	Season          int         `json:"season"`
	TotalEpisode    int         `json:"total_episode"`
	StartEpisode    int         `json:"start_episode"`
	LackEpisode     int         `json:"lack_episode"`
	State           string      `json:"state"` // N / R / P / S
	BestVersion     int         `json:"best_version"`
	CurrentPriority *int        `json:"current_priority"`
	EpisodePriority map[int]int `json:"episode_priority"`
	Note            []int       `json:"note"`
	Sites           []int       `json:"sites"`
	FilterGroups    []string    `json:"filter_groups"`
	Include         string      `json:"include"`
	Exclude         string      `json:"exclude"`
	Quality         string      `json:"quality"`
	Resolution      string      `json:"resolution"`
	Effect          string      `json:"effect"`
	SavePath        string      `json:"save_path"`
	Downloader      string      `json:"downloader"`
	Username        string      `json:"username"`
	ExistEpisodes   []int       `json:"exist_episodes"` // optional pre-existing media server episodes
	Aliases         []string    `json:"aliases"`
	MediaCategory   string      `json:"media_category"`
	OriginalLang    string      `json:"original_language"`
	Deleted         bool        `json:"deleted"`
}

// SubscribeRSSConfig configures global RSS/filter/priority rules for SubscribeRSSRunner.
type SubscribeRSSConfig struct {
	RssSites                []int
	FilterRuleGroups        []subscription.V2FilterRuleGroup
	CustomFilterRules       []subscription.V2CustomFilterRule
	SubscribeFilterGroups   []string
	BestVersionFilterGroups []string
	PriorityRules           []string
	SiteUploads             map[string]float64
	TorrentTag              string
	DefaultSavePath         string
	AllowPrivateHosts       bool
}

// SubscribeRSSStore abstracts persisted Subscribe records and RSS cache for SubscribeRSSRunner.
type SubscribeRSSStore interface {
	ListSubscribes(ctx context.Context) ([]SubscribeRSSRecord, error)
	UpdateSubscribe(ctx context.Context, rec SubscribeRSSRecord) error
	DeleteSubscribe(ctx context.Context, id int64) error
	GetRSSCache(ctx context.Context, domain string) ([]indexer.Resource, error)
	SaveRSSCache(ctx context.Context, domain string, items []indexer.Resource) error
}

// SubscribeRSSDownloadEvent records one torrent pushed during refresh/match.
type SubscribeRSSDownloadEvent struct {
	SubscribeID int64  `json:"subscribe_id"`
	Title       string `json:"title"`
	DownloadURL string `json:"download_url"`
	SiteID      int    `json:"site_id"`
	PriOrder    int    `json:"pri_order"`
}

// SubscribeRSSReport summarizes one Refresh() pass.
type SubscribeRSSReport struct {
	RefreshedSiteIDs []int                       `json:"refreshed_site_ids"`
	MatchedSubIDs    []int64                     `json:"matched_sub_ids"`
	SkippedSubIDs    []int64                     `json:"skipped_sub_ids"`
	Downloads        []SubscribeRSSDownloadEvent `json:"downloads"`
}

// SubscribeRSSRunner mirrors V2 SubscribeChain.refresh + TorrentsChain.refresh + SubscribeChain.match.
type SubscribeRSSRunner struct {
	store      SubscribeRSSStore
	downloader DownloadTransferClient
	sites      []SubscribeRSSSite
	cfg        SubscribeRSSConfig
	httpClient *http.Client
	now        func() time.Time
}

// NewSubscribeRSSRunner constructs a V2-parity subscribe refresh & RSS runner.
func NewSubscribeRSSRunner(
	store SubscribeRSSStore,
	dl DownloadTransferClient,
	sites []SubscribeRSSSite,
	cfg SubscribeRSSConfig,
) (*SubscribeRSSRunner, error) {
	if store == nil || dl == nil {
		return nil, errors.New("订阅刷新执行器依赖不完整")
	}
	if strings.TrimSpace(cfg.TorrentTag) == "" {
		cfg.TorrentTag = DefaultTorrentTag
	}
	return &SubscribeRSSRunner{
		store:      store,
		downloader: dl,
		sites:      append([]SubscribeRSSSite(nil), sites...),
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		now:        time.Now,
	}, nil
}

// Refresh executes one full V2 SubscribeChain.refresh() cycle:
//  1. Computes subscribed sites from active ("R" / "P") subscriptions; skips if none;
//  2. Fetches RSS XML feeds for those sites via indexer.DeclarativeAdapter, deduplicating
//     against persisted per-domain RSS cache by (title + description) signature;
//  3. Matches each active ("R" / "P") subscription against cached resources using
//     internal/subscription (MatchV2DownloadCandidates, FilterV2Candidates, SortV2Candidates,
//     SelectV2TVCandidates, MovieUpgradeAllowed, MovieBestVersionComplete);
//  4. Pushes winning torrents to qBittorrent (downloading .torrent bytes when HTTP URL)
//     and updates Subscribe state (lack_episode, state, note, current_priority, episode_priority)
//     or finishes/deletes completed subscriptions!
func (r *SubscribeRSSRunner) Refresh(ctx context.Context) (SubscribeRSSReport, error) {
	var report SubscribeRSSReport
	if ctx == nil {
		ctx = context.Background()
	}

	subs, err := r.store.ListSubscribes(ctx)
	if err != nil {
		return report, err
	}
	if len(subs) == 0 {
		return report, nil
	}

	activeSubs := make([]SubscribeRSSRecord, 0, len(subs))
	for _, sub := range subs {
		if sub.Deleted {
			continue
		}
		// V2 SubscribeChain.get_states_for_search('R') returns ['R', 'P'] (skips 'N' and 'S'!)
		if isSubscribeRSSState(sub.State) {
			activeSubs = append(activeSubs, sub)
		} else {
			report.SkippedSubIDs = append(report.SkippedSubIDs, sub.ID)
		}
	}

	// Determine sites to refresh (mirroring V2 get_subscribed_sites)
	targetSiteIDs := r.subscribedSiteIDs(activeSubs)
	selectedSites := r.selectSites(targetSiteIDs)
	for _, site := range selectedSites {
		report.RefreshedSiteIDs = append(report.RefreshedSiteIDs, site.ID)
	}
	sort.Ints(report.RefreshedSiteIDs)

	// Fetch RSS XML feeds and update per-domain cache (mirroring V2 TorrentsChain.refresh)
	torrentsByDomain := make(map[string][]indexer.Resource, len(selectedSites))
	idxHTTP, err := indexer.NewHTTPClient(4, 15*time.Second, 8<<20)
	if err != nil {
		return report, err
	}
	if r.cfg.AllowPrivateHosts {
		idxHTTP.SetAllowPrivateHosts(true)
	}
	for _, site := range selectedSites {
		cached, _ := r.store.GetRSSCache(ctx, site.Domain)
		seenSig := make(map[string]struct{}, len(cached))
		for _, item := range cached {
			seenSig[item.Title+item.Description] = struct{}{}
		}

		adapter, aErr := indexer.NewAdapterFromConfig(idxHTTP, site.ID, site.Name, site.BaseURL, "declarative", map[string]any{
			"id":         site.ID,
			"name":       site.Name,
			"base_url":   site.BaseURL,
			"format":     "rss",
			"rss_path":   site.RSSPath,
			"cookie":     site.Cookie,
			"user_agent": site.UA,
		})
		if aErr != nil {
			torrentsByDomain[site.Domain] = cached
			continue
		}
		fetcher, ok := adapter.(indexer.RSSFetcher)
		if !ok {
			torrentsByDomain[site.Domain] = cached
			continue
		}
		resp, fErr := fetcher.FetchRSS(ctx, indexer.RSSRequest{Limit: 200})
		if fErr == nil && !resp.NotModified {
			fresh := make([]indexer.Resource, 0, len(resp.Items))
			for _, it := range resp.Items {
				res := it.Resource
				if strings.TrimSpace(res.DownloadURL) == "" {
					continue
				}
				res.SiteID = site.ID
				res.Site = site.Name
				res.SiteOrder = site.Priority
				fresh = append(fresh, res)
			}
			// Sort descending by PublishedAt (mirroring V2 torrents.sort(key=pubdate, reverse=True))
			sort.SliceStable(fresh, func(i, j int) bool {
				return fresh[i].PublishedAt.After(fresh[j].PublishedAt)
			})
			if len(fresh) > 50 {
				fresh = fresh[:50]
			}
			for _, res := range fresh {
				sig := res.Title + res.Description
				if _, dup := seenSig[sig]; dup {
					continue
				}
				seenSig[sig] = struct{}{}
				cached = append(cached, res)
			}
			if len(cached) > 100 {
				cached = cached[len(cached)-100:]
			}
			_ = r.store.SaveRSSCache(ctx, site.Domain, cached)
		}
		torrentsByDomain[site.Domain] = cached
	}

	// Match each active subscription (mirroring V2 SubscribeChain.match)
	siteByID := make(map[int]SubscribeRSSSite, len(r.sites))
	for _, s := range r.sites {
		siteByID[s.ID] = s
	}

	for _, sub := range activeSubs {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		matched, downloads, err := r.matchOneSubscribe(ctx, sub, torrentsByDomain, siteByID)
		if err != nil {
			return report, err
		}
		if matched {
			report.MatchedSubIDs = append(report.MatchedSubIDs, sub.ID)
		} else {
			report.SkippedSubIDs = append(report.SkippedSubIDs, sub.ID)
		}
		report.Downloads = append(report.Downloads, downloads...)
	}

	sort.Slice(report.MatchedSubIDs, func(i, j int) bool { return report.MatchedSubIDs[i] < report.MatchedSubIDs[j] })
	sort.Slice(report.SkippedSubIDs, func(i, j int) bool { return report.SkippedSubIDs[i] < report.SkippedSubIDs[j] })
	return report, nil
}

func isSubscribeRSSState(state string) bool {
	s := strings.ToUpper(strings.TrimSpace(state))
	return s == "R" || s == "P"
}

func (r *SubscribeRSSRunner) subSites(sub SubscribeRSSRecord) []int {
	defaultSites := r.cfg.RssSites
	if len(sub.Sites) == 0 {
		return defaultSites
	}
	if len(defaultSites) == 0 {
		return sub.Sites
	}
	defSet := make(map[int]struct{}, len(defaultSites))
	for _, id := range defaultSites {
		defSet[id] = struct{}{}
	}
	inter := make([]int, 0, len(sub.Sites))
	for _, id := range sub.Sites {
		if _, ok := defSet[id]; ok {
			inter = append(inter, id)
		}
	}
	if len(inter) > 0 {
		return inter
	}
	return defaultSites
}

func (r *SubscribeRSSRunner) subscribedSiteIDs(activeSubs []SubscribeRSSRecord) []int {
	if len(activeSubs) == 0 {
		return nil
	}
	seen := make(map[int]struct{})
	var ids []int
	for _, sub := range activeSubs {
		for _, id := range r.subSites(sub) {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (r *SubscribeRSSRunner) selectSites(targetSiteIDs []int) []SubscribeRSSSite {
	if len(targetSiteIDs) == 0 {
		return append([]SubscribeRSSSite(nil), r.sites...)
	}
	want := make(map[int]struct{}, len(targetSiteIDs))
	for _, id := range targetSiteIDs {
		want[id] = struct{}{}
	}
	var out []SubscribeRSSSite
	for _, s := range r.sites {
		if _, ok := want[s.ID]; ok {
			out = append(out, s)
		}
	}
	return out
}

func (r *SubscribeRSSRunner) matchOneSubscribe(
	ctx context.Context,
	sub SubscribeRSSRecord,
	torrentsByDomain map[string][]indexer.Resource,
	siteByID map[int]SubscribeRSSSite,
) (bool, []SubscribeRSSDownloadEvent, error) {
	isTV := strings.EqualFold(strings.TrimSpace(sub.Type), "tv") || strings.TrimSpace(sub.Type) == "电视剧"
	mediaType := media.TypeMovie
	if isTV {
		mediaType = media.TypeTV
	}

	// Pre-check missing episodes for non-best-version TV subscriptions (mirroring V2 check_and_handle_existing_media).
	var missingEpisodes []subscription.Episode
	startEp := sub.StartEpisode
	if startEp <= 0 {
		startEp = 1
	}
	seasonNum := sub.Season
	if isTV && seasonNum <= 0 {
		seasonNum = 1
	}

	if isTV {
		existingSet := make(map[int]struct{}, len(sub.Note)+len(sub.ExistEpisodes))
		for _, ep := range sub.Note {
			existingSet[ep] = struct{}{}
		}
		for _, ep := range sub.ExistEpisodes {
			existingSet[ep] = struct{}{}
		}
		if sub.BestVersion == 0 && sub.TotalEpisode > 0 {
			for ep := startEp; ep <= sub.TotalEpisode; ep++ {
				if _, ok := existingSet[ep]; !ok {
					missingEpisodes = append(missingEpisodes, subscription.Episode{Season: seasonNum, Episode: ep})
				}
			}
			// If nothing is missing anymore, complete and remove subscription (V2 finish_subscribe_or_not)
			if len(missingEpisodes) == 0 {
				sub.LackEpisode = 0
				sub.Deleted = true
				_ = r.store.DeleteSubscribe(ctx, sub.ID)
				return false, nil, nil
			}
		} else if sub.BestVersion != 0 && sub.TotalEpisode > 0 {
			for ep := startEp; ep <= sub.TotalEpisode; ep++ {
				if sub.EpisodePriority[ep] != 100 {
					missingEpisodes = append(missingEpisodes, subscription.Episode{Season: seasonNum, Episode: ep})
				}
			}
			if len(missingEpisodes) == 0 {
				sub.LackEpisode = 0
				sub.Deleted = true
				_ = r.store.DeleteSubscribe(ctx, sub.ID)
				return false, nil, nil
			}
		}
	} else {
		// Movie with best_version already at priority 100 -> already complete!
		if subscription.MovieBestVersionComplete(sub.BestVersion != 0, sub.CurrentPriority) {
			sub.Deleted = true
			_ = r.store.DeleteSubscribe(ctx, sub.ID)
			return false, nil, nil
		}
	}

	// Gather resources from allowed sites
	allowedSiteIDs := r.subSites(sub)
	allowedSet := make(map[int]struct{}, len(allowedSiteIDs))
	for _, id := range allowedSiteIDs {
		allowedSet[id] = struct{}{}
	}
	var resources []indexer.Resource
	domains := make([]string, 0, len(torrentsByDomain))
	for dom := range torrentsByDomain {
		domains = append(domains, dom)
	}
	sort.Strings(domains)
	for _, dom := range domains {
		for _, res := range torrentsByDomain[dom] {
			if len(allowedSet) > 0 {
				if _, ok := allowedSet[res.SiteID]; !ok {
					continue
				}
			}
			resources = append(resources, res)
		}
	}

	query := subscription.Query{
		Title:           sub.Name,
		Aliases:         sub.Aliases,
		Year:            sub.Year,
		MediaType:       mediaType,
		IMDBID:          sub.IMDBID,
		MissingEpisodes: missingEpisodes,
		SiteIDs:         allowedSiteIDs,
		Quality:         sub.Quality,
		Resolution:      sub.Resolution,
		Effect:          sub.Effect,
		Limit:           subscription.MaxCandidateLimit,
	}
	if isTV {
		s := seasonNum
		query.Season = &s
	}
	if strings.TrimSpace(sub.Include) != "" {
		query.Include = []string{strings.TrimSpace(sub.Include)}
	}
	if strings.TrimSpace(sub.Exclude) != "" {
		query.Exclude = []string{strings.TrimSpace(sub.Exclude)}
	}

	candidates, err := subscription.MatchV2DownloadCandidates(query, resources)
	if err != nil {
		return false, nil, nil
	}
	// V2 RSS rejects multi-season TV torrents
	if isTV {
		filtered := candidates[:0]
		for _, c := range candidates {
			if len(c.Parsed.SeasonList()) > 1 {
				continue
			}
			filtered = append(filtered, c)
		}
		candidates = filtered
	}

	// Apply V2 filter rule groups (SubscribeFilterRuleGroups / BestVersionFilterRuleGroups)
	ruleGroupNames := sub.FilterGroups
	if len(ruleGroupNames) == 0 {
		if sub.BestVersion != 0 {
			ruleGroupNames = r.cfg.BestVersionFilterGroups
		} else {
			ruleGroupNames = r.cfg.SubscribeFilterGroups
		}
	}
	if len(ruleGroupNames) > 0 && len(r.cfg.FilterRuleGroups) > 0 {
		candidates, err = subscription.FilterV2Candidates(
			candidates,
			ruleGroupNames,
			r.cfg.FilterRuleGroups,
			r.cfg.CustomFilterRules,
			subscription.V2FilterMedia{
				MediaType:        string(mediaType),
				Category:         sub.MediaCategory,
				OriginalLanguage: sub.OriginalLang,
			},
			r.now().UTC(),
		)
		if err != nil {
			return false, nil, nil
		}
	} else if sub.BestVersion != 0 {
		candidates = subscription.ScoreDefaultBestVersionCandidates(
			candidates,
			subscription.V2FilterMedia{
				MediaType:        string(mediaType),
				Category:         sub.MediaCategory,
				OriginalLanguage: sub.OriginalLang,
			},
			r.now().UTC(),
		)
	}

	// Filter best-version priority upgrades for movies
	if !isTV && sub.BestVersion != 0 {
		upgradable := candidates[:0]
		for _, c := range candidates {
			if subscription.MovieUpgradeAllowed(true, sub.CurrentPriority, c.Resource.PriOrder) {
				upgradable = append(upgradable, c)
			}
		}
		candidates = upgradable
	}

	// Fill MediaTitle for deterministic V2 sorting
	for i := range candidates {
		if strings.TrimSpace(candidates[i].MediaTitle) == "" {
			candidates[i].MediaTitle = sub.Name
		}
	}
	candidates = subscription.SortV2Candidates(candidates, r.cfg.PriorityRules, r.cfg.SiteUploads)

	if len(candidates) == 0 {
		// Still update lack_episode if changed
		if isTV {
			sub.LackEpisode = len(missingEpisodes)
			_ = r.store.UpdateSubscribe(ctx, sub)
		}
		return false, nil, nil
	}

	var downloads []SubscribeRSSDownloadEvent
	if !isTV {
		// Movie: pick the top sorted candidate and push to qBittorrent
		best := candidates[0]
		if err := r.pushCandidateToDownloader(ctx, sub, best); err != nil {
			return false, nil, err
		}
		downloads = append(downloads, SubscribeRSSDownloadEvent{
			SubscribeID: sub.ID,
			Title:       best.Resource.Title,
			DownloadURL: best.Resource.DownloadURL,
			SiteID:      best.Resource.SiteID,
			PriOrder:    best.Resource.PriOrder,
		})
		if sub.BestVersion != 0 {
			pri := best.Resource.PriOrder
			sub.CurrentPriority = &pri
			// Mirror V2 SubscribeChain.__update_subscribe_note (app/chain/subscribe.py:2471-2482):
			// Movies record [1] in subscribe.note once downloaded.
			hasOne := false
			for _, n := range sub.Note {
				if n == 1 {
					hasOne = true
					break
				}
			}
			if !hasOne {
				sub.Note = append(sub.Note, 1)
				sort.Ints(sub.Note)
			}
			if subscription.MovieBestVersionComplete(true, sub.CurrentPriority) {
				sub.Deleted = true
				_ = r.store.DeleteSubscribe(ctx, sub.ID)
			} else {
				_ = r.store.UpdateSubscribe(ctx, sub)
			}
		} else {
			// Normal movie subscription completes immediately upon download!
			sub.Deleted = true
			_ = r.store.DeleteSubscribe(ctx, sub.ID)
		}
		return true, downloads, nil
	}

	// TV: use V2 greedy episode selection (SelectV2TVCandidates)
	byKey := make(map[string]subscription.Candidate, len(candidates))
	tvCands := make([]subscription.V2TVCandidate, 0, len(candidates))
	for _, c := range candidates {
		vc, vcErr := subscription.NewV2TVCandidate(c)
		if vcErr != nil {
			continue
		}
		byKey[vc.Key] = c
		tvCands = append(tvCands, vc)
	}

	need := subscription.V2TVSeasonNeed{
		Season:          seasonNum,
		MissingEpisodes: missingEpisodes,
		TotalEpisodes:   sub.TotalEpisode,
		FullSeason:      len(sub.Note) == 0 && len(sub.ExistEpisodes) == 0 && sub.TotalEpisode > 0 && len(missingEpisodes) == sub.TotalEpisode-startEp+1,
	}

	downloadedEps := make(map[int]int)
	selRes, selErr := subscription.SelectV2TVCandidates(
		ctx,
		subscription.V2TVSelectionRequest{
			SubscriptionState: sub.State,
			Seasons:           []subscription.V2TVSeasonNeed{need},
			Candidates:        tvCands,
		},
		func(_ context.Context, _ subscription.V2TVCandidate) (subscription.V2TVEpisodeProjection, error) {
			// Without torrent-file unpack inspection, return empty projection so full-season pack
			// falls back cleanly to declared episodes.
			return subscription.V2TVEpisodeProjection{}, nil
		},
		func(attemptCtx context.Context, attempt subscription.V2TVCandidateAttempt) (subscription.V2TVCandidateAttemptResult, error) {
			cand := byKey[attempt.Candidate.Key]
			if err := r.pushCandidateToDownloader(attemptCtx, sub, cand); err != nil {
				return subscription.V2TVCandidateAttemptResult{}, err
			}
			downloads = append(downloads, SubscribeRSSDownloadEvent{
				SubscribeID: sub.ID,
				Title:       cand.Resource.Title,
				DownloadURL: cand.Resource.DownloadURL,
				SiteID:      cand.Resource.SiteID,
				PriOrder:    cand.Resource.PriOrder,
			})
			for _, ep := range attempt.ExpectedCoverage {
				if cand.Resource.PriOrder > downloadedEps[ep.Episode] {
					downloadedEps[ep.Episode] = cand.Resource.PriOrder
				} else if _, exists := downloadedEps[ep.Episode]; !exists {
					downloadedEps[ep.Episode] = cand.Resource.PriOrder
				}
			}
			return subscription.V2TVCandidateAttemptResult{
				HashAcquired:    true,
				CoveredEpisodes: attempt.ExpectedCoverage,
			}, nil
		},
	)
	if selErr != nil {
		return false, downloads, selErr
	}

	if len(downloads) == 0 {
		sub.LackEpisode = len(missingEpisodes)
		_ = r.store.UpdateSubscribe(ctx, sub)
		return false, nil, nil
	}

	// Merge downloaded episodes into sub.Note and sub.EpisodePriority (mirroring V2 SubscribeChain)
	noteSet := make(map[int]struct{}, len(sub.Note)+len(downloadedEps))
	for _, ep := range sub.Note {
		noteSet[ep] = struct{}{}
	}
	if sub.EpisodePriority == nil {
		sub.EpisodePriority = make(map[int]int)
	}
	for ep, pri := range downloadedEps {
		noteSet[ep] = struct{}{}
		if pri > 0 && pri > sub.EpisodePriority[ep] {
			sub.EpisodePriority[ep] = pri
		}
	}
	newNote := make([]int, 0, len(noteSet))
	for ep := range noteSet {
		newNote = append(newNote, ep)
	}
	sort.Ints(newNote)
	sub.Note = newNote
	sub.LackEpisode = len(selRes.RemainingEpisodes)

	if len(selRes.RemainingEpisodes) == 0 && sub.BestVersion == 0 {
		// All episodes satisfied for normal TV subscription -> finish/delete subscription
		sub.Deleted = true
		_ = r.store.DeleteSubscribe(ctx, sub.ID)
	} else {
		_ = r.store.UpdateSubscribe(ctx, sub)
	}

	return true, downloads, nil
}

func (r *SubscribeRSSRunner) pushCandidateToDownloader(
	ctx context.Context,
	sub SubscribeRSSRecord,
	cand subscription.Candidate,
) error {
	dlURL := strings.TrimSpace(cand.Resource.DownloadURL)
	if dlURL == "" {
		return errors.New("缺少种子下载链接")
	}
	savePath := strings.TrimSpace(sub.SavePath)
	if savePath == "" {
		savePath = r.cfg.DefaultSavePath
	}

	addReq := QBittorrentAddRequest{
		SavePath: savePath,
		Tags:     r.cfg.TorrentTag,
	}
	if strings.HasPrefix(strings.ToLower(dlURL), "magnet:") {
		addReq.URLs = dlURL
	} else {
		// Download .torrent content just like V2 DownloadChain.download_torrent -> Qbittorrent.add_torrent(content=bytes)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
		if err != nil {
			return err
		}
		resp, err := r.httpClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if readErr == nil && len(data) > 0 {
				addReq.TorrentBytes = data
				addReq.TorrentName = "candidate.torrent"
			} else {
				addReq.URLs = dlURL
			}
		} else {
			addReq.URLs = dlURL
		}
	}
	return r.downloader.AddTorrent(ctx, addReq)
}
