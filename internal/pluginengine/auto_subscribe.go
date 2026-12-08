package pluginengine

import "context"

// AutoSubscribeAPIHandler 承载「自动订阅助手（AutomaticSubscriptionAssistant v0.2.14）」
// 全部 16 条原版前端接口（对齐 Aqr-K/Moviepilot-Plugins）。
type AutoSubscribeAPIHandler func(ctx context.Context, req APIRequest) (APIResponse, error)

func autoSubscribeDefinition(services Services) Definition {
	apiHandler := services.AutoSubscribeHandler
	wrapAPI := func(method, endpoint, summary string) APIEndpoint {
		return APIEndpoint{
			Method:  method,
			Path:    endpoint,
			Summary: summary,
			Handler: func(ctx context.Context, req APIRequest) (APIResponse, error) {
				if apiHandler == nil {
					return APIResponse{Status: 200, Data: map[string]any{"code": 1, "message": "自动订阅助手服务未接线"}}, nil
				}
				return apiHandler(ctx, req)
			},
		}
	}

	return Definition{
		Manifest: Manifest{
			ID:          PluginAutoSubscribe,
			Name:        "自动订阅助手",
			Author:      "Aqr-K",
			AuthorURL:   "https://github.com/Aqr-K",
			Version:     "0.2.14",
			Icon:        "Auto_Subscribe_Assistant.png",
			Level:       1,
			Label:       "订阅",
			Description: "统一聚合豆瓣榜单/猫眼榜单/热门媒体/Mikan季度新番/奈飞Top10 等来源，可组合过滤后自动订阅。",
			RenderMode:  "vue",
			RemoteAlias: "AutomaticSubscriptionAssistant",
			RemoteEntry: "frontend/dist/assets/remoteEntry.js",
			// Vue 联邦模式的配置完全通过 /config JSON 接口存取，这里保留轻量镜像字段确保插件清单自洽。
			Fields: []Field{
				{Key: "enabled", Label: "启用插件", Type: FieldBoolean, Default: true},
			},
		},
		Actions: map[string]ActionFunc{ActionRun: services.AutoSubscribe},
		WorkflowActions: []WorkflowActionSpec{
			{ID: ActionRun, Name: "执行自动订阅助手全量来源", Description: "依次运行所有已启用的榜单来源（豆瓣/猫眼/热门媒体/Mikan/奈飞）并自动订阅", Action: ActionRun},
		},
		Events: map[string]EventHandler{
			"subscribe.completed": builtinEventRecorder(PluginAutoSubscribe),
		},
		Dashboards: []DashboardSpec{
			{
				Key:  "overview",
				Name: "自动订阅助手 · 订阅概览",
				Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return &DashboardWidget{
						ID:         in.Plugin.ID,
						Name:       "自动订阅助手 · 订阅概览",
						Key:        in.Key,
						RenderMode: "vue",
						Cols:       map[string]any{"cols": 12, "md": 6},
						Attrs: map[string]any{
							"border":   true,
							"title":    "自动订阅助手",
							"subtitle": "订阅概览",
							"refresh":  300,
						},
						Elements: nil,
					}, nil
				},
			},
		},
		// Vue 联邦模式页面由前端 Page.vue 渲染，这里声明非空 PageFunc 使 has_page=true。
		Page: func(_ context.Context, _ PageInput) ([]map[string]any, error) {
			return []map[string]any{}, nil
		},
		StaticFS: asaFrontendFS(),
		APIs: []APIEndpoint{
			wrapAPI("GET", "providers", "来源列表"),
			wrapAPI("GET", "config", "读取配置"),
			wrapAPI("POST", "config", "保存配置"),
			wrapAPI("GET", "status", "运行状态"),
			wrapAPI("POST", "run", "立即运行指定来源"),
			wrapAPI("POST", "providers/test", "来源连通性测试"),
			wrapAPI("GET", "history", "分页查询订阅历史"),
			wrapAPI("DELETE", "history", "删除单条历史"),
			wrapAPI("POST", "history/delete", "删除单条历史（前端）"),
			wrapAPI("POST", "history/batch-delete", "批量删除历史"),
			wrapAPI("POST", "history/recognize", "重新识别历史条目"),
			wrapAPI("GET", "subscribes", "本插件创建的订阅列表"),
			wrapAPI("POST", "subscribes/delete", "批量退订"),
			wrapAPI("POST", "subscribes/state", "批量暂停/恢复订阅"),
			wrapAPI("GET", "system/share", "读取订阅数据共享状态"),
			wrapAPI("POST", "system/share", "设置订阅数据共享状态"),
		},
	}
}
