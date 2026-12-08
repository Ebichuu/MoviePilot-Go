package pluginengine

import (
	"context"
	"fmt"
	"strings"
)

// AutoSubscribeItem 记录「自动订阅助手」单条候选影视的筛选与处理结果。
type AutoSubscribeItem struct {
	Title       string  `json:"title"`
	Year        string  `json:"year"`
	MediaType   string  `json:"media_type"`
	Rating      float64 `json:"rating"`
	MediaSource string  `json:"media_source"`
	MediaID     string  `json:"media_id"`
	Status      string  `json:"status"` // added | dry_run | exists_subscribe | exists_library | filtered
	Reason      string  `json:"reason"`
}

// AutoSubscribeReport 是「自动订阅助手」最近一次扫描执行的完整报告。
type AutoSubscribeReport struct {
	Source          string              `json:"source"`
	MediaType       string              `json:"media_type"`
	MinRating       float64             `json:"min_rating"`
	MinYear         int                 `json:"min_year"`
	DryRun          bool                `json:"dry_run"`
	Scanned         int                 `json:"scanned"`
	Matched         int                 `json:"matched"`
	Added           int                 `json:"added"`
	SkippedExisting int                 `json:"skipped_existing"`
	SkippedFilter   int                 `json:"skipped_filter"`
	RanAt           string              `json:"ran_at"`
	Items           []AutoSubscribeItem `json:"items"`
}

func autoSubscribeDefinition(services Services) Definition {
	return Definition{
		Manifest: Manifest{
			ID:          PluginAutoSubscribe,
			Name:        "自动订阅助手",
			Author:      "moviepilot-go",
			AuthorURL:   "https://github.com/Ebichuu",
			Version:     "1.0.0",
			Icon:        "Autobangumi_A.png",
			Level:       1,
			Label:       "订阅",
			Description: "按榜单来源、类型、最低评分、年份与关键词规则自动发现热门影视并创建订阅，自动对已订阅和媒体库已入库条目去重。",
			Fields: []Field{
				{Key: "run_once", Label: "立即运行一次", Type: FieldBoolean, Default: false, Help: "开启后保存即刻执行一次榜单扫描与规则匹配，随后自动复位"},
				{Key: "interval_hours", Label: "自动巡检间隔（小时）", Type: FieldInteger, Default: int64(12), Required: true, Help: "启用插件后按此周期自动扫描榜单"},
				{
					Key:     "source",
					Label:   "榜单来源",
					Type:    FieldSelect,
					Default: "douban_hot",
					Options: []Option{
						{Value: "douban_hot", Label: "豆瓣热门电影 + 剧集"},
						{Value: "douban_showing", Label: "豆瓣正在热映"},
						{Value: "douban_movie_top250", Label: "豆瓣电影 Top250"},
						{Value: "tmdb_trending", Label: "TMDB 流行趋势"},
						{Value: "tmdb_movies", Label: "TMDB 热门电影"},
						{Value: "tmdb_tvs", Label: "TMDB 热门剧集"},
					},
				},
				{
					Key:     "media_type",
					Label:   "媒体类型",
					Type:    FieldSelect,
					Default: "all",
					Options: []Option{
						{Value: "all", Label: "全部（电影 + 电视剧）"},
						{Value: "电影", Label: "仅电影"},
						{Value: "电视剧", Label: "仅电视剧"},
					},
				},
				{Key: "min_rating", Label: "最低评分（0-10）", Type: FieldNumber, Default: 7.5, Help: "低于此评分的候选条目自动跳过"},
				{Key: "min_year", Label: "最早年份", Type: FieldInteger, Default: int64(2024), Help: "填 0 表示不限制年份"},
				{Key: "include_keywords", Label: "包含关键词", Type: FieldString, Default: "", Help: "多个关键词用英文逗号分隔，留空表示不限"},
				{Key: "exclude_keywords", Label: "排除关键词", Type: FieldString, Default: "", Help: "命中任意关键词则跳过（如：真人秀,综艺）"},
				{Key: "max_add", Label: "单次最多新增订阅数", Type: FieldInteger, Default: int64(5), Required: true, Help: "限制单轮最多自动创建的订阅条数"},
				{Key: "dry_run", Label: "仅演练预览（不实际创建订阅）", Type: FieldBoolean, Default: true, Help: "建议先开启预览命中结果，确认规则无误后再关闭以正式自动建订阅"},
				{Key: "notify", Label: "新增订阅后发送通知", Type: FieldBoolean, Default: false},
			},
		},
		Actions: map[string]ActionFunc{ActionRun: services.AutoSubscribe},
		WorkflowActions: []WorkflowActionSpec{
			{ID: ActionRun, Name: "执行自动订阅扫描", Description: "按榜单与评分规则扫描热门影视并自动创建订阅", Action: ActionRun},
		},
		Events: map[string]EventHandler{
			"subscribe.completed": builtinEventRecorder(PluginAutoSubscribe),
		},
		Dashboards: []DashboardSpec{
			{
				Key:  "overview",
				Name: "自动订阅助手",
				Render: func(ctx context.Context, in DashboardInput) (*DashboardWidget, error) {
					return renderAutoSubscribeDashboard(ctx, in)
				},
			},
		},
		Page: renderAutoSubscribePage,
		APIs: []APIEndpoint{
			builtinStatusAPI(PluginAutoSubscribe),
			{
				Method:      "GET",
				Path:        "report",
				Summary:     "获取最近一次自动订阅扫描报告",
				Description: "返回最近一次榜单扫描的命中、新增与跳过明细",
				Handler: func(ctx context.Context, req APIRequest) (APIResponse, error) {
					report := loadAutoSubscribeReport(ctx, req.Data)
					return APIResponse{Status: 200, Data: report}, nil
				},
			},
		},
	}
}

func loadAutoSubscribeReport(ctx context.Context, data DataStore) AutoSubscribeReport {
	if data == nil {
		return AutoSubscribeReport{}
	}
	var report AutoSubscribeReport
	if ok, err := data.Get(ctx, PluginAutoSubscribe, "last_report", &report); err == nil && ok {
		return report
	}
	return AutoSubscribeReport{}
}

func autoSubscribeSourceLabel(source string) string {
	switch source {
	case "douban_showing":
		return "豆瓣正在热映"
	case "douban_movie_top250":
		return "豆瓣电影 Top250"
	case "tmdb_trending":
		return "TMDB 流行趋势"
	case "tmdb_movies":
		return "TMDB 热门电影"
	case "tmdb_tvs":
		return "TMDB 热门剧集"
	default:
		return "豆瓣热门电影 + 剧集"
	}
}

func autoSubscribeStatusBadge(status string) (string, string) {
	switch status {
	case "added":
		return "已创建订阅", "success"
	case "dry_run":
		return "演练命中", "info"
	case "exists_subscribe":
		return "已订阅跳过", "secondary"
	case "exists_library":
		return "媒体库已存在", "warning"
	default:
		return "规则过滤", "default"
	}
}

func renderAutoSubscribeDashboard(ctx context.Context, in DashboardInput) (*DashboardWidget, error) {
	report := loadAutoSubscribeReport(ctx, in.Data)
	source, _ := in.Plugin.Config["source"].(string)
	dryRun, _ := in.Plugin.Config["dry_run"].(bool)
	modeText := "自动建订阅"
	modeColor := "success"
	if dryRun {
		modeText = "演练预览"
		modeColor = "info"
	}

	items := make([]map[string]any, 0, min(len(report.Items), 5))
	for idx, item := range report.Items {
		if idx >= 5 {
			break
		}
		label, _ := autoSubscribeStatusBadge(item.Status)
		items = append(items, map[string]any{
			"component": "VListItem",
			"props": map[string]any{
				"title":    fmt.Sprintf("%s (%s) · %.1f分", item.Title, item.Year, item.Rating),
				"subtitle": fmt.Sprintf("%s · %s", label, item.Reason),
			},
		})
	}
	if len(items) == 0 {
		items = append(items, map[string]any{
			"component": "VListItem",
			"props": map[string]any{
				"title":    "尚未执行扫描",
				"subtitle": "打开插件设置开启「立即运行一次」即可查看命中结果",
			},
		})
	}

	subtitle := fmt.Sprintf("%s · 评分 ≥ %.1f", autoSubscribeSourceLabel(source), configFloatOr(in.Plugin.Config, "min_rating", 7.5))
	if report.RanAt != "" {
		subtitle += " · 最近扫描 " + report.RanAt
	}

	return &DashboardWidget{
		ID:         in.Plugin.ID,
		Name:       in.Plugin.Name,
		Key:        in.Key,
		RenderMode: "vuetify",
		Cols:       map[string]any{"cols": 12, "md": 6},
		Attrs: map[string]any{
			"title":    "自动订阅助手",
			"subtitle": subtitle,
			"refresh":  300,
			"border":   true,
		},
		Elements: []map[string]any{
			{
				"component": "div",
				"props":     map[string]any{"class": "d-flex align-center justify-space-between mb-2"},
				"content": []map[string]any{
					{
						"component": "VChip",
						"props":     map[string]any{"color": modeColor, "size": "small", "variant": "tonal"},
						"text":      modeText,
					},
					{
						"component": "span",
						"props":     map[string]any{"class": "text-caption text-medium-emphasis"},
						"text":      fmt.Sprintf("扫描 %d · 命中 %d · 新增 %d", report.Scanned, report.Matched, report.Added),
					},
				},
			},
			{
				"component": "VList",
				"props":     map[string]any{"density": "compact", "lines": "one"},
				"content":   items,
			},
		},
	}, nil
}

func renderAutoSubscribePage(ctx context.Context, in PageInput) ([]map[string]any, error) {
	report := loadAutoSubscribeReport(ctx, in.Data)
	source, _ := in.Plugin.Config["source"].(string)
	mediaType, _ := in.Plugin.Config["media_type"].(string)
	if mediaType == "" || mediaType == "all" {
		mediaType = "全部"
	}
	minRating := configFloatOr(in.Plugin.Config, "min_rating", 7.5)
	minYear := 0
	if raw, ok := in.Plugin.Config["min_year"]; ok {
		switch v := raw.(type) {
		case int64:
			minYear = int(v)
		case int:
			minYear = v
		case float64:
			minYear = int(v)
		}
	}
	maxAdd := configIntOr(in.Plugin.Config, "max_add", 5)
	dryRun, _ := in.Plugin.Config["dry_run"].(bool)

	modeTitle := "当前处于「自动订阅模式」：命中条目会自动写入订阅并触发搜种"
	alertType := "success"
	if dryRun {
		modeTitle = "当前处于「演练预览模式」：仅筛选并展示命中条目，不会实际创建订阅（可在设置中关闭演练开关）"
		alertType = "info"
	}
	yearLabel := "不限年份"
	if minYear > 0 {
		yearLabel = fmt.Sprintf("年份 ≥ %d", minYear)
	}
	ruleSummary := fmt.Sprintf("榜单：%s ｜ 类型：%s ｜ 评分 ≥ %.1f ｜ %s ｜ 单次上限：%d",
		autoSubscribeSourceLabel(source), mediaType, minRating, yearLabel, maxAdd)

	itemRows := make([]map[string]any, 0, len(report.Items))
	for _, item := range report.Items {
		badgeText, badgeColor := autoSubscribeStatusBadge(item.Status)
		ratingColor := "primary"
		if item.Rating >= 8.0 {
			ratingColor = "success"
		}
		mediaKey := item.MediaID
		if item.MediaSource != "" && item.MediaID != "" {
			mediaKey = item.MediaSource + ":" + item.MediaID
		}
		itemRows = append(itemRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": item.Title},
				{"component": "td", "text": defaultDash(item.Year)},
				{"component": "td", "text": defaultDash(item.MediaType)},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": ratingColor, "size": "x-small", "variant": "tonal"},
							"text":      fmt.Sprintf("%.1f", item.Rating),
						},
					},
				},
				{"component": "td", "text": defaultDash(mediaKey)},
				{
					"component": "td",
					"content": []map[string]any{
						{
							"component": "VChip",
							"props":     map[string]any{"color": badgeColor, "size": "x-small", "variant": "tonal"},
							"text":      badgeText,
						},
					},
				},
				{"component": "td", "text": defaultDash(item.Reason)},
			},
		})
	}
	if len(itemRows) == 0 {
		itemRows = append(itemRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 7, "class": "text-center text-medium-emphasis"}, "text": "暂无扫描结果：点击插件卡片右上角「设置」，开启「立即运行一次」并保存即可立即扫描榜单"},
			},
		})
	}

	historyRows := buildPluginHistoryRows(in.History)
	ranAtLabel := report.RanAt
	if ranAtLabel == "" {
		ranAtLabel = "尚未扫描"
	}

	return []map[string]any{
		{
			"component": "VRow",
			"content": []map[string]any{
				{
					"component": "VCol",
					"props":     map[string]any{"cols": 12},
					"content": []map[string]any{
						{
							"component": "VAlert",
							"props": map[string]any{
								"type":    alertType,
								"variant": "tonal",
								"title":   modeTitle,
								"text":    ruleSummary,
							},
						},
					},
				},
				statKPICard(12, 6, 3, "本次扫描候选", fmt.Sprintf("%d 条", report.Scanned), "最近运行："+ranAtLabel, "primary"),
				statKPICard(12, 6, 3, "规则命中", fmt.Sprintf("%d 条", report.Matched), fmt.Sprintf("过滤跳过 %d 条", report.SkippedFilter), "info"),
				statKPICard(12, 6, 3, "新增订阅", fmt.Sprintf("%d 条", report.Added), map[bool]string{true: "演练模式未落库", false: "已自动入库并触发搜种"}[report.DryRun], "success"),
				statKPICard(12, 6, 3, "去重跳过", fmt.Sprintf("%d 条", report.SkippedExisting), "已订阅或媒体库已存在", "warning"),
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
									"text":      fmt.Sprintf("最近榜单匹配与处理明细（%d 条）", len(report.Items)),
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
														{"component": "th", "text": "片名"},
														{"component": "th", "text": "年份"},
														{"component": "th", "text": "类型"},
														{"component": "th", "text": "评分"},
														{"component": "th", "text": "媒体 ID"},
														{"component": "th", "text": "处理状态"},
														{"component": "th", "text": "说明"},
													},
												},
											},
										},
										{"component": "tbody", "content": itemRows},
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
									"text":      "最近执行历史",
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

func defaultDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
