package scraper

import (
	"strings"
	"sync"
)

// V2 刮削运行期环境配置键。
const (
	EnvTMDBScrapOriginalImage = "TMDB_SCRAP_ORIGINAL_IMAGE"
	EnvScrapSource            = "SCRAP_SOURCE"
	EnvScrapFollowTMDB        = "SCRAP_FOLLOW_TMDB"
	EnvFanartEnable           = "FANART_ENABLE"
	EnvFanartLang             = "FANART_LANG"
)

// RuntimeConfig 承载刮削模块的运行期热更新配置。
type RuntimeConfig struct {
	TMDBScrapOriginalImage bool
	ScrapSource            string
	ScrapFollowTMDB        bool
	FanartEnable           bool
	FanartLang             string
}

var (
	scraperRuntimeMu sync.RWMutex
	scraperRuntime   = RuntimeConfig{
		TMDBScrapOriginalImage: false,
		ScrapSource:            "themoviedb",
		ScrapFollowTMDB:        true,
		FanartEnable:           false,
		FanartLang:             "zh,en",
	}
)

// SetRuntimeConfig 热更新刮削运行期参数。
func SetRuntimeConfig(cfg RuntimeConfig) {
	next := cfg
	if strings.TrimSpace(next.ScrapSource) == "" {
		next.ScrapSource = "themoviedb"
	}
	if strings.TrimSpace(next.FanartLang) == "" {
		next.FanartLang = "zh,en"
	}
	scraperRuntimeMu.Lock()
	scraperRuntime = next
	scraperRuntimeMu.Unlock()
}

// CurrentRuntimeConfig 返回当前刮削运行期配置快照。
func CurrentRuntimeConfig() RuntimeConfig {
	scraperRuntimeMu.RLock()
	defer scraperRuntimeMu.RUnlock()
	return scraperRuntime
}

// TMDBImageSize 根据 TMDB_SCRAP_ORIGINAL_IMAGE 返回 TMDB 图片尺寸段（"original" 或 "w500"）。
func TMDBImageSize() string {
	if CurrentRuntimeConfig().TMDBScrapOriginalImage {
		return "original"
	}
	return "w500"
}
