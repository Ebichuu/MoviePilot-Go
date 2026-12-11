package app

import (
	"context"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
)

type embyAuxiliaryAuthClient interface {
	Authenticate(ctx context.Context, username, password string) (string, bool, error)
}

type plexAuxiliaryAuthClient interface {
	Authenticate(ctx context.Context, username, password string) (string, string, bool, error)
}

// AuthenticateAuxiliary 按 V2 模块优先级（Emby -> Jellyfin -> Plex）依次使用已启用的媒体服务器校验账号密码。
func (r *mediaServerRuntime) AuthenticateAuxiliary(ctx context.Context, username, password string) (httpapi.AuxiliaryAuthResult, bool) {
	if r == nil || ctx == nil {
		return httpapi.AuxiliaryAuthResult{}, false
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return httpapi.AuxiliaryAuthResult{}, false
	}

	entries := r.entriesSnapshot("")
	// 与 V2 模块优先级保持一致：Emby(1) -> Jellyfin(2) -> Plex(3)，同类型按配置顺序遍历。
	orderedTypes := []struct {
		serverType string
		channel    string
	}{
		{serverType: "emby", channel: "Emby"},
		{serverType: "jellyfin", channel: "Jellyfin"},
		{serverType: "plex", channel: "Plex"},
	}

	for _, group := range orderedTypes {
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return httpapi.AuxiliaryAuthResult{}, false
			}
			if entry == nil || entry.client == nil || !strings.EqualFold(strings.TrimSpace(entry.setting.Type), group.serverType) {
				continue
			}
			switch group.serverType {
			case "emby", "jellyfin":
				authClient, ok := entry.client.(embyAuxiliaryAuthClient)
				if !ok {
					continue
				}
				token, matched, err := authClient.Authenticate(ctx, username, password)
				if err != nil {
					if r.logger != nil {
						r.logger.Warn("媒体服务器辅助认证请求失败",
							"server", entry.setting.Name, "type", entry.setting.Type, "error", err)
					}
					continue
				}
				if matched && strings.TrimSpace(token) != "" {
					return httpapi.AuxiliaryAuthResult{
						Username: username,
						Channel:  group.channel,
						Service:  entry.setting.Name,
						Token:    token,
					}, true
				}
			case "plex":
				authClient, ok := entry.client.(plexAuxiliaryAuthClient)
				if !ok {
					continue
				}
				token, resolvedUsername, matched, err := authClient.Authenticate(ctx, username, password)
				if err != nil {
					if r.logger != nil {
						r.logger.Warn("Plex 辅助认证请求失败",
							"server", entry.setting.Name, "error", err)
					}
					continue
				}
				if matched && strings.TrimSpace(token) != "" {
					if strings.TrimSpace(resolvedUsername) == "" {
						resolvedUsername = username
					}
					return httpapi.AuxiliaryAuthResult{
						Username: strings.TrimSpace(resolvedUsername),
						Channel:  group.channel,
						Service:  entry.setting.Name,
						Token:    token,
					}, true
				}
			}
		}
	}
	return httpapi.AuxiliaryAuthResult{}, false
}

var _ httpapi.AuxiliaryAuthenticator = (*mediaServerRuntime)(nil)
