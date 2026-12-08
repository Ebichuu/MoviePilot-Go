package pluginengine

import (
	"context"
	"sync"
	"time"
)

// maxExecutionHistory 控制每个插件在内存中保留的最近执行/事件记录条数。
const maxExecutionHistory = 20

// DashboardMeta 对齐 V2 GET /plugin/dashboard/meta 的单条元信息。
type DashboardMeta struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Key  string `json:"key"`
}

// DashboardWidget 对齐 V2 schemas.PluginDashboard，供前端 Dashboard 直接渲染 Vuetify 卡片。
type DashboardWidget struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Key        string           `json:"key"`
	RenderMode string           `json:"render_mode"`
	Cols       map[string]any   `json:"cols"`
	Attrs      map[string]any   `json:"attrs"`
	Elements   []map[string]any `json:"elements"`
}

// DashboardInput 是插件渲染仪表板时收到的只读上下文快照。
type DashboardInput struct {
	Plugin    Plugin
	Key       string
	UserAgent string
	Data      DataStore
	History   []ExecutionRecord
}

// DashboardSpec 声明插件提供的一个仪表板卡片。
type DashboardSpec struct {
	Key    string
	Name   string
	Render func(ctx context.Context, in DashboardInput) (*DashboardWidget, error)
}

// PageInput 是插件渲染数据/状态详情页时收到的上下文。
type PageInput struct {
	Plugin  Plugin
	Data    DataStore
	History []ExecutionRecord
}

// PageFunc 返回 V2 前端 FormRender/PageRender 兼容的 Vuetify JSON 组件树。
type PageFunc func(ctx context.Context, in PageInput) ([]map[string]any, error)

// EventInput 传递给插件事件监听器的入参。
type EventInput struct {
	EventType string
	Username  string
	Payload   map[string]any
	Config    Config
	Data      DataStore
}

// EventHandler 处理域事件（对应 V2 @eventmanager.register）。
type EventHandler func(ctx context.Context, in EventInput) error

// WorkflowActionSpec 声明插件向 V2 工作流引擎暴露的扩展动作。
type WorkflowActionSpec struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Action      string         `json:"-"`
	Params      map[string]any `json:"kwargs,omitempty"`
}

// APIRequest 是插件自定义 HTTP 接口的纯 Go 入参（本包不依赖 net/http）。
type APIRequest struct {
	Method   string
	Endpoint string
	Query    map[string]string
	Body     map[string]any
	Config   Config
	Data     DataStore
	History  []ExecutionRecord
}

// APIResponse 是插件自定义 HTTP 接口的响应描述。
type APIResponse struct {
	Status int
	Data   any
}

// APIEndpoint 声明插件暴露的自定义 API 端点（挂载在 /api/v1/plugin/api/{plugin_id}/{path}）。
type APIEndpoint struct {
	Method      string
	Path        string
	Summary     string
	Description string
	Handler     func(ctx context.Context, req APIRequest) (APIResponse, error)
}

// ExecutionRecord 记录插件最近一次动作调用或事件触发的真实结果，供状态页与仪表板展示。
type ExecutionRecord struct {
	Action  string         `json:"action"`
	Trigger string         `json:"trigger"`
	At      time.Time      `json:"at"`
	Success bool           `json:"success"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// 全局 Go 原生插件模块注册表：允许外部 Go 插件包在 init() 中注册自己
// （类似 database/sql 驱动 / Caddy 模块的 Go 原生插件扩展模式）。
var (
	externalModulesMu sync.RWMutex
	externalModules   []Definition
)

// RegisterModule 注册一个外部 Go 原生插件模块，供 NewBuiltinRegistry 启动时自动装配。
func RegisterModule(def Definition) error {
	if err := def.Manifest.validate(); err != nil {
		return err
	}
	externalModulesMu.Lock()
	defer externalModulesMu.Unlock()
	for _, existing := range externalModules {
		if existing.Manifest.ID == def.Manifest.ID {
			return ErrPluginExists
		}
	}
	externalModules = append(externalModules, def)
	return nil
}

// RegisteredModules 返回已通过 RegisterModule 注册的外部 Go 插件副本。
func RegisteredModules() []Definition {
	externalModulesMu.RLock()
	defer externalModulesMu.RUnlock()
	return append([]Definition(nil), externalModules...)
}

// resetExternalModulesForTest 仅供本包单测隔离全局状态使用。
func resetExternalModulesForTest() {
	externalModulesMu.Lock()
	defer externalModulesMu.Unlock()
	externalModules = nil
}
