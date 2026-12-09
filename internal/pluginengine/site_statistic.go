package pluginengine

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	siteStatPBStep        = float64(1024*1024*1024*1024*1024) / 1000.0
	siteStatPrecisionNote = "≈ 表示两期读数疑似经过 PB 舍入，显示步长约 1.02T；两期差值的误差可达一个步长，读数未变不代表没有流量，无法据此还原真实单日增量。"
)

// SiteDailyDelta 描述某一天的全站点上传/下载增量与累计总量。
type SiteDailyDelta struct {
	Date               string  `json:"date"`
	UploadDeltaBytes   float64 `json:"upload_delta_bytes"`
	DownloadDeltaBytes float64 `json:"download_delta_bytes"`
	TotalUploadBytes   float64 `json:"total_upload_bytes"`
	TotalDownloadBytes float64 `json:"total_download_bytes"`
	SiteCount          int     `json:"site_count"`
}

// SiteStatisticRow 对齐原版 SiteStatistic v1.9.7 的单站数据与前日对比结果。
type SiteStatisticRow struct {
	SiteID              int     `json:"site_id"`
	Name                string  `json:"name"`
	Domain              string  `json:"domain"`
	Username            string  `json:"username"`
	UserLevel           string  `json:"user_level"`
	UploadBytes         float64 `json:"upload_bytes"`
	DownloadBytes       float64 `json:"download_bytes"`
	Ratio               float64 `json:"ratio"`
	Seeding             float64 `json:"seeding"`
	SeedingSize         float64 `json:"seeding_size"`
	Leeching            float64 `json:"leeching"`
	Bonus               float64 `json:"bonus"`
	UpdatedDay          string  `json:"updated_day"`
	UpdatedAt           string  `json:"updated_at"`
	PrevDay             string  `json:"prev_day,omitempty"`
	TodayUploadDelta    float64 `json:"today_upload_delta"`
	TodayDownloadDelta  float64 `json:"today_download_delta"`
	HasUploadDelta      bool    `json:"has_upload_delta"`
	HasDownloadDelta    bool    `json:"has_download_delta"`
	UploadApproximate   bool    `json:"upload_approximate,omitempty"`
	DownloadApproximate bool    `json:"download_approximate,omitempty"`
	DeltaUpload         float64 `json:"delta_upload"`
	DeltaDownload       float64 `json:"delta_download"`
	SuccessCount        int     `json:"success_count"`
	FailCount           int     `json:"fail_count"`
	AvgSeconds          int     `json:"avg_seconds"`
	ErrMsg              string  `json:"err_msg,omitempty"`
}

// SiteStatisticSummary 对齐原版 SiteStatistic v1.9.7 的全站点汇总快照。
type SiteStatisticSummary struct {
	TodayLabel          string             `json:"today_label"`
	Days                int                `json:"days"`
	SiteCount           int                `json:"site_count"`
	ActiveSiteCount     int                `json:"active_site_count"`
	TotalUploadBytes    float64            `json:"total_upload_bytes"`
	TotalDownloadBytes  float64            `json:"total_download_bytes"`
	AverageRatio        float64            `json:"average_ratio"`
	TotalSeeding        float64            `json:"total_seeding"`
	TotalSeedingSize    float64            `json:"total_seeding_size"`
	TotalBonus          float64            `json:"total_bonus"`
	TodayUploadDelta    float64            `json:"today_upload_delta"`
	TodayDownloadDelta  float64            `json:"today_download_delta"`
	DeltaUploadBytes    float64            `json:"delta_upload_bytes"`
	DeltaDownloadBytes  float64            `json:"delta_download_bytes"`
	UploadApproximate   bool               `json:"upload_approximate,omitempty"`
	DownloadApproximate bool               `json:"download_approximate,omitempty"`
	UpdatedAt           string             `json:"updated_at"`
	DailyTrend          []SiteDailyDelta   `json:"daily_trend"`
	Sites               []SiteStatisticRow `json:"sites"`
}

// SiteStatisticProvider 为「站点数据统计」插件提供实时聚合统计数据。
type SiteStatisticProvider func(ctx context.Context, days int) (SiteStatisticSummary, error)

// SiteRefreshByDomainFunc 对齐原版 SiteStatistic.refresh_by_domain API。
type SiteRefreshByDomainFunc func(ctx context.Context, domain string) (map[string]any, error)

func siteStatisticDefinition(services Services) Definition {
	provider := services.SiteStatisticSnapshot
	refreshByDomain := services.SiteRefreshByDomain
	return Definition{
		Manifest: Manifest{
			ID:          PluginSiteStatistic,
			Name:        "站点数据统计",
			Author:      "lightolly,jxxghp",
			AuthorURL:   "https://github.com/lightolly",
			Version:     "1.9.7",
			Icon:        "statistic.png",
			Level:       2,
			Label:       "站点,仪表板",
			Description: "站点统计数据图表。",
			Fields: []Field{
				{Key: "enabled", Label: "启用插件", Type: FieldBoolean, Default: true},
				{Key: "onlyonce", Label: "立即运行一次", Type: FieldBoolean, Default: false, Help: "开启后保存即刻触发一次全站点数据刷新并自动复位"},
				{
					Key:     "dashboard_type",
					Label:   "仪表板组件",
					Type:    FieldSelect,
					Default: "all",
					Options: []Option{
						{Value: "today", Label: "今日数据"},
						{Value: "total", Label: "汇总数据"},
						{Value: "all", Label: "所有数据"},
					},
				},
				{
					Key:     "notify_type",
					Label:   "数据刷新时发送通知",
					Type:    FieldSelect,
					Default: "none",
					Options: []Option{
						{Value: "none", Label: "不发送"},
						{Value: "inc", Label: "今日增量数据"},
						{Value: "all", Label: "累计全量数据"},
					},
				},
			},
		},
		Actions: map[string]ActionFunc{ActionRun: services.SiteStatistic},
		WorkflowActions: []WorkflowActionSpec{
			{ID: ActionRun, Name: "刷新站点数据统计", Description: "触发站点用户数据刷新并汇总上传/下载/做种/魔力统计", Action: ActionRun},
		},
		Events: map[string]EventHandler{
			"site.refreshed": func(ctx context.Context, in EventInput) error {
				if in.Data != nil {
					_ = in.Data.Set(ctx, PluginSiteStatistic, "last_event", map[string]any{
						"event_type": in.EventType,
						"payload":    in.Payload,
					})
					if provider != nil {
						if summary, err := provider(ctx, 7); err == nil {
							_ = in.Data.Set(ctx, PluginSiteStatistic, "summary", summary)
						}
					}
				}
				if services.SiteStatisticNotify != nil {
					return services.SiteStatisticNotify(ctx, in)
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
					summary := loadSiteStatisticSummary(ctx, req.Data, provider, 7)
					return APIResponse{Status: 200, Data: summary}, nil
				},
			},
			{
				Method:      "GET",
				Path:        "refresh_by_domain",
				Summary:     "刷新站点数据",
				Description: "刷新对应域名的站点数据（对齐原版 SiteStatistic.refresh_by_domain）",
				Handler: func(ctx context.Context, req APIRequest) (APIResponse, error) {
					domain := strings.TrimSpace(req.Query["domain"])
					if domain == "" {
						return APIResponse{Status: 200, Data: map[string]any{"success": false, "message": "缺少 domain 参数"}}, nil
					}
					if refreshByDomain == nil {
						return APIResponse{Status: 200, Data: map[string]any{"success": false, "message": "站点刷新服务未接线"}}, nil
					}
					res, err := refreshByDomain(ctx, domain)
					if err != nil {
						return APIResponse{Status: 200, Data: map[string]any{"success": false, "message": err.Error()}}, nil
					}
					return APIResponse{Status: 200, Data: res}, nil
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
	// 与原版一致：按上传量降序排列。
	sort.SliceStable(summary.Sites, func(i, j int) bool {
		return summary.Sites[i].UploadBytes > summary.Sites[j].UploadBytes
	})
	return summary
}

// buildSiteStatisticElements 1:1 复刻原版 SiteStatistic.__get_total_elements：
// - dashboard="total"/"all": 4 张带官方图标（upload/download/seed/database）的 tonal 汇总卡
// - dashboard="today"/"all": 左右两张 VApexChart 饼图（上传增量 / 下载增量，单位 GB）
// - 若存在疑似 PB 舍入字段，顶部插入原版精度说明 VAlert。
func buildSiteStatisticElements(summary SiteStatisticSummary, dashboard string) []map[string]any {
	if dashboard == "" {
		dashboard = "today"
	}
	elements := make([]map[string]any, 0, 8)

	// 1. PB 近似精度提示（仅在疑似 PB 舍入时显示，对齐原版 lines 911-934）。
	var precisionDetails []map[string]any
	for _, row := range summary.Sites {
		if row.UploadApproximate {
			precisionDetails = append(precisionDetails, map[string]any{
				"component": "div",
				"text": fmt.Sprintf("%s 上传（%s → %s）：%s",
					row.Name, row.PrevDay, row.UpdatedDay,
					formatSiteTraffic(row.TodayUploadDelta, true, true)),
			})
		}
		if row.DownloadApproximate {
			precisionDetails = append(precisionDetails, map[string]any{
				"component": "div",
				"text": fmt.Sprintf("%s 下载（%s → %s）：%s",
					row.Name, row.PrevDay, row.UpdatedDay,
					formatSiteTraffic(row.TodayDownloadDelta, true, true)),
			})
		}
	}
	if len(precisionDetails) > 0 {
		alertContent := make([]map[string]any, 0, len(precisionDetails)+1)
		alertContent = append(alertContent, map[string]any{"component": "div", "text": siteStatPrecisionNote})
		alertContent = append(alertContent, precisionDetails...)
		elements = append(elements, map[string]any{
			"component": "VCol",
			"props":     map[string]any{"cols": 12},
			"content": []map[string]any{
				{
					"component": "VAlert",
					"props":     map[string]any{"type": "info", "variant": "tonal", "class": "text-break"},
					"content":   alertContent,
				},
			},
		})
	}

	// 2. 4 张带官方图标的汇总卡片（对齐原版 lines 509-796）。
	if dashboard == "total" || dashboard == "all" {
		elements = append(elements,
			v2StatIconCard("/plugin_icon/upload.png", "总上传量", formatSiteTraffic(summary.TotalUploadBytes, summary.UploadApproximate, false)),
			v2StatIconCard("/plugin_icon/download.png", "总下载量", formatSiteTraffic(summary.TotalDownloadBytes, summary.DownloadApproximate, false)),
			v2StatIconCard("/plugin_icon/seed.png", "总做种数", formatCommaInt(int64(math.Round(summary.TotalSeeding)))),
			v2StatIconCard("/plugin_icon/database.png", "总做种体积", formatSiteFilesize(summary.TotalSeedingSize)),
		)
	}

	// 3. 今日上传增量 & 今日下载增量两张 VApexChart 饼图（对齐原版 lines 800-907）。
	if dashboard == "today" || dashboard == "all" {
		uploadSites := make([]string, 0, len(summary.Sites))
		uploadDatas := make([]float64, 0, len(summary.Sites))
		downloadSites := make([]string, 0, len(summary.Sites))
		downloadDatas := make([]float64, 0, len(summary.Sites))

		for _, row := range summary.Sites {
			if row.HasUploadDelta && row.TodayUploadDelta > 0 {
				if gb := bytesToGB2(row.TodayUploadDelta); gb > 0 {
					label := row.Name
					if row.UploadApproximate {
						label = "≈ " + label
					}
					uploadSites = append(uploadSites, label)
					uploadDatas = append(uploadDatas, gb)
				}
			}
			if row.HasDownloadDelta && row.TodayDownloadDelta > 0 {
				if gb := bytesToGB2(row.TodayDownloadDelta); gb > 0 {
					label := row.Name
					if row.DownloadApproximate {
						label = "≈ " + label
					}
					downloadSites = append(downloadSites, label)
					downloadDatas = append(downloadDatas, gb)
				}
			}
		}

		todayUploadGB := round2(sumFloats(uploadDatas))
		todayDownloadGB := round2(sumFloats(downloadDatas))
		todayLabel := summary.TodayLabel
		if todayLabel == "" {
			todayLabel = "今日"
		}
		upApproxPrefix := ""
		if summary.UploadApproximate {
			upApproxPrefix = "≈ "
		}
		dnApproxPrefix := ""
		if summary.DownloadApproximate {
			dnApproxPrefix = "≈ "
		}

		elements = append(elements,
			v2DeltaPieChartCol(
				fmt.Sprintf("上传增量（%s）共 %s%g GB", todayLabel, upApproxPrefix, todayUploadGB),
				uploadSites,
				uploadDatas,
			),
			v2DeltaPieChartCol(
				fmt.Sprintf("下载增量（%s）共 %s%g GB", todayLabel, dnApproxPrefix, todayDownloadGB),
				downloadSites,
				downloadDatas,
			),
		)
	}

	return elements
}

func v2StatIconCard(iconSrc, label, value string) map[string]any {
	return map[string]any{
		"component": "VCol",
		"props":     map[string]any{"cols": 6, "md": 3},
		"content": []map[string]any{
			{
				"component": "VCard",
				"props":     map[string]any{"variant": "tonal"},
				"content": []map[string]any{
					{
						"component": "VCardText",
						"props":     map[string]any{"class": "d-flex align-center"},
						"content": []map[string]any{
							{
								"component": "VAvatar",
								"props":     map[string]any{"rounded": true, "variant": "text", "class": "me-3"},
								"content": []map[string]any{
									{
										"component": "VImg",
										"props":     map[string]any{"src": iconSrc},
									},
								},
							},
							{
								"component": "div",
								"content": []map[string]any{
									{"component": "span", "props": map[string]any{"class": "text-caption"}, "text": label},
									{
										"component": "div",
										"props":     map[string]any{"class": "d-flex align-center flex-wrap"},
										"content": []map[string]any{
											{"component": "span", "props": map[string]any{"class": "text-h6"}, "text": value},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func v2DeltaPieChartCol(title string, labels []string, series []float64) map[string]any {
	return map[string]any{
		"component": "VCol",
		"props":     map[string]any{"cols": 12, "md": 6},
		"content": []map[string]any{
			{
				"component": "VApexChart",
				"props": map[string]any{
					"height": 300,
					"options": map[string]any{
						"chart":  map[string]any{"type": "pie"},
						"labels": labels,
						"title":  map[string]any{"text": title},
						"legend": map[string]any{"show": true},
						"plotOptions": map[string]any{
							"pie": map[string]any{"expandOnClick": false},
						},
						"noData": map[string]any{"text": "暂无数据"},
					},
					"series": series,
				},
			},
		},
	}
}

// renderSiteStatisticDashboard 1:1 复刻原版 SiteStatistic.get_dashboard（cols=12，按 dashboard_type 渲染）。
func renderSiteStatisticDashboard(
	ctx context.Context,
	in DashboardInput,
	provider SiteStatisticProvider,
) (*DashboardWidget, error) {
	summary := loadSiteStatisticSummary(ctx, in.Data, provider, 7)
	dashboardType, _ := in.Plugin.Config["dashboard_type"].(string)
	if strings.TrimSpace(dashboardType) == "" {
		dashboardType = "all"
	}
	return &DashboardWidget{
		ID:         in.Plugin.ID,
		Name:       in.Plugin.Name,
		Key:        in.Key,
		RenderMode: "vuetify",
		Cols:       map[string]any{"cols": 12},
		Attrs: map[string]any{
			"title":   "站点数据统计",
			"border":  true,
			"refresh": 300,
		},
		Elements: []map[string]any{
			{
				"component": "VRow",
				"content":   buildSiteStatisticElements(summary, dashboardType),
			},
		},
	}, nil
}

// renderSiteStatisticPage 1:1 复刻原版 SiteStatistic.get_page：
// 4 张官方图标汇总卡 + 2 张上传/下载增量饼图 + 原版 10 列 hover 明细表。
func renderSiteStatisticPage(
	ctx context.Context,
	in PageInput,
	provider SiteStatisticProvider,
) ([]map[string]any, error) {
	summary := loadSiteStatisticSummary(ctx, in.Data, provider, 7)
	if len(summary.Sites) == 0 {
		return []map[string]any{
			{
				"component": "div",
				"text":      "暂无数据",
				"props":     map[string]any{"class": "text-center"},
			},
		}, nil
	}

	headers := []string{"站点", "数据日期", "用户名", "用户等级", "上传量", "下载量", "分享率", "魔力值", "做种数", "做种体积"}
	headerCells := make([]map[string]any, 0, len(headers))
	for _, h := range headers {
		headerCells = append(headerCells, map[string]any{
			"component": "th",
			"props":     map[string]any{"class": "text-start ps-4"},
			"text":      h,
		})
	}

	tableRows := make([]map[string]any, 0, len(summary.Sites))
	for _, row := range summary.Sites {
		cells := []map[string]any{
			{"component": "td", "props": map[string]any{"class": "whitespace-nowrap break-keep text-high-emphasis"}, "text": row.Name},
			{"component": "td", "text": row.UpdatedDay},
			{"component": "td", "text": row.Username},
			{"component": "td", "text": row.UserLevel},
			{"component": "td", "props": map[string]any{"class": "text-success"}, "text": formatSiteTraffic(row.UploadBytes, row.UploadApproximate, false)},
			{"component": "td", "props": map[string]any{"class": "text-error"}, "text": formatSiteTraffic(row.DownloadBytes, row.DownloadApproximate, false)},
			{"component": "td", "text": formatRatio(row.Ratio)},
			{"component": "td", "text": formatBonusComma(row.Bonus)},
			{"component": "td", "text": strconv.FormatInt(int64(math.Round(row.Seeding)), 10)},
			{"component": "td", "text": formatSiteFilesize(row.SeedingSize)},
		}
		tableRows = append(tableRows, map[string]any{
			"component": "tr",
			"props":     map[string]any{"class": "text-sm"},
			"content":   cells,
		})
	}

	content := append(buildSiteStatisticElements(summary, "all"), map[string]any{
		"component": "VCol",
		"props":     map[string]any{"cols": 12},
		"content": []map[string]any{
			{
				"component": "VTable",
				"props":     map[string]any{"hover": true},
				"content": []map[string]any{
					{"component": "thead", "content": headerCells},
					{"component": "tbody", "content": tableRows},
				},
			},
		},
	})

	return []map[string]any{
		{
			"component": "VRow",
			"content":   content,
		},
	}, nil
}

// IsSiteTrafficPBApproximate 复刻原版 SiteStatistic.__get_approximate_fields 的 PB 舍入检测逻辑。
func IsSiteTrafficPBApproximate(prev, curr float64) bool {
	if curr < prev || math.IsNaN(prev) || math.IsNaN(curr) || math.IsInf(prev, 0) || math.IsInf(curr, 0) {
		return false
	}
	const pbThreshold = 1000.0 * 1024 * 1024 * 1024 * 1024 // 1000 TiB
	for _, value := range []float64{prev, curr} {
		if value < pbThreshold {
			return false
		}
		diff := math.Abs(value - math.Round(value/siteStatPBStep)*siteStatPBStep)
		ulp := math.Nextafter(value, math.Inf(1)) - value
		if diff > math.Max(1, 2*ulp) {
			return false
		}
	}
	return true
}

func formatSiteTraffic(size float64, approximate, increment bool) string {
	if approximate && increment && size == 0 {
		return "≈ 读数未变（实际增量未知）"
	}
	prefix := ""
	if approximate {
		prefix = "≈ "
	}
	return prefix + formatSiteFilesize(size)
}

func formatSiteFilesize(size float64) string {
	if size <= 0 || math.IsNaN(size) || math.IsInf(size, 0) {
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
	case size >= pib:
		return fmt.Sprintf("%.2fPB", size/pib)
	case size >= tib:
		return fmt.Sprintf("%.2fT", size/tib)
	case size >= gib:
		return fmt.Sprintf("%.2fG", size/gib)
	case size >= mib:
		return fmt.Sprintf("%.2fM", size/mib)
	case size >= kib:
		return fmt.Sprintf("%.2fK", size/kib)
	default:
		return fmt.Sprintf("%.0fB", size)
	}
}

func formatBonusComma(bonus float64) string {
	if math.IsNaN(bonus) || math.IsInf(bonus, 0) {
		return "0.0"
	}
	neg := bonus < 0
	if neg {
		bonus = -bonus
	}
	formatted := fmt.Sprintf("%.1f", bonus)
	parts := strings.SplitN(formatted, ".", 2)
	intPart := formatCommaString(parts[0])
	if neg {
		intPart = "-" + intPart
	}
	return intPart + "." + parts[1]
}

func formatCommaInt(n int64) string {
	if n < 0 {
		return "-" + formatCommaString(strconv.FormatInt(-n, 10))
	}
	return formatCommaString(strconv.FormatInt(n, 10))
}

func formatCommaString(digits string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	rem := n % 3
	if rem > 0 {
		b.WriteString(digits[:rem])
	}
	for i := rem; i < n; i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

func bytesToGB2(b float64) float64 {
	if b <= 0 {
		return 0
	}
	return math.Round(b/(1024*1024*1024)*100) / 100
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func sumFloats(vals []float64) float64 {
	total := 0.0
	for _, v := range vals {
		total += v
	}
	return total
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
