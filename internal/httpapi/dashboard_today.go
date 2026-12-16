package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
)

type todayIssueItem struct {
	Kind         string         `json:"kind"`
	Severity     string         `json:"severity"`
	Title        string         `json:"title"`
	Summary      string         `json:"summary"`
	Count        int            `json:"count"`
	Poster       string         `json:"poster,omitempty"`
	ActionLabel  string         `json:"action_label"`
	TargetRoute  string         `json:"target_route"`
	TargetParams map[string]any `json:"target_params,omitempty"`
}

type todayArrivalItem struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type"`
	TMDBID   *int   `json:"tmdbid,omitempty"`
	MediaKey string `json:"media_key,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Seasons  string `json:"seasons,omitempty"`
	Time     string `json:"time"`
	Quality  string `json:"quality,omitempty"`
	Poster   string `json:"poster,omitempty"`
	Backdrop string `json:"backdrop,omitempty"`
}

// dashboardToday 对应新前端首页聚合接口 `GET /api/v1/dashboard/today`：
// 一次返回运行状态条、今日入库大卡、待处理队列、今日更新、本周日程和正在下载任务。
func (d Dependencies) dashboardToday(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	loc := d.Config.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	todayDateStr := now.Format("2006-01-02")

	claims, _ := claimsFromContext(ctx)
	isSuper := claims.SuperUser

	// 1. 站点状态
	sitesTotal, sitesOK := 0, 0
	faultSiteName := ""
	var faultSiteID int
	siteByDomain := map[string]database.Site{}
	if d.Sites != nil {
		if list, err := d.Sites.ListSites(ctx); err == nil {
			for _, s := range list {
				if !s.Enabled {
					continue
				}
				sitesTotal++
				sitesOK++
				siteByDomain[strings.ToLower(strings.TrimSpace(s.Domain))] = s
			}
		}
	}
	if d.SiteStatistics != nil {
		if stats, err := d.SiteStatistics.ListSiteStatistics(ctx); err == nil {
			for _, st := range stats {
				if st.LastState == 1 && sitesOK > 0 {
					sitesOK--
					if faultSiteName == "" {
						faultSiteName = st.Domain
						if matched, ok := siteByDomain[strings.ToLower(strings.TrimSpace(st.Domain))]; ok {
							faultSiteName = matched.Name
							faultSiteID = matched.ID
						}
					}
				}
			}
		}
	}

	// 2. 订阅统计
	type missingSub struct {
		id           int64
		name         string
		season       int
		totalEpisode int
		lackEpisode  int
		poster       string
	}
	subCount := 0
	missingSubs := make([]missingSub, 0)
	if d.Store != nil {
		if subs, err := d.Store.ListSubscriptions(ctx, claims.Username, isSuper); err == nil {
			subCount = len(subs)
			for _, s := range subs {
				lack, _ := anyToInt(s.Config["lack_episode"])
				total, _ := anyToInt(s.Config["total_episode"])
				poster, _ := s.Config["poster"].(string)
				seasonNum := 0
				if s.Season != nil {
					seasonNum = *s.Season
				}
				if strings.EqualFold(s.V2State, "R") && lack > 0 {
					missingSubs = append(missingSubs, missingSub{
						id:           s.ID,
						name:         s.Name,
						season:       seasonNum,
						totalEpisode: total,
						lackEpisode:  lack,
						poster:       poster,
					})
				}
			}
		}
	}

	// 3. 下载任务统计（与 /api/v1/download 严格对齐，按当前用户归属过滤）
	downloadingCount := 0
	downloadErrorCount := 0
	var downloadSpeed, uploadSpeed int64
	downloadingItems := make([]map[string]any, 0)
	if d.DownloadTasks != nil {
		if tasks, err := d.DownloadTasks.ListDownloading(ctx, ""); err == nil {
			if visible, filterErr := d.filterVisibleDownloadTasks(r, tasks); filterErr == nil {
				for _, entry := range visible {
					named := entry.task
					t := named.Task
					downloadSpeed += t.DownSpeedBytes
					uploadSpeed += t.UpSpeedBytes
					bucket := downloadBucketForState(t.State, t.ProgressPercent)
					if bucket == "error" {
						downloadErrorCount++
					} else if bucket == "downloading" {
						downloadingCount++
						downloadingItems = append(downloadingItems, map[string]any{
							"hash":       t.Hash,
							"title":      t.Title,
							"downloader": named.Downloader,
							"progress":   t.ProgressPercent,
							"down_speed": t.DownSpeedBytes,
							"up_speed":   t.UpSpeedBytes,
							"left_time":  formatDownloadDuration(t.ETASeconds),
							"size":       t.SizeBytes,
							"state":      t.State,
						})
					}
				}
			}
		}
	}

	// 4. 今日入库 & 整理失败
	arrivals := make([]todayArrivalItem, 0)
	todayEpisodeCount := 0
	failTransferCount := 0
	var failSampleTitle string
	workSet := map[string]struct{}{}
	if repo := d.transferHistoryRepo(); repo != nil {
		if entries, err := repo.ListTransferHistoryFiltered(ctx, database.TransferHistoryFilter{Limit: 100}); err == nil {
			for idx, entry := range entries {
				item := newTransferHistoryItemInLocation(entry, transferHistoryStableID(entry, idx+1), loc)
				if !item.Status {
					failTransferCount++
					if failSampleTitle == "" {
						failSampleTitle = item.Title
						if failSampleTitle == "" && item.Src != nil {
							failSampleTitle = *item.Src
						}
					}
					continue
				}
				if strings.HasPrefix(item.Date, todayDateStr) {
					todayEpisodeCount++
					workKey := item.Title
					if item.TMDBID != nil && *item.TMDBID > 0 {
						workKey = fmt.Sprintf("tmdb:%d", *item.TMDBID)
					}
					workSet[workKey] = struct{}{}
					timePart := ""
					if len(item.Date) >= 16 {
						timePart = item.Date[11:16]
					}
					mediaKey := ""
					if item.TMDBID != nil && *item.TMDBID > 0 {
						mediaKey = fmt.Sprintf("tmdb:%d", *item.TMDBID)
					}
					arrivals = append(arrivals, todayArrivalItem{
						ID:       item.ID,
						Title:    item.Title,
						Year:     item.Year,
						Type:     item.Type,
						TMDBID:   item.TMDBID,
						MediaKey: mediaKey,
						Episodes: item.Episodes,
						Seasons:  item.Seasons,
						Time:     timePart,
						Poster:   item.Image,
					})
				}
			}
		}
	}

	// 5. 待处理事项队列（按严重度排序）
	issues := make([]todayIssueItem, 0)
	if downloadErrorCount > 0 {
		issues = append(issues, todayIssueItem{
			Kind:         "download_error",
			Severity:     "bad",
			Title:        fmt.Sprintf("%d 个下载出错", downloadErrorCount),
			Summary:      "请检查下载器目录权限或连接状态",
			Count:        downloadErrorCount,
			ActionLabel:  "查看明细",
			TargetRoute:  "/downloads",
			TargetParams: map[string]any{"group": "error"},
		})
	}
	if failTransferCount > 0 {
		summary := "存在整理失败记录，需手动核对识别"
		if failSampleTitle != "" {
			summary = failSampleTitle + " · 需手动核对"
		}
		issues = append(issues, todayIssueItem{
			Kind:         "transfer_fail",
			Severity:     "bad",
			Title:        fmt.Sprintf("整理失败 %d 条", failTransferCount),
			Summary:      summary,
			Count:        failTransferCount,
			ActionLabel:  "手动核对",
			TargetRoute:  "/history",
			TargetParams: map[string]any{"state": "fail"},
		})
	}
	if sitesTotal > sitesOK {
		summary := "搜索时已自动跳过异常站点"
		if faultSiteName != "" {
			summary = fmt.Sprintf("%s 连接异常 · 搜索已跳过", faultSiteName)
		}
		issues = append(issues, todayIssueItem{
			Kind:        "site_timeout",
			Severity:    "bad",
			Title:       fmt.Sprintf("%d 个站点异常", sitesTotal-sitesOK),
			Summary:     summary,
			Count:       sitesTotal - sitesOK,
			ActionLabel: "查看站点",
			TargetRoute: "/sites",
			TargetParams: map[string]any{
				"site": faultSiteName,
				"id":   faultSiteID,
			},
		})
	}
	sort.Slice(missingSubs, func(i, j int) bool {
		return missingSubs[i].lackEpisode > missingSubs[j].lackEpisode
	})
	for i, s := range missingSubs {
		if i >= 5 {
			break
		}
		issues = append(issues, todayIssueItem{
			Kind:        "subscribe_missing",
			Severity:    "bad",
			Title:       fmt.Sprintf("%s · 缺 %d 集", s.name, s.lackEpisode),
			Summary:     fmt.Sprintf("第 %d 季 · 共 %d 集", max(1, s.season), s.totalEpisode),
			Count:       s.lackEpisode,
			Poster:      s.poster,
			ActionLabel: "查看缺集",
			TargetRoute: "/subscriptions",
			TargetParams: map[string]any{
				"id": s.id,
			},
		})
	}

	// 6. 本周 7 日窗口（与日历页同源）
	weekdayOffset := int(now.Weekday())
	if weekdayOffset == 0 {
		weekdayOffset = 7
	}
	monday := todayStart.AddDate(0, 0, -(weekdayOffset - 1))
	weekDays := make([]map[string]any, 0, 7)
	weekLabels := []string{"周一", "周二", "周三", "周四", "周五", "周六", "周日"}
	for i := 0; i < 7; i++ {
		day := monday.AddDate(0, 0, i)
		weekDays = append(weekDays, map[string]any{
			"date":     day.Format("2006-01-02"),
			"day_num":  day.Day(),
			"label":    weekLabels[i],
			"is_today": day.Format("2006-01-02") == todayDateStr,
			"count":    0,
			"items":    []any{},
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"date": todayDateStr,
		"pipeline": map[string]any{
			"sites_ok":               sitesOK,
			"sites_total":            sitesTotal,
			"sites_fault_first":      faultSiteName,
			"subscribe_count":        subCount,
			"downloading_count":      downloadingCount,
			"download_speed":         downloadSpeed,
			"upload_speed":           uploadSpeed,
			"today_arrived_episodes": todayEpisodeCount,
			"today_arrived_works":    len(workSet),
		},
		"arrivals":      arrivals,
		"today_updates": arrivals,
		"week_days":     weekDays,
		"issues":        issues,
		"downloading":   downloadingItems,
	})
}
