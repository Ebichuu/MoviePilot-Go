package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

// pluginExtraDeps 汇总「站点数据统计 (SiteStatistic v1.9.7)」与「自动订阅助手 (AutomaticSubscriptionAssistant v0.2.14)」所需的运行时依赖。
type pluginExtraDeps struct {
	Store           *database.Store
	SiteService     *siteservice.DefaultService
	Discover        *metadata.Discover
	Metadata        *metadata.Coordinator
	MediaServers    *mediaServerRuntime
	JobManager      *jobs.Manager
	Notifier        notification.Sender
	DefaultUsername string
	ProxyHost       string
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
			summary, err := snapshotFn(ctx, 7)
			if err != nil {
				return pluginengine.Result{}, err
			}
			if in.Data != nil {
				_ = in.Data.Set(ctx, pluginengine.PluginSiteStatistic, "summary", summary)
			}
			msg := fmt.Sprintf("已汇总 %d 个站点（总上传 %s，总下载 %s）",
				summary.ActiveSiteCount, humanBytes(summary.TotalUploadBytes), humanBytes(summary.TotalDownloadBytes))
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
		services.SiteStatisticNotify = func(ctx context.Context, in pluginengine.EventInput) error {
			return sendSiteStatisticNotification(ctx, deps, in, snapshotFn)
		}
		services.SiteRefreshByDomain = func(ctx context.Context, domain string) (map[string]any, error) {
			if deps.JobManager != nil {
				if err := deps.JobManager.EnqueueSiteUserDataRefresh(ctx); err != nil {
					return nil, err
				}
			}
			return map[string]any{
				"success": true,
				"message": fmt.Sprintf("站点 %s 刷新任务已提交", domain),
			}, nil
		}
	}

	if deps.Store != nil {
		asa := newASARuntime(deps)
		services.AutoSubscribe = func(ctx context.Context, in pluginengine.RunInput) (pluginengine.Result, error) {
			return asa.runAllEnabled(ctx, in.Data)
		}
		services.AutoSubscribeHandler = asa.handleAPI
	}
}

type siteDailyBaseline struct {
	Upload    float64 `json:"upload"`
	Download  float64 `json:"download"`
	FirstTime string  `json:"first_time"`
}

const siteDailyBaselinesSettingKey = "PluginData:site_statistic:daily_baselines"

// buildSiteStatisticSummary 1:1 复刻原版 SiteStatistic v1.9.7 __get_data + 增量/PB精度检测，
// 并在首日尚无前日快照时回退使用当日首次采集基线，确保首日产生新上传后也能实时展示增量。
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

	keepBaselineCutoff := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
	summary := pluginengine.SiteStatisticSummary{
		Days:      days,
		SiteCount: len(sites),
		Sites:     make([]pluginengine.SiteStatisticRow, 0, len(sites)),
	}

	latestDaysSet := map[string]struct{}{}
	var latestTimestamp string

	for _, site := range sites {
		if !site.Enabled {
			continue
		}
		domainKey := strings.ToLower(strings.TrimSpace(site.Domain))
		ud, ok := latestByDomain[domainKey]
		if !ok {
			continue
		}
		summary.ActiveSiteCount++
		row := pluginengine.SiteStatisticRow{
			SiteID:        site.ID,
			Name:          site.Name,
			Domain:        site.Domain,
			UpdatedDay:    ud.UpdatedDay,
			UploadBytes:   ptrFloat(ud.Upload),
			DownloadBytes: ptrFloat(ud.Download),
			Seeding:       ptrFloat(ud.Seeding),
			SeedingSize:   ptrFloat(ud.SeedingSize),
			Leeching:      ptrFloat(ud.Leeching),
			Bonus:         ptrFloat(ud.Bonus),
		}
		if ud.Username != nil {
			row.Username = *ud.Username
		}
		if ud.UserLevel != nil {
			row.UserLevel = *ud.UserLevel
		}
		if ud.Ratio != nil {
			row.Ratio = *ud.Ratio
		} else if row.DownloadBytes > 0 {
			row.Ratio = row.UploadBytes / row.DownloadBytes
		}
		if ud.ErrMsg != nil {
			row.ErrMsg = *ud.ErrMsg
		}
		if ud.UpdatedDay != "" {
			latestDaysSet[ud.UpdatedDay] = struct{}{}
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

		// 查找前 1~7 天内最近一条无报错的日快照（严格对齐原版 SiteStatistic.__get_data）。
		history, histErr := store.SiteUserDataByDomain(ctx, ud.Domain, "")
		if histErr == nil && len(history) > 0 {
			sort.Slice(history, func(i, j int) bool {
				return history[i].UpdatedDay < history[j].UpdatedDay
			})
			var prev *database.SiteUserData
			if curTime, parseErr := time.Parse("2006-01-02", ud.UpdatedDay); parseErr == nil {
				earliest := curTime.AddDate(0, 0, -7).Format("2006-01-02")
				for i := len(history) - 1; i >= 0; i-- {
					cand := history[i]
					if cand.UpdatedDay >= ud.UpdatedDay || cand.UpdatedDay < earliest {
						continue
					}
					if cand.ErrMsg != nil && strings.TrimSpace(*cand.ErrMsg) != "" {
						continue
					}
					prev = &history[i]
					break
				}
			}

			if prev != nil {
				row.PrevDay = prev.UpdatedDay
				prevUp := ptrFloat(prev.Upload)
				prevDn := ptrFloat(prev.Download)
				// 原版 v1.9.7：上传与下载各自独立校验历史基线 > 0，互不阻断。
				if prevUp > 0 {
					row.HasUploadDelta = true
					row.TodayUploadDelta = math.Max(0, row.UploadBytes-prevUp)
					if row.ErrMsg == "" && pluginengine.IsSiteTrafficPBApproximate(prevUp, row.UploadBytes) {
						row.UploadApproximate = true
						summary.UploadApproximate = true
					}
				}
				if prevDn > 0 {
					row.HasDownloadDelta = true
					row.TodayDownloadDelta = math.Max(0, row.DownloadBytes-prevDn)
					if row.ErrMsg == "" && pluginengine.IsSiteTrafficPBApproximate(prevDn, row.DownloadBytes) {
						row.DownloadApproximate = true
						summary.DownloadApproximate = true
					}
				}
			} else if base, hasBase := baselines[domainKey+"|"+ud.UpdatedDay]; hasBase {
				// 首日尚无昨日记录时，若当日多次刷新产生增量，按今日首次采集基线展示真实增量。
				if base.Upload > 0 && row.UploadBytes > base.Upload {
					row.HasUploadDelta = true
					row.TodayUploadDelta = row.UploadBytes - base.Upload
				}
				if base.Download > 0 && row.DownloadBytes > base.Download {
					row.HasDownloadDelta = true
					row.TodayDownloadDelta = row.DownloadBytes - base.Download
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
		summary.DeltaUploadBytes += row.TodayUploadDelta
		summary.DeltaDownloadBytes += row.TodayDownloadDelta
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

	sort.SliceStable(summary.Sites, func(i, j int) bool {
		return summary.Sites[i].UploadBytes > summary.Sites[j].UploadBytes
	})
	if len(latestDaysSet) == 1 {
		for d := range latestDaysSet {
			summary.TodayLabel = d
		}
	} else if len(latestDaysSet) > 1 {
		summary.TodayLabel = "各站点最近更新日"
	} else {
		summary.TodayLabel = time.Now().Format("2006-01-02")
	}
	if summary.TotalDownloadBytes > 0 {
		summary.AverageRatio = summary.TotalUploadBytes / summary.TotalDownloadBytes
	}
	summary.UpdatedAt = latestTimestamp
	return summary, nil
}

// sendSiteStatisticNotification 1:1 复刻原版 SiteStatistic.send_msg：
// 按 notify_type（inc / all）拼接站点统计消息，使用 SHA-256 指纹去重避免同日重复推送。
func sendSiteStatisticNotification(
	ctx context.Context,
	deps pluginExtraDeps,
	in pluginengine.EventInput,
	snapshotFn pluginengine.SiteStatisticProvider,
) error {
	if deps.Notifier == nil || snapshotFn == nil {
		return nil
	}
	notifyType, _ := in.Config["notify_type"].(string)
	if notifyType != "inc" && notifyType != "all" {
		return nil
	}
	summary, err := snapshotFn(ctx, 7)
	if err != nil || len(summary.Sites) == 0 {
		return err
	}
	todayDate := time.Now().Format("2006-01-02")
	type msgEntry struct {
		sortVal float64
		text    string
	}
	var entries []msgEntry
	totalUp, totalDn := 0.0, 0.0
	for _, row := range summary.Sites {
		up, dn := row.UploadBytes, row.DownloadBytes
		if notifyType == "inc" {
			if !row.HasUploadDelta && !row.HasDownloadDelta {
				continue
			}
			up, dn = row.TodayUploadDelta, row.TodayDownloadDelta
		}
		if up <= 0 && dn <= 0 && !row.UploadApproximate && !row.DownloadApproximate {
			continue
		}
		totalUp += up
		totalDn += dn
		dateSuffix := ""
		if row.UpdatedDay != "" && row.UpdatedDay != todayDate {
			dateSuffix = "（" + row.UpdatedDay + "）"
		}
		entries = append(entries, msgEntry{
			sortVal: up,
			text: fmt.Sprintf("【%s】%s\n上传量：%s\n下载量：%s\n————————————",
				row.Name, dateSuffix, humanBytes(up), humanBytes(dn)),
		})
	}
	if len(entries) == 0 {
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].sortVal > entries[j].sortVal })
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines, fmt.Sprintf("【汇总】\n总上传：%s\n总下载：%s\n————————————", humanBytes(totalUp), humanBytes(totalDn)))
	for _, e := range entries {
		lines = append(lines, e.text)
	}
	body := strings.Join(lines, "\n")
	sum := sha256.Sum256([]byte(body))
	fp := hex.EncodeToString(sum[:])

	if in.Data != nil {
		var last map[string]any
		if ok, _ := in.Data.Get(ctx, pluginengine.PluginSiteStatistic, "last_notify", &last); ok {
			if last["date"] == todayDate && last["type"] == notifyType && last["fingerprint"] == fp {
				return nil
			}
		}
	}
	if err := deps.Notifier.Send(ctx, notification.Message{
		Type:  notification.TypeSiteMessage,
		Title: "站点数据统计",
		Text:  body,
	}); err != nil {
		return err
	}
	if in.Data != nil {
		_ = in.Data.Set(ctx, pluginengine.PluginSiteStatistic, "last_notify", map[string]any{
			"date":        todayDate,
			"type":        notifyType,
			"fingerprint": fp,
			"time":        time.Now().Format("15:04:05"),
		})
	}
	return nil
}

func ptrFloat(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func humanBytes(bytes float64) string {
	if bytes <= 0 || math.IsNaN(bytes) || math.IsInf(bytes, 0) {
		return "0B"
	}
	const (
		kib = 1024.0
		mib = kib * 1024.0
		gib = mib * 1024.0
		tib = gib * 1024.0
		pib = tib * 1024.0
	)
	switch {
	case bytes >= pib:
		return fmt.Sprintf("%.2fPB", bytes/pib)
	case bytes >= tib:
		return fmt.Sprintf("%.2fT", bytes/tib)
	case bytes >= gib:
		return fmt.Sprintf("%.2fG", bytes/gib)
	case bytes >= mib:
		return fmt.Sprintf("%.2fM", bytes/mib)
	case bytes >= kib:
		return fmt.Sprintf("%.2fK", bytes/kib)
	default:
		return fmt.Sprintf("%.0fB", bytes)
	}
}

// startAutoSubscribeTicker 按周期自动巡检「自动订阅助手」所有已启用的榜单来源。
func startAutoSubscribeTicker(ctx context.Context, registry *pluginengine.Registry, logger *slog.Logger) {
	if registry == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snap, err := registry.Get(pluginengine.PluginAutoSubscribe)
				if err != nil || !snap.Installed || !snap.Enabled {
					continue
				}
				runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				res, runErr := registry.Run(runCtx, pluginengine.PluginAutoSubscribe, pluginengine.ActionRun, nil)
				cancel()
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

// triggerPluginRunOnce 在用户保存配置时勾选「立即运行一次（onlyonce / run_once）」后，
// 异步执行一次插件主动作并自动复位开关为 false。
func triggerPluginRunOnce(registry *pluginengine.Registry, id string, config pluginengine.Config, logger *slog.Logger) {
	if registry == nil {
		return
	}
	key := ""
	if v, _ := config["onlyonce"].(bool); v {
		key = "onlyonce"
	} else if v, _ := config["run_once"].(bool); v {
		key = "run_once"
	}
	if key == "" {
		return
	}
	resetCfg := make(map[string]any, len(config))
	for k, v := range config {
		resetCfg[k] = v
	}
	resetCfg[key] = false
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
