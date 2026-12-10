package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const workflowTimeLayout = "2006-01-02 15:04:05"

// WorkflowEventTypeItem 对应 V2 `GET /api/v1/workflow/event_types` 返回条目。
type WorkflowEventTypeItem struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

// WorkflowService 是 16 条 `/api/v1/workflow/*` 路由的领域执行边界。
type WorkflowService interface {
	ListWorkflows(ctx context.Context) ([]workflow.Workflow, error)
	GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error)
	CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error)
	GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error)
	UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error)
	DeleteWorkflow(ctx context.Context, id int) (bool, error)
	RunWorkflow(ctx context.Context, id int, fromBegin bool) (bool, string)
	StartWorkflow(ctx context.Context, id int) (bool, string)
	PauseWorkflow(ctx context.Context, id int) (bool, string)
	ResetWorkflow(ctx context.Context, id int) (bool, string)
	ListActions() []workflow.ActionDescriptor
	ListPluginActions(pluginID string) []map[string]any
	ListShares(ctx context.Context, name string, page, count int) ([]workflow.WorkflowShare, error)
	ShareWorkflow(ctx context.Context, share workflow.WorkflowShare) (bool, string)
	DeleteShare(ctx context.Context, shareID int) (bool, string)
	ForkWorkflowNotify(ctx context.Context, shareID int)
}

var defaultWorkflowEventTypes = []WorkflowEventTypeItem{
	{Title: "插件重载", Value: "plugin.reload"},
	{Title: "触发插件动作", Value: "plugin.action"},
	{Title: "触发插件事件", Value: "plugin.triggered"},
	{Title: "执行命令", Value: "command.excute"},
	{Title: "站点已删除", Value: "site.deleted"},
	{Title: "站点已更新", Value: "site.updated"},
	{Title: "站点已刷新", Value: "site.refreshed"},
	{Title: "整理完成", Value: "transfer.complete"},
	{Title: "整理失败", Value: "transfer.failed"},
	{Title: "字幕整理完成", Value: "transfer.subtitle.complete"},
	{Title: "字幕整理失败", Value: "transfer.subtitle.failed"},
	{Title: "音频整理完成", Value: "transfer.audio.complete"},
	{Title: "音频整理失败", Value: "transfer.audio.failed"},
	{Title: "添加下载", Value: "download.added"},
	{Title: "删除历史记录", Value: "history.deleted"},
	{Title: "删除下载源文件", Value: "downloadfile.deleted"},
	{Title: "删除下载任务", Value: "download.deleted"},
	{Title: "收到用户消息", Value: "user.message"},
	{Title: "收到Webhook消息", Value: "webhook.message"},
	{Title: "发送消息通知", Value: "notice.message"},
	{Title: "添加订阅", Value: "subscribe.added"},
	{Title: "订阅已调整", Value: "subscribe.modified"},
	{Title: "订阅已删除", Value: "subscribe.deleted"},
	{Title: "订阅已完成", Value: "subscribe.complete"},
	{Title: "系统错误", Value: "system.error"},
	{Title: "刮削元数据", Value: "metadata.scrape"},
	{Title: "模块重载", Value: "module.reload"},
	{Title: "配置项更新", Value: "config.updated"},
	{Title: "消息交互动作", Value: "message.action"},
	{Title: "执行工作流", Value: "workflow.execute"},
}

func mountWorkflowRoutes(router chi.Router, d Dependencies) {
	router.Group(func(r chi.Router) {
		r.Use(d.requireWorkflowManage)
		r.Get("/workflow/", d.listWorkflows)
		r.Post("/workflow/", d.createWorkflow)
		r.Get("/workflow/plugin/actions", d.listWorkflowPluginActions)
		r.Get("/workflow/actions", d.listWorkflowActions)
		r.Get("/workflow/event_types", d.listWorkflowEventTypes)
		r.Post("/workflow/share", d.shareWorkflow)
		r.Delete("/workflow/share/{share_id}", d.deleteWorkflowShare)
		r.Post("/workflow/fork", d.forkWorkflow)
		r.Get("/workflow/shares", d.listWorkflowShares)
		r.Post("/workflow/{workflow_id}/run", d.runWorkflow)
		r.Post("/workflow/{workflow_id}/start", d.startWorkflow)
		r.Post("/workflow/{workflow_id}/pause", d.pauseWorkflow)
		r.Post("/workflow/{workflow_id}/reset", d.resetWorkflow)
		r.Get("/workflow/{workflow_id}", d.getWorkflow)
		r.Put("/workflow/{workflow_id}", d.updateWorkflow)
		r.Delete("/workflow/{workflow_id}", d.deleteWorkflow)
	})
}

// requireWorkflowManage 严格对齐 V2 `get_current_active_manage_user`（`app/core/security.py`）：
// 非 superuser 且 `permissions["manage"] != true` 时返回 HTTP 400 `{"detail":"用户权限不足"}`。
func (d Dependencies) requireWorkflowManage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := d.authorizedUser(r)
		if !ok {
			// 无 Store/Users 注入的纯路由单测兜底检查 JWT claims.SuperUser。
			if claims, hasClaims := claimsFromContext(r.Context()); hasClaims && claims.SuperUser {
				next.ServeHTTP(w, r)
				return
			}
			writeError(w, http.StatusBadRequest, "用户权限不足")
			return
		}
		if user.SuperUser {
			next.ServeHTTP(w, r)
			return
		}
		manage, _ := user.Permissions["manage"].(bool)
		if !manage {
			writeError(w, http.StatusBadRequest, "用户权限不足")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func hydrateWorkflowForCanvas(wf workflow.Workflow) workflow.Workflow {
	falseVal := false
	if len(wf.Actions) > 0 {
		actions := make([]workflow.Action, len(wf.Actions))
		copy(actions, wf.Actions)
		for i := range actions {
			a := &actions[i]
			if a.Position == nil {
				a.Position = map[string]any{"x": 0, "y": 0}
			}
			if a.Data == nil {
				a.Data = map[string]any{}
			}
			if a.Dimensions == nil {
				a.Dimensions = map[string]any{"width": 0, "height": 0}
			}
			if a.ComputedPosition == nil {
				a.ComputedPosition = map[string]any{
					"x": a.Position["x"],
					"y": a.Position["y"],
					"z": 0,
				}
			}
			if a.HandleBounds == nil {
				a.HandleBounds = map[string]any{
					"source": []any{},
					"target": []any{},
				}
			}
			if a.Events == nil {
				a.Events = map[string]any{}
			}
			if a.Selected == nil {
				v := falseVal
				a.Selected = &v
			}
			if a.Dragging == nil {
				v := falseVal
				a.Dragging = &v
			}
			if a.Resizing == nil {
				v := falseVal
				a.Resizing = &v
			}
			if a.Initialized == nil {
				v := falseVal
				a.Initialized = &v
			}
			if a.IsParent == nil {
				v := falseVal
				a.IsParent = &v
			}
		}
		wf.Actions = actions
	}
	if len(wf.Flows) > 0 {
		flows := make([]workflow.ActionFlow, len(wf.Flows))
		copy(flows, wf.Flows)
		for i := range flows {
			f := &flows[i]
			if strings.TrimSpace(f.Type) == "" {
				f.Type = "animation"
			}
			if f.Data == nil {
				f.Data = map[string]any{}
			}
			if f.Events == nil {
				f.Events = map[string]any{}
			}
			if f.Selected == nil {
				v := falseVal
				f.Selected = &v
			}
		}
		wf.Flows = flows
	}
	return wf
}

func (d Dependencies) listWorkflows(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, []workflow.Workflow{})
		return
	}
	list, err := d.Workflows.ListWorkflows(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, []workflow.Workflow{})
		return
	}
	if list == nil {
		list = []workflow.Workflow{}
	}
	hydrated := make([]workflow.Workflow, len(list))
	for i := range list {
		hydrated[i] = hydrateWorkflowForCanvas(list[i])
	}
	writeJSON(w, http.StatusOK, hydrated)
}

func (d Dependencies) createWorkflow(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	var wf workflow.Workflow
	if err := json.NewDecoder(r.Body).Decode(&wf); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	wf.Name = strings.TrimSpace(wf.Name)
	if wf.Name == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流名称不能为空"})
		return
	}
	if _, exists, err := d.Workflows.GetWorkflowByName(r.Context(), wf.Name); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	} else if exists {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "已存在相同名称的工作流"})
		return
	}
	if strings.TrimSpace(wf.AddTime) == "" {
		wf.AddTime = d.workflowNowString()
	}
	if strings.TrimSpace(wf.State) == "" {
		wf.State = workflow.StatePaused
	}
	if strings.TrimSpace(wf.TriggerType) == "" {
		wf.TriggerType = workflow.TriggerTimer
	}
	id, err := d.Workflows.CreateWorkflow(r.Context(), wf)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "创建工作流成功",
		"data":    map[string]any{"id": id},
	})
}

func (d Dependencies) listWorkflowPluginActions(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, []map[string]any{})
		return
	}
	actions := d.Workflows.ListPluginActions(strings.TrimSpace(r.URL.Query().Get("plugin_id")))
	if actions == nil {
		actions = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, actions)
}

func (d Dependencies) listWorkflowActions(w http.ResponseWriter, _ *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, workflow.NewRegistry(nil).ListActions())
		return
	}
	actions := d.Workflows.ListActions()
	if actions == nil {
		actions = []workflow.ActionDescriptor{}
	}
	writeJSON(w, http.StatusOK, actions)
}

func (d Dependencies) listWorkflowEventTypes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, defaultWorkflowEventTypes)
}

type workflowSharePayload struct {
	ID              dtFlexInt       `json:"id"`
	ShareTitle      dtFlexString    `json:"share_title"`
	ShareComment    dtFlexString    `json:"share_comment"`
	ShareUser       dtFlexString    `json:"share_user"`
	ShareUID        dtFlexString    `json:"share_uid"`
	Name            dtFlexString    `json:"name"`
	Description     dtFlexString    `json:"description"`
	Timer           dtFlexString    `json:"timer"`
	TriggerType     dtFlexString    `json:"trigger_type"`
	EventType       dtFlexString    `json:"event_type"`
	EventConditions json.RawMessage `json:"event_conditions"`
	Actions         json.RawMessage `json:"actions"`
	Flows           json.RawMessage `json:"flows"`
	Context         json.RawMessage `json:"context"`
	Date            dtFlexString    `json:"date"`
	Count           dtFlexInt       `json:"count"`
}

func rawJSONOrStringField(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return trimmed
}

func (p workflowSharePayload) toDomain() workflow.WorkflowShare {
	return workflow.WorkflowShare{
		ID:              int(p.ID),
		ShareTitle:      string(p.ShareTitle),
		ShareComment:    string(p.ShareComment),
		ShareUser:       string(p.ShareUser),
		ShareUID:        string(p.ShareUID),
		Name:            string(p.Name),
		Description:     string(p.Description),
		Timer:           string(p.Timer),
		TriggerType:     string(p.TriggerType),
		EventType:       string(p.EventType),
		EventConditions: rawJSONOrStringField(p.EventConditions),
		Actions:         rawJSONOrStringField(p.Actions),
		Flows:           rawJSONOrStringField(p.Flows),
		Context:         rawJSONOrStringField(p.Context),
		Date:            string(p.Date),
		Count:           int(p.Count),
	}
}

func (d Dependencies) shareWorkflow(w http.ResponseWriter, r *http.Request) {
	var payload workflowSharePayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	share := payload.toDomain()
	if share.ID <= 0 || strings.TrimSpace(share.ShareTitle) == "" || strings.TrimSpace(share.ShareUser) == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写工作流ID、分享标题和分享人"})
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流分享服务未配置"})
		return
	}
	ok, msg := d.Workflows.ShareWorkflow(r.Context(), share)
	writeJSON(w, http.StatusOK, Response{Success: ok, Message: msg})
}

func (d Dependencies) deleteWorkflowShare(w http.ResponseWriter, r *http.Request) {
	shareID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "share_id")))
	if err != nil || shareID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "分享ID无效"})
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流分享服务未配置"})
		return
	}
	ok, msg := d.Workflows.DeleteShare(r.Context(), shareID)
	writeJSON(w, http.StatusOK, Response{
		Success: ok,
		Message: msg,
		Data:    map[string]any{"id": shareID},
	})
}

func (d Dependencies) forkWorkflow(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	var payload workflowSharePayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	share := payload.toDomain()
	name := strings.TrimSpace(share.Name)
	if name == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流名称不能为空"})
		return
	}
	actions := []workflow.Action{}
	if strings.TrimSpace(share.Actions) != "" {
		if err := json.Unmarshal([]byte(share.Actions), &actions); err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "actions字段JSON格式错误"})
			return
		}
	}
	flows := []workflow.ActionFlow{}
	if strings.TrimSpace(share.Flows) != "" {
		if err := json.Unmarshal([]byte(share.Flows), &flows); err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "flows字段JSON格式错误"})
			return
		}
	}
	ctxMap := map[string]any{}
	if strings.TrimSpace(share.Context) != "" {
		if err := json.Unmarshal([]byte(share.Context), &ctxMap); err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "context字段JSON格式错误"})
			return
		}
	}
	eventConds := map[string]any{}
	if strings.TrimSpace(share.EventConditions) != "" {
		if err := json.Unmarshal([]byte(share.EventConditions), &eventConds); err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "event_conditions字段JSON格式错误"})
			return
		}
	}
	if _, exists, err := d.Workflows.GetWorkflowByName(r.Context(), name); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	} else if exists {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "已存在相同名称的工作流"})
		return
	}
	triggerType := strings.TrimSpace(share.TriggerType)
	if triggerType == "" {
		triggerType = workflow.TriggerTimer
	}
	wf := workflow.Workflow{
		Name:            name,
		Description:     share.Description,
		Timer:           share.Timer,
		TriggerType:     triggerType,
		EventType:       share.EventType,
		EventConditions: eventConds,
		State:           workflow.StatePaused,
		Actions:         actions,
		Flows:           flows,
		Context:         ctxMap,
		AddTime:         d.workflowNowString(),
	}
	id, err := d.Workflows.CreateWorkflow(r.Context(), wf)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	if share.ID > 0 {
		d.Workflows.ForkWorkflowNotify(r.Context(), share.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "复用成功",
		"data":    map[string]any{"id": id},
	})
}

func (d Dependencies) listWorkflowShares(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, []workflow.WorkflowShare{})
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page <= 0 {
		page = 1
	}
	count, _ := strconv.Atoi(strings.TrimSpace(q.Get("count")))
	if count <= 0 {
		count = 30
	}
	shares, err := d.Workflows.ListShares(r.Context(), strings.TrimSpace(q.Get("name")), page, count)
	if err != nil || shares == nil {
		writeJSON(w, http.StatusOK, []workflow.WorkflowShare{})
		return
	}
	writeJSON(w, http.StatusOK, shares)
}

func (d Dependencies) runWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	fromBegin := true
	if raw := strings.TrimSpace(r.URL.Query().Get("from_begin")); raw != "" {
		if parsed, err := strconv.ParseBool(raw); err == nil {
			fromBegin = parsed
		}
	}
	success, errmsg := d.Workflows.RunWorkflow(r.Context(), id, fromBegin)
	writeJSON(w, http.StatusOK, Response{Success: success, Message: errmsg})
}

func (d Dependencies) startWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	success, msg := d.Workflows.StartWorkflow(r.Context(), id)
	writeJSON(w, http.StatusOK, Response{Success: success, Message: msg})
}

func (d Dependencies) pauseWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	success, msg := d.Workflows.PauseWorkflow(r.Context(), id)
	writeJSON(w, http.StatusOK, Response{Success: success, Message: msg})
}

func (d Dependencies) resetWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	success, msg := d.Workflows.ResetWorkflow(r.Context(), id)
	writeJSON(w, http.StatusOK, Response{Success: success, Message: msg})
}

func (d Dependencies) getWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	wf, found, err := d.Workflows.GetWorkflow(r.Context(), id)
	if err != nil || !found {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	writeJSON(w, http.StatusOK, hydrateWorkflowForCanvas(wf))
}

func (d Dependencies) updateWorkflow(w http.ResponseWriter, r *http.Request) {
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	var wf workflow.Workflow
	if err := json.NewDecoder(r.Body).Decode(&wf); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请求体不是合法 JSON"})
		return
	}
	// 对齐 V2：优先使用 body.id，缺失时回退 URL 路径参数 workflow_id。
	if wf.ID <= 0 {
		if pathID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "workflow_id"))); err == nil && pathID > 0 {
			wf.ID = pathID
		}
	}
	if wf.ID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流ID不能为空"})
		return
	}
	if existing, found, getErr := d.Workflows.GetWorkflow(r.Context(), wf.ID); getErr == nil && found {
		if strings.TrimSpace(wf.LastTime) == "" {
			wf.LastTime = existing.LastTime
		}
		if strings.TrimSpace(wf.AddTime) == "" {
			wf.AddTime = existing.AddTime
		}
		if strings.TrimSpace(wf.State) == "" {
			wf.State = existing.State
		}
	}
	updated, err := d.Workflows.UpdateWorkflow(r.Context(), wf)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	if !updated {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流不存在"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "更新成功"})
}

func (d Dependencies) deleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := parseWorkflowPathID(w, r)
	if !ok {
		return
	}
	if d.Workflows == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流服务未初始化"})
		return
	}
	deleted, err := d.Workflows.DeleteWorkflow(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: err.Error()})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流不存在"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "删除成功"})
}

func parseWorkflowPathID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "workflow_id")))
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "工作流ID无效"})
		return 0, false
	}
	return id, true
}

func (d Dependencies) workflowNowString() string {
	now := time.Now()
	if d.Config.Location != nil {
		now = now.In(d.Config.Location)
	}
	return now.Format(workflowTimeLayout)
}
