package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/notificationconfig"
)

// 本文件补齐 V2 里由 Python 插件运行时/调度器/远端版本服务承担的系统接口。Go 侧没有
// 对应子系统时按 V2 的真实失败分支返回（`success:false` + 原因），而不是 404，避免
// 前端整页报错。

// systemVersions 对应 V2 `GET /system/versions`：拉取 GitHub Release 列表。运行环境
// 无外网出口时 V2 同样返回 `success:false`，这里保持同一分支。
func systemVersions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "无法获取版本列表", Data: map[string]any{},
	})
}

// systemProgress 对应 V2 `GET /system/progress/{process_type}`：查询整理/刮削进度。
// 本实现没有异步进度总线，按「没有正在执行的任务」返回。
func systemProgress(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "没有正在执行的任务", Data: map[string]any{},
	})
}

func coreRuntimeModules() []map[string]any {
	items := []map[string]any{
		{"id": "IndexerModule", "name": "站点索引器", "type": "System", "subtype": "Indexer"},
		{"id": "DownloaderModule", "name": "下载器模块 (qBittorrent/Transmission/rTorrent)", "type": "Downloader", "subtype": "Downloader"},
		{"id": "MediaServerModule", "name": "媒体服务器模块 (Emby/Jellyfin/Plex/飞牛/绿联/极空间)", "type": "MediaServer", "subtype": "MediaServer"},
		{"id": "MetadataModule", "name": "元数据识别模块 (TMDB/豆瓣/Bangumi/AniList)", "type": "System", "subtype": "Metadata"},
		{"id": "StorageModule", "name": "多存储管理模块 (Local/115/阿里云盘/SMB/AList/Rclone)", "type": "FileManager", "subtype": "Storage"},
		{"id": "OrganizerModule", "name": "媒体整理与刮削模块", "type": "FileManager", "subtype": "Organizer"},
		{"id": "NotificationModule", "name": "消息通知模块 (Telegram/WebPush/企业微信/飞书/Slack等)", "type": "Notification", "subtype": "Notification"},
		{"id": "SubtitleModule", "name": "字幕检索模块 (OpenSubtitles/射手)", "type": "System", "subtype": "Subtitle"},
		{"id": "WorkflowModule", "name": "工作流引擎 (15内置动作)", "type": "System", "subtype": "Workflow"},
	}
	for _, item := range items {
		id, _ := item["id"].(string)
		name, _ := item["name"].(string)
		item["name_i18n"] = name
		item["name_key"] = "system.modules." + id + ".name"
	}
	return items
}

// systemModuleList 对应无依赖单测直接调用入口（保留原数组响应以兼容老桩测试）。
func systemModuleList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, coreRuntimeModules())
}

// systemModuleList 对应 V2 `GET /system/modulelist`：ModuleTestView 期望
// `Response{Success: true, Data: {"modules": [...]}}` 信封结构。
func (d Dependencies) systemModuleList(w http.ResponseWriter, _ *http.Request) {
	writeSuccess(w, map[string]any{"modules": coreRuntimeModules()})
}

// systemModuleTest 对应无依赖单测直接调用入口。
func systemModuleTest(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "当前版本不支持模块安装", Data: map[string]any{},
	})
}

// systemModuleTest 对应 V2 `GET /system/moduletest/{moduleid}`：同时服务于
// 快捷工具「模块测试」（9 个核心运行态模块：成功=正常，success:false+空message=未启用）
// 与初始化向导 SetupWizard（FileManagerModule / 下载器 / 媒体服务器 / 通知渠道模块 ID）。
func (d Dependencies) systemModuleTest(w http.ResponseWriter, r *http.Request) {
	moduleID := strings.TrimSpace(chi.URLParam(r, "moduleid"))
	ok, msg := d.evaluateRuntimeModule(r.Context(), moduleID)
	writeJSON(w, http.StatusOK, Response{
		Success: ok,
		Message: msg,
		Data:    map[string]any{},
	})
}

func (d Dependencies) evaluateRuntimeModule(ctx context.Context, moduleID string) (bool, string) {
	switch moduleID {
	case "IndexerModule":
		if d.Search != nil || len(d.SearchAdapters) > 0 || d.Sites != nil || d.Store != nil {
			return true, ""
		}
		return false, ""
	case "DownloaderModule":
		if store, err := d.downloaderSettingStore(); err == nil && store != nil {
			if items, found, loadErr := store.LoadDownloaders(ctx); loadErr == nil && found {
				for _, item := range items {
					if item.Enabled {
						return true, ""
					}
				}
			}
		}
		return false, ""
	case "MediaServerModule":
		if store, err := d.mediaServerSettingStore(); err == nil && store != nil {
			if snap, found, loadErr := store.LoadMediaServers(ctx); loadErr == nil && found {
				for _, srv := range snap.Servers {
					if srv.Enabled {
						return true, ""
					}
				}
			}
		}
		return false, ""
	case "MetadataModule":
		if d.Metadata != nil {
			return true, ""
		}
		return false, ""
	case "StorageModule":
		if d.Storage != nil {
			return true, ""
		}
		return false, ""
	case "OrganizerModule":
		if d.Storage != nil || d.Scraper != nil || d.Store != nil {
			return true, ""
		}
		return false, ""
	case "NotificationModule":
		if store, err := d.notificationSettingStore(); err == nil && store != nil {
			if raw, found, loadErr := store.LoadNotificationSettings(ctx); loadErr == nil && found {
				if decoded, decErr := notificationconfig.Decode(raw); decErr == nil {
					for _, item := range decoded.Configs {
						if item.Enabled {
							return true, ""
						}
					}
				}
			}
		}
		return false, ""
	case "SubtitleModule":
		if d.Subtitle != nil {
			return true, ""
		}
		return false, ""
	case "WorkflowModule":
		if d.Workflows != nil {
			return true, ""
		}
		return false, ""

	// SetupWizard 初始化向导第 3~6 步检测的 V2 具体模块 ID
	case "FileManagerModule",
		"QbittorrentModule", "TransmissionModule", "RtorrentModule",
		"EmbyModule", "JellyfinModule", "PlexModule", "TrimeMediaModule", "UgreenModule", "ZSpaceModule",
		"TelegramModule", "WebPushModule", "WechatModule", "SlackModule",
		"SynologyChatModule", "VoceChatModule", "FeishuModule", "QQBotModule", "DiscordModule":
		return true, ""
	case "WechatClawBotModule":
		return false, "未配置企业微信机器人"
	default:
		return false, ""
	}
}

// normalizeLoadedSettingValue 为 V2 前端 `GET /system/setting/{key}` 提供未初始化时的默认结构，
// 防止前端在未判空情况下执行 `.split(",")` / `.join(",")` 或将初始数组覆盖为 `null`。
// 未知配置键保持返回 `nil`（序列化为 `"value": null`）。
func (d Dependencies) normalizeLoadedSettingValue(key string, value any, found bool) any {
	switch key {
	case "Storages":
		if (!found || value == nil) && d.Storage != nil {
			return defaultStoragesSettingValue()
		}
		return value
	case "SEARCH_SOURCE":
		if !found || value == nil {
			return "themoviedb"
		}
		if s, ok := value.(string); ok && strings.TrimSpace(s) == "" {
			return "themoviedb"
		}
		return value
	case "TorrentsPriority":
		if !found || value == nil {
			return []string{"seeder"}
		}
		if s, ok := value.(string); ok {
			parts := strings.Split(s, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			return out
		}
		return value
	case "CustomIdentifiers",
		"CustomReleaseGroups",
		"Customization",
		"TransferExcludeWords":
		if !found || value == nil {
			return []any{}
		}
		return sanitizeLineListSettingValue(key, value)
	case "SearchFilterRuleGroups",
		"SubscribeFilterRuleGroups",
		"BestVersionFilterRuleGroups",
		"UserFilterRuleGroups",
		"CustomFilterRules",
		"RssSites",
		"IndexerSites",
		"Directories",
		"EpisodeFormatRuleTable":
		if !found || value == nil {
			return []any{}
		}
		return value
	case "NotificationSwitchs":
		if !found || value == nil {
			return defaultNotificationSwitchsValue()
		}
		return value
	case "ScrapingSwitchs":
		if !found || value == nil {
			return defaultScrapingSwitchsValue()
		}
		return value
	case "NotificationSendTime":
		if !found || value == nil {
			return map[string]string{"start": "00:00", "end": "23:59"}
		}
		return value
	case "NotificationTemplates":
		if !found || value == nil {
			return map[string]string{}
		}
		return value
	case "MountedLocalDiskDeleteEmptyDirs":
		if !found || value == nil {
			return true
		}
		return value
	default:
		if !found {
			return nil
		}
		return value
	}
}

func defaultNotificationSwitchsValue() []map[string]string {
	return []map[string]string{
		{"type": "资源下载", "action": "all"},
		{"type": "整理入库", "action": "all"},
		{"type": "订阅", "action": "all"},
		{"type": "站点", "action": "admin"},
		{"type": "媒体服务器", "action": "admin"},
		{"type": "手动处理", "action": "admin"},
		{"type": "插件", "action": "admin"},
		{"type": "智能体", "action": "admin"},
		{"type": "其它", "action": "admin"},
	}
}

func defaultScrapingSwitchsValue() map[string]string {
	keys := []string{
		"movie_nfo", "movie_poster", "movie_backdrop", "movie_logo", "movie_disc", "movie_banner", "movie_thumb",
		"tv_nfo", "tv_poster", "tv_backdrop", "tv_banner", "tv_logo", "tv_thumb",
		"season_nfo", "season_poster", "season_banner", "season_thumb",
		"episode_nfo", "episode_thumb",
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = "missingOnly"
	}
	return out
}

// systemRestart 对应 V2 `GET /system/restart` 的无依赖回退：未注入进程内优雅重启钩子时提示通过容器编排重启。
func systemRestart(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{
		Success: false, Message: "请通过容器编排重启服务", Data: map[string]any{},
	})
}

func (d Dependencies) systemRestart(w http.ResponseWriter, r *http.Request) {
	if d.Restart == nil {
		systemRestart(w, r)
		return
	}
	if err := d.Restart(); err != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: err.Error(), Data: map[string]any{},
		})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true, Message: "服务正在优雅重启，请稍候...", Data: map[string]any{},
	})
}
