package app

import (
	"context"
	"log/slog"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/scraper"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/subscriptionflow"
)

// syncAllRuntimeEnvSettings 将 EnvironmentSettings 中的全部 V2 运行期配置热同步到各领域包，
// 启动时与每次 `POST /api/v1/system/env` 修改后都会触发，确保页面改动即时生效。
func syncAllRuntimeEnvSettings(
	_ context.Context,
	env *config.EnvironmentSettings,
	dirMonitor *directoryMonitor,
	cookieCloud any,
	siteSvc *siteservice.DefaultService,
	logger *slog.Logger,
) {
	if env == nil {
		return
	}

	mediaExts := env.GetStringSlice("RMT_MEDIAEXT", nil)
	subExts := env.GetStringSlice("RMT_SUBEXT", nil)
	audioExts := env.GetStringSlice("RMT_AUDIOEXT", nil)
	tmpExts := env.GetStringSlice("DOWNLOAD_TMPEXT", nil)
	s0Names := env.GetStringSlice("RENAME_FORMAT_S0_NAMES", nil)
	defaultSub := env.GetString("DEFAULT_SUB", "zh-cn")

	organization.SetRuntimeConfig(organization.RuntimeConfig{
		MediaExts:  mediaExts,
		SubExts:    subExts,
		AudioExts:  audioExts,
		S0Names:    s0Names,
		DefaultSub: defaultSub,
	})
	media.SetVideoExtensions(mediaExts)

	bigMemory := env.GetBool("BIG_MEMORY_MODE", false)
	if bigMemory {
		database.SetRSSCacheItemsPerSite(database.BigMemoryRSSCacheItemsPerSite)
	} else {
		database.SetRSSCacheItemsPerSite(database.DefaultRSSCacheItemsPerSite)
	}

	metaCacheHours := env.GetInt("META_CACHE_EXPIRE", 0)
	if metaCacheHours <= 0 {
		if bigMemory {
			metaCacheHours = 72
		} else {
			metaCacheHours = 24
		}
	}
	metadata.SetRuntimeConfig(metadata.RuntimeConfig{
		AnimeGenreIDs:   env.GetIntSlice("ANIME_GENREIDS", []int{16}),
		MetaCacheHours:  metaCacheHours,
		RecognizeSource: env.GetString("RECOGNIZE_SOURCE", "themoviedb"),
	})

	if siteSvc != nil {
		if tr := siteSvc.Transport(); tr != nil {
			tr.SetFlareSolverrURL(env.GetString("FLARESOLVERR_URL", ""))
			tr.SetNoCacheSiteKeys(env.GetString("NO_CACHE_SITE_KEY", "m-team"))
		}
		if maxConc := env.GetInt("SEARCH_WORKERS", 0); maxConc > 0 {
			siteSvc.SetMaxConcurrency(maxConc)
		}
	}

	scrapSource := env.GetString("SCRAP_SOURCE", "themoviedb")
	scrapFollowTMDB := env.GetBool("SCRAP_FOLLOW_TMDB", true)
	tmdbOriginalImg := env.GetBool("TMDB_SCRAP_ORIGINAL_IMAGE", false)
	fanartEnable := env.GetBool("FANART_ENABLE", true)
	fanartLang := env.GetString("FANART_LANG", "zh,en")

	scraper.SetRuntimeConfig(scraper.RuntimeConfig{
		TMDBScrapOriginalImage: tmdbOriginalImg,
		ScrapSource:            scrapSource,
		ScrapFollowTMDB:        scrapFollowTMDB,
		FanartEnable:           fanartEnable,
		FanartLang:             fanartLang,
	})

	subscriptionflow.SetRuntimeConfig(subscriptionflow.RuntimeConfig{
		LocalExistsSearch:  env.GetBool("LOCAL_EXISTS_SEARCH", true),
		SearchMultipleName: env.GetBool("SEARCH_MULTIPLE_NAME", false),
		MaxSearchNameLimit: env.GetInt("MAX_SEARCH_NAME_LIMIT", 3),
	})

	transferThreads := env.GetInt("TRANSFER_THREADS", 1)
	if transferThreads <= 0 {
		transferThreads = 1
	}
	if dirMonitor != nil {
		dirMonitor.SetRuntimeConfig(directoryMonitorRuntimeConfig{
			DownloadTmpExts:  tmpExts,
			TransferThreads:  transferThreads,
			ScrapSource:      scrapSource,
			ScrapFollowTMDB:  scrapFollowTMDB,
			DownloadSubtitle: env.GetBool("DOWNLOAD_SUBTITLE", true),
		})
	}
	if setter, ok := cookieCloud.(interface {
		SetEnvSettings(*config.EnvironmentSettings)
	}); ok && setter != nil {
		setter.SetEnvSettings(env)
	}
	if logger != nil {
		logger.Debug("已热同步系统运行期配置",
			"media_exts", len(mediaExts),
			"transfer_threads", transferThreads,
			"scrap_source", scrapSource,
			"fanart_enable", fanartEnable,
			"global_image_cache_days", env.GetInt("GLOBAL_IMAGE_CACHE_DAYS", 7),
		)
	}
}
