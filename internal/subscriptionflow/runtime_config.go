package subscriptionflow

import "sync"

// V2 订阅搜索运行期环境配置键。
const (
	EnvLocalExistsSearch  = "LOCAL_EXISTS_SEARCH"
	EnvSearchMultipleName = "SEARCH_MULTIPLE_NAME"
	EnvMaxSearchNameLimit = "MAX_SEARCH_NAME_LIMIT"
)

// RuntimeConfig 承载订阅搜索相关的运行期环境配置。
type RuntimeConfig struct {
	LocalExistsSearch  bool
	SearchMultipleName bool
	MaxSearchNameLimit int
}

var (
	subFlowRuntimeMu sync.RWMutex
	subFlowRuntime   = RuntimeConfig{
		LocalExistsSearch:  false,
		SearchMultipleName: false,
		MaxSearchNameLimit: 5,
	}
)

// SetRuntimeConfig 热更新订阅搜索运行期开关。
func SetRuntimeConfig(cfg RuntimeConfig) {
	if cfg.MaxSearchNameLimit <= 0 {
		cfg.MaxSearchNameLimit = 5
	}
	subFlowRuntimeMu.Lock()
	subFlowRuntime = cfg
	subFlowRuntimeMu.Unlock()
}

// CurrentRuntimeConfig 返回当前订阅搜索运行期配置快照。
func CurrentRuntimeConfig() RuntimeConfig {
	subFlowRuntimeMu.RLock()
	defer subFlowRuntimeMu.RUnlock()
	return subFlowRuntime
}
