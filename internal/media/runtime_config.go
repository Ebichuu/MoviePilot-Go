package media

import (
	"strings"
	"sync"
)

// EnvRMTMediaExt 对应 V2 `RMT_MEDIAEXT` 媒体文件后缀配置键。
const EnvRMTMediaExt = "RMT_MEDIAEXT"

var (
	videoExtMu  sync.RWMutex
	videoExtMap = defaultVideoExtMap()
)

func defaultVideoExtMap() map[string]struct{} {
	defaults := []string{
		".mp4", ".mkv", ".ts", ".iso", ".rmvb", ".avi", ".mov", ".mpeg", ".mpg",
		".wmv", ".3gp", ".asf", ".m4v", ".flv", ".m2ts", ".strm", ".tp", ".f4v",
	}
	m := make(map[string]struct{}, len(defaults))
	for _, ext := range defaults {
		m[ext] = struct{}{}
	}
	return m
}

// SetVideoExtensions 根据 RMT_MEDIAEXT 热更新解析器识别的媒体文件后缀列表。
func SetVideoExtensions(exts []string) {
	next := make(map[string]struct{}, len(exts))
	for _, raw := range exts {
		ext := strings.ToLower(strings.TrimSpace(raw))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		next[ext] = struct{}{}
	}
	if len(next) == 0 {
		next = defaultVideoExtMap()
	}
	videoExtMu.Lock()
	videoExtMap = next
	videoExtMu.Unlock()
}

// IsVideoExtension 判断给定后缀是否属于配置的媒体文件后缀（RMT_MEDIAEXT）。
func IsVideoExtension(ext string) bool {
	norm := strings.ToLower(strings.TrimSpace(ext))
	if norm == "" {
		return false
	}
	if !strings.HasPrefix(norm, ".") {
		norm = "." + norm
	}
	videoExtMu.RLock()
	_, ok := videoExtMap[norm]
	videoExtMu.RUnlock()
	return ok
}
