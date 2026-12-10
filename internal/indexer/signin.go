package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ErrSiteCookieExpired 表示站点返回了登录页或未认证状态，提示调用方尝试刷新 Cookie 后重试。
var ErrSiteCookieExpired = errors.New("站点 Cookie 已失效或未登录")

// SiteSignInRequest 描述一次真实 PT 站点签到请求的参数。
type SiteSignInRequest struct {
	URL       string
	Adapter   string
	Cookie    string
	UserAgent string
	Proxy     bool
	APIKey    string
	Token     string
}

// SiteSignInOutcome 表示一次 PT 站点签到请求的结果。
type SiteSignInOutcome struct {
	Signed        bool
	AlreadySigned bool
	Message       string
}

// SignInSite 对目标站点执行真实签到请求（支持 NexusPHP `/attendance.php`、海胆 `/signin.php`、
// MTorrent/HDDolby/TNode/Rousi/SunnyPT 等签到或保活端点），并解析中英文签到反馈文案。
func (c *HTTPClient) SignInSite(ctx context.Context, req SiteSignInRequest) (SiteSignInOutcome, error) {
	if c == nil {
		return SiteSignInOutcome{}, errors.New("站点 HTTP 客户端未初始化")
	}
	base, err := parseSignInBaseURL(req.URL)
	if err != nil {
		return SiteSignInOutcome{}, err
	}
	ctx = WithSiteProxy(ctx, req.Proxy)
	headers := make(http.Header)
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	headers.Set("User-Agent", ua)
	if cookie := strings.TrimSpace(req.Cookie); cookie != "" {
		headers.Set("Cookie", cookie)
	}
	if apiKey := strings.TrimSpace(req.APIKey); apiKey != "" {
		headers.Set("x-api-key", apiKey)
	}
	if token := strings.TrimSpace(req.Token); token != "" {
		headers.Set("Authorization", "Bearer "+token)
	}

	adapter := strings.ToLower(strings.TrimSpace(req.Adapter))
	switch adapter {
	case "haidan":
		return c.signinHTMLPath(ctx, base, "/signin.php", headers)
	case "mtorrent":
		return c.signinMTorrent(ctx, base, headers)
	case "tnode", "rousi", "sunnypt", "yema":
		return c.signinJSONOrFallback(ctx, base, adapter, headers)
	case "torrentleech":
		return c.signinKeepAlive(ctx, base, "/", headers)
	default:
		// NexusPHP 及其全部衍生架构（HDDolby、Audiences、HHAnClub、NexusRabbit 等）标准签到路径
		return c.signinHTMLPath(ctx, base, "/attendance.php", headers)
	}
}

func (c *HTTPClient) signinHTMLPath(ctx context.Context, base *url.URL, path string, headers http.Header) (SiteSignInOutcome, error) {
	endpoint := base.ResolveReference(&url.URL{Path: path}).String()
	resp, err := c.doResponseLimited(ctx, http.MethodGet, endpoint, headers, nil, 2<<20, true)
	if err != nil {
		return SiteSignInOutcome{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return SiteSignInOutcome{}, ErrSiteCookieExpired
	}
	if resp.StatusCode == http.StatusNotFound {
		// 部分非 NexusPHP 站点无 attendance.php，回退首页访问保活。
		return c.signinKeepAlive(ctx, base, "/", headers)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SiteSignInOutcome{}, fmt.Errorf("站点签到返回 HTTP %d", resp.StatusCode)
	}
	return classifySignInHTML(string(resp.Body))
}

func (c *HTTPClient) signinMTorrent(ctx context.Context, base *url.URL, headers http.Header) (SiteSignInOutcome, error) {
	endpoint := base.ResolveReference(&url.URL{Path: "/api/member/profile"}).String()
	resp, err := c.doResponseLimited(ctx, http.MethodPost, endpoint, headers, []byte(`{}`), 1<<20, true)
	if err != nil {
		return SiteSignInOutcome{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return SiteSignInOutcome{}, ErrSiteCookieExpired
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var body struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(resp.Body, &body) == nil {
			codeStr := strings.TrimSpace(fmt.Sprint(body.Code))
			if codeStr == "0" || strings.EqualFold(body.Message, "SUCCESS") {
				return SiteSignInOutcome{Signed: true, Message: "站点保活签到成功"}, nil
			}
		}
	}
	return SiteSignInOutcome{}, fmt.Errorf("MTorrent 签到返回 HTTP %d", resp.StatusCode)
}

func (c *HTTPClient) signinJSONOrFallback(ctx context.Context, base *url.URL, adapter string, headers http.Header) (SiteSignInOutcome, error) {
	path := "/api/user/signIn"
	if adapter == "tnode" {
		path = "/api/gaming/fireGenshinCharacterMagic"
	}
	endpoint := base.ResolveReference(&url.URL{Path: path}).String()
	resp, err := c.doResponseLimited(ctx, http.MethodPost, endpoint, headers, []byte(`{}`), 1<<20, true)
	if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		lower := strings.ToLower(string(resp.Body))
		if strings.Contains(lower, `"success":true`) || strings.Contains(lower, `"code":0`) || strings.Contains(lower, `"status":200`) {
			return SiteSignInOutcome{Signed: true, Message: "API 签到成功"}, nil
		}
		if strings.Contains(lower, "已签到") || strings.Contains(lower, "already") {
			return SiteSignInOutcome{Signed: true, AlreadySigned: true, Message: "今日已签到"}, nil
		}
	}
	// 若 API 端点不可用，尝试标准 attendance.php / 首页保活。
	return c.signinHTMLPath(ctx, base, "/attendance.php", headers)
}

func (c *HTTPClient) signinKeepAlive(ctx context.Context, base *url.URL, path string, headers http.Header) (SiteSignInOutcome, error) {
	endpoint := base.ResolveReference(&url.URL{Path: path}).String()
	resp, err := c.doResponseLimited(ctx, http.MethodGet, endpoint, headers, nil, 2<<20, true)
	if err != nil {
		return SiteSignInOutcome{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return SiteSignInOutcome{}, ErrSiteCookieExpired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SiteSignInOutcome{}, fmt.Errorf("站点保活返回 HTTP %d", resp.StatusCode)
	}
	lower := strings.ToLower(string(resp.Body))
	if isLoginPageHTML(lower) {
		return SiteSignInOutcome{}, ErrSiteCookieExpired
	}
	return SiteSignInOutcome{Signed: true, Message: "已模拟登录保活"}, nil
}

func classifySignInHTML(html string) (SiteSignInOutcome, error) {
	lower := strings.ToLower(html)
	if isLoginPageHTML(lower) {
		return SiteSignInOutcome{}, ErrSiteCookieExpired
	}
	for _, marker := range []string{
		"已经签到", "已签到", "今日已签", "重复签到", "已经打过卡",
		"already signed", "already attended", "already checked in",
	} {
		if strings.Contains(lower, marker) {
			return SiteSignInOutcome{Signed: true, AlreadySigned: true, Message: "今日已签到"}, nil
		}
	}
	for _, marker := range []string{
		"签到成功", "打卡成功", "这是您的第", "获得魔力", "魔力值", "获得积分",
		"连续签到", "签到已得", "sign in success", "attendance", "bonus",
	} {
		if strings.Contains(lower, marker) {
			return SiteSignInOutcome{Signed: true, Message: "签到成功"}, nil
		}
	}
	// 200 OK 且非登录页：视为有效访问保活成功。
	return SiteSignInOutcome{Signed: true, Message: "签到请求已完成"}, nil
}

func isLoginPageHTML(lower string) bool {
	if strings.Contains(lower, `action="takelogin.php"`) ||
		strings.Contains(lower, `action='takelogin.php'`) ||
		strings.Contains(lower, `type="password"`) ||
		strings.Contains(lower, `type='password'`) ||
		strings.Contains(lower, `name="password"`) && strings.Contains(lower, `login.php`) ||
		strings.Contains(lower, "未登录") ||
		strings.Contains(lower, "请先登录") {
		return true
	}
	return false
}

func parseSignInBaseURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("站点地址不能为空")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("站点地址无效")
	}
	return parsed, nil
}
