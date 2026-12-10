package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	nettestMaxRedirects     = 3
	nettestMaxBodyReadBytes = 256 << 10
)

// nettestTarget 是服务端内置的网络测试目标。前端只能拿到 id/name/icon，
// 真正的 URL、代理策略、内容校验与重定向白名单留在服务端，避免用户可控 SSRF
// （与 V2 `_build_nettest_rules` 完全对齐）。
type nettestTarget struct {
	ID                      string
	Name                    string
	Icon                    string
	URL                     string
	Proxy                   bool
	AllowedRedirectPrefixes []string
	ExpectedText            string
	InvalidMessage          string
	ProxyName               string
}

func (d Dependencies) effectiveEnvString(ctx context.Context, key string) string {
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()[key]; ok && raw != nil {
			if s := strings.TrimSpace(fmt.Sprint(raw)); s != "" {
				return s
			}
		}
	}
	if store := d.userConfigStore(); store != nil {
		var saved string
		if found, err := store.GetSetting(ctx, key, &saved); err == nil && found && strings.TrimSpace(saved) != "" {
			return strings.TrimSpace(saved)
		}
	}
	return ""
}

func standardizeNettestBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasSuffix(trimmed, "/") {
		trimmed += "/"
	}
	return trimmed
}

// nettestTargets 复刻 V2 `_build_nettest_rules()` 的完整内置测试目标集合。
func nettestTargets() []nettestTarget {
	return (Dependencies{}).buildNettestRules(context.Background())
}

func (d Dependencies) buildNettestRules(ctx context.Context) []nettestTarget {
	githubProxy := standardizeNettestBaseURL(d.effectiveEnvString(ctx, "GITHUB_PROXY"))
	pipProxy := standardizeNettestBaseURL(d.effectiveEnvString(ctx, "PIP_PROXY"))
	if pipProxy == "" {
		pipProxy = "https://pypi.org/simple/"
	}
	tmdbKey := d.effectiveEnvString(ctx, "TMDB_API_KEY")
	tmdbDomain := d.effectiveEnvString(ctx, "TMDB_API_DOMAIN")
	if tmdbDomain == "" {
		tmdbDomain = "api.themoviedb.org"
	}

	const (
		githubReadmeURL = "https://github.com/jxxghp/MoviePilot/blob/v2/README.md"
		rawReadmeURL    = "https://raw.githubusercontent.com/jxxghp/MoviePilot/v2/README.md"
	)

	ghWebURL := githubReadmeURL
	ghWebRedirects := []string{"https://github.com/"}
	ghWebInvalid := "无效响应"
	ghProxyName := ""
	if githubProxy != "" {
		ghWebURL = githubProxy + githubReadmeURL
		ghWebRedirects = append(ghWebRedirects, githubProxy+"https://github.com/")
		ghWebInvalid = "Github加速代理已失效，请检查配置"
		ghProxyName = "Github加速代理"
	}

	ghRawURL := rawReadmeURL
	ghRawRedirects := []string{"https://raw.githubusercontent.com/"}
	ghRawInvalid := "无效响应"
	if githubProxy != "" {
		ghRawURL = githubProxy + rawReadmeURL
		ghRawRedirects = append(ghRawRedirects, githubProxy+"https://raw.githubusercontent.com/")
		ghRawInvalid = "Github加速代理已失效，请检查配置"
	}

	rules := []nettestTarget{
		{
			ID: "tmdb_api", Name: "api.themoviedb.org", Icon: "tmdb",
			URL:                     fmt.Sprintf("https://api.themoviedb.org/3/movie/550?api_key=%s", tmdbKey),
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://api.themoviedb.org/3/"},
		},
		{
			ID: "tmdb_api_alt", Name: "api.tmdb.org", Icon: "tmdb",
			URL:                     fmt.Sprintf("https://api.tmdb.org/3/movie/550?api_key=%s", tmdbKey),
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://api.tmdb.org/3/"},
		},
		{
			ID: "tmdb_web", Name: "www.themoviedb.org", Icon: "tmdb",
			URL:                     "https://www.themoviedb.org",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://www.themoviedb.org/"},
		},
		{
			ID: "tvdb_api", Name: "api.thetvdb.com", Icon: "tvdb",
			URL:                     "https://api.thetvdb.com/series/81189",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://api.thetvdb.com/"},
		},
		{
			ID: "fanart_api", Name: "webservice.fanart.tv", Icon: "fanart",
			URL:                     "https://webservice.fanart.tv",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://webservice.fanart.tv/"},
		},
		{
			ID: "telegram_api", Name: "api.telegram.org", Icon: "telegram",
			URL:                     "https://api.telegram.org",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://api.telegram.org/", "https://core.telegram.org/"},
		},
		{
			ID: "wechat_api", Name: "qyapi.weixin.qq.com", Icon: "wechat",
			URL:                     "https://qyapi.weixin.qq.com/cgi-bin/gettoken",
			Proxy:                   false,
			AllowedRedirectPrefixes: []string{"https://qyapi.weixin.qq.com/"},
		},
		{
			ID: "douban_api", Name: "frodo.douban.com", Icon: "douban",
			URL:                     "https://frodo.douban.com",
			Proxy:                   false,
			AllowedRedirectPrefixes: []string{"https://frodo.douban.com/", "https://www.douban.com/doubanapp/frodo"},
		},
		{
			ID: "slack_api", Name: "slack.com", Icon: "slack",
			URL:                     "https://slack.com",
			Proxy:                   false,
			AllowedRedirectPrefixes: []string{"https://slack.com/", "https://www.slack.com/"},
		},
		{
			ID: "pip_proxy", Name: "pypi.org", Icon: "python",
			URL:                     pipProxy + "rsa/",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{pipProxy, "https://pypi.org/simple/"},
			ExpectedText:            "pypi:repository-version",
			InvalidMessage:          "PIP加速代理已失效，请检查配置",
			ProxyName:               "PIP加速代理",
		},
		{
			ID: "github_proxy_web", Name: "github.com", Icon: "github",
			URL:                     ghWebURL,
			Proxy:                   true,
			AllowedRedirectPrefixes: ghWebRedirects,
			ExpectedText:            "MoviePilot",
			InvalidMessage:          ghWebInvalid,
			ProxyName:               ghProxyName,
		},
		{
			ID: "github_api", Name: "api.github.com", Icon: "github",
			URL:                     "https://api.github.com",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://api.github.com/"},
		},
		{
			ID: "github_codeload", Name: "codeload.github.com", Icon: "github",
			URL:                     "https://codeload.github.com",
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{"https://codeload.github.com/", "https://github.com/"},
		},
		{
			ID: "github_proxy_raw", Name: "raw.githubusercontent.com", Icon: "github",
			URL:                     ghRawURL,
			Proxy:                   true,
			AllowedRedirectPrefixes: ghRawRedirects,
			ExpectedText:            "MoviePilot",
			InvalidMessage:          ghRawInvalid,
			ProxyName:               ghProxyName,
		},
	}

	if tmdbDomain != "api.themoviedb.org" && tmdbDomain != "api.tmdb.org" {
		customRule := nettestTarget{
			ID: "tmdb_api_configured", Name: tmdbDomain, Icon: "tmdb",
			URL:                     fmt.Sprintf("https://%s/3/movie/550?api_key=%s", tmdbDomain, tmdbKey),
			Proxy:                   true,
			AllowedRedirectPrefixes: []string{fmt.Sprintf("https://%s/3/", tmdbDomain)},
		}
		rules = append(rules[:2], append([]nettestTarget{customRule}, rules[2:]...)...)
	}
	return rules
}

// systemNettestTargets 对应 V2 `GET /system/nettest/targets`。
func systemNettestTargets(w http.ResponseWriter, _ *http.Request) {
	targets := nettestTargets()
	items := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		items = append(items, map[string]string{
			"id": target.ID, "name": target.Name, "icon": target.Icon,
		})
	}
	writeSuccess(w, items)
}

// systemNettest 保留无依赖降级入口（供单测直接调用），生产路由走 `d.systemNettest`。
func systemNettest(w http.ResponseWriter, r *http.Request) {
	(Dependencies{}).systemNettest(w, r)
}

func isNettestRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func matchNettestPrefix(rawURL, prefix string) bool {
	parsedURL, err1 := url.Parse(rawURL)
	parsedPrefix, err2 := url.Parse(prefix)
	if err1 != nil || err2 != nil {
		return false
	}
	if !strings.EqualFold(parsedURL.Scheme, parsedPrefix.Scheme) {
		return false
	}
	if !strings.EqualFold(parsedURL.Hostname(), parsedPrefix.Hostname()) {
		return false
	}
	defaultPort := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	if defaultPort(parsedURL) != defaultPort(parsedPrefix) {
		return false
	}
	prefixPath := parsedPrefix.Path
	if prefixPath == "" {
		prefixPath = "/"
	}
	urlPath := parsedURL.Path
	if urlPath == "" {
		urlPath = "/"
	}
	return strings.HasPrefix(urlPath, prefixPath)
}

func isAllowedNettestRedirect(nextURL string, rule nettestTarget) bool {
	parsed, err := url.Parse(nextURL)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil {
		return false
	}
	for _, prefix := range rule.AllowedRedirectPrefixes {
		if matchNettestPrefix(nextURL, prefix) {
			return true
		}
	}
	return false
}

// systemNettest 对应 V2 `GET /system/nettest?target_id=...&url=...`：只测内置目标，
// 支持 `target_id` 主入口与历史兼容 `url` 参数；手动校验重定向白名单（最多 3 跳），
// 当目标标记 `Proxy: true` 且系统配置了 `PROXY_HOST` 时自动经由代理探测。
func (d Dependencies) systemNettest(w http.ResponseWriter, r *http.Request) {
	targetID := strings.TrimSpace(r.URL.Query().Get("target_id"))
	legacyURL := strings.TrimSpace(r.URL.Query().Get("url"))
	rules := d.buildNettestRules(r.Context())

	var target nettestTarget
	found := false
	for _, candidate := range rules {
		if targetID != "" && candidate.ID == targetID {
			target, found = candidate, true
			break
		}
		if legacyURL != "" && candidate.URL == legacyURL {
			target, found = candidate, true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试目标不存在", Data: map[string]any{}})
		return
	}

	parsedTarget, err := url.Parse(target.URL)
	if err != nil || !strings.EqualFold(parsedTarget.Scheme, "https") {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试地址仅支持 HTTPS", Data: map[string]any{}})
		return
	}
	if parsedTarget.Host == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试地址无效", Data: map[string]any{}})
		return
	}
	if parsedTarget.User != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试地址不支持携带账号信息", Data: map[string]any{}})
		return
	}

	client, clientErr := d.nettestHTTPClient(r.Context(), target.Proxy)
	if clientErr != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "连接失败：" + clientErr.Error(), Data: map[string]any{},
		})
		return
	}

	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	currentURL := target.URL
	var response *http.Response
	var reqErr error
	redirectCount := 0
	for redirectCount <= nettestMaxRedirects {
		request, buildErr := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if buildErr != nil {
			reqErr = buildErr
			break
		}
		request.Header.Set("User-Agent", imageProxyUserAgent)
		response, reqErr = client.Do(request)
		if reqErr != nil || response == nil {
			break
		}
		if !isNettestRedirectStatus(response.StatusCode) {
			break
		}
		location := strings.TrimSpace(response.Header.Get("Location"))
		if location == "" {
			break
		}
		baseParsed, baseErr := url.Parse(currentURL)
		locParsed, locErr := url.Parse(location)
		if baseErr != nil || locErr != nil {
			_ = response.Body.Close()
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试目标发生了未授权跳转", Data: map[string]any{}})
			return
		}
		nextURL := baseParsed.ResolveReference(locParsed).String()
		if !isAllowedNettestRedirect(nextURL, target) {
			_ = response.Body.Close()
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试目标发生了未授权跳转", Data: map[string]any{}})
			return
		}
		_ = response.Body.Close()
		response = nil
		currentURL = nextURL
		redirectCount++
	}
	if redirectCount > nettestMaxRedirects {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "测试目标重定向次数过多", Data: map[string]any{}})
		return
	}

	elapsedMs := time.Since(started).Milliseconds()
	if reqErr != nil || response == nil {
		label := target.ProxyName
		if label == "" {
			label = target.Name
		}
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: label + "无法连接",
			Data:    map[string]any{"time": elapsedMs},
		})
		return
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusOK {
		if target.ExpectedText != "" {
			bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, nettestMaxBodyReadBytes))
			if !strings.Contains(strings.ToLower(string(bodyBytes)), strings.ToLower(target.ExpectedText)) {
				msg := target.InvalidMessage
				if msg == "" {
					msg = "无效响应"
				}
				writeJSON(w, http.StatusOK, Response{
					Success: false,
					Message: msg,
					Data:    map[string]any{"time": elapsedMs},
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Data:    map[string]any{"time": elapsedMs},
		})
		return
	}

	var message string
	if target.ProxyName != "" {
		message = fmt.Sprintf("%s已失效，错误码：%d", target.ProxyName, response.StatusCode)
	} else {
		message = fmt.Sprintf("错误码：%d", response.StatusCode)
		if strings.Contains(strings.ToLower(target.URL), "github") {
			switch response.StatusCode {
			case http.StatusUnauthorized:
				message = "Github Token已失效，请检查配置"
			case http.StatusForbidden, http.StatusTooManyRequests:
				message = "触发限流，请配置Github Token"
			}
		}
	}
	writeJSON(w, http.StatusOK, Response{
		Success: false,
		Message: message,
		Data:    map[string]any{"time": elapsedMs},
	})
}

func (d Dependencies) nettestHTTPClient(ctx context.Context, useProxy bool) (*http.Client, error) {
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	baseClient := http.DefaultClient
	if !useProxy {
		return &http.Client{
			Transport:     baseClient.Transport,
			Timeout:       10 * time.Second,
			CheckRedirect: noRedirect,
		}, nil
	}
	rawProxy := d.effectiveProxyHost(ctx)
	if rawProxy == "" {
		return &http.Client{
			Transport:     baseClient.Transport,
			Timeout:       10 * time.Second,
			CheckRedirect: noRedirect,
		}, nil
	}
	parsed, err := url.Parse(rawProxy)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("代理地址配置无效")
	}
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.Proxy = http.ProxyURL(parsed)
	return &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: noRedirect,
	}, nil
}

func (d Dependencies) effectiveProxyHost(ctx context.Context) string {
	if s := d.effectiveEnvString(ctx, "PROXY_HOST"); s != "" {
		return s
	}
	return strings.TrimSpace(d.Config.ProxyHost)
}

// nettestErrorMessage 把底层网络错误压缩成一句可读提示，避免把内部地址细节透出。
func nettestErrorMessage(err error) string {
	message := err.Error()
	switch {
	case strings.Contains(message, "context deadline exceeded"), strings.Contains(message, "Client.Timeout"):
		return "连接超时"
	case strings.Contains(message, "no such host"):
		return "域名解析失败"
	case strings.Contains(message, "connection refused"):
		return "连接被拒绝"
	case strings.Contains(message, "certificate"):
		return "证书校验失败"
	}
	return "网络不可达"
}

// systemUsageStatistic 对应 V2 `GET /system/usage/statistic`：安装版本统计来自中心端，
// 无外网时 V2 返回空数据，这里保持同一分支。
func systemUsageStatistic(w http.ResponseWriter, _ *http.Request) {
	writeSuccess(w, map[string]any{})
}
