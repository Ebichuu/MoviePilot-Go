package schemas

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

var (
	reNexusUID      = regexp.MustCompile(`userdetails\.php\?(?:id|uuid)=([0-9A-Za-z_-]+)`)
	reNexusUpload   = regexp.MustCompile(`(?i)(?:上[传傳]量?|uploaded)\s*[:：]?\s*([0-9,]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B))`)
	reNexusDownload = regexp.MustCompile(`(?i)(?:下[载載]量?|downloaded)\s*[:：]?\s*([0-9,]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B))`)
	reNexusRatio    = regexp.MustCompile(`(?i)(?:分享率|ratio)\s*[:：]?\s*([0-9,]+(?:\.[0-9]+)?|∞|inf|无限)`)
	reNexusBonus    = regexp.MustCompile(`(?i)(?:魔力值|魔力|积分|做种积分|bonus|karma)\s*[:：]?\s*([0-9,]+(?:\.[0-9]+)?)`)
	reNexusJoinAt   = regexp.MustCompile(`(?i)(?:加入日期|注册时间|join\s*date)\s*[:：]?\s*(\d{4}-\d{2}-\d{2}(?:\s+\d{2}:\d{2}:\d{2})?)`)
	reNexusDateTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?`)
	reNexusSizeCell = regexp.MustCompile(`(?i)^\s*[0-9]+(?:\.[0-9]+)?\s*(?:[KMGTPE]i?B|B)\s*$`)
)

// NexusPHPDriver 实现通用 NexusPHP 架构模板。
type NexusPHPDriver struct{}

var _ service.Driver = (*NexusPHPDriver)(nil)

func (d *NexusPHPDriver) ResolverKind(ms site.MergedSite) string { return "nexusphp" }

func (d *NexusPHPDriver) SearchPage(
	ctx context.Context,
	tr *transport.Transport,
	ms site.MergedSite,
	keyword string,
	imdbID string,
	categories []string,
	page int,
) (site.SiteResult, error) {
	searchPath := "/torrents.php"
	kwParam := "search"
	pageParam := "page"
	params := url.Values{}
	if ms.Def.Search != nil {
		if p := strings.TrimSpace(ms.Def.Search.Path); p != "" {
			searchPath = p
		}
		if k := strings.TrimSpace(ms.Def.Search.KeywordParam); k != "" {
			kwParam = k
		}
		if p := strings.TrimSpace(ms.Def.Search.PageParam); p != "" {
			pageParam = p
		}
		for k, v := range ms.Def.Search.Params {
			params.Set(k, v)
		}
	}

	kw := strings.TrimSpace(keyword)
	imdb := strings.TrimSpace(imdbID)
	if imdb == "" && strings.HasPrefix(strings.ToLower(kw), "tt") && engine.ExtractIMDbID(kw) != "" {
		imdb = engine.ExtractIMDbID(kw)
	}
	if imdb != "" {
		params.Set(kwParam, imdb)
		if params.Get("search_area") == "" {
			params.Set("search_area", "4")
		}
	} else if kw != "" {
		params.Set(kwParam, kw)
	}
	if page > 0 {
		start := 0
		if ms.Def.Search != nil {
			start = ms.Def.Search.PageStart
		}
		params.Set(pageParam, strconv.Itoa(page+start))
	}
	applyNexusCategories(params, ms.Def, categories)

	req := BaseRequest(ms, searchPath)
	req.Query = params
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  resp.Status,
			Message: resp.Message,
		}, resp.Err
	}

	resources, err := parseNexusPHPTorrentList(ms, resp.Body)
	if err != nil {
		return site.SiteResult{
			SiteID:  ms.Setting.SiteID,
			Site:    ms.EffectiveName(),
			Status:  site.StatusParseError,
			Message: err.Error(),
		}, err
	}
	status := site.StatusOK
	if len(resources) == 0 {
		status = site.StatusEmpty
	}
	return site.SiteResult{
		SiteID:    ms.Setting.SiteID,
		Site:      ms.EffectiveName(),
		Status:    status,
		Resources: resources,
	}, nil
}

func (d *NexusPHPDriver) FetchRSS(ctx context.Context, tr *transport.Transport, ms site.MergedSite, req site.RSSRequest) (site.RSSResult, error) {
	return FetchStandardRSS(ctx, tr, ms, req)
}

func (d *NexusPHPDriver) Download(ctx context.Context, tr *transport.Transport, ms site.MergedSite, ref site.DownloadRef) (site.TorrentFile, error) {
	target := strings.TrimSpace(ref.DownloadURL)
	if target == "" && ref.TorrentID != "" {
		target = "/download.php?id=" + url.QueryEscape(ref.TorrentID)
		if ms.Setting.Passkey != "" {
			target += "&passkey=" + url.QueryEscape(ms.Setting.Passkey)
		}
	}
	return service.DirectDownloadTorrent(ctx, tr, ms, target)
}

func (d *NexusPHPDriver) UserData(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.UserDataResult, error) {
	data := NewUserDataResult(ms)
	indexResp := tr.Do(ctx, BaseRequest(ms, "/index.php"))
	if indexResp.Status.IsFailure() {
		data.Status = indexResp.Status
		data.ErrMsg = StrPtr(indexResp.Message)
		return data, indexResp.Err
	}
	indexHTML := string(indexResp.Body)
	indexDoc, err := goquery.NewDocumentFromReader(strings.NewReader(indexHTML))
	if err != nil {
		data.Status = site.StatusParseError
		data.ErrMsg = StrPtr("解析站点首页 HTML 失败")
		return data, err
	}

	var userID string
	var detailHref string
	for _, sel := range []string{
		"#info_block a[href*='userdetails.php'][href*='id=']",
		"a[href*='userdetails.php'][class*='Name']",
		"a[href*='userdetails.php']",
	} {
		link := indexDoc.Find(sel).First()
		if link.Length() > 0 {
			if name := strings.TrimSpace(link.Text()); name != "" && data.Username == nil {
				data.Username = StrPtr(name)
			}
			if cls := strings.TrimSpace(link.AttrOr("class", "")); strings.HasSuffix(cls, "_Name") && data.UserLevel == nil {
				lvl := strings.TrimSuffix(cls, "_Name")
				data.UserLevel = StrPtr(lvl)
			}
			href := strings.TrimSpace(link.AttrOr("href", ""))
			if href != "" {
				detailHref = href
				if m := reNexusUID.FindStringSubmatch(href); len(m) >= 2 {
					userID = m[1]
				}
			}
			break
		}
	}
	if userID != "" {
		if n, convErr := strconv.ParseInt(userID, 10, 64); convErr == nil {
			data.UserID = n
		} else {
			data.UserID = userID
		}
	}

	// 从首页信息栏提取基础数据
	extractNexusUserMetrics(&data, indexHTML, indexDoc)

	// 若有 userdetails 链接，进一步抓详情页补全注册时间/等级/精确做种数据
	if detailHref != "" {
		detailResp := tr.Do(ctx, BaseRequest(ms, detailHref))
		if !detailResp.Status.IsFailure() && len(detailResp.Body) > 0 {
			detailHTML := string(detailResp.Body)
			if detailDoc, parseErr := goquery.NewDocumentFromReader(strings.NewReader(detailHTML)); parseErr == nil {
				extractNexusUserMetrics(&data, detailHTML, detailDoc)
				applyCustomUserSelectors(&data, detailDoc, ms.Def.UserInfo)
			}
		}
	}
	applyCustomUserSelectors(&data, indexDoc, ms.Def.UserInfo)

	if data.Ratio == 0 && data.Download > 0 {
		data.Ratio = math.Round(float64(data.Upload)/float64(data.Download)*1000) / 1000
	}
	return data, nil
}

func (d *NexusPHPDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	path := "/attendance.php"
	if ms.Def.CheckIn != nil && strings.TrimSpace(ms.Def.CheckIn.Path) != "" {
		path = strings.TrimSpace(ms.Def.CheckIn.Path)
	}
	req := BaseRequest(ms, path)
	if ms.Def.CheckIn != nil && strings.TrimSpace(ms.Def.CheckIn.Method) != "" {
		req.Method = strings.ToUpper(strings.TrimSpace(ms.Def.CheckIn.Method))
	}
	resp := tr.Do(ctx, req)
	if resp.StatusCode == http.StatusNotFound {
		// 无 attendance.php 的站点回退首页保活
		keepResp := tr.Do(ctx, BaseRequest(ms, "/index.php"))
		if keepResp.Status.IsFailure() {
			return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: keepResp.Status, Message: keepResp.Message}, keepResp.Err
		}
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Signed: true, Status: site.StatusOK, Message: "已模拟登录保活"}, nil
	}
	if resp.Status.IsFailure() {
		return site.CheckInResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	return ClassifySignInHTML(ms.Setting.SiteID, ms.EffectiveName(), string(resp.Body), ms.Def.CheckIn), nil
}

func (d *NexusPHPDriver) RenewCookie(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (string, error) {
	if strings.TrimSpace(cred.Username) == "" || strings.TrimSpace(cred.Password) == "" {
		return "", errors.New("用户名和密码不能为空")
	}
	form := url.Values{}
	form.Set("username", cred.Username)
	form.Set("password", cred.Password)
	form.Set("logout", "no")
	if code := strings.TrimSpace(cred.TwoFA); code != "" {
		form.Set("two_step_code", code)
		form.Set("code", code)
	}
	req := BaseRequest(ms, "/takelogin.php")
	req.Method = http.MethodPost
	req.ContentType = "application/x-www-form-urlencoded"
	req.Body = []byte(form.Encode())
	req.Cookie = ""
	req.NoRedirect = true
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	req.Referer = ResolveAbsoluteURL(ms.EffectiveURL(), "/login.php")

	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() && resp.StatusCode >= 400 {
		return "", errors.New(resp.Message)
	}
	cookie := FormatCookies(resp.Cookies)
	if cookie == "" {
		return "", errors.New("站点未返回登录 Cookie，请确认账号密码、两步验证码，或该站点开启了图形验证码需使用 CookieCloud 同步")
	}
	return cookie, nil
}

func (d *NexusPHPDriver) Test(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.TestResult, error) {
	req := BaseRequest(ms, "/index.php")
	req.SkipPauseCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{
			SiteID:     ms.Setting.SiteID,
			Site:       ms.EffectiveName(),
			Success:    false,
			Status:     resp.Status,
			Message:    resp.Message,
			Recordable: !errors.Is(resp.Err, context.Canceled),
		}, resp.Err
	}
	return site.TestResult{
		SiteID:     ms.Setting.SiteID,
		Site:       ms.EffectiveName(),
		Success:    true,
		Status:     site.StatusOK,
		Message:    "连接成功",
		Recordable: true,
	}, nil
}

func (d *NexusPHPDriver) VerifyCredential(ctx context.Context, tr *transport.Transport, ms site.MergedSite, cred site.Credentials) (site.TestResult, error) {
	passkey := strings.TrimSpace(cred.Passkey)
	if passkey == "" {
		passkey = strings.TrimSpace(ms.Setting.Passkey)
	}
	if passkey == "" {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: site.StatusMissingConfig, Message: "缺少 Passkey"}, errors.New("缺少 Passkey")
	}
	q := url.Values{}
	q.Set("rows", "1")
	q.Set("passkey", passkey)
	req := BaseRequest(ms, "/torrentrss.php")
	req.Query = q
	req.SkipPauseCheck = true
	req.BypassAuthCheck = true
	resp := tr.Do(ctx, req)
	if resp.Status.IsFailure() {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Status: resp.Status, Message: resp.Message}, resp.Err
	}
	bodyLower := strings.ToLower(string(resp.Body))
	if strings.Contains(bodyLower, "<rss") || strings.Contains(bodyLower, "<feed") {
		return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: true, Status: site.StatusOK, Message: "Passkey 验证通过"}, nil
	}
	return site.TestResult{SiteID: ms.Setting.SiteID, Site: ms.EffectiveName(), Success: false, Status: site.StatusNeedLogin, Message: "Passkey 无效或站点未返回有效 RSS"}, errors.New("Passkey 无效")
}

func applyNexusCategories(params url.Values, def site.Definition, categories []string) {
	if len(categories) == 0 {
		return
	}
	catKey := "cat"
	crossMode := "append"
	if def.Search != nil {
		if def.Search.CategoryParam != "" {
			catKey = def.Search.CategoryParam
		}
		if def.Search.CategoryCrossMode != "" {
			crossMode = strings.ToLower(def.Search.CategoryCrossMode)
		}
	}
	if len(def.Categories) > 0 && def.Categories[0].Key != "" {
		catKey = def.Categories[0].Key
		if def.Categories[0].Cross != "" {
			crossMode = strings.ToLower(def.Categories[0].Cross)
		}
	}

	ids := resolveCategoryIDs(def, categories)
	if len(ids) == 0 {
		return
	}
	switch crossMode {
	case "brackets":
		for _, id := range ids {
			params.Add(catKey+"[]", id)
		}
	case "comma":
		params.Set(catKey, strings.Join(ids, ","))
	default:
		// NexusPHP 标准：cat401=1&cat402=1
		for _, id := range ids {
			params.Set(catKey+id, "1")
		}
	}
}

func resolveCategoryIDs(def site.Definition, requested []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(requested))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	flat := def.FlatCategories()
	for _, raw := range requested {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if _, err := strconv.Atoi(tok); err == nil {
			add(tok)
			continue
		}
		lt := strings.ToLower(tok)
		for _, opt := range flat {
			if strings.EqualFold(opt.ID, tok) || strings.EqualFold(opt.Name, tok) || strings.EqualFold(opt.Type, lt) {
				add(opt.ID)
			} else if (lt == "movie" || lt == "movies" || lt == "电影") && (strings.Contains(opt.Name, "电影") || strings.Contains(opt.Name, "電影") || strings.Contains(strings.ToLower(opt.Name), "movie")) {
				add(opt.ID)
			} else if (lt == "tv" || lt == "电视剧") && (strings.Contains(opt.Name, "剧") || strings.Contains(opt.Name, "劇") || strings.Contains(strings.ToLower(opt.Name), "tv")) {
				add(opt.ID)
			} else if (lt == "anime" || lt == "动漫") && (strings.Contains(opt.Name, "动漫") || strings.Contains(opt.Name, "動畫") || strings.Contains(strings.ToLower(opt.Name), "anime")) {
				add(opt.ID)
			}
		}
	}
	return out
}

func parseNexusPHPTorrentList(ms site.MergedSite, body []byte) ([]site.Resource, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("解析 NexusPHP 列表页失败: %w", err)
	}
	baseURL := ms.EffectiveURL()

	// 若站点定义指定了自定义行选择器，则优先使用
	rowsSel := ""
	if ms.Def.Search != nil {
		rowsSel = strings.TrimSpace(ms.Def.Search.RowsSelector)
	}
	var rows *goquery.Selection
	if rowsSel != "" {
		rows = doc.Find(rowsSel)
	}
	if rows == nil || rows.Length() == 0 {
		rows = doc.Find("table.torrents > tbody > tr, table.torrents > tr")
	}

	resources := make([]site.Resource, 0, rows.Length())
	rows.Each(func(idx int, row *goquery.Selection) {
		if row.Find("td.colhead, th").Length() > 0 && row.Find("a[href*='details.php']").Length() == 0 {
			return
		}
		res, ok := parseNexusRow(ms, baseURL, row)
		if ok {
			resources = append(resources, res)
		}
	})
	return resources, nil
}

func parseNexusRow(ms site.MergedSite, baseURL string, row *goquery.Selection) (site.Resource, bool) {
	var selectors map[string]site.FieldSelector
	if ms.Def.Search != nil {
		selectors = ms.Def.Search.Selectors
	}

	// 1. 详情页与标题
	var detailHref, title, subTitle, downloadHref, torrentID string
	if selectors != nil {
		if sel, ok := selectors["title"]; ok {
			title = engine.ExtractField(row, sel)
		}
		if sel, ok := selectors["subTitle"]; ok {
			subTitle = engine.ExtractField(row, sel)
		}
		if sel, ok := selectors["url"]; ok {
			detailHref = engine.ExtractField(row, sel)
		}
		if sel, ok := selectors["link"]; ok {
			downloadHref = engine.ExtractField(row, sel)
		}
		if sel, ok := selectors["id"]; ok {
			torrentID = engine.ExtractField(row, sel)
		}
	}

	if title == "" || detailHref == "" {
		titleLink := row.Find("a[href*='details.php?id='][title], a[href*='details.php?id=']").First()
		if titleLink.Length() == 0 {
			return site.Resource{}, false
		}
		if detailHref == "" {
			detailHref = strings.TrimSpace(titleLink.AttrOr("href", ""))
		}
		if title == "" {
			title = strings.TrimSpace(titleLink.AttrOr("title", ""))
			if title == "" {
				title = strings.TrimSpace(titleLink.Text())
			}
		}
		if subTitle == "" {
			if td := titleLink.Closest("td"); td.Length() > 0 {
				if rawHTML, err := td.Html(); err == nil {
					parts := strings.Split(rawHTML, "<br")
					if len(parts) > 1 {
						lastPart := parts[len(parts)-1]
						if gt := strings.Index(lastPart, ">"); gt >= 0 {
							lastPart = lastPart[gt+1:]
						}
						if subDoc, err := goquery.NewDocumentFromReader(strings.NewReader(lastPart)); err == nil {
							subTitle = strings.TrimSpace(subDoc.Text())
						}
					}
				}
			}
		}
	}
	if title == "" {
		return site.Resource{}, false
	}

	if downloadHref == "" {
		dlLink := row.Find("a[href*='download.php?id=']").First()
		if dlLink.Length() > 0 {
			downloadHref = strings.TrimSpace(dlLink.AttrOr("href", ""))
		}
	}
	if torrentID == "" {
		torrentID = engine.ExtractQueryParam(detailHref, "id")
		if torrentID == "" {
			torrentID = engine.ExtractQueryParam(downloadHref, "id")
		}
	}
	if downloadHref == "" && torrentID != "" {
		downloadHref = "/download.php?id=" + torrentID
	}

	// 2. 大小、做种、下载、完成数、时间
	var sizeBytes int64
	var seeders, leechers, grabs int
	var pubStr string
	if selectors != nil {
		if sel, ok := selectors["size"]; ok {
			sizeBytes = engine.ParseSize(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["seeders"]; ok {
			seeders = engine.ParseInt(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["leechers"]; ok {
			leechers = engine.ParseInt(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["completed"]; ok {
			grabs = engine.ParseInt(engine.ExtractField(row, sel))
		}
		if sel, ok := selectors["time"]; ok {
			pubStr = engine.ExtractField(row, sel)
		}
	}

	// 兜底按标准 NexusPHP 列特征推断（避免不同站列偏移）
	if sizeBytes == 0 || (seeders == 0 && leechers == 0 && grabs == 0) {
		var numericCells []int
		row.ChildrenFiltered("td").Each(func(_ int, td *goquery.Selection) {
			txt := strings.TrimSpace(td.Text())
			if pubStr == "" {
				if spanTitle := strings.TrimSpace(td.Find("span[title]").First().AttrOr("title", "")); reNexusDateTime.MatchString(spanTitle) {
					pubStr = reNexusDateTime.FindString(spanTitle)
				} else if m := reNexusDateTime.FindString(txt); m != "" {
					pubStr = m
				}
			}
			if sizeBytes == 0 && reNexusSizeCell.MatchString(txt) {
				sizeBytes = engine.ParseSize(txt)
				return
			}
			if sizeBytes > 0 {
				cleaned := strings.ReplaceAll(txt, ",", "")
				if n, err := strconv.Atoi(cleaned); err == nil && n >= 0 {
					numericCells = append(numericCells, n)
				}
			}
		})
		if seeders == 0 && len(numericCells) >= 1 {
			seeders = numericCells[0]
		}
		if leechers == 0 && len(numericCells) >= 2 {
			leechers = numericCells[1]
		}
		if grabs == 0 && len(numericCells) >= 3 {
			grabs = numericCells[2]
		}
	}

	// 3. 促销倍率、标签、H&R、分类、IMDb
	downFactor, upFactor := 1.0, 1.0
	var labels []string
	hitAndRun := false
	if row.Find("img.pro_free2up, img[alt='2X Free']").Length() > 0 {
		downFactor, upFactor = 0, 2
		labels = append(labels, "2XFree")
	} else if row.Find("img.pro_free, img[alt='Free']").Length() > 0 {
		downFactor = 0
		labels = append(labels, "Free")
	} else if row.Find("img.pro_50pctdown2up").Length() > 0 {
		downFactor, upFactor = 0.5, 2
		labels = append(labels, "2X50%")
	} else if row.Find("img.pro_50pctdown, img[alt='50%']").Length() > 0 {
		downFactor = 0.5
		labels = append(labels, "50%")
	} else if row.Find("img.pro_30pctdown, img[alt='30%']").Length() > 0 {
		downFactor = 0.3
		labels = append(labels, "30%")
	} else if row.Find("img.pro_2up, img[alt='2X']").Length() > 0 {
		upFactor = 2
		labels = append(labels, "2X")
	}
	if row.Find("img.hitandrun, img[alt='H&R'], span.hitandrun").Length() > 0 {
		hitAndRun = true
	}
	if ms.Def.Search != nil && len(ms.Def.Search.Tags) > 0 {
		for _, tag := range ms.Def.Search.Tags {
			if engine.MatchTag(row, tag) {
				labels = append(labels, tag.Name)
			}
		}
		if len(labels) > 0 {
			td, tu := ApplyPromotionFromTags(labels)
			if td < downFactor {
				downFactor = td
			}
			if tu > upFactor {
				upFactor = tu
			}
		}
	}

	category := strings.TrimSpace(row.Find("td:first-child img[alt]").First().AttrOr("alt", ""))
	if category == "" {
		category = strings.TrimSpace(row.Find("td:first-child a[title]").First().AttrOr("title", ""))
	}
	imdbID := engine.ExtractIMDbID(row.Text() + " " + row.Find("a[href*='imdb.com']").First().AttrOr("href", ""))

	detailURL := ResolveAbsoluteURL(baseURL, detailHref)
	downloadURL := ResolveAbsoluteURL(baseURL, downloadHref)
	if ms.Setting.Passkey != "" && downloadURL != "" && !strings.Contains(downloadURL, "passkey=") && strings.Contains(downloadURL, "download.php") {
		if strings.Contains(downloadURL, "?") {
			downloadURL += "&passkey=" + url.QueryEscape(ms.Setting.Passkey)
		} else {
			downloadURL += "?passkey=" + url.QueryEscape(ms.Setting.Passkey)
		}
	}

	return site.Resource{
		SiteID:               ms.Setting.SiteID,
		Site:                 ms.EffectiveName(),
		Title:                title,
		Description:          subTitle,
		DetailURL:            detailURL,
		DownloadURL:          downloadURL,
		TorrentID:            torrentID,
		DownloadID:           torrentID,
		SizeBytes:            sizeBytes,
		Seeders:              seeders,
		Peers:                leechers,
		Grabs:                grabs,
		PublishedAt:          engine.ParseTime(pubStr),
		IMDBID:               imdbID,
		Labels:               labels,
		Category:             category,
		HitAndRun:            hitAndRun,
		DownloadVolumeFactor: FloatPtr(downFactor),
		UploadVolumeFactor:   FloatPtr(upFactor),
	}, true
}

func extractNexusUserMetrics(data *site.UserDataResult, rawHTML string, doc *goquery.Document) {
	if data.Upload == 0 {
		if m := reNexusUpload.FindStringSubmatch(rawHTML); len(m) >= 2 {
			data.Upload = engine.ParseSize(m[1])
		}
	}
	if data.Download == 0 {
		if m := reNexusDownload.FindStringSubmatch(rawHTML); len(m) >= 2 {
			data.Download = engine.ParseSize(m[1])
		}
	}
	if data.Ratio == 0 {
		if m := reNexusRatio.FindStringSubmatch(rawHTML); len(m) >= 2 {
			v := strings.ToLower(strings.TrimSpace(m[1]))
			if v == "∞" || v == "inf" || v == "无限" {
				data.Ratio = 0
			} else {
				data.Ratio = engine.ParseNumber(v)
			}
		}
	}
	if data.Bonus == 0 {
		if m := reNexusBonus.FindStringSubmatch(rawHTML); len(m) >= 2 {
			data.Bonus = engine.ParseNumber(m[1])
		}
	}
	if data.JoinAt == nil {
		if m := reNexusJoinAt.FindStringSubmatch(rawHTML); len(m) >= 2 {
			data.JoinAt = StrPtr(m[1])
		}
	}
	if data.MessageUnread == 0 && doc != nil {
		msgText := strings.TrimSpace(doc.Find("a[href*='messages.php']").First().Text())
		if n := engine.ParseInt(msgText); n > 0 {
			data.MessageUnread = n
		}
	}
}

func applyCustomUserSelectors(data *site.UserDataResult, doc *goquery.Document, rule *site.UserInfoRule) {
	if rule == nil || doc == nil {
		return
	}
	root := doc.Selection
	applyMap := func(sels map[string]site.FieldSelector) {
		for field, spec := range sels {
			val := engine.ExtractField(root, spec)
			if val == "" {
				continue
			}
			switch field {
			case "name":
				if data.Username == nil || *data.Username == "" {
					data.Username = StrPtr(val)
				}
			case "levelName":
				data.UserLevel = StrPtr(val)
			case "uploaded":
				if n := engine.ParseSize(val); n > 0 {
					data.Upload = n
				}
			case "downloaded":
				if n := engine.ParseSize(val); n > 0 {
					data.Download = n
				}
			case "bonus":
				if n := engine.ParseNumber(val); n > 0 {
					data.Bonus = n
				}
			case "seeding":
				if n := int64(engine.ParseInt(val)); n > 0 {
					data.Seeding = n
				}
			case "seedingSize":
				if n := engine.ParseSize(val); n > 0 {
					data.SeedingSize = n
				}
			case "messageCount":
				if n := engine.ParseInt(val); n > 0 {
					data.MessageUnread = n
				}
			case "joinTime":
				data.JoinAt = StrPtr(val)
			}
		}
	}
	applyMap(rule.Selectors)
	for _, step := range rule.Process {
		applyMap(step.Selectors)
	}
}
