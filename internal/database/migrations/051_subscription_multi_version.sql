-- +goose Up

-- 允许同季多版本订阅（默认空字符串，完全兼容经典 V2 订阅结构）。
ALTER TABLE subscriptions
    ADD COLUMN IF NOT EXISTS version_name TEXT NOT NULL DEFAULT '';

DROP INDEX IF EXISTS subscriptions_identified_identity_idx;
DROP INDEX IF EXISTS subscriptions_unidentified_identity_idx;

CREATE UNIQUE INDEX subscriptions_identified_identity_idx
    ON subscriptions (
        username,
        media_type,
        lower(btrim(media_source)),
        btrim(media_id),
        COALESCE(season, -1),
        lower(btrim(version_name))
    )
    WHERE media_source IS NOT NULL
      AND media_id IS NOT NULL
      AND completed_at IS NULL;

CREATE UNIQUE INDEX subscriptions_unidentified_identity_idx
    ON subscriptions (
        username,
        media_type,
        lower(btrim(title)),
        btrim(COALESCE(year, '')),
        COALESCE(season, -1),
        lower(btrim(version_name))
    )
    WHERE media_source IS NULL
      AND media_id IS NULL
      AND completed_at IS NULL;

-- +goose Down

DROP INDEX IF EXISTS subscriptions_unidentified_identity_idx;
DROP INDEX IF EXISTS subscriptions_identified_identity_idx;

CREATE UNIQUE INDEX subscriptions_identified_identity_idx
    ON subscriptions (
        username,
        media_type,
        lower(btrim(media_source)),
        btrim(media_id),
        COALESCE(season, -1)
    )
    WHERE media_source IS NOT NULL
      AND media_id IS NOT NULL
      AND completed_at IS NULL;

CREATE UNIQUE INDEX subscriptions_unidentified_identity_idx
    ON subscriptions (
        username,
        media_type,
        lower(btrim(title)),
        btrim(COALESCE(year, '')),
        COALESCE(season, -1)
    )
    WHERE media_source IS NULL
      AND media_id IS NULL
      AND completed_at IS NULL;

ALTER TABLE subscriptions
    DROP COLUMN IF EXISTS version_name;
