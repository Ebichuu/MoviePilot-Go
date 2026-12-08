package pluginengine

import (
	"context"
	"fmt"
	"strings"
)

// builtinDashboardWidget 为内置 Go 原生插件生成 V2 前端兼容的 Vuetify 仪表板卡片。
func builtinDashboardWidget(in DashboardInput) (*DashboardWidget, error) {
	statusText := "运行中"
	statusColor := "success"
	if !in.Plugin.Enabled {
		statusText = "已停用"
		statusColor = "secondary"
	}

	totalRuns := len(in.History)
	successRuns := 0
	lastSummary := "暂无执行记录"
	lastTime := "-"
	if totalRuns > 0 {
		for _, rec := range in.History {
			if rec.Success {
				successRuns++
			}
		}
		latest := in.History[0]
		lastSummary = latest.Message
		if !latest.At.IsZero() {
			lastTime = latest.At.Local().Format("2006-01-02 15:04:05")
		}
	}

	summaryItems := make([]map[string]any, 0, len(in.Plugin.Fields)+2)
	summaryItems = append(summaryItems, map[string]any{
		"component": "VListItem",
		"props": map[string]any{
			"title":    "运行状态",
			"subtitle": fmt.Sprintf("%s（最近 %d 次，成功 %d 次）", statusText, totalRuns, successRuns),
		},
	})
	summaryItems = append(summaryItems, map[string]any{
		"component": "VListItem",
		"props": map[string]any{
			"title":    "最近执行",
			"subtitle": fmt.Sprintf("%s · %s", lastTime, lastSummary),
		},
	})
	for _, field := range in.Plugin.Fields {
		summaryItems = append(summaryItems, map[string]any{
			"component": "VListItem",
			"props": map[string]any{
				"title":    field.Label,
				"subtitle": formatConfigValue(in.Plugin.Config[field.Key]),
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
			"title":    in.Plugin.Name,
			"subtitle": in.Plugin.Description,
			"refresh":  60,
			"border":   true,
		},
		Elements: []map[string]any{
			{
				"component": "div",
				"props":     map[string]any{"class": "d-flex align-center justify-space-between mb-2"},
				"content": []map[string]any{
					{
						"component": "VChip",
						"props": map[string]any{
							"color":   statusColor,
							"size":    "small",
							"variant": "tonal",
						},
						"text": statusText,
					},
					{
						"component": "span",
						"props":     map[string]any{"class": "text-caption text-medium-emphasis"},
						"text":      "Go 原生插件 v" + in.Plugin.Version,
					},
				},
			},
			{
				"component": "VList",
				"props":     map[string]any{"density": "compact", "lines": "one"},
				"content":   summaryItems,
			},
		},
	}, nil
}

// builtinStatusPage 为内置 Go 原生插件生成 V2 前端兼容的 Vuetify 详情/状态页面。
func builtinStatusPage(ctx context.Context, in PageInput) ([]map[string]any, error) {
	configRows := make([]map[string]any, 0, len(in.Plugin.Fields))
	for _, field := range in.Plugin.Fields {
		configRows = append(configRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": field.Label},
				{"component": "td", "text": field.Key},
				{"component": "td", "text": formatConfigValue(in.Plugin.Config[field.Key])},
			},
		})
	}

	historyRows := make([]map[string]any, 0, len(in.History))
	for _, rec := range in.History {
		status := "成功"
		if !rec.Success {
			status = "失败"
		}
		atText := "-"
		if !rec.At.IsZero() {
			atText = rec.At.Local().Format("2006-01-02 15:04:05")
		}
		historyRows = append(historyRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "text": atText},
				{"component": "td", "text": rec.Trigger + ":" + rec.Action},
				{"component": "td", "text": status},
				{"component": "td", "text": rec.Message},
			},
		})
	}
	if len(historyRows) == 0 {
		historyRows = append(historyRows, map[string]any{
			"component": "tr",
			"content": []map[string]any{
				{"component": "td", "props": map[string]any{"colspan": 4, "class": "text-center text-medium-emphasis"}, "text": "暂无执行或事件记录"},
			},
		})
	}

	var storedCount int
	if in.Data != nil {
		if stored, err := in.Data.List(ctx, in.Plugin.ID); err == nil {
			storedCount = len(stored)
		}
	}

	metaText := fmt.Sprintf("事件监听：%s ｜ 工作流动作：%d ｜ 持久化数据键：%d",
		joinOrNone(in.Plugin.EventTypes),
		len(in.Plugin.WorkflowActions),
		storedCount,
	)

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
								"type":    "info",
								"variant": "tonal",
								"title":   in.Plugin.Name + "（Go 原生插件）",
								"text":    metaText,
							},
						},
					},
				},
				{
					"component": "VCol",
					"props":     map[string]any{"cols": 12},
					"content": []map[string]any{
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
												{"component": "th", "text": "配置项"},
												{"component": "th", "text": "键"},
												{"component": "th", "text": "当前值"},
											},
										},
									},
								},
								{
									"component": "tbody",
									"content":   configRows,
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
								{
									"component": "tbody",
									"content":   historyRows,
								},
							},
						},
					},
				},
			},
		},
	}, nil
}

// builtinStatusAPI 为每个内置 Go 原生插件提供 `/api/v1/plugin/api/{id}/status` 实时状态查询接口。
func builtinStatusAPI(pluginID string) APIEndpoint {
	return APIEndpoint{
		Method:      "GET",
		Path:        "status",
		Summary:     "查询插件运行状态与最近执行记录",
		Description: "返回当前生效配置、持久化数据键与最近执行记录",
		Handler: func(ctx context.Context, req APIRequest) (APIResponse, error) {
			var data map[string]any
			if req.Data != nil {
				if loaded, err := req.Data.List(ctx, pluginID); err == nil {
					data = loaded
				}
			}
			if data == nil {
				data = map[string]any{}
			}
			return APIResponse{
				Status: 200,
				Data: map[string]any{
					"plugin_id": pluginID,
					"config":    req.Config,
					"data":      data,
					"history":   req.History,
				},
			}, nil
		},
	}
}

// builtinEventRecorder 在插件收到订阅事件时将最新事件摘要持久化到插件 KV 存储中。
func builtinEventRecorder(pluginID string) EventHandler {
	return func(ctx context.Context, in EventInput) error {
		if in.Data == nil {
			return nil
		}
		return in.Data.Set(ctx, pluginID, "last_event", map[string]any{
			"event_type": in.EventType,
			"username":   in.Username,
			"payload":    in.Payload,
		})
	}
}

func formatConfigValue(v any) string {
	switch typed := v.(type) {
	case nil:
		return "（未设置）"
	case string:
		if strings.TrimSpace(typed) == "" {
			return "（默认）"
		}
		return typed
	case bool:
		if typed {
			return "开启"
		}
		return "关闭"
	default:
		return fmt.Sprint(typed)
	}
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "无"
	}
	return strings.Join(items, ", ")
}
