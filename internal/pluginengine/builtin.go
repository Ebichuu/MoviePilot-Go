package pluginengine

import "context"

// 内置 Go 原生插件 ID。这些功能本身已经在 Go 侧实现（站点签到、自动备份、RSS、
// 订阅、媒体库同步、站点数据统计、自动订阅助手），本包提供完整 Go 原生插件形态：
// 清单、安装/启停、配置、仪表板、详情页、事件钩子、工作流动作、KV 持久化与自定义 API 入口。
const (
	PluginSiteSignIn            = "site_signin"
	PluginCloudBackup           = "cloud_backup"
	PluginRSSEnhance            = "rss_enhance"
	PluginSubscriptionAssistant = "subscription_assistant"
	PluginMediaLibrarySync      = "media_library_sync"
	PluginSiteStatistic         = "site_statistic"
	PluginAutoSubscribe         = "auto_subscribe"
)

// ActionRun 是本包约定的统一动作名：执行一次完整流程（手工触发或定时触发）。
const ActionRun = "run"

// Capability 是插件能力的实现签名。实现方拿到的 Config 已按清单校验并补齐默认值。
// 它与 ActionFunc 是同一个类型，只是名字在「注册」与「实现」两个语境下更好读。
type Capability = ActionFunc

// Services 注入内置原生插件背后的真实能力。字段为 nil 表示尚未接线，
// 对应动作返回 ErrServiceUnavailable：如实上报「还没接」，而不是假装执行成功。
type Services struct {
	SignInAll             Capability
	Backup                Capability
	EnhanceRSS            Capability
	AssistSubscription    Capability
	SyncMediaServers      Capability
	SiteStatistic         Capability
	SiteStatisticSnapshot SiteStatisticProvider
	SiteStatisticNotify   EventHandler
	SiteRefreshByDomain   SiteRefreshByDomainFunc
	AutoSubscribe         Capability
	AutoSubscribeHandler  AutoSubscribeAPIHandler
}

// BuiltinDefinitions 返回 5 个原生插件的完整定义（含配置表单、工作流动作、事件监听、仪表板与详情页）。
func BuiltinDefinitions(services Services) []Definition {
	return []Definition{
		{
			Manifest: Manifest{
				ID:          PluginSiteSignIn,
				Name:        "站点自动签到",
				Author:      "moviepilot-go",
				AuthorURL:   "https://github.com/Ebichuu",
				Version:     "1.0.0",
				Icon:        "Cookiecloud_A.png",
				Level:       1,
				Label:       "站点",
				Description: "按间隔对所有已配置站点执行登录保活与签到，结果如实上报成功/跳过/失败数量。",
				Fields: []Field{
					{Key: "interval_hours", Label: "执行间隔（小时）", Type: FieldInteger, Default: int64(24), Required: true},
					{Key: "notify", Label: "执行后发送通知", Type: FieldBoolean, Default: false},
				},
			},
			Actions: map[string]ActionFunc{ActionRun: services.SignInAll},
			WorkflowActions: []WorkflowActionSpec{
				{ID: ActionRun, Name: "执行站点签到", Description: "触发一轮全站点自动签到任务", Action: ActionRun},
			},
			Events: map[string]EventHandler{
				"site.refreshed": builtinEventRecorder(PluginSiteSignIn),
			},
			Dashboards: []DashboardSpec{
				{Key: "status", Name: "站点自动签到", Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return builtinDashboardWidget(in)
				}},
			},
			Page: builtinStatusPage,
			APIs: []APIEndpoint{builtinStatusAPI(PluginSiteSignIn)},
		},
		{
			Manifest: Manifest{
				ID:          PluginCloudBackup,
				Name:        "自动备份",
				Author:      "moviepilot-go",
				AuthorURL:   "https://github.com/Ebichuu",
				Version:     "1.0.0",
				Icon:        "backup.png",
				Level:       1,
				Label:       "系统",
				Description: "备份数据库与配置并按份数保留，超出 keep 的旧备份会被清理。",
				Fields: []Field{
					{Key: "interval_hours", Label: "执行间隔（小时）", Type: FieldInteger, Default: int64(24), Required: true, Help: "最短 1 小时；保存后立即重建备份周期任务"},
					{Key: "keep", Label: "保留份数", Type: FieldInteger, Default: int64(7), Required: true},
					{Key: "path", Label: "备份目录", Type: FieldString, Default: "", Help: "留空表示使用默认备份目录"},
					{Key: "encrypted", Label: "加密备份", Type: FieldBoolean, Default: true},
				},
			},
			Actions: map[string]ActionFunc{ActionRun: services.Backup},
			WorkflowActions: []WorkflowActionSpec{
				{ID: ActionRun, Name: "执行系统备份", Description: "按插件配置触发一次数据库与配置备份", Action: ActionRun},
			},
			Dashboards: []DashboardSpec{
				{Key: "status", Name: "自动备份", Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return builtinDashboardWidget(in)
				}},
			},
			Page: builtinStatusPage,
			APIs: []APIEndpoint{builtinStatusAPI(PluginCloudBackup)},
		},
		{
			Manifest: Manifest{
				ID:          PluginRSSEnhance,
				Name:        "RSS 增强",
				Author:      "moviepilot-go",
				AuthorURL:   "https://github.com/Ebichuu",
				Version:     "1.0.0",
				Icon:        "FreshRSS.png",
				Level:       1,
				Label:       "订阅",
				Description: "对已添加的 RSS 源做二次过滤与匹配增强，不改变订阅本身的判定结果。",
				// 这里刻意不放「轮询间隔」：RSS 增量扫描的周期属于系统设置
				// （subscribe.rss_interval），插件再存一份会出现两个真相。
				Fields: []Field{
					{Key: "free_only", Label: "只看免费/优惠种子", Type: FieldBoolean, Default: false},
					{Key: "keyword_filter", Label: "关键词过滤", Type: FieldString, Default: "", Help: "多个关键词用英文逗号分隔，留空表示不过滤"},
				},
			},
			Actions: map[string]ActionFunc{ActionRun: services.EnhanceRSS},
			WorkflowActions: []WorkflowActionSpec{
				{ID: ActionRun, Name: "触发 RSS 增量扫描", Description: "立即执行一次 RSS 增量轮询与过滤增强", Action: ActionRun},
			},
			Dashboards: []DashboardSpec{
				{Key: "status", Name: "RSS 增强", Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return builtinDashboardWidget(in)
				}},
			},
			Page: builtinStatusPage,
			APIs: []APIEndpoint{builtinStatusAPI(PluginRSSEnhance)},
		},
		{
			Manifest: Manifest{
				ID:          PluginSubscriptionAssistant,
				Name:        "订阅助手",
				Author:      "moviepilot-go",
				AuthorURL:   "https://github.com/Ebichuu",
				Version:     "1.0.0",
				Icon:        "clouddisk.png",
				Level:       1,
				Label:       "订阅",
				Description: "为已完成的订阅做洗版与缺集补全，触发条件与订阅自身的质量规则一致。",
				Fields: []Field{
					{Key: "best_version", Label: "自动洗版", Type: FieldBoolean, Default: true},
					{Key: "missing_episode", Label: "补全缺集", Type: FieldBoolean, Default: true},
					{Key: "max_retry", Label: "单次最大重试", Type: FieldInteger, Default: int64(3), Required: true},
				},
			},
			Actions: map[string]ActionFunc{ActionRun: services.AssistSubscription},
			WorkflowActions: []WorkflowActionSpec{
				{ID: ActionRun, Name: "触发订阅精准搜索", Description: "对活动订阅执行一次精准搜种与补全", Action: ActionRun},
			},
			Events: map[string]EventHandler{
				"download.completed": builtinEventRecorder(PluginSubscriptionAssistant),
			},
			Dashboards: []DashboardSpec{
				{Key: "status", Name: "订阅助手", Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return builtinDashboardWidget(in)
				}},
			},
			Page: builtinStatusPage,
			APIs: []APIEndpoint{builtinStatusAPI(PluginSubscriptionAssistant)},
		},
		{
			Manifest: Manifest{
				ID:          PluginMediaLibrarySync,
				Name:        "媒体库同步",
				Author:      "moviepilot-go",
				AuthorURL:   "https://github.com/Ebichuu",
				Version:     "1.0.0",
				Icon:        "Emby_A.png",
				Level:       1,
				Label:       "媒体库",
				Description: "把本地入库结果同步到媒体服务器并刷新条目缓存，按服务器名逐个执行。",
				// 刻意不放「同步间隔」：媒体库同步的周期由媒体服务器设置里的
				// 每服务器间隔决定，插件再存一份只会出现两个真相。
				Fields: []Field{
					{Key: "servers", Label: "服务器", Type: FieldString, Default: "", Help: "服务器名用英文逗号分隔，留空表示全部"},
					{Key: "notify", Label: "同步后发送通知", Type: FieldBoolean, Default: false},
				},
			},
			Actions: map[string]ActionFunc{ActionRun: services.SyncMediaServers},
			WorkflowActions: []WorkflowActionSpec{
				{ID: ActionRun, Name: "触发媒体库同步", Description: "将媒体服务器最新条目同步至本地缓存", Action: ActionRun},
			},
			Events: map[string]EventHandler{
				"organization.completed": builtinEventRecorder(PluginMediaLibrarySync),
				"webhook.message":        builtinEventRecorder(PluginMediaLibrarySync),
			},
			Dashboards: []DashboardSpec{
				{Key: "status", Name: "媒体库同步", Render: func(_ context.Context, in DashboardInput) (*DashboardWidget, error) {
					return builtinDashboardWidget(in)
				}},
			},
			Page: builtinStatusPage,
			APIs: []APIEndpoint{builtinStatusAPI(PluginMediaLibrarySync)},
		},
		siteStatisticDefinition(services),
		autoSubscribeDefinition(services),
	}
}

// NewBuiltinRegistry 注册 5 个内置原生插件及外部通过 RegisterModule 注册的 Go 模块，并恢复持久化状态。
//
// 返回的 error 非 nil 时注册表依然可用：它表示部分插件的历史配置与当前清单不符，
// 已经回退到默认值。调用方应当把这种情况记为告警并继续启动，而不是中断服务。
func NewBuiltinRegistry(ctx context.Context, store StateStore, services Services) (*Registry, error) {
	registry := NewRegistry(store)
	defs := BuiltinDefinitions(services)
	if extras := RegisteredModules(); len(extras) > 0 {
		defs = append(defs, extras...)
	}
	if err := registry.RegisterAll(defs); err != nil {
		return nil, err
	}
	if err := registry.Restore(ctx); err != nil {
		return registry, err
	}
	return registry, nil
}
