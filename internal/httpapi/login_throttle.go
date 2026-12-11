package httpapi

import (
	"context"
	"math"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	loginThrottleMaxFailures   = 5
	loginThrottleBaseLock      = 30 * time.Second
	loginThrottleMaxLock       = 15 * time.Minute
	loginThrottleTTL           = time.Hour
	loginThrottleMaxItems      = 4096
	loginThrottleMaxBackoffExp = 20
)

type directRemoteAddrKey struct{}

// captureDirectRemoteAddr 在 middleware.RealIP 改写 r.RemoteAddr 之前保存直连对端地址，
// 防止攻击者伪造 X-Forwarded-For 绕过登录防爆破限流。
func captureDirectRemoteAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), directRemoteAddrKey{}, r.RemoteAddr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func directClientHost(r *http.Request) string {
	raw := ""
	if r != nil {
		if stored, ok := r.Context().Value(directRemoteAddrKey{}).(string); ok && strings.TrimSpace(stored) != "" {
			raw = stored
		} else {
			raw = r.RemoteAddr
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return strings.TrimSpace(host)
	}
	return raw
}

// LoginThrottleKey 以 (直连客户端地址, 归一化用户名) 作为登录防爆破限流键。
type LoginThrottleKey struct {
	ClientHost string
	Username   string
}

// BuildLoginThrottleKey 构造登录防爆破键：不信任 X-Forwarded-For，用户名按小写归一化。
func BuildLoginThrottleKey(clientHost, username string) LoginThrottleKey {
	return LoginThrottleKey{
		ClientHost: strings.TrimSpace(clientHost),
		Username:   strings.ToLower(strings.TrimSpace(username)),
	}
}

type loginThrottleEntry struct {
	failures    int
	lockedUntil time.Time
	updatedAt   time.Time
}

// LoginThrottle 是进程内登录防爆破限流器（对齐 V3 2165475dd）：
// 同一 (直连地址, 用户名) 连续失败 5 次锁定 30 秒，后续每次失败锁定时长翻倍，上限 15 分钟；
// 密码正确触发 MFA 挑战不计失败，登录成功后立即清除记录。
type LoginThrottle struct {
	mu          sync.Mutex
	maxFailures int
	baseLock    time.Duration
	maxLock     time.Duration
	ttl         time.Duration
	maxItems    int
	now         func() time.Time
	entries     map[LoginThrottleKey]*loginThrottleEntry
}

// NewLoginThrottle 创建使用默认阈值的登录防爆破限流器。
func NewLoginThrottle() *LoginThrottle {
	return &LoginThrottle{
		maxFailures: loginThrottleMaxFailures,
		baseLock:    loginThrottleBaseLock,
		maxLock:     loginThrottleMaxLock,
		ttl:         loginThrottleTTL,
		maxItems:    loginThrottleMaxItems,
		now:         time.Now,
		entries:     make(map[LoginThrottleKey]*loginThrottleEntry),
	}
}

// RetryAfter 返回当前键仍需等待的秒数（向上取整），0 表示允许尝试。
func (t *LoginThrottle) RetryAfter(key LoginThrottleKey) int {
	if t == nil {
		return 0
	}
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[key]
	if !ok {
		return 0
	}
	remaining := entry.lockedUntil.Sub(now)
	if remaining <= 0 {
		return 0
	}
	return int(math.Ceil(remaining.Seconds()))
}

// RecordFailure 记录一次真实凭据失败，返回本次施加的锁定秒数（0 表示尚未触发锁定）。
func (t *LoginThrottle) RecordFailure(key LoginThrottleKey) int {
	if t == nil {
		return 0
	}
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[LoginThrottleKey]*loginThrottleEntry)
	}
	entry, ok := t.entries[key]
	if !ok {
		entry = &loginThrottleEntry{}
		t.entries[key] = entry
	}
	entry.failures++
	entry.updatedAt = now
	lockSeconds := 0
	maxFailures := t.maxFailures
	if maxFailures < 1 {
		maxFailures = loginThrottleMaxFailures
	}
	baseLock := t.baseLock
	if baseLock <= 0 {
		baseLock = loginThrottleBaseLock
	}
	maxLock := t.maxLock
	if maxLock < baseLock {
		maxLock = baseLock
	}
	if entry.failures >= maxFailures {
		exp := min(entry.failures-maxFailures, loginThrottleMaxBackoffExp)
		lockDur := baseLock << exp
		if lockDur <= 0 || lockDur > maxLock {
			lockDur = maxLock
		}
		entry.lockedUntil = now.Add(lockDur)
		lockSeconds = int(math.Ceil(lockDur.Seconds()))
	}
	t.cleanupLocked(now)
	return lockSeconds
}

// RecordSuccess 登录成功后清除该键的失败计数与锁定状态。
func (t *LoginThrottle) RecordSuccess(key LoginThrottleKey) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.entries, key)
	t.mu.Unlock()
}

func (t *LoginThrottle) clock() time.Time {
	if t != nil && t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *LoginThrottle) cleanupLocked(now time.Time) {
	ttl := t.ttl
	if ttl <= 0 {
		ttl = loginThrottleTTL
	}
	for k, e := range t.entries {
		if !e.lockedUntil.After(now) && now.Sub(e.updatedAt) > ttl {
			delete(t.entries, k)
		}
	}
	maxItems := t.maxItems
	if maxItems <= 0 {
		maxItems = loginThrottleMaxItems
	}
	overflow := len(t.entries) - maxItems
	if overflow <= 0 {
		return
	}
	type item struct {
		key       LoginThrottleKey
		updatedAt time.Time
	}
	ordered := make([]item, 0, len(t.entries))
	for k, e := range t.entries {
		ordered = append(ordered, item{key: k, updatedAt: e.updatedAt})
	}
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].updatedAt.Before(ordered[j].updatedAt)
	})
	for i := 0; i < overflow && i < len(ordered); i++ {
		delete(t.entries, ordered[i].key)
	}
}
