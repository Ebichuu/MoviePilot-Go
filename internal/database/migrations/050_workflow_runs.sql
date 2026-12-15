-- +goose Up

CREATE TABLE IF NOT EXISTS workflow_runs (
    id             BIGSERIAL PRIMARY KEY,
    workflow_id    BIGINT      NOT NULL REFERENCES workflow (id) ON DELETE CASCADE,
    trigger_source TEXT        NOT NULL DEFAULT 'manual',
    status         TEXT        NOT NULL DEFAULT 'success',
    status_label   TEXT        NOT NULL DEFAULT '已完成',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    duration_ms    BIGINT      NOT NULL DEFAULT 0,
    error_message  TEXT        NOT NULL DEFAULT '',
    steps          JSONB       NOT NULL DEFAULT '[]'::jsonb
);

CREATE INDEX IF NOT EXISTS ix_workflow_runs_workflow_started
    ON workflow_runs (workflow_id, started_at DESC, id DESC);

-- +goose Down

DROP TABLE IF EXISTS workflow_runs;
