package workflow

import (
	"encoding/json"
	"testing"
)

func TestWorkflowMarshalJSONNullOptionalStringsAndV2Shape(t *testing.T) {
	t.Parallel()

	wf := Workflow{
		ID:          7,
		Name:        "测试工作流",
		TriggerType: TriggerManual,
		State:       StatePaused,
		Context:     map[string]any{"secret": "internal"},
	}
	raw, err := json.Marshal(wf)
	if err != nil {
		t.Fatalf("json.Marshal(Workflow) error: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}

	if _, hasContext := decoded["context"]; hasContext {
		t.Fatalf("V2 schemas.Workflow omits DB-only context, got %#v", decoded["context"])
	}

	for _, nullField := range []string{"description", "timer", "event_type", "current_action", "result", "add_time", "last_time"} {
		val, exists := decoded[nullField]
		if !exists {
			t.Fatalf("expected key %q to be present in JSON", nullField)
		}
		if val != nil {
			t.Fatalf("expected unset %q to serialize as JSON null, got %#v", nullField, val)
		}
	}

	if decoded["name"] != "测试工作流" || decoded["trigger_type"] != TriggerManual || decoded["state"] != StatePaused {
		t.Fatalf("unexpected non-empty fields: %#v", decoded)
	}
	for _, emptyMapField := range []string{"event_conditions", "execution_config", "execution_state"} {
		m, ok := decoded[emptyMapField].(map[string]any)
		if !ok || len(m) != 0 {
			t.Fatalf("expected %q to be empty JSON object {}, got %#v", emptyMapField, decoded[emptyMapField])
		}
	}
	for _, emptySliceField := range []string{"actions", "flows"} {
		arr, ok := decoded[emptySliceField].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("expected %q to be empty JSON array [], got %#v", emptySliceField, decoded[emptySliceField])
		}
	}
}
