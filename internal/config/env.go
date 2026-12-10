package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
)

// EnvironmentUpdateResult 描述单个系统环境配置项的更新结果。
type EnvironmentUpdateResult struct {
	Changed bool
	Failed  bool
	Message string
}

// EnvironmentSettings 承载 V2 `/api/v1/system/env` 的运行期读写与 `app.env` 持久化。
// updateMu 串行化 Update 写入与落盘；mu 仅保护内存字段读写，调用外部回调前必须释放 mu，
// 避免回调重入读取 EnvironmentSettings 时产生 RWMutex 自死锁。
type EnvironmentSettings struct {
	updateMu            sync.Mutex
	mu                  sync.RWMutex
	envFilePath         string
	values              map[string]any
	onRSSIntervalChange func(context.Context, time.Duration) error
	onChange            func(context.Context, map[string]any)
}

var protectedEnvKeys = map[string]struct{}{
	"SECRET_KEY":                    {},
	"RESOURCE_SECRET_KEY":           {},
	"MOVIEPILOT_JWT_SECRET":         {},
	"MOVIEPILOT_RESOURCE_SECRET":    {},
	"MOVIEPILOT_MASTER_KEY":         {},
	"MOVIEPILOT_BOOTSTRAP_PASSWORD": {},
	"MOVIEPILOT_DATABASE_URL":       {},
	"MOVIEPILOT_REDIS_URL":          {},
}

// envBoolKeys 声明前端开关控件（VSwitch / VCheckbox）消费的布尔型系统环境配置项。
// 从 app.env 重新加载或经由 API 更新时必须保持 Go bool 类型，避免返回字符串 "false"
// 被前端 JS 误判为 truthy true。注意：MOVIEPILOT_AUTO_UPDATE 取值为 "release"/"dev"/"false"，不可列入此处。
var envBoolKeys = map[string]struct{}{
	"SITE_MESSAGE":                        {},
	"AUXILIARY_AUTH_ENABLE":               {},
	"COOKIECLOUD_ENABLE_LOCAL":            {},
	"SUBSCRIBE_SEARCH":                    {},
	"LOCAL_EXISTS_SEARCH":                 {},
	"SEARCH_MULTIPLE_NAME":                {},
	"DOWNLOAD_SUBTITLE":                   {},
	"GLOBAL_IMAGE_CACHE":                  {},
	"SUBSCRIBE_STATISTIC_SHARE":           {},
	"PLUGIN_STATISTIC_SHARE":              {},
	"USAGE_STATISTIC_SHARE":               {},
	"WORKFLOW_STATISTIC_SHARE":            {},
	"BIG_MEMORY_MODE":                     {},
	"DB_WAL_ENABLE":                       {},
	"AUTO_UPDATE_RESOURCE":                {},
	"DATA_CLEANUP_ENABLE":                 {},
	"RECOGNIZE_PLUGIN_FIRST":              {},
	"MEDIA_RECOGNIZE_SHARE":               {},
	"SCRAP_FOLLOW_TMDB":                   {},
	"FANART_ENABLE":                       {},
	"TMDB_SCRAP_ORIGINAL_IMAGE":           {},
	"DOH_ENABLE":                          {},
	"DEBUG":                               {},
	"PLUGIN_AUTO_RELOAD":                  {},
	"RUST_ACCEL":                          {},
	"ENCODING_DETECTION_PERFORMANCE_MODE": {},
	"AI_AGENT_ENABLE":                     {},
	"AI_AGENT_GLOBAL":                     {},
	"AI_AGENT_HIDE_ENTRY":                 {},
	"AI_AGENT_VERBOSE":                    {},
	"AI_AGENT_RETRY_TRANSFER":             {},
	"AI_RECOMMEND_ENABLED":                {},
	"LLM_SUPPORT_IMAGE_INPUT":             {},
	"LLM_SUPPORT_AUDIO_INPUT":             {},
	"LLM_SUPPORT_AUDIO_OUTPUT":            {},
	"LLM_USE_PROXY":                       {},
	"AUDIO_OUTPUT_INCLUDE_TEXT":           {},
	"LLM_DISABLE_THINKING":                {},
	"ALLOW_PRIVATE_SITE_HOSTS":            {},
	"ADVANCED_MODE":                       {},
	"PASSKEY_REQUIRE_UV":                  {},
}

// envIntKeys 声明前端 VSelect / VTextField(number) 消费的整型系统环境配置项。
var envIntKeys = map[string]struct{}{
	"SUBSCRIBE_RSS_INTERVAL":             {},
	"SUBSCRIBE_SEARCH_INTERVAL":          {},
	"COOKIECLOUD_INTERVAL":               {},
	"SITEDATA_REFRESH_INTERVAL":          {},
	"SEARCH_RESOURCE_PAGES":              {},
	"AI_AGENT_JOB_INTERVAL":              {},
	"LLM_MAX_CONTEXT_TOKENS":             {},
	"AI_RECOMMEND_MAX_ITEMS":             {},
	"DATA_CLEANUP_MESSAGE_DAYS":          {},
	"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS": {},
	"DATA_CLEANUP_SITE_USERDATA_DAYS":    {},
	"DATA_CLEANUP_TRANSFER_HISTORY_DAYS": {},
	"META_CACHE_EXPIRE":                  {},
	"TRANSFER_THREADS":                   {},
	"MEDIASERVER_SYNC_INTERVAL":          {},
	"MAX_SEARCH_NAME_LIMIT":              {},
	"GLOBAL_IMAGE_CACHE_DAYS":            {},
}

// envIntDefaults 声明整型系统环境配置项的 V2 默认值，用于在收到非整数输入时
// 按 V2 Settings.generic_type_converter 语义回退到默认值并附带警告文案。
var envIntDefaults = map[string]int64{
	"SUBSCRIBE_RSS_INTERVAL":             30,
	"SUBSCRIBE_SEARCH_INTERVAL":          24,
	"COOKIECLOUD_INTERVAL":               1440,
	"SITEDATA_REFRESH_INTERVAL":          6,
	"SEARCH_RESOURCE_PAGES":              1,
	"AI_AGENT_JOB_INTERVAL":              0,
	"LLM_MAX_CONTEXT_TOKENS":             256,
	"AI_RECOMMEND_MAX_ITEMS":             50,
	"DATA_CLEANUP_MESSAGE_DAYS":          90,
	"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS": 180,
	"DATA_CLEANUP_SITE_USERDATA_DAYS":    180,
	"DATA_CLEANUP_TRANSFER_HISTORY_DAYS": 1095,
	"META_CACHE_EXPIRE":                  0,
	"TRANSFER_THREADS":                   1,
	"MEDIASERVER_SYNC_INTERVAL":          6,
	"MAX_SEARCH_NAME_LIMIT":              3,
	"GLOBAL_IMAGE_CACHE_DAYS":            7,
}

// envFloatKeys 声明浮点型系统环境配置项。
var envFloatKeys = map[string]struct{}{
	"LLM_TEMPERATURE": {},
}

// envStringSliceKeys 声明前端数组型芯片列表（VCombobox / 域名与网段白名单）配置项。
var envStringSliceKeys = map[string]struct{}{
	"SECURITY_IMAGE_DOMAINS":             {},
	"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES": {},
	"RMT_MEDIAEXT":                       {},
	"RMT_SUBEXT":                         {},
	"RMT_AUDIOEXT":                       {},
	"DOWNLOAD_TMPEXT":                    {},
	"RENAME_FORMAT_S0_NAMES":             {},
	"SECURITY_IMAGE_SUFFIXES":            {},
	"COOKIECLOUD_BLACKLIST":              {},
}

// NewEnvironmentSettings 基于当前 Config 与 `CONFIG_DIR/app.env` 构建系统环境配置视图。
func NewEnvironmentSettings(
	cfg Config,
	onRSSIntervalChange func(context.Context, time.Duration) error,
) *EnvironmentSettings {
	configDir := strings.TrimSpace(cfg.ConfigDir)
	if configDir == "" {
		configDir = defaultConfigDir
	}
	envPath := filepath.Join(configDir, "app.env")

	values := make(map[string]any)
	if persisted, err := loadEnvFile(envPath); err == nil {
		for key, raw := range persisted {
			if _, blocked := protectedEnvKeys[key]; blocked {
				continue
			}
			values[key] = parsePersistedEnvValue(key, raw)
		}
	}

	tz := defaultTimezone
	if cfg.Location != nil && cfg.Location.String() != "" {
		tz = cfg.Location.String()
	}
	rssMinutes := int64(cfg.SubscribeRSSInterval / time.Minute)
	if rssMinutes <= 0 {
		rssMinutes = int64(defaultSubscribeRSS / time.Minute)
	}
	tmdbDomain := strings.TrimSpace(cfg.TMDBImageDomain)
	if tmdbDomain == "" {
		tmdbDomain = defaultTMDBImageDomain
	}
	superuser := strings.TrimSpace(cfg.BootstrapUsername)
	if superuser == "" {
		superuser = defaultBootstrapUsername
	}

	values["APP_DOMAIN"] = cfg.AppDomain
	values["PROXY_HOST"] = cfg.ProxyHost
	values["TMDB_IMAGE_DOMAIN"] = tmdbDomain
	values["SUBSCRIBE_RSS_INTERVAL"] = rssMinutes
	values["SITE_MESSAGE"] = cfg.SiteMessage
	values["AUXILIARY_AUTH_ENABLE"] = cfg.AuxiliaryAuthEnable
	values["COOKIECLOUD_ENABLE_LOCAL"] = cfg.CookieCloudEnableLocal
	values["TZ"] = tz
	if _, hasSuperuser := values["SUPERUSER"]; !hasSuperuser || strings.TrimSpace(formatEnvString(values["SUPERUSER"])) == "" {
		values["SUPERUSER"] = superuser
	}
	if _, hasDBType := values["DB_TYPE"]; !hasDBType || strings.TrimSpace(formatEnvString(values["DB_TYPE"])) == "" {
		values["DB_TYPE"] = "postgresql"
	}
	if _, hasSubMode := values["SUBSCRIBE_MODE"]; !hasSubMode || strings.TrimSpace(formatEnvString(values["SUBSCRIBE_MODE"])) == "" {
		values["SUBSCRIBE_MODE"] = "spider"
	}
	if cfg.AuthSite != "" {
		values["AUTH_SITE"] = cfg.AuthSite
	}
	if _, hasAPIToken := values["API_TOKEN"]; !hasAPIToken && strings.TrimSpace(cfg.APIToken) != "" {
		values["API_TOKEN"] = strings.TrimSpace(cfg.APIToken)
	}
	if _, hasTMDBKey := values["TMDB_API_KEY"]; !hasTMDBKey && strings.TrimSpace(cfg.TMDBToken) != "" {
		values["TMDB_API_KEY"] = strings.TrimSpace(cfg.TMDBToken)
	}
	if _, hasFanart := values["FANART_ENABLE"]; !hasFanart {
		values["FANART_ENABLE"] = cfg.FanartEnable
	}
	if _, hasAllowPrivate := values["ALLOW_PRIVATE_SITE_HOSTS"]; !hasAllowPrivate {
		values["ALLOW_PRIVATE_SITE_HOSTS"] = cfg.AllowPrivateSiteHosts
	}
	if _, hasPersistedWallpaper := values["WALLPAPER"]; !hasPersistedWallpaper {
		wp := strings.TrimSpace(cfg.Wallpaper)
		if wp == "" {
			wp = "tmdb"
		}
		values["WALLPAPER"] = wp
	} else if envWP, ok := os.LookupEnv("WALLPAPER"); ok && strings.TrimSpace(envWP) != "" {
		values["WALLPAPER"] = strings.TrimSpace(envWP)
	} else if envWP, ok := os.LookupEnv("MOVIEPILOT_WALLPAPER"); ok && strings.TrimSpace(envWP) != "" {
		values["WALLPAPER"] = strings.TrimSpace(envWP)
	}
	if _, hasPersistedCustomWP := values["CUSTOMIZE_WALLPAPER_API_URL"]; !hasPersistedCustomWP && cfg.CustomizeWallpaperAPIURL != "" {
		values["CUSTOMIZE_WALLPAPER_API_URL"] = cfg.CustomizeWallpaperAPIURL
	}
	if cfg.MovieRenameFormat != "" {
		values["MOVIE_RENAME_FORMAT"] = cfg.MovieRenameFormat
	}
	if cfg.TVRenameFormat != "" {
		values["TV_RENAME_FORMAT"] = cfg.TVRenameFormat
	}
	if cfg.CookieCloudHost != "" {
		values["COOKIECLOUD_HOST"] = cfg.CookieCloudHost
	} else if _, hasHost := values["COOKIECLOUD_HOST"]; !hasHost {
		values["COOKIECLOUD_HOST"] = defaultCookieCloudHost
	}
	if _, hasCCKey := values["COOKIECLOUD_KEY"]; !hasCCKey && cfg.CookieCloudKey != "" {
		values["COOKIECLOUD_KEY"] = cfg.CookieCloudKey
	}
	if _, hasCCInterval := values["COOKIECLOUD_INTERVAL"]; !hasCCInterval {
		if cfg.CookieCloudInterval > 0 {
			values["COOKIECLOUD_INTERVAL"] = int64(cfg.CookieCloudInterval / time.Minute)
		} else {
			values["COOKIECLOUD_INTERVAL"] = int64(defaultCookieCloudInterval / time.Minute)
		}
	}
	for k, defVal := range map[string]any{
		"SUBSCRIBE_SEARCH":                   false,
		"SUBSCRIBE_SEARCH_INTERVAL":          int64(24),
		"LOCAL_EXISTS_SEARCH":                true,
		"SEARCH_MULTIPLE_NAME":               false,
		"MAX_SEARCH_NAME_LIMIT":              int64(3),
		"DOWNLOAD_SUBTITLE":                  true,
		"TORRENT_TAG":                        "MOVIEPILOT",
		"SCRAP_SOURCE":                       "themoviedb",
		"SCRAP_FOLLOW_TMDB":                  true,
		"TMDB_SCRAP_ORIGINAL_IMAGE":          false,
		"RECOGNIZE_SOURCE":                   "themoviedb",
		"FANART_LANG":                        "zh,en",
		"SITEDATA_REFRESH_INTERVAL":          int64(6),
		"SEARCH_RESOURCE_PAGES":              int64(1),
		"GLOBAL_IMAGE_CACHE":                 false,
		"GLOBAL_IMAGE_CACHE_DAYS":            int64(7),
		"DEFAULT_SUB":                        "zh-cn",
		"ANIME_GENREIDS":                     "16",
		"FLARESOLVERR_URL":                   "",
		"NO_CACHE_SITE_KEY":                  "m-team",
		"DATA_CLEANUP_ENABLE":                false,
		"DATA_CLEANUP_MESSAGE_DAYS":          int64(90),
		"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS": int64(180),
		"DATA_CLEANUP_SITE_USERDATA_DAYS":    int64(180),
		"DATA_CLEANUP_TRANSFER_HISTORY_DAYS": int64(1095),
		"META_CACHE_EXPIRE":                  int64(0),
		"MEDIASERVER_SYNC_INTERVAL":          int64(6),
		"TRANSFER_THREADS":                   int64(1),
		"PASSKEY_REQUIRE_UV":                 true,
		"RMT_MEDIAEXT": []string{
			".mp4", ".mkv", ".ts", ".iso", ".rmvb", ".avi", ".mov", ".mpeg", ".mpg",
			".wmv", ".3gp", ".asf", ".m4v", ".flv", ".m2ts", ".strm", ".tp", ".f4v",
		},
		"RMT_SUBEXT": []string{".srt", ".ass", ".ssa", ".sup"},
		"RMT_AUDIOEXT": []string{
			".aac", ".ac3", ".amr", ".caf", ".cda", ".dsf", ".dff", ".kar",
			".m4a", ".mp1", ".mp2", ".mp3", ".mid", ".mod", ".mka", ".mpc",
			".nsf", ".ogg", ".pcm", ".rmi", ".s3m", ".snd", ".spx", ".tak",
			".tta", ".vqf", ".wav", ".wma", ".aifc", ".aiff", ".alac", ".adif",
			".adts", ".flac", ".midi", ".opus", ".sfalc",
		},
		"DOWNLOAD_TMPEXT":         []string{".!qb", ".part"},
		"RENAME_FORMAT_S0_NAMES":  []string{"Specials", "SPs"},
		"SECURITY_IMAGE_SUFFIXES": []string{".jpg", ".jpeg", ".png", ".webp", ".gif", ".svg", ".avif"},
		"SECURITY_IMAGE_DOMAINS": []string{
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
		},
		"COOKIECLOUD_BLACKLIST": []string{},
	} {
		if _, exists := values[k]; !exists {
			values[k] = defVal
		}
	}
	for sliceKey := range envStringSliceKeys {
		if _, exists := values[sliceKey]; !exists {
			values[sliceKey] = []string{}
		}
	}

	return &EnvironmentSettings{
		envFilePath:         envPath,
		values:              values,
		onRSSIntervalChange: onRSSIntervalChange,
	}
}

// Snapshot 返回当前公开系统环境配置的深拷贝。
func (s *EnvironmentSettings) Snapshot() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make(map[string]any, len(s.values))
	for key, value := range s.values {
		if _, blocked := protectedEnvKeys[key]; blocked {
			continue
		}
		out[key] = cloneEnvValue(value)
	}
	return out
}

func cloneEnvValue(value any) any {
	if slice, ok := value.([]string); ok {
		cloned := make([]string, len(slice))
		copy(cloned, slice)
		return cloned
	}
	return value
}

// SetOnChange 注册环境配置更新后的热同步回调。
func (s *EnvironmentSettings) SetOnChange(fn func(context.Context, map[string]any)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// GetString 读取字符串配置项，未设置或为空时返回 fallback。
func (s *EnvironmentSettings) GetString(key, fallback string) string {
	if s == nil {
		return fallback
	}
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok || raw == nil {
		return fallback
	}
	if str := strings.TrimSpace(formatEnvString(raw)); str != "" {
		return str
	}
	return fallback
}

// GetBool 读取布尔配置项，未设置时返回 fallback。
func (s *EnvironmentSettings) GetBool(key string, fallback bool) bool {
	if s == nil {
		return fallback
	}
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		return parseBoolDefault(strings.TrimSpace(v), fallback)
	case int64:
		return v != 0
	case int:
		return v != 0
	case float64:
		return v != 0
	default:
		return fallback
	}
}

// GetInt 读取整型配置项，未设置或解析失败时返回 fallback。
func (s *EnvironmentSettings) GetInt(key string, fallback int) int {
	if s == nil {
		return fallback
	}
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case int64:
		return int(v)
	case int:
		return v
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

// GetStringSlice 读取字符串列表配置项，支持 []string、逗号分隔字符串或 JSON 数组。
func (s *EnvironmentSettings) GetStringSlice(key string, fallback []string) []string {
	if s == nil {
		return append([]string(nil), fallback...)
	}
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok || raw == nil {
		return append([]string(nil), fallback...)
	}
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return []string{}
		}
		if strings.HasPrefix(trimmed, "[") {
			var parsed []string
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				return parsed
			}
		}
		parts := strings.Split(trimmed, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return append([]string(nil), fallback...)
	}
}

// GetIntSlice 读取整数列表配置项（如 ANIME_GENREIDS）。
func (s *EnvironmentSettings) GetIntSlice(key string, fallback []int) []int {
	if s == nil {
		return append([]int(nil), fallback...)
	}
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok || raw == nil {
		return append([]int(nil), fallback...)
	}
	switch v := raw.(type) {
	case []int:
		return append([]int(nil), v...)
	case []string:
		var out []int
		for _, item := range v {
			if n, err := strconv.Atoi(strings.TrimSpace(item)); err == nil {
				out = append(out, n)
			}
		}
		return out
	case string:
		trimmed := strings.Trim(strings.TrimSpace(v), "[]")
		if trimmed == "" {
			return append([]int(nil), fallback...)
		}
		var out []int
		for _, part := range strings.Split(trimmed, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
				out = append(out, n)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return append([]int(nil), fallback...)
}

// SiteMessagesEnabled 返回当前是否启用了站点消息抓取。
func (s *EnvironmentSettings) SiteMessagesEnabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, ok := s.values["SITE_MESSAGE"]
	if !ok {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		return parseBoolDefault(strings.TrimSpace(v), false)
	default:
		return false
	}
}

// NotificationSendTime 返回配置中的通知发送时段（未设置时返回 nil）。
func (s *EnvironmentSettings) NotificationSendTime() any {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if value, ok := s.values["NOTIFICATION_SEND_TIME"]; ok {
		return value
	}
	if value, ok := s.values["MESSAGER_SEND_TIME"]; ok {
		return value
	}
	return nil
}

// RenameFormats 返回当前生效的自定义电影/剧集命名模板（留空表示使用默认模板）。
func (s *EnvironmentSettings) RenameFormats() (movieFormat, tvFormat string) {
	if s == nil {
		return "", ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	movieFormat = strings.TrimSpace(formatEnvString(s.values["MOVIE_RENAME_FORMAT"]))
	tvFormat = strings.TrimSpace(formatEnvString(s.values["TV_RENAME_FORMAT"]))
	return movieFormat, tvFormat
}

// Update 校验并更新系统环境配置，并将变更持久化到 `CONFIG_DIR/app.env`。
func (s *EnvironmentSettings) Update(ctx context.Context, env map[string]any) (map[string]EnvironmentUpdateResult, error) {
	if s == nil {
		return nil, errors.New("系统环境配置未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	results := make(map[string]EnvironmentUpdateResult, len(env))
	if len(env) == 0 {
		return results, nil
	}

	s.updateMu.Lock()
	updateLocked := true
	defer func() {
		if updateLocked {
			s.updateMu.Unlock()
		}
	}()

	s.mu.RLock()
	staged := make(map[string]any, len(s.values))
	for k, v := range s.values {
		staged[k] = cloneEnvValue(v)
	}
	prevRSS, hasPrevRSS := s.values["SUBSCRIBE_RSS_INTERVAL"]
	if hasPrevRSS {
		prevRSS = cloneEnvValue(prevRSS)
	}
	rssCB := s.onRSSIntervalChange
	s.mu.RUnlock()

	var pendingRSSInterval *time.Duration
	anyChanged := false

	for rawKey, rawVal := range env {
		key := strings.TrimSpace(rawKey)
		if !validEnvKey(key) {
			results[rawKey] = EnvironmentUpdateResult{Failed: true, Message: fmt.Sprintf("配置项名称无效: %s", rawKey)}
			continue
		}
		if _, blocked := protectedEnvKeys[key]; blocked {
			results[key] = EnvironmentUpdateResult{Failed: true, Message: fmt.Sprintf("配置项 %s 不允许通过接口修改", key)}
			continue
		}

		normalized, ok, msg := normalizeEnvValue(key, rawVal)
		if !ok {
			results[key] = EnvironmentUpdateResult{Failed: true, Message: msg}
			continue
		}

		if key == "SUBSCRIBE_RSS_INTERVAL" {
			interval, err := rssIntervalFromValue(normalized)
			if err != nil {
				results[key] = EnvironmentUpdateResult{Failed: true, Message: fmt.Sprintf("SUBSCRIBE_RSS_INTERVAL 无效: %v", err)}
				continue
			}
			pendingRSSInterval = &interval
		}

		if msg == "" && envValueEqual(staged[key], normalized) {
			results[key] = EnvironmentUpdateResult{}
			continue
		}
		staged[key] = normalized
		results[key] = EnvironmentUpdateResult{Changed: true, Message: msg}
		anyChanged = true
	}

	if !anyChanged {
		return results, nil
	}

	// 外部回调一律在未持有 s.mu 的情况下调用，避免回调重入读取配置导致自死锁。
	if pendingRSSInterval != nil && rssCB != nil {
		if err := rssCB(ctx, *pendingRSSInterval); err != nil {
			results["SUBSCRIBE_RSS_INTERVAL"] = EnvironmentUpdateResult{
				Failed:  true,
				Message: "更新 RSS 扫描周期失败",
			}
			delete(staged, "SUBSCRIBE_RSS_INTERVAL")
			if hasPrevRSS {
				staged["SUBSCRIBE_RSS_INTERVAL"] = prevRSS
			}
		}
	}

	if err := persistEnvFile(s.envFilePath, staged); err != nil {
		return nil, fmt.Errorf("写入环境配置文件: %w", err)
	}

	s.mu.Lock()
	s.values = staged
	cb := s.onChange
	var snap map[string]any
	if cb != nil {
		snap = make(map[string]any, len(staged))
		for k, v := range staged {
			snap[k] = cloneEnvValue(v)
		}
	}
	s.mu.Unlock()

	updateLocked = false
	s.updateMu.Unlock()

	if cb != nil {
		cb(ctx, snap)
	}
	return results, nil
}

func validEnvKey(key string) bool {
	if key == "" || len(key) > 128 {
		return false
	}
	for i, r := range key {
		isLetter := (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func parsePersistedEnvValue(key, raw string) any {
	trimmed := strings.TrimSpace(raw)
	if _, isBool := envBoolKeys[key]; isBool {
		if parsed, err := strconv.ParseBool(strings.ToLower(trimmed)); err == nil {
			return parsed
		}
		return false
	}
	if _, isInt := envIntKeys[key]; isInt {
		if parsed, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return parsed
		}
		if key == "SUBSCRIBE_RSS_INTERVAL" {
			if dur, err := parseRSSInterval(trimmed); err == nil {
				return int64(dur / time.Minute)
			}
		}
		return int64(0)
	}
	if _, isFloat := envFloatKeys[key]; isFloat {
		if parsed, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return parsed
		}
		return float64(0)
	}
	if _, isSlice := envStringSliceKeys[key]; isSlice {
		if slice, ok, _ := normalizeStringSliceEnvValue(key, trimmed); ok {
			return slice
		}
		return []string{}
	}
	if key == "SUBSCRIBE_MODE" && (trimmed == "" || strings.EqualFold(trimmed, "auto")) {
		return "spider"
	}
	return trimmed
}

func normalizeStringSliceEnvValue(key string, raw any) ([]string, bool, string) {
	if raw == nil {
		return []string{}, true, ""
	}
	sanitizeItems := func(items []string) ([]string, bool, string) {
		out := make([]string, 0, len(items))
		for _, item := range items {
			if strings.ContainsAny(item, "\x00\r\n") {
				return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
			}
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out, true, ""
	}
	switch v := raw.(type) {
	case []string:
		return sanitizeItems(v)
	case []any:
		items := make([]string, 0, len(v))
		for _, elem := range v {
			if elem == nil {
				continue
			}
			str, ok := elem.(string)
			if !ok {
				return nil, false, fmt.Sprintf("配置项 %s 元素必须为字符串", key)
			}
			items = append(items, str)
		}
		return sanitizeItems(items)
	case string:
		if strings.ContainsAny(v, "\x00\r\n") {
			return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
		}
		s := strings.TrimSpace(v)
		if s == "" || s == "[]" {
			return []string{}, true, ""
		}
		if strings.HasPrefix(s, "[") {
			var decoded []string
			if err := json.Unmarshal([]byte(s), &decoded); err != nil {
				return nil, false, fmt.Sprintf("配置项 %s 格式无效", key)
			}
			return sanitizeItems(decoded)
		}
		return sanitizeItems(strings.Split(s, ","))
	default:
		return nil, false, fmt.Sprintf("配置项 %s 格式无效", key)
	}
}

func normalizeEnvValue(key string, raw any) (any, bool, string) {
	if _, isSlice := envStringSliceKeys[key]; isSlice {
		return normalizeStringSliceEnvValue(key, raw)
	}
	if _, isBool := envBoolKeys[key]; isBool {
		if raw == nil {
			return false, true, ""
		}
		switch v := raw.(type) {
		case bool:
			return v, true, ""
		case string:
			if strings.ContainsAny(v, "\x00\r\n") {
				return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
			}
			s := strings.TrimSpace(v)
			if s == "" {
				return false, true, ""
			}
			if parsed, err := strconv.ParseBool(strings.ToLower(s)); err == nil {
				return parsed, true, ""
			}
			return nil, false, key + " 必须为布尔值"
		case json.Number:
			if parsed, err := strconv.ParseBool(v.String()); err == nil {
				return parsed, true, ""
			}
			return nil, false, key + " 必须为布尔值"
		case int:
			if v == 0 || v == 1 {
				return v == 1, true, ""
			}
			return nil, false, key + " 必须为布尔值"
		case int64:
			if v == 0 || v == 1 {
				return v == 1, true, ""
			}
			return nil, false, key + " 必须为布尔值"
		case float64:
			if v == 0 || v == 1 {
				return v == 1, true, ""
			}
			return nil, false, key + " 必须为布尔值"
		default:
			return nil, false, key + " 必须为布尔值"
		}
	}
	if _, isInt := envIntKeys[key]; isInt {
		fallbackInt := func(raw any) (any, bool, string) {
			defVal := envIntDefaults[key]
			rawStr := formatEnvString(raw)
			if s, ok := raw.(string); ok {
				rawStr = strings.TrimSpace(s)
			}
			return defVal, true, fmt.Sprintf("配置项 '%s' 的值 '%s' 无效，已替换为 '%d'", key, rawStr, defVal)
		}
		if raw == nil {
			return envIntDefaults[key], true, ""
		}
		switch v := raw.(type) {
		case int:
			return int64(v), true, ""
		case int64:
			return v, true, ""
		case float64:
			if v == float64(int64(v)) {
				return int64(v), true, ""
			}
			return fallbackInt(raw)
		case json.Number:
			if i, err := v.Int64(); err == nil {
				return i, true, ""
			}
			if f, err := v.Float64(); err == nil && f == float64(int64(f)) {
				return int64(f), true, ""
			}
			return fallbackInt(raw)
		case string:
			if strings.ContainsAny(v, "\x00\r\n") {
				return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
			}
			s := strings.TrimSpace(v)
			if s == "" {
				return fallbackInt(raw)
			}
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, true, ""
			}
			if key == "SUBSCRIBE_RSS_INTERVAL" {
				if dur, err := parseRSSInterval(s); err == nil {
					return int64(dur / time.Minute), true, ""
				}
			}
			return fallbackInt(raw)
		default:
			return fallbackInt(raw)
		}
	}
	if _, isFloat := envFloatKeys[key]; isFloat {
		if raw == nil {
			return float64(0), true, ""
		}
		switch v := raw.(type) {
		case float64:
			return v, true, ""
		case int:
			return float64(v), true, ""
		case int64:
			return float64(v), true, ""
		case json.Number:
			if f, err := v.Float64(); err == nil {
				return f, true, ""
			}
			return nil, false, key + " 必须为数值"
		case string:
			if strings.ContainsAny(v, "\x00\r\n") {
				return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
			}
			s := strings.TrimSpace(v)
			if s == "" {
				return float64(0), true, ""
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return f, true, ""
			}
			return nil, false, key + " 必须为数值"
		default:
			return nil, false, key + " 必须为数值"
		}
	}
	if raw == nil {
		if key == "SUBSCRIBE_MODE" {
			return "spider", true, ""
		}
		return "", true, ""
	}
	switch v := raw.(type) {
	case string:
		if strings.ContainsAny(v, "\x00\r\n") {
			return nil, false, fmt.Sprintf("配置项 %s 包含非法控制字符", key)
		}
		s := strings.TrimSpace(v)
		if key == "SUBSCRIBE_MODE" && (s == "" || strings.EqualFold(s, "auto")) {
			return "spider", true, ""
		}
		return s, true, ""
	case bool:
		return v, true, ""
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true, ""
		}
		if f, err := v.Float64(); err == nil {
			return f, true, ""
		}
		return v.String(), true, ""
	case float64:
		return v, true, ""
	case int:
		return int64(v), true, ""
	case int64:
		return v, true, ""
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, false, fmt.Sprintf("配置项 %s 格式无效", key)
		}
		return string(encoded), true, ""
	}
}

func rssIntervalFromValue(value any) (time.Duration, error) {
	switch v := value.(type) {
	case int64:
		if v <= 0 {
			return 0, errors.New("必须大于 0")
		}
		return time.Duration(v) * time.Minute, nil
	case int:
		if v <= 0 {
			return 0, errors.New("必须大于 0")
		}
		return time.Duration(v) * time.Minute, nil
	case float64:
		if v <= 0 || v != float64(int64(v)) {
			return 0, errors.New("必须为正整数分钟")
		}
		return time.Duration(int64(v)) * time.Minute, nil
	case string:
		return parseRSSInterval(strings.TrimSpace(v))
	default:
		return 0, errors.New("必须为正整数分钟或时长")
	}
}

func envValueEqual(a, b any) bool {
	return formatEnvString(a) == formatEnvString(b)
}

func formatEnvString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case []string:
		if len(v) == 0 {
			return "[]"
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			return "[]"
		}
		return string(encoded)
	default:
		return fmt.Sprint(v)
	}
}

func persistEnvFile(path string, values map[string]any) error {
	existing, err := loadEnvFile(path)
	if err != nil {
		return err
	}
	merged := make(map[string]string, len(existing)+len(values))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range values {
		if _, blocked := protectedEnvKeys[k]; blocked {
			continue
		}
		merged[k] = formatEnvString(v)
	}

	content, err := godotenv.Marshal(merged)
	if err != nil {
		return err
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".app.env.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
