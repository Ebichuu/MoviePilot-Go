// Package workflow implements the dependency-free core of the MoviePilot V2
// workflow engine: the DAG executor, the restricted condition expression
// evaluator, contract driven input/output resolution and the 15 built-in
// actions.
//
// The package intentionally depends on the Go standard library only. Anything
// that needs persistence, transport or service wiring is injected through the
// ActionDependencies callback struct by the application layer.
package workflow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Trigger types mirror Workflow.trigger_type in the V2 data model.
const (
	TriggerTimer  = "timer"
	TriggerEvent  = "event"
	TriggerManual = "manual"
)

// Workflow states mirror the V2 five state model.
const (
	StateWaiting = "W"
	StateRunning = "R"
	StatePaused  = "P"
	StateSuccess = "S"
	StateFailed  = "F"
)

// Node execution states used by the executor and persisted in
// Workflow.execution_state.
const (
	NodePending   = "pending"
	NodeQueued    = "queued"
	NodeRunning   = "running"
	NodeSuccess   = "success"
	NodeFailed    = "failed"
	NodeSkipped   = "skipped"
	NodeCompleted = "completed"
)

// Join policies (Action.join_policy / Action.data.join_policy / flow).
const (
	JoinAllSuccess = "all_success"
	JoinAnySuccess = "any_success"
	JoinAllDone    = "all_done"
	JoinFailFast   = "fail_fast"
)

// Failure policies (Action.fail_policy).
const (
	FailStop     = "stop"
	FailContinue = "continue"
	FailIgnore   = "ignore"
)

// Branch policies (Action.branch_policy).
const (
	BranchParallel  = "parallel"
	BranchExclusive = "exclusive"
)

// PolicyDone is returned in ActionResult.NextPolicy by a handler to signal that
// a `loop` action has completed. It mirrors BaseAction.done / job_done.
const PolicyDone = "done"

// DefaultMaxWorkers mirrors DEFAULT_WORKFLOW_MAX_WORKERS.
const DefaultMaxWorkers = 4

// ArtifactFields are the ActionContext list partitions that are also exposed as
// artifacts (ARTIFACT_FIELDS in V2).
var ArtifactFields = []string{"torrents", "medias", "fileitems", "downloads", "sites", "subscribes"}

// Workflow is the persisted workflow definition (table `workflow`).
type Workflow struct {
	ID              int            `json:"id"`
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	Timer           string         `json:"timer"`
	TriggerType     string         `json:"trigger_type"`
	EventType       string         `json:"event_type"`
	EventConditions map[string]any `json:"event_conditions"`
	State           string         `json:"state"`
	CurrentAction   string         `json:"current_action"`
	Result          string         `json:"result"`
	RunCount        int            `json:"run_count"`
	Actions         []Action       `json:"actions"`
	Flows           []ActionFlow   `json:"flows"`
	Context         map[string]any `json:"context"`
	ExecutionConfig map[string]any `json:"execution_config"`
	ExecutionState  map[string]any `json:"execution_state"`
	AddTime         string         `json:"add_time"`
	LastTime        string         `json:"last_time"`
}

// MarshalJSON serializes Workflow matching V2 `schemas.Workflow`:
// unset optional string fields serialize as JSON `null` (not `""`),
// empty collections serialize as `{}` / `[]`, and DB-only `context` is omitted.
func (w Workflow) MarshalJSON() ([]byte, error) {
	optStr := func(s string) *string {
		if s == "" {
			return nil
		}
		v := s
		return &v
	}
	eventConds := w.EventConditions
	if eventConds == nil {
		eventConds = map[string]any{}
	}
	actions := w.Actions
	if actions == nil {
		actions = []Action{}
	}
	flows := w.Flows
	if flows == nil {
		flows = []ActionFlow{}
	}
	execConfig := w.ExecutionConfig
	if execConfig == nil {
		execConfig = map[string]any{}
	}
	execState := w.ExecutionState
	if execState == nil {
		execState = map[string]any{}
	}
	type workflowWire struct {
		ID              int            `json:"id"`
		Name            *string        `json:"name"`
		Description     *string        `json:"description"`
		Timer           *string        `json:"timer"`
		TriggerType     *string        `json:"trigger_type"`
		EventType       *string        `json:"event_type"`
		EventConditions map[string]any `json:"event_conditions"`
		State           *string        `json:"state"`
		CurrentAction   *string        `json:"current_action"`
		Result          *string        `json:"result"`
		RunCount        int            `json:"run_count"`
		Actions         []Action       `json:"actions"`
		Flows           []ActionFlow   `json:"flows"`
		ExecutionConfig map[string]any `json:"execution_config"`
		ExecutionState  map[string]any `json:"execution_state"`
		AddTime         *string        `json:"add_time"`
		LastTime        *string        `json:"last_time"`
	}
	return json.Marshal(workflowWire{
		ID:              w.ID,
		Name:            optStr(w.Name),
		Description:     optStr(w.Description),
		Timer:           optStr(w.Timer),
		TriggerType:     optStr(w.TriggerType),
		EventType:       optStr(w.EventType),
		EventConditions: eventConds,
		State:           optStr(w.State),
		CurrentAction:   optStr(w.CurrentAction),
		Result:          optStr(w.Result),
		RunCount:        w.RunCount,
		Actions:         actions,
		Flows:           flows,
		ExecutionConfig: execConfig,
		ExecutionState:  execState,
		AddTime:         optStr(w.AddTime),
		LastTime:        optStr(w.LastTime),
	})
}

// WorkflowShare mirrors the share payload of POST /workflow/share and
// POST /workflow/fork. actions/flows/context/event_conditions are JSON strings.
type WorkflowShare struct {
	ID              int    `json:"id"`
	ShareTitle      string `json:"share_title"`
	ShareComment    string `json:"share_comment"`
	ShareUser       string `json:"share_user"`
	ShareUID        string `json:"share_uid"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	Timer           string `json:"timer"`
	TriggerType     string `json:"trigger_type"`
	EventType       string `json:"event_type"`
	EventConditions string `json:"event_conditions"`
	Actions         string `json:"actions"`
	Flows           string `json:"flows"`
	Context         string `json:"context"`
	Count           int    `json:"count"`
	Date            string `json:"date"`
}

// Action is one DAG node. Type is the V2 class name (e.g. FetchRssAction).
type Action struct {
	ID             string         `json:"id"`
	Type           string         `json:"type"`
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	Position       map[string]any `json:"position"`
	Data           map[string]any `json:"data"`
	Inputs         []string       `json:"inputs,omitempty"`
	Outputs        any            `json:"outputs,omitempty"`
	JoinPolicy     string         `json:"join_policy,omitempty"`
	FailPolicy     string         `json:"fail_policy,omitempty"`
	BranchPolicy   string         `json:"branch_policy,omitempty"`
	ConcurrencyKey string         `json:"concurrency_key,omitempty"`
	Timeout        int            `json:"timeout,omitempty"`
	Retry          map[string]any `json:"retry,omitempty"`

	// VueFlow GraphNode fields so MoviePilot-Frontend v2.15.6 renders nodes
	// cleanly even when WorkflowActionsDialog assigns actions directly to nodes.value.
	Dimensions       map[string]any `json:"dimensions,omitempty"`
	ComputedPosition map[string]any `json:"computedPosition,omitempty"`
	HandleBounds     map[string]any `json:"handleBounds,omitempty"`
	Events           map[string]any `json:"events,omitempty"`
	Selected         *bool          `json:"selected,omitempty"`
	Dragging         *bool          `json:"dragging,omitempty"`
	Resizing         *bool          `json:"resizing,omitempty"`
	Initialized      *bool          `json:"initialized,omitempty"`
	IsParent         *bool          `json:"isParent,omitempty"`
}

// ActionFlow is one DAG edge.
type ActionFlow struct {
	ID           string         `json:"id"`
	Type         string         `json:"type,omitempty"`
	Source       string         `json:"source"`
	Target       string         `json:"target"`
	Animated     bool           `json:"animated"`
	Data         map[string]any `json:"data,omitempty"`
	Condition    string         `json:"condition,omitempty"`
	JoinPolicy   string         `json:"join_policy,omitempty"`
	BranchPolicy string         `json:"branch_policy,omitempty"`
	Events       map[string]any `json:"events,omitempty"`
	Selected     *bool          `json:"selected,omitempty"`
}

// ActionContext is the global workflow context shared (by copy) between nodes.
type ActionContext struct {
	Content         any               `json:"content"`
	Torrents        []any             `json:"torrents"`
	Medias          []any             `json:"medias"`
	FileItems       []any             `json:"fileitems"`
	Downloads       []any             `json:"downloads"`
	Sites           []any             `json:"sites"`
	Subscribes      []any             `json:"subscribes"`
	WorkflowContext map[string]any    `json:"workflow_context"`
	NodeOutputs     map[string]any    `json:"node_outputs"`
	RuntimeState    map[string]any    `json:"runtime_state"`
	Artifacts       map[string]any    `json:"artifacts"`
	ExecuteHistory  []ActionExecution `json:"execute_history"`
	Progress        int               `json:"progress"`
}

// ActionResult is the value returned by an action handler / ExecuteAction.
type ActionResult struct {
	Success    bool           `json:"success"`
	Message    string         `json:"message"`
	Context    *ActionContext `json:"context"`
	Outputs    map[string]any `json:"outputs"`
	NextPolicy string         `json:"next_policy"`
	Attempts   int            `json:"attempts"`
}

// ActionExecution is one history entry.
type ActionExecution struct {
	Action  string `json:"action"`
	Result  bool   `json:"result"`
	Message string `json:"message"`
}

// ContractField describes one declared action input or output.
type ContractField struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Merge    string `json:"merge"`
	Identity string `json:"identity"`
}

// ActionContract mirrors BaseAction.contract plus the derived condition fields.
type ActionContract struct {
	Inputs          []ContractField `json:"inputs"`
	Outputs         []ContractField `json:"outputs"`
	ConditionFields []ContractField `json:"condition_fields"`
	ConcurrencyKey  string          `json:"concurrency_key"`
}

// ActionDescriptor is the element shape returned by
// GET /api/v1/workflow/actions.
type ActionDescriptor struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Contract    ActionContract `json:"contract"`
	Data        map[string]any `json:"data"`
}

// ExecutionState is the structured resume state persisted in
// Workflow.execution_state.
type ExecutionState struct {
	Version int               `json:"version"`
	Nodes   map[string]any    `json:"nodes"`
	Outputs map[string]any    `json:"outputs"`
	Errors  map[string]string `json:"errors"`
	Runtime map[string]any    `json:"runtime"`
}

// NewExecutionState returns an initialized v1 execution state.
func NewExecutionState() *ExecutionState {
	state := &ExecutionState{Version: 1}
	state.Ensure()
	return state
}

// Ensure initializes the maps and the version field.
func (s *ExecutionState) Ensure() {
	if s.Version <= 0 {
		s.Version = 1
	}
	if s.Nodes == nil {
		s.Nodes = map[string]any{}
	}
	if s.Outputs == nil {
		s.Outputs = map[string]any{}
	}
	if s.Errors == nil {
		s.Errors = map[string]string{}
	}
	if s.Runtime == nil {
		s.Runtime = map[string]any{}
	}
}

// NodeState reads the persisted state of one node. Nodes may be stored either
// as a plain string or as a metadata object with a "state" key.
func (s *ExecutionState) NodeState(id string) (string, bool) {
	if s == nil || s.Nodes == nil {
		return "", false
	}
	raw, ok := s.Nodes[id]
	if !ok {
		return "", false
	}
	switch value := raw.(type) {
	case string:
		return value, true
	case map[string]any:
		state, ok := value["state"].(string)
		return state, ok
	case map[string]string:
		state, ok := value["state"]
		return state, ok
	default:
		return fmt.Sprint(value), true
	}
}

// SetNodeState stores the state of one node, preserving existing metadata.
func (s *ExecutionState) SetNodeState(id, state string) {
	s.Ensure()
	if id == "" {
		return
	}
	metadata, _ := s.Nodes[id].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["state"] = state
	s.Nodes[id] = metadata
}

// SetNodeMetadata replaces the metadata object of one node.
func (s *ExecutionState) SetNodeMetadata(id string, metadata map[string]any) {
	s.Ensure()
	if id == "" {
		return
	}
	s.Nodes[id] = cloneAnyMap(metadata)
}

// SetOutput records the outputs of one node.
func (s *ExecutionState) SetOutput(id string, outputs map[string]any) {
	s.Ensure()
	if id == "" {
		return
	}
	s.Outputs[id] = cloneAnyMap(outputs)
}

// Clone returns a deep copy of the execution state.
func (s *ExecutionState) Clone() *ExecutionState {
	if s == nil {
		return NewExecutionState()
	}
	clone := &ExecutionState{Version: s.Version}
	copied, ok := deepCopyValue(reflect.ValueOf(*s)).Interface().(ExecutionState)
	if !ok {
		return NewExecutionState()
	}
	clone = &copied
	clone.Ensure()
	return clone
}

// NewActionContext returns an ActionContext with initialized partitions.
func NewActionContext() *ActionContext {
	ctx := &ActionContext{}
	ctx.EnsurePartitions()
	return ctx
}

// EnsurePartitions guarantees the four context partitions exist and copies
// legacy non-empty artifact fields into Artifacts (ensure_context_partitions).
func (c *ActionContext) EnsurePartitions() {
	if c == nil {
		return
	}
	if c.WorkflowContext == nil {
		c.WorkflowContext = map[string]any{}
	}
	if c.NodeOutputs == nil {
		c.NodeOutputs = map[string]any{}
	}
	if c.RuntimeState == nil {
		c.RuntimeState = map[string]any{}
	}
	if c.Artifacts == nil {
		c.Artifacts = map[string]any{}
	}
	for _, name := range ArtifactFields {
		value := c.ArtifactField(name)
		if isEmptyValue(value) {
			continue
		}
		if _, ok := c.Artifacts[name]; !ok {
			c.Artifacts[name] = value
		}
	}
}

// ArtifactField returns the typed list field for one artifact name.
func (c *ActionContext) ArtifactField(name string) any {
	if c == nil {
		return nil
	}
	switch name {
	case "torrents":
		return c.Torrents
	case "medias":
		return c.Medias
	case "fileitems":
		return c.FileItems
	case "downloads":
		return c.Downloads
	case "sites":
		return c.Sites
	case "subscribes":
		return c.Subscribes
	default:
		return nil
	}
}

// SetArtifact stores a value in Artifacts and mirrors the six typed list
// partitions so that both `artifacts.medias` and `context.medias` stay in sync.
func (c *ActionContext) SetArtifact(name string, value any) {
	if c == nil || name == "" {
		return
	}
	c.EnsurePartitions()
	c.Artifacts[name] = value
	switch name {
	case "torrents":
		c.Torrents = toAnySlice(value)
	case "medias":
		c.Medias = toAnySlice(value)
	case "fileitems":
		c.FileItems = toAnySlice(value)
	case "downloads":
		c.Downloads = toAnySlice(value)
	case "sites":
		c.Sites = toAnySlice(value)
	case "subscribes":
		c.Subscribes = toAnySlice(value)
	case "content":
		c.Content = value
	case "progress":
		if number, ok := numberValue(value); ok {
			c.Progress = int(number)
		}
	}
}

// Artifact resolves one artifact value: the Artifacts entry first, then the
// typed list partition.
func (c *ActionContext) Artifact(name string) any {
	if c == nil {
		return nil
	}
	if c.Artifacts != nil {
		if value, ok := c.Artifacts[name]; ok && !isEmptyValue(value) {
			return value
		}
	}
	return c.ArtifactField(name)
}

// AppendHistory appends one execution history entry.
func (c *ActionContext) AppendHistory(entry ActionExecution) {
	if c == nil {
		return
	}
	c.ExecuteHistory = append(c.ExecuteHistory, entry)
}

// DeepCopy returns an isolated copy of the context. Maps and slices are copied
// recursively so parallel nodes never share mutable state.
func (c *ActionContext) DeepCopy() *ActionContext {
	if c == nil {
		return &ActionContext{}
	}
	copied, ok := deepCopyValue(reflect.ValueOf(*c)).Interface().(ActionContext)
	if !ok {
		return &ActionContext{}
	}
	return &copied
}

// EnsureDefaults applies V2 create defaults (state W, trigger timer).
func (w *Workflow) EnsureDefaults() {
	if w == nil {
		return
	}
	if w.State == "" {
		w.State = StateWaiting
	}
	if w.TriggerType == "" {
		w.TriggerType = TriggerTimer
	}
	if w.EventConditions == nil {
		w.EventConditions = map[string]any{}
	}
	if w.ExecutionConfig == nil {
		w.ExecutionConfig = map[string]any{}
	}
	if w.ExecutionState == nil {
		w.ExecutionState = map[string]any{}
	}
}

// ActionByID looks up one action by node id.
func (w *Workflow) ActionByID(id string) (Action, bool) {
	if w == nil {
		return Action{}, false
	}
	for _, action := range w.Actions {
		if action.ID == id {
			return action, true
		}
	}
	return Action{}, false
}

// ActionTypeNames returns a stable, sorted list of node ids.
func (w *Workflow) ActionIDs() []string {
	if w == nil {
		return nil
	}
	ids := make([]string, 0, len(w.Actions))
	for _, action := range w.Actions {
		ids = append(ids, action.ID)
	}
	return ids
}

// ---------------------------------------------------------------------------
// generic helpers
// ---------------------------------------------------------------------------

// deepCopyValue recursively copies maps, slices, arrays, pointers and structs.
func deepCopyValue(value reflect.Value) reflect.Value {
	if !value.IsValid() {
		return value
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		copied := reflect.New(value.Type()).Elem()
		copied.Set(deepCopyValue(value.Elem()))
		return copied
	case reflect.Map:
		if value.IsNil() {
			return value
		}
		copied := reflect.MakeMapWithSize(value.Type(), value.Len())
		iter := value.MapRange()
		for iter.Next() {
			copied.SetMapIndex(deepCopyValue(iter.Key()), deepCopyValue(iter.Value()))
		}
		return copied
	case reflect.Slice:
		if value.IsNil() {
			return value
		}
		copied := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := 0; i < value.Len(); i++ {
			copied.Index(i).Set(deepCopyValue(value.Index(i)))
		}
		return copied
	case reflect.Array:
		copied := reflect.New(value.Type()).Elem()
		for i := 0; i < value.Len(); i++ {
			copied.Index(i).Set(deepCopyValue(value.Index(i)))
		}
		return copied
	case reflect.Ptr:
		if value.IsNil() {
			return value
		}
		copied := reflect.New(value.Type().Elem())
		copied.Elem().Set(deepCopyValue(value.Elem()))
		return copied
	case reflect.Struct:
		copied := reflect.New(value.Type()).Elem()
		copied.Set(value)
		for i := 0; i < value.NumField(); i++ {
			field := copied.Field(i)
			if !field.CanSet() {
				continue
			}
			field.Set(deepCopyValue(value.Field(i)))
		}
		return copied
	default:
		return value
	}
}

// cloneAny deep copies an arbitrary value.
func cloneAny(value any) any {
	if value == nil {
		return nil
	}
	return deepCopyValue(reflect.ValueOf(value)).Interface()
}

// cloneAnyMap deep copies a map[string]any.
func cloneAnyMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	copied := make(map[string]any, len(source))
	for key, value := range source {
		copied[key] = cloneAny(value)
	}
	return copied
}

// cloneStringMap deep copies a map[string]string.
func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return map[string]string{}
	}
	copied := make(map[string]string, len(source))
	for key, value := range source {
		copied[key] = value
	}
	return copied
}

// isEmptyValue mirrors Python falsiness for the values we handle.
func isEmptyValue(value any) bool {
	if value == nil {
		return true
	}
	switch typed := value.(type) {
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	case map[string]string:
		return len(typed) == 0
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return reflected.Len() == 0
	case reflect.Ptr, reflect.Interface:
		return reflected.IsNil()
	}
	return false
}

// toAnySlice normalizes any slice-like value into []any.
func toAnySlice(value any) []any {
	if value == nil {
		return nil
	}
	if typed, ok := value.([]any); ok {
		return typed
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array:
		items := make([]any, 0, reflected.Len())
		for i := 0; i < reflected.Len(); i++ {
			items = append(items, reflected.Index(i).Interface())
		}
		return items
	default:
		return []any{value}
	}
}

// toStringSlice normalizes a list-like parameter into []string.
func toStringSlice(value any) []string {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case string:
		parts := strings.Split(typed, ",")
		result := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				result = append(result, part)
			}
		}
		return result
	}
	items := toAnySlice(value)
	result := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(fmt.Sprint(item))
		if text != "" {
			result = append(result, text)
		}
	}
	return result
}

// stringValue renders a scalar value the way Python str() would for the values
// used by the workflow engine.
func stringValue(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(value)
	}
}

// numberValue extracts a float64 from any numeric value.
func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// intValue extracts an int from any numeric value.
func intValue(value any, fallback int) int {
	if number, ok := numberValue(value); ok {
		return int(number)
	}
	return fallback
}

// boolValue extracts a bool from any value.
func boolValue(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "y", "on":
			return true, true
		case "false", "0", "no", "n", "off":
			return false, true
		}
		return false, false
	default:
		if number, ok := numberValue(value); ok {
			return number != 0, true
		}
		return false, false
	}
}

// sortedKeys returns the sorted keys of a map[string]any for deterministic
// iteration.
func sortedKeys(source map[string]any) []string {
	if len(source) == 0 {
		return nil
	}
	keys := make([]string, 0, len(source))
	for key := range source {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// roundProgress mirrors round(finished/total*100).
func roundProgress(finished, total int) int {
	if total <= 0 {
		return 0
	}
	return int(float64(finished)/float64(total)*100 + 0.5)
}
