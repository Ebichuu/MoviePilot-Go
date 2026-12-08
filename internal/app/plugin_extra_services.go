package app

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

// pluginExtraDeps 汇总「站点数据统计」与「自动订阅助手」等富能力内置插件所需的真实运行时依赖。
type pluginExtraDeps struct {
	Store           *database.Store
	Discover        *metadata.Discover
	MediaServers    *mediaServerRuntime
	JobManager      *jobs.Manager
	Notifier        notification.Sender
	DefaultUsername string
	Logger          *slog.Logger
}

func attachExtraPluginServices(services *pluginengine.Services, deps pluginExtraDeps) {
	if services == nil {
		return
	}
	if deps.Store != nil {
		snapshotFn := func(ctx context.Context, days int) (pluginengine.SiteStatisticSummary, error) {
			return buildSiteStatisticSummary(ctx, deps.Store, days)
		}
		services.SiteStatisticSnapshot = snapshotFn
		services.SiteStatistic = func(ctx context.Context, in pluginengine.RunInput) (pluginengine.Result, error) {
			days := pluginConfigInt(in.Config, "days")
			if days <= 0 {
				days = 7
			}
			enqueuedRefresh := false
			if deps.JobManager != nil {
				if err := deps.JobManager.EnqueueSiteUserDataRefresh(ctx); err != nil {
					if deps.Logger != nil {
						deps.Logger.Warn("站点数据统计入队刷新失败", "error", err)
					}
				} else {
					enqueuedRefresh = true
				}
			}
			summary, err := snapshotFn(ctx, days)
			if err != nil {
				return pluginengine.Result{}, err
			}
			if in.Data != nil {
				_ = in.Data.Set(ctx, pluginengine.PluginSiteStatistic, "summary", summary)
			}
			if notify, _ := in.Config["notify"].(bool); notify && deps.Notifier != nil {
				text := fmt.Sprintf("活跃站点：%d / %d\n总上传：%s（近%d天 +%s）\n总下载：%s（近%d天 +%s）\n总做种：%s（%.0f 个）\n总魔力：%.1f",
					summary.ActiveSiteCount, summary.SiteCount,
					humanBytes(summary.TotalUploadBytes), summary.Days, humanBytes(summary.DeltaUploadBytes),
					humanBytes(summary.TotalDownloadBytes), summary.Days, humanBytes(summary.DeltaDownloadBytes),
					humanBytes(summary.TotalSeedingSize), summary.TotalSeeding, summary.TotalBonus,
				)
				_ = deps.Notifier.Send(ctx, notification.Message{
					Type:  notification.TypeSiteMessage,
					Title: "站点数据统计汇总",
					Text:  text,
				})
			}
			msg := fmt.Sprintf("已汇总 %d 个站点（总上传 %s，总下载 %s）",
				summary.SiteCount, humanBytes(summary.TotalUploadBytes), humanBytes(summary.TotalDownloadBytes))
			if enqueuedRefresh {
				msg += "，并已入队后台最新数据刷新"
			}
			return pluginengine.Result{
				Message: msg,
				Details: map[string]any{
					"site_count":       summary.SiteCount,
					"active_sites":     summary.ActiveSiteCount,
					"total_upload":     summary.TotalUploadBytes,
					"total_download":   summary.TotalDownloadBytes,
					"enqueued_refresh": enqueuedRefresh,
				},
			}, nil
		}
	}

	if deps.Store != nil && deps.Discover != nil {
		services.AutoSubscribe = func(ctx context.Context, in pluginengine.RunInput) (pluginengine.Result, error) {
			return runAutoSubscribe(ctx, deps, in)
		}
	}
}

type siteDailyBaseline struct {
	Upload    float64 `json:"upload"`
	Download  float64 `json:"download"`
	FirstTime string  `json:"first_time"`
}

const siteDailyBaselinesSettingKey = "PluginData:site_statistic:daily_baselines"

func buildSiteStatisticSummary(ctx context.Context, store *database.Store, days int) (pluginengine.SiteStatisticSummary, error) {
	if days <= 0 {
		days = 7
	}
	sites, err := store.ListSites(ctx)
	if err != nil {
		return pluginengine.SiteStatisticSummary{}, err
	}
	latestRows, err := store.LatestSiteUserData(ctx)
	if err != nil {
		return pluginengine.SiteStatisticSummary{}, err
	}
	statRows, _ := store.ListSiteStatistics(ctx)

	baselines := map[string]siteDailyBaseline{}
	_, _ = store.GetSetting(ctx, siteDailyBaselinesSettingKey, &baselines)
	if baselines == nil {
		baselines = map[string]siteDailyBaseline{}
	}
	baselinesChanged := false

	latestByDomain := make(map[string]database.SiteUserData, len(latestRows))
	for _, row := range latestRows {
		latestByDomain[strings.ToLower(strings.TrimSpace(row.Domain))] = row
	}
	statByDomain := make(map[string]database.SiteStatistic, len(statRows))
	for _, st := range statRows {
		statByDomain[strings.ToLower(strings.TrimSpace(st.Domain))] = st
	}

	todayDay := time.Now().Format("2006-01-02")
	cutoffDay := time.Now().AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	keepBaselineCutoff := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
	summary := pluginengine.SiteStatisticSummary{
		Days:      days,
		SiteCount: len(sites),
		Sites:     make([]pluginengine.SiteStatisticRow, 0, len(sites)),
	}

	type dayAgg struct {
		uploadDelta   float64
		downloadDelta float64
		totalUpload   float64
		totalDownload float64
		sites         map[string]struct{}
	}
	dailyMap := map[string]*dayAgg{}
	getDayAgg := func(day string) *dayAgg {
		agg, ok := dailyMap[day]
		if !ok {
			agg = &dayAgg{sites: map[string]struct{}{}}
			dailyMap[day] = agg
		}
		return agg
	}

	var latestTimestamp string
	for _, site := range sites {
		domainKey := strings.ToLower(strings.TrimSpace(site.Domain))
		row := pluginengine.SiteStatisticRow{
			SiteID: site.ID,
			Name:   site.Name,
			Domain: site.Domain,
		}
		if ud, ok := latestByDomain[domainKey]; ok {
			summary.ActiveSiteCount++
			if ud.Username != nil {
				row.Username = *ud.Username
			}
			if ud.UserLevel != nil {
				row.UserLevel = *ud.UserLevel
			}
			if ud.Upload != nil {
				row.UploadBytes = *ud.Upload
			}
			if ud.Download != nil {
				row.DownloadBytes = *ud.Download
			}
			if ud.Ratio != nil {
				row.Ratio = *ud.Ratio
			} else if row.DownloadBytes > 0 {
				row.Ratio = row.UploadBytes / row.DownloadBytes
			}
			if ud.Seeding != nil {
				row.Seeding = *ud.Seeding
			}
			if ud.SeedingSize != nil {
				row.SeedingSize = *ud.SeedingSize
			}
			if ud.Leeching != nil {
				row.Leeching = *ud.Leeching
			}
			if ud.Bonus != nil {
				row.Bonus = *ud.Bonus
			}
			if ud.ErrMsg != nil {
				row.ErrMsg = *ud.ErrMsg
			}
			if ud.UpdatedDay != "" {
				row.UpdatedAt = strings.TrimSpace(ud.UpdatedDay + " " + ud.UpdatedTime)
				if row.UpdatedAt > latestTimestamp {
					latestTimestamp = row.UpdatedAt
				}
				baseKey := domainKey + "|" + ud.UpdatedDay
				if _, exists := baselines[baseKey]; !exists {
					baselines[baseKey] = siteDailyBaseline{
						Upload:    row.UploadBytes,
						Download:  row.DownloadBytes,
						FirstTime: ud.UpdatedTime,
					}
					baselinesChanged = true
				}
			}

			history, histErr := store.SiteUserDataByDomain(ctx, ud.Domain, "")
			if histErr != nil || len(history) == 0 {
				history = []database.SiteUserData{ud}
			}
			sort.Slice(history, func(i, j int) bool {
				return history[i].UpdatedDay < history[j].UpdatedDay
			})

			// 逐日计算当日增量：若存在前一日收盘快照则与前一日对比；否则与当日首次采集基线对比（首日刷新也能实时看见增量）。
			for i, item := range history {
				if item.UpdatedDay == "" {
					continue
				}
				up := ptrFloat(item.Upload)
				dn := ptrFloat(item.Download)
				var dayUpDelta, dayDnDelta float64
				if i > 0 {
					prevUp := ptrFloat(history[i-1].Upload)
					prevDn := ptrFloat(history[i-1].Download)
					if up > prevUp {
						dayUpDelta = up - prevUp
					}
					if dn > prevDn {
						dayDnDelta = dn - prevDn
					}
				} else if base, hasBase := baselines[domainKey+"|"+item.UpdatedDay]; hasBase {
					if up > base.Upload {
						dayUpDelta = up - base.Upload
					}
					if dn > base.Download {
						dayDnDelta = dn - base.Download
					}
				}
				if item.UpdatedDay == todayDay || (i == len(history)-1 && ud.UpdatedDay == item.UpdatedDay) {
					row.TodayUploadDelta = dayUpDelta
					row.TodayDownloadDelta = dayDnDelta
				}
				if item.UpdatedDay >= cutoffDay {
					agg := getDayAgg(item.UpdatedDay)
					agg.uploadDelta += dayUpDelta
					agg.downloadDelta += dayDnDelta
					agg.totalUpload += up
					agg.totalDownload += dn
					agg.sites[domainKey] = struct{}{}
					row.DeltaUpload += dayUpDelta
					row.DeltaDownload += dayDnDelta
				}
			}
		}
		if st, ok := statByDomain[domainKey]; ok {
			row.SuccessCount = st.Success
			row.FailCount = st.Fail
			row.AvgSeconds = st.Seconds
		}

		summary.TotalUploadBytes += row.UploadBytes
		summary.TotalDownloadBytes += row.DownloadBytes
		summary.TotalSeeding += row.Seeding
		summary.TotalSeedingSize += row.SeedingSize
		summary.TotalBonus += row.Bonus
		summary.TodayUploadDelta += row.TodayUploadDelta
		summary.TodayDownloadDelta += row.TodayDownloadDelta
		summary.DeltaUploadBytes += row.DeltaUpload
		summary.DeltaDownloadBytes += row.DeltaDownload
		summary.Sites = append(summary.Sites, row)
	}

	if baselinesChanged {
		for k := range baselines {
			if idx := strings.LastIndex(k, "|"); idx > 0 && k[idx+1:] < keepBaselineCutoff {
				delete(baselines, k)
			}
		}
		_ = store.SetSetting(ctx, siteDailyBaselinesSettingKey, baselines, false)
	}

	if len(dailyMap) > 0 {
		dates := make([]string, 0, len(dailyMap))
		for day := range dailyMap {
			dates = append(dates, day)
		}
		sort.Strings(dates)
		summary.DailyTrend = make([]pluginengine.SiteDailyDelta, 0, len(dates))
		for _, day := range dates {
			agg := dailyMap[day]
			summary.DailyTrend = append(summary.DailyTrend, pluginengine.SiteDailyDelta{
				Date:               day,
				UploadDeltaBytes:   agg.uploadDelta,
				DownloadDeltaBytes: agg.downloadDelta,
				TotalUploadBytes:   agg.totalUpload,
				TotalDownloadBytes: agg.totalDownload,
				SiteCount:          len(agg.sites),
			})
		}
	}

	if summary.TotalDownloadBytes > 0 {
		summary.AverageRatio = summary.TotalUploadBytes / summary.TotalDownloadBytes
	}
	summary.UpdatedAt = latestTimestamp
	return summary, nil
}

func ptrFloat(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func runAutoSubscribe(ctx context.Context, deps pluginExtraDeps, in pluginengine.RunInput) (pluginengine.Result, error) {
	source, _ := in.Config["source"].(string)
	if strings.TrimSpace(source) == "" {
		source = "douban_hot"
	}
	mediaTypeFilter, _ := in.Config["media_type"].(string)
	if strings.TrimSpace(mediaTypeFilter) == "" {
		mediaTypeFilter = "all"
	}
	minRating := pluginConfigFloat(in.Config, "min_rating", 7.5)
	minYear := pluginConfigInt(in.Config, "min_year")
	maxAdd := pluginConfigInt(in.Config, "max_add")
	if maxAdd <= 0 {
		maxAdd = 5
	}
	dryRun, _ := in.Config["dry_run"].(bool)
	includeKeywords := pluginConfigList(in.Config, "include_keywords")
	excludeKeywords := pluginConfigList(in.Config, "exclude_keywords")

	candidates, err := fetchAutoSubscribeCandidates(ctx, deps.Discover, source)
	if err != nil {
		return pluginengine.Result{}, fmt.Errorf("拉取榜单(%s)失败: %w", source, err)
	}

	username := strings.TrimSpace(deps.DefaultUsername)
	if username == "" {
		username = "admin"
	}
	existingSubs, err := deps.Store.ListSubscriptions(ctx, "", true)
	if err != nil {
		return pluginengine.Result{}, fmt.Errorf("查询现有订阅失败: %w", err)
	}
	existingKeys := make(map[string]struct{}, len(existingSubs)*2)
	for _, sub := range existingSubs {
		if sub.MediaSource != "" && sub.MediaID != "" {
			existingKeys[strings.ToLower(sub.MediaSource+":"+sub.MediaID)] = struct{}{}
		}
		if name := strings.ToLower(strings.TrimSpace(sub.Name)); name != "" {
			existingKeys["title:"+name+":"+strings.TrimSpace(sub.Year)] = struct{}{}
		}
	}
	for _, mtype := range []string{"电影", "电视剧"} {
		if completed, compErr := deps.Store.ListCompletedSubscriptionsByType(ctx, "", true, mtype, 1, 200); compErr == nil {
			for _, sub := range completed {
				if sub.MediaSource != "" && sub.MediaID != "" {
					existingKeys[strings.ToLower(sub.MediaSource+":"+sub.MediaID)] = struct{}{}
				}
				if name := strings.ToLower(strings.TrimSpace(sub.Name)); name != "" {
					existingKeys["title:"+name+":"+strings.TrimSpace(sub.Year)] = struct{}{}
				}
			}
		}
	}

	report := pluginengine.AutoSubscribeReport{
		Source:    source,
		MediaType: mediaTypeFilter,
		MinRating: minRating,
		MinYear:   minYear,
		DryRun:    dryRun,
		Scanned:   len(candidates),
		RanAt:     time.Now().Format("2006-01-02 15:04:05"),
		Items:     make([]pluginengine.AutoSubscribeItem, 0, min(len(candidates), 30)),
	}

	addedTitles := make([]string, 0, maxAdd)
	for _, cand := range candidates {
		title := strings.TrimSpace(cand.Title)
		if title == "" {
			continue
		}
		mtype := normalizePluginMediaType(cand.Type)
		yearStr := ""
		if cand.Year > 0 {
			yearStr = strconv.Itoa(cand.Year)
		}
		mediaSource := normalizePluginMediaSource(cand.Source)
		mediaID := strings.TrimSpace(cand.ID)
		if mediaSource == "themoviedb" && strings.TrimSpace(cand.TMDBID) != "" {
			mediaID = strings.TrimSpace(cand.TMDBID)
		}

		// 1. 规则过滤
		if mediaTypeFilter != "all" && mtype != mediaTypeFilter {
			report.SkippedFilter++
			continue
		}
		if minRating > 0 && cand.VoteAverage < minRating {
			report.SkippedFilter++
			continue
		}
		if minYear > 0 && cand.Year > 0 && cand.Year < minYear {
			report.SkippedFilter++
			continue
		}
		searchText := strings.ToLower(title + " " + cand.OriginalTitle + " " + cand.Overview)
		if len(includeKeywords) > 0 && !containsAnyKeyword(searchText, includeKeywords) {
			report.SkippedFilter++
			continue
		}
		if len(excludeKeywords) > 0 && containsAnyKeyword(searchText, excludeKeywords) {
			report.SkippedFilter++
			continue
		}

		report.Matched++
		item := pluginengine.AutoSubscribeItem{
			Title:       title,
			Year:        yearStr,
			MediaType:   mtype,
			Rating:      math.Round(cand.VoteAverage*10) / 10,
			MediaSource: mediaSource,
			MediaID:     mediaID,
		}

		// 2. 已订阅去重
		idKey := strings.ToLower(mediaSource + ":" + mediaID)
		titleKey := "title:" + strings.ToLower(title) + ":" + yearStr
		if _, dup := existingKeys[idKey]; dup {
			report.SkippedExisting++
			item.Status = "exists_subscribe"
			item.Reason = "已在订阅列表或订阅历史中"
			report.Items = append(report.Items, item)
			continue
		}
		if _, dup := existingKeys[titleKey]; dup {
			report.SkippedExisting++
			item.Status = "exists_subscribe"
			item.Reason = "同片名与年份已存在订阅"
			report.Items = append(report.Items, item)
			continue
		}

		// 3. 媒体库已入库去重
		if deps.MediaServers != nil {
			tmdbInt, _ := strconv.ParseInt(mediaID, 10, 64)
			if mediaSource != "themoviedb" {
				tmdbInt = 0
			}
			if _, exists, lookupErr := deps.MediaServers.FindLocalMediaServerItem(ctx, httpapi.LocalMediaExistsQuery{
				TMDBID: tmdbInt,
				Title:  title,
				Year:   yearStr,
				Type:   mtype,
			}); lookupErr == nil && exists {
				report.SkippedExisting++
				item.Status = "exists_library"
				item.Reason = "媒体服务器中已入库"
				report.Items = append(report.Items, item)
				continue
			}
		}

		// 4. 达到本轮新增上限
		if len(addedTitles) >= maxAdd {
			item.Status = "filtered"
			item.Reason = fmt.Sprintf("超过单次上限(%d)，留待下轮", maxAdd)
			report.Items = append(report.Items, item)
			continue
		}

		if dryRun {
			addedTitles = append(addedTitles, title)
			item.Status = "dry_run"
			item.Reason = "符合全部规则（演练模式未写入订阅）"
			report.Items = append(report.Items, item)
			continue
		}

		// 5. 正式创建订阅
		var seasonPtr *int
		if mtype == "电视剧" {
			s := 1
			seasonPtr = &s
		}
		subID, createErr := deps.Store.CreateSubscription(ctx, database.NewSubscription{
			Username:    username,
			Name:        title,
			MediaType:   mtype,
			Year:        yearStr,
			Season:      seasonPtr,
			MediaSource: mediaSource,
			MediaID:     mediaID,
			State:       subscription.PendingSearch,
			Config: map[string]any{
				"source_plugin": pluginengine.PluginAutoSubscribe,
			},
		})
		if createErr != nil {
			item.Status = "filtered"
			item.Reason = "创建订阅失败：" + createErr.Error()
			report.Items = append(report.Items, item)
			continue
		}
		existingKeys[idKey] = struct{}{}
		existingKeys[titleKey] = struct{}{}
		report.Added++
		addedTitles = append(addedTitles, title)
		item.Status = "added"
		item.Reason = fmt.Sprintf("已自动创建订阅 #%d", subID)
		report.Items = append(report.Items, item)
	}

	if report.Added > 0 && deps.JobManager != nil {
		_ = deps.JobManager.EnqueueSubscriptionSearchSweep(ctx)
	}
	if in.Data != nil {
		_ = in.Data.Set(ctx, pluginengine.PluginAutoSubscribe, "last_report", report)
	}
	if notify, _ := in.Config["notify"].(bool); notify && report.Added > 0 && deps.Notifier != nil {
		_ = deps.Notifier.Send(ctx, notification.Message{
			Type:  notification.TypeSubscribe,
			Title: fmt.Sprintf("自动订阅助手新增 %d 条订阅", report.Added),
			Text:  fmt.Sprintf("榜单：%s\n新增：%s", source, strings.Join(addedTitles, "、")),
		})
	}

	msg := fmt.Sprintf("扫描 %d 条，命中 %d 条，新增订阅 %d 条，去重跳过 %d 条",
		report.Scanned, report.Matched, report.Added, report.SkippedExisting)
	if dryRun {
		msg = fmt.Sprintf("演练预览：扫描 %d 条，命中 %d 条（拟新增 %d 条，去重跳过 %d 条）",
			report.Scanned, report.Matched, len(addedTitles), report.SkippedExisting)
	}
	return pluginengine.Result{
		Message: msg,
		Details: map[string]any{
			"source":           source,
			"dry_run":          dryRun,
			"scanned":          report.Scanned,
			"matched":          report.Matched,
			"added":            report.Added,
			"skipped_existing": report.SkippedExisting,
		},
	}, nil
}

func fetchAutoSubscribeCandidates(ctx context.Context, discover *metadata.Discover, source string) ([]metadata.Media, error) {
	switch source {
	case "douban_showing":
		return discover.DoubanCollection(ctx, "movie_showing", 1, 30)
	case "douban_movie_top250":
		return discover.DoubanCollection(ctx, "movie_top250", 1, 30)
	case "tmdb_trending":
		return discover.TMDBTrending(ctx, 1)
	case "tmdb_movies":
		return discover.TMDBDiscover(ctx, "movie", metadata.TMDBListQuery{Page: 1})
	case "tmdb_tvs":
		return discover.TMDBDiscover(ctx, "tv", metadata.TMDBListQuery{Page: 1})
	default: // douban_hot
		movies, errM := discover.DoubanCollection(ctx, "movie_hot", 1, 20)
		tvs, errT := discover.DoubanCollection(ctx, "tv_hot", 1, 20)
		if errM != nil && errT != nil {
			return nil, errM
		}
		out := make([]metadata.Media, 0, len(movies)+len(tvs))
		out = append(out, movies...)
		out = append(out, tvs...)
		return out, nil
	}
}

func normalizePluginMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "series", "show", "电视剧":
		return "电视剧"
	default:
		return "电影"
	}
}

func normalizePluginMediaSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tmdb", "themoviedb":
		return "themoviedb"
	case "douban":
		return "douban"
	case "bangumi":
		return "bangumi"
	case "anilist":
		return "anilist"
	default:
		return "douban"
	}
}

func containsAnyKeyword(haystack string, keywords []string) bool {
	for _, kw := range keywords {
		if kw != "" && strings.Contains(haystack, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

func pluginConfigFloat(config pluginengine.Config, key string, fallback float64) float64 {
	if config == nil {
		return fallback
	}
	switch v := config[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	default:
		return fallback
	}
}

func humanBytes(bytes float64) string {
	if bytes <= 0 || math.IsNaN(bytes) || math.IsInf(bytes, 0) {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	v := bytes
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", v)
	}
	return fmt.Sprintf("%.2f %s", v, units[i])
}

// startAutoSubscribeTicker 在后台按插件配置的 interval_hours 定期执行「自动订阅助手」（仅当插件已安装且启用时运行）。
func startAutoSubscribeTicker(ctx context.Context, registry *pluginengine.Registry, logger *slog.Logger) {
	if registry == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		var lastRun time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				snap, err := registry.Get(pluginengine.PluginAutoSubscribe)
				if err != nil || !snap.Installed || !snap.Enabled {
					continue
				}
				hours := pluginConfigInt(snap.Config, "interval_hours")
				if hours <= 0 {
					hours = 12
				}
				interval := time.Duration(hours) * time.Hour
				if !lastRun.IsZero() && now.Sub(lastRun) < interval {
					continue
				}
				runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				res, runErr := registry.Run(runCtx, pluginengine.PluginAutoSubscribe, pluginengine.ActionRun, nil)
				cancel()
				lastRun = now
				if runErr != nil {
					if logger != nil {
						logger.Warn("自动订阅助手周期扫描失败", "error", runErr)
					}
				} else if logger != nil {
					logger.Info("自动订阅助手周期扫描完成", "message", res.Message)
				}
			}
		}
	}()
}

// triggerPluginRunOnce 在用户保存配置时勾选「立即运行一次」后，异步执行一次插件主动作并自动复位 run_once=false。
func triggerPluginRunOnce(registry *pluginengine.Registry, id string, config pluginengine.Config, logger *slog.Logger) {
	if registry == nil {
		return
	}
	runOnce, _ := config["run_once"].(bool)
	if !runOnce {
		return
	}
	// 先复位 run_once=false，避免递归触发并让表单下次打开时默认关闭。
	resetCfg := make(map[string]any, len(config))
	for k, v := range config {
		resetCfg[k] = v
	}
	resetCfg["run_once"] = false
	go func() {
		runCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = registry.UpdateConfig(runCtx, id, resetCfg)
		res, err := registry.Run(runCtx, id, pluginengine.ActionRun, nil)
		if err != nil {
			if logger != nil {
				logger.Warn("插件立即运行失败", "plugin", id, "error", err)
			}
			return
		}
		if logger != nil {
			logger.Info("插件立即运行完成", "plugin", id, "message", res.Message)
		}
	}()
}
