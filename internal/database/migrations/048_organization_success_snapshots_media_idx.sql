-- +goose Up

-- 加速 ListCompletedIntentTargetPathsTx 按 (media_source, media_id, media_type) 定位同媒体历史整理批次，
-- 避免在事务内扫描全部已完成的 organization_files。
CREATE INDEX IF NOT EXISTS organization_success_snapshots_media_idx
    ON organization_success_snapshots (LOWER(media_source), media_id, LOWER(media_type), batch_id);

-- +goose Down

DROP INDEX IF EXISTS organization_success_snapshots_media_idx;
