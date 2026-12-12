package indexer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"
)

const (
	nexusPHPMaxLimit     = 100
	defaultSiteUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

var (
	nexusPHPIMDbPattern    = regexp.MustCompile(`(?i)\b(tt\d{6,9})\b`)
	nexusPHPRatioPattern   = regexp.MustCompile(`(?i)(?:分享率|ratio)\s*[:：]?\s*([0-9]+(?:\.[0-9]+)?|∞|inf|无限)`)
	nexusPHPUploadPattern  = regexp.MustCompile(`(?i)(?:上传量|上传|uploaded)\s*[:：]?\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B))`)
	nexusPHPDownPattern    = regexp.MustCompile(`(?i)(?:下载量|下载|downloaded)\s*[:：]?\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B))`)
	nexusPHPBonusPattern   = regexp.MustCompile(`(?i)(?:魔力值|魔力|积分|做种积分|bonus)\s*[:：]?\s*([0-9,]+(?:\.[0-9]+)?)`)
	nexusPHPDateTimeRegexp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?`)
	nexusPHPSizeCellRegexp = regexp.MustCompile(`(?i)^\s*[0-9]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B)\s*$`)
	nexusPHPIntPattern     = regexp.MustCompile(`\d+`)
)

// NexusPHPAdapter 是面向通用 NexusPHP PT 站的适配器：
// 支持 torrents.php 检索、优惠/H&R/IMDb 解析、种子下载、连通测试、用户数据刷新及可选 RSS 增量拉取。
type NexusPHPAdapter struct {
	client      *HTTPClient
	id          int
	name        string
	base        *url.URL
	headers     http.Header
	searchPath  string
	searchParam string
	signinPath  string
	rssPath     string
	passkey     string
	useProxy    bool
	extraParams map[string]string
}

// NewNexusPHPAdapter 构造通用 NexusPHP 适配器。
func NewNexusPHPAdapter(client *HTTPClient, id int, name, baseURL string, config map[string]any) (*NexusPHPAdapter, error) {
	if client == nil {
		return nil, errors.New("站点 HTTP 客户端不能为空")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "NexusPHP"
	}
	base, err := validateBaseURL(baseURL, client.allowPrivate)
	if err != nil {
		return nil, err
	}
	cookie := configString(config, "cookie")
	if cookie == "" {
		return nil, errors.New("NexusPHP 未配置 Cookie")
	}
	if len(cookie) > 64<<10 || strings.ContainsAny(cookie, "\r\n") {
		return nil, errors.New("NexusPHP Cookie 无效")
	}

	headers := make(http.Header)
	headers.Set("Cookie", cookie)
	headers.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	if ua := configString(config, "ua", "user_agent"); ua != "" {
		if len(ua) > 1024 || strings.ContainsAny(ua, "\r\n") {
			return nil, errors.New("NexusPHP User-Agent 无效")
		}
		headers.Set("User-Agent", ua)
	} else {
		headers.Set("User-Agent", defaultSiteUserAgent)
	}

	searchPath := configString(config, "search_path")
	if searchPath == "" {
		searchPath = "/torrents.php"
	}
	searchParam := configString(config, "search_param", "query_param")
	if searchParam == "" {
		searchParam = "search"
	}
	signinPath := configString(config, "signin_path")
	if signinPath == "" {
		signinPath = "/takelogin.php"
	}
	rssPath := configString(config, "rss", "rss_path")
	if rssPath != "" {
		if _, err := resolveSiteURL(base, rssPath); err != nil {
			return nil, fmt.Errorf("NexusPHP RSS 地址无效: %w", err)
		}
	}

	extraParams := map[string]string{}
	if rawParams, ok := config["params"].(map[string]any); ok {
		for k, v := range rawParams {
			key := strings.TrimSpace(k)
			if key != "" {
				extraParams[key] = strings.TrimSpace(valueString(v))
			}
		}
	}

	return &NexusPHPAdapter{
		client:      client,
		id:          id,
		name:        name,
		base:        base,
		headers:     headers,
		searchPath:  searchPath,
		searchParam: searchParam,
		signinPath:  signinPath,
		rssPath:     rssPath,
		passkey:     configString(config, "passkey"),
		useProxy:    nexusPHPConfigBool(config, "proxy"),
		extraParams: extraParams,
	}, nil
}

func (a *NexusPHPAdapter) requestContext(ctx context.Context) context.Context {
	if a != nil && a.useProxy {
		return WithSiteProxy(ctx, true)
	}
	return ctx
}

func nexusPHPConfigBool(config map[string]any, key string) bool {
	for existing, value := range config {
		if !strings.EqualFold(strings.TrimSpace(existing), key) {
			continue
		}
		switch typed := value.(type) {
		case bool:
			return typed
		case int:
			return typed != 0
		case int64:
			return typed != 0
		case float64:
			return typed != 0
		case string:
			trimmed := strings.TrimSpace(typed)
			return trimmed == "1" || strings.EqualFold(trimmed, "true")
		}
	}
	return false
}

func (a *NexusPHPAdapter) Name() string           { return a.name }
func (a *NexusPHPAdapter) SiteID() int            { return a.id }
func (a *NexusPHPAdapter) UseSiteProxy() bool     { return a != nil && a.useProxy }
func (a *NexusPHPAdapter) ResolverKind() string   { return "nexusphp" }
func (a *NexusPHPAdapter) ResolverVersion() int16 { return downloadResolverVersionV1 }

// SignIn 执行标准 NexusPHP 账密登录并返回会话 Cookie。
func (a *NexusPHPAdapter) SignIn(ctx context.Context, username, password string) (string, error) {
	return a.SignInWithCode(ctx, username, password, "")
}

// SignInWithCode 执行标准 NexusPHP `takelogin.php` 账密 + 两步验证码（2FA）登录并返回会话 Cookie。
func (a *NexusPHPAdapter) SignInWithCode(ctx context.Context, username, password, code string) (string, error) {
	if a == nil || a.client == nil {
		return "", siteTestFailure("站点适配器未初始化")
	}
	path := strings.TrimSpace(a.signinPath)
	if path == "" {
		path = "/takelogin.php"
	}
	return signInNexusPHPForm(a.requestContext(ctx), a.client, a.base, a.headers, path, username, password, code)
}

func signInNexusPHPForm(
	ctx context.Context,
	client *HTTPClient,
	base *url.URL,
	baseHeaders http.Header,
	signinPath string,
	username, password, code string,
) (string, error) {
	if client == nil || base == nil {
		return "", siteTestFailure("站点适配器未初始化")
	}
	endpoint, err := resolveSiteURL(base, signinPath)
	if err != nil {
		return "", siteTestFailure("站点登录地址无效")
	}
	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	form.Set("logout", "no")
	if trimmedCode := strings.TrimSpace(code); trimmedCode != "" {
		form.Set("two_step_code", trimmedCode)
		form.Set("code", trimmedCode)
	}
	headers := make(http.Header)
	if baseHeaders != nil {
		if ua := baseHeaders.Get("User-Agent"); ua != "" {
			headers.Set("User-Agent", ua)
		}
	}
	if headers.Get("User-Agent") == "" {
		headers.Set("User-Agent", defaultSiteUserAgent)
	}
	if referer, refErr := resolveSiteURL(base, "/login.php"); refErr == nil {
		headers.Set("Referer", referer)
	}
	cookies, status, err := client.signInForm(ctx, endpoint, headers, form)
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", &HTTPStatusError{StatusCode: status}
	}
	return formatSignedInCookies(cookies)
}

func formatSignedInCookies(cookies []*http.Cookie) (string, error) {
	pairs := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		if cookie == nil {
			continue
		}
		name := strings.TrimSpace(cookie.Name)
		val := strings.TrimSpace(cookie.Value)
		if name == "" || val == "" || strings.EqualFold(val, "deleted") {
			continue
		}
		pairs = append(pairs, name+"="+val)
	}
	if len(pairs) == 0 {
		return "", siteTestFailure("站点未返回登录 Cookie，请确认账号密码、两步验证码，或该站点开启了图形验证码需使用 CookieCloud 同步")
	}
	return strings.Join(pairs, "; "), nil
}

// Search 在 NexusPHP 站点的 torrents.php 执行关键词或 IMDb 搜索。
func (a *NexusPHPAdapter) Search(ctx context.Context, query Query) ([]Resource, error) {
	limit := min(max(query.Limit, 1), nexusPHPMaxLimit)
	endpoint, err := resolveSiteURL(a.base, a.searchPath)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	values := parsed.Query()
	for k, v := range a.extraParams {
		values.Set(k, v)
	}
	keyword := strings.TrimSpace(query.Keyword)
	values.Set("incldead", "1")
	if keyword != "" {
		values.Set(a.searchParam, keyword)
		if nexusPHPIMDbPattern.MatchString(keyword) && strings.HasPrefix(strings.ToLower(keyword), "tt") {
			values.Set("search_area", "4")
		} else if values.Get("search_area") == "" {
			values.Set("search_area", "0")
		}
		if values.Get("search_mode") == "" {
			values.Set("search_mode", "0")
		}
	}
	if query.Page > 0 {
		values.Set("page", strconv.Itoa(query.Page))
	}
	for _, rawCat := range query.Categories {
		catID := strings.TrimSpace(rawCat)
		if validNumericID(catID) {
			values.Set("cat"+catID, "1")
		}
	}
	parsed.RawQuery = values.Encode()

	body, err := a.client.get(a.requestContext(ctx), parsed.String(), a.headers.Clone())
	if err != nil {
		return nil, err
	}
	if nexusPHPLooksUnauthenticated(body) {
		return nil, siteTestFailure("站点 Cookie 已失效或未通过认证")
	}

	return a.parseSearchHTML(body, limit)
}

func (a *NexusPHPAdapter) parseSearchHTML(body []byte, limit int) ([]Resource, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("解析 NexusPHP 搜索页面失败: %w", err)
	}

	rows := doc.Find("table.torrents > tbody > tr, table.torrents > tr")
	resources := make([]Resource, 0, min(limit, rows.Length()))

	rows.EachWithBreak(func(_ int, row *goquery.Selection) bool {
		if len(resources) >= limit {
			return false
		}
		if row.Find("th").Length() > 0 && row.Find("a[href*='details.php']").Length() == 0 {
			return true
		}
		detailLink, title := nexusPHPFindDetailLink(row)
		if detailLink == nil || title == "" {
			return true
		}

		detailHref := strings.TrimSpace(detailLink.AttrOr("href", ""))
		detailURL, err := resolveSiteURL(a.base, detailHref)
		if err != nil {
			return true
		}
		torrentID := nexusPHPExtractID(detailHref)

		downloadHref := strings.TrimSpace(row.Find("a[href*='download.php']").First().AttrOr("href", ""))
		if downloadHref == "" && torrentID != "" {
			downloadHref = "/download.php?id=" + url.QueryEscape(torrentID)
		}
		if downloadHref == "" {
			return true
		}
		if _, err := resolveSiteURL(a.base, downloadHref); err != nil {
			return true
		}
		if torrentID == "" {
			torrentID = nexusPHPExtractID(downloadHref)
		}

		downloadID := base64.RawURLEncoding.EncodeToString([]byte(downloadHref))
		downloadURL := fmt.Sprintf("/api/v1/resource/download/%d/%s", a.id, downloadID)

		description := nexusPHPExtractDescription(row, detailLink)
		downFactor, upFactor := nexusPHPExtractPromo(row)
		labels := nexusPHPExtractLabels(row)
		imdbID := nexusPHPExtractIMDb(row)
		hr := nexusPHPDetectHR(row)
		category := nexusPHPExtractCategory(row)
		categoryID := nexusPHPExtractCategoryID(row)
		sizeBytes, seeders, peers, grabs, publishedAt := nexusPHPExtractRowMetrics(row)

		resources = append(resources, Resource{
			SiteID:               a.id,
			Site:                 a.name,
			Title:                title,
			Description:          description,
			DetailURL:            detailURL,
			DownloadURL:          downloadURL,
			TorrentID:            torrentID,
			DownloadID:           downloadID,
			SizeBytes:            sizeBytes,
			Seeders:              seeders,
			Peers:                peers,
			Grabs:                grabs,
			PublishedAt:          publishedAt,
			IMDBID:               imdbID,
			Labels:               labels,
			Category:             category,
			CategoryID:           categoryID,
			DownloadVolumeFactor: &downFactor,
			UploadVolumeFactor:   &upFactor,
			HitAndRun:            hr,
		})
		return true
	})

	return resources, nil
}

// ResolveDownload 按二阶段协议下载 .torrent 文件。
func (a *NexusPHPAdapter) ResolveDownload(ctx context.Context, resourceID string) (ResolvedDownload, error) {
	if resourceID == "" || len(resourceID) > 2048 {
		return ResolvedDownload{}, errors.New("NexusPHP 下载标识无效")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(resourceID)
	if err != nil || len(decoded) == 0 || len(decoded) > 1024 {
		return ResolvedDownload{}, errors.New("NexusPHP 下载标识无效")
	}
	rawTarget := strings.TrimSpace(string(decoded))
	endpoint, err := resolveSiteURL(a.base, rawTarget)
	if err != nil {
		return ResolvedDownload{}, errors.New("NexusPHP 下载地址不受信任")
	}
	if a.passkey != "" {
		if parsed, parseErr := url.Parse(endpoint); parseErr == nil {
			q := parsed.Query()
			if q.Get("passkey") == "" {
				q.Set("passkey", a.passkey)
				parsed.RawQuery = q.Encode()
				endpoint = parsed.String()
			}
		}
	}
	body, err := a.client.get(a.requestContext(ctx), endpoint, a.headers.Clone())
	if err != nil {
		var statusErr *HTTPStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusForbidden && IsExpiringDownloadURL(endpoint) {
			if refreshed, ok := a.refreshTTGDownloadURL(ctx, endpoint); ok {
				body, err = a.client.get(a.requestContext(ctx), refreshed, a.headers.Clone())
			}
		}
		if err != nil {
			return ResolvedDownload{}, err
		}
	}
	filename := fmt.Sprintf("nexusphp-%d.torrent", a.id)
	if tid := nexusPHPExtractID(rawTarget); tid != "" {
		filename = fmt.Sprintf("nexusphp-%d-%s.torrent", a.id, tid)
	} else if tid := TTGResourceID(endpoint); tid != "" {
		filename = fmt.Sprintf("nexusphp-%d-%s.torrent", a.id, tid)
	}
	return ResolvedDownload{
		Body:        body,
		ContentType: "application/x-bittorrent",
		Filename:    filename,
	}, nil
}

const ttgHost = "totheglory.im"

var (
	ttgDetailPathPattern   = regexp.MustCompile(`^/t/(\d+)/?$`)
	ttgDownloadPathPattern = regexp.MustCompile(`^/dl/(\d+)/[^/]+/?$`)
	ttgDownloadHrefPattern = regexp.MustCompile(`/dl/(\d+)/([^/"'\s<>]+)`)
)

func isTTGHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return host == ttgHost || strings.HasSuffix(host, "."+ttgHost)
}

// TTGResourceID extracts the stable torrent ID from a TTG detail (/t/{id}/) or
// path-signed download (/dl/{id}/{auth}) URL, ignoring the ephemeral auth token
// (V3 de9fefe90). Returns "" for non-TTG hosts or RSS links (/rssdd.php?par=).
func TTGResourceID(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !isTTGHost(parsed.Hostname()) {
		return ""
	}
	if m := ttgDetailPathPattern.FindStringSubmatch(parsed.Path); len(m) == 2 {
		return m[1]
	}
	if m := ttgDownloadPathPattern.FindStringSubmatch(parsed.Path); len(m) == 2 {
		return m[1]
	}
	return ""
}

// IsExpiringDownloadURL identifies short-lived signed torrent download URLs:
// query timestamp+signature links (t & sign) and TTG path-signed /dl/{id}/{auth}
// links (V3 de9fefe90).
func IsExpiringDownloadURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	q := parsed.Query()
	if q.Get("t") != "" && q.Get("sign") != "" {
		return true
	}
	return isTTGHost(parsed.Hostname()) && ttgDownloadPathPattern.MatchString(parsed.Path)
}

func (a *NexusPHPAdapter) refreshTTGDownloadURL(ctx context.Context, expiredURL string) (string, bool) {
	tid := TTGResourceID(expiredURL)
	if tid == "" {
		return "", false
	}
	detailURL, err := resolveSiteURL(a.base, "/t/"+tid+"/")
	if err != nil {
		return "", false
	}
	body, err := a.client.get(a.requestContext(ctx), detailURL, a.headers.Clone())
	if err != nil {
		return "", false
	}
	for _, m := range ttgDownloadHrefPattern.FindAllStringSubmatch(string(body), -1) {
		if len(m) >= 3 && m[1] == tid {
			refreshed, resErr := resolveSiteURL(a.base, "/dl/"+m[1]+"/"+m[2])
			if resErr == nil && refreshed != "" && refreshed != expiredURL {
				return refreshed, true
			}
		}
	}
	return "", false
}

// TestSite 探测 NexusPHP 站点连通性与 Cookie 有效性。
func (a *NexusPHPAdapter) TestSite(ctx context.Context) error {
	ctx = a.requestContext(ctx)
	endpoint, err := resolveSiteURL(a.base, "/index.php")
	if err != nil {
		return err
	}
	resp, err := a.client.getResponseLimited(ctx, endpoint, a.headers.Clone(), maxProbeBodyBytes)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return siteTestFailure("站点返回认证失败")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &HTTPStatusError{StatusCode: resp.StatusCode}
	}
	if nexusPHPLooksUnauthenticated(resp.Body) {
		return siteTestFailure("站点 Cookie 已失效或需要重新登录")
	}
	return nil
}

// FetchSiteUserData 按 V2 SiteSchema 解析 NexusPHP（及变种）首页、用户详情页与做种页，
// 同时保留顶部 #info_block 兜底，确保等级、注册时间、魔力值、做种数/做种体积与未读消息完整。
func (a *NexusPHPAdapter) FetchSiteUserData(ctx context.Context) (SiteUserData, error) {
	ctx = a.requestContext(ctx)
	endpoint, err := resolveSiteURL(a.base, "/index.php")
	if err != nil {
		return SiteUserData{}, err
	}
	headers := a.headers.Clone()
	body, err := a.client.get(ctx, endpoint, headers)
	if err != nil {
		return SiteUserData{}, err
	}
	if nexusPHPLooksUnauthenticated(body) {
		return SiteUserData{}, errors.New("站点 Cookie 已失效")
	}

	indexHTML := string(body)
	schema := DetectSiteSchema(a.base.Hostname(), indexHTML)
	data, pages := ParseSiteUserDataHTML(schema, a.base, indexHTML, "", "")

	var detailHTML, seedingHTML string
	if pages.DetailPath != "" {
		if target := resolveRelativeURL(a.base, pages.DetailPath); target != "" {
			if detailBody, derr := a.client.get(ctx, target, headers.Clone()); derr == nil && !nexusPHPLooksUnauthenticated(detailBody) {
				detailHTML = string(detailBody)
			}
		}
	}
	if pages.SeedingPath != "" {
		if target := resolveRelativeURL(a.base, pages.SeedingPath); target != "" {
			if pages.SeedingIsJSON {
				h := headers.Clone()
				h.Set("X-Requested-With", "XMLHttpRequest")
				h.Set("Accept", "application/json, text/plain, */*")
				if seedingBody, serr := a.client.postJSON(ctx, target, h, pages.SeedingPayload); serr == nil {
					seedingHTML = string(seedingBody)
				}
			} else {
				seedingHTML = fetchPaginatedSeedingHTML(ctx, a.client, a.base, headers, pages.SeedingPath, true)
			}
		}
	}
	if detailHTML != "" || seedingHTML != "" {
		data, _ = ParseSiteUserDataHTML(schema, a.base, indexHTML, detailHTML, seedingHTML)
	}

	// 将数字型 UserID 统一规范为 int，并补充 #info_block 兜底（兼容无详情页/无 AJAX 做种页的站点）。
	if uidStr, ok := data.UserID.(string); ok {
		if n, convErr := strconv.Atoi(strings.TrimSpace(uidStr)); convErr == nil {
			data.UserID = n
		}
	}
	if doc, parseErr := goquery.NewDocumentFromReader(bytes.NewReader(body)); parseErr == nil {
		infoBlock := doc.Find("#info_block")
		if infoBlock.Length() == 0 {
			infoBlock = doc.Selection
		}
		userLink := infoBlock.Find("a[href*='userdetails.php?id='], a[href*='userdetails.php?uuid=']").First()
		if userLink.Length() > 0 {
			if data.Username == nil {
				if username := strings.TrimSpace(userLink.Text()); username != "" {
					data.Username = &username
				}
			}
			if data.UserID == nil {
				if uid := nexusPHPExtractID(userLink.AttrOr("href", "")); uid != "" {
					if n, convErr := strconv.Atoi(uid); convErr == nil {
						data.UserID = n
					} else {
						data.UserID = uid
					}
				}
			}
			if data.UserLevel == nil {
				if cls := strings.TrimSpace(userLink.AttrOr("class", "")); cls != "" {
					level := strings.TrimSuffix(cls, "_Name")
					if level != "" {
						data.UserLevel = &level
					}
				}
			}
		}

		text := strings.Join(strings.Fields(infoBlock.Text()), " ")
		if data.Ratio == 0 {
			if m := nexusPHPRatioPattern.FindStringSubmatch(text); len(m) > 1 {
				v := strings.ToLower(strings.TrimSpace(m[1]))
				if v != "∞" && v != "inf" && v != "无限" {
					if parsed, perr := strconv.ParseFloat(v, 64); perr == nil {
						data.Ratio = parsed
					}
				}
			}
		}
		if data.Upload == 0 {
			if m := nexusPHPUploadPattern.FindStringSubmatch(text); len(m) > 1 {
				data.Upload = parseSize(m[1])
			}
		}
		if data.Download == 0 {
			if m := nexusPHPDownPattern.FindStringSubmatch(text); len(m) > 1 {
				data.Download = parseSize(m[1])
			}
		}
		if data.Bonus == 0 {
			if m := nexusPHPBonusPattern.FindStringSubmatch(text); len(m) > 1 {
				clean := strings.ReplaceAll(m[1], ",", "")
				if parsed, perr := strconv.ParseFloat(clean, 64); perr == nil {
					data.Bonus = parsed
				}
			}
		}
		if data.Seeding == 0 {
			if v, ok := nexusPHPNextSiblingInt(infoBlock.Find("img.arrowup").First()); ok {
				data.Seeding = v
			}
		}
		if data.Leeching == 0 {
			if v, ok := nexusPHPNextSiblingInt(infoBlock.Find("img.arrowdown").First()); ok {
				data.Leeching = v
			}
		}
		if data.MessageUnread == 0 {
			if msgLink := infoBlock.Find("a[href*='messages.php']").First(); msgLink.Length() > 0 {
				if m := nexusPHPIntPattern.FindString(msgLink.Text()); m != "" {
					if v, convErr := strconv.Atoi(m); convErr == nil {
						data.MessageUnread = v
					}
				}
			}
		}
	}

	return data, nil
}

// nexusPHPNextSiblingInt 仅读取图标节点紧随其后的相邻文本/元素中的整数，
// 避免从父容器整段文本误抓分享率等无关数字。
func nexusPHPNextSiblingInt(sel *goquery.Selection) (int64, bool) {
	if sel == nil || sel.Length() == 0 {
		return 0, false
	}
	node := sel.Get(0)
	if node == nil {
		return 0, false
	}
	for sibling := node.NextSibling; sibling != nil; sibling = sibling.NextSibling {
		if sibling.Type == html.ElementNode && (strings.EqualFold(sibling.Data, "img") || strings.EqualFold(sibling.Data, "br")) {
			return 0, false
		}
		var raw string
		if sibling.FirstChild != nil {
			raw = (&goquery.Selection{Nodes: []*html.Node{sibling}}).Text()
		} else if sibling.Type == html.TextNode {
			raw = sibling.Data
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		clean := strings.ReplaceAll(raw, ",", "")
		if m := nexusPHPIntPattern.FindString(clean); m != "" {
			if v, err := strconv.ParseInt(m, 10, 64); err == nil {
				return v, true
			}
		}
		return 0, false
	}
	return 0, false
}

// RSSCursorKey 返回不暴露凭据的 RSS 游标键；未配置 RSS 时返回空串。
func (a *NexusPHPAdapter) RSSCursorKey() string {
	if a == nil || strings.TrimSpace(a.rssPath) == "" {
		return ""
	}
	digest := sha256.Sum256([]byte("moviepilot:nexusphp-rss:v1\x00" + a.base.String() + "\x00" + a.rssPath))
	return "sha256:" + hex.EncodeToString(digest[:])
}

// FetchRSS 拉取 NexusPHP 站点的 RSS 订阅流。
func (a *NexusPHPAdapter) FetchRSS(ctx context.Context, request RSSRequest) (RSSResponse, error) {
	ctx = a.requestContext(ctx)
	if strings.TrimSpace(a.rssPath) == "" {
		return RSSResponse{}, errors.New("NexusPHP 未配置 RSS 地址")
	}
	endpoint, err := resolveSiteURL(a.base, a.rssPath)
	if err != nil {
		return RSSResponse{}, err
	}
	headers := a.headers.Clone()
	if strings.TrimSpace(request.ETag) != "" {
		headers.Set("If-None-Match", strings.TrimSpace(request.ETag))
	}
	if strings.TrimSpace(request.LastModified) != "" {
		headers.Set("If-Modified-Since", strings.TrimSpace(request.LastModified))
	}
	resp, err := a.client.getResponseLimited(ctx, endpoint, headers, a.client.maxBodyBytes)
	if err != nil {
		return RSSResponse{}, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return RSSResponse{
			NotModified:  true,
			ETag:         resp.ETag,
			LastModified: resp.LastModified,
		}, nil
	}
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(resp.Body))
	if err != nil {
		return RSSResponse{}, fmt.Errorf("解析 NexusPHP RSS 失败: %w", err)
	}
	limit := request.Limit
	if limit <= 0 || limit > nexusPHPMaxLimit {
		limit = nexusPHPMaxLimit
	}
	items := make([]RSSItem, 0, min(limit, len(feed.Items)))
	for _, entry := range feed.Items {
		if len(items) >= limit {
			break
		}
		if entry == nil {
			continue
		}
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			continue
		}
		enclosureURL := ""
		var sizeBytes int64
		for _, enc := range entry.Enclosures {
			if enc != nil && strings.TrimSpace(enc.URL) != "" {
				enclosureURL = strings.TrimSpace(enc.URL)
				if parsedSize, convErr := strconv.ParseInt(strings.TrimSpace(enc.Length), 10, 64); convErr == nil && parsedSize > 0 {
					sizeBytes = parsedSize
				}
				break
			}
		}
		if enclosureURL == "" {
			enclosureURL = strings.TrimSpace(entry.Link)
		}
		if enclosureURL == "" {
			continue
		}
		if _, err := resolveSiteURL(a.base, enclosureURL); err != nil {
			continue
		}
		downloadID := base64.RawURLEncoding.EncodeToString([]byte(enclosureURL))
		detailURL := strings.TrimSpace(entry.Link)
		published := time.Time{}
		if entry.PublishedParsed != nil {
			published = entry.PublishedParsed.UTC()
		} else if entry.UpdatedParsed != nil {
			published = entry.UpdatedParsed.UTC()
		}
		itemKey := RSSItemKey(a.id, entry.GUID, detailURL, enclosureURL, title, published, sizeBytes)
		items = append(items, RSSItem{
			ItemKey: itemKey,
			GUID:    strings.TrimSpace(entry.GUID),
			Resource: Resource{
				SiteID:      a.id,
				Site:        a.name,
				ItemKey:     itemKey,
				Title:       title,
				Description: strings.TrimSpace(entry.Description),
				DetailURL:   detailURL,
				DownloadURL: fmt.Sprintf("/api/v1/resource/download/%d/%s", a.id, downloadID),
				TorrentID:   nexusPHPExtractID(detailURL),
				DownloadID:  downloadID,
				SizeBytes:   sizeBytes,
				PublishedAt: published,
			},
		})
	}
	return RSSResponse{
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Items:        items,
	}, nil
}

func nexusPHPLooksUnauthenticated(body []byte) bool {
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "action=\"takelogin.php\"") || strings.Contains(lower, "action='takelogin.php'") {
		return true
	}
	if strings.Contains(lower, "name=\"username\"") && strings.Contains(lower, "name=\"password\"") && !strings.Contains(lower, "table class=\"torrents\"") && !strings.Contains(lower, "id=\"info_block\"") {
		return true
	}
	return false
}

func nexusPHPExtractID(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(parsed.Query().Get("id"))
	if validNumericID(id) {
		return id
	}
	return ""
}

var (
	nexusPHPBrTagRE       = regexp.MustCompile(`(?i)<br\s*/?>`)
	nexusPHPPromoPrefixRE = regexp.MustCompile(`^(?:\s*(?:\(新\)|（新）|\[(?:热门|置顶|推荐|免费|2X免费|50%|30%|官方|禁转|驻站|限转|首发)\]|剩余时间\s*[:：]\s*(?:\d+\s*天)?\s*(?:\d+\s*时|\d+\s*小时)?\s*(?:\d+\s*分(?:钟)?)?))+`)
)

var nexusPHPBadgeWords = map[string]struct{}{
	"新": {}, "(新)": {}, "（新）": {}, "热门": {}, "[热门]": {}, "置顶": {}, "[置顶]": {},
	"推荐": {}, "[推荐]": {}, "免费": {}, "2x免费": {}, "50%": {}, "30%": {},
	"官方": {}, "禁转": {}, "限转": {}, "驻站": {}, "首发": {}, "独占": {}, "自购": {}, "自压": {},
	"国语": {}, "粤语": {}, "中字": {}, "双语": {}, "简繁": {}, "特效": {},
	"hdr": {}, "hdr10": {}, "hdr10+": {}, "dovi": {}, "杜比": {}, "高码": {},
	"分集": {}, "完结": {}, "合集": {}, "短剧": {},
}

func isNexusPHPBadgeElement(sel *goquery.Selection) bool {
	if sel == nil {
		return false
	}
	cls := strings.ToLower(strings.TrimSpace(sel.AttrOr("class", "")))
	for _, marker := range []string{"tag", "label", "badge", "hot", "new", "free", "promo"} {
		if strings.Contains(cls, marker) {
			return true
		}
	}
	text := strings.ToLower(strings.TrimSpace(sel.Text()))
	if text == "" {
		return true
	}
	if _, ok := nexusPHPBadgeWords[text]; ok {
		return true
	}
	style := strings.ToLower(strings.TrimSpace(sel.AttrOr("style", "")))
	if strings.Contains(style, "background") && len([]rune(text)) <= 6 && !strings.ContainsAny(text, " |/") {
		return true
	}
	return false
}

func cleanNexusPHPSubtitleText(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	text = strings.TrimSpace(nexusPHPPromoPrefixRE.ReplaceAllString(text, ""))
	return text
}

func extractCleanSubtitleFromSelection(sel *goquery.Selection) string {
	clone := sel.Clone()
	clone.Find("a, img").Remove()
	clone.Find("span, font, b").Each(func(_ int, child *goquery.Selection) {
		if isNexusPHPBadgeElement(child) {
			child.Remove()
		}
	})
	return cleanNexusPHPSubtitleText(clone.Text())
}

func nexusPHPExtractDescription(row, detailLink *goquery.Selection) string {
	// 优先取常见副标题元素，避免把整个单元格标签拼进描述。
	for _, selector := range []string{".torrent-subtitle", ".subtitle", "table.torrentname td.embedded"} {
		if sel := row.Find(selector).First(); sel.Length() > 0 {
			if selector == "table.torrentname td.embedded" {
				// 优先截取最后一个 <br> 之后的副标题行，剥离第一行的标题、促销剩余时间与徽章。
				if rawHTML, err := sel.Html(); err == nil && nexusPHPBrTagRE.MatchString(rawHTML) {
					parts := nexusPHPBrTagRE.Split(rawHTML, -1)
					for idx := len(parts) - 1; idx >= 1; idx-- {
						fragDoc, fragErr := goquery.NewDocumentFromReader(strings.NewReader("<div>" + parts[idx] + "</div>"))
						if fragErr != nil {
							continue
						}
						if text := extractCleanSubtitleFromSelection(fragDoc.Find("div").First()); text != "" {
							return text
						}
					}
				}
				if text := extractCleanSubtitleFromSelection(sel); text != "" {
					return text
				}
			} else if text := cleanNexusPHPSubtitleText(sel.Text()); text != "" {
				return text
			}
		}
	}
	if detailLink != nil {
		parent := detailLink.Parent()
		if parent.Length() > 0 {
			if text := extractCleanSubtitleFromSelection(parent); text != "" {
				return text
			}
		}
	}
	return ""
}

func nexusPHPExtractPromo(row *goquery.Selection) (float64, float64) {
	down, up := 1.0, 1.0
	if row.Find("img.pro_free2up, span.pro_free2up, .free2up").Length() > 0 {
		return 0, 2
	}
	if row.Find("img.pro_free, span.pro_free, .free").Length() > 0 {
		return 0, 1
	}
	if row.Find("img.pro_50pctdown2up, span.pro_50pctdown2up").Length() > 0 {
		return 0.5, 2
	}
	if row.Find("img.pro_50pctdown, span.pro_50pctdown").Length() > 0 {
		return 0.5, 1
	}
	if row.Find("img.pro_30pctdown, span.pro_30pctdown").Length() > 0 {
		return 0.3, 1
	}
	if row.Find("img.pro_2up, span.pro_2up").Length() > 0 {
		return 1, 2
	}
	row.Find("img").EachWithBreak(func(_ int, img *goquery.Selection) bool {
		alt := strings.ToLower(strings.TrimSpace(img.AttrOr("alt", "") + " " + img.AttrOr("title", "")))
		switch {
		case strings.Contains(alt, "2x free") || strings.Contains(alt, "2xfree"):
			down, up = 0, 2
			return false
		case strings.Contains(alt, "free"):
			down, up = 0, 1
			return false
		case strings.Contains(alt, "50%") && strings.Contains(alt, "2x"):
			down, up = 0.5, 2
			return false
		case strings.Contains(alt, "50%"):
			down, up = 0.5, 1
			return false
		case strings.Contains(alt, "30%"):
			down, up = 0.3, 1
			return false
		case strings.Contains(alt, "2x"):
			down, up = 1, 2
			return false
		}
		return true
	})
	return down, up
}

var nexusPHPLabelIgnoreWords = map[string]struct{}{
	"新": {}, "(新)": {}, "（新）": {}, "热门": {}, "[热门]": {}, "置顶": {}, "[置顶]": {},
	"推荐": {}, "[推荐]": {}, "免费": {}, "2x免费": {}, "50%": {}, "30%": {}, "2x": {}, "free": {}, "2xfree": {},
}

func nexusPHPExtractLabels(row *goquery.Selection) []string {
	seen := make(map[string]struct{})
	var labels []string
	addLabel := func(raw string) {
		text := strings.TrimSpace(raw)
		if text == "" || len(text) > 32 || strings.Contains(text, "剩余时间") {
			return
		}
		if _, ignore := nexusPHPLabelIgnoreWords[strings.ToLower(text)]; ignore {
			return
		}
		if _, dup := seen[text]; !dup {
			seen[text] = struct{}{}
			labels = append(labels, text)
		}
	}
	row.Find("span.tags, span.label, span.tag, span.optiontag, font.tag").Each(func(_ int, sel *goquery.Selection) {
		addLabel(sel.Text())
	})
	// NexusPHP v1.8+（如 ZMPT 等站点）使用内联 background 样式渲染「官方」「驻站」「中字」等标签徽章。
	scope := row.Find("table.torrentname")
	if scope.Length() == 0 {
		scope = row
	}
	scope.Find("span[style*='background'], font[style*='background']").Each(func(_ int, sel *goquery.Selection) {
		text := strings.TrimSpace(sel.Text())
		if len([]rune(text)) <= 8 && !strings.ContainsAny(text, " |/:：") {
			addLabel(text)
		}
	})
	return labels
}

func nexusPHPExtractIMDb(row *goquery.Selection) string {
	imdb := ""
	row.Find("a[href*='imdb.com']").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		if m := nexusPHPIMDbPattern.FindStringSubmatch(a.AttrOr("href", "")); len(m) > 1 {
			imdb = strings.ToLower(m[1])
			return false
		}
		return true
	})
	if imdb == "" {
		if m := nexusPHPIMDbPattern.FindStringSubmatch(row.Text()); len(m) > 1 {
			imdb = strings.ToLower(m[1])
		}
	}
	return imdb
}

func nexusPHPDetectHR(row *goquery.Selection) bool {
	if row.Find("img.hitandrun, span.hitandrun, .hr").Length() > 0 {
		return true
	}
	found := false
	row.Find("img, span").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		hint := strings.ToLower(s.AttrOr("title", "") + " " + s.AttrOr("alt", ""))
		if strings.Contains(hint, "hit and run") || strings.Contains(hint, "h&r") {
			found = true
			return false
		}
		return true
	})
	return found
}

func nexusPHPFindDetailLink(row *goquery.Selection) (*goquery.Selection, string) {
	pick := func(links *goquery.Selection) (*goquery.Selection, string) {
		var (
			selected *goquery.Selection
			title    string
		)
		links.EachWithBreak(func(_ int, link *goquery.Selection) bool {
			href := strings.ToLower(strings.TrimSpace(link.AttrOr("href", "")))
			if strings.Contains(href, "#startcomments") || strings.Contains(href, "cmtpage=") {
				return true
			}
			candidate := strings.TrimSpace(link.AttrOr("title", ""))
			if candidate == "" {
				candidate = strings.TrimSpace(link.Text())
			}
			if candidate == "" {
				return true
			}
			selected = link
			title = candidate
			return false
		})
		return selected, title
	}
	if link, title := pick(row.Find("table.torrentname a[href*='details.php']")); link != nil {
		return link, title
	}
	return pick(row.Find("a[href*='details.php']"))
}

func nexusPHPExtractCategory(row *goquery.Selection) string {
	img := row.ChildrenFiltered("td").First().Find("img").First()
	if img.Length() > 0 {
		if alt := strings.TrimSpace(img.AttrOr("alt", "")); alt != "" {
			return alt
		}
		if title := strings.TrimSpace(img.AttrOr("title", "")); title != "" {
			return title
		}
	}
	return ""
}

func nexusPHPExtractCategoryID(row *goquery.Selection) string {
	href := strings.TrimSpace(row.ChildrenFiltered("td").First().Find("a[href*='cat=']").First().AttrOr("href", ""))
	if href == "" {
		return ""
	}
	parsed, err := url.Parse(href)
	if err != nil {
		return ""
	}
	cat := strings.TrimSpace(parsed.Query().Get("cat"))
	if validNumericID(cat) {
		return cat
	}
	return ""
}

func nexusPHPExtractRowMetrics(row *goquery.Selection) (sizeBytes int64, seeders, peers, grabs int, publishedAt time.Time) {
	cells := row.ChildrenFiltered("td")
	if cells.Length() < 4 {
		return
	}
	sizeIdx := -1
	cells.Each(func(i int, cell *goquery.Selection) {
		if i < 2 {
			return
		}
		if publishedAt.IsZero() {
			if span := cell.Find("span[title]").First(); span.Length() > 0 {
				if t := parseNexusPHPTime(span.AttrOr("title", "")); !t.IsZero() {
					publishedAt = t
				}
			}
			if publishedAt.IsZero() {
				if m := nexusPHPDateTimeRegexp.FindString(cell.Text()); m != "" {
					if t := parseNexusPHPTime(m); !t.IsZero() {
						publishedAt = t
					}
				}
			}
		}
		if sizeIdx < 0 {
			raw := strings.Join(strings.Fields(cell.Text()), " ")
			if nexusPHPSizeCellRegexp.MatchString(raw) {
				if parsed := parseSize(raw); parsed > 0 {
					sizeBytes = parsed
					sizeIdx = i
				}
			}
		}
	})
	// 标准 NexusPHP 列表在体积列之后依次为：做种数、下载数、完成数。
	if sizeIdx >= 0 {
		if sizeIdx+1 < cells.Length() {
			seeders = parseCommaInt(cells.Eq(sizeIdx + 1).Text())
		}
		if sizeIdx+2 < cells.Length() {
			peers = parseCommaInt(cells.Eq(sizeIdx + 2).Text())
		}
		if sizeIdx+3 < cells.Length() {
			grabs = parseCommaInt(cells.Eq(sizeIdx + 3).Text())
		}
	}
	return
}

func parseNexusPHPTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	loc := siteUserDataLocation()
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, value, loc); err == nil {
			return parsed
		}
	}
	return parseTime(value)
}

func parseCommaInt(raw string) int {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if m := nexusPHPIntPattern.FindString(clean); m != "" {
		if v, err := strconv.Atoi(m); err == nil {
			return v
		}
	}
	return 0
}
