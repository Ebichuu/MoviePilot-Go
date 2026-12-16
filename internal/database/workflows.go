package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const workflowSelectColumns = `
	id, name, description, timer, trigger_type, event_type,
	event_conditions, state, current_action, result, run_count,
	actions, flows, context, execution_config, execution_state,
	add_time, last_time`

func scanWorkflow(row pgx.Row) (workflow.Workflow, error) {
	var (
		wf            workflow.Workflow
		rawEventCond  []byte
		rawActions    []byte
		rawFlows      []byte
		rawContext    []byte
		rawExecConfig []byte
		rawExecState  []byte
	)
	err := row.Scan(
		&wf.ID,
		&wf.Name,
		&wf.Description,
		&wf.Timer,
		&wf.TriggerType,
		&wf.EventType,
		&rawEventCond,
		&wf.State,
		&wf.CurrentAction,
		&wf.Result,
		&wf.RunCount,
		&rawActions,
		&rawFlows,
		&rawContext,
		&rawExecConfig,
		&rawExecState,
		&wf.AddTime,
		&wf.LastTime,
	)
	if err != nil {
		return workflow.Workflow{}, err
	}
	wf.EventConditions = decodeJSONMap(rawEventCond)
	wf.Actions = decodeJSONActions(rawActions)
	wf.Flows = decodeJSONFlows(rawFlows)
	wf.Context = decodeJSONMap(rawContext)
	wf.ExecutionConfig = decodeJSONMap(rawExecConfig)
	wf.ExecutionState = decodeJSONMap(rawExecState)
	return wf, nil
}

func decodeJSONMap(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func decodeJSONActions(raw []byte) []workflow.Action {
	if len(raw) == 0 {
		return []workflow.Action{}
	}
	var out []workflow.Action
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return []workflow.Action{}
	}
	return out
}

func decodeJSONFlows(raw []byte) []workflow.ActionFlow {
	if len(raw) == 0 {
		return []workflow.ActionFlow{}
	}
	var out []workflow.ActionFlow
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return []workflow.ActionFlow{}
	}
	return out
}

func marshalJSONOrDefault(value any, fallback string) []byte {
	if value == nil {
		return []byte(fallback)
	}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) == 0 || string(encoded) == "null" {
		return []byte(fallback)
	}
	return encoded
}

// ListWorkflows 返回全部工作流（含暂停），按 id 升序。
func (s *Store) ListWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	rows, err := s.db.Pool.Query(ctx, `SELECT `+workflowSelectColumns+` FROM workflow ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询工作流列表: %w", err)
	}
	defer rows.Close()
	list := make([]workflow.Workflow, 0)
	for rows.Next() {
		wf, scanErr := scanWorkflow(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("读取工作流: %w", scanErr)
		}
		list = append(list, wf)
	}
	return list, rows.Err()
}

// GetWorkflow 按 ID 获取工作流。
func (s *Store) GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error) {
	wf, err := scanWorkflow(s.db.Pool.QueryRow(ctx, `SELECT `+workflowSelectColumns+` FROM workflow WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return workflow.Workflow{}, false, nil
	}
	if err != nil {
		return workflow.Workflow{}, false, fmt.Errorf("查询工作流 %d: %w", id, err)
	}
	return wf, true, nil
}

// GetWorkflowByName 按名称精确查询工作流（V2 名称唯一性校验）。
func (s *Store) GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error) {
	wf, err := scanWorkflow(s.db.Pool.QueryRow(ctx, `SELECT `+workflowSelectColumns+` FROM workflow WHERE name = $1 LIMIT 1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return workflow.Workflow{}, false, nil
	}
	if err != nil {
		return workflow.Workflow{}, false, fmt.Errorf("按名称查询工作流: %w", err)
	}
	return wf, true, nil
}

// CreateWorkflow 新建工作流并返回分配的 ID。
func (s *Store) CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error) {
	if strings.TrimSpace(wf.State) == "" {
		wf.State = workflow.StatePaused
	}
	if strings.TrimSpace(wf.TriggerType) == "" {
		wf.TriggerType = workflow.TriggerTimer
	}
	var id int
	err := s.db.Pool.QueryRow(ctx, `
		INSERT INTO workflow (
			name, description, timer, trigger_type, event_type,
			event_conditions, state, current_action, result, run_count,
			actions, flows, context, execution_config, execution_state,
			add_time, last_time
		) VALUES (
			$1, $2, $3, $4, $5,
			$6::jsonb, $7, $8, $9, $10,
			$11::jsonb, $12::jsonb, $13::jsonb, $14::jsonb, $15::jsonb,
			$16, $17
		) RETURNING id`,
		wf.Name, wf.Description, wf.Timer, wf.TriggerType, wf.EventType,
		marshalJSONOrDefault(wf.EventConditions, "{}"), wf.State, wf.CurrentAction, wf.Result, wf.RunCount,
		marshalJSONOrDefault(wf.Actions, "[]"), marshalJSONOrDefault(wf.Flows, "[]"),
		marshalJSONOrDefault(wf.Context, "{}"), marshalJSONOrDefault(wf.ExecutionConfig, "{}"),
		marshalJSONOrDefault(wf.ExecutionState, "{}"), wf.AddTime, wf.LastTime,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("创建工作流: %w", err)
	}
	return id, nil
}

// UpdateWorkflow 更新工作流定义与配置字段。
func (s *Store) UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error) {
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE workflow SET
			name = $2,
			description = $3,
			timer = $4,
			trigger_type = $5,
			event_type = $6,
			event_conditions = $7::jsonb,
			state = $8,
			current_action = $9,
			result = $10,
			run_count = $11,
			actions = $12::jsonb,
			flows = $13::jsonb,
			context = $14::jsonb,
			execution_config = $15::jsonb,
			execution_state = $16::jsonb,
			last_time = $17
		WHERE id = $1`,
		wf.ID, wf.Name, wf.Description, wf.Timer, wf.TriggerType, wf.EventType,
		marshalJSONOrDefault(wf.EventConditions, "{}"), wf.State, wf.CurrentAction, wf.Result, wf.RunCount,
		marshalJSONOrDefault(wf.Actions, "[]"), marshalJSONOrDefault(wf.Flows, "[]"),
		marshalJSONOrDefault(wf.Context, "{}"), marshalJSONOrDefault(wf.ExecutionConfig, "{}"),
		marshalJSONOrDefault(wf.ExecutionState, "{}"), wf.LastTime,
	)
	if err != nil {
		return false, fmt.Errorf("更新工作流 %d: %w", wf.ID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteWorkflow 删除工作流并同步清理 `WorkflowCache-{id}` 系统配置缓存键。
func (s *Store) DeleteWorkflow(ctx context.Context, id int) (bool, error) {
	tag, err := s.db.Pool.Exec(ctx, `DELETE FROM workflow WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("删除工作流 %d: %w", id, err)
	}
	_ = s.DeleteWorkflowCache(ctx, id)
	return tag.RowsAffected() > 0, nil
}

// DeleteWorkflowCache 删除 V2 `WorkflowCache-{id}` 缓存键（对应 settings 表）。
func (s *Store) DeleteWorkflowCache(ctx context.Context, id int) error {
	_, err := s.db.Pool.Exec(ctx, `DELETE FROM settings WHERE key = $1`, fmt.Sprintf("WorkflowCache-%d", id))
	return err
}

// SetWorkflowState 直接修改工作流状态（用于 start/pause）。
func (s *Store) SetWorkflowState(ctx context.Context, id int, state string) error {
	_, err := s.db.Pool.Exec(ctx, `UPDATE workflow SET state = $2 WHERE id = $1`, id, state)
	return err
}

// StartWorkflow 置工作流为运行中（R）。
func (s *Store) StartWorkflow(ctx context.Context, id int) error {
	return s.SetWorkflowState(ctx, id, workflow.StateRunning)
}

// SucceedWorkflow 标记工作流成功（S），递增 run_count、记录 last_time 并清空执行进度与上下文，
// 保证定时/事件/手动下次触发可重新完整执行；暂停态（P）不被覆盖。
func (s *Store) SucceedWorkflow(ctx context.Context, id int, result, lastTime string) error {
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE workflow
		SET state = $2, run_count = run_count + 1, result = $3, last_time = $4,
			current_action = '', context = '{}'::jsonb, execution_state = '{}'::jsonb
		WHERE id = $1 AND state <> $5`,
		id, workflow.StateSuccess, result, lastTime, workflow.StatePaused,
	)
	return err
}

// FailWorkflow 标记工作流失败（F）并记录错误与时间；严格保留 V2 约束：暂停态（P）不被覆盖。
func (s *Store) FailWorkflow(ctx context.Context, id int, result, lastTime string) error {
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE workflow
		SET state = $2, result = $3, last_time = $4
		WHERE id = $1 AND state <> $5`,
		id, workflow.StateFailed, result, lastTime, workflow.StatePaused,
	)
	return err
}

// WorkflowRunRecord 是单次工作流执行的持久化运行历史记录（含逐步执行明细）。
type WorkflowRunRecord struct {
	WorkflowID  int64
	Trigger     string
	Status      string
	StatusLabel string
	StartedAt   time.Time
	DurationMS  int64
	Error       string
	Steps       []workflow.StepTrace
}

// RecordWorkflowRun 将单次工作流执行及其步骤轨迹写入 workflow_runs 表。
func (s *Store) RecordWorkflowRun(ctx context.Context, run WorkflowRunRecord) error {
	if s == nil || s.db == nil || s.db.Pool == nil || run.WorkflowID <= 0 {
		return nil
	}
	steps := run.Steps
	if steps == nil {
		steps = []workflow.StepTrace{}
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		stepsJSON = []byte("[]")
	}
	trigger := strings.TrimSpace(run.Trigger)
	if trigger == "" {
		trigger = "manual"
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO workflow_runs (workflow_id, trigger_source, status, status_label, started_at, duration_ms, error_message, steps)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)`,
		run.WorkflowID, trigger, run.Status, run.StatusLabel, run.StartedAt, run.DurationMS, strings.TrimSpace(run.Error), stepsJSON,
	)
	return err
}

// ResetWorkflow 重置工作流为等待态（W），清空进度、结果、上下文与执行态。
func (s *Store) ResetWorkflow(ctx context.Context, id int, resetCount bool) error {
	if resetCount {
		_, err := s.db.Pool.Exec(ctx, `
			UPDATE workflow
			SET state = $2, result = '', current_action = '',
				context = '{}'::jsonb, execution_state = '{}'::jsonb, run_count = 0
			WHERE id = $1`,
			id, workflow.StateWaiting,
		)
		return err
	}
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE workflow
		SET state = $2, result = '', current_action = '',
			context = '{}'::jsonb, execution_state = '{}'::jsonb
		WHERE id = $1`,
		id, workflow.StateWaiting,
	)
	return err
}

// StepWorkflow 在节点状态跃迁时持久化 current_action（逗号追加）、context 与 execution_state。
func (s *Store) StepWorkflow(
	ctx context.Context,
	id int,
	completedActionID string,
	contextMap map[string]any,
	executionState map[string]any,
) error {
	completedActionID = strings.TrimSpace(completedActionID)
	if completedActionID == "" {
		_, err := s.db.Pool.Exec(ctx, `
			UPDATE workflow
			SET context = $2::jsonb, execution_state = $3::jsonb
			WHERE id = $1`,
			id, marshalJSONOrDefault(contextMap, "{}"), marshalJSONOrDefault(executionState, "{}"),
		)
		return err
	}
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE workflow
		SET current_action = CASE
				WHEN current_action = '' THEN $2
				WHEN (',' || current_action || ',') LIKE ('%,' || $2 || ',%') THEN current_action
				ELSE current_action || ',' || $2
			END,
			context = $3::jsonb,
			execution_state = $4::jsonb
		WHERE id = $1`,
		id, completedActionID, marshalJSONOrDefault(contextMap, "{}"), marshalJSONOrDefault(executionState, "{}"),
	)
	return err
}

// ListEnabledEventWorkflows 返回所有非暂停的事件触发工作流。
func (s *Store) ListEnabledEventWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+workflowSelectColumns+`
		FROM workflow
		WHERE trigger_type = $1 AND state <> $2
		ORDER BY id ASC`,
		workflow.TriggerEvent, workflow.StatePaused,
	)
	if err != nil {
		return nil, fmt.Errorf("查询事件触发工作流: %w", err)
	}
	defer rows.Close()
	list := make([]workflow.Workflow, 0)
	for rows.Next() {
		wf, scanErr := scanWorkflow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, wf)
	}
	return list, rows.Err()
}

// ListEnabledTimerWorkflows 返回所有非暂停的定时触发工作流（含空 trigger_type 兼容）。
func (s *Store) ListEnabledTimerWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT `+workflowSelectColumns+`
		FROM workflow
		WHERE (trigger_type = $1 OR trigger_type = '') AND state <> $2
		ORDER BY id ASC`,
		workflow.TriggerTimer, workflow.StatePaused,
	)
	if err != nil {
		return nil, fmt.Errorf("查询定时触发工作流: %w", err)
	}
	defer rows.Close()
	list := make([]workflow.Workflow, 0)
	for rows.Next() {
		wf, scanErr := scanWorkflow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, wf)
	}
	return list, rows.Err()
}
