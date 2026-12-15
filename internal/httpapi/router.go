package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/cache"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/doctor"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/subtitle"
	"github.com/moviepilot-go/moviepilot-go/internal/version"
)

const frontendVersion = "v2.15.6"

func backendVersion() string {
	return version.Current()
}

// Dependencies 汇总 HTTP 边界所需的显式依赖。
type Dependencies struct {
	Config      config.Config
	DB          *database.DB
	Cache       *cache.Redis
	Store       *database.Store
	Doctor      *doctor.Runner
	Users       UserLookup
	Auth        *auth.Service
	Logger      *slog.Logger
	SiteService *siteservice.DefaultService
	Metadata    *metadata.Coordinator
	Discover    *metadata.Discover
	// ReloadMetadata 在系统设置里的媒体源密钥（TMDB_API_KEY 等）变化后重建客户端，
	// 对齐 V2 的 CONFIG_WATCH：不重启就生效。为 nil 表示本部署不支持热加载。
	ReloadMetadata              func(context.Context) error
	Categories                  CategoryConfigService
	SubscriptionHistory         SubscriptionHistoryStore
	TransferHistory             TransferHistoryStore
	DownloaderSettings          DownloaderSettingStore
	DownloadSubmissions         DownloadSubmission
	DownloadRequests            DownloadRequestStore
	DownloadTasks               DownloadTaskSource
	DownloadOwners              DownloadIntentOwnerStore
	Sites                       SiteStore
	SiteStatistics              SiteStatisticStore
	SiteValidator               func(database.Site) error
	ReloadSites                 func(context.Context) error
	ReloadDownloaders           func(context.Context) error
	MediaServerSettings         MediaServerSettingStore
	ReloadMediaServers          func(context.Context) error
	MediaServerClients          MediaServerClientSource
	MediaServerPlayback         MediaServerPlaybackSource
	MediaServerLibraries        MediaServerLibrarySource
	LocalMediaIndex             LocalMediaIndexSource
	Dashboard                   DashboardSource
	MediaServerRemote           any
	UserConfigs                 UserConfigStore
	NotificationSettings        NotificationSettingStore
	ReloadNotifications         func(context.Context) error
	ReloadNotificationTemplates func(context.Context) error
	ReloadNotificationSendTime  func(context.Context) error
	NotificationHistory         NotificationHistoryStore
	SiteUserDataEffects         SiteUserDataEffects
	EnvironmentSettings         EnvironmentSettings
	SiteCatalog                 SiteCategoryCatalog
	SiteIcons                   SiteIconStore
	SiteProxyAvailable          func() bool
	CookieCloud                 CookieCloudSyncer
	SiteCookieUpdater           SiteCookieUpdater
	WebPush                     WebPushDispatcher
	Storage                     storage.Provider
	Scheduler                   SchedulerRunner
	LogBuffer                   LogReader
	WebhookNotifier             WebhookNotifier
	Scraper                     ManualScraper
	MediaServerRefresher        MediaServerRefresher
	AuxiliaryAuthenticator      AuxiliaryAuthenticator
	TorrentCache                torrentCacheStore
	Subtitle                    *subtitle.Coordinator
	TransferTracker             *TransferTracker
	Versions                    *VersionFetcher
	PasskeyChallenges           *PasskeyChallengeStore
	Wallpapers                  *WallpaperCache
	SystemMessages              *SystemMessageHub
	IYUUAuthAPIURL              string
	IYUUHTTPClient              *http.Client
	SSO                         *SSOService
	// Plugins 是原生插件注册表；为 nil 表示本部署不启用插件体系，
	// 此时插件路由返回空列表/明确失败，而不是 panic。
	Plugins *pluginengine.Registry
	// Workflows 对应 V2 16 条 `/api/v1/workflow/*` 工作流管理与执行链路。
	Workflows WorkflowService
	// SearchSubscriptionByID 在后台执行单条订阅的精准搜索与下载提交（对齐 V2 `GET /subscribe/search/{id}`）。
	SearchSubscriptionByID func(ctx context.Context, username string, id int64) error
	// PublishEvent 将 HTTP 边界产生的业务事件广播到事件总线（驱动工作流与插件）。
	PublishEvent func(eventType, username string, payload map[string]any)
	// ReloadMediaParser 在保存自定义识别词/制作组/占位符后刷新全局标题解析器快照。
	ReloadMediaParser func(context.Context) error
	// Restart 触发进程内优雅排空重启（HTTP 响应刷出后有序停止 HTTP/River/监控/连接池并重新加载启动）。
	Restart func() error
	// LoginThrottle 为密码登录提供进程内防爆破限流（未注入时 NewRouter 自动创建实例）。
	LoginThrottle *LoginThrottle
}

// ScheduleInfo 对应 V2 `schemas.ScheduleInfo`（仪表盘后台服务列表项）。
type ScheduleInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Status   string `json:"status"`
	NextRun  string `json:"next_run"`
}

// ScheduleLister 返回当前所有已注册的周期后台任务投影。
type ScheduleLister interface {
	ListSchedules(context.Context) []ScheduleInfo
}

// LogReader 是 Web 端实时日志查看与下载消费的内存日志缓冲契约。
type LogReader interface {
	Tail(n int) []string
	All() []string
	Subscribe(bufSize int) (<-chan string, func())
}

// SchedulerRunner 按 V2 的 jobid 立即触发一次后台服务；未注册的 jobid 返回 false。
type SchedulerRunner interface {
	RunScheduler(context.Context, string) (bool, error)
}

// SubscriptionHistoryStore 是 HTTP 历史接口消费的最小完成记录契约。
type SubscriptionHistoryStore interface {
	ListCompletedSubscriptionsByType(context.Context, string, bool, string, int, int) ([]database.Subscription, error)
	DeleteCompletedSubscription(context.Context, int64, string, bool) (bool, error)
}

// NewRouter 构建 V2 兼容 API、监控端点和静态前端路由。
func NewRouter(deps Dependencies) http.Handler {
	if deps.TransferTracker == nil {
		deps.TransferTracker = NewTransferTracker()
	}
	if deps.PasskeyChallenges == nil {
		deps.PasskeyChallenges = NewPasskeyChallengeStore()
	}
	if deps.Wallpapers == nil {
		deps.Wallpapers = NewWallpaperCache()
	}
	if deps.SystemMessages == nil {
		deps.SystemMessages = NewSystemMessageHub()
	}
	if deps.SSO == nil {
		deps.SSO = NewSSOService()
	}
	if deps.LoginThrottle == nil {
		deps.LoginThrottle = NewLoginThrottle()
	}
	registerer := prometheus.NewRegistry()
	registerer.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	registerPostgresPoolMetrics(registerer, deps.DB)
	m := newMetrics(registerer)
	router := chi.NewRouter()
	router.Use(captureDirectRemoteAddr)
	router.Use(warnUntrustedForwardedProxy(deps.Config.TrustedProxies, deps.Logger))
	router.Use(middleware.RealIP)
	router.Use(requestContext)
	router.Use(recoverer(deps.Logger, deps.PublishEvent))
	router.Use(limitBody(deps.Config.MaxRequestBody))
	router.Use(observe(m))

	router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": backendVersion()})
	})
	router.Get("/readyz", deps.ready)
	router.Get("/ui/switch", deps.handleUISwitch)
	router.Handle("/metrics", promhttp.HandlerFor(registerer, promhttp.HandlerOpts{}))

	debugRouter := chi.NewRouter()
	debugRouter.Use(deps.authenticate, deps.requireAdmin)
	debugRouter.HandleFunc("/", pprof.Index)
	debugRouter.HandleFunc("/cmdline", pprof.Cmdline)
	debugRouter.HandleFunc("/profile", pprof.Profile)
	debugRouter.HandleFunc("/symbol", pprof.Symbol)
	debugRouter.HandleFunc("/trace", pprof.Trace)
	debugRouter.Handle("/allocs", pprof.Handler("allocs"))
	debugRouter.Handle("/goroutine", pprof.Handler("goroutine"))
	debugRouter.Handle("/heap", pprof.Handler("heap"))
	debugRouter.Handle("/mutex", pprof.Handler("mutex"))
	debugRouter.Handle("/threadcreate", pprof.Handler("threadcreate"))
	router.Mount("/debug/pprof", debugRouter)

	router.Mount("/api/v1", deps.v1Router())
	router.Mount("/api/v2", deps.v2Router())
	router.Mount("/api/v3", deps.servarrRouter())
	router.Mount("/cookiecloud", deps.cookieCloudRouter())
	router.NotFound(dualNotFoundHandler(deps.Config.FrontendDir, deps.Config.LegacyFrontendDir, deps.Config.UIDefault).ServeHTTP)
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			writeError(w, http.StatusMethodNotAllowed, "请求方法不受支持")
			return
		}
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	return router
}

func (d Dependencies) v1Router() http.Handler {
	router := chi.NewRouter()
	router.Use(middleware.StripSlashes)
	router.Post("/login/access-token", d.login)
	router.Get("/login/wallpaper", d.loginWallpaper)
	router.Get("/login/wallpapers", d.loginWallpapersV1)
	router.Get("/auth/providers", d.listAuthProvidersV1)
	router.Post("/auth/exchange", d.authExchangeV1)
	router.Get("/auth/sso/remoteEntry.js", d.ssoRemoteEntryJS)
	router.Get("/auth/sso/{provider_id}/authorize", d.ssoAuthorize)
	router.Get("/auth/sso/{provider_id}/callback", d.ssoCallback)
	router.Get("/system/ui", d.handleSystemUI)
	d.registerPublicCompatibility(router)
	router.With(d.authenticateResource).Get("/search/title/stream", d.searchTitleStream)
	router.With(d.authenticateResource).Get("/search/media/{mediaid}/stream", d.searchMediaStream)
	router.With(d.authenticateResource).Get("/resource/download/{siteid}/{resourceid}", d.resolveResourceDownload)

	router.Group(func(protected chi.Router) {
		protected.Use(d.authenticate)
		d.registerProtected(protected)
	})
	registerAPIFallback(router)
	return router
}

func (d Dependencies) v2Router() http.Handler {
	router := chi.NewRouter()
	router.Use(middleware.StripSlashes)
	router.Post("/login/access-token", func(w http.ResponseWriter, r *http.Request) {
		capture := newCaptureWriter()
		d.login(capture, r)
		for key, values := range capture.header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		if capture.status >= http.StatusBadRequest {
			w.WriteHeader(capture.status)
			_, _ = w.Write(capture.body.Bytes())
			return
		}
		var token any
		if err := json.Unmarshal(capture.body.Bytes(), &token); err != nil {
			writeError(w, http.StatusInternalServerError, "登录响应编码失败")
			return
		}
		writeSuccess(w, token)
	})
	router.Get("/login/wallpaper", d.loginWallpaper)
	router.Get("/login/wallpapers", d.loginWallpapersV2)
	router.Get("/auth/providers", d.listAuthProvidersV2)
	router.Post("/auth/exchange", d.authExchangeV2)
	router.Get("/auth/sso/remoteEntry.js", d.ssoRemoteEntryJS)
	router.Get("/auth/sso/{provider_id}/authorize", d.ssoAuthorize)
	router.Get("/auth/sso/{provider_id}/callback", d.ssoCallback)
	router.Get("/system/ui", d.handleSystemUI)
	d.registerPublicCompatibility(router)
	router.With(d.authenticateResource).Get("/search/title/stream", d.searchTitleStream)
	router.With(d.authenticateResource).Get("/search/media/{mediaid}/stream", d.searchMediaStream)
	router.With(d.authenticateResource).Get("/resource/download/{siteid}/{resourceid}", d.resolveResourceDownload)
	router.Group(func(protected chi.Router) {
		protected.Use(d.authenticate)
		d.registerProtected(protected)
	})
	registerAPIFallback(router)
	return router
}

func (d Dependencies) registerProtected(router chi.Router) {
	d.registerProtectedCompatibility(router)
	router.With(d.requireActiveUser).Get("/user/current", d.currentUser)
	router.With(d.requireAdmin).Get("/user", d.listUsersV2)
	router.With(d.requireAdmin).Get("/user/", d.listUsersV2)
	router.With(d.requireAdmin).Post("/user", d.createUserV2)
	router.With(d.requireAdmin).Post("/user/", d.createUserV2)
	router.With(d.requireAdmin).Put("/user", d.updateUserV2)
	router.With(d.requireAdmin).Put("/user/", d.updateUserV2)
	router.With(d.requireAdmin).Put("/user/{username}", d.updateUserV2)
	router.With(d.requireAdmin).Delete("/user/id/{user_id}", d.deleteUserByID)
	router.With(d.requireAdmin).Delete("/user/name/{user_name}", d.deleteUserByName)
	router.With(d.requireActiveUser).Get("/user/{username}", d.getUserV2)
	router.With(d.requireActiveUser).Post("/user/avatar/{user_id}", d.uploadUserAvatar)
	router.With(d.requireActiveUser).Get("/system/ping", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      nil,
			"message_i18n": nil,
			"data":         map[string]any{},
		})
	})
	router.With(d.requireAdmin).Get("/system/doctor", d.systemDoctor)
	router.With(d.requireAdmin).Get("/monitor/runtime", d.monitorRuntime)
	commandRegistry := newCommandRegistry(d)
	router.Get("/command", d.listCommands(commandRegistry))
	router.Get("/command/", d.listCommands(commandRegistry))
	router.Get("/command/list", d.listCommands(commandRegistry))
	router.Post("/command", d.executeCommand(commandRegistry))
	router.Post("/command/", d.executeCommand(commandRegistry))
	router.Post("/command/{name}", d.executeCommandName(commandRegistry))
	router.With(d.requireSystemEnvSuperuser).Get("/system/env", d.systemEnv)
	router.With(d.requireSystemEnvSuperuser).Post("/system/env", d.setSystemEnv)
	router.With(d.requireAdmin).Get("/system/setting/{key}", d.getSetting)
	router.With(d.requireAdmin).Post("/system/setting/{key}", d.setSetting)
	router.With(d.requireAdmin).Put("/system/setting/{key}", d.setSetting)
	router.With(d.requireAdmin).Get("/plugin", d.listPlugins)
	router.With(d.requireAdmin).Get("/plugin/", d.listPlugins)
	router.With(d.requireAdmin).Get("/plugin/installed", d.listInstalledPlugins)
	mountWorkflowRoutes(router, d)
	router.With(d.requireWorkflowManage).Get("/workflow", d.listWorkflows)
	router.With(d.requireWorkflowManage).Post("/workflow", d.createWorkflow)
	router.Get("/llm/models", func(w http.ResponseWriter, _ *http.Request) { writeSuccess(w, []any{}) })
	router.Get("/llm/providers", func(w http.ResponseWriter, _ *http.Request) { writeSuccess(w, []any{}) })
	router.Get("/download/clients", d.downloadClients)
	router.Get("/download/paths", d.downloadPaths)
	router.Get("/download", d.listDownloads)
	router.Get("/download/", d.listDownloads)
	router.With(d.requireActiveUser).Get("/dashboard/today", d.dashboardToday)
	router.With(d.requireActiveUser).Post("/download", d.submitDownload)
	router.With(d.requireActiveUser).Post("/download/", d.submitDownload)
	router.With(d.requireActiveUser).Post("/download/add", d.submitDownload)
	router.With(d.requireActiveUser).Post("/download/manual", d.addManualDownload)
	router.With(d.requireAdmin).Post("/download/clients/test", d.testDownloaderClient)
	router.With(d.requireAdmin).Post("/mediaserver/clients/test", d.testMediaServerClient)
	router.With(d.requireAdmin).Post("/storage/test/{name}", d.testStorageConfig)
	router.With(d.requireAdmin).Get("/storage/rclone/remotes", d.listRcloneRemotes)
	router.With(d.requireAdmin).Post("/notification/test", d.testTelegramNotification)
	router.With(d.requireActiveUser).Post("/system/ruletest/batch", d.ruleTestBatch)
	router.With(d.requireActiveUser).Post("/media/recognize/preview", d.mediaRecognizePreview)
	router.With(d.requireActiveUser).Post("/storage/list_enriched", d.storageListEnriched)
	router.With(d.requireAdmin).Get("/dashboard/metrics/history", d.dashboardMetricsHistory)
	router.With(d.requireAdmin).Post("/plugin/{plugin_id}/state", d.setPluginState)
	router.With(d.requireAdmin).Get("/plugin/{plugin_id}/logs", d.listPluginLogs)
	router.With(d.requireWorkflowManage).Get("/workflow/{workflow_id}/runs", d.listWorkflowRuns)
	router.With(d.requireActiveUser).Put("/user/me", d.updateCurrentUserProfile)
	router.With(d.requireActiveUser).Post("/user/me/password", d.changeCurrentUserPassword)
	// V2 的任务控制入口：暂停 / 续传 / 删除，只对带 MoviePilot 标签的任务生效。
	router.Get("/download/start/{hashString}", d.startDownload)
	router.Get("/download/stop/{hashString}", d.stopDownload)
	router.Delete("/download/{hashString}", d.deleteDownload)
	router.Get("/mediaserver/clients", d.mediaServerClients)
	router.Get("/mediaserver/exists", d.mediaServerExists)
	router.With(d.requireActiveUser).Post("/mediaserver/exists_batch", d.mediaServerExistsBatch)
	router.Post("/mediaserver/exists_remote", d.mediaServerExistsRemote)
	router.Get("/mediaserver/latest", d.mediaServerLatest)
	router.Get("/mediaserver/library", d.mediaServerLibrary)
	router.Post("/mediaserver/notexists", d.mediaServerNotExists)
	router.Get("/mediaserver/playing", d.mediaServerPlaying)
	router.With(d.requireActiveUser).Get("/library/items", d.listLibraryItems)
	router.With(d.requireActiveUser).Get("/library/items/{media_key}", d.getLibraryItemDetail)
	router.With(d.requireActiveUser).Post("/media/rematch", d.mediaRematch)
	router.With(d.requireActiveUser).Get("/subscribe/calendar", d.subscribeCalendar)
	router.With(d.requireActiveUser).Get("/site/{siteid}/checks", d.listSiteChecks)
	router.With(d.requireActiveUser).Get("/resource/files/{siteid}/{resourceid}", d.resourceTorrentFiles)
	router.Get("/search/last", d.lastSearch)
	router.Get("/search/last/context", d.lastSearchContext)
	router.Get("/search/title", d.searchTitle)
	router.Get("/search/media/{mediaid}", d.searchMedia)
	d.registerSiteCompatibility(router)
	router.With(d.requireManage).Get("/site", d.listSites)
	router.With(d.requireManage).Get("/site/", d.listSites)
	router.With(d.requireManage).Get("/site/{siteid}", d.getSite)
	router.With(d.requireAdmin).Post("/site", d.createSite)
	router.With(d.requireAdmin).Post("/site/", d.createSite)
	router.With(d.requireAdmin).Put("/site", d.updateSite)
	router.With(d.requireAdmin).Put("/site/", d.updateSite)
	router.With(d.requireAdmin).Put("/site/{siteid}", d.updateSite)
	router.With(d.requireAdmin).Delete("/site/{siteid}", d.deleteSite)
	router.Get("/media/recognize", d.recognizeMedia)
	router.With(d.requireActiveUser).Get("/media/category/config", d.getCategoryConfig)
	router.With(d.requireAdmin).Post("/media/category/config", d.saveCategoryConfig)
	router.Get("/media/category", d.listMediaCategories)
	router.Get("/media/search", d.mediaSearch)
	router.Get("/media/recognize_file", d.mediaRecognizeFile)
	router.Get("/media/seasons", d.mediaSeasons)
	router.Get("/media/groups/{tmdbid}", d.mediaGroups)
	router.Get("/media/group/seasons/{episode_group}", d.mediaGroupSeasons)
	router.Get("/media/{mediaid}", d.mediaDetail)
	router.With(d.requireActiveUser).Get("/subscribe/", d.listSubscriptions)
	router.With(d.requireActiveUser).Get("/subscribe", d.listSubscriptions)
	router.With(d.requireActiveUser).Get("/subscribe/history/{mtype}", d.listSubscriptionHistory)
	router.With(d.requireActiveUser).Get("/subscribe/media/{mediaid}", d.subscriptionByMedia)
	router.With(d.requireActiveUser).Get("/subscribe/user/{username}", d.listUserSubscriptions)
	router.With(d.requireActiveUser).Post("/subscribe/", d.createSubscription)
	router.With(d.requireActiveUser).Post("/subscribe", d.createSubscription)
	router.With(d.requireActiveUser).Put("/subscribe/", d.updateSubscription)
	router.With(d.requireActiveUser).Put("/subscribe", d.updateSubscription)
	router.With(d.requireActiveUser).Get("/subscribe/reset/{subid}", d.resetSubscription)
	router.With(d.requireActiveUser).Put("/subscribe/status/{subid}", d.updateSubscriptionStatus)
	router.With(d.requireActiveUser).Delete("/subscribe/history/{history_id}", d.deleteSubscriptionHistory)
	router.With(d.requireActiveUser).Delete("/subscribe/media/{mediaid}", d.deleteSubscriptionByMedia)
	router.With(d.requireActiveUser).Delete("/subscribe/{subid}", d.deleteSubscription)
	router.With(d.requireActiveUser).Get("/subscribe/{subscribe_id}", d.getSubscription)
}

func (d Dependencies) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, "登录参数无效")
			return
		}
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	throttleKey := BuildLoginThrottleKey(d.throttleClientHost(r), username)
	if retryAfter := d.LoginThrottle.RetryAfter(throttleKey); retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后重试")
		return
	}
	user, err := d.Auth.Authenticate(r.Context(), username, password)
	if err != nil {
		auxUser, auxOK := d.authenticateAuxiliary(r.Context(), username, password)
		if !auxOK {
			d.LoginThrottle.RecordFailure(throttleKey)
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		user = auxUser
	}
	if meta := d.loadUserProfileMeta(r.Context(), user.ID); meta.IsActive != nil && !*meta.IsActive {
		d.LoginThrottle.RecordFailure(throttleKey)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	mfaRec, mfaFound, mfaErr := d.getMFARecord(r, user.Username)
	if mfaErr != nil {
		writeError(w, http.StatusInternalServerError, "校验二次验证状态失败")
		return
	}
	if mfaFound && mfaRec.Enabled {
		if strings.TrimSpace(mfaRec.Secret) == "" {
			writeError(w, http.StatusUnauthorized, "二次验证配置异常")
			return
		}
		otpPassword := strings.TrimSpace(r.FormValue("otp_password"))
		if otpPassword == "" {
			otpPassword = strings.TrimSpace(r.FormValue("mfa_code"))
		}
		if otpPassword == "" {
			// 密码校验已通过，MFA 挑战不计为失败尝试。
			w.Header().Set("X-MFA-Required", "true")
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"detail":      "需要二次验证",
				"mfa_methods": []string{"otp"},
			})
			return
		}
		matchedCounter, valid := mfaValidateCodeCounter(mfaRec.Secret, otpPassword, time.Now())
		if !valid || (mfaRec.LastUsedCounter > 0 && matchedCounter <= mfaRec.LastUsedCounter) {
			d.LoginThrottle.RecordFailure(throttleKey)
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		mfaRec.LastUsedCounter = matchedCounter
		if err := d.setMFARecord(r, user.Username, mfaRec); err != nil {
			writeError(w, http.StatusInternalServerError, "更新二次验证状态失败")
			return
		}
	}
	d.LoginThrottle.RecordSuccess(throttleKey)
	token, err := d.Auth.AccessToken(user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成访问令牌失败")
		return
	}
	resourceToken, err := d.Auth.ResourceToken(user, resourceTokenLifetime)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成资源令牌失败")
		return
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: resourceCookieName, Value: resourceToken, Path: "/", HttpOnly: true,
		Secure: secure, SameSite: http.SameSiteLaxMode,
	})
	level := d.resolveUserAuthLevel(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token, "token_type": "bearer", "super_user": user.SuperUser,
		"user_id": user.ID, "user_name": user.Username, "avatar": user.Avatar,
		"level": level, "permissions": user.Permissions, "wizard": false,
	})
}

func (d Dependencies) currentUser(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		writeError(w, http.StatusForbidden, "token校验不通过")
		return
	}
	user, err := d.Store.UserByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "用户不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用户失败")
		return
	}
	writeJSON(w, http.StatusOK, d.projectUserV2(r, user))
}

const userProfileMetaKeyPrefix = "user-profile:v1:"

type userProfileMeta struct {
	Email    string         `json:"email"`
	Nickname string         `json:"nickname"`
	IsActive *bool          `json:"is_active,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
}

func defaultUserSettingsMap() map[string]any {
	return map[string]any{
		"nickname":             "",
		"wechat_userid":        nil,
		"wechatclawbot_userid": nil,
		"feishu_openid":        nil,
		"telegram_userid":      nil,
		"slack_userid":         nil,
		"discord_userid":       nil,
		"vocechat_userid":      nil,
		"synologychat_userid":  nil,
		"douban_userid":        nil,
	}
}

func (d Dependencies) loadUserProfileMetaChecked(ctx context.Context, userID int64) (userProfileMeta, error) {
	var meta userProfileMeta
	if userID <= 0 {
		return meta, nil
	}
	store := d.userConfigStore()
	if store == nil {
		return meta, nil
	}
	_, err := store.GetSetting(ctx, userProfileMetaKeyPrefix+strconv.FormatInt(userID, 10), &meta)
	if err != nil {
		return userProfileMeta{}, err
	}
	return meta, nil
}

func (d Dependencies) loadUserProfileMeta(ctx context.Context, userID int64) userProfileMeta {
	meta, _ := d.loadUserProfileMetaChecked(ctx, userID)
	return meta
}

func (d Dependencies) saveUserProfileMeta(ctx context.Context, userID int64, meta userProfileMeta) {
	if userID <= 0 {
		return
	}
	store := d.userConfigStore()
	if store == nil {
		return
	}
	_ = store.SetSetting(ctx, userProfileMetaKeyPrefix+strconv.FormatInt(userID, 10), meta, false)
}

func (d Dependencies) projectUserV2(r *http.Request, user auth.User) map[string]any {
	meta := d.loadUserProfileMeta(r.Context(), user.ID)
	isActive := true
	if meta.IsActive != nil {
		isActive = *meta.IsActive
	}
	settings := defaultUserSettingsMap()
	for k, v := range meta.Settings {
		settings[k] = v
	}
	nickname := strings.TrimSpace(meta.Nickname)
	if nickname == "" {
		if rawNick, ok := settings["nickname"].(string); ok {
			nickname = strings.TrimSpace(rawNick)
		}
	}
	settings["nickname"] = nickname

	permissions := user.Permissions
	if permissions == nil {
		permissions = map[string]any{}
	}
	isOTP := false
	if record, found, err := d.getMFARecord(r, user.Username); err == nil && found && record.Enabled {
		isOTP = true
	}
	var email any
	if trimmedEmail := strings.TrimSpace(meta.Email); trimmedEmail != "" {
		email = trimmedEmail
	}
	return map[string]any{
		"id":           user.ID,
		"name":         user.Username,
		"email":        email,
		"is_active":    isActive,
		"is_superuser": user.SuperUser,
		"avatar":       user.Avatar,
		"is_otp":       isOTP,
		"permissions":  permissions,
		"settings":     settings,
	}
}

func (d Dependencies) listUsersV2(w http.ResponseWriter, r *http.Request) {
	users, err := d.Store.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用户失败")
		return
	}
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, d.projectUserV2(r, u))
	}
	writeJSON(w, http.StatusOK, out)
}

func (d Dependencies) getUserV2(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "username"))
	caller, ok := d.authorizedUser(r)
	if !ok || (!caller.SuperUser && !strings.EqualFold(caller.Username, name)) {
		writeError(w, http.StatusBadRequest, "用户权限不足")
		return
	}
	user, err := d.Store.UserByName(r.Context(), name)
	if err != nil {
		writeError(w, http.StatusNotFound, "用户不存在")
		return
	}
	writeJSON(w, http.StatusOK, d.projectUserV2(r, user))
}

type userV2WriteRequest struct {
	ID             int64
	Name           string
	Password       string
	Email          *string
	Nickname       *string
	Avatar         *string
	IsActive       *bool
	IsSuperUser    *bool
	Permissions    map[string]any
	PermissionsSet bool
	Settings       map[string]any
	SettingsSet    bool
}

func decodeUserV2WriteRequest(r *http.Request, maxBytes int64) (userV2WriteRequest, error) {
	var out userV2WriteRequest
	if r == nil || r.Body == nil {
		return out, errors.New("缺少请求体")
	}
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	var raw map[string]json.RawMessage
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxBytes))
	if err := decoder.Decode(&raw); err != nil || raw == nil {
		return out, errors.New("参数错误")
	}
	if v, ok := raw["id"]; ok {
		parsed, err := parseFlexOptionalInt64(v)
		if err != nil {
			return out, err
		}
		if parsed != nil {
			out.ID = *parsed
		}
	}
	if v, ok := raw["name"]; ok {
		s, err := parseFlexString(v)
		if err != nil {
			return out, err
		}
		out.Name = s
	}
	if v, ok := raw["password"]; ok {
		s, err := parseFlexString(v)
		if err != nil {
			return out, err
		}
		out.Password = s
	}
	if v, ok := raw["email"]; ok {
		s, err := parseFlexOptionalString(v)
		if err != nil {
			return out, err
		}
		if s == nil {
			empty := ""
			out.Email = &empty
		} else {
			out.Email = s
		}
	}
	if v, ok := raw["nickname"]; ok {
		s, err := parseFlexOptionalString(v)
		if err != nil {
			return out, err
		}
		if s == nil {
			empty := ""
			out.Nickname = &empty
		} else {
			out.Nickname = s
		}
	}
	if v, ok := raw["avatar"]; ok {
		s, err := parseFlexOptionalString(v)
		if err != nil {
			return out, err
		}
		out.Avatar = s
	}
	if v, ok := raw["is_active"]; ok {
		b, err := parseFlexOptionalBool(v)
		if err != nil {
			return out, err
		}
		out.IsActive = b
	}
	if v, ok := raw["is_superuser"]; ok {
		b, err := parseFlexOptionalBool(v)
		if err != nil {
			return out, err
		}
		out.IsSuperUser = b
	}
	if v, ok := raw["permissions"]; ok {
		m, err := parseFlexObjectMap(v)
		if err != nil {
			return out, err
		}
		out.Permissions = m
		out.PermissionsSet = true
	}
	if v, ok := raw["settings"]; ok {
		m, err := parseFlexObjectMap(v)
		if err != nil {
			return out, err
		}
		out.Settings = m
		out.SettingsSet = true
	}
	return out, nil
}

func (d Dependencies) createUserV2(w http.ResponseWriter, r *http.Request) {
	request, err := decodeUserV2WriteRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户名不能为空"})
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "创建用户失败"})
		return
	}
	if _, err := d.Store.UserByName(r.Context(), name); err == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户已存在"})
		return
	}
	if !validUserPassword(request.Password) {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: userPasswordRule})
		return
	}
	hash, err := auth.HashPassword(request.Password)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "密码处理失败"})
		return
	}
	superUser := false
	if request.IsSuperUser != nil {
		superUser = *request.IsSuperUser
	}
	created, err := d.Store.CreateUser(r.Context(), name, hash, superUser, request.Permissions)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "创建用户失败"})
		return
	}
	if request.Avatar != nil && strings.TrimSpace(*request.Avatar) != "" && len(*request.Avatar) <= avatarMaxBytes*2 {
		_ = d.Store.UpdateUserAvatar(r.Context(), created.ID, strings.TrimSpace(*request.Avatar))
	}
	isActive := true
	if request.IsActive != nil {
		isActive = *request.IsActive
	}
	meta := userProfileMeta{
		IsActive: &isActive,
		Settings: request.Settings,
	}
	if request.Email != nil {
		meta.Email = strings.TrimSpace(*request.Email)
	}
	if request.Nickname != nil {
		meta.Nickname = strings.TrimSpace(*request.Nickname)
	} else if rawNick, ok := request.Settings["nickname"].(string); ok {
		meta.Nickname = strings.TrimSpace(rawNick)
	}
	d.saveUserProfileMeta(r.Context(), created.ID, meta)
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) updateUserV2(w http.ResponseWriter, r *http.Request) {
	request, err := decodeUserV2WriteRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
		return
	}
	targetID := request.ID
	routeParam := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if routeParam == "" {
		routeParam = strings.TrimSpace(chi.URLParam(r, "username"))
	}
	if routeParam != "" {
		parsedRouteID, parseErr := strconv.ParseInt(routeParam, 10, 64)
		if (parseErr != nil || parsedRouteID <= 0) && d.Store != nil {
			if byName, lookupErr := d.Store.UserByName(r.Context(), routeParam); lookupErr == nil && byName.ID > 0 {
				parsedRouteID = byName.ID
				parseErr = nil
			}
		}
		if parseErr != nil || parsedRouteID <= 0 {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户ID无效"})
			return
		}
		if targetID > 0 && targetID != parsedRouteID {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "参数错误"})
			return
		}
		targetID = parsedRouteID
	}
	caller, hasCaller := d.authorizedUser(r)
	if targetID <= 0 && hasCaller && request.Name != "" && strings.EqualFold(caller.Username, strings.TrimSpace(request.Name)) {
		targetID = caller.ID
	}
	if targetID <= 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户ID不能为空"})
		return
	}
	if !hasCaller || (!caller.SuperUser && caller.ID != targetID) {
		writeError(w, http.StatusBadRequest, "用户权限不足")
		return
	}
	if d.Store == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "更新用户失败"})
		return
	}
	current, err := d.Store.UserByID(r.Context(), targetID)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户不存在"})
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		name = current.Username
	}
	if name != current.Username {
		if _, err := d.Store.UserByName(r.Context(), name); err == nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "用户已存在"})
			return
		}
	}
	hash := ""
	if strings.TrimSpace(request.Password) != "" {
		if !validUserPassword(request.Password) {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: userPasswordRule})
			return
		}
		hash, err = auth.HashPassword(request.Password)
		if err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "密码处理失败"})
			return
		}
	}
	superUser := current.SuperUser
	permissions := current.Permissions
	if caller.SuperUser {
		if request.IsSuperUser != nil {
			superUser = *request.IsSuperUser
		}
		if current.SuperUser && !superUser {
			if count, countErr := d.Store.CountSuperUsers(r.Context()); countErr == nil && count <= 1 {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "不能取消最后一个超级管理员权限"})
				return
			}
		}
		if request.PermissionsSet && request.Permissions != nil {
			permissions = request.Permissions
		}
	}
	if _, err := d.Store.UpdateUser(r.Context(), targetID, name, hash, superUser, permissions); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "更新用户失败"})
		return
	}
	if request.Avatar != nil && len(*request.Avatar) <= avatarMaxBytes*2 {
		_ = d.Store.UpdateUserAvatar(r.Context(), targetID, strings.TrimSpace(*request.Avatar))
	}
	meta := d.loadUserProfileMeta(r.Context(), targetID)
	if request.Email != nil {
		meta.Email = strings.TrimSpace(*request.Email)
	}
	if request.SettingsSet && request.Settings != nil {
		if meta.Settings == nil {
			meta.Settings = make(map[string]any, len(request.Settings))
		}
		for k, v := range request.Settings {
			meta.Settings[k] = v
		}
	}
	if request.Nickname != nil {
		meta.Nickname = strings.TrimSpace(*request.Nickname)
		if meta.Settings == nil {
			meta.Settings = map[string]any{}
		}
		meta.Settings["nickname"] = meta.Nickname
	} else if request.SettingsSet && request.Settings != nil {
		if rawNick, ok := request.Settings["nickname"].(string); ok {
			meta.Nickname = strings.TrimSpace(rawNick)
		}
	}
	if caller.SuperUser && request.IsActive != nil {
		if !(current.SuperUser && caller.ID == current.ID && !*request.IsActive) {
			active := *request.IsActive
			meta.IsActive = &active
		}
	}
	d.saveUserProfileMeta(r.Context(), targetID, meta)
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) systemGlobal(w http.ResponseWriter, r *http.Request) {
	tmdbImageDomain := strings.TrimSpace(d.Config.TMDBImageDomain)
	if tmdbImageDomain == "" {
		tmdbImageDomain = "image.tmdb.org"
	}
	recognizeSource := "themoviedb"
	if d.EnvironmentSettings != nil {
		if snap := d.EnvironmentSettings.Snapshot(); snap != nil {
			if rawSource, ok := snap["RECOGNIZE_SOURCE"].(string); ok && strings.TrimSpace(rawSource) != "" {
				recognizeSource = strings.TrimSpace(rawSource)
			}
			if rawDomain, ok := snap["TMDB_IMAGE_DOMAIN"].(string); ok && strings.TrimSpace(rawDomain) != "" {
				tmdbImageDomain = strings.TrimSpace(rawDomain)
			}
		}
	}
	advancedMode := true
	globalImageCache := false
	if d.Store != nil {
		var savedAdv any
		if found, err := d.Store.GetSetting(r.Context(), "ADVANCED_MODE", &savedAdv); err == nil && found {
			if b, ok := flexAnyToBool(savedAdv); ok {
				advancedMode = b
			}
		}
		var savedImgCache any
		if found, err := d.Store.GetSetting(r.Context(), "GLOBAL_IMAGE_CACHE", &savedImgCache); err == nil && found {
			if b, ok := flexAnyToBool(savedImgCache); ok {
				globalImageCache = b
			}
		}
	}
	writeSuccess(w, map[string]any{
		"APP_VERSION":        backendVersion(),
		"BACKEND_VERSION":    backendVersion(),
		"FRONTEND_VERSION":   frontendVersion,
		"PROJECT_NAME":       "MoviePilot",
		"ENV":                d.Config.Environment,
		"TMDB_IMAGE_DOMAIN":  tmdbImageDomain,
		"RECOGNIZE_SOURCE":   recognizeSource,
		"GLOBAL_IMAGE_CACHE": globalImageCache,
		"ADVANCED_MODE":      advancedMode,
	})
}

func (d Dependencies) getSetting(w http.ResponseWriter, r *http.Request) {
	if chi.URLParam(r, "key") == notificationSettingsKey {
		d.getNotificationSettings(w, r)
		return
	}
	if chi.URLParam(r, "key") == database.DownloadersSettingKey {
		d.getDownloadersSetting(w, r)
		return
	}
	if chi.URLParam(r, "key") == database.MediaServersSettingKey {
		d.getMediaServersSetting(w, r)
		return
	}
	key := chi.URLParam(r, "key")
	settingStore := d.userConfigStore()
	if settingStore == nil {
		writeError(w, http.StatusInternalServerError, "读取系统设置失败")
		return
	}
	var value any
	found, err := settingStore.GetSetting(r.Context(), key, &value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取系统设置失败")
		return
	}
	if !found || value == nil {
		value = defaultUnsetSystemSettingValue(key, d.Storage != nil)
	}
	value = d.normalizeLoadedSettingValue(key, value, found)
	if key == "Storages" && value == nil && d.Storage != nil {
		value = defaultStoragesSettingValue()
	}
	if key == "IndexerSites" && !found {
		if ids := d.defaultIndexerSiteIDs(r.Context()); len(ids) > 0 {
			value = ids
		}
	}
	writeSuccess(w, map[string]any{"value": value})
}

func defaultUnsetSystemSettingValue(key string, hasStorage bool) any {
	switch key {
	case "Storages":
		if hasStorage {
			return defaultStoragesSettingValue()
		}
		return []any{}
	case "SEARCH_SOURCE":
		return "themoviedb"
	case "TorrentsPriority":
		return []string{"seeder"}
	case "SearchFilterRuleGroups",
		"SubscribeFilterRuleGroups",
		"BestVersionFilterRuleGroups",
		"UserFilterRuleGroups",
		"CustomFilterRules",
		"RssSites",
		"IndexerSites",
		"Directories",
		"CustomIdentifiers",
		"CustomReleaseGroups",
		"Customization",
		"TransferExcludeWords",
		"EpisodeFormatRuleTable":
		return []any{}
	case "NotificationTemplates":
		return map[string]any{}
	default:
		return nil
	}
}

func isRawStringSettingFallback(r *http.Request, key string) bool {
	switch key {
	case "SEARCH_SOURCE", "UserCustomCSS", "PLUGIN_MARKET", "SetupWizardState",
		database.TMDBAPIKeySettingKey, database.TMDBAPIDomainSettingKey, database.ProxyHostSettingKey:
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "application/x-www-form-urlencoded")
}

func (d Dependencies) setSetting(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if key == notificationSettingsKey {
		d.setNotificationSettings(w, r)
		return
	}
	if key == database.DownloadersSettingKey {
		d.setDownloadersSetting(w, r)
		return
	}
	if key == database.MediaServersSettingKey {
		d.setMediaServersSetting(w, r)
		return
	}
	maxBytes := d.Config.MaxRequestBody
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	var rawBody []byte
	if r.Body != nil {
		var readErr error
		rawBody, readErr = io.ReadAll(io.LimitReader(r.Body, maxBytes))
		if readErr != nil {
			writeError(w, http.StatusBadRequest, "设置值必须是有效 JSON")
			return
		}
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var value any
	switch {
	case strings.HasPrefix(ct, "text/plain"):
		value = string(rawBody)
	case len(bytes.TrimSpace(rawBody)) == 0:
		value = nil
	default:
		decoder := json.NewDecoder(bytes.NewReader(rawBody))
		decoder.UseNumber()
		err := decoder.Decode(&value)
		if err == nil {
			var trailing any
			if trailErr := decoder.Decode(&trailing); !errors.Is(trailErr, io.EOF) {
				err = trailErr
			}
		}
		if err != nil {
			if isRawStringSettingFallback(r, key) {
				value = string(rawBody)
			} else {
				writeError(w, http.StatusBadRequest, "设置值必须是有效 JSON")
				return
			}
		} else if key == "SetupWizardState" {
			if num, ok := value.(json.Number); ok {
				value = num.String()
			}
		}
	}
	value = sanitizeLineListSettingValue(key, value)
	settingStore := d.userConfigStore()
	if settingStore == nil {
		writeError(w, http.StatusInternalServerError, "保存系统设置失败")
		return
	}
	if err := settingStore.SetSetting(r.Context(), key, value, false); err != nil {
		writeError(w, http.StatusInternalServerError, "保存系统设置失败")
		return
	}
	if d.PublishEvent != nil {
		claims, _ := claimsFromContext(r.Context())
		d.PublishEvent("config.updated", claims.Username, map[string]any{"key": key, "value": value})
	}
	if (key == "CustomIdentifiers" || key == "CustomReleaseGroups" || key == "Customization") && d.ReloadMediaParser != nil {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notificationReloadLimit)
		if err := d.ReloadMediaParser(reloadCtx); err != nil && d.Logger != nil {
			d.Logger.Warn("自定义识别词解析器热加载失败", "key", key, "error", err)
		}
		cancel()
	}
	if chi.URLParam(r, "key") == database.NotificationTemplatesSettingKey && d.ReloadNotificationTemplates != nil {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notificationReloadLimit)
		if err := d.ReloadNotificationTemplates(reloadCtx); err != nil && d.Logger != nil {
			d.Logger.Warn("通知模板运行态重载失败，继续使用旧快照")
		}
		cancel()
	}
	if chi.URLParam(r, "key") == database.NotificationSendTimeSettingKey && d.ReloadNotificationSendTime != nil {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notificationReloadLimit)
		if err := d.ReloadNotificationSendTime(reloadCtx); err != nil && d.Logger != nil {
			d.Logger.Warn("通知发送时段运行态重载失败，继续使用旧快照")
		}
		cancel()
	}
	// V2 的 CONFIG_WATCH = {PROXY_HOST, TMDB_API_DOMAIN, TMDB_API_KEY, TMDB_LOCALE}：
	// 这几个键改完都要重建客户端，保存后立刻生效。
	if key := chi.URLParam(r, "key"); key == database.TMDBAPIKeySettingKey ||
		key == database.TMDBAPIDomainSettingKey || key == database.ProxyHostSettingKey {
		// V2 的 CONFIG_WATCH 在 TMDB 密钥/域名变化时重建客户端；保存后立刻热加载，
		// 用户不用重启就能看到海报、演职员和推荐列表。热加载失败不吞错：写日志提示需重启。
		if d.ReloadMetadata != nil {
			reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), notificationReloadLimit)
			err := d.ReloadMetadata(reloadCtx)
			cancel()
			if d.Logger != nil {
				if err != nil {
					d.Logger.Warn("媒体源设置已保存，但热加载失败，需重启后生效", "key", key, "error", err)
				} else {
					d.Logger.Info("媒体源设置已热加载", "key", key)
				}
			}
		}
	}
	writeSuccess(w, nil)
}

func (d Dependencies) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status := map[string]any{"database": false, "redis": false}
	if d.DB == nil || d.DB.Ping(ctx) != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "checks": status})
		return
	}
	status["database"] = true
	if d.Cache != nil && d.Cache.Ping(ctx) == nil {
		status["redis"] = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "checks": status})
}

func (d Dependencies) recognizeMedia(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	if title == "" {
		writeError(w, http.StatusBadRequest, "title不能为空")
		return
	}
	customWords := strings.Split(strings.TrimSpace(r.URL.Query().Get("custom_words")), "\n")
	if len(customWords) == 1 && customWords[0] == "" {
		customWords = nil
	}
	parsed := media.ParseWithSubtitle(title, r.URL.Query().Get("subtitle"), d.mediaParseOptions(r.Context(), customWords))
	var mediaInfo any
	matchSource := "unknown"
	candidateRecognized := false
	if d.Metadata != nil {
		item, found, err := d.identifyMedia(r.Context(), parsed, r.URL.Query().Get("source"), title)
		if err != nil {
			if d.Logger != nil {
				d.Logger.Warn("媒体元数据识别失败", "request_id", requestID(r.Context()), "error", err)
			}
		} else if found {
			mediaInfo = v2MediaInfo(item, parsed.BeginSeason)
			candidateRecognized = true
			if parsed.MediaID != "" {
				matchSource = metadataMatchSource(item.Source)
			} else {
				matchSource = "title"
			}
		}
	}
	if mediaInfo == nil {
		// 对齐 V2 `app/api/endpoints/media.py:118`：未识别到媒体信息时返回空 `schemas.Context()`。
		writeJSON(w, http.StatusOK, v2Context(nil, nil, "unknown", false))
		return
	}
	writeJSON(w, http.StatusOK, v2Context(
		v2MetaInfo(parsed, title, r.URL.Query().Get("subtitle")),
		mediaInfo,
		matchSource,
		candidateRecognized,
	))
}

type subscriptionRequest struct {
	Name            string   `json:"name"`
	Year            string   `json:"year"`
	Type            string   `json:"type"`
	TMDBID          int64    `json:"tmdbid"`
	DoubanID        string   `json:"doubanid"`
	BangumiID       int64    `json:"bangumiid"`
	AniListID       int64    `json:"anilistid"`
	MediaKey        string   `json:"mediaid"`
	MediaSource     string   `json:"media_source"`
	MediaID         string   `json:"media_id"`
	Season          *int     `json:"season"`
	TotalEpisode    int      `json:"total_episode"`
	StartEpisode    int      `json:"start_episode"`
	Keyword         string   `json:"keyword"`
	Filter          string   `json:"filter"`
	Include         string   `json:"include"`
	Exclude         string   `json:"exclude"`
	Quality         string   `json:"quality"`
	Resolution      string   `json:"resolution"`
	Effect          string   `json:"effect"`
	Sites           []int    `json:"sites"`
	Downloader      string   `json:"downloader"`
	SavePath        string   `json:"save_path"`
	BestVersion     int      `json:"best_version"`
	BestVersionFull int      `json:"best_version_full"`
	SearchIMDBID    int      `json:"search_imdbid"`
	CustomWords     string   `json:"custom_words"`
	MediaCategory   string   `json:"media_category"`
	FilterGroups    []string `json:"filter_groups"`
	EpisodeGroup    string   `json:"episode_group"`
	Poster          string   `json:"poster"`
	Backdrop        string   `json:"backdrop"`
	Description     string   `json:"description"`
	Vote            float64  `json:"vote"`
	VersionName     string   `json:"version_name"`
}

type subscriptionUpdateRequest struct {
	ID              *int64   `json:"id"`
	Name            *string  `json:"name"`
	Year            *string  `json:"year"`
	Type            *string  `json:"type"`
	Keyword         *string  `json:"keyword"`
	TMDBID          *int64   `json:"tmdbid"`
	DoubanID        *string  `json:"doubanid"`
	BangumiID       *int64   `json:"bangumiid"`
	AniListID       *int64   `json:"anilistid"`
	MediaKey        *string  `json:"mediaid"`
	MediaSource     *string  `json:"media_source"`
	MediaID         *string  `json:"media_id"`
	Season          *int     `json:"season"`
	Filter          *string  `json:"filter"`
	Include         *string  `json:"include"`
	Exclude         *string  `json:"exclude"`
	Quality         *string  `json:"quality"`
	Resolution      *string  `json:"resolution"`
	Effect          *string  `json:"effect"`
	TotalEpisode    *int     `json:"total_episode"`
	StartEpisode    *int     `json:"start_episode"`
	Sites           []int    `json:"sites"`
	Downloader      *string  `json:"downloader"`
	BestVersion     *int     `json:"best_version"`
	BestVersionFull *int     `json:"best_version_full"`
	SavePath        *string  `json:"save_path"`
	SearchIMDBID    *int     `json:"search_imdbid"`
	CustomWords     *string  `json:"custom_words"`
	MediaCategory   *string  `json:"media_category"`
	FilterGroups    []string `json:"filter_groups"`
	EpisodeGroup    *string  `json:"episode_group"`
	VersionName     *string  `json:"version_name"`
	presentKeys     map[string]struct{}
}

func (r subscriptionUpdateRequest) hasKey(key string) bool {
	if len(r.presentKeys) == 0 {
		return true
	}
	_, ok := r.presentKeys[key]
	return ok
}

func (r *subscriptionRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("订阅请求必须是 JSON 对象")
	}
	var err error
	for key, raw := range fields {
		switch key {
		case "name":
			r.Name, err = parseFlexString(raw)
		case "year":
			r.Year, err = parseFlexString(raw)
		case "type":
			r.Type, err = parseFlexString(raw)
		case "tmdbid":
			r.TMDBID, err = parseFlexInt64(raw)
		case "doubanid":
			r.DoubanID, err = parseFlexString(raw)
		case "bangumiid":
			r.BangumiID, err = parseFlexInt64(raw)
		case "anilistid":
			r.AniListID, err = parseFlexInt64(raw)
		case "mediaid":
			r.MediaKey, err = parseFlexString(raw)
		case "media_source":
			r.MediaSource, err = parseFlexString(raw)
		case "media_id":
			r.MediaID, err = parseFlexString(raw)
		case "season":
			r.Season, err = parseFlexOptionalInt(raw)
		case "total_episode":
			r.TotalEpisode, err = parseFlexInt(raw)
		case "start_episode":
			r.StartEpisode, err = parseFlexInt(raw)
		case "keyword":
			r.Keyword, err = parseFlexString(raw)
		case "filter":
			r.Filter, err = parseFlexString(raw)
		case "include":
			r.Include, err = parseFlexString(raw)
		case "exclude":
			r.Exclude, err = parseFlexString(raw)
		case "quality":
			r.Quality, err = parseFlexString(raw)
		case "resolution":
			r.Resolution, err = parseFlexString(raw)
		case "effect":
			r.Effect, err = parseFlexString(raw)
		case "sites":
			r.Sites, err = parseFlexIntSlice(raw)
		case "downloader":
			r.Downloader, err = parseFlexString(raw)
		case "save_path":
			r.SavePath, err = parseFlexString(raw)
		case "best_version":
			r.BestVersion, err = parseFlexFlagInt(raw)
		case "best_version_full":
			r.BestVersionFull, err = parseFlexFlagInt(raw)
		case "search_imdbid":
			r.SearchIMDBID, err = parseFlexFlagInt(raw)
		case "custom_words":
			r.CustomWords, err = parseFlexString(raw)
		case "media_category":
			r.MediaCategory, err = parseFlexString(raw)
		case "filter_groups":
			r.FilterGroups, err = parseFlexStringSlice(raw)
		case "episode_group":
			r.EpisodeGroup, err = parseFlexString(raw)
		case "poster":
			r.Poster, err = parseFlexString(raw)
		case "backdrop":
			r.Backdrop, err = parseFlexString(raw)
		case "description":
			r.Description, err = parseFlexString(raw)
		case "vote":
			r.Vote, err = parseFlexFloat64(raw)
		case "version_name":
			r.VersionName, err = parseFlexString(raw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *subscriptionUpdateRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("订阅更新请求必须是 JSON 对象")
	}
	r.presentKeys = make(map[string]struct{}, len(fields))
	var err error
	for key, raw := range fields {
		r.presentKeys[key] = struct{}{}
		switch key {
		case "id":
			r.ID, err = parseFlexOptionalInt64(raw)
		case "name":
			r.Name, err = parseFlexOptionalString(raw)
		case "year":
			r.Year, err = parseFlexOptionalString(raw)
		case "type":
			r.Type, err = parseFlexOptionalString(raw)
		case "keyword":
			r.Keyword, err = parseFlexOptionalString(raw)
		case "tmdbid":
			r.TMDBID, err = parseFlexOptionalInt64(raw)
		case "doubanid":
			r.DoubanID, err = parseFlexOptionalString(raw)
		case "bangumiid":
			r.BangumiID, err = parseFlexOptionalInt64(raw)
		case "anilistid":
			r.AniListID, err = parseFlexOptionalInt64(raw)
		case "mediaid":
			r.MediaKey, err = parseFlexOptionalString(raw)
		case "media_source":
			r.MediaSource, err = parseFlexOptionalString(raw)
		case "media_id":
			r.MediaID, err = parseFlexOptionalString(raw)
		case "season":
			r.Season, err = parseFlexOptionalInt(raw)
		case "filter":
			r.Filter, err = parseFlexOptionalString(raw)
		case "include":
			r.Include, err = parseFlexOptionalString(raw)
		case "exclude":
			r.Exclude, err = parseFlexOptionalString(raw)
		case "quality":
			r.Quality, err = parseFlexOptionalString(raw)
		case "resolution":
			r.Resolution, err = parseFlexOptionalString(raw)
		case "effect":
			r.Effect, err = parseFlexOptionalString(raw)
		case "total_episode":
			r.TotalEpisode, err = parseFlexOptionalInt(raw)
		case "start_episode":
			r.StartEpisode, err = parseFlexOptionalInt(raw)
		case "sites":
			r.Sites, err = parseFlexIntSlice(raw)
		case "downloader":
			r.Downloader, err = parseFlexOptionalString(raw)
		case "best_version":
			r.BestVersion, err = parseFlexOptionalFlagInt(raw)
		case "best_version_full":
			r.BestVersionFull, err = parseFlexOptionalFlagInt(raw)
		case "save_path":
			r.SavePath, err = parseFlexOptionalString(raw)
		case "search_imdbid":
			r.SearchIMDBID, err = parseFlexOptionalFlagInt(raw)
		case "custom_words":
			r.CustomWords, err = parseFlexOptionalString(raw)
		case "media_category":
			r.MediaCategory, err = parseFlexOptionalString(raw)
		case "filter_groups":
			r.FilterGroups, err = parseFlexStringSlice(raw)
		case "episode_group":
			r.EpisodeGroup, err = parseFlexOptionalString(raw)
		case "version_name":
			r.VersionName, err = parseFlexOptionalString(raw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func parseFlexOptionalString(raw json.RawMessage) (*string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		return &s, nil
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err == nil {
		var extra any
		if errors.Is(dec.Decode(&extra), io.EOF) {
			s := num.String()
			return &s, nil
		}
	}
	return nil, errors.New("字段必须是字符串")
}

func parseFlexString(raw json.RawMessage) (string, error) {
	s, err := parseFlexOptionalString(raw)
	if err != nil || s == nil {
		return "", err
	}
	return *s, nil
}

func parseFlexOptionalInt64(raw json.RawMessage) (*int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			if f, ferr := strconv.ParseFloat(s, 64); ferr == nil && f == math.Trunc(f) && !math.IsInf(f, 0) && !math.IsNaN(f) {
				v := int64(f)
				return &v, nil
			}
			return nil, errors.New("字段必须是整数")
		}
		return &n, nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return &n, nil
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil && f == math.Trunc(f) && !math.IsInf(f, 0) && !math.IsNaN(f) {
		v := int64(f)
		return &v, nil
	}
	return nil, errors.New("字段必须是整数")
}

func parseFlexInt64(raw json.RawMessage) (int64, error) {
	n, err := parseFlexOptionalInt64(raw)
	if err != nil || n == nil {
		return 0, err
	}
	return *n, nil
}

func parseFlexOptionalInt(raw json.RawMessage) (*int, error) {
	n, err := parseFlexOptionalInt64(raw)
	if err != nil || n == nil {
		return nil, err
	}
	v := int(*n)
	return &v, nil
}

func parseFlexInt(raw json.RawMessage) (int, error) {
	n, err := parseFlexOptionalInt(raw)
	if err != nil || n == nil {
		return 0, err
	}
	return *n, nil
}

func parseFlexOptionalFlagInt(raw json.RawMessage) (*int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch strings.ToLower(string(trimmed)) {
	case "true":
		one := 1
		return &one, nil
	case "false":
		zero := 0
		return &zero, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "":
			zero := 0
			return &zero, nil
		case "true", "yes", "y", "on":
			one := 1
			return &one, nil
		case "false", "no", "n", "off":
			zero := 0
			return &zero, nil
		}
	}
	return parseFlexOptionalInt(trimmed)
}

func parseFlexFlagInt(raw json.RawMessage) (int, error) {
	n, err := parseFlexOptionalFlagInt(raw)
	if err != nil || n == nil {
		return 0, err
	}
	return *n, nil
}

func parseFlexOptionalBool(raw json.RawMessage) (*bool, error) {
	flag, err := parseFlexOptionalFlagInt(raw)
	if err != nil || flag == nil {
		return nil, err
	}
	b := *flag != 0
	return &b, nil
}

func parseFlexFloat64(raw json.RawMessage) (float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, nil
		}
		return strconv.ParseFloat(s, 64)
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return 0, err
	}
	return f, nil
}

func parseFlexIntSlice(raw json.RawMessage) ([]int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []int{}, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		if strings.TrimSpace(s) == "" {
			return []int{}, nil
		}
		parts := strings.Split(s, ",")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		}
		return out, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	out := make([]int, 0, len(items))
	for _, item := range items {
		n, err := parseFlexOptionalInt(item)
		if err != nil {
			return nil, err
		}
		if n != nil {
			out = append(out, *n)
		}
	}
	return out, nil
}

func parseFlexStringSlice(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []string{}, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		if strings.TrimSpace(s) == "" {
			return []string{}, nil
		}
		return []string{strings.TrimSpace(s)}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, err := parseFlexOptionalString(item)
		if err != nil {
			return nil, err
		}
		if s != nil {
			out = append(out, *s)
		}
	}
	return out, nil
}

func parseFlexObjectMap(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return map[string]any{}, nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return nil, err
		}
		return m, nil
	}
	var m map[string]any
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func flexAnyToBool(v any) (bool, bool) {
	switch val := v.(type) {
	case bool:
		return val, true
	case int:
		return val != 0, true
	case int64:
		return val != 0, true
	case float64:
		return val != 0, true
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return n != 0, true
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	}
	return false, false
}

func flexAnyToInt(v any) (int, bool) {
	switch val := v.(type) {
	case int:
		return val, true
	case int64:
		return int(val), true
	case float64:
		if val == math.Trunc(val) {
			return int(val), true
		}
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return int(n), true
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func newSubscriptionUpdateRequest() subscriptionUpdateRequest {
	zeroTotal, zeroStart, zeroSearch := 0, 0, 0
	return subscriptionUpdateRequest{
		TotalEpisode: &zeroTotal, StartEpisode: &zeroStart, SearchIMDBID: &zeroSearch,
		Sites: []int{}, FilterGroups: []string{},
	}
}

func (d Dependencies) updateSubscription(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	input := newSubscriptionUpdateRequest()
	decoder := json.NewDecoder(io.LimitReader(r.Body, d.Config.MaxRequestBody))
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "订阅参数无效")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusUnprocessableEntity, "订阅参数无效")
		return
	}
	if input.ID == nil || *input.ID <= 0 {
		writeError(w, http.StatusOK, database.ErrSubscriptionNotFound.Error())
		return
	}
	if !validSubscriptionUpdateRequest(input) {
		writeError(w, http.StatusOK, "订阅参数无效")
		return
	}
	if d.Store == nil {
		writeError(w, http.StatusInternalServerError, "更新订阅失败")
		return
	}
	observed, err := d.Store.GetAccessibleActiveSubscription(r.Context(), claims.Username, *input.ID, claims.SuperUser)
	if errors.Is(err, database.ErrSubscriptionNotFound) {
		writeError(w, http.StatusOK, database.ErrSubscriptionNotFound.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "更新订阅失败")
		return
	}
	// 局部更新（只带 id + 少数字段）时，未在请求 JSON 中显式出现的列与配置回落到原值，
	// 既避免 title NOT NULL 报错，也避免局部 PUT 把原有 media_type / media_id / 站点 / 集数清空。
	if input.Name == nil || strings.TrimSpace(*input.Name) == "" {
		name := observed.Name
		input.Name = &name
	}
	if !input.hasKey("type") && !observed.MediaTypeNull {
		mediaType := observed.MediaType
		input.Type = &mediaType
	}
	if !input.hasKey("year") && !observed.YearNull {
		year := observed.Year
		input.Year = &year
	}
	if !input.hasKey("season") && observed.Season != nil {
		season := *observed.Season
		input.Season = &season
	}
	if !input.hasKey("media_source") && !observed.MediaSourceNull {
		source := observed.MediaSource
		input.MediaSource = &source
	}
	if !input.hasKey("media_id") && !observed.MediaIDNull {
		mediaID := observed.MediaID
		input.MediaID = &mediaID
	}
	if input.MediaID != nil {
		cleaned := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(*input.MediaID), "movie:"), "tv:")
		input.MediaID = &cleaned
	}
	if !input.hasKey("total_episode") {
		if existing, exists := observed.Config["total_episode"]; exists {
			if existing == nil {
				input.TotalEpisode = nil
			} else if n, ok := flexAnyToInt(existing); ok {
				input.TotalEpisode = &n
			}
		}
	}
	if !input.hasKey("start_episode") {
		if existing, exists := observed.Config["start_episode"]; exists {
			if existing == nil {
				input.StartEpisode = nil
			} else if n, ok := flexAnyToInt(existing); ok {
				input.StartEpisode = &n
			}
		}
	}
	configPatch := subscriptionUpdateConfig(input)
	for key := range configPatch {
		if !input.hasKey(key) {
			if existing, exists := observed.Config[key]; exists {
				configPatch[key] = existing
			}
		}
	}
	mutation := database.SubscriptionPublicMutation{
		Username: observed.Username, SubscriptionID: observed.ID, ExpectedUpdatedAt: observed.UpdatedAt,
		Name: input.Name, MediaType: input.Type, Year: input.Year, Season: input.Season,
		MediaSource: input.MediaSource, MediaID: input.MediaID,
		Config: configPatch, ReplacePublic: true,
	}
	if input.Type != nil && isTVSubscriptionType(*input.Type) {
		finalStart := subscriptionUpdateInteger(input.StartEpisode)
		finalTotal := subscriptionUpdateInteger(input.TotalEpisode)
		if finalTotal > 0 && finalStart > finalTotal {
			writeError(w, http.StatusOK, fmt.Sprintf("起始集数（%d）不能大于总集数（%d）", finalStart, finalTotal))
			return
		}
		season := 1
		if input.Season != nil {
			season = *input.Season
		}
		target, targetErr := database.ResolveSubscriptionTVPublicTarget(
			observed, season, finalStart, finalTotal,
		)
		if targetErr != nil {
			writeError(w, http.StatusOK, "订阅参数无效")
			return
		}
		if subscriptionUpdateTotalNullnessChanged(observed, input.TotalEpisode) {
			target.Snapshot.ManualTotalEpisode = true
			target.Changed = true
		}
		mutation.Target = &target
	} else {
		progress, progressErr := database.ResolveSubscriptionPublicProgress(
			observed, subscriptionUpdateInteger(input.TotalEpisode),
		)
		if progressErr != nil {
			writeError(w, http.StatusOK, "订阅参数无效")
			return
		}
		if subscriptionUpdateTotalNullnessChanged(observed, input.TotalEpisode) {
			progress.ManualTotalEpisode = true
		}
		mutation.Progress = &progress
	}
	_, err = d.Store.ApplySubscriptionPublicMutation(r.Context(), mutation)
	if errors.Is(err, database.ErrSubscriptionNotFound) {
		writeError(w, http.StatusOK, database.ErrSubscriptionNotFound.Error())
		return
	}
	if errors.Is(err, database.ErrSubscriptionPublicMutationConflict) {
		writeError(w, http.StatusOK, "订阅已更新，请重试")
		return
	}
	if errors.Is(err, database.ErrInvalidSubscriptionPublicMutation) {
		writeError(w, http.StatusOK, "订阅参数无效")
		return
	}
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("更新订阅失败", "request_id", requestID(r.Context()), "subscription_id", observed.ID, "error", err)
		}
		writeError(w, http.StatusInternalServerError, "更新订阅失败")
		return
	}
	if d.PublishEvent != nil {
		d.PublishEvent("subscribe.modified", observed.Username, map[string]any{
			"subscribe_id": observed.ID,
			"name":         observed.Name,
		})
	}
	writeSuccess(w, nil)
}

func subscriptionUpdateTotalNullnessChanged(observed database.Subscription, total *int) bool {
	old, exists := observed.Config["total_episode"]
	oldNull := !exists || old == nil
	newNull := total == nil
	return oldNull != newNull
}

func validSubscriptionUpdateRequest(input subscriptionUpdateRequest) bool {
	for _, value := range []*int{input.TotalEpisode, input.StartEpisode} {
		if value != nil && (*value < 0 || *value > 5000) {
			return false
		}
	}
	if input.Season != nil && (*input.Season < 0 || *input.Season > 999) {
		return false
	}
	for _, value := range []*int64{input.TMDBID, input.BangumiID, input.AniListID} {
		if value != nil && *value < 0 {
			return false
		}
	}
	return len(input.Sites) <= 1024 && len(input.FilterGroups) <= 1024
}

func subscriptionUpdateConfig(input subscriptionUpdateRequest) map[string]any {
	cfg := map[string]any{
		"keyword": input.Keyword, "tmdbid": input.TMDBID, "doubanid": input.DoubanID,
		"bangumiid": input.BangumiID, "anilistid": input.AniListID, "mediaid": input.MediaKey,
		"filter": input.Filter, "include": input.Include, "exclude": input.Exclude,
		"quality": input.Quality, "resolution": input.Resolution, "effect": input.Effect,
		"total_episode": input.TotalEpisode, "start_episode": input.StartEpisode,
		"sites": input.Sites, "downloader": input.Downloader,
		"best_version": input.BestVersion, "best_version_full": input.BestVersionFull,
		"save_path": input.SavePath, "search_imdbid": input.SearchIMDBID,
		"custom_words": input.CustomWords, "media_category": input.MediaCategory,
		"filter_groups": input.FilterGroups, "episode_group": input.EpisodeGroup,
	}
	if input.VersionName != nil {
		cfg["version_name"] = input.VersionName
	}
	return cfg
}

func subscriptionUpdateInteger(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func isTVSubscriptionType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "tv", "电视剧":
		return true
	default:
		return false
	}
}

func (d Dependencies) createSubscription(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	var input subscriptionRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, d.Config.MaxRequestBody))
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "订阅参数无效")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "订阅参数无效")
		return
	}
	if err := validateSubscriptionRequest(input); err != nil {
		// V2 的订阅业务错误使用 HTTP 200 + success=false；前端据此展示 message。
		writeError(w, http.StatusOK, err.Error())
		return
	}
	mediaSource, mediaID := normalizeSubscriptionIdentity(input)
	state := subscription.PendingIdentification
	if mediaID != "" {
		state = subscription.PendingSearch
	}
	configValue := map[string]any{
		"keyword": input.Keyword, "filter": input.Filter, "include": input.Include, "exclude": input.Exclude,
		"quality": input.Quality, "resolution": input.Resolution, "effect": input.Effect,
		"sites": input.Sites, "downloader": input.Downloader, "save_path": input.SavePath,
		"best_version": input.BestVersion, "best_version_full": input.BestVersionFull,
		"total_episode": input.TotalEpisode, "start_episode": input.StartEpisode,
		"search_imdbid": input.SearchIMDBID, "custom_words": input.CustomWords,
		"media_category": input.MediaCategory, "filter_groups": input.FilterGroups,
		"episode_group": input.EpisodeGroup,
	}
	if strings.TrimSpace(input.Poster) != "" {
		configValue["poster"] = strings.TrimSpace(input.Poster)
	}
	if strings.TrimSpace(input.Backdrop) != "" {
		configValue["backdrop"] = strings.TrimSpace(input.Backdrop)
	}
	if strings.TrimSpace(input.Description) != "" {
		configValue["description"] = strings.TrimSpace(input.Description)
	}
	if input.Vote > 0 {
		configValue["vote"] = input.Vote
	}
	if vn := strings.TrimSpace(input.VersionName); vn != "" {
		configValue["version_name"] = vn
	}
	resolvedTotalEp := d.enrichNewSubscriptionConfig(
		r.Context(), mediaSource, mediaID, input.Type, input.Name, input.Year, input.Season, configValue,
	)
	if isTVSubscriptionType(input.Type) {
		if input.TotalEpisode > 0 {
			// 用户显式填写了总集数（如连载中 TMDB 仅录 12 集而用户订 24 集），尊重用户设置并标记为手动总集数，
			// 避免后续搜索被 TMDB 的不完整季集数覆盖。
			if resolvedTotalEp > 0 && input.TotalEpisode != resolvedTotalEp {
				configValue["manual_total_episode"] = true
			}
		} else if input.StartEpisode > 0 && resolvedTotalEp > 0 && input.StartEpisode > resolvedTotalEp {
			writeError(w, http.StatusOK, fmt.Sprintf("起始集数（%d）大于该季已知总集数（%d），如需订阅未录入集数请同时填写总集数", input.StartEpisode, resolvedTotalEp))
			return
		}
	}
	if d.Store == nil {
		writeError(w, http.StatusInternalServerError, "创建订阅失败")
		return
	}
	id, err := d.Store.CreateSubscription(r.Context(), database.NewSubscription{
		Username: claims.Username, Name: input.Name, MediaType: input.Type, Year: input.Year,
		Season: input.Season, MediaSource: mediaSource, MediaID: mediaID, State: state, Config: configValue,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "创建订阅失败")
		return
	}
	if state == subscription.PendingSearch && d.Scheduler != nil {
		if _, err := d.Scheduler.RunScheduler(r.Context(), "subscribe_search"); err != nil && d.Logger != nil {
			d.Logger.Warn("新增订阅后触发精准搜索入队失败", "subscription_id", id, "error", err)
		}
	}
	if d.PublishEvent != nil {
		d.PublishEvent("subscribe.added", claims.Username, map[string]any{
			"subscribe_id": id,
			"name":         input.Name,
			"type":         input.Type,
			"media_id":     mediaID,
		})
	}
	writeSuccess(w, map[string]any{"id": id})
}

func validateSubscriptionRequest(input subscriptionRequest) error {
	if strings.TrimSpace(input.Name) == "" || (input.Type != "电影" && input.Type != "电视剧") {
		return errors.New("订阅名称或类型无效")
	}
	if input.Season != nil && *input.Season < 0 {
		return errors.New("订阅季号不能为负数")
	}
	if input.TotalEpisode < 0 || input.TotalEpisode > 5000 || input.StartEpisode < 0 || input.StartEpisode > 5000 {
		return errors.New("订阅集数超出有效范围")
	}
	if input.Type == "电视剧" && input.TotalEpisode > 0 && input.StartEpisode > input.TotalEpisode {
		return fmt.Errorf("起始集数（%d）不能大于总集数（%d）", input.StartEpisode, input.TotalEpisode)
	}
	if input.TMDBID < 0 || input.BangumiID < 0 || input.AniListID < 0 {
		return errors.New("订阅媒体 ID 无效")
	}
	mediaSource := strings.TrimSpace(input.MediaSource)
	mediaID := strings.TrimSpace(input.MediaID)
	if (mediaSource == "") != (mediaID == "") {
		return errors.New("订阅媒体来源和媒体 ID 必须同时提供")
	}
	if len(input.Sites) > 1024 {
		return errors.New("订阅站点数量超出上限")
	}
	for _, siteID := range input.Sites {
		if siteID <= 0 {
			return errors.New("订阅站点 ID 无效")
		}
	}
	return nil
}

func (d Dependencies) listSubscriptions(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	items, err := d.Store.ListSubscriptions(r.Context(), claims.Username, claims.SuperUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询订阅失败")
		return
	}
	writeJSON(w, http.StatusOK, d.projectSubscriptionsV2(r.Context(), items, false))
}

func (d Dependencies) listSubscriptionHistory(w http.ResponseWriter, r *http.Request) {
	page, count, err := subscriptionHistoryPage(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, database.ErrInvalidSubscriptionHistoryPage.Error())
		return
	}
	store := d.subscriptionHistoryStore()
	if store == nil {
		writeError(w, http.StatusInternalServerError, "查询订阅历史失败")
		return
	}
	claims, _ := claimsFromContext(r.Context())
	items, err := store.ListCompletedSubscriptionsByType(
		r.Context(),
		claims.Username,
		claims.SuperUser,
		strings.TrimSpace(chi.URLParam(r, "mtype")),
		page,
		count,
	)
	if err != nil {
		if errors.Is(err, database.ErrInvalidSubscriptionHistoryPage) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if d.Logger != nil {
			d.Logger.Error("查询订阅历史失败", "request_id", requestID(r.Context()))
		}
		writeError(w, http.StatusInternalServerError, "查询订阅历史失败")
		return
	}
	writeJSON(w, http.StatusOK, d.projectSubscriptionsV2(r.Context(), items, true))
}

func subscriptionHistoryPage(r *http.Request) (int, int, error) {
	page, err := positiveQueryInt(r, "page", 1)
	if err != nil {
		return 0, 0, database.ErrInvalidSubscriptionHistoryPage
	}
	count, err := positiveQueryInt(r, "count", 30)
	if err != nil || count > 100 {
		return 0, 0, database.ErrInvalidSubscriptionHistoryPage
	}
	return page, count, nil
}

func positiveQueryInt(r *http.Request, key string, fallback int) (int, error) {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 {
		return 0, database.ErrInvalidSubscriptionHistoryPage
	}
	return parsed, nil
}

func (d Dependencies) subscriptionHistoryStore() SubscriptionHistoryStore {
	if d.SubscriptionHistory != nil {
		return d.SubscriptionHistory
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

func (d Dependencies) updateSubscriptionStatus(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "subid"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "订阅ID无效")
		return
	}
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if _, err := subscription.ParseV2ControlState(state); err != nil {
		writeError(w, http.StatusOK, database.ErrInvalidSubscriptionState.Error())
		return
	}
	if err := d.Store.SetSubscriptionV2State(r.Context(), id, claims.Username, claims.SuperUser, state); err != nil {
		if errors.Is(err, database.ErrInvalidSubscriptionState) || errors.Is(err, database.ErrSubscriptionNotFound) {
			writeError(w, http.StatusOK, err.Error())
			return
		}
		if d.Logger != nil {
			d.Logger.Error("更新订阅状态失败", "request_id", requestID(r.Context()), "subscription_id", id)
		}
		writeError(w, http.StatusInternalServerError, "更新订阅状态失败")
		return
	}
	writeSuccess(w, nil)
}

func (d Dependencies) resetSubscription(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "subid"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "订阅ID无效")
		return
	}
	if d.Store == nil {
		writeError(w, http.StatusInternalServerError, "重置订阅失败")
		return
	}
	observed, err := d.Store.GetAccessibleActiveSubscription(
		r.Context(), claims.Username, id, claims.SuperUser,
	)
	if errors.Is(err, database.ErrSubscriptionNotFound) {
		writeError(w, http.StatusOK, database.ErrSubscriptionNotFound.Error())
		return
	}
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("读取重置订阅失败", "request_id", requestID(r.Context()), "subscription_id", id)
		}
		writeError(w, http.StatusInternalServerError, "重置订阅失败")
		return
	}
	_, err = d.Store.ResetActiveSubscription(r.Context(), observed)
	if errors.Is(err, database.ErrSubscriptionNotFound) {
		writeError(w, http.StatusOK, database.ErrSubscriptionNotFound.Error())
		return
	}
	if errors.Is(err, database.ErrSubscriptionPublicMutationConflict) {
		writeError(w, http.StatusOK, "订阅已更新，请重试")
		return
	}
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("重置订阅失败", "request_id", requestID(r.Context()), "subscription_id", id)
		}
		writeError(w, http.StatusInternalServerError, "重置订阅失败")
		return
	}
	writeSuccess(w, nil)
}

func (d Dependencies) deleteSubscription(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "subid"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "订阅ID无效")
		return
	}
	deleted, err := d.Store.DeleteSubscription(r.Context(), id, claims.Username, claims.SuperUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "删除订阅失败")
		return
	}
	if !deleted {
		writeSuccess(w, map[string]any{})
		return
	}
	if d.PublishEvent != nil {
		d.PublishEvent("subscribe.deleted", claims.Username, map[string]any{"subscribe_id": id})
	}
	writeSuccess(w, nil)
}

func (d Dependencies) deleteSubscriptionHistory(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "history_id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "订阅历史ID无效")
		return
	}
	store := d.subscriptionHistoryStore()
	if store == nil {
		writeError(w, http.StatusInternalServerError, "删除订阅历史失败")
		return
	}
	if _, err := store.DeleteCompletedSubscription(r.Context(), id, claims.Username, claims.SuperUser); err != nil {
		if d.Logger != nil {
			d.Logger.Error("删除订阅历史失败", "request_id", requestID(r.Context()), "history_id", id)
		}
		writeError(w, http.StatusInternalServerError, "删除订阅历史失败")
		return
	}
	// 与官方 V2 一致：不存在或无权访问都按幂等成功处理，避免枚举记录。
	writeSuccess(w, nil)
}

func normalizeSubscriptionIdentity(input subscriptionRequest) (string, string) {
	mediaSource := normalizeSubscriptionMediaSource(input.MediaSource)
	mediaID := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(input.MediaID), "movie:"), "tv:")
	if mediaSource != "" && mediaID != "" {
		return mediaSource, mediaID
	}
	switch {
	case input.TMDBID > 0:
		return "themoviedb", strconv.FormatInt(input.TMDBID, 10)
	case strings.TrimSpace(input.DoubanID) != "":
		return "douban", strings.TrimSpace(input.DoubanID)
	case input.BangumiID > 0:
		return "bangumi", strconv.FormatInt(input.BangumiID, 10)
	case input.AniListID > 0:
		return "anilist", strconv.FormatInt(input.AniListID, 10)
	}
	parts := strings.SplitN(strings.TrimSpace(input.MediaKey), ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
		return "", ""
	}
	source := normalizeSubscriptionMediaSource(parts[0])
	switch source {
	case "themoviedb", "douban", "bangumi", "anilist":
	default:
		return "", ""
	}
	return source, strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(parts[1]), "movie:"), "tv:")
}

func normalizeSubscriptionMediaSource(source string) string {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "tmdb" {
		return "themoviedb"
	}
	return source
}

var wordmarkV2BadgePattern = regexp.MustCompile(
	`(class:"moviepilot-wordmark"\},"MOVIEPILOT"\)[^\]]*class:"text-sm text-gray-500"\},)"v2"`,
)

// rewriteFrontendWordmarkBadge 将官方 MoviePilot-Frontend 左上角 MOVIEPILOT 旁的
// "v2" 徽标替换为 "Go"（同时覆盖本地开发与 Docker 构建下载的原版 dist.zip）。
func rewriteFrontendWordmarkBadge(data []byte) ([]byte, bool) {
	if !bytes.Contains(data, []byte(`moviepilot-wordmark`)) || !bytes.Contains(data, []byte(`"v2"`)) {
		return data, false
	}
	replaced := wordmarkV2BadgePattern.ReplaceAll(data, []byte(`${1}"Go"`))
	if bytes.Equal(replaced, data) {
		return data, false
	}
	return replaced, true
}

func staticHandler(frontendDir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		root, err := filepath.Abs(frontendDir)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		clean := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		candidate := filepath.Join(root, clean)
		relative, err := filepath.Rel(root, candidate)
		if err != nil || strings.HasPrefix(relative, "..") {
			http.NotFound(w, r)
			return
		}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			candidate = filepath.Join(root, "index.html")
			info, err = os.Stat(candidate)
		}
		if extension := filepath.Ext(candidate); extension != "" {
			if contentType := mime.TypeByExtension(extension); contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}
		}
		if err == nil && strings.EqualFold(filepath.Ext(candidate), ".js") {
			if raw, readErr := os.ReadFile(candidate); readErr == nil {
				if patched, changed := rewriteFrontendWordmarkBadge(raw); changed {
					w.Header().Set("Cache-Control", "no-cache")
					http.ServeContent(w, r, filepath.Base(candidate), info.ModTime(), bytes.NewReader(patched))
					return
				}
			}
		}
		if strings.Contains(filepath.Base(candidate), ".") && filepath.Base(candidate) != "index.html" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFile(w, r, candidate)
	})
}

func notFoundHandler(frontendDir string) http.Handler {
	static := staticHandler(frontendDir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			writeError(w, http.StatusNotFound, "接口不存在")
			return
		}
		static.ServeHTTP(w, r)
	})
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

func registerAPIFallback(router *chi.Mux) {
	router.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "接口不存在")
	})
	router.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "请求方法不受支持")
	})
}
