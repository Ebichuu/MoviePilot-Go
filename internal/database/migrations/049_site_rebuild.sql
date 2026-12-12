-- +goose Up

-- 1. 先解除 download_intent_plans 对 sites 的外键，避免清空旧站点数据时连带删除
--    download_intent_plans -> download_intent_success_inputs -> organization_success_snapshots。
--    site_id 保留为普通整数列。
ALTER TABLE download_intent_plans
    DROP CONSTRAINT IF EXISTS download_intent_plans_site_id_fkey;

-- 2. 尚未拿到种子文件（未交给下载器）的下载计划标成失败；已交给下载器或已完成的保持不动。
UPDATE download_intents
SET state = 'failed',
    last_error = '站点模块已重建，请重新搜索',
    updated_at = now()
WHERE state IN ('planned', 'submitting')
  AND (torrent_hash IS NULL OR btrim(torrent_hash) = '')
  AND id IN (SELECT intent_id FROM download_intent_plans);

-- 3. 清空旧站点及其附属数据（站点图标缓存存在 sites.config._site_icon 中，随 sites 一并清空）。
DELETE FROM site_rss_items;
DELETE FROM site_rss_cursors;
DELETE FROM site_userdata;
DELETE FROM site_statistics;
DELETE FROM sites;

-- 4. 重置 sites 自增序列到 10001：1..10000 保留给内置站点编号，自定义站点从 10001 开始。
SELECT setval(pg_get_serial_sequence('sites', 'id'), 10001, false);

-- 5. 清空全局站点勾选设置（等于“使用全部已添加的站”）。
UPDATE settings
SET value = '[]'::jsonb,
    updated_at = now()
WHERE key IN ('IndexerSites', 'RssSites');

-- 6. 站点认证参数 UserSiteAuthParams 保留，仅清除旧认证状态以便重建后重新验证一次。
DELETE FROM settings
WHERE key = 'UserSiteAuthStatus';

-- 7. 清空订阅里绑定的旧站点编号，订阅本身完整保留。
UPDATE subscriptions
SET config = jsonb_set(config, '{v2,sites}', '[]'::jsonb, false),
    updated_at = now()
WHERE config ? 'v2'
  AND jsonb_typeof(config->'v2') = 'object'
  AND (config->'v2') ? 'sites';

UPDATE subscriptions
SET config = jsonb_set(config, '{sites}', '[]'::jsonb, false),
    updated_at = now()
WHERE config ? 'sites';

-- 8. 清空工作流动作参数里的旧站点列表，工作流本身完整保留。
UPDATE workflow
SET actions = (
    SELECT COALESCE(
        jsonb_agg(
            CASE
                WHEN jsonb_typeof(action) = 'object'
                     AND jsonb_typeof(action->'data') = 'object'
                     AND (action->'data') ? 'sites'
                THEN jsonb_set(action, '{data,sites}', '[]'::jsonb, false)
                WHEN jsonb_typeof(action) = 'object'
                     AND jsonb_typeof(action->'data') = 'object'
                     AND jsonb_typeof(action->'data'->'params') = 'object'
                     AND (action->'data'->'params') ? 'sites'
                THEN jsonb_set(action, '{data,params,sites}', '[]'::jsonb, false)
                ELSE action
            END
            ORDER BY ord
        ),
        '[]'::jsonb
    )
    FROM jsonb_array_elements(actions) WITH ORDINALITY AS elem(action, ord)
)
WHERE jsonb_typeof(actions) = 'array'
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements(actions) AS elem(action)
      WHERE jsonb_typeof(action) = 'object'
        AND jsonb_typeof(action->'data') = 'object'
        AND (
            (action->'data') ? 'sites'
            OR (jsonb_typeof(action->'data'->'params') = 'object' AND (action->'data'->'params') ? 'sites')
        )
  );

-- 9. 写入一次性系统提示标记，应用启动后向系统消息中心推送“站点已重建，请重新添加站点”。
INSERT INTO settings (key, value, encrypted, updated_at)
VALUES (
    'SiteRebuildNoticePending',
    '{"pending": true, "title": "站点模块已重建", "message": "站点已重建，请重新添加站点"}'::jsonb,
    false,
    now()
)
ON CONFLICT (key) DO UPDATE
SET value = EXCLUDED.value,
    encrypted = false,
    updated_at = now();

-- +goose Down

DELETE FROM settings
WHERE key = 'SiteRebuildNoticePending';
