package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/cache"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/logbuf"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationflow"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationhistory"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizationflow"
	"github.com/moviepilot-go/moviepilot-go/internal/scrapeflow"
	"github.com/moviepilot-go/moviepilot-go/internal/scraper"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	sitecustom "github.com/moviepilot-go/moviepilot-go/internal/site/custom"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
	"github.com/moviepilot-go/moviepilot-go/internal/siteflow"
	"github.com/moviepilot-go/moviepilot-go/internal/subscriptionflow"
)

var defaultLogBuffer atomic.Pointer[logbuf.Buffer]

// SetDefaultLogBuffer 注入进程级内存日志缓冲，供 /api/v1/system/logging 实时查看与下载。
func SetDefaultLogBuffer(buf *logbuf.Buffer) {
	defaultLogBuffer.Store(buf)
}

// ErrRestartRequested 表示管理端请求了优雅排空重启；调用方（main）收到该信号后重新加载配置并再次调用 Run。
var ErrRestartRequested = errors.New("restart requested")

// Run 执行迁移、初始化依赖并运行单进程服务，直到上下文取消或收到优雅重启请求。
func Run(parentCtx context.Context, cfg config.Config, logger *slog.Logger) error {
	ctx, cancelRun := context.WithCancel(parentCtx)
	defer cancelRun()

	var restartRequested atomic.Bool
	requestRestart := func() error {
		if parentCtx.Err() != nil {
			return errors.New("服务正在关闭，无法执行重启")
		}
		if restartRequested.CompareAndSwap(false, true) {
			logger.Info("收到管理端重启指令，即将优雅排空并重启服务")
			time.AfterFunc(200*time.Millisecond, cancelRun)
		}
		return nil
	}

	if err := Migrate(ctx, cfg); err != nil {
		return err
	}

	db, err := database.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	secretBox, err := auth.NewSecretBox(cfg.MasterKey)
	if err != nil {
		return fmt.Errorf("初始化敏感配置加密: %w", err)
	}
	store := database.NewStore(db, secretBox)
	store.SetLocation(cfg.Location)
	if err := store.EnsureBootstrapUser(ctx, cfg.BootstrapUsername, cfg.BootstrapPassword); err != nil {
		return err
	}
	// V2 把媒体源密钥放在系统设置里（TMDB_API_KEY / TMDB_API_DOMAIN 都在 CONFIG_WATCH
	// 里，改动会立刻重建 TMDB 客户端）。环境变量没给时先读一次设置库，这样在
	// 「设置 → 系统」里填的密钥重启后照样生效；运行中的改动由 ReloadMetadata 接上。
	cfg = applyMetadataSettings(ctx, store, cfg, logger)
	reloadMediaParser := func(reloadCtx context.Context) error {
		media.SetGlobalDefaults(httpapi.LoadMediaParserOptions(reloadCtx, store))
		return nil
	}
	_ = reloadMediaParser(ctx)

	redisCache, err := cache.Open(ctx, cfg)
	if err != nil {
		logger.Warn("Redis 当前不可用，服务将以无缓存模式启动", "error", err)
		redisCache = nil
	} else {
		defer redisCache.Close()
	}

	authService := auth.NewService(store, cfg.JWTSecret, cfg.ResourceSecret, cfg.AccessTokenLifetime)
	siteTransport, err := transport.New(cfg.SearchWorkers, cfg.RequestTimeout, cfg.MaxResponseBody, transport.WithLogger(logger))
	if err != nil {
		return fmt.Errorf("初始化站点访问出口: %w", err)
	}
	defer siteTransport.CloseIdleConnections()
	siteTransport.SetAllowPrivateHosts(cfg.AllowPrivateSiteHosts)
	if err := siteTransport.SetProxy(cfg.ProxyHost); err != nil {
		return fmt.Errorf("初始化站点代理: %w", err)
	}
	siteOverrideDir := filepath.Join(cfg.ConfigDir, "sites")
	siteDrivers := sitecustom.NewDefaultRegistry()
	siteCatalog, err := defs.LoadWithValidator(siteOverrideDir, logger, siteDrivers)
	if err != nil {
		return fmt.Errorf("加载站点定义目录: %w", err)
	}
	siteService, err := siteservice.New(siteservice.Config{
		Transport: siteTransport,
		Catalog:   siteCatalog,
		CatalogLoader: func(context.Context) (sitesvc.Catalog, error) {
			return defs.LoadWithValidator(siteOverrideDir, logger, siteDrivers)
		},
		SettingsLoader: func(loadCtx context.Context) ([]sitesvc.UserSetting, error) {
			return loadUserSiteSettings(loadCtx, store)
		},
		Drivers:        siteDrivers,
		MaxConcurrency: cfg.SearchWorkers,
		DefaultTimeout: cfg.RequestTimeout,
		Logger:         logger,
	})
	if err != nil {
		return fmt.Errorf("初始化站点服务: %w", err)
	}
	if err := siteService.Reload(ctx); err != nil {
		return fmt.Errorf("加载用户站点配置: %w", err)
	}
	siteReloader := newSiteReloader(siteService)
	validateSite := func(record database.Site) error {
		if _, err := transport.ValidateBaseURL(record.URL, cfg.AllowPrivateSiteHosts); err != nil {
			return err
		}
		return nil
	}
	subSiteBridge := subscriptionflow.NewSiteServiceBridge(siteService)
	metadataHTTP, err := metadata.NewHTTPClient(cfg.MetadataWorkers, cfg.MetadataTimeout, cfg.MaxResponseBody)
	if err != nil {
		return fmt.Errorf("初始化元数据 HTTP 客户端: %w", err)
	}
	defer metadataHTTP.CloseIdleConnections()
	// V2 的 PROXY_HOST：没配就沿用 HTTP(S)_PROXY 环境变量（与 Go 默认一致）。
	if err := metadataHTTP.SetProxy(cfg.ProxyHost); err != nil {
		return fmt.Errorf("初始化元数据代理: %w", err)
	}
	var metadataCache metadata.JSONCache
	if redisCache != nil {
		metadataCache = redisCache
	} else {
		metadataCache = metadata.NewMemoryCache(1000)
	}
	metadataCoordinator, err := newMetadataCoordinator(cfg, metadataHTTP, metadataCache)
	if err != nil {
		return fmt.Errorf("初始化元数据协调器: %w", err)
	}

	// Build NFO scraper service if TMDB is configured, optionally enriched with TheTVDB v4 & Fanart.tv v3.
	var scraperService *scraper.ScraperService
	if cfg.TMDBToken != "" {
		tmdbClient := metadata.NewTMDB(metadataHTTP, cfg.TMDBBaseURL, cfg.TMDBToken)
		tmdbAdapter := metadata.NewTMDBScraperAdapter(tmdbClient)
		if cfg.TVDBAPIKey != "" {
			tmdbAdapter.SetTVDB(metadata.NewTVDB(metadataHTTP, cfg.TVDBBaseURL, cfg.TVDBAPIKey, cfg.TVDBAPIPin))
		}
		if cfg.FanartEnable && cfg.FanartAPIKey != "" {
			tmdbAdapter.SetFanart(metadata.NewFanart(metadataHTTP, cfg.FanartBaseURL, cfg.FanartAPIKey, cfg.FanartLanguages))
		}
		nfoWriter := scraper.NewNFOWriter()
		scraperService = scraper.NewScraperService(tmdbAdapter, nfoWriter, logger)
	}
	notificationRuntime, err := loadNotificationRuntime(ctx, store, logger)
	if err != nil {
		return fmt.Errorf("初始化通知运行时: %w", err)
	}
	if err := notificationRuntime.SetProxy(cfg.ProxyHost); err != nil {
		logger.Warn("初始化通知代理失败，沿用直连配置", "error", err)
	}
	notificationRegistry := notificationRuntime.Registry()
	notificationSchedule, err := newNotificationScheduleRuntime(
		ctx, store, database.NotificationSendTimeSettingKey,
	)
	if err != nil {
		return fmt.Errorf("读取通知发送时段: %w", err)
	}
	webPushSender := newWebPushSender(cfg, store, logger)
	notificationRegistry.SetWebPushAvailable(webPushSender != nil)
	templateSetting := defaultNotificationTemplates()
	var configuredTemplates json.RawMessage
	templatesFound, err := store.GetSetting(ctx, database.NotificationTemplatesSettingKey, &configuredTemplates)
	if err != nil {
		return fmt.Errorf("读取通知模板: %w", err)
	}
	if templatesFound && len(configuredTemplates) != 0 {
		templateSetting = configuredTemplates
	}
	templateRuntime, err := newNotificationTemplateRuntime(templateSetting)
	if err != nil {
		logger.Warn("通知模板设置无效，使用内置模板")
		templateRuntime, err = newNotificationTemplateRuntime(defaultNotificationTemplates())
		if err != nil {
			return fmt.Errorf("初始化内置通知模板: %w", err)
		}
	}
	// V2 `MessageQueueManager` gates every notification by the
	// `NotificationSendTime` allow-window; wrap the registry so all consumers
	// below share the same in-process delay queue. EnvironmentSettings is
	// published after its job dependencies are ready and read on every check.
	var currentEnvironmentSettings atomic.Pointer[config.EnvironmentSettings]
	sendTimeProvider := func() any {
		var fallback func() any
		if settings := currentEnvironmentSettings.Load(); settings != nil {
			fallback = settings.NotificationSendTime
		}
		return notificationSchedule.Schedule(fallback)
	}
	systemMessages := httpapi.NewSystemMessageHub()
	systemMessages.SetLocation(cfg.Location)
	publishSiteRebuildNoticeIfPending(ctx, store, systemMessages, logger)
	wallpaperCache := httpapi.NewWallpaperCache()
	if err := wallpaperCache.SetProxy(cfg.ProxyHost); err != nil {
		logger.Warn("初始化登录壁纸代理失败，沿用直连配置", "error", err)
	}

	eventBus := events.New(logger, 256)
	defer eventBus.Close()
	notificationDispatcher := notificationChannelDispatcher{
		registry:       notificationRegistry,
		webPush:        webPushSender,
		systemMessages: systemMessages,
		eventBus:       eventBus,
	}
	notificationSender := notification.NewSendTimeGateWithContext(
		logger, notificationDispatcher, sendTimeProvider, 0, cfg.Location, ctx,
	)
	defer notificationSender.Stop()
	siteUserDataEffects, err := siteflow.NewService(store, notificationSender, nil, logger)
	if err != nil {
		return fmt.Errorf("初始化站点刷新副作用: %w", err)
	}

	downloadRuntime, err := loadDownloadRuntime(ctx, store, cfg.DownloaderTimeout, logger)
	if err != nil {
		return err
	}
	defer downloadRuntime.CloseIdleConnections()
	mediaServerRuntime, err := loadMediaServerRuntime(ctx, store, 0, logger)
	if err != nil {
		return err
	}
	defer mediaServerRuntime.CloseIdleConnections()
	organizationBinder := &organizationHandlerBinder{}
	downloadCompletionBinder := &downloadCompletionBinder{}
	mediaIndexBinder := &mediaIndexHandlerBinder{}
	mediaIndexSweepBinder := &mediaIndexSweepHandlerBinder{}
	scrapeBinder := &scrapeHandlerBinder{}
	scrapeSweepBinder := &scrapeSweepHandlerBinder{}
	notificationBinder := &notificationHandlerBinder{}
	notificationSweepBinder := &notificationSweepHandlerBinder{}
	siteUserDataRefreshBinder := &siteUserDataRefreshBinder{}
	siteRefresher := &siteUserDataRefresher{
		store:         store,
		siteSvc:       siteService,
		effects:       siteUserDataEffects,
		fetchMessages: cfg.SiteMessage,
		logger:        logger,
	}
	if err := siteUserDataRefreshBinder.Bind(siteRefresher); err != nil {
		return fmt.Errorf("绑定站点用户数据批量刷新处理器: %w", err)
	}
	mediaServerSyncBinder := &mediaServerSyncHandlerBinder{}
	if err := mediaServerRuntime.SetItemCache(store, store, cfg.BootstrapUsername); err != nil {
		return fmt.Errorf("装配媒体服务器条目缓存: %w", err)
	}
	if err := mediaServerSyncBinder.Bind(mediaServerRuntime); err != nil {
		return fmt.Errorf("绑定媒体服务器条目同步处理器: %w", err)
	}
	var scrapeJobHandler jobs.ScrapeHandler
	var scrapeSweepJobHandler jobs.ScrapeSweepHandler
	if scraperService != nil {
		scrapeJobHandler = scrapeBinder
		scrapeSweepJobHandler = scrapeSweepBinder
	}
	var notificationJobHandler jobs.NotificationHandler = notificationBinder
	var notificationSweepJobHandler jobs.NotificationSweepHandler = notificationSweepBinder
	var siteUserDataRefreshJobHandler jobs.SiteUserDataRefreshHandler = siteUserDataRefreshBinder
	// 域事件总线：把「下载完成 / 整理完成」这类业务事实广播给旁路消费者。
	// 目前消费者是统计落库；后续插件或外部集成按 event.Type 订阅即可，
	// 不需要在完成路径上再加依赖。
	siteRefresher.bus = eventBus
	eventBus.Subscribe("statistics", func(ctx context.Context, event events.Event) {
		if err := store.RecordEventStatistic(ctx, event.At, event.Type, event.Username); err != nil {
			logger.Warn("事件统计写入失败", "type", event.Type, "error", err)
		}
	})
	eventBus.Subscribe("system-messages", func(_ context.Context, event events.Event) {
		if event.Type == events.TypeOrganizationCompleted {
			src, _ := event.Payload["source"].(string)
			if src == "directory_monitor" {
				target, _ := event.Payload["target_path"].(string)
				if target != "" {
					systemMessages.Publish(httpapi.SystemMessage{
						Type:   "notification",
						MType:  "整理入库",
						Title:  "目录监控整理完成",
						Text:   target,
						Link:   "#/history",
						Action: 1,
					})
				}
			}
		}
	})
	// 下载文件删除联动（Flow 5）：监听 downloadfile.deleted 事件，经由统一
	// downloadRuntime（复用 internal/downloader 的 qBittorrent / Transmission）
	// 仅移除种子任务（deleteFiles=false），保留同目录保种/兄弟文件并发布 download.deleted。
	torrentTagProvider := func() string {
		if settings := currentEnvironmentSettings.Load(); settings != nil {
			return settings.GetString("TORRENT_TAG", DefaultTorrentTag)
		}
		return DefaultTorrentTag
	}
	if _, err := wireDownloadDeleteLinkage(
		downloadRuntime,
		newDatabaseDeleteLinkageStore(store),
		eventBus,
		torrentTagProvider,
	); err != nil {
		return fmt.Errorf("初始化下载删除联动处理器: %w", err)
	}
	downloadHandler, err := downloadflow.NewHandler(
		store,
		siteService,
		downloadRuntime.submitters,
		downloadCompletionBinder,
	)
	if err != nil {
		return fmt.Errorf("初始化下载任务处理器: %w", err)
	}
	downloadHandler.SetEventBus(eventBus)
	downloadReconcileHandler, err := downloadflow.NewReconciliationHandler(
		store,
		downloadRuntime.submitters,
		downloadCompletionBinder,
	)
	if err != nil {
		return fmt.Errorf("初始化下载对账处理器: %w", err)
	}
	downloadReconcileHandler.SetEventBus(eventBus)
	// 对账的逐目标失败不再让整轮任务失败，因此底层原因必须写进日志与自检报告。
	downloadReconcileHandler.SetLogger(logger)
	subscriptionSearchBinder := &subscriptionSearchBinder{}
	rssBinder := &rssHandlerBinder{}
	// 刷流开关只做如实说明：开启也不会注册周期任务（见 brush_switch.go）。
	logBrushSwitch(logger)
	// 站点签到：依赖站点清单 + 登录能力；任一缺失时保持 nil，jobs 层就不会注册周期任务。
	var siteSigninHandler jobs.SiteSigninHandler
	siteCookieUpdater := siteflow.NewCookieUpdater(store, siteService)
	if sweep := NewSiteSigninRunner(store, siteCookieUpdater, siteService, logger); sweep != nil {
		sweep.SetReloader(siteReloader.Reload)
		siteSigninHandler = sweep
	}
	jobManager, err := jobs.NewManagerWithConfig(db.Pool, logger, jobs.ManagerConfig{
		DownloadHandler:            downloadHandler,
		DownloadReconcileHandler:   downloadReconcileHandler,
		OrganizationHandler:        organizationBinder,
		OrganizationSweepHandler:   organizationBinder,
		MediaIndexHandler:          mediaIndexBinder,
		MediaIndexSweepHandler:     mediaIndexSweepBinder,
		ScrapeHandler:              scrapeJobHandler,
		ScrapeSweepHandler:         scrapeSweepJobHandler,
		NotificationHandler:        notificationJobHandler,
		NotificationSweepHandler:   notificationSweepJobHandler,
		SiteSigninHandler:          siteSigninHandler,
		SiteUserDataRefreshHandler: siteUserDataRefreshJobHandler,
		SubscriptionSearchHandler:  subscriptionSearchBinder,
		MediaServerSyncHandler:     mediaServerSyncBinder,
		RSSSweepHandler:            rssBinder,
		RSSPollHandler:             rssBinder,
		RSSMatchHandler:            rssBinder,
		RSSSweepInterval:           jobs.RSSSweepCheckInterval,
		SubscribeMode:              jobs.SubscribeModeSpider,
		ScheduleLocation:           cfg.Location,
		OrganizationMaxWorkers:     cfg.OrganizeWorkers,
		ScrapeMaxWorkers:           workerCountIfEnabled(scraperService != nil, cfg.ScrapeWorkers),
	})
	if err != nil {
		return err
	}
	if err := applyMediaServerSyncSchedules(ctx, mediaServerRuntime, jobManager); err != nil {
		return fmt.Errorf("注册媒体服务器同步周期任务: %w", err)
	}
	mediaIndexService, err := mediaindex.NewService(
		store,
		store,
		store,
		mediaServerRuntime,
		localMediaFingerprintVerifier{},
	)
	if err != nil {
		return fmt.Errorf("初始化媒体入库确认处理器: %w", err)
	}
	if err := mediaIndexBinder.Bind(mediaIndexService); err != nil {
		return fmt.Errorf("绑定媒体入库确认处理器: %w", err)
	}
	mediaIndexSweep, err := mediaindex.NewSweepHandler(store, mediaIndexEnqueuer{manager: jobManager})
	if err != nil {
		return fmt.Errorf("初始化媒体入库确认恢复处理器: %w", err)
	}
	if err := mediaIndexSweepBinder.Bind(mediaIndexSweep); err != nil {
		return fmt.Errorf("绑定媒体入库确认恢复处理器: %w", err)
	}
	organizationHandler, err := organizationflow.NewHandler(
		store,
		jobManager,
		mediaServerRuntime,
		jobManager,
	)
	if err != nil {
		return fmt.Errorf("初始化整理任务处理器: %w", err)
	}
	organizationHandler.SetEventBus(eventBus)
	organizationHandler.SetTorrentFinalizer(
		store,
		downloadRuntime.submitters,
		func(finalCtx context.Context) []string {
			return httpapi.LoadTransferExcludeWords(finalCtx, store)
		},
		torrentTagProvider,
	)
	configureOrganizationAppDomain(organizationHandler, cfg.AppDomain)
	if err := organizationBinder.Bind(organizationHandler); err != nil {
		return fmt.Errorf("绑定整理任务处理器: %w", err)
	}

	scrapePlanner, err := scrapeflow.NewPlanner(store, scraperService != nil)
	if err != nil {
		return fmt.Errorf("初始化 NFO 计划器: %w", err)
	}
	notificationPlanner, err := notificationflow.NewPlanner(notificationRegistry)
	if err != nil {
		return fmt.Errorf("初始化通知计划器: %w", err)
	}
	notificationPlanner.SetLogger(logger)
	businessNotificationPlanner, err := notificationflow.NewBusinessPlanner(
		notificationRegistry, templateRuntime, cfg.AppDomain,
	)
	if err != nil {
		return fmt.Errorf("初始化业务通知计划器: %w", err)
	}
	// 没有渠道被选中时计划器仍然产出合法计划（0 条投递），
	// 这条日志是排查「outbox 已发布但 notifications 0 行」的关键线索。
	businessNotificationPlanner.SetLogger(logger)
	organizationHandler.SetDurableSideEffects(
		store,
		scrapePlanner,
		notificationPlanner,
		jobManager,
		jobManager,
	)

	if scraperService != nil {
		scrapeService, serviceErr := scrapeflow.NewService(store, scraperService)
		if serviceErr != nil {
			return fmt.Errorf("初始化 NFO 执行器: %w", serviceErr)
		}
		if err := scrapeBinder.Bind(scrapeService); err != nil {
			return fmt.Errorf("绑定 NFO 执行器: %w", err)
		}
		scrapeSweep, sweepErr := scrapeflow.NewSweepHandler(store, jobManager)
		if sweepErr != nil {
			return fmt.Errorf("初始化 NFO 恢复器: %w", sweepErr)
		}
		if err := scrapeSweepBinder.Bind(scrapeSweep); err != nil {
			return fmt.Errorf("绑定 NFO 恢复器: %w", err)
		}
	}
	notificationService, serviceErr := notificationflow.NewService(store, notificationSender)
	if serviceErr != nil {
		return fmt.Errorf("初始化通知执行器: %w", serviceErr)
	}
	if err := notificationBinder.Bind(notificationService); err != nil {
		return fmt.Errorf("绑定通知执行器: %w", err)
	}
	notificationSweep, sweepErr := notificationflow.NewSweepHandler(store, jobManager)
	if sweepErr != nil {
		return fmt.Errorf("初始化通知恢复器: %w", sweepErr)
	}
	notificationSweep.SetBusinessOutbox(store, businessNotificationPlanner)
	if err := notificationSweepBinder.Bind(notificationSweep); err != nil {
		return fmt.Errorf("绑定通知恢复器: %w", err)
	}

	organizationPlanner, err := organizationflow.NewPlanningService(
		store,
		downloadRuntime.submitters,
		jobManager,
	)
	if err != nil {
		return fmt.Errorf("初始化整理规划服务: %w", err)
	}
	namingTemplatesFn := func() organization.NamingTemplates {
		templates := organization.NamingTemplates{
			Movie: cfg.MovieRenameFormat,
			TV:    cfg.TVRenameFormat,
		}
		if settings := currentEnvironmentSettings.Load(); settings != nil {
			movieFmt, tvFmt := settings.RenameFormats()
			if movieFmt != "" {
				templates.Movie = movieFmt
			}
			if tvFmt != "" {
				templates.TV = tvFmt
			}
		}
		return templates
	}
	organizationPlanner.SetNamingTemplatesProvider(namingTemplatesFn)
	organizationPlanner.SetExcludeWordsProvider(func(planCtx context.Context) []string {
		return httpapi.LoadTransferExcludeWords(planCtx, store)
	})
	if err := downloadCompletionBinder.Bind(organizationPlanner); err != nil {
		return fmt.Errorf("绑定下载完成处理器: %w", err)
	}
	submissionService, err := downloadflow.NewSubmissionService(db.Pool, store, jobManager)
	if err != nil {
		return fmt.Errorf("初始化下载提交服务: %w", err)
	}
	subscriptionSearchHandler, err := subscriptionflow.NewHandler(
		store,
		subSiteBridge,
		subSiteBridge,
		submissionService,
		downloadHandler,
	)
	if err != nil {
		return fmt.Errorf("初始化订阅精准搜索处理器: %w", err)
	}
	categoryService := metadata.NewCategoryService(cfg.ConfigDir)
	subscriptionSearchHandler.SetMediaDetailResolver(metadataCoordinator)
	subscriptionSearchHandler.SetLogger(logger)
	if cfg.TMDBToken != "" {
		supplementer, supplementErr := metadata.NewTMDBSupplementer(metadataCoordinator)
		if supplementErr != nil {
			return fmt.Errorf("初始化订阅 TMDB 辅助事实: %w", supplementErr)
		}
		subscriptionSearchHandler.SetMediaSupplementer(&loggingMediaSupplementer{
			delegate: supplementer,
			logger:   logger,
		})
	}
	subscriptionSearchHandler.SetCategoryResolver(categoryService)
	subscriptionSearchHandler.SetExistingEpisodesSource(mediaServerRuntime)
	subscriptionSearchHandler.SetExistingMovieSource(mediaServerRuntime)
	if err := subscriptionSearchBinder.Bind(subscriptionSearchHandler); err != nil {
		return fmt.Errorf("绑定订阅精准搜索处理器: %w", err)
	}
	rssHandler, err := subscriptionflow.NewRSSHandler(
		store,
		subscriptionSearchHandler,
		subSiteBridge,
		jobManager,
	)
	if err != nil {
		return fmt.Errorf("RSS handler init: %w", err)
	}
	rssHandler.SetMediaRecognizer(metadataCoordinator)
	rssHandler.SetLogger(logger)
	if err := rssBinder.Bind(rssHandler); err != nil {
		return fmt.Errorf("RSS handler bind: %w", err)
	}
	environmentSettings := config.NewEnvironmentSettings(
		cfg,
		func(_ context.Context, interval time.Duration) error {
			// 注意：此回调在 EnvironmentSettings.Update 持有写锁期间调用，禁止重入读取 environmentSettings；
			// 具体的 spider/rss 调度切换与 rssHandler.SetPollInterval 会在锁释放后的 SetOnChange 中统一应用。
			return jobManager.SetRSSSweepInterval(interval)
		},
	)
	currentEnvironmentSettings.Store(environmentSettings)
	applySubscribeRefreshMode := func(env *config.EnvironmentSettings) {
		if env == nil {
			return
		}
		mode := jobs.NormalizeSubscribeMode(env.GetString("SUBSCRIBE_MODE", jobs.SubscribeModeSpider))
		// RSS 模式下全局定时任务固定每 1 分钟检查一次到期游标，每个站点的拉取频率完全由该站的 rss_interval（默认 30 分钟、最短 1 分钟）决定；
		// 全局 SUBSCRIBE_RSS_INTERVAL 设置项与接口保留，不再决定拉取频率。
		if err := jobManager.SetSubscribeRefreshSchedule(mode, jobs.RSSSweepCheckInterval, cfg.Location); err != nil {
			logger.Warn("更新订阅刷新调度策略失败", "mode", mode, "error", err)
		}
		if mode == jobs.SubscribeModeSpider {
			// 爬虫模式触发间隔为 20–40 分钟随机时刻；将游标最小间隔设为 5 分钟，确保每次随机触发均可正常拉取站点。
			_ = rssHandler.SetPollInterval(5 * time.Minute)
		} else {
			// RSS 模式未单独配置间隔的站点兜底默认 30 分钟；具体站点以各自 rss_interval 为准。
			_ = rssHandler.SetPollInterval(30 * time.Minute)
		}
	}
	envSnap := environmentSettings.Snapshot()
	var schedulerWatchMu sync.Mutex
	lastSchedulerWatchFP := schedulerConfigWatchFingerprint(envSnap)
	applySubscribeRefreshMode(environmentSettings)
	initialSiteRefreshHours := envAnyInt64(envSnap["SITEDATA_REFRESH_INTERVAL"], int64(jobs.DefaultSiteUserDataRefreshHours))
	if initialSiteRefreshHours <= 0 {
		initialSiteRefreshHours = int64(jobs.DefaultSiteUserDataRefreshHours)
	}
	if err := jobManager.SetSiteUserDataRefreshInterval(time.Duration(initialSiteRefreshHours) * time.Hour); err != nil {
		logger.Warn("注册站点数据刷新周期任务失败", "error", err)
	}
	if err := jobManager.Start(ctx); err != nil {
		return fmt.Errorf("启动 River: %w", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if stopErr := jobManager.Stop(stopCtx); stopErr != nil {
			logger.Error("停止 River 失败", "error", stopErr)
		}
	}()
	if err := jobManager.EnqueueProbe(ctx); err != nil {
		return err
	}
	if err := jobManager.EnqueueMediaIndexSweep(ctx); err != nil {
		return err
	}
	var cookieCloud httpapi.CookieCloudSyncer
	if syncer := newCookieCloudSyncer(
		cfg, store, nil, siteService, siteReloader.Reload,
	); syncer != nil {
		cookieCloud = syncer
	}
	storageProvider := buildStorageProvider(ctx, cfg, store, logger)
	subtitleCoordinator := buildSubtitleCoordinator(cfg, logger)
	mediaDiscover := newMediaDiscover(cfg, metadataHTTP)
	doctorRunner := newDoctorRunner(cfg, db, redisCache, notificationRegistry, downloadReconcileHandler, mediaDiscover, downloadRuntime, mediaServerRuntime)
	pluginState, err := pluginStateStore(store)
	if err != nil {
		return err
	}
	pluginRegistry, err := newPluginRegistryWithDeps(ctx, pluginState, jobManager, pluginExtraDeps{
		Store:           store,
		SiteService:     siteService,
		Discover:        mediaDiscover,
		Metadata:        metadataCoordinator,
		MediaServers:    mediaServerRuntime,
		JobManager:      jobManager,
		Notifier:        notificationSender,
		DefaultUsername: cfg.BootstrapUsername,
		ProxyHost:       cfg.ProxyHost,
		Logger:          logger,
	})
	if err != nil {
		return err
	}
	if dataStore, dsErr := pluginDataStore(store); dsErr == nil {
		pluginRegistry.SetDataStore(dataStore)
	}
	eventBus.Subscribe("plugin-engine", func(evCtx context.Context, ev events.Event) {
		for _, dispatchErr := range pluginRegistry.DispatchEvent(evCtx, ev.Type, ev.Username, ev.Payload) {
			logger.Warn("插件事件处理失败", "event", ev.Type, "error", dispatchErr)
		}
	})
	var manualScraper httpapi.ManualScraper
	if scraperService != nil {
		manualScraper = scraperService
	}
	dirMonitor := newDirectoryMonitor(store, namingTemplatesFn, logger)
	if dirMonitor != nil {
		dirMonitor.SetPostHooks(metadataCoordinator, manualScraper, mediaServerRuntime, eventBus)
		dirMonitor.SetStorage(storageProvider)
		dirMonitor.Start(ctx)
	}
	syncAllRuntimeEnvSettings(ctx, environmentSettings, dirMonitor, cookieCloud, siteService, logger)
	environmentSettings.SetOnChange(func(changeCtx context.Context, snap map[string]any) {
		syncAllRuntimeEnvSettings(changeCtx, environmentSettings, dirMonitor, cookieCloud, siteService, logger)
		nextFP := schedulerConfigWatchFingerprint(snap)
		schedulerWatchMu.Lock()
		watchChanged := nextFP != lastSchedulerWatchFP
		if watchChanged {
			lastSchedulerWatchFP = nextFP
		}
		schedulerWatchMu.Unlock()
		if watchChanged {
			applySubscribeRefreshMode(environmentSettings)
		}
		if proxyHost := environmentSettings.GetString("PROXY_HOST", cfg.ProxyHost); notificationRuntime != nil {
			_ = notificationRuntime.SetProxy(proxyHost)
		}
	})
	workflowRT := newWorkflowRuntime(store, eventBus, siteService, logger)
	workflowRT.SetPluginRegistry(pluginRegistry)
	workflowRT.SetActionServices(workflowActionServices{
		Downloads:       downloadRuntime,
		Subscriptions:   store,
		Notifications:   notificationSender,
		Discover:        mediaDiscover,
		Metadata:        metadataCoordinator,
		Scraper:         manualScraper,
		Storage:         storageProvider,
		LocalMediaIndex: mediaServerRuntime,
		DirMonitor:      dirMonitor,
		NamingTemplates: namingTemplatesFn,
		DefaultUsername: cfg.BootstrapUsername,
		ProxyHost:       cfg.ProxyHost,
	})
	workflowRT.Start(ctx)
	var logReader httpapi.LogReader
	if buf := defaultLogBuffer.Load(); buf != nil {
		logReader = buf
	}
	dashboardRT := newDashboardRuntime(store, downloadRuntime, time.Now())
	dashboardRT.SetLocation(cfg.Location)
	schedulerRT := newSchedulerRuntime(jobManager, cookieCloud, mediaServerRuntime, dirMonitor, cfg.Location)
	var routerHandler atomic.Pointer[http.Handler]
	handler := httpapi.NewRouter(httpapi.Dependencies{
		Config: cfg, DB: db, Cache: redisCache, Store: store, Auth: authService, Logger: logger,
		LogBuffer:              logReader,
		WebhookNotifier:        webhookNotificationBridge{sender: notificationSender},
		Scraper:                manualScraper,
		MediaServerRefresher:   mediaServerRuntime,
		AuxiliaryAuthenticator: mediaServerRuntime,
		SearchSubscriptionByID: subscriptionSearchHandler.SearchSubscriptionByID,
		PublishEvent: func(eventType, username string, payload map[string]any) {
			eventBus.Publish(events.Event{
				Type:     eventType,
				Username: username,
				Payload:  payload,
			})
		},
		Doctor:      doctorRunner,
		SiteService: siteService, Metadata: metadataCoordinator,
		Discover:          mediaDiscover,
		Categories:        categoryService,
		ReloadMediaParser: reloadMediaParser,
		ReloadMetadata: func(reloadCtx context.Context) error {
			// V2 的 CONFIG_WATCH 在 TMDB_API_KEY / TMDB_API_DOMAIN 变化时重建 TMDB 客户端；
			// 这里同样重建并热替换，保存设置后不重启就能刷出海报、演职员和推荐列表。
			refreshed := applyMetadataSettings(reloadCtx, store, cfg, logger)
			// PROXY_HOST 变了也要换连接池，否则改了代理仍旧走老通道。
			if err := metadataHTTP.SetProxy(refreshed.ProxyHost); err != nil {
				return err
			}
			if err := siteTransport.SetProxy(refreshed.ProxyHost); err != nil {
				return err
			}
			_ = wallpaperCache.SetProxy(refreshed.ProxyHost)
			if notificationRuntime != nil {
				_ = notificationRuntime.SetProxy(refreshed.ProxyHost)
			}
			if err := metadataCoordinator.SetProviders(metadataProviders(refreshed, metadataHTTP)); err != nil {
				return err
			}
			mediaDiscover.SetTMDB(newTMDBClient(refreshed, metadataHTTP))
			return nil
		},
		SubscriptionHistory: store,
		TransferHistory:     store,
		Restart:             requestRestart,
		DownloaderSettings:  store, DownloadRequests: store, DownloadSubmissions: submissionService,
		DownloadTasks: downloadRuntime, DownloadOwners: store,
		Dashboard: dashboardRT,
		Scheduler: schedulerRT,
		Plugins:   pluginRegistry,
		Workflows: workflowRT,
		Sites:     store, SiteStatistics: store, SiteValidator: validateSite, ReloadSites: siteReloader.Reload,
		SiteCookieUpdater:  siteCookieUpdater,
		SiteCatalog:        &cookieCloudSiteDirectory{store: store, siteSvc: siteService},
		SiteIcons:          newSiteIconService(store, siteService),
		SiteProxyAvailable: siteTransport.HasProxy,
		ReloadDownloaders: func(ctx context.Context) error {
			return downloadRuntime.Reload(ctx, store, cfg.DownloaderTimeout, logger)
		},
		MediaServerSettings:  store,
		MediaServerClients:   mediaServerRuntime,
		MediaServerPlayback:  mediaServerRuntime,
		MediaServerLibraries: mediaServerRuntime,
		LocalMediaIndex:      mediaServerRuntime,
		MediaServerRemote:    mediaServerRuntime,
		ReloadMediaServers: func(ctx context.Context) error {
			if err := mediaServerRuntime.Reload(ctx, store, 0, logger); err != nil {
				return err
			}
			// V2 rebuilds the per-server schedules and re-initializes Scheduler
			// (SystemConfigKey.MediaServers is in Scheduler.CONFIG_WATCH).
			applySubscribeRefreshMode(environmentSettings)
			return applyMediaServerSyncSchedules(ctx, mediaServerRuntime, jobManager)
		},
		NotificationSettings: store,
		NotificationHistory:  store,
		ReloadNotificationTemplates: func(reloadCtx context.Context) error {
			var raw json.RawMessage
			found, loadErr := store.GetSetting(reloadCtx, database.NotificationTemplatesSettingKey, &raw)
			if loadErr != nil {
				return loadErr
			}
			if !found || len(raw) == 0 {
				raw = defaultNotificationTemplates()
			}
			return templateRuntime.Reload(raw)
		},
		ReloadNotificationSendTime: notificationSchedule.Reload,
		SiteUserDataEffects:        siteUserDataEffects,
		ReloadNotifications:        notificationRuntime.Reload,
		EnvironmentSettings:        environmentSettings,
		CookieCloud:                cookieCloud,
		WebPush:                    webPushDispatcherFrom(webPushSender),
		Storage:                    storageProvider,
		Subtitle:                   subtitleCoordinator,
		TransferTracker:            httpapi.NewTransferTracker(),
		Wallpapers:                 wallpaperCache,
		SystemMessages:             systemMessages,
	})
	routerHandler.Store(&handler)
	if schedulerRT != nil {
		schedulerRT.Configure(schedulerRuntimeExtras{
			EnvSettings: environmentSettings,
			Store:       store,
			Metadata:    metadataCoordinator,
			Discover:    mediaDiscover,
			EventBus:    eventBus,
			Plugins:     pluginRegistry,
			Workflows:   workflowRT,
			Logger:      logger,
			WallpaperRefresh: func(refreshCtx context.Context) (int, error) {
				h := routerHandler.Load()
				if h == nil || *h == nil {
					return 0, nil
				}
				wallpaperCache.Invalidate()
				req := httptest.NewRequest(http.MethodGet, "/api/v1/login/wallpapers", nil).WithContext(refreshCtx)
				rec := httptest.NewRecorder()
				(*h).ServeHTTP(rec, req)
				if rec.Code >= 400 {
					return 0, fmt.Errorf("壁纸预热响应异常: %d", rec.Code)
				}
				return wallpaperCache.CachedCount(), nil
			},
			ActiveSubscribeSearch: func(searchCtx context.Context) (int, error) {
				return activeSubscribeSearchRunner{
					store: store,
					enqueuePending: func(enqueueCtx context.Context) error {
						return jobManager.EnqueueSubscriptionSearchSweep(enqueueCtx)
					},
					searchOne:         subscriptionSearchHandler.SearchSubscriptionByID,
					bootstrapUsername: cfg.BootstrapUsername,
					logger:            logger,
				}.Run(searchCtx)
			},
		})
		schedulerRT.Start(ctx)
	}
	telegramMedia := newTelegramMediaServices(
		metadataCoordinator,
		mediaServerRuntime,
		siteService,
		store,
		submissionService,
		telegramOwnerUsername(ctx, store),
	)
	telegramBots := startTelegramBotsWithMedia(
		ctx, logger, notificationRuntime, siteService, store, telegramMedia,
	)
	if telegramBots != nil {
		defer telegramBots.Stop()
	}
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	serveErrors := make(chan error, 1)
	go func() {
		logger.Info("MoviePilot Go 已启动", "address", cfg.HTTPAddr)
		serveErrors <- server.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("关闭 HTTP 服务: %w", err)
		}
		if restartRequested.Load() && parentCtx.Err() == nil {
			return ErrRestartRequested
		}
		return nil
	case err := <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			if restartRequested.Load() && parentCtx.Err() == nil {
				return ErrRestartRequested
			}
			return nil
		}
		return fmt.Errorf("运行 HTTP 服务: %w", err)
	}
}

// newTMDBClient 按当前配置构造 TMDB 客户端；没配置密钥时返回 nil。
// V2 未配置 TMDB_API_KEY 时同样拿不到任何数据，我们也不假装能取到。
func newTMDBClient(cfg config.Config, client *metadata.HTTPClient) *metadata.TMDB {
	if cfg.TMDBToken == "" {
		return nil
	}
	return metadata.NewTMDB(client, cfg.TMDBBaseURL, cfg.TMDBToken)
}

// newDoubanClient 按当前配置构造豆瓣客户端；API Key/Secret 缺一不可。
func newDoubanClient(cfg config.Config, client *metadata.HTTPClient) *metadata.Douban {
	if cfg.DoubanAPIKey == "" || cfg.DoubanSecretKey == "" {
		return nil
	}
	return metadata.NewDouban(client, cfg.DoubanBaseURL, cfg.DoubanAPIKey, cfg.DoubanSecretKey)
}

// metadataProviders 组装识别层的数据源顺序：TMDB、豆瓣在前，Bangumi / AniList 兜底。
// 建协调器与运行期热替换（ReloadMetadata）共用，避免两条路径的排序/取舍漂移。
func metadataProviders(cfg config.Config, client *metadata.HTTPClient) []metadata.Provider {
	providers := make([]metadata.Provider, 0, 5)
	if tmdb := newTMDBClient(cfg, client); tmdb != nil {
		providers = append(providers, tmdb)
	}
	if douban := newDoubanClient(cfg, client); douban != nil {
		providers = append(providers, douban)
	}
	if cfg.TVDBAPIKey != "" {
		providers = append(providers, metadata.NewTVDB(client, cfg.TVDBBaseURL, cfg.TVDBAPIKey, cfg.TVDBAPIPin))
	}
	return append(providers,
		metadata.NewBangumi(client, cfg.BangumiBaseURL, cfg.BangumiToken),
		metadata.NewAniList(client, cfg.AniListEndpoint),
	)
}

// newMediaDiscover 构造「发现 / 推荐」列表门面，复用与识别层相同的元数据客户端。
// 未配置的来源保持为空客户端：对应接口返回空数组，不影响页面其余部分。
func newMediaDiscover(cfg config.Config, client *metadata.HTTPClient) *metadata.Discover {
	return metadata.NewDiscover(
		newTMDBClient(cfg, client),
		newDoubanClient(cfg, client),
		metadata.NewBangumi(client, cfg.BangumiBaseURL, cfg.BangumiToken),
		metadata.NewAniList(client, cfg.AniListEndpoint),
	)
}

// applyMetadataSettings 用系统设置里的媒体源配置补齐环境变量没给的部分。
// 返回补齐后的配置；设置库读不到时原样返回（环境变量仍然是权威来源）。
func applyMetadataSettings(ctx context.Context, store *database.Store, cfg config.Config, logger *slog.Logger) config.Config {
	// PROXY_HOST 先加载：它和 TMDB 密钥没有依赖关系，且 bangumi 这类源
	// 直连不通时（实测 api.bgm.tv 直连超时、经代理 1.4s 返回）必须有它才出数据。
	if proxy, err := loadSettingString(ctx, store, database.ProxyHostSettingKey); err == nil {
		if proxy != "" {
			cfg.ProxyHost = proxy
			logger.Info("已从系统设置加载出口代理", "proxy", proxy)
		}
	} else {
		logger.Warn("读取出口代理设置失败，沿用环境变量配置", "error", err)
	}
	if cfg.APIToken == "" {
		if savedToken, err := loadSettingString(ctx, store, "API_TOKEN"); err == nil && savedToken != "" {
			cfg.APIToken = savedToken
			logger.Info("已从系统设置加载 API_TOKEN")
		}
	}
	if cfg.TMDBToken != "" {
		return cfg
	}
	token, err := loadSettingString(ctx, store, database.TMDBAPIKeySettingKey)
	if err != nil {
		logger.Warn("读取 TMDB 密钥设置失败，TMDB 数据源保持未启用", "error", err)
		return cfg
	}
	if token == "" {
		return cfg
	}
	cfg.TMDBToken = token
	if domain, domainErr := loadSettingString(ctx, store, database.TMDBAPIDomainSettingKey); domainErr == nil && domain != "" {
		if base := tmdbBaseURLFromDomain(domain); base != "" {
			cfg.TMDBBaseURL = base
		}
	}
	logger.Info("已从系统设置加载 TMDB 密钥", "base_url", cfg.TMDBBaseURL)
	return cfg
}

// loadSettingString 读一个字符串型系统设置；不存在或类型不对都按空串处理。
func loadSettingString(ctx context.Context, store *database.Store, key string) (string, error) {
	var value any
	found, err := store.GetSetting(ctx, key, &value)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	text, _ := value.(string)
	return strings.TrimSpace(text), nil
}

// tmdbBaseURLFromDomain 把 V2 的 TMDB_API_DOMAIN（默认 api.themoviedb.org）
// 规范成我们客户端要的完整 base URL。
func tmdbBaseURLFromDomain(domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	if strings.HasPrefix(domain, "http://") || strings.HasPrefix(domain, "https://") {
		return strings.TrimRight(domain, "/")
	}
	return "https://" + strings.TrimRight(domain, "/")
}

func newMetadataCoordinator(
	cfg config.Config,
	client *metadata.HTTPClient,
	jsonCache metadata.JSONCache,
) (*metadata.Coordinator, error) {
	providers := metadataProviders(cfg, client)
	return metadata.NewCoordinator(providers, metadata.Options{
		Cache: jsonCache, CacheTTL: cfg.MetadataCacheTTL,
		RequestTimeout: cfg.MetadataTimeout, MaxResults: cfg.MetadataMaxResults,
		ProviderMinInterval: cfg.MetadataMinInterval,
		ProviderMaxBackoff:  cfg.MetadataMaxBackoff,
	})
}

func workerCountIfEnabled(enabled bool, count int) int {
	if !enabled {
		return 0
	}
	return count
}

const (
	siteRebuildNoticeSettingKey = "SiteRebuildNoticePending"
	siteRebuildNoticeEventKey   = "site-rebuild:049"
)

type siteRebuildNoticeStore interface {
	GetSetting(ctx context.Context, key string, target any) (bool, error)
	SetSetting(ctx context.Context, key string, value any, encrypted bool) error
	PublishNotificationHistory(ctx context.Context, plan notificationhistory.Plan) (bool, error)
}

func publishSiteRebuildNoticeIfPending(
	ctx context.Context,
	store siteRebuildNoticeStore,
	hub *httpapi.SystemMessageHub,
	logger *slog.Logger,
) {
	if store == nil {
		return
	}
	var notice struct {
		Pending bool   `json:"pending"`
		Title   string `json:"title"`
		Message string `json:"message"`
	}
	found, err := store.GetSetting(ctx, siteRebuildNoticeSettingKey, &notice)
	if err != nil || !found || !notice.Pending {
		return
	}
	title := strings.TrimSpace(notice.Title)
	if title == "" {
		title = "站点模块已重建"
	}
	text := strings.TrimSpace(notice.Message)
	if text == "" {
		text = "站点已重建，请重新添加站点"
	}
	if hub != nil {
		hub.Put("system", title, text, nil)
	}
	now := time.Now().UTC()
	source := "system"
	mtype := "系统"
	plan := notificationhistory.Plan{
		EventKey:    siteRebuildNoticeEventKey,
		Channel:     "system",
		Source:      &source,
		MType:       &mtype,
		Title:       &title,
		Text:        &text,
		PublishedAt: &now,
	}
	_, pubErr := store.PublishNotificationHistory(ctx, plan)
	if pubErr != nil && logger != nil {
		logger.Warn("写入站点重建通知历史失败", "error", pubErr)
	}
	if logger != nil {
		logger.Warn(text, "title", title)
	}
	if pubErr == nil {
		notice.Pending = false
		_ = store.SetSetting(ctx, siteRebuildNoticeSettingKey, notice, false)
	}
}
