package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
)

// pluginFoldersSettingKey 复刻 V2 `SystemConfigKey.PluginFolders`，形状是
// `{文件夹名: [插件ID]}`。Go 侧没有 Python 插件运行时，但文件夹分组本身是普通配置，
// 可以真实读写，避免插件页每次刷新都 404。
const pluginFoldersSettingKey = "PluginFolders"

// pluginStatistic 对应 V2 `GET /plugin/statistic`：插件安装统计。V2 在未开启统计
// 分享或中心端不可用时返回 `{}`，这里保持同一分支。
func pluginStatistic(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (d Dependencies) pluginFolders(w http.ResponseWriter, r *http.Request) {
	folders, err := d.loadPluginFolderConfigs(r)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, folders)
}

func (d Dependencies) savePluginFolders(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodePluginFoldersBody(r, &raw); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
		return
	}
	normalized := make(map[string]any, len(raw))
	for name, entryRaw := range raw {
		folderVal, err := normalizePluginFolderEntry(entryRaw)
		if err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
			return
		}
		normalized[name] = folderVal
	}
	if err := d.storePluginFolderConfigs(r, normalized); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存插件文件夹失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) createPluginFolder(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "folder_name"))
	if name == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "文件夹名称不能为空"})
		return
	}
	folders, err := d.loadPluginFolderConfigs(r)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取插件文件夹失败"})
		return
	}
	if _, exists := folders[name]; exists {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "文件夹 '" + name + "' 已存在"})
		return
	}
	folders[name] = map[string]any{
		"plugins": []string{},
		"order":   len(folders),
	}
	if err := d.storePluginFolderConfigs(r, folders); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存插件文件夹失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "文件夹 '" + name + "' 创建成功"})
}

func (d Dependencies) deletePluginFolder(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "folder_name"))
	folders, err := d.loadPluginFolderConfigs(r)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取插件文件夹失败"})
		return
	}
	if _, exists := folders[name]; !exists {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "文件夹 '" + name + "' 不存在"})
		return
	}
	delete(folders, name)
	if err := d.storePluginFolderConfigs(r, folders); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存插件文件夹失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "文件夹 '" + name + "' 删除成功"})
}

func (d Dependencies) updateFolderPlugins(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "folder_name"))
	var raw json.RawMessage
	if err := decodePluginFoldersBody(r, &raw); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
		return
	}
	pluginIDs, folderObj, err := parseFolderUpdatePayload(raw)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
		return
	}
	folders, err := d.loadPluginFolderConfigs(r)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "读取插件文件夹失败"})
		return
	}
	if folderObj != nil {
		folders[name] = folderObj
	} else if existingMap, ok := folders[name].(map[string]any); ok {
		cp := make(map[string]any, len(existingMap)+1)
		for k, v := range existingMap {
			cp[k] = v
		}
		cp["plugins"] = pluginIDs
		folders[name] = cp
	} else {
		folders[name] = pluginIDs
	}
	if err := d.storePluginFolderConfigs(r, folders); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存插件文件夹失败"})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "文件夹 '" + name + "' 中的插件已更新"})
}

func decodePluginFoldersBody(r *http.Request, target any) error {
	if r == nil || r.Body == nil {
		return errors.New("缺少请求体")
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	return nil
}

func normalizePluginFolderEntry(raw json.RawMessage) (any, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return []string{}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		if list == nil {
			list = []string{}
		}
		return list, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
		plugins := extractStringSliceFromAny(obj["plugins"])
		obj["plugins"] = plugins
		return obj, nil
	}
	return nil, errors.New("invalid plugin folder config")
}

func parseFolderUpdatePayload(raw json.RawMessage) ([]string, map[string]any, error) {
	var pluginIDs []string
	if err := json.Unmarshal(raw, &pluginIDs); err == nil {
		if pluginIDs == nil {
			pluginIDs = []string{}
		}
		return pluginIDs, nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
		plugins := extractStringSliceFromAny(obj["plugins"])
		obj["plugins"] = plugins
		return plugins, obj, nil
	}
	return nil, nil, errors.New("invalid folder plugins payload")
}

func extractStringSliceFromAny(v any) []string {
	switch typed := v.(type) {
	case []string:
		if typed == nil {
			return []string{}
		}
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return []string{}
	}
}

func (d Dependencies) loadPluginFolderConfigs(r *http.Request) (map[string]any, error) {
	folders := map[string]any{}
	settingStore := d.userConfigStore()
	if settingStore == nil {
		return folders, nil
	}
	var raw map[string]json.RawMessage
	found, err := settingStore.GetSetting(r.Context(), pluginFoldersSettingKey, &raw)
	if err != nil {
		return nil, err
	}
	if !found || len(raw) == 0 {
		return map[string]any{}, nil
	}
	for name, entryRaw := range raw {
		if val, normErr := normalizePluginFolderEntry(entryRaw); normErr == nil {
			folders[name] = val
		}
	}
	return folders, nil
}

func (d Dependencies) storePluginFolderConfigs(r *http.Request, folders map[string]any) error {
	settingStore := d.userConfigStore()
	if settingStore == nil {
		return errors.New("设置存储不可用")
	}
	if folders == nil {
		folders = map[string]any{}
	}
	return settingStore.SetSetting(r.Context(), pluginFoldersSettingKey, folders, false)
}

func (d Dependencies) loadPluginFolders(r *http.Request) (map[string][]string, error) {
	configs, err := d.loadPluginFolderConfigs(r)
	if err != nil {
		return nil, err
	}
	folders := make(map[string][]string, len(configs))
	for name, val := range configs {
		switch typed := val.(type) {
		case []string:
			folders[name] = typed
		case map[string]any:
			folders[name] = extractStringSliceFromAny(typed["plugins"])
		default:
			folders[name] = extractStringSliceFromAny(val)
		}
	}
	return folders, nil
}

func (d Dependencies) storePluginFolders(r *http.Request, folders map[string][]string) error {
	settingStore := d.userConfigStore()
	if settingStore == nil {
		return errors.New("设置存储不可用")
	}
	if folders == nil {
		folders = map[string][]string{}
	}
	for name, plugins := range folders {
		if plugins == nil {
			folders[name] = []string{}
		}
	}
	return settingStore.SetSetting(r.Context(), pluginFoldersSettingKey, folders, false)
}

// sortedPluginFolderNames 只用于稳定输出，便于测试与日志阅读。
func sortedPluginFolderNames(folders map[string][]string) []string {
	names := make([]string, 0, len(folders))
	for name := range folders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
