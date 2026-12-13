package transport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport/internal/netconn"
)

const (
	DefaultUserAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	DefaultLoginCooldown = 15 * time.Minute
	DefaultBaseCooldown  = 1 * time.Minute
	DefaultMaxCooldown   = 15 * time.Minute
)

// Request 描述通过唯一出口发出的一次站点请求。
type Request struct {
	SiteID       int
	SiteName     string
	BaseURL      string
	PathOrURL    string
	Method       string
	Query        url.Values
	Headers      http.Header
	Body         []byte
	ContentType  string
	Cookie       string
	APIKey       string
	APIKeyHeader string // 默认 x-api-key
	Token        string
	UserAgent    string
	Referer      string
	Proxy        bool
	Timeout      time.Duration
	MaxBodyBytes int64
	RateLimit    site.RateLimit
	AuthCheck    *site.AuthCheckRule
	NoRedirect   bool
	// SkipPauseCheck 允许测试连接或刷新 Cookie 绕过暂停直接探测。
	SkipPauseCheck bool
	// BypassAuthCheck 跳过登录页 HTML 特征检测（例如下载二进制或登录页本身）。
	BypassAuthCheck bool
}

// Response 描述出口返回的统一响应与分类状态。
type Response struct {
	StatusCode   int
	FinalURL     string
	Headers      http.Header
	Body         []byte
	ETag         string
	LastModified string
	Cookies      []*http.Cookie
	Status       site.Status
	Message      string
	Err          error
}

// RawDoFunc 允许在单测和页面样本回放中替换底层网络调用。
type RawDoFunc func(
	ctx context.Context,
	method string,
	endpoint string,
	headers http.Header,
	body []byte,
	maxBodyBytes int64,
	timeout time.Duration,
	noRedirect bool,
) (RawResponse, error)

// RawResponse 对外暴露给回放/单测桩的最小响应结构。
type RawResponse struct {
	StatusCode   int
	FinalURL     string
	Headers      http.Header
	Body         []byte
	ETag         string
	LastModified string
	Cookies      []*http.Cookie
}

// Option 配置 Transport 行为。
type Option func(*Transport)

// WithLogger 设置日志记录器。
func WithLogger(logger *slog.Logger) Option {
	return func(t *Transport) {
		if logger != nil {
			t.logger = logger
		}
	}
}

// WithClock 替换时钟以便单测控制冷却时间。
func WithClock(now func() time.Time) Option {
	return func(t *Transport) {
		if now != nil {
			t.now = now
		}
	}
}

// WithRawDo 注入假底层网络执行器（用于页面样本回放和单元测试）。
func WithRawDo(fn RawDoFunc) Option {
	return func(t *Transport) {
		t.rawDo = fn
	}
}

type siteSlot struct {
	gate        chan struct{}
	rateMu      sync.Mutex
	windowStart time.Time
	windowCount int
	lastRequest time.Time
}

type pauseEntry struct {
	status              site.Status
	reason              string
	pausedUntil         time.Time
	consecutiveFailures int
	halfOpenInFlight    bool
}

// Transport 是整个程序唯一的站点访问出口。
type Transport struct {
	conn   *netconn.Client
	rawDo  RawDoFunc
	logger *slog.Logger
	now    func() time.Time

	slotsMu sync.Mutex
	slots   map[int]*siteSlot

	pauseMu sync.Mutex
	pauses  map[int]*pauseEntry

	noCacheMu       sync.RWMutex
	noCacheSiteKeys map[string]struct{}
}

// New 创建唯一站点访问出口。
func New(workers int, timeout time.Duration, maxBodyBytes int64, opts ...Option) (*Transport, error) {
	conn, err := netconn.NewClient(workers, timeout, maxBodyBytes)
	if err != nil {
		return nil, err
	}
	t := &Transport{
		conn:            conn,
		logger:          slog.Default(),
		now:             time.Now,
		slots:           make(map[int]*siteSlot),
		pauses:          make(map[int]*pauseEntry),
		noCacheSiteKeys: map[string]struct{}{"m-team": {}},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t, nil
}

// SetProxy 配置站点代理地址。
func (t *Transport) SetProxy(proxyURL string) error {
	if t == nil || t.conn == nil {
		return errors.New("站点出口未初始化")
	}
	return t.conn.SetProxy(proxyURL)
}

// HasProxy 返回是否配置了站点代理。
func (t *Transport) HasProxy() bool {
	return t != nil && t.conn != nil && t.conn.HasProxy()
}

// SetAllowPrivateHosts 设置是否允许访问内网站点地址。
func (t *Transport) SetAllowPrivateHosts(allow bool) {
	if t != nil && t.conn != nil {
		t.conn.SetAllowPrivateHosts(allow)
	}
}

// SetFlareSolverrURL 配置 FlareSolverr 地址。
func (t *Transport) SetFlareSolverrURL(rawURL string) {
	if t != nil && t.conn != nil {
		t.conn.SetFlareSolverrURL(rawURL)
	}
}

// FlareSolverrURL 返回 FlareSolverr 地址。
func (t *Transport) FlareSolverrURL() string {
	if t == nil || t.conn == nil {
		return ""
	}
	return t.conn.FlareSolverrURL()
}

// SetNoCacheSiteKeys 更新不缓存种子结果的站点关键词集合。
func (t *Transport) SetNoCacheSiteKeys(raw string) {
	if t == nil {
		return
	}
	next := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if k := strings.ToLower(strings.TrimSpace(part)); k != "" {
			next[k] = struct{}{}
		}
	}
	t.noCacheMu.Lock()
	t.noCacheSiteKeys = next
	t.noCacheMu.Unlock()
}

// IsNoCacheSite 判断站点名称或域名是否命中 NO_CACHE_SITE_KEY。
func (t *Transport) IsNoCacheSite(siteKey string) bool {
	if t == nil {
		return false
	}
	needle := strings.ToLower(strings.TrimSpace(siteKey))
	if needle == "" {
		return false
	}
	t.noCacheMu.RLock()
	defer t.noCacheMu.RUnlock()
	for k := range t.noCacheSiteKeys {
		if strings.Contains(needle, k) {
			return true
		}
	}
	return false
}

// CloseIdleConnections 释放空闲连接。
func (t *Transport) CloseIdleConnections() {
	if t != nil && t.conn != nil {
		t.conn.CloseIdleConnections()
	}
}

// SiteState 返回站点当前暂停与失败状态。
// 从未发起过探测/请求的站点返回 StatusUnknown（未验证），避免误报"成功"。
func (t *Transport) SiteState(siteID int) site.SiteRuntimeState {
	if t == nil || siteID <= 0 {
		return site.SiteRuntimeState{SiteID: siteID, Status: site.StatusUnknown}
	}
	t.pauseMu.Lock()
	defer t.pauseMu.Unlock()
	entry := t.pauses[siteID]
	if entry == nil {
		return site.SiteRuntimeState{SiteID: siteID, Status: site.StatusUnknown}
	}
	now := t.now()
	if !entry.pausedUntil.IsZero() && now.Before(entry.pausedUntil) {
		return site.SiteRuntimeState{
			SiteID:              siteID,
			Status:              site.StatusPaused,
			Reason:              entry.reason,
			PausedUntil:         entry.pausedUntil,
			ConsecutiveFailures: entry.consecutiveFailures,
			HalfOpenInFlight:    entry.halfOpenInFlight,
		}
	}
	if entry.consecutiveFailures > 0 {
		return site.SiteRuntimeState{
			SiteID:              siteID,
			Status:              entry.status,
			Reason:              entry.reason,
			PausedUntil:         entry.pausedUntil,
			ConsecutiveFailures: entry.consecutiveFailures,
			HalfOpenInFlight:    entry.halfOpenInFlight,
		}
	}
	return site.SiteRuntimeState{SiteID: siteID, Status: site.StatusOK}
}

// AllSiteStates 返回所有存在状态记录的站点状态。
func (t *Transport) AllSiteStates() map[int]site.SiteRuntimeState {
	result := make(map[int]site.SiteRuntimeState)
	if t == nil {
		return result
	}
	t.pauseMu.Lock()
	ids := make([]int, 0, len(t.pauses))
	for id := range t.pauses {
		ids = append(ids, id)
	}
	t.pauseMu.Unlock()
	for _, id := range ids {
		result[id] = t.SiteState(id)
	}
	return result
}

// ResetSiteState 清除站点暂停与失败计数（例如用户更新 Cookie/API Key 或重载后）。
func (t *Transport) ResetSiteState(siteID int) {
	if t == nil || siteID <= 0 {
		return
	}
	t.pauseMu.Lock()
	delete(t.pauses, siteID)
	t.pauseMu.Unlock()
}

// RecordOutcome 允许上层（如驱动解析出 JSON 里的"未登录"错误码）上报状态以驱动暂停状态机。
func (t *Transport) RecordOutcome(siteID int, status site.Status, reason string) {
	if t == nil || siteID <= 0 {
		return
	}
	if status == site.StatusUnknown {
		t.ResetSiteState(siteID)
		return
	}
	if !status.IsFailure() {
		t.recordSuccess(siteID)
		return
	}
	if status == site.StatusNeedLogin ||
		status == site.StatusCloudflare ||
		status == site.StatusRateLimited ||
		status == site.StatusNetworkError {
		t.recordFailure(siteID, status, reason)
	}
}

// Do 按计划第六节的 6 步顺序执行一次站点请求。
func (t *Transport) Do(ctx context.Context, req Request) Response {
	if t == nil {
		return Response{Status: site.StatusNetworkError, Message: "站点出口未初始化", Err: errors.New("站点出口未初始化")}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// 1. 组装 URL 与请求头，校验敏感与非法字符。
	endpoint, err := resolveEndpoint(req.BaseURL, req.PathOrURL, req.Query)
	if err != nil {
		return Response{Status: site.StatusNetworkError, Message: err.Error(), Err: err}
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	headers, err := buildRequestHeaders(req, endpoint)
	if err != nil {
		return Response{Status: site.StatusNetworkError, Message: err.Error(), Err: err}
	}

	// 2. 站点暂停检查：暂停中直接返回 StatusPaused；冷却到期只放 1 个探测请求。
	halfOpen := false
	if req.SiteID > 0 && !req.SkipPauseCheck {
		allowed, isHalfOpen, reason, until := t.acquirePauseGate(req.SiteID)
		if !allowed {
			msg := "站点已暂停"
			if reason != "" {
				msg = fmt.Sprintf("站点已暂停（%s，预计 %s 后重试）", reason, until.Format("15:04:05"))
			}
			return Response{
				Status:  site.StatusPaused,
				Message: msg,
				Err:     errors.New(msg),
			}
		}
		halfOpen = isHalfOpen
	}
	if halfOpen {
		defer t.releaseHalfOpen(req.SiteID)
	}

	// 3. 单站点串行互斥 + 按站点流控限频。
	if req.SiteID > 0 {
		slot := t.siteSlot(req.SiteID)
		select {
		case slot.gate <- struct{}{}:
			defer func() { <-slot.gate }()
		case <-ctx.Done():
			return Response{Status: site.StatusNetworkError, Message: ctx.Err().Error(), Err: ctx.Err()}
		}
		if err := slot.waitRateLimit(ctx, req.RateLimit, t.now); err != nil {
			return Response{Status: site.StatusNetworkError, Message: err.Error(), Err: err}
		}
	}

	// 4. 代理路由。
	reqCtx := netconn.WithProxy(ctx, req.Proxy)

	// 5. 执行受控底层请求（超时、防内网、响应体上限、IPv6 回退、apex ↔ www、FlareSolverr）。
	raw, err := t.executeRaw(reqCtx, method, endpoint, headers, req.Body, req.MaxBodyBytes, req.Timeout, req.NoRedirect)
	if err != nil {
		safeMsg := RedactString(err.Error(), req.Cookie, req.APIKey, req.Token)
		if req.SiteID > 0 && !errors.Is(err, context.Canceled) {
			t.recordFailure(req.SiteID, site.StatusNetworkError, safeMsg)
		}
		t.logger.Warn("站点请求失败",
			"site_id", req.SiteID,
			"site", req.SiteName,
			"method", method,
			"url", RedactURL(endpoint),
			"error", safeMsg,
		)
		return Response{
			Status:  site.StatusNetworkError,
			Message: safeMsg,
			Err:     errors.New(safeMsg),
		}
	}

	// 6. 分类响应状态并更新暂停状态机。
	status, msg := classifyResponse(raw, req.AuthCheck, req.BypassAuthCheck)
	resp := Response{
		StatusCode:   raw.StatusCode,
		FinalURL:     raw.FinalURL,
		Headers:      raw.Headers,
		Body:         raw.Body,
		ETag:         raw.ETag,
		LastModified: raw.LastModified,
		Cookies:      raw.Cookies,
		Status:       status,
		Message:      msg,
	}
	if status.IsFailure() {
		resp.Err = errors.New(msg)
		if req.SiteID > 0 {
			t.recordFailure(req.SiteID, status, msg)
		}
		t.logger.Warn("站点响应异常",
			"site_id", req.SiteID,
			"site", req.SiteName,
			"method", method,
			"url", RedactURL(endpoint),
			"http_status", raw.StatusCode,
			"status", string(status),
			"reason", msg,
		)
	} else if req.SiteID > 0 {
		t.recordSuccess(req.SiteID)
	}
	return resp
}

func (t *Transport) executeRaw(
	ctx context.Context,
	method string,
	endpoint string,
	headers http.Header,
	body []byte,
	maxBodyBytes int64,
	timeout time.Duration,
	noRedirect bool,
) (RawResponse, error) {
	if t.rawDo != nil {
		return t.rawDo(ctx, method, endpoint, headers, body, maxBodyBytes, timeout, noRedirect)
	}
	raw, err := t.conn.Do(ctx, method, endpoint, headers, body, maxBodyBytes, timeout, noRedirect)
	if err != nil {
		return RawResponse{}, err
	}
	return RawResponse{
		StatusCode:   raw.StatusCode,
		FinalURL:     raw.FinalURL,
		Headers:      raw.Headers,
		Body:         raw.Body,
		ETag:         raw.ETag,
		LastModified: raw.LastModified,
		Cookies:      raw.Cookies,
	}, nil
}

func (t *Transport) siteSlot(siteID int) *siteSlot {
	t.slotsMu.Lock()
	defer t.slotsMu.Unlock()
	slot := t.slots[siteID]
	if slot == nil {
		slot = &siteSlot{gate: make(chan struct{}, 1)}
		t.slots[siteID] = slot
	}
	return slot
}

func (s *siteSlot) waitRateLimit(ctx context.Context, rl site.RateLimit, nowFn func() time.Time) error {
	if rl.IntervalSeconds <= 0 && rl.Count <= 0 && rl.QPS <= 0 {
		return nil
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()

	now := nowFn()
	var wait time.Duration

	if rl.QPS > 0 {
		minGap := time.Second / time.Duration(rl.QPS)
		if minGap < time.Millisecond {
			minGap = time.Millisecond
		}
		if !s.lastRequest.IsZero() {
			if elapsed := now.Sub(s.lastRequest); elapsed < minGap {
				wait = minGap - elapsed
			}
		}
	}

	if rl.IntervalSeconds > 0 {
		window := time.Duration(rl.IntervalSeconds) * time.Second
		limit := rl.Count
		if limit <= 0 {
			limit = 1
		}
		if s.windowStart.IsZero() || now.Sub(s.windowStart) >= window {
			s.windowStart = now
			s.windowCount = 0
		}
		if s.windowCount >= limit {
			windowWait := window - now.Sub(s.windowStart)
			if windowWait > wait {
				wait = windowWait
			}
		}
	}

	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
		now = nowFn()
		if rl.IntervalSeconds > 0 {
			window := time.Duration(rl.IntervalSeconds) * time.Second
			if now.Sub(s.windowStart) >= window {
				s.windowStart = now
				s.windowCount = 0
			}
		}
	}

	s.lastRequest = now
	if rl.IntervalSeconds > 0 {
		s.windowCount++
	}
	return nil
}

func (t *Transport) acquirePauseGate(siteID int) (allowed bool, halfOpen bool, reason string, until time.Time) {
	t.pauseMu.Lock()
	defer t.pauseMu.Unlock()
	entry := t.pauses[siteID]
	if entry == nil || entry.pausedUntil.IsZero() {
		return true, false, "", time.Time{}
	}
	now := t.now()
	if now.Before(entry.pausedUntil) {
		return false, false, entry.reason, entry.pausedUntil
	}
	// 冷却已到期：半开状态，仅允许 1 个请求试探。
	if entry.halfOpenInFlight {
		return false, false, "恢复探测进行中", now.Add(5 * time.Second)
	}
	entry.halfOpenInFlight = true
	return true, true, "", time.Time{}
}

func (t *Transport) releaseHalfOpen(siteID int) {
	t.pauseMu.Lock()
	defer t.pauseMu.Unlock()
	if entry := t.pauses[siteID]; entry != nil {
		entry.halfOpenInFlight = false
	}
}

func (t *Transport) recordSuccess(siteID int) {
	if siteID <= 0 {
		return
	}
	t.pauseMu.Lock()
	t.pauses[siteID] = &pauseEntry{
		status: site.StatusOK,
	}
	t.pauseMu.Unlock()
}

func (t *Transport) recordFailure(siteID int, status site.Status, reason string) {
	t.pauseMu.Lock()
	defer t.pauseMu.Unlock()
	entry := t.pauses[siteID]
	if entry == nil {
		entry = &pauseEntry{}
		t.pauses[siteID] = entry
	}
	entry.consecutiveFailures++
	entry.status = status
	entry.reason = reason
	entry.halfOpenInFlight = false

	now := t.now()
	switch status {
	case site.StatusNeedLogin:
		// 判断出 Cookie 失效立即暂停该站，避免过期 Cookie 反复请求被封号。
		entry.pausedUntil = now.Add(DefaultLoginCooldown)
	case site.StatusCloudflare, site.StatusRateLimited:
		cooldown := DefaultBaseCooldown * time.Duration(1<<min(entry.consecutiveFailures-1, 4))
		if cooldown > DefaultMaxCooldown {
			cooldown = DefaultMaxCooldown
		}
		entry.pausedUntil = now.Add(cooldown)
	default:
		// 网络错误/5xx 连续失败 2 次及以上或退避后再次失败进入暂停。
		if entry.consecutiveFailures >= 2 || !entry.pausedUntil.IsZero() {
			cooldown := DefaultBaseCooldown * time.Duration(1<<min(entry.consecutiveFailures-1, 4))
			if cooldown > DefaultMaxCooldown {
				cooldown = DefaultMaxCooldown
			}
			entry.pausedUntil = now.Add(cooldown)
		}
	}
}

func classifyResponse(raw RawResponse, authCheck *site.AuthCheckRule, bypassAuth bool) (site.Status, string) {
	if netconn.IsCloudflareChallenge(raw.StatusCode, raw.Headers, raw.Body) {
		return site.StatusCloudflare, fmt.Sprintf("被 Cloudflare 拦截（HTTP %d）", raw.StatusCode)
	}
	if raw.StatusCode == http.StatusTooManyRequests {
		return site.StatusRateLimited, "触发站点限流（HTTP 429）"
	}
	if raw.StatusCode == http.StatusUnauthorized || raw.StatusCode == http.StatusForbidden {
		return site.StatusNeedLogin, fmt.Sprintf("需要登录或鉴权失败（HTTP %d）", raw.StatusCode)
	}
	if raw.StatusCode >= 500 {
		return site.StatusNetworkError, fmt.Sprintf("站点返回服务端错误（HTTP %d）", raw.StatusCode)
	}
	if raw.StatusCode < 200 || raw.StatusCode >= 400 {
		return site.StatusNetworkError, fmt.Sprintf("站点返回 HTTP %d", raw.StatusCode)
	}
	if !bypassAuth && isUnauthenticatedResponse(raw, authCheck) {
		return site.StatusNeedLogin, "站点返回登录页，Cookie 可能已失效"
	}
	return site.StatusOK, ""
}

func isUnauthenticatedResponse(raw RawResponse, rule *site.AuthCheckRule) bool {
	if rule != nil {
		for _, code := range rule.StatusCodes {
			if raw.StatusCode == code {
				return true
			}
		}
	}
	finalLower := strings.ToLower(raw.FinalURL)
	if rule != nil && len(rule.LoginPaths) > 0 {
		for _, p := range rule.LoginPaths {
			if p != "" && strings.Contains(finalLower, strings.ToLower(p)) {
				return true
			}
		}
	} else {
		for _, p := range []string{"/login.php", "/takelogin.php", "/account-login.php", "/login?"} {
			if strings.Contains(finalLower, p) {
				return true
			}
		}
	}

	// 仅对文本/HTML/JSON 响应做内容检测，跳过二进制种子或图片。
	ct := strings.ToLower(raw.Headers.Get("Content-Type"))
	if strings.Contains(ct, "bittorrent") || strings.HasPrefix(ct, "image/") || strings.Contains(ct, "octet-stream") {
		return false
	}
	sample := raw.Body
	if len(sample) > 64<<10 {
		sample = sample[:64<<10]
	}
	lower := strings.ToLower(string(sample))
	if rule != nil {
		for _, marker := range rule.LoggedInMatch {
			if marker != "" && strings.Contains(lower, strings.ToLower(marker)) {
				return false
			}
		}
		for _, marker := range rule.BodyContains {
			if marker != "" && strings.Contains(lower, strings.ToLower(marker)) {
				return true
			}
		}
	}
	hasPasswordInput := strings.Contains(lower, `type="password"`) || strings.Contains(lower, `type='password'`)
	hasLoginHint := strings.Contains(lower, "login") || strings.Contains(lower, "sign in") ||
		strings.Contains(lower, "signin") || strings.Contains(lower, "登录") || strings.Contains(lower, "登入") ||
		(strings.Contains(lower, "<form") && (strings.Contains(lower, `name="username"`) || strings.Contains(lower, `name='username'`)))
	if strings.Contains(lower, `action="takelogin.php"`) ||
		strings.Contains(lower, `action='takelogin.php'`) ||
		(hasPasswordInput && hasLoginHint) {
		return true
	}
	return false
}

func resolveEndpoint(baseURL, pathOrURL string, query url.Values) (string, error) {
	rawPath := strings.TrimSpace(pathOrURL)
	rawBase := strings.TrimSpace(baseURL)
	var target *url.URL
	var err error
	if rawPath != "" {
		parsedPath, parseErr := url.Parse(rawPath)
		if parseErr != nil {
			return "", errors.New("站点请求路径无效")
		}
		if parsedPath.IsAbs() {
			target = parsedPath
		} else {
			if rawBase == "" {
				return "", errors.New("站点根地址为空")
			}
			base, baseErr := url.Parse(rawBase)
			if baseErr != nil || base.Host == "" {
				return "", errors.New("站点根地址无效")
			}
			target = base.ResolveReference(parsedPath)
		}
	} else {
		if rawBase == "" {
			return "", errors.New("站点地址为空")
		}
		target, err = url.Parse(rawBase)
		if err != nil || target.Host == "" {
			return "", errors.New("站点地址无效")
		}
	}
	if len(query) > 0 {
		q := target.Query()
		for k, vals := range query {
			q.Del(k)
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		target.RawQuery = q.Encode()
	}
	return target.String(), nil
}

func buildRequestHeaders(req Request, endpoint string) (http.Header, error) {
	headers := make(http.Header)
	if req.Headers != nil {
		for k, vals := range req.Headers {
			key := strings.TrimSpace(k)
			if key == "" || strings.ContainsAny(key, "\r\n") || strings.EqualFold(key, "Host") {
				return nil, errors.New("站点请求头名称无效")
			}
			for _, v := range vals {
				if strings.ContainsAny(v, "\r\n") {
					return nil, errors.New("站点请求头值无效")
				}
				headers.Add(key, v)
			}
		}
	}
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" && headers.Get("User-Agent") == "" {
		ua = DefaultUserAgent
	}
	if ua != "" {
		if strings.ContainsAny(ua, "\r\n") {
			return nil, errors.New("User-Agent 包含非法字符")
		}
		headers.Set("User-Agent", ua)
	}
	if cookie := strings.TrimSpace(req.Cookie); cookie != "" {
		if strings.ContainsAny(cookie, "\r\n") {
			return nil, errors.New("Cookie 包含非法字符")
		}
		headers.Set("Cookie", cookie)
	}
	if apiKey := strings.TrimSpace(req.APIKey); apiKey != "" {
		if strings.ContainsAny(apiKey, "\r\n") {
			return nil, errors.New("API Key 包含非法字符")
		}
		hName := strings.TrimSpace(req.APIKeyHeader)
		if hName == "" {
			hName = "x-api-key"
		}
		headers.Set(hName, apiKey)
	}
	if token := strings.TrimSpace(req.Token); token != "" && headers.Get("Authorization") == "" {
		if strings.ContainsAny(token, "\r\n") {
			return nil, errors.New("Token 包含非法字符")
		}
		if strings.Contains(token, " ") {
			headers.Set("Authorization", token)
		} else {
			headers.Set("Authorization", "Bearer "+token)
		}
	}
	referer := strings.TrimSpace(req.Referer)
	if referer == "" && headers.Get("Referer") == "" {
		if parsed, err := url.Parse(endpoint); err == nil && parsed.Host != "" {
			referer = parsed.Scheme + "://" + parsed.Host + "/"
		}
	}
	if referer != "" {
		headers.Set("Referer", referer)
	}
	if ct := strings.TrimSpace(req.ContentType); ct != "" {
		headers.Set("Content-Type", ct)
	}
	return headers, nil
}

var sensitiveQueryParamPattern = regexp.MustCompile(`(?i)(passkey|apikey|api_key|token|authkey|torrent_pass|secret|sign|cookie)=([^&\s]+)`)

// RedactURL 去除网址查询参数里的敏感凭据。
func RedactURL(raw string) string {
	return sensitiveQueryParamPattern.ReplaceAllString(raw, "$1=***")
}

// RedactString 去除文本中的敏感凭据。
func RedactString(text string, secrets ...string) string {
	out := RedactURL(text)
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "***")
		}
	}
	return out
}

// RedactHeaders 返回脱敏后的请求头副本，安全用于日志输出。
func RedactHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		lk := strings.ToLower(k)
		if lk == "cookie" || lk == "authorization" || lk == "x-api-key" || lk == "api-key" || strings.Contains(lk, "token") || strings.Contains(lk, "secret") {
			out[k] = "***"
			continue
		}
		out[k] = RedactURL(strings.Join(vals, ", "))
	}
	return out
}

// ValidateBaseURL 暴露给站点校验使用的地址安全检查。
func ValidateBaseURL(raw string, allowPrivate bool) (*url.URL, error) {
	return netconn.ValidateBaseURL(raw, allowPrivate)
}
