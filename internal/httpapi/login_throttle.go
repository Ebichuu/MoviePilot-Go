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
	directHost := stripHostPort(raw)
	if directHost == "" {
		return ""
	}
	// 仅当直连对端来自本机回环或内网反向代理（如 Nginx/Caddy/Docker 网关）时，
	// 才从 X-Forwarded-For / X-Real-IP 提取真实来访客户端 IP，防止反向代理下所有用户共享代理 IP 互相锁死；
	// 直连公网对端始终忽略转发头，防止攻击者伪造 X-Forwarded-For 绕过限流。
	if r != nil && isTrustedProxyHost(directHost) {
		if forwarded := forwardedClientHost(r); forwarded != "" {
			return forwarded
		}
	}
	return directHost
}

func stripHostPort(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return strings.TrimSpace(host)
	}
	return strings.Trim(raw, "[]")
}

func isTrustedProxyHost(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func forwardedClientHost(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		var fallback string
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := stripHostPort(parts[i])
			ip := net.ParseIP(candidate)
			if ip == nil {
				continue
			}
			if fallback == "" {
				fallback = ip.String()
			}
			// 从右向左选取第一个非代理（公网）地址，防止客户端在左侧注入伪造 IP。
			if !isTrustedProxyHost(ip.String()) {
				return ip.String()
			}
		}
		// 若全链路均为内网地址（局域网反代访问），取最左侧合法客户端 IP。
		for _, part := range parts {
			candidate := stripHostPort(part)
			if ip := net.ParseIP(candidate); ip != nil {
				return ip.String()
			}
		}
		if fallback != "" {
			return fallback
		}
	}
	if realIP := stripHostPort(r.Header.Get("X-Real-IP")); realIP != "" {
		if ip := net.ParseIP(realIP); ip != nil {
			return ip.String()
		}
	}
	return ""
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

func (t *LoginThrottle) entryExpired(entry *loginThrottleEntry, now time.Time) bool {
	if entry == nil {
		return true
	}
	ttl := t.ttl
	if ttl <= 0 {
		ttl = loginThrottleTTL
	}
	if entry.updatedAt.IsZero() {
		return false
	}
	return !now.Before(entry.lockedUntil) && now.Sub(entry.updatedAt) >= ttl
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
	if t.entryExpired(entry, now) {
		delete(t.entries, key)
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
	if !ok || t.entryExpired(entry, now) {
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
