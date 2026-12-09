package pluginengine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// ActionFunc 是插件动作的实现。入参里的 Config 已按清单校验并补齐默认值，
// 因此实现方可以直接使用，不需要再判空。
type ActionFunc func(ctx context.Context, in RunInput) (Result, error)

// RunInput 是一次动作调用的入参。
type RunInput struct {
	Config Config
	Args   map[string]any
	Data   DataStore
}

// Result 是动作的真实执行结果：Message 面向用户，Details 供日志与排障。
type Result struct {
	Message string
	Details map[string]any
}

// Definition 是注册插件时提交的完整定义。
type Definition struct {
	Manifest        Manifest
	Actions         map[string]ActionFunc
	WorkflowActions []WorkflowActionSpec
	Events          map[string]EventHandler
	Dashboards      []DashboardSpec
	Page            PageFunc
	APIs            []APIEndpoint
	// StaticFS 为 Vue 联邦插件内嵌的前端静态资源目录（对应 V2 `/plugin/file/{id}/*`）。
	StaticFS fs.FS
}

// PluginRemote 对应 V2 `GET /api/v1/plugin/remotes` 单条远程联邦模块描述。
type PluginRemote struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// Plugin 是对外可见的插件快照：不含函数，可安全交给 HTTP 层序列化。
type Plugin struct {
	ID           string
	Name         string
	Author       string
	AuthorURL    string
	Version      string
	Label        string
	Icon         string
	Description  string
	Level        int
	RenderMode   string
	RemoteAlias  string
	RemoteEntry  string
	Installed    bool
	Enabled      bool
	HasPage      bool
	HasDashboard bool
	Config       Config
	// Fields 是配置项声明，供 HTTP 层生成表单或文档；切片是副本，
	// 调用方改动不会影响注册表（Options 内的元素仍是共享值，但注册后不再变）。
	Fields          []Field
	Actions         []string
	WorkflowActions []WorkflowActionSpec
	EventTypes      []string
	APIEndpoints    []string
}

// record 是注册表内部的插件实例状态。
type record struct {
	manifest        Manifest
	actions         map[string]ActionFunc
	workflowActions []WorkflowActionSpec
	events          map[string]EventHandler
	dashboards      []DashboardSpec
	page            PageFunc
	apis            []APIEndpoint
	staticFS        fs.FS
	installed       bool
	enabled         bool
	config          Config
}

// clone 复制一份记录，供「先改副本、再落盘、最后提交」的写入流程使用。
func (r *record) clone() *record {
	return &record{
		manifest:        r.manifest,
		actions:         r.actions,
		workflowActions: r.workflowActions,
		events:          r.events,
		dashboards:      r.dashboards,
		page:            r.page,
		apis:            r.apis,
		staticFS:        r.staticFS,
		installed:       r.installed,
		enabled:         r.enabled,
		config:          cloneConfig(r.config),
	}
}

// persisted 提取需要落盘的部分。
func (r *record) persisted() PersistedState {
	return PersistedState{
		Installed: r.installed,
		Enabled:   r.enabled,
		Config:    cloneConfig(r.config),
	}
}

// plugin 生成对外快照，动作名与事件名排序保证输出稳定。
func (r *record) plugin() Plugin {
	actions := make([]string, 0, len(r.actions))
	for name := range r.actions {
		actions = append(actions, name)
	}
	sort.Strings(actions)

	eventTypes := make([]string, 0, len(r.events))
	for eventType := range r.events {
		eventTypes = append(eventTypes, eventType)
	}
	sort.Strings(eventTypes)

	apiEndpoints := make([]string, 0, len(r.apis))
	for _, ep := range r.apis {
		method := strings.ToUpper(strings.TrimSpace(ep.Method))
		if method == "" {
			method = "GET"
		}
		apiEndpoints = append(apiEndpoints, method+" "+normalizeEndpointPath(ep.Path))
	}
	sort.Strings(apiEndpoints)

	wfActions := make([]WorkflowActionSpec, 0, len(r.workflowActions))
	for _, spec := range r.workflowActions {
		wfActions = append(wfActions, WorkflowActionSpec{
			ID:          spec.ID,
			Name:        spec.Name,
			Description: spec.Description,
			Action:      spec.Action,
			Params:      cloneAnyMap(spec.Params),
		})
	}

	renderMode := strings.TrimSpace(r.manifest.RenderMode)
	if renderMode == "" {
		renderMode = "vuetify"
	}
	return Plugin{
		ID:              r.manifest.ID,
		Name:            r.manifest.Name,
		Author:          r.manifest.Author,
		AuthorURL:       r.manifest.AuthorURL,
		Version:         r.manifest.Version,
		Label:           r.manifest.Label,
		Icon:            r.manifest.Icon,
		Description:     r.manifest.Description,
		Level:           r.manifest.Level,
		RenderMode:      renderMode,
		RemoteAlias:     r.manifest.RemoteAlias,
		RemoteEntry:     r.manifest.RemoteEntry,
		Installed:       r.installed,
		Enabled:         r.enabled,
		HasPage:         r.page != nil,
		HasDashboard:    len(r.dashboards) > 0,
		Config:          cloneConfig(r.config),
		Fields:          append([]Field(nil), r.manifest.Fields...),
		Actions:         actions,
		WorkflowActions: wfActions,
		EventTypes:      eventTypes,
		APIEndpoints:    apiEndpoints,
	}
}

// ConfigListener 在配置成功写入后收到通知，用来把配置翻译成运行时效果
// （例如按 interval_hours 重建周期任务）。它没有返回值：配置已经落盘，
// 让它把 UpdateConfig 变成失败会让调用方以为没保存；失败由实现方自己记日志。
type ConfigListener func(ctx context.Context, id string, config Config)

// Registry 是原生插件的注册表。所有写操作先落盘再生效：保存失败时内存状态保持
// 原样，避免「界面显示已启用、重启后又变回去」这种不可解释的状态。
type Registry struct {
	mu        sync.RWMutex
	order     []string
	records   map[string]*record
	store     StateStore
	dataStore DataStore
	listener  ConfigListener
	history   map[string][]ExecutionRecord
	now       func() time.Time
}

// NewRegistry 创建注册表。store 传 nil 表示不落盘（进程内有效）。
func NewRegistry(store StateStore) *Registry {
	return &Registry{
		records:   make(map[string]*record),
		store:     store,
		dataStore: NewMemoryDataStore(),
		history:   make(map[string][]ExecutionRecord),
		now:       func() time.Time { return time.Now().UTC() },
	}
}

// SetDataStore 配置插件 KV 持久化存储；传 nil 时回退为进程内 MemoryDataStore。
func (r *Registry) SetDataStore(store DataStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if store == nil {
		r.dataStore = NewMemoryDataStore()
		return
	}
	r.dataStore = store
}

// DataStore 返回当前绑定的插件 KV 存储。
func (r *Registry) DataStore() DataStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.dataStore
}

// Register 注册一个插件。清单不合法或 ID 重复都会被拒绝。
func (r *Registry) Register(def Definition) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.validateDefinitionLocked(def); err != nil {
		return err
	}
	r.addLocked(def)
	return nil
}

// RegisterAll 批量注册：先整体校验，任何一个不合法就一个都不注册，
// 避免半批插件进入注册表后与持久化状态错位。
func (r *Registry) RegisterAll(defs []Definition) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	staged := make(map[string]struct{}, len(defs))
	for _, def := range defs {
		if err := r.validateDefinitionLocked(def); err != nil {
			return err
		}
		if _, dup := staged[def.Manifest.ID]; dup {
			return fmt.Errorf("%w: %s", ErrPluginExists, def.Manifest.ID)
		}
		staged[def.Manifest.ID] = struct{}{}
	}
	for _, def := range defs {
		r.addLocked(def)
	}
	return nil
}

func (r *Registry) validateDefinitionLocked(def Definition) error {
	if err := def.Manifest.validate(); err != nil {
		return err
	}
	if _, exists := r.records[def.Manifest.ID]; exists {
		return fmt.Errorf("%w: %s", ErrPluginExists, def.Manifest.ID)
	}
	for name, action := range def.Actions {
		if name == "" {
			return fmt.Errorf("%w: 插件 %s 存在空动作名", ErrInvalidManifest, def.Manifest.ID)
		}
		// nil 动作是合法的：表示能力尚未接线，调用时返回 ErrServiceUnavailable。
		_ = action
	}
	wfSeen := make(map[string]struct{}, len(def.WorkflowActions))
	for _, wf := range def.WorkflowActions {
		if strings.TrimSpace(wf.ID) == "" {
			return fmt.Errorf("%w: 插件 %s 存在空工作流动作 ID", ErrInvalidManifest, def.Manifest.ID)
		}
		if _, dup := wfSeen[wf.ID]; dup {
			return fmt.Errorf("%w: 插件 %s 的工作流动作 %s 重复", ErrInvalidManifest, def.Manifest.ID, wf.ID)
		}
		wfSeen[wf.ID] = struct{}{}
	}
	for eventType := range def.Events {
		if strings.TrimSpace(eventType) == "" {
			return fmt.Errorf("%w: 插件 %s 存在空事件订阅类型", ErrInvalidManifest, def.Manifest.ID)
		}
	}
	for _, dash := range def.Dashboards {
		if dash.Render == nil {
			return fmt.Errorf("%w: 插件 %s 的仪表板 %q 缺少渲染函数", ErrInvalidManifest, def.Manifest.ID, dash.Key)
		}
	}
	for _, ep := range def.APIs {
		if normalizeEndpointPath(ep.Path) == "" {
			return fmt.Errorf("%w: 插件 %s 存在空自定义接口路径", ErrInvalidManifest, def.Manifest.ID)
		}
		if ep.Handler == nil {
			return fmt.Errorf("%w: 插件 %s 的自定义接口 %s 缺少处理函数", ErrInvalidManifest, def.Manifest.ID, ep.Path)
		}
	}
	return nil
}

func (r *Registry) addLocked(def Definition) {
	r.records[def.Manifest.ID] = &record{
		manifest:        def.Manifest,
		actions:         def.Actions,
		workflowActions: append([]WorkflowActionSpec(nil), def.WorkflowActions...),
		events:          def.Events,
		dashboards:      append([]DashboardSpec(nil), def.Dashboards...),
		page:            def.Page,
		apis:            append([]APIEndpoint(nil), def.APIs...),
		staticFS:        def.StaticFS,
		config:          defaultsConfig(def.Manifest),
	}
	r.order = append(r.order, def.Manifest.ID)
}

// Remotes 返回所有已安装并启用且带有 Vue 联邦模块的插件清单（对应 V2 GET /plugin/remotes）。
func (r *Registry) Remotes() []PluginRemote {
	r.mu.RLock()
	defer r.mu.RUnlock()
	remotes := make([]PluginRemote, 0)
	for _, id := range r.order {
		rec := r.records[id]
		if rec == nil || !rec.installed {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(rec.manifest.RenderMode), "vue") {
			continue
		}
		entry := strings.TrimLeft(strings.TrimSpace(rec.manifest.RemoteEntry), "/")
		if entry == "" || rec.staticFS == nil {
			continue
		}
		remotes = append(remotes, PluginRemote{
			ID:  rec.manifest.ID,
			URL: "plugin/file/" + rec.manifest.ID + "/" + entry,
		})
	}
	return remotes
}

// ResolveID 将插件 ID 或 V2 别名（如 AutomaticSubscriptionAssistant）归一为注册表内的真实 ID。
func (r *Registry) ResolveID(idOrAlias string) (string, bool) {
	key := strings.TrimSpace(idOrAlias)
	if key == "" {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.records[key]; ok {
		return key, true
	}
	for id, rec := range r.records {
		if rec == nil {
			continue
		}
		if strings.EqualFold(id, key) || (rec.manifest.RemoteAlias != "" && strings.EqualFold(rec.manifest.RemoteAlias, key)) {
			return id, true
		}
	}
	return "", false
}

// ReadStaticFile 读取内嵌 Vue 联邦插件的静态资产（自动防御路径穿越）。
func (r *Registry) ReadStaticFile(idOrAlias, relPath string) ([]byte, bool) {
	resolvedID, ok := r.ResolveID(idOrAlias)
	if !ok {
		return nil, false
	}
	cleaned := path.Clean("/" + strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || strings.HasPrefix(cleaned, "..") {
		return nil, false
	}
	// 兼容请求带 frontend/ 前缀或直接从 dist/ 开始。
	candidates := []string{cleaned}
	if strings.HasPrefix(cleaned, "frontend/") {
		candidates = append(candidates, strings.TrimPrefix(cleaned, "frontend/"))
	}
	r.mu.RLock()
	rec := r.records[resolvedID]
	var staticFS fs.FS
	if rec != nil {
		staticFS = rec.staticFS
	}
	r.mu.RUnlock()
	if staticFS == nil {
		return nil, false
	}
	for _, candidate := range candidates {
		data, err := fs.ReadFile(staticFS, candidate)
		if err == nil {
			return data, true
		}
	}
	return nil, false
}

// Restore 读取持久化状态并套用到已注册的插件上。
// 清单变更导致旧配置不合法时，该插件回退到默认配置并把原因返回给调用方，
// 而不是让整张表加载失败。
func (r *Registry) Restore(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	state, err := r.store.Load(ctx)
	if err != nil {
		return fmt.Errorf("读取插件状态失败: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var problems []error
	for id, entry := range state {
		rec, ok := r.records[id]
		if !ok {
			// 插件被移除后遗留的状态：保留数据、不报错，等插件回来时仍可恢复。
			continue
		}
		config, err := normalizeConfig(rec.manifest, entry.Config)
		if err != nil {
			config = defaultsConfig(rec.manifest)
			problems = append(problems, fmt.Errorf("插件 %s 的已存配置已失效，回退默认值: %w", id, err))
		}
		rec.config = config
		if entry.Installed {
			rec.installed = true
			rec.enabled = entry.Enabled
		}
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	return nil
}

// List 按注册顺序返回全部插件快照。
func (r *Registry) List() []Plugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	plugins := make([]Plugin, 0, len(r.order))
	for _, id := range r.order {
		plugins = append(plugins, r.records[id].plugin())
	}
	return plugins
}

// Get 返回单个插件快照。
func (r *Registry) Get(id string) (Plugin, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rec, ok := r.records[id]
	if !ok {
		return Plugin{}, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	return rec.plugin(), nil
}

// Install 安装插件：已安装时是空操作，便于前端重复点击。
func (r *Registry) Install(ctx context.Context, id string) error {
	return r.update(ctx, id, func(rec *record) error {
		rec.installed = true
		return nil
	})
}

// SetConfigListener 安装配置变更回调；传 nil 表示取消。
func (r *Registry) SetConfigListener(listener ConfigListener) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listener = listener
}

// notifyConfig 在锁外回调，避免实现方反过来读注册表时死锁。
func (r *Registry) notifyConfig(ctx context.Context, id string, config Config) {
	r.mu.RLock()
	listener := r.listener
	r.mu.RUnlock()
	if listener == nil {
		return
	}
	listener(ctx, id, config)
}

// Uninstall 卸载插件：同时关闭它并清空配置、插件数据与运行记录，避免残留状态在重装后意外生效。
func (r *Registry) Uninstall(ctx context.Context, id string) error {
	var applied Config
	if err := r.update(ctx, id, func(rec *record) error {
		if !rec.installed {
			return nil
		}
		rec.installed = false
		rec.enabled = false
		rec.config = defaultsConfig(rec.manifest)
		applied = cloneConfig(rec.config)
		return nil
	}); err != nil {
		return err
	}
	// 卸载把配置打回默认值，周期任务也要跟着回到默认，否则会停在旧间隔上。
	// 本来就没装时 applied 为 nil：没有变化就不该回调。
	if applied != nil {
		r.mu.Lock()
		delete(r.history, id)
		ds := r.dataStore
		r.mu.Unlock()
		if ds != nil {
			_ = ds.DeleteAll(ctx, id)
		}
		r.notifyConfig(ctx, id, applied)
	}
	return nil
}

// Enable 启用插件。未安装的插件不允许启用。
func (r *Registry) Enable(ctx context.Context, id string) error {
	return r.update(ctx, id, func(rec *record) error {
		if !rec.installed {
			return fmt.Errorf("%w: %s", ErrPluginNotInstalled, id)
		}
		rec.enabled = true
		return nil
	})
}

// Disable 停用插件。未安装的插件同样可以调用，语义是「确保它是关的」。
func (r *Registry) Disable(ctx context.Context, id string) error {
	return r.update(ctx, id, func(rec *record) error {
		rec.enabled = false
		return nil
	})
}

// UpdateConfig 全量替换插件配置。未提供的可选项会丢弃，未提供且无默认值的
// 必填项会被拒绝。
func (r *Registry) UpdateConfig(ctx context.Context, id string, raw map[string]any) error {
	var applied Config
	if err := r.update(ctx, id, func(rec *record) error {
		if !rec.installed {
			return fmt.Errorf("%w: %s", ErrPluginNotInstalled, id)
		}
		config, err := normalizeConfig(rec.manifest, raw)
		if err != nil {
			return err
		}
		rec.config = config
		applied = cloneConfig(config)
		return nil
	}); err != nil {
		return err
	}
	r.notifyConfig(ctx, id, applied)
	return nil
}

// Run 执行插件动作。检查顺序固定：存在 → 已安装 → 已启用 → 动作存在 → 已接线，
// 这样调用方拿到的错误永远指向真正缺失的那一环。
func (r *Registry) Run(ctx context.Context, id, action string, args map[string]any) (Result, error) {
	return r.runWithTrigger(ctx, id, action, "action", args)
}

func (r *Registry) runWithTrigger(ctx context.Context, id, action, trigger string, args map[string]any) (Result, error) {
	if ctx == nil {
		return Result{}, fmt.Errorf("插件 %s 的动作 %s: 上下文不能为空", id, action)
	}
	r.mu.RLock()
	rec, ok := r.records[id]
	if !ok {
		r.mu.RUnlock()
		return Result{}, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	installed, enabled := rec.installed, rec.enabled
	config := cloneConfig(rec.config)
	handler, hasAction := rec.actions[action]
	ds := r.dataStore
	r.mu.RUnlock()
	if !installed {
		return Result{}, fmt.Errorf("%w: %s", ErrPluginNotInstalled, id)
	}
	if !enabled {
		return Result{}, fmt.Errorf("%w: %s", ErrPluginDisabled, id)
	}
	if !hasAction {
		return Result{}, fmt.Errorf("%w: 插件 %s 没有动作 %s", ErrUnknownAction, id, action)
	}
	if handler == nil {
		return Result{}, fmt.Errorf("%w: 插件 %s 的动作 %s", ErrServiceUnavailable, id, action)
	}
	result, err := handler(ctx, RunInput{Config: config, Args: args, Data: ds})
	r.recordExecution(id, ExecutionRecord{
		Action:  action,
		Trigger: trigger,
		At:      r.currentTime(),
		Success: err == nil,
		Message: executionMessage(result, err),
		Details: cloneAnyMap(result.Details),
	})
	return result, err
}

// History 返回插件最近的执行/事件记录（按时间倒序，最新在前）。
func (r *Registry) History(id string) []ExecutionRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entries := r.history[id]
	out := make([]ExecutionRecord, len(entries))
	for i := range entries {
		src := entries[len(entries)-1-i]
		src.Details = cloneAnyMap(src.Details)
		out[i] = src
	}
	return out
}

// DashboardMeta 返回所有已启用且声明了仪表板的插件元信息（对齐 V2 GET /plugin/dashboard/meta）。
func (r *Registry) DashboardMeta() []DashboardMeta {
	r.mu.RLock()
	defer r.mu.RUnlock()
	meta := make([]DashboardMeta, 0)
	for _, id := range r.order {
		rec := r.records[id]
		if !rec.installed || !rec.enabled || len(rec.dashboards) == 0 {
			continue
		}
		for _, dash := range rec.dashboards {
			name := strings.TrimSpace(dash.Name)
			if name == "" {
				name = rec.manifest.Name
			}
			meta = append(meta, DashboardMeta{
				ID:   id,
				Name: name,
				Key:  dash.Key,
			})
		}
	}
	return meta
}

// Dashboard 渲染指定插件的仪表板卡片（对齐 V2 GET /plugin/dashboard/{plugin_id}[/{key}]）。
func (r *Registry) Dashboard(ctx context.Context, id, key, userAgent string) (*DashboardWidget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.RLock()
	rec, ok := r.records[id]
	if !ok {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	if !rec.installed {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginNotInstalled, id)
	}
	if !rec.enabled {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginDisabled, id)
	}
	var target *DashboardSpec
	for i := range rec.dashboards {
		if rec.dashboards[i].Key == key {
			target = &rec.dashboards[i]
			break
		}
	}
	if target == nil && key == "" && len(rec.dashboards) > 0 {
		target = &rec.dashboards[0]
	}
	if target == nil {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s/%s", ErrDashboardNotFound, id, key)
	}
	snap := rec.plugin()
	ds := r.dataStore
	render := target.Render
	specKey := target.Key
	specName := target.Name
	r.mu.RUnlock()

	widget, err := render(ctx, DashboardInput{
		Plugin:    snap,
		Key:       specKey,
		UserAgent: userAgent,
		Data:      ds,
		History:   r.History(id),
	})
	if err != nil {
		return nil, err
	}
	if widget == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrDashboardNotFound, id, key)
	}
	if widget.ID == "" {
		widget.ID = snap.ID
	}
	if widget.Name == "" {
		if strings.TrimSpace(specName) != "" {
			widget.Name = specName
		} else {
			widget.Name = snap.Name
		}
	}
	if widget.Key == "" {
		widget.Key = specKey
	}
	if widget.RenderMode == "" {
		widget.RenderMode = "vuetify"
	}
	if widget.Cols == nil {
		widget.Cols = map[string]any{"cols": 12, "md": 6}
	}
	if widget.Attrs == nil {
		widget.Attrs = map[string]any{}
	}
	if widget.Elements == nil {
		widget.Elements = []map[string]any{}
	}
	return widget, nil
}

// Page 渲染指定插件的数据/状态页面（对齐 V2 GET /plugin/page/{plugin_id}）。
func (r *Registry) Page(ctx context.Context, id string) ([]map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.RLock()
	rec, ok := r.records[id]
	if !ok {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	if !rec.installed {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginNotInstalled, id)
	}
	if !rec.enabled {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPluginDisabled, id)
	}
	if rec.page == nil {
		r.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", ErrPageNotFound, id)
	}
	snap := rec.plugin()
	ds := r.dataStore
	pageFn := rec.page
	r.mu.RUnlock()

	elements, err := pageFn(ctx, PageInput{
		Plugin:  snap,
		Data:    ds,
		History: r.History(id),
	})
	if err != nil {
		return nil, err
	}
	if elements == nil {
		elements = []map[string]any{}
	}
	return elements, nil
}

// DispatchEvent 将域事件分发给所有已启用且订阅该事件类型（或 "*"）的插件。
// 单个插件 panic 或报错不会阻断其它插件。
func (r *Registry) DispatchEvent(ctx context.Context, eventType, username string, payload map[string]any) []error {
	if ctx == nil {
		ctx = context.Background()
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return nil
	}
	type subscriber struct {
		id      string
		config  Config
		handler EventHandler
	}
	r.mu.RLock()
	ds := r.dataStore
	eventNames := pluginEventAliases(eventType)
	subs := make([]subscriber, 0)
	for _, id := range r.order {
		rec := r.records[id]
		if !rec.installed || !rec.enabled || len(rec.events) == 0 {
			continue
		}
		var matched EventHandler
		for _, candidate := range eventNames {
			if h, ok := rec.events[candidate]; ok && h != nil {
				matched = h
				break
			}
		}
		if matched == nil {
			if h, ok := rec.events["*"]; ok && h != nil {
				matched = h
			}
		}
		if matched != nil {
			subs = append(subs, subscriber{id: id, config: cloneConfig(rec.config), handler: matched})
		}
	}
	r.mu.RUnlock()

	var errs []error
	for _, sub := range subs {
		err := invokeEventSafely(ctx, sub.handler, EventInput{
			EventType: eventType,
			Username:  username,
			Payload:   cloneAnyMap(payload),
			Config:    sub.config,
			Data:      ds,
		})
		msg := "已处理事件 " + eventType
		if err != nil {
			msg = err.Error()
			errs = append(errs, fmt.Errorf("插件 %s 处理事件 %s: %w", sub.id, eventType, err))
		}
		r.recordExecution(sub.id, ExecutionRecord{
			Action:  eventType,
			Trigger: "event",
			At:      r.currentTime(),
			Success: err == nil,
			Message: msg,
			Details: map[string]any{"event_type": eventType, "username": username},
		})
	}
	return errs
}

func invokeEventSafely(ctx context.Context, handler EventHandler, in EventInput) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("事件处理器发生 panic: %v", recovered)
		}
	}()
	return handler(ctx, in)
}

// pluginEventAliases 对齐 Go 内部域事件名与 V2 前端事件名（如 organization.completed ↔ transfer.complete）。
func pluginEventAliases(eventType string) []string {
	switch eventType {
	case "organization.completed":
		return []string{"organization.completed", "transfer.complete"}
	case "transfer.complete":
		return []string{"transfer.complete", "organization.completed"}
	case "subscribe.completed":
		return []string{"subscribe.completed", "subscribe.complete"}
	case "subscribe.complete":
		return []string{"subscribe.complete", "subscribe.completed"}
	default:
		return []string{eventType}
	}
}

// ListWorkflowActions 返回所有已启用插件暴露给工作流引擎的动作列表（严格对齐 V2 GET /workflow/plugin/actions）。
func (r *Registry) ListWorkflowActions(pluginID string) []map[string]any {
	pluginID = strings.TrimSpace(pluginID)
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string]any, 0)
	for _, id := range r.order {
		if pluginID != "" && id != pluginID {
			continue
		}
		rec := r.records[id]
		if !rec.installed || !rec.enabled || len(rec.workflowActions) == 0 {
			continue
		}
		actions := make([]map[string]any, 0, len(rec.workflowActions))
		for _, spec := range rec.workflowActions {
			item := map[string]any{
				"id":     spec.ID,
				"name":   spec.Name,
				"kwargs": cloneAnyMap(spec.Params),
			}
			if spec.Description != "" {
				item["description"] = spec.Description
			}
			actions = append(actions, item)
		}
		out = append(out, map[string]any{
			"plugin_id":   id,
			"plugin_name": rec.manifest.Name,
			"actions":     actions,
		})
	}
	return out
}

// InvokeWorkflowAction 供工作流 InvokePluginAction 节点调用指定插件的工作流动作。
func (r *Registry) InvokeWorkflowAction(ctx context.Context, pluginID, actionID string, params map[string]any) (Result, error) {
	pluginID = strings.TrimSpace(pluginID)
	actionID = strings.TrimSpace(actionID)
	r.mu.RLock()
	rec, ok := r.records[pluginID]
	if !ok {
		r.mu.RUnlock()
		return Result{}, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	targetAction := actionID
	merged := make(map[string]any, len(params))
	for _, spec := range rec.workflowActions {
		if spec.ID == actionID {
			if strings.TrimSpace(spec.Action) != "" {
				targetAction = spec.Action
			}
			for k, v := range spec.Params {
				merged[k] = v
			}
			break
		}
	}
	r.mu.RUnlock()
	for k, v := range params {
		merged[k] = v
	}
	return r.runWithTrigger(ctx, pluginID, targetAction, "workflow", merged)
}

// InvokeAPI 调用插件声明的自定义接口（挂载在 /api/v1/plugin/api/{plugin_id}/{endpoint}）。
func (r *Registry) InvokeAPI(
	ctx context.Context,
	pluginID, method, endpoint string,
	query map[string]string,
	body map[string]any,
) (APIResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	normPath := normalizeEndpointPath(endpoint)

	r.mu.RLock()
	rec, ok := r.records[pluginID]
	if !ok {
		r.mu.RUnlock()
		return APIResponse{}, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	if !rec.installed {
		r.mu.RUnlock()
		return APIResponse{}, fmt.Errorf("%w: %s", ErrPluginNotInstalled, pluginID)
	}
	if !rec.enabled && !strings.EqualFold(strings.TrimSpace(rec.manifest.RenderMode), "vue") {
		r.mu.RUnlock()
		return APIResponse{}, fmt.Errorf("%w: %s", ErrPluginDisabled, pluginID)
	}
	var handler func(context.Context, APIRequest) (APIResponse, error)
	for _, ep := range rec.apis {
		epMethod := strings.ToUpper(strings.TrimSpace(ep.Method))
		if epMethod == "" {
			epMethod = "GET"
		}
		if (epMethod == method || epMethod == "*") && normalizeEndpointPath(ep.Path) == normPath {
			handler = ep.Handler
			break
		}
	}
	if handler == nil {
		r.mu.RUnlock()
		return APIResponse{}, fmt.Errorf("%w: %s %s/%s", ErrAPINotFound, method, pluginID, normPath)
	}
	cfg := cloneConfig(rec.config)
	ds := r.dataStore
	r.mu.RUnlock()

	resp, err := handler(ctx, APIRequest{
		Method:   method,
		Endpoint: normPath,
		Query:    query,
		Body:     body,
		Config:   cfg,
		Data:     ds,
		History:  r.History(pluginID),
	})
	if err != nil {
		return APIResponse{}, err
	}
	if resp.Status <= 0 {
		resp.Status = 200
	}
	return resp, nil
}

// ListData 读取指定插件的所有持久化 KV 数据。
func (r *Registry) ListData(ctx context.Context, id string) (map[string]any, error) {
	if _, err := r.Get(id); err != nil {
		return nil, err
	}
	ds := r.DataStore()
	if ds == nil {
		return map[string]any{}, nil
	}
	return ds.List(ctx, id)
}

// ClearData 清空指定插件的所有持久化 KV 数据与内存运行历史。
func (r *Registry) ClearData(ctx context.Context, id string) error {
	if _, err := r.Get(id); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.history, id)
	ds := r.dataStore
	r.mu.Unlock()
	if ds != nil {
		return ds.DeleteAll(ctx, id)
	}
	return nil
}

func (r *Registry) recordExecution(id string, rec ExecutionRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := append(r.history[id], rec)
	if len(entries) > maxExecutionHistory {
		entries = entries[len(entries)-maxExecutionHistory:]
	}
	r.history[id] = entries
}

func (r *Registry) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now().UTC()
}

func executionMessage(res Result, err error) string {
	if err != nil {
		if strings.TrimSpace(res.Message) != "" {
			return res.Message + "（" + err.Error() + "）"
		}
		return err.Error()
	}
	if strings.TrimSpace(res.Message) != "" {
		return res.Message
	}
	return "执行成功"
}

func normalizeEndpointPath(path string) string {
	return strings.Trim(strings.TrimSpace(path), "/")
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// update 是唯一的写入路径：改副本 → 落盘 → 提交。
func (r *Registry) update(ctx context.Context, id string, apply func(*record) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrPluginNotFound, id)
	}
	candidate := rec.clone()
	if err := apply(candidate); err != nil {
		return err
	}
	if r.store != nil {
		state := make(map[string]PersistedState, len(r.records))
		for pluginID, entry := range r.records {
			state[pluginID] = entry.persisted()
		}
		state[id] = candidate.persisted()
		if err := r.store.Save(ctx, state); err != nil {
			return fmt.Errorf("保存插件状态失败: %w", err)
		}
	}
	r.records[id] = candidate
	return nil
}
