package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/notificationconfig"
)

const (
	notificationSettingsKey = "Notifications"
	notificationReloadLimit = 5 * time.Second
)

// NotificationSettingStore is the smallest persistence contract for V2's
// Notifications setting. The raw JSON is kept so unknown V2 fields round-trip.
type NotificationSettingStore interface {
	LoadNotificationSettings(context.Context) (json.RawMessage, bool, error)
	SaveNotificationSettings(context.Context, json.RawMessage) error
}

func (d Dependencies) notificationSettingStore() (NotificationSettingStore, error) {
	if d.NotificationSettings != nil {
		return d.NotificationSettings, nil
	}
	if d.Store != nil {
		return d.Store, nil
	}
	return nil, errors.New("通知设置存储不可用")
}

func (d Dependencies) getNotificationSettings(w http.ResponseWriter, r *http.Request) {
	store, err := d.notificationSettingStore()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取消息通知设置失败")
		return
	}
	raw, found, err := store.LoadNotificationSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取消息通知设置失败")
		return
	}
	if !found {
		writeSuccess(w, map[string]any{"value": nil})
		return
	}
	value, err := decodeSettingValue(raw)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取消息通知设置失败")
		return
	}
	writeSuccess(w, map[string]any{"value": normalizeNotificationSettingsForV2UI(value)})
}

var legacySwitchToV2Label = map[string]string{
	"download":    "资源下载",
	"organize":    "整理入库",
	"subscribe":   "订阅",
	"site":        "站点",
	"mediaserver": "媒体服务器",
	"manual":      "手动处理",
	"plugin":      "插件",
	"agent":       "智能体",
	"智能助手":        "智能体",
	"other":       "其它",
	"system":      "其它",
	"search":      "其它",
	"其他":          "其它",
}

func normalizeNotificationSettingsForV2UI(value any) any {
	items, ok := value.([]any)
	if !ok {
		return value
	}
	for _, entry := range items {
		channel, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		rawSwitches, ok := channel["switchs"].([]any)
		if !ok || len(rawSwitches) == 0 {
			continue
		}
		normalized := make([]any, 0, len(rawSwitches))
		seen := make(map[string]struct{}, len(rawSwitches))
		for _, rawItem := range rawSwitches {
			str, ok := rawItem.(string)
			if !ok {
				normalized = append(normalized, rawItem)
				continue
			}
			trimmed := strings.TrimSpace(str)
			if trimmed == "" {
				continue
			}
			if mapped, exists := legacySwitchToV2Label[strings.ToLower(trimmed)]; exists {
				trimmed = mapped
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			normalized = append(normalized, trimmed)
		}
		channel["switchs"] = normalized
	}
	return items
}

func (d Dependencies) setNotificationSettings(w http.ResponseWriter, r *http.Request) {
	raw, err := readNotificationSettingValue(r, d.Config.MaxRequestBody)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "消息通知设置必须是有效 JSON")
		return
	}
	store, err := d.notificationSettingStore()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存消息通知设置失败")
		return
	}
	if err := store.SaveNotificationSettings(r.Context(), raw); err != nil {
		writeError(w, http.StatusInternalServerError, "保存消息通知设置失败")
		return
	}
	if d.ReloadNotifications != nil {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notificationReloadLimit)
		reloadErr := d.ReloadNotifications(reloadCtx)
		cancel()
		if reloadErr != nil {
			logger := d.Logger
			if logger == nil {
				logger = slog.Default()
			}
			// V2 returns success after persistence. Keep the old runtime snapshot
			// on reload failure and never log the underlying error or its secrets.
			logger.Warn("消息通知运行态重载失败，继续使用旧快照")
		}
	}
	writeSuccess(w, nil)
}

func readNotificationSettingValue(r *http.Request, maxBytes int64) (json.RawMessage, error) {
	if r == nil || r.Body == nil {
		return json.RawMessage("null"), nil
	}
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取设置: %w", err)
	}
	if int64(len(body)) > maxBytes {
		return nil, errors.New("设置请求体过大")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}
	snapshot, err := notificationconfig.Decode(body)
	if err != nil {
		return nil, errors.New("设置值不是有效 JSON")
	}
	return snapshot.Raw, nil
}

func decodeSettingValue(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || !json.Valid(raw) {
		return nil, errors.New("设置值不是有效 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New("解析设置值失败")
	}
	return value, nil
}
