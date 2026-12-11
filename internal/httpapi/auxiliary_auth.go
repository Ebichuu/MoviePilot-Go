package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

// AuxiliaryAuthResult 表示通过媒体服务器（Emby / Jellyfin / Plex）辅助认证成功后的身份信息。
type AuxiliaryAuthResult struct {
	Username string
	Channel  string // "Emby" | "Jellyfin" | "Plex"
	Service  string // 媒体服务器实例名称
	Token    string
}

// AuxiliaryAuthenticator 抽象外部媒体服务器辅助认证能力（对齐 V2 `UserChain.auxiliary_authenticate`）。
type AuxiliaryAuthenticator interface {
	AuthenticateAuxiliary(ctx context.Context, username, password string) (AuxiliaryAuthResult, bool)
}

type auxiliaryUserStore interface {
	UserByName(ctx context.Context, username string) (auth.User, error)
	CreateUser(ctx context.Context, username, passwordHash string, superUser bool, permissions map[string]any) (auth.User, error)
}

func (d Dependencies) auxiliaryUserStore() auxiliaryUserStore {
	if d.Store != nil {
		return d.Store
	}
	if store, ok := d.Users.(auxiliaryUserStore); ok {
		return store
	}
	return nil
}

func (d Dependencies) isAuxiliaryAuthEnabled() bool {
	auxEnabled := d.Config.AuxiliaryAuthEnable
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["AUXILIARY_AUTH_ENABLE"]; ok {
			switch v := raw.(type) {
			case bool:
				auxEnabled = v
			case string:
				trimmed := strings.TrimSpace(v)
				auxEnabled = strings.EqualFold(trimmed, "true") || trimmed == "1"
			}
		}
	}
	return auxEnabled
}

// authenticateAuxiliary 对齐 V2 `UserChain.auxiliary_authenticate` 与 `_process_auth_success`：
//  1. 若输入用户名对应的本地账号存在且已禁用，直接拒绝，不请求外部媒体服务器；
//  2. 调用已启用的 Emby / Jellyfin / Plex 媒体服务器校验账号密码；
//  3. 认证通过后使用媒体服务器返回的规范用户名（如 Plex 邮箱登录会解析为 Plex 用户名）：
//     - 若本地已存在该账号且仍启用，直接登录；若已禁用则拒绝；
//     - 若本地不存在该账号，自动创建普通激活用户（随机强密码、非超管、is_active=true）。
func (d Dependencies) authenticateAuxiliary(ctx context.Context, username, password string) (auth.User, bool) {
	if !d.isAuxiliaryAuthEnabled() || d.AuxiliaryAuthenticator == nil {
		return auth.User{}, false
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return auth.User{}, false
	}
	userStore := d.auxiliaryUserStore()
	if userStore == nil {
		return auth.User{}, false
	}

	// 与 V2 `app/chain/user.py:148-152` 一致：本地已禁用的账号不走辅助认证。
	if existing, err := userStore.UserByName(ctx, username); err == nil {
		if meta := d.loadUserProfileMeta(ctx, existing.ID); meta.IsActive != nil && !*meta.IsActive {
			if d.Logger != nil {
				d.Logger.Info("用户已被禁用，跳过辅助认证", "username", existing.Username)
			}
			return auth.User{}, false
		}
	}

	auxRes, ok := d.AuxiliaryAuthenticator.AuthenticateAuxiliary(ctx, username, password)
	if !ok {
		return auth.User{}, false
	}
	resolvedUsername := strings.TrimSpace(auxRes.Username)
	if resolvedUsername == "" || strings.TrimSpace(auxRes.Token) == "" {
		return auth.User{}, false
	}

	if existing, err := userStore.UserByName(ctx, resolvedUsername); err == nil {
		if meta := d.loadUserProfileMeta(ctx, existing.ID); meta.IsActive != nil && !*meta.IsActive {
			if d.Logger != nil {
				d.Logger.Info("辅助认证失败：本地用户已被禁用", "username", existing.Username, "channel", auxRes.Channel, "service", auxRes.Service)
			}
			return auth.User{}, false
		}
		if d.Logger != nil {
			d.Logger.Info("用户通过媒体服务器辅助认证成功", "username", existing.Username, "channel", auxRes.Channel, "service", auxRes.Service)
		}
		return existing, true
	}

	// 自动创建本地普通用户（对齐 V2 `useroper.add(name=username, is_active=True, is_superuser=False, hashed_password=...)`）。
	randomSecret, err := generateAuxiliaryUserPassword()
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("辅助认证生成随机密码失败", "username", resolvedUsername, "error", err)
		}
		return auth.User{}, false
	}
	hash, err := auth.HashPassword(randomSecret)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("辅助认证哈希随机密码失败", "username", resolvedUsername, "error", err)
		}
		return auth.User{}, false
	}
	created, err := userStore.CreateUser(ctx, resolvedUsername, hash, false, map[string]any{})
	if err != nil {
		// 并发登录首次创建时可能撞唯一索引，回查一次已创建用户。
		if existing, lookupErr := userStore.UserByName(ctx, resolvedUsername); lookupErr == nil {
			if meta := d.loadUserProfileMeta(ctx, existing.ID); meta.IsActive != nil && !*meta.IsActive {
				return auth.User{}, false
			}
			return existing, true
		}
		if d.Logger != nil {
			d.Logger.Error("辅助认证自动创建本地用户失败", "username", resolvedUsername, "error", err)
		}
		return auth.User{}, false
	}
	active := true
	d.saveUserProfileMeta(ctx, created.ID, userProfileMeta{
		IsActive: &active,
		Settings: defaultUserSettingsMap(),
	})
	if d.Logger != nil {
		d.Logger.Info("用户通过媒体服务器辅助认证成功并自动创建本地账号",
			"username", created.Username, "user_id", created.ID,
			"channel", auxRes.Channel, "service", auxRes.Service)
	}
	return created, true
}

func generateAuxiliaryUserPassword() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
