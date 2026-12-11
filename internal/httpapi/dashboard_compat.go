package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
)

// 本文件补齐官方前端会直接调用的入口。这些入口在 Go 侧还没有接入真实数据，但按计划的
// V2 兼容原则必须返回 V2 的空状态/零值，而不是 404：一旦落到 404，整页或整块卡片会报错，
// 用户看到的是「功能坏了」而不是「还没有数据」。真实数据由后续切片替换这里的实现。

// publicSystemConfigKeys 复刻 V2 `_PUBLIC_SYSTEM_CONFIG_KEYS`
// （app/api/endpoints/system.py）：普通用户可读取的非敏感系统配置。
var publicSystemConfigKeys = map[string]struct{}{
	"Directories":                 {},
	"Storages":                    {},
	"IndexerSites":                {},
	"EpisodeFormatRuleTable":      {},
	"DefaultMovieSubscribeConfig": {},
	"DefaultTvSubscribeConfig":    {},
	"FollowSubscribers":           {},
}

// dashboardScheduleView 对应 V2 `schemas.ScheduleInfo` 的完整响应字段。
type dashboardScheduleView struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	NameI18N         *string           `json:"name_i18n"`
	Provider         string            `json:"provider"`
	ProviderI18N     *string           `json:"provider_i18n"`
	Status           string            `json:"status"`
	StatusI18N       *string           `json:"status_i18n"`
	NextRun          *string           `json:"next_run"`
	NextRunI18N      *string           `json:"next_run_i18n"`
	Progress         float64           `json:"progress"`
	ProgressText     *string           `json:"progress_text"`
	ProgressTextI18N *string           `json:"progress_text_i18n"`
	ProgressEnable   bool              `json:"progress_enable"`
	ProgressDetail   *ScheduleProgress `json:"progress_detail"`
}

func optionalScheduleString(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

// dashboardSchedule 对应 V2 `GET /dashboard/schedule`（List[ScheduleInfo]）。
func dashboardSchedule(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).dashboardSchedule(w, r)
}

func (d Dependencies) dashboardSchedule(w http.ResponseWriter, r *http.Request) {
	if lister, ok := d.Scheduler.(ScheduleLister); ok && lister != nil {
		items := lister.ListSchedules(r.Context())
		progressReader, hasProgress := d.Scheduler.(ScheduleProgressReader)
		views := make([]dashboardScheduleView, 0, len(items))
		for _, item := range items {
			view := dashboardScheduleView{
				ID:           item.ID,
				Name:         item.Name,
				NameI18N:     optionalScheduleString(item.Name),
				Provider:     item.Provider,
				ProviderI18N: optionalScheduleString(item.Provider),
				Status:       item.Status,
				StatusI18N:   optionalScheduleString(item.Status),
				NextRun:      optionalScheduleString(item.NextRun),
				NextRunI18N:  optionalScheduleString(item.NextRun),
			}
			if hasProgress && progressReader != nil {
				if progress, found := progressReader.ScheduleProgress(r.Context(), item.ID); found {
					normalized := normalizeScheduleProgress(item.ID, progress, item.Name, item.Provider)
					view.Progress = normalized.Value
					view.ProgressEnable = normalized.Enable
					view.ProgressText = optionalScheduleString(normalized.Text)
					view.ProgressTextI18N = normalized.TextI18N
					view.ProgressDetail = &normalized
				}
			}
			views = append(views, view)
		}
		writeJSON(w, http.StatusOK, views)
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

// transferQueue 对应 V2 `GET /transfer/queue`（List[TransferJob]）。
func transferQueue(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []any{})
}

// pluginSidebarNav 对应 V2 `GET /plugin/sidebar_nav`（List[PluginSidebarNavItem]）。
// 首版不装载 Python 插件，因此没有侧栏入口。
func pluginSidebarNav(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []any{})
}

// agentMCPServers 对应 V2 `GET /message/agent/mcp/servers`（Response）。
func agentMCPServers(w http.ResponseWriter, _ *http.Request) {
	writeSuccess(w, map[string]any{
		"servers": []any{}, "enabled_count": 0, "total_count": 0,
	})
}

// isRequestSuperuser 判断当前请求是否由超级管理员发起；
// 兼容无上下文鉴权声明的直接单测调用（仅在存在非超管认证上下文时返回 false）。
func (d Dependencies) isRequestSuperuser(r *http.Request) bool {
	if r == nil {
		return true
	}
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		return true
	}
	if user, found := d.authorizedUser(r); found {
		return user.SuperUser
	}
	return claims.SuperUser
}

// projectPublicStorages 对齐 V3 75d8b2e44：非超级管理员读取公开 Storages 配置时
// 只返回 name（缺省取 type）和 type，剔除 config 中的 SMB/Alist/115 等连接凭据。
func projectPublicStorages(value any) []map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return []map[string]any{}
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return []map[string]any{}
	}
	projected := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		typ := strings.TrimSpace(anyToStringValue(item["type"]))
		if typ == "" {
			continue
		}
		name := strings.TrimSpace(anyToStringValue(item["name"]))
		if name == "" {
			name = typ
		}
		projected = append(projected, map[string]any{
			"name": name,
			"type": typ,
		})
	}
	return projected
}

func anyToStringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// publicSetting 对应 V2 `GET /system/setting/public/{key}`：普通用户可读取白名单内的
// 非敏感配置；白名单外的键按 V2 返回 404。非超级管理员读取 Storages 时剔除连接凭据。
func (d Dependencies) publicSetting(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if _, ok := publicSystemConfigKeys[key]; !ok {
		writeError(w, http.StatusNotFound, "配置项不存在")
		return
	}
	var value any
	if store := d.userConfigStore(); store != nil {
		found, err := store.GetSetting(r.Context(), key, &value)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "读取配置失败")
			return
		}
		if !found {
			value = nil
		}
	}
	if key == "Storages" && value == nil && d.Storage != nil {
		value = defaultStoragesSettingValue()
	}
	if key == "Storages" && !d.isRequestSuperuser(r) {
		value = projectPublicStorages(value)
	}
	if key == "IndexerSites" && value == nil {
		if ids := d.defaultIndexerSiteIDs(r.Context()); len(ids) > 0 {
			value = ids
		}
	}
	writeSuccess(w, map[string]any{"value": value})
}

func (d Dependencies) defaultIndexerSiteIDs(ctx context.Context) []int {
	var siteRepo SiteStore
	if d.Sites != nil {
		siteRepo = d.Sites
	} else if d.Store != nil {
		siteRepo = d.Store
	}
	if siteRepo == nil {
		return nil
	}
	sites, err := siteRepo.ListSites(ctx)
	if err != nil || len(sites) == 0 {
		return nil
	}
	ids := make([]int, 0, len(sites))
	for _, s := range sites {
		if s.Enabled && s.ID > 0 {
			ids = append(ids, s.ID)
		}
	}
	sort.Ints(ids)
	return ids
}

func defaultStoragesSettingValue() []map[string]any {
	return []map[string]any{
		{"type": "local", "name": "本地", "config": map[string]any{}},
	}
}
