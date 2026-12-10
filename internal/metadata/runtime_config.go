package metadata

import (
	"strings"
	"sync"
	"time"
)

// V2 元数据运行期环境配置键。
const (
	EnvAnimeGenreIDs   = "ANIME_GENREIDS"
	EnvMetaCacheExpire = "META_CACHE_EXPIRE"
	EnvRecognizeSource = "RECOGNIZE_SOURCE"
)

// RuntimeConfig 承载运行期热同步的元数据识别与缓存配置。
type RuntimeConfig struct {
	AnimeGenreIDs   []int
	MetaCacheHours  int
	RecognizeSource string
}

var (
	metaRuntimeMu sync.RWMutex
	metaRuntime   = RuntimeConfig{
		AnimeGenreIDs:   []int{16},
		MetaCacheHours:  24,
		RecognizeSource: "themoviedb",
	}
)

// SetRuntimeConfig 热更新动漫类型 ID、元数据缓存过期时长与识别数据源。
func SetRuntimeConfig(cfg RuntimeConfig) {
	next := RuntimeConfig{
		AnimeGenreIDs:   append([]int(nil), cfg.AnimeGenreIDs...),
		MetaCacheHours:  cfg.MetaCacheHours,
		RecognizeSource: strings.ToLower(strings.TrimSpace(cfg.RecognizeSource)),
	}
	if len(next.AnimeGenreIDs) == 0 {
		next.AnimeGenreIDs = []int{16}
	}
	if next.MetaCacheHours <= 0 {
		next.MetaCacheHours = 24
	}
	if next.RecognizeSource == "" {
		next.RecognizeSource = "themoviedb"
	}
	metaRuntimeMu.Lock()
	metaRuntime = next
	metaRuntimeMu.Unlock()
}

// AnimeGenreIDs 返回配置的动漫类型 TMDB Genre ID 列表（ANIME_GENREIDS）。
func AnimeGenreIDs() []int {
	metaRuntimeMu.RLock()
	defer metaRuntimeMu.RUnlock()
	return append([]int(nil), metaRuntime.AnimeGenreIDs...)
}

// IsAnimeGenre 判断给定的 TMDB 类型 ID 集合是否命中 ANIME_GENREIDS。
func IsAnimeGenre(genreIDs []int) bool {
	if len(genreIDs) == 0 {
		return false
	}
	metaRuntimeMu.RLock()
	targets := metaRuntime.AnimeGenreIDs
	metaRuntimeMu.RUnlock()
	for _, g := range genreIDs {
		for _, t := range targets {
			if g == t {
				return true
			}
		}
	}
	return false
}

// MetaCacheTTL 返回元数据识别缓存的有效期（META_CACHE_EXPIRE 小时）。
func MetaCacheTTL() time.Duration {
	metaRuntimeMu.RLock()
	hours := metaRuntime.MetaCacheHours
	metaRuntimeMu.RUnlock()
	if hours <= 0 {
		hours = 24
	}
	return time.Duration(hours) * time.Hour
}

// RecognizeSource 返回当前主识别数据源（RECOGNIZE_SOURCE）。
func RecognizeSource() string {
	metaRuntimeMu.RLock()
	src := metaRuntime.RecognizeSource
	metaRuntimeMu.RUnlock()
	if src == "" {
		return "themoviedb"
	}
	return src
}
