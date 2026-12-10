package organization

import (
	"strings"
	"sync"
)

// V2 系统环境配置键常量（由 app 层从 config.EnvironmentSettings 热同步）。
const (
	EnvRMTMediaExt         = "RMT_MEDIAEXT"
	EnvRMTSubExt           = "RMT_SUBEXT"
	EnvRMTAudioExt         = "RMT_AUDIOEXT"
	EnvRenameFormatS0Names = "RENAME_FORMAT_S0_NAMES"
	EnvDefaultSub          = "DEFAULT_SUB"
)

// RuntimeConfig 承载运行期可热更新的整理扩展名与字幕/特别篇命名配置。
type RuntimeConfig struct {
	MediaExts  []string
	SubExts    []string
	AudioExts  []string
	S0Names    []string
	DefaultSub string
}

var (
	runtimeCfgMu sync.RWMutex
	runtimeCfg   = defaultRuntimeConfig()
)

func defaultRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{
		MediaExts: []string{
			".mp4", ".mkv", ".ts", ".iso", ".rmvb", ".avi", ".mov", ".mpeg", ".mpg",
			".wmv", ".3gp", ".asf", ".m4v", ".flv", ".m2ts", ".strm", ".tp", ".f4v",
		},
		SubExts: []string{".srt", ".ass", ".ssa", ".sup"},
		AudioExts: []string{
			".aac", ".ac3", ".amr", ".caf", ".cda", ".dsf", ".dff", ".kar",
			".m4a", ".mp1", ".mp2", ".mp3", ".mid", ".mod", ".mka", ".mpc",
			".nsf", ".ogg", ".pcm", ".rmi", ".s3m", ".snd", ".spx", ".tak",
			".tta", ".vqf", ".wav", ".wma", ".aifc", ".aiff", ".alac", ".adif",
			".adts", ".flac", ".midi", ".opus", ".sfalc",
		},
		S0Names:    []string{"Specials", "SPs"},
		DefaultSub: "zh-cn",
	}
}

// SetRuntimeConfig 热更新整理模块的扩展名与命名配置（并发安全）。
func SetRuntimeConfig(cfg RuntimeConfig) {
	def := defaultRuntimeConfig()
	next := RuntimeConfig{
		MediaExts:  normalizeExtList(cfg.MediaExts, def.MediaExts),
		SubExts:    normalizeExtList(cfg.SubExts, def.SubExts),
		AudioExts:  normalizeExtList(cfg.AudioExts, def.AudioExts),
		S0Names:    normalizeNonEmptyList(cfg.S0Names, def.S0Names),
		DefaultSub: strings.TrimSpace(cfg.DefaultSub),
	}
	if next.DefaultSub == "" {
		next.DefaultSub = def.DefaultSub
	}
	runtimeCfgMu.Lock()
	runtimeCfg = next
	runtimeCfgMu.Unlock()
}

// CurrentRuntimeConfig 返回当前生效的整理配置快照。
func CurrentRuntimeConfig() RuntimeConfig {
	runtimeCfgMu.RLock()
	defer runtimeCfgMu.RUnlock()
	return RuntimeConfig{
		MediaExts:  append([]string(nil), runtimeCfg.MediaExts...),
		SubExts:    append([]string(nil), runtimeCfg.SubExts...),
		AudioExts:  append([]string(nil), runtimeCfg.AudioExts...),
		S0Names:    append([]string(nil), runtimeCfg.S0Names...),
		DefaultSub: runtimeCfg.DefaultSub,
	}
}

// IsMediaExt 判断扩展名是否属于配置的媒体视频后缀（RMT_MEDIAEXT）。
func IsMediaExt(ext string) bool {
	return extInList(ext, CurrentRuntimeConfig().MediaExts)
}

// IsSubExt 判断扩展名是否属于配置的字幕后缀（RMT_SUBEXT）。
func IsSubExt(ext string) bool {
	return extInList(ext, CurrentRuntimeConfig().SubExts)
}

// IsAudioExt 判断扩展名是否属于配置的音轨后缀（RMT_AUDIOEXT）。
func IsAudioExt(ext string) bool {
	return extInList(ext, CurrentRuntimeConfig().AudioExts)
}

// IsScannableExt 判断扩展名是否为媒体、字幕或音轨之一。
func IsScannableExt(ext string) bool {
	cfg := CurrentRuntimeConfig()
	return extInList(ext, cfg.MediaExts) || extInList(ext, cfg.SubExts) || extInList(ext, cfg.AudioExts)
}

// DefaultSubTag 返回默认字幕语言标记（DEFAULT_SUB）。
func DefaultSubTag() string {
	return CurrentRuntimeConfig().DefaultSub
}

// S0FolderNames 返回第 0 季特别篇文件夹名称列表（RENAME_FORMAT_S0_NAMES）。
func S0FolderNames() []string {
	return CurrentRuntimeConfig().S0Names
}

func normalizeExtList(in, fallback []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		ext := strings.ToLower(strings.TrimSpace(raw))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		if _, dup := seen[ext]; dup {
			continue
		}
		seen[ext] = struct{}{}
		out = append(out, ext)
	}
	if len(out) == 0 {
		return append([]string(nil), fallback...)
	}
	return out
}

func normalizeNonEmptyList(in, fallback []string) []string {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if s := strings.TrimSpace(raw); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), fallback...)
	}
	return out
}

func extInList(ext string, list []string) bool {
	norm := strings.ToLower(strings.TrimSpace(ext))
	if norm == "" {
		return false
	}
	if !strings.HasPrefix(norm, ".") {
		norm = "." + norm
	}
	for _, item := range list {
		if item == norm {
			return true
		}
	}
	return false
}
