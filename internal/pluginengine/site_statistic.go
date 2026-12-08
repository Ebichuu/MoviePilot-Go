package pluginengine

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
)

// SiteDailyDelta 描述某一天的全站点上传/下载增量与累计总量，用于增量趋势图表与明细表。
type SiteDailyDelta struct {
	Date               string  `json:"date"`
	UploadDeltaBytes   float64 `json:"upload_delta_bytes"`
	DownloadDeltaBytes float64 `json:"download_delta_bytes"`
	TotalUploadBytes   float64 `json:"total_upload_bytes"`
	TotalDownloadBytes float64 `json:"total_download_bytes"`
	SiteCount          int     `json:"site_count"`
}

// SiteStatisticRow 描述单个站点的聚合统计数据，供「站点数据统计」插件页面、仪表板与 API 使用。
type SiteStatisticRow struct {
	SiteID             int     `json:"site_id"`
	Name               string  `json:"name"`
	Domain             string  `json:"domain"`
	Username           string  `json:"username"`
	UserLevel          string  `json:"user_level"`
	UploadBytes        float64 `json:"upload_bytes"`
	DownloadBytes      float64 `json:"download_bytes"`
	Ratio              float64 `json:"ratio"`
	Seeding            float64 `json:"seeding"`
	SeedingSize        float64 `json:"seeding_size"`
	Leeching           float64 `json:"leeching"`
	Bonus              float64 `json:"bonus"`
	TodayUploadDelta   float64 `json:"today_upload_delta"`
	TodayDownloadDelta float64 `json:"today_download_delta"`
	DeltaUpload        float64 `json:"delta_upload"`
	DeltaDownload      float64 `json:"delta_download"`
	SuccessCount       int     `json:"success_count"`
	FailCount          int     `json:"fail_count"`
	AvgSeconds         int     `json:"avg_seconds"`
	UpdatedAt          string  `json:"updated_at"`
	ErrMsg             string  `json:"err_msg,omitempty"`
}

// SiteStatisticSummary 是全部站点的汇总统计快照。
type SiteStatisticSummary struct {
	Days               int                `json:"days"`
	SiteCount          int                `json:"site_count"`
	ActiveSiteCount    int                `json:"active_site_count"`
	TotalUploadBytes   float64            `json:"total_upload_bytes"`
	TotalDownloadBytes float64            `json:"total_download_bytes"`
	AverageRatio       float64            `json:"average_ratio"`
	TotalSeeding       float64            `json:"total_seeding"`
	TotalSeedingSize   float64            `json:"total_seeding_size"`
	TotalBonus         float64            `json:"total_bonus"`
	TodayUploadDelta   float64            `json:"today_upload_delta"`
	TodayDownloadDelta float64            `json:"today_download_delta"`
	DeltaUploadBytes   float64            `json:"delta_upload_bytes"`
	DeltaDownloadBytes float64            `json:"delta_download_bytes"`
	UpdatedAt          string             `json:"updated_at"`
	DailyTrend         []SiteDailyDelta   `json:"daily_trend"`
	Sites              []SiteStatisticRow `json:"sites"`
}

// SiteStatisticProvider 为「站点数据统计」插件提供实时聚合统计数据。
type SiteStatisticProvider func(ctx context.Context, days int) (SiteStatisticSummary, error)

func siteStatisticDefinition(services Services) Definition {
	provider := services.SiteStatisticSnapshot
	return Definition{
		Manifest: Manifest{
			ID:          PluginSiteStatistic,
			Name:        "站点数据统计",
			Author:      "moviepilot-go",
			AuthorURL:   "https://github.com/Ebichuu",
			Version:     "1.0.0",
			Icon:        "statistic.png",
			Level:       1,
			Label:       "站点",
			Description: "汇总各 PT 站点的上传量、下载量、分享率、做种体积、魔力值及近 N 天增量趋势，支持仪表板卡片与明细排行。",
			Fields: []Field{
				{Key: "run_once", Label: "立即运行一次", Type: FieldBoolean, Default: false, Help: "开启后保存即刻触发全站点数据刷新与重新汇总，随后自动复位"},
				{Key: "days", Label: "增量统计周期（天）", Type: FieldInteger, Default: int64(7), Required: true, Help: "按近 N 天日快照计算上传与下载增量"},
				{
					Key:     "sort_by",
					Label:   "站点排序字段",
					Type:    FieldSelect,
					Default: "upload",
					Options: []Option{
						{Value: "upload", Label: "按上传量降序"},
						{Value: "download", Label: "按下载量降序"},
						{Value: "ratio", Label: "按分享率降序"},
						{Value: "seeding_size", Label: "按做种体积降序"},
						{Value: "bonus", Label: "按魔力值降序"},
					},
				},
				{Key: "notify", Label: "刷新后发送汇总通知", Type: FieldBoolean, Default: false},
			},
		},
		Actions: map[string]ActionFunc{ActionRun: services.SiteStatistic},
		WorkflowActions: []WorkflowActionSpec{
			{ID: ActionRun, Name: "刷新站点数据统计", Description: "触发站点用户数据刷新并汇总上传/下载/做种/魔力统计", Action: ActionRun},
		},
		Events: map[string]EventHandler{
			"site.refreshed": func(ctx context.Context, in EventInput) error {
				if in.Data == nil {
					return nil
				}
				_ = in.Data.Set(ctx, PluginSiteStatistic, "last_event", map[string]any{
					"event_type": in.EventType,
					"payload":    in.Payload,
				})
				if provider != nil {
					days := configIntOr(in.Config, "days", 7)
					if summary, err := provider(ctx, days); err == nil {
						_ = in.Data.Set(ctx, PluginSiteStatistic, "summary", summary)
					}
				}
				return nil
			},
		},
		Dashboards: []DashboardSpec{
			{
				Key:  "stats",
				Name: "站点数据统计",
				Render: func(ctx context.Context, in DashboardInput) (*DashboardWidget, error) {
					return renderSiteStatisticDashboard(ctx, in, provider)
				},
			},
		},
		Page: func(ctx context.Context, in PageInput) ([]map[string]any, error) {
			return renderSiteStatisticPage(ctx, in, provider)
		},
		APIs: []APIEndpoint{
			builtinStatusAPI(PluginSiteStatistic),
			{
				Method:      "GET",
				Path:        "summary",
				Summary:     "获取站点数据汇总统计",
				Description: "返回所有站点的实时上传、下载、分享率、做种、魔力及增量明细",
				Handler: func(ctx context.Context, req APIRequest) (APIResponse, error) {
					days := configIntOr(req.Config, "days", 7)
					sortBy, _ := req.Config["sort_by"].(string)
					summary := loadSiteStatisticSummary(ctx, req.Data, provider, days, sortBy)
					return APIResponse{Status: 200, Data: summary}, nil
				},
			},
		},
	}
}

func loadSiteStatisticSummary(
	ctx context.Context,
	data DataStore,
	provider SiteStatisticProvider,
	days int,
	sortBy string,
) SiteStatisticSummary {
	if days <= 0 {
		days = 7
	}
	var summary SiteStatisticSummary
	if provider != nil {
		if live, err := provider(ctx, days); err == nil {
			summary = live
		}
	}
	if len(summary.Sites) == 0 && summary.SiteCount == 0 && data != nil {
		var cached SiteStatisticSummary
		if ok, err := data.Get(ctx, PluginSiteStatistic, "summary", &cached); err == nil && ok {
			summary = cached
		}
	}
	if summary.Days <= 0 {
		summary.Days = days
	}
	sortSiteStatisticRows(summary.Sites, sortBy)
	return summary
}

func sortSiteStatisticRows(rows []SiteStatisticRow, sortBy string) {
	if len(rows) <= 1 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		switch strings.ToLower(strings.TrimSpace(sortBy)) {
		case "download":
			return rows[i].DownloadBytes > rows[j].DownloadBytes
		case "ratio":
			return rows[i].Ratio > rows[j].Ratio
		case "seeding_size":
			return rows[i].SeedingSize > rows[j].SeedingSize
		case "bonus":
			return rows[i].Bonus > rows[j].Bonus
		default:
			return rows[i].UploadBytes > rows[j].UploadBytes
		}
	})
}

func renderSiteStatisticDashboard(
	ctx context.Context,
	in DashboardInput,
	provider SiteStatisticProvider,
) (*DashboardWidget, error) {
	days := configIntOr(in.Plugin.Config, "days", 7)
	sortBy, _ := in.Plugin.Config["sort_by"].(string)
	summary := loadSiteStatisticSummary(ctx, in.Data, provider, days, sortBy)

	topRows := make([]map[string]any, 0, min(len(summary.Sites), 5))
	for idx, row := range summary.Sites {
		if idx >= 5 {
			break
		}
		topRows = append(topRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": row.Name},
				{"component": "td", "text": formatBytesHuman(row.UploadBytes)},
				{"component": "td", "text": formatBytesHuman(row.DownloadBytes)},
				{"component": "td", "text": formatRatio(row.Ratio)},
				{"component": "td", "text": fmt.Sprintf("%.0f / %s", row.Seeding, formatBytesHuman(row.SeedingSize))},
			},
		})
	}
	if len(topRows) == 0 {
		topRows = append(topRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 5, "class": "text-center text-medium-emphasis"}, "text": "暂无站点数据，请先添加站点并刷新数据"},
			},
		})
	}

	return &DashboardWidget{
		ID:         in.Plugin.ID,
		Name:       in.Plugin.Name,
		Key:        in.Key,
		RenderMode: "vuetify",
		Cols:       map[string]any{"cols": 12, "md": 6},
		Attrs: map[string]any{
			"title":    "站点数据统计",
			"subtitle": fmt.Sprintf("共 %d 个站点 · 近 %d 天上传 +%s", summary.SiteCount, summary.Days, formatBytesHuman(summary.DeltaUploadBytes)),
			"refresh":  300,
			"border":   true,
		},
		Elements: []map[string]any{
			{
				"component": "VRow",
				"props":     map[string]any{"dense": true, "class": "mb-2"},
				"content": []map[string]any{
					statMetricCol(6, 3, "总上传", formatBytesHuman(summary.TotalUploadBytes), "success"),
					statMetricCol(6, 3, "总下载", formatBytesHuman(summary.TotalDownloadBytes), "info"),
					statMetricCol(6, 3, "总做种", formatBytesHuman(summary.TotalSeedingSize), "primary"),
					statMetricCol(6, 3, "总魔力", formatBonus(summary.TotalBonus), "warning"),
				},
			},
			{
				"component": "VTable",
				"props":     map[string]any{"density": "compact"},
				"content": []map[string]any{
					{
						"component": "thead",
						"content": []map[string]any{
							{
								"component": "tr",
								"content": []map[string]any{
									{"component": "th", "text": "站点"},
									{"component": "th", "text": "上传"},
									{"component": "th", "text": "下载"},
									{"component": "th", "text": "分享率"},
									{"component": "th", "text": "做种数 / 体积"},
								},
							},
						},
					},
					{"component": "tbody", "content": topRows},
				},
			},
		},
	}, nil
}

func renderSiteStatisticPage(
	ctx context.Context,
	in PageInput,
	provider SiteStatisticProvider,
) ([]map[string]any, error) {
	days := configIntOr(in.Plugin.Config, "days", 7)
	sortBy, _ := in.Plugin.Config["sort_by"].(string)
	summary := loadSiteStatisticSummary(ctx, in.Data, provider, days, sortBy)

	siteRows := make([]map[string]any, 0, len(summary.Sites))
	for _, row := range summary.Sites {
		siteLabel := row.Name
		if row.Username != "" {
			siteLabel += " · " + row.Username
		}
		if row.UserLevel != "" {
			siteLabel += " (" + row.UserLevel + ")"
		}
		ratioColor := "success"
		if row.Ratio > 0 && row.Ratio < 1.0 {
			ratioColor = "error"
		} else if row.Ratio >= 1.0 && row.Ratio < 2.0 {
			ratioColor = "warning"
		}
		extraParts := []string{fmt.Sprintf("%.0f 做种", row.Seeding)}
		if row.SeedingSize > 0 {
			extraParts = append(extraParts, formatBytesHuman(row.SeedingSize))
		}
		if row.Bonus > 0 {
			extraParts = append(extraParts, "魔力 "+formatBonus(row.Bonus))
		}
		if totalReq := row.SuccessCount + row.FailCount; totalReq > 0 {
			rate := float64(row.SuccessCount) / float64(totalReq) * 100
			extraParts = append(extraParts, fmt.Sprintf("%.0f%%(%ds)", rate, row.AvgSeconds))
		}
		todayDeltaText := fmt.Sprintf("↑%s / ↓%s", formatBytesHuman(row.TodayUploadDelta), formatBytesHuman(row.TodayDownloadDelta))
		periodDeltaText := fmt.Sprintf("↑%s / ↓%s", formatBytesHuman(row.DeltaUpload), formatBytesHuman(row.DeltaDownload))
		siteRows = append(siteRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": siteLabel},
				{"component": "td", "text": formatBytesHuman(row.UploadBytes)},
				{"component": "td", "text": formatBytesHuman(row.DownloadBytes)},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": "success", "size": "x-small", "variant": "tonal"},
							"text":      todayDeltaText,
						},
					},
				},
				{"component": "td", "text": periodDeltaText},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": ratioColor, "size": "x-small", "variant": "tonal"},
							"text":      formatRatio(row.Ratio),
						},
					},
				},
				{"component": "td", "text": strings.Join(extraParts, " · ")},
			},
		})
	}
	if len(siteRows) == 0 {
		siteRows = append(siteRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 7, "class": "text-center text-medium-emphasis"}, "text": "暂无站点统计数据：请先在「站点管理」添加站点，或在插件设置中开启「立即运行一次」后保存"},
			},
		})
	}

	// 构建每日增量柱状图数据与明细表（倒序展示最新日期在前）。
	chartDates := make([]string, 0, len(summary.DailyTrend))
	chartUploadGiB := make([]float64, 0, len(summary.DailyTrend))
	chartDownloadGiB := make([]float64, 0, len(summary.DailyTrend))
	dailyRows := make([]map[string]any, 0, len(summary.DailyTrend))
	for _, pt := range summary.DailyTrend {
		chartDates = append(chartDates, pt.Date)
		chartUploadGiB = append(chartUploadGiB, math.Round(pt.UploadDeltaBytes/(1024*1024*1024)*100)/100)
		chartDownloadGiB = append(chartDownloadGiB, math.Round(pt.DownloadDeltaBytes/(1024*1024*1024)*100)/100)
	}
	for i := len(summary.DailyTrend) - 1; i >= 0; i-- {
		pt := summary.DailyTrend[i]
		dailyRows = append(dailyRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": pt.Date},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": "success", "size": "x-small", "variant": "tonal"},
							"text":      "+" + formatBytesHuman(pt.UploadDeltaBytes),
						},
					},
				},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": "info", "size": "x-small", "variant": "tonal"},
							"text":      "+" + formatBytesHuman(pt.DownloadDeltaBytes),
						},
					},
				},
				{"component": "td", "text": formatBytesHuman(pt.TotalUploadBytes)},
				{"component": "td", "text": formatBytesHuman(pt.TotalDownloadBytes)},
				{"component": "td", "text": fmt.Sprintf("%d 站", pt.SiteCount)},
			},
		})
	}
	if len(dailyRows) == 0 {
		dailyRows = append(dailyRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 6, "class": "text-center text-medium-emphasis"}, "text": "暂无每日增量记录"},
			},
		})
	}

	trendCardContent := []map[string]any{
		{
			"component": "VCardTitle",
			"props":     map[string]any{"class": "text-subtitle-1"},
			"text":      fmt.Sprintf("近 %d 天每日上传 / 下载增量趋势（单位：GiB）", summary.Days),
		},
	}
	if len(chartDates) > 0 {
		trendCardContent = append(trendCardContent, map[string]any{
			"component": "VCardText",
			"props":     map[string]any{"class": "pb-0"},
			"content": []map[string]any{
				{
					"component": "VApexChart",
					"props": map[string]any{
						"type":   "bar",
						"height": 220,
						"options": map[string]any{
							"chart": map[string]any{
								"toolbar": map[string]any{"show": false},
							},
							"plotOptions": map[string]any{
								"bar": map[string]any{
									"columnWidth":  "45%",
									"borderRadius": 4,
								},
							},
							"colors":     []string{"#4CAF50", "#2196F3"},
							"dataLabels": map[string]any{"enabled": false},
							"xaxis": map[string]any{
								"categories": chartDates,
							},
							"yaxis": map[string]any{
								"title": map[string]any{"text": "GiB"},
							},
						},
						"series": []map[string]any{
							{"name": "上传增量 (GiB)", "data": chartUploadGiB},
							{"name": "下载增量 (GiB)", "data": chartDownloadGiB},
						},
					},
				},
			},
		})
	}
	trendCardContent = append(trendCardContent, map[string]any{
		"component": "VTable",
		"props":     map[string]any{"density": "compact"},
		"content": []map[string]any{
			{
				"component": "thead",
				"content": []map[string]any{
					{
						"component": "tr",
						"content": []map[string]any{
							{"component": "th", "text": "日期"},
							{"component": "th", "text": "上传增量"},
							{"component": "th", "text": "下载增量"},
							{"component": "th", "text": "当日总上传"},
							{"component": "th", "text": "当日总下载"},
							{"component": "th", "text": "统计站点数"},
						},
					},
				},
			},
			{"component": "tbody", "content": dailyRows},
		},
	})

	historyRows := buildPluginHistoryRows(in.History)
	updatedLabel := summary.UpdatedAt
	if updatedLabel == "" {
		updatedLabel = "尚未刷新"
	}

	return []map[string]any{
		{
			"component": "VRow",
			"content": []map[string]any{
				statKPICard(12, 6, 3, "总上传量", formatBytesHuman(summary.TotalUploadBytes), fmt.Sprintf("今日 +%s · 近%d天 +%s", formatBytesHuman(summary.TodayUploadDelta), summary.Days, formatBytesHuman(summary.DeltaUploadBytes)), "success"),
				statKPICard(12, 6, 3, "总下载量", formatBytesHuman(summary.TotalDownloadBytes), fmt.Sprintf("今日 +%s · 近%d天 +%s", formatBytesHuman(summary.TodayDownloadDelta), summary.Days, formatBytesHuman(summary.DeltaDownloadBytes)), "info"),
				statKPICard(12, 6, 3, fmt.Sprintf("近 %d 天净增量", summary.Days), fmt.Sprintf("↑%s / ↓%s", formatBytesHuman(summary.DeltaUploadBytes), formatBytesHuman(summary.DeltaDownloadBytes)), fmt.Sprintf("今日 ↑%s / ↓%s", formatBytesHuman(summary.TodayUploadDelta), formatBytesHuman(summary.TodayDownloadDelta)), "primary"),
				statKPICard(12, 6, 3, "做种 / 分享率 / 魔力", fmt.Sprintf("分享率 %s", formatRatio(summary.AverageRatio)), fmt.Sprintf("%.0f 做种 · 魔力 %s · %s", summary.TotalSeeding, formatBonus(summary.TotalBonus), updatedLabel), "warning"),
				{
					"component": "VCol",
					"props":     map[string]any{"cols": 12},
					"content": []map[string]any{
						{
							"component": "VCard",
							"props":     map[string]any{"variant": "outlined"},
							"content":   trendCardContent,
						},
					},
				},
				{
					"component": "VCol",
					"props":     map[string]any{"cols": 12},
					"content": []map[string]any{
						{
							"component": "VCard",
							"props":     map[string]any{"variant": "outlined"},
							"content": []map[string]any{
								{
									"component": "VCardTitle",
									"props":     map[string]any{"class": "text-subtitle-1"},
									"text":      fmt.Sprintf("各站点数据与增量明细（共 %d 站点）", len(summary.Sites)),
								},
								{
									"component": "VTable",
									"props":     map[string]any{"density": "compact"},
									"content": []map[string]any{
										{
											"component": "thead",
											"content": []map[string]any{
												{
													"component": "tr",
													"content": []map[string]any{
														{"component": "th", "text": "站点 / 用户"},
														{"component": "th", "text": "上传量"},
														{"component": "th", "text": "下载量"},
														{"component": "th", "text": "今日增量(上/下)"},
														{"component": "th", "text": fmt.Sprintf("近%d天增量(上/下)", summary.Days)},
														{"component": "th", "text": "分享率"},
														{"component": "th", "text": "做种 / 魔力 / 连通"},
													},
												},
											},
										},
										{"component": "tbody", "content": siteRows},
									},
								},
							},
						},
					},
				},
				{
					"component": "VCol",
					"props":     map[string]any{"cols": 12},
					"content": []map[string]any{
						{
							"component": "VCard",
							"props":     map[string]any{"variant": "outlined"},
							"content": []map[string]any{
								{
									"component": "VCardTitle",
									"props":     map[string]any{"class": "text-subtitle-1"},
									"text":      "最近刷新与事件记录",
								},
								{
									"component": "VTable",
									"props":     map[string]any{"density": "compact"},
									"content": []map[string]any{
										{
											"component": "thead",
											"content": []map[string]any{
												{
													"component": "tr",
													"content": []map[string]any{
														{"component": "th", "text": "时间"},
														{"component": "th", "text": "触发来源"},
														{"component": "th", "text": "结果"},
														{"component": "th", "text": "详情"},
													},
												},
											},
										},
										{"component": "tbody", "content": historyRows},
									},
								},
							},
						},
					},
				},
			},
		},
	}, nil
}

func statKPICard(cols, sm, md int, label, value, subtitle, color string) map[string]any {
	return map[string]any{
		"component": "VCol",
		"props":     map[string]any{"cols": cols, "sm": sm, "md": md},
		"content": []map[string]any{
			{
				"component": "VCard",
				"props":     map[string]any{"variant": "tonal", "color": color},
				"content": []map[string]any{
					{
						"component": "VCardText",
						"content": []map[string]any{
							{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": label},
							{"component": "div", "props": map[string]any{"class": "text-h6 font-weight-bold my-1"}, "text": value},
							{"component": "div", "props": map[string]any{"class": "text-caption"}, "text": subtitle},
						},
					},
				},
			},
		},
	}
}

func statMetricCol(cols, sm int, label, value, color string) map[string]any {
	return map[string]any{
		"component": "VCol",
		"props":     map[string]any{"cols": cols, "sm": sm},
		"content": []map[string]any{
			{
				"component": "VCard",
				"props":     map[string]any{"variant": "tonal", "color": color},
				"content": []map[string]any{
					{
						"component": "VCardText",
						"props":     map[string]any{"class": "pa-2 text-center"},
						"content": []map[string]any{
							{"component": "div", "props": map[string]any{"class": "text-caption"}, "text": label},
							{"component": "div", "props": map[string]any{"class": "text-subtitle-2 font-weight-bold"}, "text": value},
						},
					},
				},
			},
		},
	}
}

func buildPluginHistoryRows(history []ExecutionRecord) []map[string]any {
	rows := make([]map[string]any, 0, len(history))
	for _, rec := range history {
		status := "成功"
		if !rec.Success {
			status = "失败"
		}
		atText := "-"
		if !rec.At.IsZero() {
			atText = rec.At.Local().Format("2006-01-02 15:04:05")
		}
		rows = append(rows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": atText},
				{"component": "td", "text": rec.Trigger + ":" + rec.Action},
				{"component": "td", "text": status},
				{"component": "td", "text": rec.Message},
			},
		})
	}
	if len(rows) == 0 {
		rows = append(rows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 4, "class": "text-center text-medium-emphasis"}, "text": "暂无执行或事件记录"},
			},
		})
	}
	return rows
}

func formatBytesHuman(bytes float64) string {
	if bytes <= 0 || math.IsNaN(bytes) || math.IsInf(bytes, 0) {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	value := bytes
	idx := 0
	for value >= 1024 && idx < len(units)-1 {
		value /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%.0f B", value)
	}
	return fmt.Sprintf("%.2f %s", value, units[idx])
}

func formatRatio(ratio float64) string {
	if ratio < 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return "∞"
	}
	if ratio == 0 {
		return "0.00"
	}
	return fmt.Sprintf("%.2f", ratio)
}

func formatBonus(bonus float64) string {
	if bonus <= 0 || math.IsNaN(bonus) || math.IsInf(bonus, 0) {
		return "0"
	}
	if bonus >= 10000 {
		return fmt.Sprintf("%.1f万", bonus/10000)
	}
	return fmt.Sprintf("%.1f", bonus)
}

func configIntOr(cfg Config, key string, fallback int) int {
	if cfg == nil {
		return fallback
	}
	switch v := cfg[key].(type) {
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case float64:
		if v > 0 {
			return int(v)
		}
	}
	return fallback
}

func configFloatOr(cfg Config, key string, fallback float64) float64 {
	if cfg == nil {
		return fallback
	}
	switch v := cfg[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return fallback
}
