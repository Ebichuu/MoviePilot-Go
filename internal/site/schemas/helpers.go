package schemas

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// BaseRequest 构造附带站点公共设置（Cookie、API Key、Token、UA、代理、超时、流控、未登录规则）的 transport.Request。
func BaseRequest(ms site.MergedSite, pathOrURL string) transport.Request {
	return transport.Request{
		SiteID:    ms.Setting.SiteID,
		SiteName:  ms.EffectiveName(),
		BaseURL:   ms.EffectiveURL(),
		PathOrURL: pathOrURL,
		Method:    http.MethodGet,
		Cookie:    ms.Setting.Cookie,
		APIKey:    ms.Setting.APIKey,
		Token:     ms.Setting.Token,
		UserAgent: ms.Setting.UserAgent,
		Proxy:     ms.Setting.Proxy,
		Timeout:   time.Duration(ms.Setting.Timeout) * time.Second,
		RateLimit: ms.EffectiveRateLimit(),
		AuthCheck: ms.Def.AuthCheck,
	}
}

// FetchStandardRSS 使用 transport 拉取并解析标准 RSS/Atom。
func FetchStandardRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	rssURL := strings.TrimSpace(req.RSSURL)
	if rssURL == "" {
		rssURL = strings.TrimSpace(ms.Setting.RSSURL)
	}
	if rssURL == "" {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusMissingConfig,
			Message: "未配置 RSS 地址",
		}, fmt.Errorf("站点 %s 未配置 RSS 地址", ms.EffectiveName())
	}
	headers := make(http.Header)
	headers.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml, */*")
	if req.ETag != "" {
		headers.Set("If-None-Match", req.ETag)
	}
	if req.LastModified != "" {
		headers.Set("If-Modified-Since", req.LastModified)
	}
	tReq := BaseRequest(ms, rssURL)
	tReq.Headers = headers
	tReq.BypassAuthCheck = true
	resp := tr.Do(ctx, tReq)
	if resp.StatusCode == http.StatusNotModified {
		return site.RSSResult{
			SiteID:       ms.Setting.SiteID,
			Site:         ms.EffectiveName(),
			Status:       site.StatusOK,
			NotModified:  true,
			ETag:         resp.ETag,
			LastModified: resp.LastModified,
			CursorKey:    service.RSSCursorKey(ms.Setting.SiteID, rssURL),
		}, nil
	}
	if resp.Status.IsFailure() {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  resp.Status,
			Message: resp.Message,
		}, resp.Err
	}
	items, err := engine.ParseRSSFeed(ms.Setting.SiteID, ms.EffectiveName(), resp.Body, req.Limit)
	if err != nil {
		return site.RSSResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusParseError,
			Message: err.Error(),
		}, err
	}
	status := site.StatusOK
	if len(items) == 0 {
		status = site.StatusEmpty
	}
	return site.RSSResult{
		SiteID:       ms.Setting.SiteID,
		Site:         ms.EffectiveName(),
		Status:       status,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		CursorKey:    service.RSSCursorKey(ms.Setting.SiteID, rssURL),
		Items:        items,
	}, nil
}

// ResolveAbsoluteURL 将站点内相对链接安全解析为绝对 URL。
func ResolveAbsoluteURL(baseURL, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.IsAbs() {
		return u.String()
	}
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.Host == "" {
		return raw
	}
	return base.ResolveReference(u).String()
}

// UserDataLocation 返回用户数据日期使用的时区。
func UserDataLocation() *time.Location {
	name := strings.TrimSpace(os.Getenv("MOVIEPILOT_TIMEZONE"))
	if name == "" {
		name = strings.TrimSpace(os.Getenv("TZ"))
	}
	if name == "" {
		name = "Asia/Shanghai"
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.Local
}

// NewUserDataResult 构造带日期时间的初始 UserDataResult。
func NewUserDataResult(ms site.MergedSite) site.UserDataResult {
	now := time.Now().In(UserDataLocation())
	tStr := now.Format("15:04:05")
	domain := strings.TrimSpace(ms.Setting.Domain)
	if domain == "" {
		if u, err := url.Parse(ms.EffectiveURL()); err == nil {
			domain = strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		}
	}
	return site.UserDataResult{
		SiteID:                ms.Setting.SiteID,
		Domain:                domain,
		SeedingInfo:           make([][]int64, 0),
		MessageUnreadContents: make([][]any, 0),
		UpdatedDay:            now.Format("2006-01-02"),
		UpdatedTime:           &tStr,
		Status:                site.StatusOK,
	}
}

// FormatCookies 拼装 Cookie 切片为标准 Cookie 头字符串。
func FormatCookies(cookies []*http.Cookie) string {
	pairs := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c == nil {
			continue
		}
		name := strings.TrimSpace(c.Name)
		val := strings.TrimSpace(c.Value)
		if name == "" || val == "" || strings.EqualFold(val, "deleted") {
			continue
		}
		pairs = append(pairs, name+"="+val)
	}
	return strings.Join(pairs, "; ")
}

// FloatPtr 返回 float64 指针。
func FloatPtr(v float64) *float64 { return &v }

// StrPtr 返回 string 指针。
func StrPtr(v string) *string { return &v }

// ApplyPromotionFromTags 根据标签名称补充标准上传/下载促销倍率。
func ApplyPromotionFromTags(tags []string) (down float64, up float64) {
	down, up = 1.0, 1.0
	for _, t := range tags {
		lt := strings.ToLower(strings.TrimSpace(t))
		switch {
		case strings.Contains(lt, "2xfree") || strings.Contains(lt, "2x free"):
			down, up = 0, 2
		case strings.Contains(lt, "2x50") || strings.Contains(lt, "2x 50%"):
			down, up = 0.5, 2
		case lt == "free" || strings.Contains(lt, "免费") || strings.Contains(lt, "免費"):
			down = 0
		case strings.Contains(lt, "2x"):
			up = 2
		case strings.Contains(lt, "30%"):
			down = 0.3
		case strings.Contains(lt, "50%"):
			down = 0.5
		case strings.Contains(lt, "70%"):
			down = 0.7
		}
	}
	return down, up
}

// ClassifySignInHTML 根据中英文文案分类签到页面结果。
func ClassifySignInHTML(siteID int, siteName, html string, rule *site.CheckInRule) site.CheckInResult {
	lower := strings.ToLower(html)
	alreadyMarkers := []string{
		"已经签到", "已签到", "今日已签", "重复签到", "已经打过卡",
		"already signed", "already attended", "already checked in",
	}
	if rule != nil && len(rule.AlreadyMarkers) > 0 {
		alreadyMarkers = append(alreadyMarkers, rule.AlreadyMarkers...)
	}
	for _, m := range alreadyMarkers {
		if m != "" && strings.Contains(lower, strings.ToLower(m)) {
			return site.CheckInResult{
				SiteID:        siteID,
				Site:          siteName,
				Signed:        true,
				AlreadySigned: true,
				Status:        site.StatusOK,
				Message:       "今日已签到",
			}
		}
	}
	successMarkers := []string{
		"签到成功", "打卡成功", "这是您的第", "获得魔力", "魔力值", "获得积分",
		"连续签到", "签到已得", "sign in success", "attendance", "bonus",
	}
	if rule != nil && len(rule.SuccessMarkers) > 0 {
		successMarkers = append(successMarkers, rule.SuccessMarkers...)
	}
	for _, m := range successMarkers {
		if m != "" && strings.Contains(lower, strings.ToLower(m)) {
			return site.CheckInResult{
				SiteID:  siteID,
				Site:    siteName,
				Signed:  true,
				Status:  site.StatusOK,
				Message: "签到成功",
			}
		}
	}
	return site.CheckInResult{
		SiteID:  siteID,
		Site:    siteName,
		Signed:  true,
		Status:  site.StatusOK,
		Message: "签到请求已完成",
	}
}
