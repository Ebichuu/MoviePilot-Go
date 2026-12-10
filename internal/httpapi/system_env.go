package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			writeError(w, http.StatusBadRequest, "用户权限不足")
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
		"LOCAL_EXISTS_SEARCH":       true,
		"SEARCH_MULTIPLE_NAME":      false,
		"DOWNLOAD_SUBTITLE":         true,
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
		info["SECURITY_IMAGE_DOMAINS"] = []string{
			"image.tmdb.org",
			"images.tmdb.org",
			"static-mdb.v.geilijiasu.com",
			"bing.com",
			"doubanio.com",
			"lain.bgm.tv",
			"raw.githubusercontent.com",
			"github.com",
			"thetvdb.com",
			"cctvpic.com",
			"iqiyipic.com",
			"hdslb.com",
			"cmvideo.cn",
			"ykimg.com",
			"qpic.cn",
			"anilist.co",
		}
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

	filteredEnv := env
	var unknownFailures map[string]config.EnvironmentUpdateResult
	if _, isRealEnv := d.EnvironmentSettings.(*config.EnvironmentSettings); isRealEnv && len(env) > 0 {
		snap := d.EnvironmentSettings.Snapshot()
		filteredEnv = make(map[string]any, len(env))
		for k, v := range env {
			trimmed := strings.TrimSpace(k)
			if isAllowedSystemEnvKey(trimmed, snap) {
				filteredEnv[k] = v
				continue
			}
			if unknownFailures == nil {
				unknownFailures = make(map[string]config.EnvironmentUpdateResult)
			}
			unknownFailures[k] = config.EnvironmentUpdateResult{
				Failed:  true,
				Message: fmt.Sprintf("配置项 '%s' 不存在", trimmed),
			}
		}
	}

	results := make(map[string]config.EnvironmentUpdateResult, len(env))
	if len(filteredEnv) > 0 || len(unknownFailures) == 0 {
		updated, err := d.EnvironmentSettings.Update(r.Context(), filteredEnv)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "更新系统配置失败")
			return
		}
		for k, v := range updated {
			results[k] = v
		}
	}
	for k, v := range unknownFailures {
		results[k] = v
	}
	d.syncSystemEnvRuntime(r.Context(), filteredEnv, results)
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

// isAllowedSystemEnvKey 对齐 V2 Settings.model_fields 校验：
// 允许全部 V2 v2.15.6 Settings 字段、Go 扩展配置项以及已在当前环境快照中存在的键；
// 拒绝未注册的未知配置键，避免误写任意脏键到 app.env。
func isAllowedSystemEnvKey(key string, snapshot map[string]any) bool {
	if key == "" {
		return false
	}
	if _, ok := v2KnownSystemEnvKeys[key]; ok {
		return true
	}
	if _, exists := snapshot[key]; exists {
		return true
	}
	// 允许站点认证凭据环境变量（如 IYUU_SIGN / HHCLUB_USERNAME / AUDIENCES_UID / *_PASSKEY 等）。
	for _, suffix := range []string{"_SIGN", "_UID", "_PASSKEY", "_APIKEY", "_USERNAME", "_ID"} {
		if strings.HasSuffix(key, suffix) && len(key) > len(suffix) {
			return true
		}
	}
	return false
}

var v2KnownSystemEnvKeys = map[string]struct{}{
	"ACCESS_TOKEN_EXPIRE_MINUTES": {}, "ADVANCED_MODE": {}, "AI_AGENT_ENABLE": {},
	"AI_AGENT_GLOBAL": {}, "AI_AGENT_HIDE_ENTRY": {}, "AI_AGENT_JOB_INTERVAL": {},
	"AI_AGENT_RETRY_TRANSFER": {}, "AI_AGENT_VERBOSE": {}, "AI_RECOMMEND_ENABLED": {},
	"AI_RECOMMEND_MAX_ITEMS": {}, "AI_RECOMMEND_USER_PREFERENCE": {}, "ALIPAN_APP_ID": {},
	"ALIPAN_SNAPSHOT_CHECK_FOLDER_MODTIME": {}, "ALLOWED_HOSTS": {}, "ALLOW_PRIVATE_SITE_HOSTS": {},
	"ANIME_GENREIDS": {}, "API_TOKEN": {}, "API_V1_STR": {}, "APP_DOMAIN": {},
	"ASYNC_FILE_QUEUE_SIZE": {}, "ASYNC_FILE_WORKERS": {}, "AUDIO_INPUT_API_KEY": {},
	"AUDIO_INPUT_BASE_URL": {}, "AUDIO_INPUT_LANGUAGE": {}, "AUDIO_INPUT_MODEL": {},
	"AUDIO_INPUT_PROVIDER": {}, "AUDIO_OUTPUT_API_KEY": {}, "AUDIO_OUTPUT_BASE_URL": {},
	"AUDIO_OUTPUT_INCLUDE_TEXT": {}, "AUDIO_OUTPUT_MODEL": {}, "AUDIO_OUTPUT_PROVIDER": {},
	"AUDIO_OUTPUT_VOICE": {}, "AUTH_SITE": {}, "AUTO_DOWNLOAD_USER": {},
	"AUTO_UPDATE_RESOURCE": {}, "AUXILIARY_AUTH_ENABLE": {}, "BATCH_WRITE_SIZE": {},
	"BIG_MEMORY_MODE": {}, "BROWSER_EMULATION": {}, "BTRFS_FSID_DEDUP": {},
	"CACHE_BACKEND_TYPE": {}, "CACHE_BACKEND_URL": {}, "CACHE_REDIS_MAXMEMORY": {},
	"CACHE_REDIS_MAX_CONNECTIONS": {}, "CACHE_REDIS_POOL_TIMEOUT": {},
	"CLOAKBROWSER_HUMANIZE": {}, "CLOAKBROWSER_HUMAN_PRESET": {}, "CONFIG_DIR": {},
	"COOKIECLOUD_AUTH_HEADER": {}, "COOKIECLOUD_BLACKLIST": {}, "COOKIECLOUD_ENABLE_LOCAL": {},
	"COOKIECLOUD_HOST": {}, "COOKIECLOUD_INTERVAL": {}, "COOKIECLOUD_KEY": {},
	"COOKIECLOUD_PASSWORD": {}, "CUSTOMIZE_WALLPAPER_API_URL": {},
	"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS": {}, "DATA_CLEANUP_ENABLE": {},
	"DATA_CLEANUP_MESSAGE_DAYS": {}, "DATA_CLEANUP_SITE_USERDATA_DAYS": {},
	"DATA_CLEANUP_TRANSFER_HISTORY_DAYS": {}, "DB_ECHO": {}, "DB_POOL_PRE_PING": {},
	"DB_POOL_RECYCLE": {}, "DB_POOL_TIMEOUT": {}, "DB_POOL_TYPE": {},
	"DB_POSTGRESQL_DATABASE": {}, "DB_POSTGRESQL_HOST": {}, "DB_POSTGRESQL_MAX_OVERFLOW": {},
	"DB_POSTGRESQL_PASSWORD": {}, "DB_POSTGRESQL_POOL_SIZE": {}, "DB_POSTGRESQL_PORT": {},
	"DB_POSTGRESQL_USERNAME": {}, "DB_SQLITE_MAX_OVERFLOW": {}, "DB_SQLITE_POOL_SIZE": {},
	"DB_TIMEOUT": {}, "DB_TYPE": {}, "DB_WAL_ENABLE": {}, "DEBUG": {}, "DEFAULT_SUB": {},
	"DEV": {}, "DOCKER_CLIENT_API": {}, "DOH_DOMAINS": {}, "DOH_ENABLE": {},
	"DOH_RESOLVERS": {}, "DOWNLOAD_SUBTITLE": {}, "DOWNLOAD_TMPEXT": {},
	"ENCODING_DETECTION_MIN_CONFIDENCE": {}, "ENCODING_DETECTION_PERFORMANCE_MODE": {},
	"FANART_API_KEY": {}, "FANART_ENABLE": {}, "FANART_LANG": {}, "FEISHU_ADMINS": {},
	"FEISHU_APP_ID": {}, "FEISHU_APP_SECRET": {}, "FEISHU_CHAT_ID": {},
	"FEISHU_ENCRYPT_KEY": {}, "FEISHU_OPEN_ID": {}, "FEISHU_VERIFICATION_TOKEN": {},
	"FLARESOLVERR_URL": {}, "FRONTEND_PATH": {}, "GITHUB_PROXY": {}, "GITHUB_TOKEN": {},
	"GLOBAL_IMAGE_CACHE": {}, "GLOBAL_IMAGE_CACHE_DAYS": {}, "HOST": {},
	"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES": {}, "LLM_API_KEY": {}, "LLM_API_PROTOCOL": {},
	"LLM_BASE_URL": {}, "LLM_BASE_URL_PRESET": {}, "LLM_MAX_CONTEXT_TOKENS": {},
	"LLM_MAX_ITERATIONS": {}, "LLM_MAX_TOOLS": {}, "LLM_MEMORY_RETENTION_DAYS": {},
	"LLM_MODEL": {}, "LLM_PROVIDER": {}, "LLM_SUPPORT_AUDIO_INPUT": {},
	"LLM_SUPPORT_AUDIO_OUTPUT": {}, "LLM_SUPPORT_IMAGE_INPUT": {}, "LLM_TEMPERATURE": {},
	"LLM_THINKING_LEVEL": {}, "LLM_TOOL_TIMEOUT": {}, "LLM_USER_AGENT": {},
	"LLM_USE_PROXY": {}, "LLM_VERBOSE": {}, "LLM_WEB_SEARCH_MODE": {},
	"LOCAL_EXISTS_SEARCH": {}, "LOG_BACKUP_COUNT": {}, "LOG_CONSOLE_FORMAT": {},
	"LOG_FILE_FORMAT": {}, "LOG_LEVEL": {}, "LOG_MAX_FILE_SIZE": {},
	"MAX_SEARCH_NAME_LIMIT": {}, "MEDIASERVER_SYNC_INTERVAL": {},
	"MEDIA_RECOGNIZE_SHARE": {}, "MEDIA_RECOGNIZE_SHARE_API": {}, "MEMORY_GC_INTERVAL": {},
	"MESSAGER_SEND_TIME": {}, "META_CACHE_EXPIRE": {}, "MOVIEPILOT_AUTO_UPDATE": {},
	"MOVIEPILOT_SAFE_MODE": {}, "MOVIE_RENAME_FORMAT": {}, "MP_SERVER_HOST": {},
	"NGINX_PORT": {}, "NOTIFICATION_SEND_TIME": {}, "NO_CACHE_SITE_KEY": {}, "OCR_HOST": {},
	"OPENLIST_SNAPSHOT_CHECK_FOLDER_MODTIME": {}, "PACKAGE_CACHE_DAYS": {},
	"PACKAGE_CACHE_ROOT": {}, "PASSKEY_REQUIRE_UV": {}, "PIP_PROXY": {},
	"PLAYWRIGHT_BROWSER_TYPE": {}, "PLUGIN_AUTO_RELOAD": {}, "PLUGIN_LOCAL_REPO_PATHS": {},
	"PLUGIN_MARKET": {}, "PLUGIN_STATISTIC_SHARE": {}, "PORT": {}, "PROJECT_NAME": {},
	"PROXY_HOST": {}, "RCLONE_SNAPSHOT_CHECK_FOLDER_MODTIME": {},
	"RECOGNIZE_PLUGIN_FIRST": {}, "RECOGNIZE_SOURCE": {}, "RENAME_FORMAT_S0_NAMES": {},
	"REPO_GITHUB_TOKEN": {}, "RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS": {},
	"RESOURCE_SECRET_KEY": {}, "RMT_AUDIOEXT": {}, "RMT_MEDIAEXT": {}, "RMT_SUBEXT": {},
	"RUST_ACCEL": {}, "SCRAP_FOLLOW_TMDB": {}, "SCRAP_SOURCE": {},
	"SEARCH_MULTIPLE_NAME": {}, "SEARCH_RESOURCE_PAGES": {}, "SEARCH_SOURCE": {},
	"SECRET_KEY": {}, "SECURITY_IMAGE_DOMAINS": {}, "SECURITY_IMAGE_SUFFIXES": {},
	"SITEDATA_REFRESH_INTERVAL": {}, "SITE_MESSAGE": {}, "SKILL_MARKET": {},
	"SUBSCRIBE_MODE": {}, "SUBSCRIBE_RSS_INTERVAL": {}, "SUBSCRIBE_SEARCH": {},
	"SUBSCRIBE_SEARCH_INTERVAL": {}, "SUBSCRIBE_STATISTIC_SHARE": {}, "SUPERUSER": {},
	"SUPERUSER_PASSWORD": {}, "TEMP_FILE_DAYS": {}, "TMDB_API_DOMAIN": {},
	"TMDB_API_KEY": {}, "TMDB_IMAGE_DOMAIN": {}, "TMDB_LOCALE": {},
	"TMDB_SCRAP_ORIGINAL_IMAGE": {}, "TORRENT_TAG": {}, "TRANSFER_TASK_TIMEOUT": {},
	"TRANSFER_THREADS": {}, "TVDB_V4_API_KEY": {}, "TVDB_V4_API_PIN": {},
	"TV_RENAME_FORMAT": {}, "TZ": {}, "U115_APP_ID": {}, "U115_AUTH_SERVER": {},
	"USAGE_STATISTIC_SHARE": {}, "WALLPAPER": {}, "WORKFLOW_STATISTIC_SHARE": {},
	"WRITE_TIMEOUT": {},
}
