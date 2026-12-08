package workflow

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// Output merge strategies (§3.7).
const (
	MergeReplace       = "replace"
	MergeDict          = "merge_dict"
	MergeAppendUnique  = "append_unique"
	MergeFirstNonEmpty = "first_non_empty"
)

// IsArtifactField reports whether name is one of the six artifact partitions.
func IsArtifactField(name string) bool {
	for _, field := range ArtifactFields {
		if field == name {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// contract resolution
// ---------------------------------------------------------------------------

// ResolveInputPaths resolves the declared inputs of an action:
// action.inputs → action.data.inputs → contract inputs. Strings are split by
// line, each line being one dot separated context path.
func ResolveInputPaths(action Action, contract ActionContract) []string {
	if paths := normalizeInputDeclaration(action.Inputs); len(paths) > 0 {
		return paths
	}
	if action.Data != nil {
		if paths := normalizeInputDeclaration(action.Data["inputs"]); len(paths) > 0 {
			return paths
		}
	}
	paths := make([]string, 0, len(contract.Inputs))
	for _, field := range contract.Inputs {
		if field.Name != "" {
			paths = append(paths, field.Name)
		}
	}
	return paths
}

func normalizeInputDeclaration(declaration any) []string {
	switch typed := declaration.(type) {
	case nil:
		return nil
	case string:
		return splitInputLines(typed)
	case []string:
		paths := make([]string, 0, len(typed))
		for _, line := range typed {
			paths = append(paths, splitInputLines(line)...)
		}
		return paths
	case []any:
		paths := make([]string, 0, len(typed))
		for _, item := range typed {
			paths = append(paths, splitInputLines(stringValue(item))...)
		}
		return paths
	default:
		return nil
	}
}

func splitInputLines(text string) []string {
	lines := strings.Split(text, "\n")
	paths := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

// ResolveOutputFields resolves the declared outputs of an action:
// action.outputs → action.data.outputs → contract outputs. Declarations given
// as a list are normalized by name.
func ResolveOutputFields(action Action, contract ActionContract) []ContractField {
	ordered := make([]ContractField, 0, len(contract.Outputs))
	index := make(map[string]int, len(contract.Outputs))
	upsert := func(field ContractField) {
		if field.Name == "" {
			return
		}
		if at, ok := index[field.Name]; ok {
			existing := ordered[at]
			if field.Label != "" {
				existing.Label = field.Label
			}
			if field.Kind != "" {
				existing.Kind = field.Kind
			}
			if field.Merge != "" {
				existing.Merge = field.Merge
			}
			if field.Identity != "" {
				existing.Identity = field.Identity
			}
			ordered[at] = existing
			return
		}
		if field.Kind == "" {
			field.Kind = "scalar"
		}
		index[field.Name] = len(ordered)
		ordered = append(ordered, field)
	}
	for _, field := range contract.Outputs {
		upsert(field)
	}
	declared := declarationFields(action.Outputs)
	if action.Data != nil {
		declared = append(declared, declarationFields(action.Data["outputs"])...)
	}
	for _, field := range declared {
		upsert(field)
	}
	return ordered
}

func declarationFields(declaration any) []ContractField {
	switch typed := declaration.(type) {
	case nil:
		return nil
	case ContractField:
		return []ContractField{typed}
	case []ContractField:
		return append([]ContractField(nil), typed...)
	case string:
		fields := make([]ContractField, 0, 1)
		for _, name := range splitInputLines(typed) {
			fields = append(fields, ContractField{Name: name})
		}
		return fields
	case []string:
		fields := make([]ContractField, 0, len(typed))
		for _, name := range typed {
			if name = strings.TrimSpace(name); name != "" {
				fields = append(fields, ContractField{Name: name})
			}
		}
		return fields
	case []any:
		fields := make([]ContractField, 0, len(typed))
		for _, item := range typed {
			fields = append(fields, declarationFields(item)...)
		}
		return fields
	case map[string]any:
		fields := make([]ContractField, 0, len(typed))
		for _, name := range sortedKeys(typed) {
			fields = append(fields, fieldFromDeclaration(name, typed[name])...)
		}
		return fields
	case map[string]string:
		fields := make([]ContractField, 0, len(typed))
		for name, value := range typed {
			fields = append(fields, fieldFromDeclaration(name, value)...)
		}
		return fields
	default:
		return nil
	}
}

func fieldFromDeclaration(name string, declaration any) []ContractField {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	field := ContractField{Name: name}
	switch typed := declaration.(type) {
	case nil:
	case bool:
		if !typed {
			return nil
		}
	case string:
		switch typed {
		case MergeReplace, MergeDict, MergeAppendUnique, MergeFirstNonEmpty:
			field.Merge = typed
		default:
			field.Kind = typed
		}
	case map[string]any:
		if value, ok := typed["label"]; ok {
			field.Label = stringValue(value)
		}
		if value, ok := typed["kind"]; ok {
			field.Kind = stringValue(value)
		}
		if value, ok := typed["merge"]; ok {
			field.Merge = stringValue(value)
		}
		if value, ok := typed["identity"]; ok {
			field.Identity = stringValue(value)
		}
		if value, ok := typed["name"]; ok && stringValue(value) != "" {
			field.Name = stringValue(value)
		}
	case map[string]string:
		field.Label = typed["label"]
		field.Kind = typed["kind"]
		field.Merge = typed["merge"]
		field.Identity = typed["identity"]
		if typed["name"] != "" {
			field.Name = typed["name"]
		}
	default:
		return nil
	}
	return []ContractField{field}
}

// DeriveMergeStrategy implements the §3.7 default strategy derivation:
// list → append_unique (replace for Filter* / 过滤 actions on artifact fields),
// dict → merge_dict, scalar → first_non_empty.
func DeriveMergeStrategy(key string, action Action, field ContractField, value any) string {
	if field.Merge != "" {
		return field.Merge
	}
	kind := strings.ToLower(strings.TrimSpace(field.Kind))
	if kind == "" || kind == "scalar" {
		switch reflect.ValueOf(value).Kind() {
		case reflect.Slice, reflect.Array:
			kind = "list"
		case reflect.Map:
			kind = "dict"
		default:
			if field.Kind == "" {
				kind = "scalar"
			}
		}
	}
	switch kind {
	case "list", "array", "slice":
		if IsArtifactField(key) && isFilterAction(action) {
			return MergeReplace
		}
		return MergeAppendUnique
	case "dict", "map", "object":
		return MergeDict
	default:
		return MergeFirstNonEmpty
	}
}

func isFilterAction(action Action) bool {
	return strings.HasPrefix(action.Type, "Filter") || strings.HasPrefix(action.Name, "过滤")
}

// ---------------------------------------------------------------------------
// merging
// ---------------------------------------------------------------------------

// MergeValue merges incoming into current according to strategy. Identity is a
// dot separated path used by append_unique to deduplicate list items.
func MergeValue(current, incoming any, strategy, identity string) any {
	switch strategy {
	case MergeReplace:
		return incoming
	case MergeDict:
		return mergeDictValue(current, incoming)
	case MergeAppendUnique:
		return appendUniqueValue(current, incoming, identity)
	case MergeFirstNonEmpty:
		if !isEmptyValue(current) {
			return current
		}
		return incoming
	default:
		return incoming
	}
}

func mergeDictValue(current, incoming any) any {
	incomingMap, ok := asAnyMap(incoming)
	if !ok {
		return incoming
	}
	currentMap, ok := asAnyMap(current)
	if !ok {
		currentMap = map[string]any{}
	}
	merged := make(map[string]any, len(currentMap)+len(incomingMap))
	for key, value := range currentMap {
		merged[key] = value
	}
	for key, value := range incomingMap {
		merged[key] = cloneAny(value)
	}
	return merged
}

func asAnyMap(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case nil:
		return nil, false
	case map[string]any:
		return typed, true
	case map[string]string:
		converted := make(map[string]any, len(typed))
		for key, item := range typed {
			converted[key] = item
		}
		return converted, true
	}
	reflected := reflect.ValueOf(value)
	if reflected.Kind() != reflect.Map || reflected.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	converted := make(map[string]any, reflected.Len())
	iter := reflected.MapRange()
	for iter.Next() {
		converted[iter.Key().String()] = iter.Value().Interface()
	}
	return converted, true
}

func appendUniqueValue(current, incoming any, identity string) any {
	existing := toAnySlice(current)
	items := toAnySlice(incoming)
	if len(items) == 0 && current == nil {
		return nil
	}
	result := make([]any, 0, len(existing)+len(items))
	seen := make(map[string]struct{}, len(existing)+len(items))
	appendItem := func(item any) {
		if key, ok := mergeIdentityKey(item, identity); ok {
			if _, duplicate := seen[key]; duplicate {
				return
			}
			seen[key] = struct{}{}
		}
		result = append(result, item)
	}
	for _, item := range existing {
		appendItem(item)
	}
	for _, item := range items {
		appendItem(item)
	}
	return result
}

// mergeIdentityKey computes the dedupe key of one list item. When the identity
// path cannot be resolved the item is kept (false).
func mergeIdentityKey(item any, identity string) (string, bool) {
	if identity == "" {
		encoded, err := json.Marshal(item)
		if err != nil {
			return "", false
		}
		return "json:" + string(encoded), true
	}
	value := item
	for _, segment := range strings.Split(identity, ".") {
		next, ok := ReadValue(value, segment)
		if !ok {
			if offset, err := strconv.Atoi(segment); err == nil {
				next, ok = IndexValue(value, offset)
			}
		}
		if !ok {
			return "", false
		}
		value = next
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	return "id:" + string(encoded), true
}

// MergeOutputs merges an action result into the destination context following
// the declared output contract and returns the merged output values (used for
// node_outputs / runtime_state.last_outputs).
func MergeOutputs(ctx *ActionContext, action Action, contract ActionContract, outputs map[string]any) map[string]any {
	if ctx == nil {
		return map[string]any{}
	}
	ctx.EnsurePartitions()
	fields := ResolveOutputFields(action, contract)
	if len(outputs) == 0 && len(fields) > 0 {
		outputs = map[string]any{}
		for _, field := range fields {
			if value := ctx.Artifact(field.Name); !isEmptyValue(value) {
				outputs[field.Name] = value
			}
		}
	}
	merged := make(map[string]any, len(outputs))
	declared := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		declared[field.Name] = struct{}{}
		incoming, present := outputs[field.Name]
		if !present {
			continue
		}
		strategy := DeriveMergeStrategy(field.Name, action, field, incoming)
		current := ctx.Artifact(field.Name)
		result := MergeValue(current, incoming, strategy, field.Identity)
		ctx.SetArtifact(field.Name, result)
		merged[field.Name] = result
	}
	for _, key := range sortedKeys(outputs) {
		if _, ok := declared[key]; ok {
			continue
		}
		field := ContractField{Name: key}
		strategy := DeriveMergeStrategy(key, action, field, outputs[key])
		current := ctx.Artifact(key)
		result := MergeValue(current, outputs[key], strategy, "")
		ctx.SetArtifact(key, result)
		merged[key] = result
	}
	return merged
}

// MergeContextPartitions merges workflow_context / runtime_state / artifacts
// from a node result context into the main context (dict update semantics).
func MergeContextPartitions(dst *ActionContext, src *ActionContext) {
	if dst == nil || src == nil {
		return
	}
	dst.EnsurePartitions()
	for key, value := range src.WorkflowContext {
		dst.WorkflowContext[key] = cloneAny(value)
	}
	for key, value := range src.RuntimeState {
		dst.RuntimeState[key] = cloneAny(value)
	}
	for key, value := range src.Artifacts {
		dst.SetArtifact(key, cloneAny(value))
	}
	if src.Progress != 0 && src.Progress != dst.Progress {
		dst.Progress = src.Progress
	}
}

// RecordNodeOutputs writes context.node_outputs[actionID] and
// runtime_state.last_outputs.
func RecordNodeOutputs(ctx *ActionContext, actionID string, outputs map[string]any) {
	if ctx == nil || actionID == "" {
		return
	}
	ctx.EnsurePartitions()
	snapshot := cloneAnyMap(outputs)
	ctx.NodeOutputs[actionID] = snapshot
	ctx.RuntimeState["last_outputs"] = snapshot
}

// ---------------------------------------------------------------------------
// input resolution
// ---------------------------------------------------------------------------

// BuildActionInputs resolves the declared inputs of an action into
// {declaredPath: value} (§3.7). Missing paths are recorded as nil.
func BuildActionInputs(ctx *ActionContext, action Action, contract ActionContract) map[string]any {
	inputs := make(map[string]any)
	if ctx == nil {
		ctx = &ActionContext{}
	}
	for _, path := range ResolveInputPaths(action, contract) {
		value, ok := ResolveContextPath(ctx, path)
		if !ok {
			inputs[path] = nil
			continue
		}
		inputs[path] = value
	}
	return inputs
}

// ResolveContextPath resolves one dot separated context path. The first segment
// follows §3.6 name resolution; when the first segment names an ActionContext
// field that is empty the artifacts entry of the same name is used as fallback.
// Numeric segments address slices.
func ResolveContextPath(ctx *ActionContext, path string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, false
	}
	segments := strings.Split(trimmed, ".")
	first := segments[0]
	var value any
	ok := false
	if len(segments) == 1 {
		if fieldValue, isField := contextFieldValue(ctx, first); isField {
			if !isEmptyValue(fieldValue) {
				return fieldValue, true
			}
			if artifact, exists := ctx.Artifacts[first]; exists {
				return artifact, true
			}
			return fieldValue, true
		}
	}
	value, ok = lookupName(ctx, first)
	if !ok && ctx.Artifacts != nil {
		value, ok = ctx.Artifacts[first]
	}
	if !ok {
		return nil, false
	}
	for _, segment := range segments[1:] {
		if segment == "" {
			return nil, false
		}
		if offset, err := strconv.Atoi(segment); err == nil {
			next, found := IndexValue(value, offset)
			if !found {
				next, found = ReadValue(value, segment)
			}
			if !found {
				return nil, false
			}
			value = next
			continue
		}
		next, found := ReadValue(value, segment)
		if !found {
			return nil, false
		}
		value = next
	}
	return value, true
}

// contextFieldValue reports the ActionContext field matching a V2 field name.
func contextFieldValue(ctx *ActionContext, name string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	switch name {
	case "content":
		return ctx.Content, true
	case "torrents", "medias", "fileitems", "downloads", "sites", "subscribes":
		return ctx.ArtifactField(name), true
	case "workflow_context":
		return ctx.WorkflowContext, true
	case "node_outputs":
		return ctx.NodeOutputs, true
	case "runtime_state":
		return ctx.RuntimeState, true
	case "artifacts":
		return ctx.Artifacts, true
	case "execute_history":
		return ctx.ExecuteHistory, true
	case "progress":
		return ctx.Progress, true
	}
	return nil, false
}
