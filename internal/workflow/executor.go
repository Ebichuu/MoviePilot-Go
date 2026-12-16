package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Executor messages mirror the V2 WorkflowChain / WorkflowExecutor strings.
const (
	executorMissingWorkflow    = "工作流不存在"
	executorEmptyActions       = "工作流无动作"
	executorEmptyFlows         = "工作流无流程"
	executorStoppedMessage     = "工作流已停止"
	executorRegistryMissing    = "动作注册表未初始化"
	executorIdleTimeoutMessage = "等待并发键超时，工作流已终止"
)

// executorPollInterval is the idle poll interval of the main dispatch loop
// (V2: time.sleep(0.1) while nothing can be scheduled).
const executorPollInterval = 50 * time.Millisecond

// executorIdleLimit bounds how long a run may wait for a concurrency key that is
// held by another executor in this process (V2 never hits this because keys are
// per-executor; the process wide lock needs a guard against starvation).
const executorIdleLimit = 2000

// StepCallback is invoked on every terminal node transition (V2 step_callback):
// success -> completed=true, failure/skip -> completed=false. It receives a deep
// copy of the workflow context plus a snapshot of the persisted execution state
// so the callback may serialize them safely.
type StepCallback func(action Action, actx *ActionContext, state *ExecutionState, completed bool)

// StepTrace 记录工作流单个步骤的执行轨迹（名称、类型、耗时、状态与错误）。
type StepTrace struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type,omitempty"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// ExecutionResult is the outcome of one Executor.Execute call.
type ExecutionResult struct {
	Success    bool
	Stopped    bool
	HasFailure bool
	Message    string
	Context    *ActionContext
	State      *ExecutionState
	Steps      []StepTrace
}

// execNode is the in-memory scheduling record of one DAG node.
type execNode struct {
	action         Action
	state          string
	concurrencyKey string
	attempt        int
}

// execResult is what one node worker sends back to the dispatch loop.
type execResult struct {
	id         string
	action     Action
	actx       *ActionContext
	result     ActionResult
	durationMS int64
}

// WorkflowExecutor runs one Workflow DAG (V2 WorkflowExecutor, §3.2 - §3.5).
type WorkflowExecutor struct {
	workflow *Workflow
	registry *Registry

	actions   map[string]Action
	nodeOrder []string
	nodes     map[string]*execNode

	outgoing     map[string][]ActionFlow
	incoming     map[string][]ActionFlow
	edgeKeys     map[string][]string
	incomingKeys map[string][]string
	flowOrder    []string

	flowFinished  map[string]bool
	flowSatisfied map[string]bool
	flowFailed    map[string]bool

	queue     []string
	queuedSet map[string]bool
	activeKey map[string]bool

	ctx   *ActionContext
	state *ExecutionState

	finished      int
	running       int
	completed     []string
	stepTraces    []StepTrace
	success       bool
	stopped       bool
	hasFailure    bool
	errmsg        string
	mergeMu       sync.Mutex
	stepCallback  StepCallback
	stopChecker   func(workflowID int) bool
	maxWorkersSet int
	contextSet    bool
}

// NewWorkflowExecutor builds the DAG index and restore state of one workflow.
// The returned executor is not running yet; call Execute.
func NewWorkflowExecutor(workflow *Workflow, registry *Registry) *WorkflowExecutor {
	executor := &WorkflowExecutor{
		workflow:      workflow,
		registry:      registry,
		actions:       map[string]Action{},
		nodes:         map[string]*execNode{},
		outgoing:      map[string][]ActionFlow{},
		incoming:      map[string][]ActionFlow{},
		edgeKeys:      map[string][]string{},
		incomingKeys:  map[string][]string{},
		flowFinished:  map[string]bool{},
		flowSatisfied: map[string]bool{},
		flowFailed:    map[string]bool{},
		queuedSet:     map[string]bool{},
		activeKey:     map[string]bool{},
		success:       true,
	}
	executor.build()
	return executor
}

// SetStepCallback installs the persistence callback invoked on node completion.
func (e *WorkflowExecutor) SetStepCallback(callback StepCallback) { e.stepCallback = callback }

// SetStopChecker installs the global stop flag lookup (global_vars.is_workflow_stopped).
func (e *WorkflowExecutor) SetStopChecker(checker func(workflowID int) bool) {
	e.stopChecker = checker
}

// SetMaxWorkers overrides execution_config.max_workers.
func (e *WorkflowExecutor) SetMaxWorkers(workers int) {
	if workers > 0 {
		e.maxWorkersSet = workers
	}
}

// SetContext seeds the executor with an already restored context (optional).
func (e *WorkflowExecutor) SetContext(actx *ActionContext) {
	if actx == nil {
		return
	}
	actx.EnsurePartitions()
	e.ctx = actx
	e.contextSet = true
}

// Context returns the live workflow context (nil before Execute).
func (e *WorkflowExecutor) Context() *ActionContext { return e.ctx }

// ExecutionState returns the live execution state (nil before Execute).
func (e *WorkflowExecutor) ExecutionState() *ExecutionState { return e.state }

// ExecutionStateMap renders the execution state as the persisted map shape.
func (e *WorkflowExecutor) ExecutionStateMap() map[string]any {
	if e.state == nil {
		return map[string]any{}
	}
	return executionStateMap(e.state)
}

// ---------------------------------------------------------------------------
// graph construction
// ---------------------------------------------------------------------------

// build indexes actions by id and builds the edge tables (§3.2). Flows whose
// source or target is missing / unknown are dropped.
func (e *WorkflowExecutor) build() {
	if e.workflow == nil {
		return
	}
	for _, action := range e.workflow.Actions {
		if action.ID == "" {
			continue
		}
		if _, exists := e.actions[action.ID]; exists {
			continue
		}
		e.actions[action.ID] = action
		e.nodeOrder = append(e.nodeOrder, action.ID)
	}
	for index, flow := range e.workflow.Flows {
		if flow.Source == "" || flow.Target == "" {
			continue
		}
		if _, ok := e.actions[flow.Source]; !ok {
			continue
		}
		if _, ok := e.actions[flow.Target]; !ok {
			continue
		}
		key := flow.ID
		if key == "" {
			key = fmt.Sprintf("%s->%s:%d", flow.Source, flow.Target, index)
		}
		for e.hasEdgeKey(flow.Source, key) {
			key += "+"
		}
		e.outgoing[flow.Source] = append(e.outgoing[flow.Source], flow)
		e.incoming[flow.Target] = append(e.incoming[flow.Target], flow)
		e.edgeKeys[flow.Source] = append(e.edgeKeys[flow.Source], key)
		e.incomingKeys[flow.Target] = append(e.incomingKeys[flow.Target], key)
		e.flowOrder = append(e.flowOrder, key)
	}
	for _, id := range e.nodeOrder {
		e.nodes[id] = &execNode{
			action:         e.actions[id],
			state:          NodePending,
			concurrencyKey: resolveConcurrencyKey(e.actions[id], e.contractFor(e.actions[id])),
		}
	}
}

func (e *WorkflowExecutor) hasEdgeKey(source, key string) bool {
	for _, existing := range e.edgeKeys[source] {
		if existing == key {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// restore
// ---------------------------------------------------------------------------

// restore rebuilds the execution state, node states and workflow context from
// the persisted Workflow (execution_state + legacy current_action) (§3.2).
func (e *WorkflowExecutor) restore() {
	state := NewExecutionState()
	if e.workflow != nil && len(e.workflow.ExecutionState) > 0 {
		if loaded, err := parseExecutionState(e.workflow.ExecutionState); err == nil {
			state = loaded
		}
	}
	state.Ensure()
	e.state = state

	legacy := e.legacyCompleted()
	for _, id := range e.nodeOrder {
		node := e.nodes[id]
		persisted, _ := state.NodeState(id)
		switch persisted {
		case NodeCompleted:
			persisted = NodeSuccess
		case NodeRunning, NodeQueued:
			persisted = NodePending
		case "":
			if legacy[id] {
				persisted = NodeSuccess
			} else {
				persisted = NodePending
			}
		}
		node.state = persisted
		e.state.SetNodeState(id, persisted)
		if metadata, ok := state.Nodes[id].(map[string]any); ok {
			if attempt := intValue(metadata["attempt"], 0); attempt > 0 {
				node.attempt = attempt
			}
		}
	}

	if e.ctx == nil {
		e.ctx = e.restoreContext()
	}
	e.ctx.EnsurePartitions()
	for id, value := range state.Outputs {
		if outputs, ok := asAnyMap(value); ok {
			e.ctx.NodeOutputs[id] = cloneAnyMap(outputs)
			continue
		}
		if value != nil {
			e.ctx.NodeOutputs[id] = cloneAny(value)
		}
	}

	// Replay already resolved sources so partially executed runs continue from
	// the persisted frontier; skips propagate exactly like a fresh run.
	for _, id := range e.nodeOrder {
		switch e.nodes[id].state {
		case NodeSuccess:
			e.releaseSuccessors(id, true, NodeSuccess)
		case NodeFailed, NodeSkipped:
			e.releaseSuccessors(id, false, e.nodes[id].state)
		}
	}
	for _, id := range e.nodeOrder {
		if e.nodes[id].state != NodePending {
			continue
		}
		if len(e.incoming[id]) == 0 {
			e.enqueueNode(id)
		}
	}
}

// restoreContext rebuilds the ActionContext persisted in Workflow.context.
// Legacy base64+pickle payloads are not decodeable here and yield an empty
// context; the outputs snapshot still repopulates node_outputs.
func (e *WorkflowExecutor) restoreContext() *ActionContext {
	actx := &ActionContext{}
	if e.workflow != nil && len(e.workflow.Context) > 0 {
		if raw, err := json.Marshal(e.workflow.Context); err == nil {
			restored := &ActionContext{}
			if err := json.Unmarshal(raw, restored); err == nil {
				actx = restored
			}
		}
	}
	actx.EnsurePartitions()
	return actx
}

func (e *WorkflowExecutor) legacyCompleted() map[string]bool {
	result := map[string]bool{}
	if e.workflow == nil {
		return result
	}
	for _, part := range strings.Split(e.workflow.CurrentAction, ",") {
		if id := strings.TrimSpace(part); id != "" {
			result[id] = true
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// main loop
// ---------------------------------------------------------------------------

// Execute runs the DAG until completion, failure or stop (§3.3).
func (e *WorkflowExecutor) Execute(ctx context.Context) *ExecutionResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.workflow == nil {
		return &ExecutionResult{Message: executorMissingWorkflow, Context: NewActionContext(), State: NewExecutionState()}
	}
	if len(e.actions) == 0 {
		return &ExecutionResult{Message: executorEmptyActions, Context: NewActionContext(), State: NewExecutionState()}
	}
	if len(e.flowOrder) == 0 {
		return &ExecutionResult{Message: executorEmptyFlows, Context: NewActionContext(), State: NewExecutionState()}
	}
	if e.state == nil {
		e.restore()
	}
	e.updateRuntimeState()

	workers := e.maxWorkers()
	results := make(chan execResult, workers)
	ticker := time.NewTicker(executorPollInterval)
	defer ticker.Stop()
	idle := 0

	for {
		if e.checkStop(ctx) {
			e.noteStop()
		}
		if e.stopped || !e.success {
			if e.running > 0 {
				e.onNodeComplete(<-results)
				continue
			}
			break
		}
		for e.running < workers {
			id, ok := e.popDispatchable()
			if !ok {
				break
			}
			e.startNode(ctx, id, results)
		}
		if e.running == 0 {
			if len(e.queue) == 0 {
				break
			}
			idle++
			if idle > executorIdleLimit {
				e.success = false
				e.errmsg = executorIdleTimeoutMessage
				break
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
			continue
		}
		idle = 0
		select {
		case <-ctx.Done():
			e.noteStop()
		case result := <-results:
			e.onNodeComplete(result)
		case <-ticker.C:
		}
	}

	e.persist()
	return &ExecutionResult{
		Success:    e.success,
		Stopped:    e.stopped,
		HasFailure: e.hasFailure,
		Message:    e.errmsg,
		Context:    e.ctx,
		State:      e.state,
		Steps:      append([]StepTrace(nil), e.stepTraces...),
	}
}

func (e *WorkflowExecutor) maxWorkers() int {
	workers := e.maxWorkersSet
	if workers <= 0 && e.workflow != nil {
		workers = intValue(e.workflow.ExecutionConfig["max_workers"], DefaultMaxWorkers)
	}
	if workers <= 0 {
		workers = DefaultMaxWorkers
	}
	return workers
}

func (e *WorkflowExecutor) workflowID() int {
	if e.workflow == nil {
		return 0
	}
	return e.workflow.ID
}

func (e *WorkflowExecutor) checkStop(ctx context.Context) bool {
	if e.stopped {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if e.stopChecker != nil && e.stopChecker(e.workflowID()) {
		return true
	}
	if e.registry != nil && e.registry.IsStopped(e.workflowID()) {
		return true
	}
	return false
}

func (e *WorkflowExecutor) noteStop() {
	if e.stopped {
		return
	}
	e.stopped = true
	e.success = false
	if e.errmsg == "" {
		e.errmsg = executorStoppedMessage
	}
}

// popDispatchable rotates the queue, skipping nodes whose state is not queued
// and nodes whose concurrency_key is held elsewhere in this process.
func (e *WorkflowExecutor) popDispatchable() (string, bool) {
	budget := len(e.queue)
	for i := 0; i < budget && len(e.queue) > 0; i++ {
		id := e.queue[0]
		e.queue = e.queue[1:]
		node := e.nodes[id]
		if node == nil || node.state != NodeQueued {
			delete(e.queuedSet, id)
			continue
		}
		if node.concurrencyKey != "" && !acquireConcurrencyKey(node.concurrencyKey) {
			e.queue = append(e.queue, id)
			continue
		}
		delete(e.queuedSet, id)
		return id, true
	}
	return "", false
}

func (e *WorkflowExecutor) startNode(ctx context.Context, id string, results chan<- execResult) {
	node := e.nodes[id]
	if node == nil {
		return
	}
	node.state = NodeRunning
	e.setNodeMetadata(id, NodeRunning, 0, "")
	e.running++
	if node.concurrencyKey != "" {
		e.activeKey[node.concurrencyKey] = true
	}
	e.updateRuntimeState()

	action := node.action
	snapshot := e.ctx.DeepCopy()
	if e.registry == nil {
		results <- execResult{
			id:     id,
			action: action,
			actx:   snapshot,
			result: ActionResult{Success: false, Message: executorRegistryMissing, Context: snapshot, Outputs: map[string]any{}, Attempts: 1},
		}
		return
	}
	workflowID := e.workflowID()
	go func() {
		started := time.Now()
		result := e.registry.ExecuteAction(ctx, workflowID, action, snapshot)
		results <- execResult{
			id:         id,
			action:     action,
			actx:       snapshot,
			result:     result,
			durationMS: time.Since(started).Milliseconds(),
		}
	}()
}

// onNodeComplete merges one finished node into the workflow state (§3.4). It is
// always executed on the dispatch goroutine, and the context merge runs under
// mergeMu so concurrent callbacks never observe a half merged context.
func (e *WorkflowExecutor) onNodeComplete(done execResult) {
	node := e.nodes[done.id]
	if node == nil {
		return
	}
	e.running--
	if e.running < 0 {
		e.running = 0
	}
	if node.concurrencyKey != "" {
		releaseConcurrencyKey(node.concurrencyKey)
		delete(e.activeKey, node.concurrencyKey)
	}
	result := done.result
	if result.Attempts > 0 {
		node.attempt = result.Attempts
	} else {
		node.attempt++
	}
	e.finished++

	name := actionDisplayName(done.action)
	message := strings.TrimSpace(result.Message)
	if !result.Success {
		if message == "" {
			message = fmt.Sprintf("动作执行失败：%s", done.action.Type)
		}
		stepStatus := "failed"
		lowerMsg := strings.ToLower(message)
		if strings.Contains(strings.ToLower(done.action.Type), "message") || strings.Contains(lowerMsg, "telegram") || strings.Contains(message, "通知") {
			stepStatus = "warn"
		}
		e.stepTraces = append(e.stepTraces, StepTrace{
			ID:         done.id,
			Name:       name,
			Type:       done.action.Type,
			Status:     stepStatus,
			DurationMS: done.durationMS,
			Error:      message,
		})
		e.state.Errors[done.id] = message
		e.setNodeMetadata(done.id, NodeFailed, node.attempt, message)
		node.state = NodeFailed
		e.ctx.AppendHistory(ActionExecution{Action: name, Result: false, Message: message})
		e.updateProgress()
		switch resolveFailPolicy(done.action) {
		case FailContinue:
			e.hasFailure = true
			e.notify(done.action, false)
			e.releaseSuccessors(done.id, false, NodeFailed)
		case FailIgnore:
			e.notify(done.action, false)
			e.releaseSuccessors(done.id, false, NodeFailed)
		case FailStop, "":
			e.success = false
			if e.errmsg == "" {
				e.errmsg = fmt.Sprintf("%s 失败：%s", name, message)
			}
			e.notify(done.action, false)
		default:
			e.success = false
			e.errmsg = fmt.Sprintf("%s 失败：无效失败策略 %s", name, resolveFailPolicy(done.action))
			e.notify(done.action, false)
		}
		e.updateRuntimeState()
		return
	}

	resultCtx := result.Context
	if resultCtx == nil {
		resultCtx = done.actx
	}
	if resultCtx == nil {
		resultCtx = &ActionContext{}
	}
	resultCtx.EnsurePartitions()

	e.mergeMu.Lock()
	MergeContextPartitions(e.ctx, resultCtx)
	outputs := result.Outputs
	if outputs == nil {
		outputs = map[string]any{}
	}
	merged := MergeOutputs(e.ctx, done.action, e.contractFor(done.action), outputs)
	RecordNodeOutputs(e.ctx, done.id, merged)
	e.state.SetOutput(done.id, merged)
	e.mergeMu.Unlock()

	e.ctx.AppendHistory(ActionExecution{Action: name, Result: true, Message: message})
	e.stepTraces = append(e.stepTraces, StepTrace{
		ID:         done.id,
		Name:       name,
		Type:       done.action.Type,
		Status:     "success",
		DurationMS: done.durationMS,
		Error:      message,
	})
	node.state = NodeSuccess
	e.setNodeMetadata(done.id, NodeSuccess, node.attempt, message)
	e.completed = append(e.completed, done.id)
	e.updateProgress()
	e.notify(done.action, true)
	e.releaseSuccessors(done.id, true, NodeSuccess)
	e.updateRuntimeState()
}

// ---------------------------------------------------------------------------
// flow release / join
// ---------------------------------------------------------------------------

// releaseSuccessors marks every outgoing edge of source resolved and evaluates
// the resulting state of each target (§3.5).
func (e *WorkflowExecutor) releaseSuccessors(sourceID string, sourceSuccess bool, sourceState string) {
	flows := e.outgoing[sourceID]
	if len(flows) == 0 {
		return
	}
	action := e.actions[sourceID]
	exclusive := resolveBranchPolicy(action, flows) == BranchExclusive
	keys := e.edgeKeys[sourceID]
	matchedOnce := false
	targets := make([]string, 0, len(flows))
	for index, flow := range flows {
		key := flow.ID
		if index < len(keys) {
			key = keys[index]
		}
		if e.flowFinished[key] {
			continue
		}
		satisfied := false
		if sourceSuccess {
			matched, err := EvaluateCondition(flowCondition(flow), e.ctx)
			if err != nil {
				e.success = false
				if e.errmsg == "" {
					e.errmsg = fmt.Sprintf("流程条件判断失败：%v", err)
				}
				matched = false
			}
			satisfied = matched
			if exclusive && satisfied {
				if matchedOnce {
					satisfied = false
				} else {
					matchedOnce = true
				}
			}
		}
		e.flowFinished[key] = true
		if satisfied {
			e.flowSatisfied[key] = true
		} else if !sourceSuccess && sourceState == NodeFailed {
			e.flowFailed[key] = true
		}
		targets = append(targets, flow.Target)
	}
	for _, target := range targets {
		e.evaluateTargetState(target)
	}
}

// evaluateTargetState applies the join policy of one target node over its
// incoming edges and enqueues or skips it (§3.5).
func (e *WorkflowExecutor) evaluateTargetState(targetID string) {
	node := e.nodes[targetID]
	if node == nil {
		return
	}
	if node.state != NodePending {
		return
	}
	incoming := e.incoming[targetID]
	total := len(incoming)
	if total == 0 {
		e.enqueueNode(targetID)
		return
	}
	keys := e.edgeKeysforTarget(targetID)
	finished, satisfied, failed := 0, 0, 0
	for _, key := range keys {
		if e.flowFinished[key] {
			finished++
		}
		if e.flowSatisfied[key] {
			satisfied++
		}
		if e.flowFailed[key] {
			failed++
		}
	}
	name := actionDisplayName(node.action)
	switch resolveJoinPolicy(node.action, incoming) {
	case JoinAnySuccess:
		if satisfied > 0 {
			e.enqueueNode(targetID)
			return
		}
		if finished >= total {
			e.skipNode(targetID, "所有上游条件均未满足，已跳过")
		}
	case JoinAllDone:
		if finished >= total {
			e.enqueueNode(targetID)
		}
	case JoinFailFast:
		if failed > 0 {
			e.skipNode(targetID, "上游失败触发 fail_fast，已取消后续节点")
			return
		}
		if finished >= total {
			if satisfied >= total {
				e.enqueueNode(targetID)
			} else {
				e.skipNode(targetID, "上游条件未全部满足，已跳过")
			}
		}
	case JoinAllSuccess, "":
		if finished >= total {
			if satisfied >= total {
				e.enqueueNode(targetID)
			} else {
				e.skipNode(targetID, "上游条件未全部满足，已跳过")
			}
		}
	default:
		e.success = false
		if e.errmsg == "" {
			e.errmsg = fmt.Sprintf("%s 汇合策略无效：%s", name, resolveJoinPolicy(node.action, incoming))
		}
	}
}

// edgeKeysforTarget returns the edge keys of all incoming edges in flow order.
func (e *WorkflowExecutor) edgeKeysforTarget(targetID string) []string {
	if keys, ok := e.incomingKeys[targetID]; ok {
		return keys
	}
	return nil
}

// ---------------------------------------------------------------------------
// queue helpers
// ---------------------------------------------------------------------------

func (e *WorkflowExecutor) enqueueNode(id string) {
	node := e.nodes[id]
	if node == nil || node.state != NodePending {
		return
	}
	if e.queuedSet[id] {
		return
	}
	node.state = NodeQueued
	e.setNodeMetadata(id, NodeQueued, node.attempt, "")
	e.queue = append(e.queue, id)
	e.queuedSet[id] = true
}

// skipNode marks one pending/queued node skipped and propagates the skip.
func (e *WorkflowExecutor) skipNode(id, reason string) {
	node := e.nodes[id]
	if node == nil {
		return
	}
	if node.state != NodePending && node.state != NodeQueued {
		return
	}
	e.removeFromQueue(id)
	node.state = NodeSkipped
	e.finished++
	e.setNodeMetadata(id, NodeSkipped, node.attempt, reason)
	e.ctx.AppendHistory(ActionExecution{Action: actionDisplayName(node.action), Result: true, Message: reason})
	e.updateProgress()
	e.notify(node.action, false)
	e.releaseSuccessors(id, false, NodeSkipped)
	e.updateRuntimeState()
}

func (e *WorkflowExecutor) removeFromQueue(id string) {
	delete(e.queuedSet, id)
	if len(e.queue) == 0 {
		return
	}
	filtered := e.queue[:0]
	for _, candidate := range e.queue {
		if candidate != id {
			filtered = append(filtered, candidate)
		}
	}
	e.queue = filtered
}

// ---------------------------------------------------------------------------
// state / progress / callback
// ---------------------------------------------------------------------------

func (e *WorkflowExecutor) setNodeMetadata(id, state string, attempt int, message string) {
	if e.state == nil {
		return
	}
	e.state.Ensure()
	metadata := map[string]any{"state": state}
	if attempt > 0 {
		metadata["attempt"] = attempt
	}
	if message != "" {
		metadata["message"] = message
	}
	e.state.SetNodeMetadata(id, metadata)
}

func (e *WorkflowExecutor) updateProgress() {
	if e.ctx == nil {
		return
	}
	e.ctx.Progress = roundProgress(e.finished, len(e.nodeOrder))
}

func (e *WorkflowExecutor) updateRuntimeState() {
	if e.ctx == nil {
		return
	}
	e.ctx.EnsurePartitions()
	e.ctx.RuntimeState["executor"] = map[string]any{
		"total":    len(e.nodeOrder),
		"finished": e.finished,
		"running":  e.running,
		"queued":   len(e.queue),
		"stopped":  e.stopped,
		"success":  e.success,
	}
}

func (e *WorkflowExecutor) notify(action Action, completed bool) {
	if e.stepCallback == nil {
		return
	}
	ctx := e.ctx
	if ctx != nil {
		ctx = ctx.DeepCopy()
	} else {
		ctx = NewActionContext()
	}
	state := e.state
	if state != nil {
		state = state.Clone()
	} else {
		state = NewExecutionState()
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			e.success = false
			if e.errmsg == "" {
				e.errmsg = fmt.Sprint(recovered)
			}
		}
	}()
	e.stepCallback(action, ctx, state, completed)
}

func (e *WorkflowExecutor) persist() {
	if e.workflow == nil {
		return
	}
	e.workflow.ExecutionState = e.ExecutionStateMap()
	e.workflow.CurrentAction = strings.Join(e.completed, ",")
}

// ---------------------------------------------------------------------------
// policies
// ---------------------------------------------------------------------------

func resolveFailPolicy(action Action) string {
	if action.FailPolicy != "" {
		return action.FailPolicy
	}
	if value, ok := dataString(action, "fail_policy"); ok {
		return value
	}
	return FailStop
}

func resolveBranchPolicy(action Action, flows []ActionFlow) string {
	if action.BranchPolicy != "" {
		return action.BranchPolicy
	}
	if value, ok := dataString(action, "branch_policy"); ok {
		return value
	}
	for _, flow := range flows {
		if flow.BranchPolicy != "" {
			return flow.BranchPolicy
		}
	}
	return BranchParallel
}

func resolveJoinPolicy(action Action, flows []ActionFlow) string {
	if action.JoinPolicy != "" {
		return action.JoinPolicy
	}
	if value, ok := dataString(action, "join_policy"); ok {
		return value
	}
	for _, flow := range flows {
		if flow.JoinPolicy != "" {
			return flow.JoinPolicy
		}
	}
	return JoinAllSuccess
}

func resolveConcurrencyKey(action Action, contract ActionContract) string {
	if action.ConcurrencyKey != "" {
		return action.ConcurrencyKey
	}
	if value, ok := dataString(action, "concurrency_key"); ok {
		return value
	}
	return contract.ConcurrencyKey
}

func dataString(action Action, key string) (string, bool) {
	if action.Data == nil {
		return "", false
	}
	value, ok := action.Data[key]
	if !ok {
		return "", false
	}
	text := strings.TrimSpace(stringValue(value))
	return text, text != ""
}

func flowCondition(flow ActionFlow) string {
	if strings.TrimSpace(flow.Condition) != "" {
		return flow.Condition
	}
	if flow.Data != nil {
		if value, ok := flow.Data["condition"]; ok {
			return stringValue(value)
		}
	}
	return ""
}

func actionDisplayName(action Action) string {
	if action.Name != "" {
		return action.Name
	}
	if action.ID != "" {
		return action.ID
	}
	return action.Type
}

func (e *WorkflowExecutor) contractFor(action Action) ActionContract {
	if e.registry == nil {
		return ActionContract{}
	}
	if contract, ok := e.registry.Contract(action.Type); ok {
		return contract
	}
	return ActionContract{}
}

// ---------------------------------------------------------------------------
// process wide concurrency keys
// ---------------------------------------------------------------------------

var (
	concurrencyKeysMu sync.Mutex
	concurrencyKeys   = map[string]bool{}
)

// acquireConcurrencyKey takes the process wide lock named by key. It returns
// false when another running node currently owns it.
func acquireConcurrencyKey(key string) bool {
	if key == "" {
		return true
	}
	concurrencyKeysMu.Lock()
	defer concurrencyKeysMu.Unlock()
	if concurrencyKeys[key] {
		return false
	}
	concurrencyKeys[key] = true
	return true
}

// releaseConcurrencyKey frees a process wide concurrency key.
func releaseConcurrencyKey(key string) {
	if key == "" {
		return
	}
	concurrencyKeysMu.Lock()
	defer concurrencyKeysMu.Unlock()
	delete(concurrencyKeys, key)
}

// ---------------------------------------------------------------------------
// execution state (de)serialization
// ---------------------------------------------------------------------------

// parseExecutionState decodes the persisted execution_state map.
func parseExecutionState(source map[string]any) (*ExecutionState, error) {
	state := &ExecutionState{}
	raw, err := json.Marshal(source)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, state); err != nil {
		return nil, err
	}
	state.Ensure()
	return state, nil
}

// executionStateMap encodes an ExecutionState into the persisted map shape.
func executionStateMap(state *ExecutionState) map[string]any {
	if state == nil {
		return map[string]any{}
	}
	state.Ensure()
	raw, err := json.Marshal(state)
	if err != nil {
		return map[string]any{}
	}
	result := map[string]any{}
	if err := json.Unmarshal(raw, &result); err != nil {
		return map[string]any{}
	}
	return result
}
