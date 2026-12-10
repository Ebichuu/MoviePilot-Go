package workflow

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// cancelledMessage is the V2 cancellation message.
const cancelledMessage = "工作流已取消"

// ActionHandler is implemented by every workflow action. Handlers must be
// stateless: the per execution state is carried by ActionEnv.
type ActionHandler interface {
	Type() string
	Name() string
	Description() string
	Contract() ActionContract
	Data() map[string]any
	Execute(env *ActionEnv) ActionResult
}

// ActionDependencies carries the callbacks for the actions that need external
// services. The app layer injects them; when a callback is nil the action
// returns a clear failure message instead of panicking.
type ActionDependencies struct {
	FetchMedias             func(env *ActionEnv) ([]any, error)
	FetchRSS                func(env *ActionEnv) ([]any, error)
	FetchTorrents           func(env *ActionEnv) ([]any, error)
	FetchDownloads          func(env *ActionEnv) ([]any, error)
	AddSubscribes           func(env *ActionEnv) ([]any, error)
	AddDownloads            func(env *ActionEnv) ([]any, error)
	TransferFiles           func(env *ActionEnv) ([]any, error)
	ScanFiles               func(env *ActionEnv) ([]any, error)
	ScrapeFiles             func(env *ActionEnv) ([]any, error)
	FilterTorrentRuleGroups func(env *ActionEnv, torrents []any) ([]any, error)
	SendMessage             func(env *ActionEnv, text string) error
	SendEvent               func(env *ActionEnv) (*ActionContext, error)
	InvokePlugin            func(env *ActionEnv) (*ActionContext, error)
}

// ActionEnv is the per invocation environment handed to a handler.
type ActionEnv struct {
	WorkflowID   int
	Action       Action
	Context      *ActionContext
	Inputs       map[string]any
	Params       map[string]any
	Attempt      int
	MaxAttempts  int
	Iteration    int
	Dependencies *ActionDependencies
	Cancel       <-chan struct{}
}

// EnsureContext guarantees a usable context with initialized partitions.
func (e *ActionEnv) EnsureContext() {
	if e.Context == nil {
		e.Context = &ActionContext{}
	}
	e.Context.EnsurePartitions()
}

// Param returns a merged parameter (handler defaults overridden by action data).
func (e *ActionEnv) Param(key string) any {
	if e == nil || e.Params == nil {
		return nil
	}
	return e.Params[key]
}

// ParamString returns a string parameter.
func (e *ActionEnv) ParamString(key string) string {
	return stringValue(e.Param(key))
}

// ParamStringSlice returns a string list parameter.
func (e *ActionEnv) ParamStringSlice(key string) []string {
	return toStringSlice(e.Param(key))
}

// ParamIntSlice returns a positive integer list parameter (accepting []int, []any, or comma-separated strings).
func (e *ActionEnv) ParamIntSlice(key string) []int {
	raw := e.Param(key)
	if raw == nil {
		return nil
	}
	var out []int
	switch v := raw.(type) {
	case []int:
		for _, id := range v {
			if id > 0 {
				out = append(out, id)
			}
		}
	case []any:
		for _, item := range v {
			if n, ok := numberValue(item); ok && int(n) > 0 {
				out = append(out, int(n))
			} else if s := stringValue(item); s != "" {
				if id, err := strconv.Atoi(s); err == nil && id > 0 {
					out = append(out, id)
				}
			}
		}
	case string:
		for _, part := range toStringSlice(v) {
			if id, err := strconv.Atoi(part); err == nil && id > 0 {
				out = append(out, id)
			}
		}
	}
	return out
}

// ParamFloat returns a numeric parameter.
func (e *ActionEnv) ParamFloat(key string) float64 {
	number, _ := numberValue(e.Param(key))
	return number
}

// ParamInt returns an integer parameter.
func (e *ActionEnv) ParamInt(key string) int {
	return intValue(e.Param(key), 0)
}

// ParamBool returns a boolean parameter.
func (e *ActionEnv) ParamBool(key string) bool {
	value, _ := boolValue(e.Param(key))
	return value
}

// ParamMap returns a map parameter.
func (e *ActionEnv) ParamMap(key string) map[string]any {
	value, ok := asAnyMap(e.Param(key))
	if !ok {
		return map[string]any{}
	}
	return value
}

// InputValue resolves a resolved input by full path, exact name or trailing
// path segment (compatible with `outputs.A.torrents` style declarations).
func (e *ActionEnv) InputValue(name string) (any, bool) {
	if e == nil {
		return nil, false
	}
	if value, ok := e.Inputs[name]; ok && !isEmptyValue(value) {
		return value, true
	}
	for path, value := range e.Inputs {
		if path == name || pathSuffix(path) == name {
			if !isEmptyValue(value) {
				return value, true
			}
		}
	}
	return nil, false
}

func pathSuffix(path string) string {
	for index := len(path) - 1; index >= 0; index-- {
		if path[index] == '.' {
			return path[index+1:]
		}
	}
	return path
}

// List resolves a context artifact partition (artifacts first, then the typed
// field, then declared inputs).
func (e *ActionEnv) List(name string) []any {
	if e == nil {
		return nil
	}
	if e.Context != nil {
		if value := e.Context.Artifact(name); !isEmptyValue(value) {
			return toAnySlice(value)
		}
	}
	if value, ok := e.InputValue(name); ok {
		return toAnySlice(value)
	}
	return nil
}

// SetList stores a list back into the context artifacts and typed partition.
func (e *ActionEnv) SetList(name string, items []any) {
	if e == nil {
		return
	}
	e.EnsureContext()
	e.Context.SetArtifact(name, items)
}

// ---------------------------------------------------------------------------
// registry
// ---------------------------------------------------------------------------

// Registry holds the action implementations keyed by V2 class name.
type Registry struct {
	mu        sync.RWMutex
	handlers  map[string]ActionHandler
	order     []string
	deps      *ActionDependencies
	stopCheck func(workflowID int) bool
}

// NewRegistry builds a registry with the 15 built-in actions registered.
func NewRegistry(deps *ActionDependencies) *Registry {
	registry := &Registry{
		handlers: make(map[string]ActionHandler, 16),
		deps:     deps,
	}
	registerBuiltinActions(registry)
	return registry
}

// Register adds one handler. Duplicated or empty type names are rejected.
func (r *Registry) Register(handler ActionHandler) error {
	if handler == nil {
		return fmt.Errorf("动作处理器不能为空")
	}
	actionType := handler.Type()
	if actionType == "" {
		return fmt.Errorf("动作类型不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handlers == nil {
		r.handlers = make(map[string]ActionHandler)
	}
	if _, exists := r.handlers[actionType]; exists {
		return fmt.Errorf("动作类型已注册：%s", actionType)
	}
	r.handlers[actionType] = handler
	r.order = append(r.order, actionType)
	return nil
}

// MustRegister registers a handler and panics on error (programming error).
func (r *Registry) MustRegister(handler ActionHandler) {
	if err := r.Register(handler); err != nil {
		panic(err)
	}
}

// Get returns the handler registered for a V2 class name.
func (r *Registry) Get(actionType string) (ActionHandler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	handler, ok := r.handlers[actionType]
	return handler, ok
}

// Types lists the registered action types in registration order.
func (r *Registry) Types() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// Contract returns the contract of one action type.
func (r *Registry) Contract(actionType string) (ActionContract, bool) {
	handler, ok := r.Get(actionType)
	if !ok {
		return ActionContract{}, false
	}
	return handler.Contract(), true
}

// ListActions returns the descriptors required by
// GET /api/v1/workflow/actions.
func (r *Registry) ListActions() []ActionDescriptor {
	r.mu.RLock()
	order := append([]string(nil), r.order...)
	handlers := make(map[string]ActionHandler, len(r.handlers))
	for key, handler := range r.handlers {
		handlers[key] = handler
	}
	r.mu.RUnlock()

	descriptors := make([]ActionDescriptor, 0, len(order))
	for _, actionType := range order {
		handler, ok := handlers[actionType]
		if !ok {
			continue
		}
		descriptors = append(descriptors, ActionDescriptor{
			Type:        handler.Type(),
			Name:        handler.Name(),
			Description: handler.Description(),
			Contract:    handler.Contract(),
			Data:        handler.Data(),
		})
	}
	return descriptors
}

// Dependencies returns the injected dependencies.
func (r *Registry) Dependencies() *ActionDependencies {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.deps
}

// SetDependencies replaces the injected dependencies.
func (r *Registry) SetDependencies(deps *ActionDependencies) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deps = deps
}

// SetStopChecker installs the global stop flag lookup used to cancel actions.
func (r *Registry) SetStopChecker(checker func(workflowID int) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopCheck = checker
}

// IsStopped reports whether the workflow was globally stopped.
func (r *Registry) IsStopped(workflowID int) bool {
	r.mu.RLock()
	checker := r.stopCheck
	r.mu.RUnlock()
	if checker == nil {
		return false
	}
	return checker(workflowID)
}

func (r *Registry) cancelled(ctx context.Context, workflowID int) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return r.IsStopped(workflowID)
}

// ---------------------------------------------------------------------------
// single action execution
// ---------------------------------------------------------------------------

// ExecuteAction runs one action with retry, loop, timeout and cancellation
// handling (mirrors WorkFlowManager.execute / _run_action_with_loop).
func (r *Registry) ExecuteAction(ctx context.Context, workflowID int, action Action, actx *ActionContext) ActionResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if actx == nil {
		actx = NewActionContext()
	}
	actx.EnsurePartitions()
	handler, ok := r.Get(action.Type)
	if !ok {
		return ActionResult{
			Success:  false,
			Message:  fmt.Sprintf("未知动作类型：%s", action.Type),
			Context:  actx,
			Outputs:  map[string]any{},
			Attempts: 1,
		}
	}
	contract := handler.Contract()
	inputs := BuildActionInputs(actx, action, contract)
	retry := resolveRetryPolicy(action)
	current := actx
	var last ActionResult
	for attempt := 1; attempt <= retry.maxAttempts; attempt++ {
		if r.cancelled(ctx, workflowID) {
			return ActionResult{Success: false, Message: cancelledMessage, Context: current, Outputs: map[string]any{}, Attempts: attempt}
		}
		result := r.runAttempt(ctx, workflowID, handler, action, current, inputs, attempt, retry.maxAttempts)
		result.Attempts = attempt
		if result.Context == nil {
			result.Context = current
		}
		if result.Outputs == nil {
			result.Outputs = map[string]any{}
		}
		if result.Success {
			return result
		}
		last = result
		current = result.Context
		if r.cancelled(ctx, workflowID) {
			return ActionResult{Success: false, Message: cancelledMessage, Context: current, Outputs: map[string]any{}, Attempts: attempt}
		}
		if attempt < retry.maxAttempts {
			if err := sleepWithContext(ctx, retry.delay(attempt)); err != nil {
				return ActionResult{Success: false, Message: cancelledMessage, Context: current, Outputs: map[string]any{}, Attempts: attempt}
			}
		}
	}
	if last.Attempts == 0 {
		last.Attempts = retry.maxAttempts
	}
	if last.Message == "" {
		last.Message = fmt.Sprintf("动作执行失败：%s", action.Type)
	}
	return last
}

func (r *Registry) runAttempt(parent context.Context, workflowID int, handler ActionHandler, action Action, actx *ActionContext, inputs map[string]any, attempt, maxAttempts int) ActionResult {
	timeout, hasTimeout := actionTimeout(action)
	attemptCtx := parent
	var cancel context.CancelFunc
	if hasTimeout {
		attemptCtx, cancel = context.WithTimeout(parent, timeout)
		defer cancel()
	}
	loop, interval := resolveLoop(action)
	current := actx
	var last ActionResult
	for iteration := 1; ; iteration++ {
		env := &ActionEnv{
			WorkflowID:   workflowID,
			Action:       action,
			Context:      current.DeepCopy(),
			Inputs:       cloneAnyMap(inputs),
			Params:       mergeParams(handler.Data(), action.Data),
			Attempt:      attempt,
			MaxAttempts:  maxAttempts,
			Iteration:    iteration,
			Dependencies: r.Dependencies(),
			Cancel:       attemptCtx.Done(),
		}
		env.EnsureContext()
		result := r.invoke(attemptCtx, parent, handler, env, timeout)
		if result.Context == nil {
			result.Context = env.Context
		}
		if result.Outputs == nil {
			result.Outputs = map[string]any{}
		}
		last = result
		if !result.Success {
			return last
		}
		if !loop || result.NextPolicy == PolicyDone {
			return last
		}
		if r.cancelled(parent, workflowID) {
			return ActionResult{Success: false, Message: cancelledMessage, Context: result.Context, Outputs: map[string]any{}, Attempts: attempt}
		}
		if err := sleepWithContext(attemptCtx, interval); err != nil {
			if parent.Err() != nil {
				return ActionResult{Success: false, Message: cancelledMessage, Context: result.Context, Outputs: map[string]any{}, Attempts: attempt}
			}
			return ActionResult{Success: false, Message: timeoutMessage(timeout), Context: current, Outputs: map[string]any{}, Attempts: attempt}
		}
		current = result.Context
	}
}

func (r *Registry) invoke(ctx, parent context.Context, handler ActionHandler, env *ActionEnv, timeout time.Duration) ActionResult {
	done := make(chan ActionResult, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				done <- ActionResult{
					Success:  false,
					Message:  fmt.Sprintf("动作执行异常：%v", recovered),
					Context:  env.Context,
					Outputs:  map[string]any{},
					Attempts: env.Attempt,
				}
			}
		}()
		done <- handler.Execute(env)
	}()
	select {
	case result := <-done:
		return result
	case <-ctx.Done():
		if parent.Err() != nil {
			return ActionResult{Success: false, Message: cancelledMessage, Context: env.Context, Outputs: map[string]any{}, Attempts: env.Attempt}
		}
		return ActionResult{Success: false, Message: timeoutMessage(timeout), Context: env.Context, Outputs: map[string]any{}, Attempts: env.Attempt}
	}
}

// ---------------------------------------------------------------------------
// retry / loop / timeout configuration
// ---------------------------------------------------------------------------

type retryPolicy struct {
	maxAttempts int
	interval    time.Duration
	backoff     float64
}

func (p retryPolicy) delay(failedAttempts int) time.Duration {
	if p.interval <= 0 {
		return 0
	}
	multiplier := 1.0
	for i := 1; i < failedAttempts; i++ {
		multiplier *= p.backoff
	}
	return time.Duration(float64(p.interval) * multiplier)
}

func resolveRetryPolicy(action Action) retryPolicy {
	policy := retryPolicy{maxAttempts: 1, interval: 0, backoff: 1}
	settings := action.Retry
	if len(settings) == 0 && action.Data != nil {
		if nested, ok := asAnyMap(action.Data["retry"]); ok {
			settings = nested
		}
	}
	if len(settings) == 0 {
		return policy
	}
	if value, ok := settings["max_attempts"]; ok {
		policy.maxAttempts = intValue(value, 1)
		if policy.maxAttempts < 1 {
			policy.maxAttempts = 1
		}
	}
	if value, ok := settings["interval"]; ok {
		if seconds, ok := numberValue(value); ok && seconds > 0 {
			policy.interval = time.Duration(seconds * float64(time.Second))
		}
	}
	if value, ok := settings["backoff"]; ok {
		if multiplier, ok := numberValue(value); ok && multiplier >= 1 {
			policy.backoff = multiplier
		}
	}
	return policy
}

func resolveLoop(action Action) (bool, time.Duration) {
	if action.Data == nil {
		return false, 0
	}
	enabled, _ := boolValue(action.Data["loop"])
	seconds, hasInterval := numberValue(action.Data["loop_interval"])
	if !enabled || !hasInterval || seconds <= 0 {
		return false, 0
	}
	return true, time.Duration(seconds * float64(time.Second))
}

func actionTimeout(action Action) (time.Duration, bool) {
	if action.Timeout > 0 {
		return time.Duration(action.Timeout) * time.Second, true
	}
	if action.Data != nil {
		if seconds, ok := numberValue(action.Data["timeout"]); ok && seconds > 0 {
			return time.Duration(seconds * float64(time.Second)), true
		}
	}
	return 0, false
}

func timeoutMessage(timeout time.Duration) string {
	return fmt.Sprintf("动作执行超时（%s秒）", formatSeconds(timeout))
}

func formatSeconds(timeout time.Duration) string {
	seconds := timeout.Seconds()
	if seconds == float64(int64(seconds)) {
		return strconv.FormatInt(int64(seconds), 10)
	}
	return strconv.FormatFloat(seconds, 'f', -1, 64)
}

func sleepWithContext(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func mergeParams(defaults, overrides map[string]any) map[string]any {
	merged := make(map[string]any, len(defaults)+len(overrides))
	for key, value := range defaults {
		merged[key] = cloneAny(value)
	}
	for key, value := range overrides {
		merged[key] = cloneAny(value)
	}
	return merged
}

// ---------------------------------------------------------------------------
// shared handler base
// ---------------------------------------------------------------------------

type baseAction struct {
	actionType        string
	actionName        string
	actionDescription string
	contract          ActionContract
	defaults          map[string]any
}

func newBase(actionType, name, description string, inputs, outputs []ContractField, concurrencyKey string, defaults map[string]any) baseAction {
	return baseAction{
		actionType:        actionType,
		actionName:        name,
		actionDescription: description,
		contract: ActionContract{
			Inputs:          inputs,
			Outputs:         outputs,
			ConditionFields: append([]ContractField(nil), outputs...),
			ConcurrencyKey:  concurrencyKey,
		},
		defaults: defaults,
	}
}

func (b baseAction) Type() string { return b.actionType }

func (b baseAction) Name() string { return b.actionName }

func (b baseAction) Description() string { return b.actionDescription }

func (b baseAction) Contract() ActionContract {
	contract := b.contract
	contract.Inputs = append([]ContractField(nil), b.contract.Inputs...)
	contract.Outputs = append([]ContractField(nil), b.contract.Outputs...)
	contract.ConditionFields = append([]ContractField(nil), b.contract.ConditionFields...)
	return contract
}

func (b baseAction) Data() map[string]any {
	return cloneAnyMap(b.defaults)
}

// outputField builds a declared output / condition field.
func outputField(name, label, kind, merge, identity string) ContractField {
	return ContractField{Name: name, Label: label, Kind: kind, Merge: merge, Identity: identity}
}

// inputField builds a declared input.
func inputField(name, label, kind string) ContractField {
	return ContractField{Name: name, Label: label, Kind: kind}
}
