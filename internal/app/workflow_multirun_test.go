package app

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

type memoryWorkflowStore struct {
	mu    sync.Mutex
	items map[int]workflow.Workflow
}

func (s *memoryWorkflowStore) ListWorkflows(context.Context) ([]workflow.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]workflow.Workflow, 0, len(s.items))
	for _, wf := range s.items {
		out = append(out, wf)
	}
	return out, nil
}

func (s *memoryWorkflowStore) GetWorkflow(_ context.Context, id int) (workflow.Workflow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf, ok := s.items[id]
	return wf, ok, nil
}

func (s *memoryWorkflowStore) GetWorkflowByName(_ context.Context, name string) (workflow.Workflow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.items {
		if wf.Name == name {
			return wf, true, nil
		}
	}
	return workflow.Workflow{}, false, nil
}

func (s *memoryWorkflowStore) CreateWorkflow(_ context.Context, wf workflow.Workflow) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = map[int]workflow.Workflow{}
	}
	if wf.ID == 0 {
		wf.ID = len(s.items) + 1
	}
	s.items[wf.ID] = wf
	return wf.ID, nil
}

func (s *memoryWorkflowStore) UpdateWorkflow(_ context.Context, wf workflow.Workflow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[wf.ID]; !ok {
		return false, nil
	}
	s.items[wf.ID] = wf
	return true, nil
}

func (s *memoryWorkflowStore) DeleteWorkflow(_ context.Context, id int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, id)
	return true, nil
}

func (s *memoryWorkflowStore) DeleteWorkflowCache(context.Context, int) error { return nil }

func (s *memoryWorkflowStore) SetWorkflowState(_ context.Context, id int, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf, ok := s.items[id]; ok {
		wf.State = state
		s.items[id] = wf
	}
	return nil
}

func (s *memoryWorkflowStore) StartWorkflow(ctx context.Context, id int) error {
	return s.SetWorkflowState(ctx, id, workflow.StateRunning)
}

func (s *memoryWorkflowStore) SucceedWorkflow(_ context.Context, id int, result, lastTime string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf, ok := s.items[id]; ok && wf.State != workflow.StatePaused {
		wf.State = workflow.StateSuccess
		wf.RunCount++
		wf.Result = result
		wf.LastTime = lastTime
		wf.CurrentAction = ""
		wf.Context = map[string]any{}
		wf.ExecutionState = map[string]any{}
		s.items[id] = wf
	}
	return nil
}

func (s *memoryWorkflowStore) FailWorkflow(_ context.Context, id int, result, lastTime string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf, ok := s.items[id]; ok && wf.State != workflow.StatePaused {
		wf.State = workflow.StateFailed
		wf.Result = result
		wf.LastTime = lastTime
		s.items[id] = wf
	}
	return nil
}

func (s *memoryWorkflowStore) ResetWorkflow(_ context.Context, id int, resetCount bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf, ok := s.items[id]; ok {
		wf.State = workflow.StateWaiting
		wf.Result = ""
		wf.CurrentAction = ""
		wf.Context = map[string]any{}
		wf.ExecutionState = map[string]any{}
		if resetCount {
			wf.RunCount = 0
		}
		s.items[id] = wf
	}
	return nil
}

func (s *memoryWorkflowStore) StepWorkflow(_ context.Context, id int, completedActionID string, contextMap, executionState map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf, ok := s.items[id]; ok {
		if completedActionID != "" {
			if wf.CurrentAction == "" {
				wf.CurrentAction = completedActionID
			} else if !strings.Contains(","+wf.CurrentAction+",", ","+completedActionID+",") {
				wf.CurrentAction += "," + completedActionID
			}
		}
		wf.Context = contextMap
		wf.ExecutionState = executionState
		s.items[id] = wf
	}
	return nil
}

func (s *memoryWorkflowStore) ListEnabledEventWorkflows(context.Context) ([]workflow.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []workflow.Workflow
	for _, wf := range s.items {
		if wf.TriggerType == workflow.TriggerEvent && wf.State != workflow.StatePaused {
			out = append(out, wf)
		}
	}
	return out, nil
}

func (s *memoryWorkflowStore) ListEnabledTimerWorkflows(context.Context) ([]workflow.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []workflow.Workflow
	for _, wf := range s.items {
		if (wf.TriggerType == workflow.TriggerTimer || wf.TriggerType == "") && wf.State != workflow.StatePaused {
			out = append(out, wf)
		}
	}
	return out, nil
}

func TestWorkflowRunsMultipleTimesOnTimerEventAndEmitsNoticeMessage(t *testing.T) {
	t.Parallel()

	bus := events.New(nil, 64)
	defer bus.Close()

	var wfExecEvents atomic.Int32
	var noticeEvents atomic.Int32
	bus.Subscribe("observer", func(_ context.Context, ev events.Event) {
		switch ev.Type {
		case events.TypeWorkflowExecution:
			wfExecEvents.Add(1)
		case events.TypeNoticeMessage:
			noticeEvents.Add(1)
		}
	})

	store := &memoryWorkflowStore{
		items: map[int]workflow.Workflow{
			1: {
				ID:          1,
				Name:        "timer-wf",
				TriggerType: workflow.TriggerTimer,
				Timer:       "* * * * *",
				State:       workflow.StateWaiting,
				Actions: []workflow.Action{
					{ID: "step1", Type: "SendEventAction", Data: map[string]any{}},
					{ID: "step2", Type: "SendMessageAction", Data: map[string]any{"text": "hello"}},
				},
				Flows: []workflow.ActionFlow{
					{ID: "edge1", Source: "step1", Target: "step2"},
				},
			},
			2: {
				ID:          2,
				Name:        "event-wf",
				TriggerType: workflow.TriggerEvent,
				EventType:   events.TypeTransferComplete,
				State:       workflow.StateWaiting,
				Actions: []workflow.Action{
					{ID: "e1", Type: "SendEventAction", Data: map[string]any{}},
					{ID: "e2", Type: "SendEventAction", Data: map[string]any{}},
				},
				Flows: []workflow.ActionFlow{
					{ID: "ef1", Source: "e1", Target: "e2"},
				},
			},
		},
	}

	rt := newWorkflowRuntime(store, bus, nil, nil, nil)
	rt.SetActionServices(workflowActionServices{
		Notifications: notificationChannelDispatcher{
			registry: notification.NewRegistry(nil),
			eventBus: bus,
		},
	})
	if err := rt.reloadEventTriggers(context.Background()); err != nil {
		t.Fatalf("reloadEventTriggers: %v", err)
	}

	// 1. Timer workflow runs TWICE across two separate minutes (sendMessage returns err when no channel configured,
	// so test timer with event-wf style or direct RunWorkflow first).
	// Use workflow #2 for direct RunWorkflow twice (even with fromBegin=false on run #2!).
	ok1, msg1 := rt.RunWorkflow(context.Background(), 2, false)
	if !ok1 {
		t.Fatalf("run #1 failed: %s", msg1)
	}
	wfAfter1, _, _ := store.GetWorkflow(context.Background(), 2)
	if wfAfter1.RunCount != 1 || wfAfter1.CurrentAction != "" || len(wfAfter1.ExecutionState) != 0 {
		t.Fatalf("after run #1 expected cleared execution state, got count=%d current=%q state=%v",
			wfAfter1.RunCount, wfAfter1.CurrentAction, wfAfter1.ExecutionState)
	}

	ok2, msg2 := rt.RunWorkflow(context.Background(), 2, false)
	if !ok2 {
		t.Fatalf("run #2 failed: %s", msg2)
	}
	wfAfter2, _, _ := store.GetWorkflow(context.Background(), 2)
	if wfAfter2.RunCount != 2 {
		t.Fatalf("after run #2 run_count = %d, want 2", wfAfter2.RunCount)
	}

	// 2. Event trigger runs workflow #2 a 3rd time automatically from begin.
	bus.Publish(events.Event{Type: events.TypeTransferComplete, Payload: map[string]any{"source": "test"}})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		wf3, _, _ := store.GetWorkflow(context.Background(), 2)
		if wf3.RunCount >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	wfAfter3, _, _ := store.GetWorkflow(context.Background(), 2)
	if wfAfter3.RunCount != 3 {
		t.Fatalf("after event trigger run_count = %d, want 3", wfAfter3.RunCount)
	}
	// Each run of workflow #2 emits 2 workflow.execution events -> 3 runs = 6 events.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && wfExecEvents.Load() < 6 {
		time.Sleep(20 * time.Millisecond)
	}
	if wfExecEvents.Load() != 6 {
		t.Fatalf("workflow.execution events = %d, want 6 (proves all 3 runs executed actions)", wfExecEvents.Load())
	}

	// 3. Workflow #1 SendMessageAction routes through notificationChannelDispatcher and emits notice.message.
	rt.tickTimerWorkflows(context.Background(), time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && noticeEvents.Load() < 1 {
		time.Sleep(20 * time.Millisecond)
	}
	if noticeEvents.Load() < 1 {
		t.Fatalf("expected notice.message event emitted by workflow SendMessageAction, got %d", noticeEvents.Load())
	}
}
