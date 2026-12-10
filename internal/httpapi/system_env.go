package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

const defaultSystemEnvRequestBodyLimit int64 = 1 << 20

var (
	errSystemEnvRequestInvalid  = errors.New("系统配置请求 JSON 无效")
	errSystemEnvRequestTooLarge = errors.New("系统配置请求体过大")
)

// EnvironmentSettings 是系统环境配置 HTTP 接口消费的最小契约。
type EnvironmentSettings interface {
	Snapshot() map[string]any
	Update(context.Context, map[string]any) (map[string]config.EnvironmentUpdateResult, error)
}

func (d Dependencies) requireSystemEnvSuperuser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := d.authorizedUser(r)
		if !ok {
			writeError(w, http.StatusForbidden, "用户权限不足")
			return
		}
		if !user.SuperUser {
			// V2 对已登录但非超级管理员的用户返回 400。
			writeError(w, http.StatusBadRequest, "用户权限不足")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) systemEnv(w http.ResponseWriter, _ *http.Request) {
	if d.EnvironmentSettings == nil {
		writeError(w, http.StatusInternalServerError, "读取系统配置失败")
		return
	}

	info := cloneSystemEnvSnapshot(d.EnvironmentSettings.Snapshot())
	info["VERSION"] = backendVersion
	info["FRONTEND_VERSION"] = frontendVersion
	info["AUTH_VERSION"] = ""
	info["INDEXER_VERSION"] = ""
	info["RUST_ACCEL_AVAILABLE"] = false
	info["RUST_ACCEL_ENABLED"] = false
	// 前端 PersonCard 用这个域名拼 TMDB 头像：
	// `https://${TMDB_IMAGE_DOMAIN}/t/p/w600_and_h900_bestv2${profile_path}`。
	// 缺了它，TMDB 演职员卡片就只剩名字没有头像。
	if _, exists := info["TMDB_IMAGE_DOMAIN"]; !exists {
		domain := strings.TrimSpace(d.Config.TMDBImageDomain)
		if domain == "" {
			domain = "image.tmdb.org"
		}
		info["TMDB_IMAGE_DOMAIN"] = domain
	}
	if su, ok := info["SUPERUSER"].(string); !ok || strings.TrimSpace(su) == "" {
		superuser := strings.TrimSpace(d.Config.BootstrapUsername)
		if superuser == "" {
			superuser = "admin"
		}
		info["SUPERUSER"] = superuser
	}
	if cfgDir, ok := info["CONFIG_DIR"].(string); !ok || strings.TrimSpace(cfgDir) == "" {
		dir := strings.TrimSpace(d.Config.ConfigDir)
		if dir == "" {
			dir = "config"
		}
		info["CONFIG_DIR"] = dir
	}
	if dbType, ok := info["DB_TYPE"].(string); !ok || strings.TrimSpace(dbType) == "" {
		info["DB_TYPE"] = "postgresql"
	}
	if subMode, ok := info["SUBSCRIBE_MODE"].(string); !ok || strings.TrimSpace(subMode) == "" || strings.EqualFold(strings.TrimSpace(subMode), "auto") {
		info["SUBSCRIBE_MODE"] = "spider"
	}
	for k, defVal := range map[string]any{
		"COOKIECLOUD_ENABLE_LOCAL":  false,
		"COOKIECLOUD_INTERVAL":      int64(1440),
		"SUBSCRIBE_SEARCH":          false,
		"SUBSCRIBE_SEARCH_INTERVAL": int64(24),
		"LOCAL_EXISTS_SEARCH":       false,
		"SEARCH_MULTIPLE_NAME":      false,
		"DOWNLOAD_SUBTITLE":         false,
		"TORRENT_TAG":               "MOVIEPILOT",
		"SCRAP_SOURCE":              "themoviedb",
		"SCRAP_FOLLOW_TMDB":         true,
		"SITEDATA_REFRESH_INTERVAL": int64(6),
		"SEARCH_RESOURCE_PAGES":     int64(1),
		"GLOBAL_IMAGE_CACHE":        false,
	} {
		if v, exists := info[k]; !exists || v == nil {
			info[k] = defVal
		}
	}
	if _, exists := info["SECURITY_IMAGE_DOMAINS"]; !exists {
		info["SECURITY_IMAGE_DOMAINS"] = []string{}
	}
	if _, exists := info["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"]; !exists {
		info["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"] = []string{}
	}
	writeSuccess(w, info)
}

func (d Dependencies) setSystemEnv(w http.ResponseWriter, r *http.Request) {
	env, err := readSystemEnvRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		if errors.Is(err, errSystemEnvRequestTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, errSystemEnvRequestTooLarge.Error())
			return
		}
		writeError(w, http.StatusUnprocessableEntity, errSystemEnvRequestInvalid.Error())
		return
	}
	if d.EnvironmentSettings == nil {
		writeError(w, http.StatusInternalServerError, "更新系统配置失败")
		return
	}

	results, err := d.EnvironmentSettings.Update(r.Context(), env)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "更新系统配置失败")
		return
	}
	d.syncSystemEnvRuntime(r.Context(), env, results)
	writeSystemEnvUpdateResponse(w, results)
}

func (d Dependencies) syncSystemEnvRuntime(
	ctx context.Context,
	env map[string]any,
	results map[string]config.EnvironmentUpdateResult,
) {
	if len(env) == 0 {
		return
	}
	snap := d.EnvironmentSettings.Snapshot()
	if settingStore := d.userConfigStore(); settingStore != nil {
		for _, key := range []string{
			"API_TOKEN",
			"TMDB_API_KEY",
			"TMDB_API_DOMAIN",
			"TMDB_LOCALE",
			"PROXY_HOST",
			"GLOBAL_IMAGE_CACHE",
			"ADVANCED_MODE",
		} {
			if _, submitted := env[key]; !submitted {
				continue
			}
			if res, hasRes := results[key]; hasRes && res.Failed {
				continue
			}
			val, exists := snap[key]
			if !exists {
				val = env[key]
			}
			if err := settingStore.SetSetting(ctx, key, val, false); err != nil && d.Logger != nil {
				d.Logger.Warn("同步系统环境设置到数据库失败", "key", key, "error", err)
			}
		}
	}

	if d.PublishEvent != nil {
		updatedKeys := make([]string, 0, len(env))
		for k := range env {
			if res, hasRes := results[k]; hasRes && res.Failed {
				continue
			}
			updatedKeys = append(updatedKeys, k)
		}
		if len(updatedKeys) > 0 {
			d.PublishEvent("config.updated", "", map[string]any{"keys": updatedKeys})
		}
	}

	if d.ReloadMetadata == nil {
		return
	}
	needReload := false
	for _, key := range []string{"TMDB_API_KEY", "TMDB_API_DOMAIN", "TMDB_LOCALE", "PROXY_HOST"} {
		if _, submitted := env[key]; !submitted {
			continue
		}
		if res, hasRes := results[key]; hasRes && res.Failed {
			continue
		}
		needReload = true
		break
	}
	if needReload {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := d.ReloadMetadata(reloadCtx)
		cancel()
		if d.Logger != nil {
			if err != nil {
				d.Logger.Warn("系统环境设置已保存，但媒体源热加载失败", "error", err)
			} else {
				d.Logger.Info("系统环境媒体源设置已热加载")
			}
		}
		if err == nil && d.PublishEvent != nil {
			d.PublishEvent("module.reload", "", map[string]any{"module": "metadata"})
		}
	}
}

func cloneSystemEnvSnapshot(snapshot map[string]any) map[string]any {
	info := make(map[string]any, len(snapshot)+6)
	for key, value := range snapshot {
		info[key] = value
	}
	for _, key := range []string{
		"SECRET_KEY",
		"RESOURCE_SECRET_KEY",
		"MOVIEPILOT_JWT_SECRET",
		"MOVIEPILOT_RESOURCE_SECRET",
		"MOVIEPILOT_MASTER_KEY",
		"MOVIEPILOT_BOOTSTRAP_PASSWORD",
		"MOVIEPILOT_DATABASE_URL",
		"MOVIEPILOT_REDIS_URL",
	} {
		delete(info, key)
	}
	return info
}

func readSystemEnvRequest(r *http.Request, maxBytes int64) (map[string]any, error) {
	if maxBytes <= 0 {
		maxBytes = defaultSystemEnvRequestBodyLimit
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) || int64(len(body)) > maxBytes {
		return nil, errSystemEnvRequestTooLarge
	}
	if err != nil {
		return nil, errSystemEnvRequestInvalid
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errSystemEnvRequestInvalid
	}
	env, ok := value.(map[string]any)
	if !ok || env == nil {
		return nil, errSystemEnvRequestInvalid
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errSystemEnvRequestInvalid
	}
	return env, nil
}

func writeSystemEnvUpdateResponse(w http.ResponseWriter, results map[string]config.EnvironmentUpdateResult) {
	successUpdates := make(map[string][2]any)
	failedUpdates := make(map[string][2]any)
	failureKeys := make([]string, 0)
	for key, result := range results {
		message := nullableSystemEnvMessage(result.Message)
		if result.Changed {
			successUpdates[key] = [2]any{true, message}
		}
		if result.Failed {
			failedUpdates[key] = [2]any{false, message}
			failureKeys = append(failureKeys, key)
		}
	}

	if len(failureKeys) != 0 {
		sort.Strings(failureKeys)
		messages := make([]string, 0, len(failureKeys))
		for _, key := range failureKeys {
			messages = append(messages, results[key].Message)
		}
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: strings.Join(messages, ", "),
			Data: map[string]any{
				"success_updates": successUpdates,
				"failed_updates":  failedUpdates,
			},
		})
		return
	}

	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "所有配置项更新成功",
		Data:    map[string]any{"success_updates": successUpdates},
	})
}

func nullableSystemEnvMessage(message string) any {
	if message == "" {
		return nil
	}
	return message
}
