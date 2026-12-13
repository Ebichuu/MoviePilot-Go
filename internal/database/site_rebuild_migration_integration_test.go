//go:build integration

package database

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

// TestSiteRebuildMigrationPostgres 完整验证迁移 049（计划第八节与第十二节）：
//   - 先解除 download_intent_plans.site_id 外键，避免连带删除下载计划与整理快照
//   - 未拿到种子文件的下载计划标成失败（原因“站点模块已重建，请重新搜索”）
//   - 已交给下载器/已完成的下载记录与整理成功快照完整保留
//   - 旧 sites / site_rss_cursors / site_rss_items / site_userdata / site_statistics 清空，自增序列重置到 10001
//   - IndexerSites / RssSites 清空；UserSiteAuthParams 保留、UserSiteAuthStatus 清除
//   - 订阅保留、subscriptions.config.v2.sites 清空
//   - 工作流保留、workflow.actions[*].data.sites 清空
//   - 写入系统消息标记 SiteRebuildNoticePending
func TestSiteRebuildMigrationPostgres(t *testing.T) {
	store := newSiteStatisticsIntegrationStore(t)

	var schema string
	if err := store.db.Pool.QueryRow(t.Context(), "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatalf("读取隔离 schema: %v", err)
	}
	migrationDB, _ := openSubscriptionV2StateMigrationDB(t, schema)

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	goose.SetBaseFS(migrationFS)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("设置 goose PostgreSQL 方言: %v", err)
	}
	if err := goose.DownToContext(ctx, migrationDB, "migrations", 48); err != nil {
		t.Fatalf("回退到迁移 048: %v", err)
	}
	// 补回 044 建立、049 即将解除的站点外键，真实复现从 v0.0.47 升级到 v0.0.50 的数据库结构。
	if _, err := store.db.Pool.Exec(ctx, `
		DO $$
		BEGIN
			IF NOT EXISTS (
				SELECT 1 FROM pg_constraint WHERE conname = 'download_intent_plans_site_id_fkey'
			) THEN
				ALTER TABLE download_intent_plans
					ADD CONSTRAINT download_intent_plans_site_id_fkey
					FOREIGN KEY (site_id) REFERENCES sites(id) ON DELETE CASCADE;
			END IF;
		END $$`); err != nil {
		t.Fatalf("恢复升级前站点外键: %v", err)
	}

	insertSubscriptionIntegrationUsers(t, store, "site-rebuild-owner")

	// 1. 写入旧站点（含站点图标缓存 _site_icon）及其附属表。
	var oldSiteID int
	if err := store.db.Pool.QueryRow(ctx, `
		INSERT INTO sites (name, domain, url, adapter, enabled, config, secrets)
		VALUES ('OldMTeam', 'old.m-team.cc', 'https://old.m-team.cc', 'mtorrent', true,
		        '{"pri":1,"_site_icon":{"url":"https://old.m-team.cc/favicon.ico","base64":"aWNvbg=="}}'::jsonb, '')
		RETURNING id`).Scan(&oldSiteID); err != nil {
		t.Fatalf("写入旧站点: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO site_rss_cursors (site_id, endpoint) VALUES ($1, 'https://old.m-team.cc/rss')`, oldSiteID); err != nil {
		t.Fatalf("写入旧 RSS cursor: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO site_rss_items (site_id, item_key, title) VALUES ($1, 'item-key-123456', 'Old Torrent')`, oldSiteID); err != nil {
		t.Fatalf("写入旧 RSS item: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO site_userdata (domain, name, updated_day, updated_time) VALUES ('old.m-team.cc', 'OldMTeam', '2026-12-12', '12:00:00')`); err != nil {
		t.Fatalf("写入旧 site_userdata: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO site_statistics (domain, success, fail) VALUES ('old.m-team.cc', 5, 1)`); err != nil {
		t.Fatalf("写入旧 site_statistics: %v", err)
	}

	// 2. 写入两条下载计划：一条尚未拿到种子（planned），一条已完成并绑定整理成功快照（completed）。
	downloaderID := "11111111-1111-1111-1111-111111111111"
	plannedIntentID := uuid.New()
	completedIntentID := uuid.New()
	batchID := uuid.New()

	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO download_intents (id, username, candidate_key, label, state)
		VALUES ($1, 'site-rebuild-owner', 'cand-planned', 'lbl-planned', 'planned')`, plannedIntentID); err != nil {
		t.Fatalf("写入 planned intent: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO download_intent_plans (intent_id, site_id, downloader_id, resolver_kind, resolver_version, resource_id)
		VALUES ($1, $2, $3, 'mtorrent', 1, 'res-planned')`, plannedIntentID, oldSiteID, downloaderID); err != nil {
		t.Fatalf("写入 planned plan: %v", err)
	}

	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO download_intents (id, username, candidate_key, torrent_hash, label, state)
		VALUES ($1, 'site-rebuild-owner', 'cand-done', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'lbl-done', 'completed')`, completedIntentID); err != nil {
		t.Fatalf("写入 completed intent: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO download_intent_plans (intent_id, site_id, downloader_id, resolver_kind, resolver_version, resource_id)
		VALUES ($1, $2, $3, 'mtorrent', 1, 'res-done')`, completedIntentID, oldSiteID, downloaderID); err != nil {
		t.Fatalf("写入 completed plan: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO download_intent_success_inputs (
			intent_id, version, legacy, username, manual, background,
			media_source, media_id, title_year, media_type, category,
			vote_average, resource_term, poster_url, backdrop_url, episodes
		) VALUES (
			$1, 1, false, 'site-rebuild-owner', false, false,
			'tmdb', '693134', 'Dune (2024)', 'movie', 'Movie',
			8.5, '2160p', '', '', '[]'::jsonb
		)`, completedIntentID); err != nil {
		t.Fatalf("写入 success input: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO organization_batches (id, intent_id, state, source_root, target_root, plan, completed_at)
		VALUES (
			$1, $2, 'completed', '/downloads', '/media',
			'[{"source":"/downloads/dune.mkv","target":"/media/Dune (2024)/dune.mkv","mode":"copy"}]'::jsonb,
			now()
		)`, batchID, completedIntentID); err != nil {
		t.Fatalf("写入 organization_batches: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO organization_files (batch_id, ordinal, source_path, target_path, mode, state, completed_at)
		VALUES ($1, 0, '/downloads/dune.mkv', '/media/Dune (2024)/dune.mkv', 'copy', 'completed', now())`, batchID); err != nil {
		t.Fatalf("写入 organization_files: %v", err)
	}
	if _, err := store.db.Pool.Exec(ctx, `
		INSERT INTO organization_success_snapshots (
			batch_id, group_key, intent_id, version, legacy, username, need_notify,
			manual, background, media_source, media_id, title_year, media_type, category,
			vote_average, poster_url, backdrop_url, file_facts
		) VALUES (
			$1, 'movie:693134', $2, 1, false, 'site-rebuild-owner', false,
			false, false, 'tmdb', '693134', 'Dune (2024)', 'movie', 'Movie',
			8.5, '', '', '[]'::jsonb
		)`, batchID, completedIntentID); err != nil {
		t.Fatalf("写入 organization_success_snapshots: %v", err)
	}

	// 3. 写入设置、订阅与工作流。
	for k, v := range map[string]string{
		"IndexerSites":       `[1,2,3]`,
		"RssSites":           `[1,2]`,
		"UserSiteAuthParams": `{"site":"hhclub","params":{"HHCLUB_USERNAME":"alice"}}`,
		"UserSiteAuthStatus": `{"authenticated":true}`,
	} {
		if _, err := store.db.Pool.Exec(ctx, `
			INSERT INTO settings (key, value, encrypted) VALUES ($1, $2::jsonb, false)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, k, v); err != nil {
			t.Fatalf("写入 setting %s: %v", k, err)
		}
	}
	var subID int64
	if err := store.db.Pool.QueryRow(ctx, `
		INSERT INTO subscriptions (username, media_type, title, internal_state, v2_state, config)
		VALUES ('site-rebuild-owner', 'movie', 'Dune', 'pending_search', 'R',
		        '{"total_episode":1,"v2":{"sites":[1,2],"filter":"1080p"}}'::jsonb)
		RETURNING id`).Scan(&subID); err != nil {
		t.Fatalf("写入 subscription: %v", err)
	}
	var wfID int64
	if err := store.db.Pool.QueryRow(ctx, `
		INSERT INTO workflow (name, actions)
		VALUES ('SearchWF', '[{"id":"a1","type":"FetchTorrentsAction","data":{"sites":[1,2],"keyword":"Dune"}}]'::jsonb)
		RETURNING id`).Scan(&wfID); err != nil {
		t.Fatalf("写入 workflow: %v", err)
	}

	// 4. 执行迁移 049。
	if err := goose.UpToContext(ctx, migrationDB, "migrations", 49); err != nil {
		t.Fatalf("执行迁移 049 失败: %v", err)
	}

	// 5. 验证旧站点数据全部清空。
	for _, table := range []string{"sites", "site_rss_cursors", "site_rss_items", "site_userdata", "site_statistics"} {
		var count int
		if err := store.db.Pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatalf("查询 %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("迁移后 %s count = %d, want 0", table, count)
		}
	}

	// 6. 验证 sites 新自增 ID 从 10001 开始。
	var nextSiteID int
	if err := store.db.Pool.QueryRow(ctx, `
		INSERT INTO sites (name, domain, url, adapter, enabled, config, secrets)
		VALUES ('CustomSite', 'custom.example', 'https://custom.example', 'nexusphp', true, '{}'::jsonb, '')
		RETURNING id`).Scan(&nextSiteID); err != nil {
		t.Fatalf("插入自定义站点: %v", err)
	}
	if nextSiteID < 10001 {
		t.Fatalf("自定义站点自增 ID = %d, want >= 10001", nextSiteID)
	}

	// 7. 验证下载计划：未拿到种子的标为失败，已完成及整理快照完整保留。
	var plannedState, plannedErr string
	if err := store.db.Pool.QueryRow(ctx, `
		SELECT state, COALESCE(last_error, '') FROM download_intents WHERE id = $1`, plannedIntentID).
		Scan(&plannedState, &plannedErr); err != nil {
		t.Fatalf("查询 planned intent: %v", err)
	}
	if plannedState != "failed" || plannedErr != "站点模块已重建，请重新搜索" {
		t.Fatalf("未拿到种子的计划 = (%q, %q), want (failed, 站点模块已重建，请重新搜索)", plannedState, plannedErr)
	}
	var completedState string
	if err := store.db.Pool.QueryRow(ctx, `
		SELECT state FROM download_intents WHERE id = $1`, completedIntentID).Scan(&completedState); err != nil {
		t.Fatalf("查询 completed intent: %v", err)
	}
	if completedState != "completed" {
		t.Fatalf("已完成下载状态被改动: %q", completedState)
	}
	var snapshotCount int
	if err := store.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM organization_success_snapshots WHERE intent_id = $1`, completedIntentID).Scan(&snapshotCount); err != nil {
		t.Fatalf("查询整理快照: %v", err)
	}
	if snapshotCount != 1 {
		t.Fatalf("整理成功快照被意外删除: count=%d", snapshotCount)
	}
	var batchCount, fileCount int
	if err := store.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM organization_batches WHERE id = $1`, batchID).Scan(&batchCount); err != nil {
		t.Fatalf("查询整理批次: %v", err)
	}
	if err := store.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM organization_files WHERE batch_id = $1`, batchID).Scan(&fileCount); err != nil {
		t.Fatalf("查询整理文件: %v", err)
	}
	if batchCount != 1 || fileCount != 1 {
		t.Fatalf("整理记录被意外删除: batches=%d files=%d", batchCount, fileCount)
	}

	// 8. 验证 settings。
	for _, key := range []string{"IndexerSites", "RssSites"} {
		var raw []byte
		if err := store.db.Pool.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&raw); err != nil {
			t.Fatalf("查询 %s: %v", key, err)
		}
		if string(raw) != "[]" {
			t.Fatalf("%s = %s, want []", key, raw)
		}
	}
	var authParamsCount, authStatusCount int
	_ = store.db.Pool.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key='UserSiteAuthParams'`).Scan(&authParamsCount)
	_ = store.db.Pool.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key='UserSiteAuthStatus'`).Scan(&authStatusCount)
	if authParamsCount != 1 || authStatusCount != 0 {
		t.Fatalf("认证设置 = (params=%d, status=%d), want (1, 0)", authParamsCount, authStatusCount)
	}
	var noticeRaw []byte
	if err := store.db.Pool.QueryRow(ctx, `SELECT value FROM settings WHERE key='SiteRebuildNoticePending'`).Scan(&noticeRaw); err != nil {
		t.Fatalf("缺少系统消息标记: %v", err)
	}
	var notice map[string]any
	if err := json.Unmarshal(noticeRaw, &notice); err != nil || notice["pending"] != true || notice["message"] != "站点已重建，请重新添加站点" {
		t.Fatalf("系统消息标记不符: %s", noticeRaw)
	}

	// 9. 验证订阅保留且 config.v2.sites 清空。
	var subConfigRaw []byte
	if err := store.db.Pool.QueryRow(ctx, `SELECT config FROM subscriptions WHERE id=$1`, subID).Scan(&subConfigRaw); err != nil {
		t.Fatalf("查询订阅: %v", err)
	}
	var subCfg map[string]any
	if err := json.Unmarshal(subConfigRaw, &subCfg); err != nil {
		t.Fatalf("解析订阅 config: %v", err)
	}
	v2Cfg, _ := subCfg["v2"].(map[string]any)
	sitesArr, _ := v2Cfg["sites"].([]any)
	if len(sitesArr) != 0 || v2Cfg["filter"] != "1080p" {
		t.Fatalf("订阅 config.v2 异常: %#v", v2Cfg)
	}

	// 10. 验证工作流保留且 actions[*].data.sites 清空。
	var wfActionsRaw []byte
	if err := store.db.Pool.QueryRow(ctx, `SELECT actions FROM workflow WHERE id=$1`, wfID).Scan(&wfActionsRaw); err != nil {
		t.Fatalf("查询工作流: %v", err)
	}
	var wfActions []map[string]any
	if err := json.Unmarshal(wfActionsRaw, &wfActions); err != nil || len(wfActions) != 1 {
		t.Fatalf("解析工作流 actions: %s (%v)", wfActionsRaw, err)
	}
	dataMap, _ := wfActions[0]["data"].(map[string]any)
	wfSites, _ := dataMap["sites"].([]any)
	if len(wfSites) != 0 || dataMap["keyword"] != "Dune" {
		t.Fatalf("工作流 action.data 异常: %#v", dataMap)
	}
}
