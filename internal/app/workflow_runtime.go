package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const workflowRuntimeTimeLayout = "2006-01-02 15:04:05"

type workflowStore interface {
	ListWorkflows(ctx context.Context) ([]workflow.Workflow, error)
	GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error)
	GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error)
	CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error)
	UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error)
	DeleteWorkflow(ctx context.Context, id int) (bool, error)
	DeleteWorkflowCache(ctx context.Context, id int) error
	SetWorkflowState(ctx context.Context, id int, state string) error
	StartWorkflow(ctx context.Context, id int) error
	SucceedWorkflow(ctx context.Context, id int, result, lastTime string) error
	FailWorkflow(ctx context.Context, id int, result, lastTime string) error
	ResetWorkflow(ctx context.Context, id int, resetCount bool) error
	StepWorkflow(ctx context.Context, id int, completedActionID string, contextMap, executionState map[string]any) error
	ListEnabledEventWorkflows(ctx context.Context) ([]workflow.Workflow, error)
	ListEnabledTimerWorkflows(ctx context.Context) ([]workflow.Workflow, error)
}

type workflowActionServices struct {
	Downloads       *downloadRuntime
	Subscriptions   *database.Store
	Notifications   *notification.Registry
	DefaultUsername string
}

type workflowRuntime struct {
	store    workflowStore
	registry *workflow.Registry
	plugins  *pluginengine.Registry
	services workflowActionServices
	bus      *events.Bus
	logger   *slog.Logger

	stopMu      sync.RWMutex
	stoppedIDs  map[int]bool
	eventMu     sync.RWMutex
	eventRoutes map[string][]int // event_type -> workflow IDs
	timerMu     sync.Mutex
	lastTickMin map[int]int64 // workflow ID -> unix minute last triggered
}

func (r *workflowRuntime) SetPluginRegistry(plugins *pluginengine.Registry) {
	if r == nil {
		return
	}
	r.plugins = plugins
}

func (r *workflowRuntime) SetActionServices(svc workflowActionServices) {
	if r == nil {
		return
	}
	r.services = svc
}

func newWorkflowRuntime(
	store workflowStore,
	bus *events.Bus,
	search *indexer.Coordinator,
	siteRegistry *indexer.Registry,
	logger *slog.Logger,
) *workflowRuntime {
	if logger == nil {
		logger = slog.Default()
	}
	rt := &workflowRuntime{
		store:       store,
		bus:         bus,
		logger:      logger,
		stoppedIDs:  make(map[int]bool),
		eventRoutes: make(map[string][]int),
		lastTickMin: make(map[int]int64),
	}
	deps := &workflow.ActionDependencies{
		FetchTorrents: func(env *workflow.ActionEnv) ([]any, error) {
			if search == nil || siteRegistry == nil {
				return nil, errors.New("站点搜索服务不可用")
			}
			keyword := strings.TrimSpace(env.ParamString("name"))
			if keyword == "" {
				return []any{}, nil
			}
			resources, err := search.Search(context.Background(), siteRegistry.Snapshot(), indexer.Query{
				Keyword: keyword,
				Page:    0,
				Limit:   50,
			}, nil)
			if err != nil {
				return nil, err
			}
			out := make([]any, 0, len(resources))
			for _, res := range resources {
				out = append(out, map[string]any{
					"site":        res.SiteID,
					"site_name":   res.Site,
					"title":       res.Title,
					"description": res.Description,
					"enclosure":   res.DownloadURL,
					"page_url":    res.DetailURL,
					"size":        res.SizeBytes,
					"seeders":     res.Seeders,
				})
			}
			return out, nil
		},
		FetchDownloads: func(env *workflow.ActionEnv) ([]any, error) {
			if rt.services.Downloads == nil {
				return nil, errors.New("下载器运行时未配置")
			}
			tasks, err := rt.services.Downloads.ListDownloading(context.Background(), "")
			if err != nil {
				return nil, err
			}
			out := make([]any, 0, len(tasks))
			for _, t := range tasks {
				out = append(out, map[string]any{
					"downloader":  t.Downloader,
					"download_id": t.Task.Hash,
					"hash":        t.Task.Hash,
					"title":       t.Task.Title,
					"path":        t.Task.SavePath,
					"state":       t.Task.State,
					"progress":    t.Task.ProgressPercent,
				})
			}
			return out, nil
		},
		AddSubscribes: func(env *workflow.ActionEnv) ([]any, error) {
			if rt.services.Subscriptions == nil {
				return nil, errors.New("订阅存储未配置")
			}
			medias := env.List("medias")
			username := strings.TrimSpace(rt.services.DefaultUsername)
			if username == "" {
				username = "admin"
			}
			added := make([]any, 0, len(medias))
			for _, raw := range medias {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				title, _ := m["title"].(string)
				title = strings.TrimSpace(title)
				if title == "" {
					continue
				}
				mtype := "电影"
				if rawType, _ := m["type"].(string); strings.EqualFold(strings.TrimSpace(rawType), "tv") || strings.TrimSpace(rawType) == "电视剧" {
					mtype = "电视剧"
				}
				var mediaID string
				if id, ok := anyToInt(m["tmdb_id"]); ok && id > 0 {
					mediaID = strconv.Itoa(id)
				}
				var season *int
				if s, ok := anyToInt(m["season"]); ok && s > 0 {
					sv := s
					season = &sv
				}
				subID, err := rt.services.Subscriptions.CreateSubscription(context.Background(), database.NewSubscription{
					Username:    username,
					Name:        title,
					MediaType:   mtype,
					Season:      season,
					MediaSource: "themoviedb",
					MediaID:     mediaID,
					State:       subscription.PendingSearch,
					Config:      map[string]any{},
				})
				if err != nil {
					continue
				}
				added = append(added, map[string]any{"id": subID, "name": title, "type": mtype})
			}
			return added, nil
		},
		SendMessage: func(env *workflow.ActionEnv, text string) error {
			if rt.services.Notifications == nil {
				return errors.New("通知服务未配置")
			}
			return rt.services.Notifications.Send(context.Background(), notification.Message{
				Title: "工作流执行通知",
				Text:  text,
			})
		},
		ScanFiles: func(env *workflow.ActionEnv) ([]any, error) {
			dir := strings.TrimSpace(env.ParamString("directory"))
			if dir == "" {
				return nil, errors.New("扫描目录不能为空")
			}
			storageType := strings.TrimSpace(env.ParamString("storage"))
			if storageType == "" {
				storageType = "local"
			}
			if !strings.EqualFold(storageType, "local") {
				return nil, errors.New("当前工作流仅支持扫描 local 存储目录")
			}
			out := make([]any, 0)
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if d.IsDir() {
					return nil
				}
				if !isWorkflowScannableExt(filepath.Ext(d.Name())) {
					return nil
				}
				info, _ := d.Info()
				var size int64
				if info != nil {
					size = info.Size()
				}
				out = append(out, map[string]any{
					"storage": "local",
					"type":    "file",
					"path":    path,
					"name":    d.Name(),
					"size":    size,
				})
				return nil
			})
			if err != nil {
				return nil, err
			}
			return out, nil
		},
		SendEvent: func(env *workflow.ActionEnv) (*workflow.ActionContext, error) {
			if bus != nil {
				bus.Publish(events.Event{
					Type: events.TypeWorkflowExecution,
					Payload: map[string]any{
						"workflow_id": env.WorkflowID,
						"action_id":   env.Action.ID,
					},
				})
			}
			return env.Context, nil
		},
		InvokePlugin: func(env *workflow.ActionEnv) (*workflow.ActionContext, error) {
			if rt.plugins == nil {
				return nil, errors.New("插件注册表未启用")
			}
			pluginID := strings.TrimSpace(env.ParamString("plugin_id"))
			actionID := strings.TrimSpace(env.ParamString("action_id"))
			var params map[string]any
			if raw, ok := env.Action.Data["action_params"].(map[string]any); ok {
				params = raw
			}
			res, err := rt.plugins.InvokeWorkflowAction(context.Background(), pluginID, actionID, params)
			if err != nil {
				return nil, err
			}
			if env.Context != nil {
				if env.Context.WorkflowContext == nil {
					env.Context.WorkflowContext = map[string]any{}
				}
				env.Context.WorkflowContext["last_plugin_result"] = map[string]any{
					"plugin_id": pluginID,
					"action_id": actionID,
					"message":   res.Message,
					"details":   res.Details,
				}
			}
			return env.Context, nil
		},
	}
	rt.registry = workflow.NewRegistry(deps)
	rt.registry.SetStopChecker(rt.isStopped)

	if bus != nil {
		bus.Subscribe("workflow-runtime", rt.onEvent)
	}
	return rt
}

func (r *workflowRuntime) Start(ctx context.Context) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.reloadEventTriggers(ctx); err != nil && r.logger != nil {
		r.logger.Warn("初始化事件触发工作流失败", "error", err)
	}
	go r.runTimerLoop(ctx)
}

func (r *workflowRuntime) runTimerLoop(ctx context.Context) {
	if ctx == nil {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			r.tickTimerWorkflows(ctx, now)
		}
	}
}

func (r *workflowRuntime) tickTimerWorkflows(ctx context.Context, now time.Time) {
	if r == nil || r.store == nil {
		return
	}
	list, err := r.store.ListEnabledTimerWorkflows(ctx)
	if err != nil {
		if r.logger != nil {
			r.logger.Warn("读取定时工作流列表失败", "error", err)
		}
		return
	}
	minuteKey := now.Truncate(time.Minute).Unix()
	for _, wf := range list {
		if wf.State == workflow.StatePaused || wf.State == workflow.StateRunning {
			continue
		}
		if !matchWorkflowCron(wf.Timer, now) {
			continue
		}
		r.timerMu.Lock()
		if r.lastTickMin[wf.ID] == minuteKey {
			r.timerMu.Unlock()
			continue
		}
		r.lastTickMin[wf.ID] = minuteKey
		r.timerMu.Unlock()

		wfID := wf.ID
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type:    events.TypeWorkflowExecute,
				Payload: map[string]any{"workflow_id": wfID},
			})
		} else {
			go r.RunWorkflow(context.Background(), wfID, false)
		}
	}
}

func (r *workflowRuntime) isStopped(id int) bool {
	r.stopMu.RLock()
	defer r.stopMu.RUnlock()
	return r.stoppedIDs[id]
}

func (r *workflowRuntime) setStopped(id int, stopped bool) {
	r.stopMu.Lock()
	if stopped {
		r.stoppedIDs[id] = true
	} else {
		delete(r.stoppedIDs, id)
	}
	r.stopMu.Unlock()
}

func (r *workflowRuntime) reloadEventTriggers(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	list, err := r.store.ListEnabledEventWorkflows(ctx)
	if err != nil {
		return err
	}
	next := make(map[string][]int)
	for _, wf := range list {
		et := strings.TrimSpace(wf.EventType)
		if et == "" {
			continue
		}
		next[et] = append(next[et], wf.ID)
	}
	r.eventMu.Lock()
	r.eventRoutes = next
	r.eventMu.Unlock()
	return nil
}

func (r *workflowRuntime) onEvent(ctx context.Context, ev events.Event) {
	if r == nil || r.store == nil {
		return
	}
	if ev.Type == events.TypeWorkflowExecute {
		if rawID, ok := ev.Payload["workflow_id"]; ok {
			if id, ok := anyToInt(rawID); ok && id > 0 {
				go r.RunWorkflow(context.Background(), id, false)
			}
		}
		return
	}
	r.eventMu.RLock()
	seen := make(map[int]struct{})
	var ids []int
	for _, name := range workflowEventAliases(ev.Type) {
		for _, id := range r.eventRoutes[name] {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	r.eventMu.RUnlock()
	for _, id := range ids {
		wf, found, err := r.store.GetWorkflow(ctx, id)
		if err != nil || !found || wf.State == workflow.StatePaused || wf.State == workflow.StateRunning {
			continue
		}
		if !workflow.MatchEventConditions(wf.EventConditions, ev.Payload) {
			continue
		}
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type:    events.TypeWorkflowExecute,
				Payload: map[string]any{"workflow_id": id},
			})
		} else {
			go r.RunWorkflow(context.Background(), id, false)
		}
	}
}

func (r *workflowRuntime) ListWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	return r.store.ListWorkflows(ctx)
}

func (r *workflowRuntime) GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error) {
	return r.store.GetWorkflow(ctx, id)
}

func (r *workflowRuntime) GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error) {
	return r.store.GetWorkflowByName(ctx, name)
}

func (r *workflowRuntime) CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error) {
	id, err := r.store.CreateWorkflow(ctx, wf)
	if err != nil {
		return 0, err
	}
	_ = r.reloadEventTriggers(ctx)
	return id, nil
}

func (r *workflowRuntime) UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error) {
	updated, err := r.store.UpdateWorkflow(ctx, wf)
	if err != nil || !updated {
		return updated, err
	}
	_ = r.reloadEventTriggers(ctx)
	return true, nil
}

func (r *workflowRuntime) DeleteWorkflow(ctx context.Context, id int) (bool, error) {
	r.setStopped(id, true)
	deleted, err := r.store.DeleteWorkflow(ctx, id)
	if err != nil || !deleted {
		return deleted, err
	}
	_ = r.reloadEventTriggers(ctx)
	return true, nil
}

func (r *workflowRuntime) StartWorkflow(ctx context.Context, id int) (bool, string) {
	wf, found, err := r.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	trigger := strings.TrimSpace(wf.TriggerType)
	if trigger == "" {
		trigger = workflow.TriggerTimer
	}
	switch trigger {
	case workflow.TriggerTimer:
		if strings.TrimSpace(wf.Timer) == "" {
			return false, "定时工作流缺少定时器配置"
		}
	case workflow.TriggerEvent, workflow.TriggerManual:
	default:
		return false, "工作流触发类型不支持"
	}
	r.setStopped(id, false)
	if err := r.store.SetWorkflowState(ctx, id, workflow.StateWaiting); err != nil {
		return false, err.Error()
	}
	_ = r.reloadEventTriggers(ctx)
	return true, ""
}

func (r *workflowRuntime) PauseWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := r.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	r.setStopped(id, true)
	if err := r.store.SetWorkflowState(ctx, id, workflow.StatePaused); err != nil {
		return false, err.Error()
	}
	_ = r.reloadEventTriggers(ctx)
	return true, ""
}

func (r *workflowRuntime) ResetWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := r.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	r.setStopped(id, true)
	if err := r.store.ResetWorkflow(ctx, id, true); err != nil {
		return false, err.Error()
	}
	_ = r.store.DeleteWorkflowCache(ctx, id)
	return true, ""
}

func (r *workflowRuntime) RunWorkflow(ctx context.Context, id int, fromBegin bool) (bool, string) {
	r.setStopped(id, false)
	if fromBegin {
		_ = r.store.ResetWorkflow(ctx, id, false)
	}
	wf, found, err := r.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	if len(wf.Actions) == 0 {
		return false, "工作流无动作"
	}
	if len(wf.Flows) == 0 {
		return false, "工作流无流程"
	}
	if err := r.store.StartWorkflow(ctx, id); err != nil {
		return false, err.Error()
	}

	exec := workflow.NewWorkflowExecutor(&wf, r.registry)
	exec.SetStopChecker(r.isStopped)
	exec.SetStepCallback(func(action workflow.Action, actx *workflow.ActionContext, state *workflow.ExecutionState, completed bool) {
		actionID := ""
		if completed {
			actionID = action.ID
		}
		_ = r.store.StepWorkflow(context.Background(), id, actionID, structToMap(actx), structToMap(state))
	})

	result := exec.Execute(ctx)
	nowStr := time.Now().Format(workflowRuntimeTimeLayout)
	if result.Stopped {
		return false, result.Message
	}
	if !result.Success || result.HasFailure {
		_ = r.store.FailWorkflow(context.Background(), id, result.Message, nowStr)
		return false, result.Message
	}
	_ = r.store.SucceedWorkflow(context.Background(), id, "", nowStr)
	return true, ""
}

func (r *workflowRuntime) ListActions() []workflow.ActionDescriptor {
	return r.registry.ListActions()
}

func (r *workflowRuntime) ListPluginActions(pluginID string) []map[string]any {
	if r == nil || r.plugins == nil {
		return []map[string]any{}
	}
	return r.plugins.ListWorkflowActions(pluginID)
}

func (r *workflowRuntime) ListShares(context.Context, string, int, int) ([]workflow.WorkflowShare, error) {
	return []workflow.WorkflowShare{}, nil
}

func (r *workflowRuntime) ShareWorkflow(context.Context, workflow.WorkflowShare) (bool, string) {
	return false, "远端工作流分享服务未配置"
}

func (r *workflowRuntime) DeleteShare(context.Context, int) (bool, string) {
	return false, "远端工作流分享服务未配置"
}

func (r *workflowRuntime) ForkWorkflowNotify(context.Context, int) {}

func structToMap(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func anyToInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func isWorkflowScannableExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mp4", ".mkv", ".ts", ".iso", ".rmvb", ".avi", ".mov", ".mpeg", ".mpg", ".wmv", ".3gp", ".asf", ".m4v", ".flv", ".m2ts", ".strm", ".tp", ".f4v",
		".srt", ".ass", ".ssa", ".sup",
		".mp3", ".flac", ".wav", ".aac", ".m4a", ".ogg", ".wma", ".ape", ".alac":
		return true
	default:
		return false
	}
}

func workflowEventAliases(eventType string) []string {
	switch strings.TrimSpace(eventType) {
	case events.TypeOrganizationCompleted:
		return []string{events.TypeOrganizationCompleted, "transfer.complete"}
	case "transfer.complete":
		return []string{"transfer.complete", events.TypeOrganizationCompleted}
	case events.TypeSubscribeCompleted:
		return []string{events.TypeSubscribeCompleted, "subscribe.complete"}
	case "subscribe.complete":
		return []string{"subscribe.complete", events.TypeSubscribeCompleted}
	default:
		return []string{eventType}
	}
}

// matchWorkflowCron 支持标准 5 段（分 时 日 月 周）或 6 段（含秒，忽略秒段）Cron 表达式以及常用别名。
func matchWorkflowCron(expr string, t time.Time) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return false
	}
	switch strings.ToLower(expr) {
	case "@yearly", "@annually":
		expr = "0 0 1 1 *"
	case "@monthly":
		expr = "0 0 1 * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@hourly":
		expr = "0 * * * *"
	}
	fields := strings.Fields(expr)
	if len(fields) == 6 {
		fields = fields[1:]
	}
	if len(fields) != 5 {
		return false
	}
	return matchCronField(fields[0], t.Minute(), 0, 59, false) &&
		matchCronField(fields[1], t.Hour(), 0, 23, false) &&
		matchCronField(fields[2], t.Day(), 1, 31, false) &&
		matchCronField(fields[3], int(t.Month()), 1, 12, false) &&
		matchCronField(fields[4], int(t.Weekday()), 0, 7, true)
}

func matchCronField(field string, value, minVal, maxVal int, isWeekday bool) bool {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			parsedStep, err := strconv.Atoi(part[idx+1:])
			if err != nil || parsedStep <= 0 {
				return false
			}
			step = parsedStep
		}
		start, end := minVal, maxVal
		if rangePart != "*" && rangePart != "?" {
			if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
				a, err1 := strconv.Atoi(rangePart[:idx])
				b, err2 := strconv.Atoi(rangePart[idx+1:])
				if err1 != nil || err2 != nil || a > b || a < minVal || b > maxVal {
					return false
				}
				start, end = a, b
			} else {
				n, err := strconv.Atoi(rangePart)
				if err != nil || n < minVal || n > maxVal {
					return false
				}
				if strings.Contains(part, "/") {
					start, end = n, maxVal
				} else {
					start, end = n, n
				}
			}
		}
		for cur := start; cur <= end; cur += step {
			cmp := cur
			if isWeekday && cmp == 7 {
				cmp = 0
			}
			if cmp == value {
				return true
			}
		}
	}
	return false
}

var _ httpapi.WorkflowService = (*workflowRuntime)(nil)
