-- +goose Up

-- MoviePilot V2 工作流定义与运行状态持久化表（严格对齐 `app/db/models/workflow.py` 18 列）。
CREATE TABLE IF NOT EXISTS workflow (
    id               BIGSERIAL PRIMARY KEY,
    name             TEXT        NOT NULL,
    description      TEXT        NOT NULL DEFAULT '',
    timer            TEXT        NOT NULL DEFAULT '',
    trigger_type     TEXT        NOT NULL DEFAULT 'timer',
    event_type       TEXT        NOT NULL DEFAULT '',
    event_conditions JSONB       NOT NULL DEFAULT '{}'::jsonb,
    state            TEXT        NOT NULL DEFAULT 'W',
    current_action   TEXT        NOT NULL DEFAULT '',
    result           TEXT        NOT NULL DEFAULT '',
    run_count        INTEGER     NOT NULL DEFAULT 0,
    actions          JSONB       NOT NULL DEFAULT '[]'::jsonb,
    flows            JSONB       NOT NULL DEFAULT '[]'::jsonb,
    context          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    execution_config JSONB       NOT NULL DEFAULT '{}'::jsonb,
    execution_state  JSONB       NOT NULL DEFAULT '{}'::jsonb,
    add_time         TEXT        NOT NULL DEFAULT '',
    last_time        TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS ix_workflow_name
    ON workflow (name);

CREATE INDEX IF NOT EXISTS ix_workflow_state
    ON workflow (state);

CREATE INDEX IF NOT EXISTS ix_workflow_trigger_type_state
    ON workflow (trigger_type, state);

-- +goose Down

DROP TABLE IF EXISTS workflow;
