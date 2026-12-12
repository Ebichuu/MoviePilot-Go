package netconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxResponseHeaderBytes = 256 << 10
	DefaultMaxBodyBytes    = 8 << 20
	DefaultMaxRequestBytes = 1 << 20
	DefaultTimeout         = 30 * time.Second
)

type proxyContextKey struct{}

// WithProxy 标记本次请求是否通过配置的代理通道发出。
func WithProxy(ctx context.Context, enabled bool) context.Context {
	if ctx == nil || !enabled {
		return ctx
	}
	return context.WithValue(ctx, proxyContextKey{}, true)
}

func useProxy(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(proxyContextKey{}).(bool)
	return v
}

type routingTransport struct {
	direct *http.Transport
	proxy  atomic.Pointer[http.Transport]
}

func (t *routingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if useProxy(req.Context()) {
		if proxyTransport := t.proxy.Load(); proxyTransport != nil {
			return proxyTransport.RoundTrip(req)
		}
	}
	return t.direct.RoundTrip(req)
}

// RawResponse 保存底层 HTTP 响应的有界结果。
type RawResponse struct {
	StatusCode   int
	FinalURL     string
	Headers      http.Header
	Body         []byte
	ETag         string
	LastModified string
	Cookies      []*http.Cookie
}

// Client 封装站点的底层受控 HTTP 连接，放在 transport/internal 目录防止外部包直接引用。
type Client struct {
	client          *http.Client
	routing         *routingTransport
	workers         int
	timeout         time.Duration
	maxBodyBytes    int64
	maxRequestBytes int64
	allowPrivate    atomic.Bool

	fsMu            sync.RWMutex
	flareSolverrURL string
}

// NewClient 创建底层站点连接客户端。
func NewClient(workers int, timeout time.Duration, maxBodyBytes int64) (*Client, error) {
	if workers < 1 || workers > 128 {
		workers = 20
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if maxBodyBytes < 1 || maxBodyBytes > 32<<20 {
		maxBodyBytes = DefaultMaxBodyBytes
	}
	c := &Client{
		workers:      workers,
		timeout:      timeout,
		maxBodyBytes: maxBodyBytes,
	}
	directTransport := &http.Transport{
		DialContext:            c.dialContext,
		MaxIdleConns:           workers * 2,
		MaxIdleConnsPerHost:    workers,
		MaxConnsPerHost:        workers,
		IdleConnTimeout:        60 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
	}
	routing := &routingTransport{direct: directTransport}
	c.routing = routing
	c.client = &http.Client{
		Transport:     routing,
		Timeout:       timeout,
		CheckRedirect: SameHostRedirect,
	}
	reqLimit := maxBodyBytes
	if reqLimit > DefaultMaxRequestBytes {
		reqLimit = DefaultMaxRequestBytes
	}
	c.maxRequestBytes = reqLimit
	return c, nil
}

// SetProxy 配置站点出口代理（支持 PROXY_HOST 或环境变量 HTTP_PROXY/HTTPS_PROXY）。
func (c *Client) SetProxy(proxyURL string) error {
	if c == nil || c.routing == nil {
		return errors.New("站点底层客户端未初始化")
	}
	proxyFn, enabled, err := proxyFunc(proxyURL)
	if err != nil {
		return err
	}
	var next *http.Transport
	if enabled {
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		next = &http.Transport{
			Proxy:                  proxyFn,
			DialContext:            dialer.DialContext,
			MaxIdleConns:           c.workers * 2,
			MaxIdleConnsPerHost:    c.workers,
			MaxConnsPerHost:        c.workers,
			IdleConnTimeout:        60 * time.Second,
			TLSHandshakeTimeout:    10 * time.Second,
			ResponseHeaderTimeout:  c.timeout,
			MaxResponseHeaderBytes: MaxResponseHeaderBytes,
		}
	}
	prev := c.routing.proxy.Swap(next)
	if prev != nil {
		prev.CloseIdleConnections()
	}
	return nil
}

// HasProxy 返回当前是否已配置代理通道。
func (c *Client) HasProxy() bool {
	return c != nil && c.routing != nil && c.routing.proxy.Load() != nil
}

// SetAllowPrivateHosts 设置是否放开内网地址限制（默认 false）。
func (c *Client) SetAllowPrivateHosts(allow bool) {
	if c != nil {
		c.allowPrivate.Store(allow)
	}
}

// AllowPrivateHosts 返回当前是否放开内网地址限制。
func (c *Client) AllowPrivateHosts() bool {
	return c != nil && c.allowPrivate.Load()
}

// SetFlareSolverrURL 配置 FlareSolverr 地址。
func (c *Client) SetFlareSolverrURL(rawURL string) {
	if c == nil {
		return
	}
	c.fsMu.Lock()
	c.flareSolverrURL = strings.TrimRight(strings.TrimSpace(rawURL), "/")
	c.fsMu.Unlock()
}

// FlareSolverrURL 返回当前配置的 FlareSolverr 地址。
func (c *Client) FlareSolverrURL() string {
	if c == nil {
		return ""
	}
	c.fsMu.RLock()
	defer c.fsMu.RUnlock()
	return c.flareSolverrURL
}

// CloseIdleConnections 释放空闲连接。
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	if c.routing != nil {
		if c.routing.direct != nil {
			c.routing.direct.CloseIdleConnections()
		}
		if proxyTransport := c.routing.proxy.Load(); proxyTransport != nil {
			proxyTransport.CloseIdleConnections()
		}
	}
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
}

// Do 执行一次受控的底层 HTTP 请求。
func (c *Client) Do(
	ctx context.Context,
	method string,
	endpoint string,
	headers http.Header,
	body []byte,
	maxBodyBytes int64,
	timeout time.Duration,
	noRedirect bool,
) (RawResponse, error) {
	if c == nil || c.client == nil {
		return RawResponse{}, errors.New("站点底层客户端未初始化")
	}
	if maxBodyBytes < 1 || maxBodyBytes > c.maxBodyBytes {
		maxBodyBytes = c.maxBodyBytes
	}
	if int64(len(body)) > c.maxRequestBytes {
		return RawResponse{}, fmt.Errorf("站点请求体超过 %d 字节限制", c.maxRequestBytes)
	}
	if _, err := ValidateBaseURL(endpoint, c.allowPrivate.Load()); err != nil {
		return RawResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return RawResponse{}, err
	}

	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return RawResponse{}, err
	}
	for k, vals := range headers {
		req.Header.Del(k)
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	httpClient := c.client
	var jar *cookiejar.Jar
	if noRedirect {
		jar, _ = cookiejar.New(nil)
		clone := *c.client
		clone.Jar = jar
		clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		httpClient = &clone
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return RawResponse{}, SanitizeRequestError("站点 HTTP 请求失败", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return RawResponse{}, fmt.Errorf("读取站点响应失败: %w", err)
	}
	if int64(len(rawBody)) > maxBodyBytes {
		return RawResponse{}, fmt.Errorf("站点响应超过 %d 字节限制", maxBodyBytes)
	}

	finalURL := endpoint
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	result := RawResponse{
		StatusCode:   resp.StatusCode,
		FinalURL:     finalURL,
		Headers:      resp.Header.Clone(),
		Body:         rawBody,
		ETag:         boundedHeader(resp.Header.Get("ETag")),
		LastModified: boundedHeader(resp.Header.Get("Last-Modified")),
		Cookies:      resp.Cookies(),
	}
	if jar != nil && resp.Request != nil && resp.Request.URL != nil {
		if jarCookies := jar.Cookies(resp.Request.URL); len(jarCookies) > 0 {
			result.Cookies = jarCookies
		}
	}

	// Cloudflare 拦截穿透（仅 GET 且配置了 FLARESOLVERR_URL 时触发）
	if method == http.MethodGet &&
		IsCloudflareChallenge(result.StatusCode, result.Headers, result.Body) &&
		c.FlareSolverrURL() != "" {
		fsStatus, fsBody, fsErr := c.SolveWithFlareSolverr(ctx, endpoint, headers.Get("Cookie"))
		if fsErr == nil && int64(len(fsBody)) <= maxBodyBytes {
			result.StatusCode = fsStatus
			result.Body = fsBody
			result.Headers.Del("cf-mitigated")
		}
	}
	return result, nil
}

// IsCloudflareChallenge 判断响应是否为 Cloudflare 盾拦截页。
func IsCloudflareChallenge(statusCode int, headers http.Header, body []byte) bool {
	if statusCode != http.StatusForbidden && statusCode != http.StatusServiceUnavailable {
		return false
	}
	if headers != nil && strings.EqualFold(headers.Get("cf-mitigated"), "challenge") {
		return true
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "__cf_chl") ||
		strings.Contains(lower, "_cf_chl_opt") ||
		strings.Contains(lower, "just a moment...") ||
		strings.Contains(lower, "cf-browser-verification") ||
		strings.Contains(lower, "challenge-platform") ||
		strings.Contains(lower, "attention required! | cloudflare")
}

// SolveWithFlareSolverr 通过 FLARESOLVERR_URL 的 /v1 接口穿透 Cloudflare。
func (c *Client) SolveWithFlareSolverr(ctx context.Context, targetURL string, cookie string) (int, []byte, error) {
	endpoint := c.FlareSolverrURL()
	if endpoint == "" {
		return 0, nil, errors.New("未配置 FLARESOLVERR_URL")
	}
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	payload := map[string]any{
		"cmd":        "request.get",
		"url":        targetURL,
		"maxTimeout": 60000,
	}
	if strings.TrimSpace(cookie) != "" {
		var cookies []map[string]string
		for _, pair := range strings.Split(cookie, ";") {
			parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
			if len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
				cookies = append(cookies, map[string]string{
					"name":  strings.TrimSpace(parts[0]),
					"value": strings.TrimSpace(parts[1]),
				})
			}
		}
		if len(cookies) > 0 {
			payload["cookies"] = cookies
		}
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	fsClient := &http.Client{Timeout: 65 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := fsClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("请求 FlareSolverr 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, nil, err
	}
	var parsed struct {
		Status   string `json:"status"`
		Message  string `json:"message"`
		Solution struct {
			Status   int    `json:"status"`
			Response string `json:"response"`
		} `json:"solution"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return 0, nil, fmt.Errorf("解析 FlareSolverr 响应失败: %w", err)
	}
	if !strings.EqualFold(parsed.Status, "ok") {
		return 0, nil, fmt.Errorf("FlareSolverr 返回失败: %s", parsed.Message)
	}
	status := parsed.Solution.Status
	if status == 0 {
		status = http.StatusOK
	}
	return status, []byte(parsed.Solution.Response), nil
}

func proxyFunc(proxyURL string) (func(*http.Request) (*url.URL, error), bool, error) {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		probeReq, err := http.NewRequest(http.MethodGet, "https://example.com/", nil)
		if err == nil {
			if resolved, perr := http.ProxyFromEnvironment(probeReq); perr == nil && resolved != nil {
				return http.ProxyFromEnvironment, true, nil
			}
		}
		return nil, false, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, false, fmt.Errorf("站点代理地址无效: %w", err)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, false, fmt.Errorf("站点代理协议不受支持: %s", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, false, errors.New("站点代理地址缺少主机与端口")
	}
	return http.ProxyURL(parsed), true, nil
}

func boundedHeader(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 4096 || strings.ContainsAny(value, "\r\n") {
		return ""
	}
	return value
}

// SanitizeRequestError 去除 url.Error 里的完整 URL（可能含 passkey），同时保留真实网络错误原因。
func SanitizeRequestError(prefix string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	inner := err
	for {
		var urlErr *url.Error
		if !errors.As(inner, &urlErr) || urlErr.Err == nil {
			break
		}
		inner = urlErr.Err
	}
	if errors.Is(inner, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(inner, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	detail := strings.TrimSpace(inner.Error())
	if detail == "" {
		return errors.New(prefix)
	}
	return fmt.Errorf("%s: %w", prefix, inner)
}

func blockedPrivateSiteIPError() error {
	return errors.New("站点地址解析到受保护网络（如使用内网站点、Clash/Mihomo Fake-IP 或 Tailscale，请设置 ALLOW_PRIVATE_SITE_HOSTS=true 或为站点启用代理）")
}

// OrderDialIPAddrs 交替排列 IPv4/IPv6 地址，确保 IPv6 不可达时立即回退到 IPv4。
func OrderDialIPAddrs(addresses []net.IPAddr) []net.IPAddr {
	if len(addresses) <= 1 {
		return addresses
	}
	var v4, v6 []net.IPAddr
	for _, addr := range addresses {
		if addr.IP.To4() != nil {
			v4 = append(v4, addr)
		} else {
			v6 = append(v6, addr)
		}
	}
	if len(v4) == 0 || len(v6) == 0 {
		return addresses
	}
	primary, secondary := v4, v6
	if addresses[0].IP.To4() == nil {
		primary, secondary = v6, v4
	}
	ordered := make([]net.IPAddr, 0, len(addresses))
	maxLen := max(len(primary), len(secondary))
	for i := range maxLen {
		if i < len(primary) {
			ordered = append(ordered, primary[i])
		}
		if i < len(secondary) {
			ordered = append(ordered, secondary[i])
		}
	}
	return ordered
}

// DialResolvedIPAddrs 对每个解析地址执行内网检查，然后按交替顺序尝试拨号连接。
func DialResolvedIPAddrs(
	ctx context.Context,
	network string,
	port string,
	addresses []net.IPAddr,
	allowPrivate bool,
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	if len(addresses) == 0 {
		return nil, errors.New("解析站点地址失败")
	}
	for _, addr := range addresses {
		if !allowPrivate && BlockedIP(addr.IP) {
			return nil, blockedPrivateSiteIPError()
		}
	}
	ordered := OrderDialIPAddrs(addresses)
	var lastErr error
	for _, addr := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := dial(ctx, network, net.JoinHostPort(addr.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (c *Client) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("站点地址端口无效")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		if err != nil {
			return nil, fmt.Errorf("解析站点地址失败: %w", err)
		}
		return nil, errors.New("解析站点地址失败")
	}
	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return DialResolvedIPAddrs(ctx, network, port, addresses, c.allowPrivate.Load(), dialer.DialContext)
}

// IsSameOrApexWWWHost 判断两个主机是否相同，或互为同一主域名下带 www 与不带 www。
func IsSameOrApexWWWHost(prevHost, nextHost string) bool {
	prev := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(prevHost)), ".")
	next := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(nextHost)), ".")
	if prev == "" || next == "" {
		return false
	}
	if prev == next {
		return true
	}
	if strings.HasPrefix(prev, "www.") {
		apex := strings.TrimPrefix(prev, "www.")
		return apex == next && strings.Contains(apex, ".")
	}
	if strings.HasPrefix(next, "www.") {
		apex := strings.TrimPrefix(next, "www.")
		return apex == prev && strings.Contains(apex, ".")
	}
	return false
}

// IsSafeHTTPSUpgrade 允许同主域（含 apex ↔ www）默认端口从 HTTP 升级到 HTTPS。
func IsSafeHTTPSUpgrade(previous, next *url.URL) bool {
	if previous == nil || next == nil {
		return false
	}
	if !strings.EqualFold(previous.Scheme, "http") || !strings.EqualFold(next.Scheme, "https") {
		return false
	}
	if previous.User != nil || next.User != nil {
		return false
	}
	if !IsSameOrApexWWWHost(previous.Hostname(), next.Hostname()) {
		return false
	}
	prevPort := previous.Port()
	nextPort := next.Port()
	return (prevPort == "" || prevPort == "80") && (nextPort == "" || nextPort == "443")
}

// IsSameOriginSiteURL 判断两个 URL 是否同源（允许同主域 apex ↔ www）。
func IsSameOriginSiteURL(previous, next *url.URL) bool {
	if previous == nil || next == nil {
		return false
	}
	if !strings.EqualFold(previous.Scheme, next.Scheme) {
		return false
	}
	if previous.User != nil || next.User != nil {
		return false
	}
	if !IsSameOrApexWWWHost(previous.Hostname(), next.Hostname()) {
		return false
	}
	return effectiveURLPort(previous) == effectiveURLPort(next)
}

func effectiveURLPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func preserveRedirectAuthHeaders(prevReq, nextReq *http.Request) {
	if prevReq == nil || nextReq == nil {
		return
	}
	for _, headerName := range []string{"Cookie", "Authorization", "Referer", "x-api-key"} {
		if nextReq.Header.Get(headerName) == "" {
			if vals := prevReq.Header.Values(headerName); len(vals) > 0 {
				for _, v := range vals {
					nextReq.Header.Add(headerName, v)
				}
			}
		}
	}
}

// SameHostRedirect 限制重定向次数与目标域名，允许同主域 apex ↔ www 与安全 HTTP→HTTPS 升级。
func SameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("站点重定向次数超过限制")
	}
	if len(via) == 0 {
		return nil
	}
	prevReq := via[len(via)-1]
	previous := prevReq.URL
	if IsSameOriginSiteURL(previous, req.URL) {
		if !strings.EqualFold(strings.TrimSuffix(previous.Hostname(), "."), strings.TrimSuffix(req.URL.Hostname(), ".")) {
			preserveRedirectAuthHeaders(prevReq, req)
		}
		return nil
	}
	if IsSafeHTTPSUpgrade(previous, req.URL) {
		preserveRedirectAuthHeaders(prevReq, req)
		return nil
	}
	return errors.New("站点重定向到不同主机被拒绝")
}

// ValidateBaseURL 校验站点地址合法性并防 SSRF。
func ValidateBaseURL(value string, allowPrivate bool) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("站点地址必须是 HTTP 或 HTTPS URL")
	}
	if parsed.User != nil {
		return nil, errors.New("站点地址不允许内嵌用户信息")
	}
	hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if !allowPrivate && (hostname == "localhost" || strings.HasSuffix(hostname, ".localhost")) {
		return nil, errors.New("站点地址不允许使用 localhost")
	}
	if !allowPrivate {
		if ip := net.ParseIP(hostname); ip != nil && BlockedIP(ip) {
			return nil, errors.New("站点地址不允许使用受保护网络")
		}
	}
	return parsed, nil
}

// BlockedIP 判断 IP 是否属于内网/回环/保留网段。
func BlockedIP(ip net.IP) bool {
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, network := range blockedSpecialNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

var blockedSpecialNetworks = func() []*net.IPNet {
	networks := make([]*net.IPNet, 0, 3)
	for _, raw := range []string{"0.0.0.0/8", "100.64.0.0/10", "198.18.0.0/15"} {
		_, network, err := net.ParseCIDR(raw)
		if err != nil {
			panic(err)
		}
		networks = append(networks, network)
	}
	return networks
}()
