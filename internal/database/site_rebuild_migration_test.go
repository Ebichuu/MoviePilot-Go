package database

import (
	"strings"
	"testing"
)

func TestSiteRebuildMigrationOrdersFKDropBeforeSitePurge(t *testing.T) {
	t.Parallel()

	up, down := organizationSuccessMigrationSections(t, "migrations/049_site_rebuild.sql")

	dropFK := strings.Index(up, "ALTER TABLE download_intent_plans DROP CONSTRAINT IF EXISTS download_intent_plans_site_id_fkey")
	deleteSites := strings.Index(up, "DELETE FROM sites")
	if dropFK < 0 {
		t.Fatal("049 Up 缺少解除 download_intent_plans_site_id_fkey 的语句")
	}
	if deleteSites < 0 {
		t.Fatal("049 Up 缺少清空 sites 的语句")
	}
	if dropFK > deleteSites {
		t.Fatalf("049 Up 必须先解除 download_intent_plans 外键（%d），再清空 sites（%d）", dropFK, deleteSites)
	}

	required := []string{
		"UPDATE download_intents SET state = 'failed', last_error = '站点模块已重建，请重新搜索'",
		"DELETE FROM site_rss_items",
		"DELETE FROM site_rss_cursors",
		"DELETE FROM site_userdata",
		"DELETE FROM site_statistics",
		"setval(pg_get_serial_sequence('sites', 'id'), 10001, false)",
		"WHERE key IN ('IndexerSites', 'RssSites')",
		"WHERE key = 'UserSiteAuthStatus'",
		"jsonb_set(config, '{v2,sites}', '[]'::jsonb, false)",
		"UPDATE workflow SET actions =",
		"SiteRebuildNoticePending",
		"站点已重建，请重新添加站点",
	}
	for _, fragment := range required {
		if !strings.Contains(up, fragment) {
			t.Fatalf("049 Up 缺少必需片段: %q", fragment)
		}
	}
	var upExecutableLines []string
	for _, line := range strings.Split(up, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		upExecutableLines = append(upExecutableLines, trimmed)
	}
	upSQL := strings.Join(upExecutableLines, "\n")
	if strings.Contains(upSQL, "DELETE FROM download_intent_plans") ||
		strings.Contains(upSQL, "DELETE FROM organization_success_snapshots") ||
		strings.Contains(upSQL, "DELETE FROM subscriptions") ||
		strings.Contains(upSQL, "DELETE FROM workflow") ||
		strings.Contains(upSQL, "UserSiteAuthParams") {
		t.Fatal("049 Up 不得删除历史下载/整理快照、订阅、工作流或 UserSiteAuthParams")
	}
	if !strings.Contains(down, "SiteRebuildNoticePending") {
		t.Fatalf("049 Down 应清理通知标记: %q", down)
	}
}
