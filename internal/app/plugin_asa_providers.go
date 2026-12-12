package app

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// asaFieldSpec 对齐 Aqr-K AutomaticSubscriptionAssistant v0.2.14 core/models.py FieldSpec。
type asaFieldSpec struct {
	Key      string           `json:"key"`
	Label    string           `json:"label"`
	Kind     string           `json:"kind"`
	Default  any              `json:"default"`
	Options  []map[string]any `json:"options"`
	Hint     string           `json:"hint"`
	Advanced bool             `json:"advanced"`
	Columns  []map[string]any `json:"columns"`
	RowNoun  *string          `json:"row_noun"`
}

// asaProviderSpec 对齐 Aqr-K AutomaticSubscriptionAssistant v0.2.14 core/models.py ProviderSpec。
type asaProviderSpec struct {
	ProviderID    string         `json:"provider_id"`
	ProviderName  string         `json:"provider_name"`
	DefaultCron   string         `json:"default_cron"`
	OptionsSchema []asaFieldSpec `json:"options_schema"`
	FiltersSchema []asaFieldSpec `json:"filters_schema"`
	Notice        *string        `json:"notice"`
}

// asaRankItem 对齐 Aqr-K core/models.py RankMediaItem。
type asaRankItem struct {
	Title      string         `json:"title"`
	Year       string         `json:"year,omitempty"`
	TypeHint   string         `json:"type_hint,omitempty"` // "电影" | "电视剧" | ""
	DoubanID   string         `json:"douban_id,omitempty"`
	TMDBID     int            `json:"tmdb_id,omitempty"`
	BangumiID  int            `json:"bangumi_id,omitempty"`
	TVDBID     int            `json:"tvdb_id,omitempty"`
	IMDBID     string         `json:"imdb_id,omitempty"`
	Season     *int           `json:"season,omitempty"`
	Poster     string         `json:"poster,omitempty"`
	SourceMeta map[string]any `json:"source_meta,omitempty"`
	UniqueSeed string         `json:"unique_seed,omitempty"`
}

func strPtr(s string) *string { return &s }

func asaAllProviderSpecs() []asaProviderSpec {
	return []asaProviderSpec{
		asaDoubanSpec(),
		asaMaoyanSpec(),
		asaPopularSpec(),
		asaMikanSpec(),
		asaNetflixSpec(),
	}
}

var asaDoubanAddress = map[string]string{
	"movie-ustop":     "/douban/movie/ustop",
	"movie-weekly":    "/douban/movie/weekly",
	"movie-real-time": "/douban/movie/weekly/movie_real_time_hotest",
	"show-domestic":   "/douban/movie/weekly/show_domestic",
	"movie-hot-gaia":  "/douban/movie/weekly/movie_hot_gaia",
	"tv-hot":          "/douban/movie/weekly/tv_hot",
	"movie-top250":    "/douban/list/movie_top250",
}

var asaDoubanFallbackCollection = map[string]string{
	"movie-ustop":     "movie_showing",
	"movie-weekly":    "movie_hot",
	"movie-real-time": "movie_hot",
	"show-domestic":   "tv_hot",
	"movie-hot-gaia":  "movie_hot",
	"tv-hot":          "tv_hot",
	"movie-top250":    "movie_top250",
}

func asaDoubanSpec() asaProviderSpec {
	rankOptions := []map[string]any{
		{"title": "电影北美票房榜", "value": "movie-ustop"},
		{"title": "一周口碑电影榜", "value": "movie-weekly"},
		{"title": "实时热门电影", "value": "movie-real-time"},
		{"title": "热门综艺", "value": "show-domestic"},
		{"title": "热门电影", "value": "movie-hot-gaia"},
		{"title": "热门电视剧", "value": "tv-hot"},
		{"title": "电影TOP250", "value": "movie-top250"},
	}
	mediaTypeOpts := []map[string]any{
		{"title": "全部", "value": "all"},
		{"title": "电影", "value": "movie"},
		{"title": "电视剧", "value": "tv"},
	}
	return asaProviderSpec{
		ProviderID:   "douban",
		ProviderName: "豆瓣榜单",
		DefaultCron:  "0 8 * * *",
		OptionsSchema: []asaFieldSpec{
			{Key: "ranks", Label: "热门榜单", Kind: "multi-select", Default: []string{"movie-hot-gaia", "tv-hot"}, Options: rankOptions},
			{Key: "rsshub_base", Label: "RSSHub 地址", Kind: "text", Default: "https://rsshub.app", Hint: "内置榜单的 RSSHub 基址；rsshub.app 不可达时自动回退内置豆瓣 API，也可改为自建实例", Advanced: true},
			{Key: "rss_addrs", Label: "自定义RSS地址", Kind: "textarea", Default: "", Hint: "每行一个完整 RSS 地址（覆盖上面的基址，可对接任意源）", Advanced: true},
			{Key: "proxy", Label: "使用代理服务器", Kind: "switch", Default: false},
		},
		FiltersSchema: []asaFieldSpec{
			{Key: "vote", Label: "评分≥", Kind: "float", Default: 0},
			{Key: "year", Label: "年份≥", Kind: "number", Default: 0},
			{Key: "media_type", Label: "媒体类型", Kind: "select", Default: "all", Options: mediaTypeOpts},
		},
	}
}

func asaMaoyanSpec() asaProviderSpec {
	platformOpts := []map[string]any{
		{"title": "全网", "value": "all"},
		{"title": "腾讯视频", "value": "tx"},
		{"title": "爱奇艺", "value": "iqiyi"},
		{"title": "优酷", "value": "youku"},
		{"title": "乐视", "value": "letv"},
		{"title": "芒果TV", "value": "mgtv"},
		{"title": "PPTV", "value": "pptv"},
		{"title": "搜狐", "value": "sohu"},
	}
	mediaCols := []map[string]any{
		{"title": "电视剧+网络剧", "value": "series"},
		{"title": "电视剧", "value": "tv"},
		{"title": "网络剧", "value": "web"},
		{"title": "综艺", "value": "variety"},
	}
	mediaTypeOpts := []map[string]any{
		{"title": "全部", "value": "all"},
		{"title": "电影", "value": "movie"},
		{"title": "电视剧", "value": "tv"},
	}
	return asaProviderSpec{
		ProviderID:   "maoyan",
		ProviderName: "猫眼榜单",
		DefaultCron:  "0 9 * * *",
		Notice:       strPtr("网络电影因数据源已停更（优酷停于 2022、爱奇艺停于 2026-01），暂不支持，已移除。"),
		OptionsSchema: []asaFieldSpec{
			{Key: "movie_box", Label: "电影票房榜", Kind: "switch", Default: true},
			{
				Key:     "web_platform_map",
				Label:   "网播热度 平台 × 类型",
				Kind:    "region-media-map",
				Default: map[string]any{"all": []string{"tv"}},
				Options: platformOpts,
				Columns: mediaCols,
				RowNoun: strPtr("platform"),
				Hint:    "按平台分别选择要监听的网播类型（可各不相同）",
			},
			{Key: "num", Label: "每榜条数", Kind: "number", Default: 10},
			{Key: "proxy", Label: "使用代理访问", Kind: "switch", Default: false},
		},
		FiltersSchema: []asaFieldSpec{
			{Key: "year", Label: "年份≥", Kind: "number", Default: 0},
			{Key: "media_type", Label: "媒体类型", Kind: "select", Default: "all", Options: mediaTypeOpts},
		},
	}
}

func asaPopularSpec() asaProviderSpec {
	movieGenres := []map[string]any{
		{"title": "动作", "value": "28"}, {"title": "冒险", "value": "12"}, {"title": "动画", "value": "16"},
		{"title": "喜剧", "value": "35"}, {"title": "犯罪", "value": "80"}, {"title": "纪录片", "value": "99"},
		{"title": "剧情", "value": "18"}, {"title": "家庭", "value": "10751"}, {"title": "奇幻", "value": "14"},
		{"title": "历史", "value": "36"}, {"title": "恐怖", "value": "27"}, {"title": "音乐", "value": "10402"},
		{"title": "悬疑", "value": "9648"}, {"title": "爱情", "value": "10749"}, {"title": "科幻", "value": "878"},
		{"title": "电视电影", "value": "10770"}, {"title": "惊悚", "value": "53"}, {"title": "战争", "value": "10752"},
		{"title": "西部", "value": "37"},
	}
	tvGenres := []map[string]any{
		{"title": "动作冒险", "value": "10759"}, {"title": "动画", "value": "16"}, {"title": "喜剧", "value": "35"},
		{"title": "犯罪", "value": "80"}, {"title": "纪录片", "value": "99"}, {"title": "剧情", "value": "18"},
		{"title": "家庭", "value": "10751"}, {"title": "儿童", "value": "10762"}, {"title": "悬疑", "value": "9648"},
		{"title": "新闻", "value": "10763"}, {"title": "真人秀", "value": "10764"}, {"title": "科幻奇幻", "value": "10765"},
		{"title": "肥皂剧", "value": "10766"}, {"title": "戏剧", "value": "10767"}, {"title": "战争政治", "value": "10768"},
		{"title": "西部", "value": "37"},
	}
	return asaProviderSpec{
		ProviderID:   "popular",
		ProviderName: "热门媒体",
		DefaultCron:  "5 1 * * *",
		Notice:       strPtr("热门媒体依赖 MoviePilot 全局『订阅数据共享』：未开启时服务端订阅统计接口直接返回空、本来源无法获取任何数据。请在下方『订阅数据共享』开关处开启（等同主程序设置，即时生效、无需重启）。"),
		OptionsSchema: []asaFieldSpec{
			{Key: "movie_enabled", Label: "电影订阅", Kind: "switch", Default: true},
			{Key: "movie_genres", Label: "电影风格", Kind: "multi-select", Default: []string{}, Options: movieGenres, Hint: "留空=全部；仅开启电影订阅时生效"},
			{Key: "movie_page_cnt", Label: "电影获取条数", Kind: "number", Default: 30},
			{Key: "movie_min_rating", Label: "电影评分下限(≥)", Kind: "float", Default: 0, Hint: "0=不限；按评分过滤"},
			{Key: "movie_popularity", Label: "电影订阅人次(≥)", Kind: "number", Default: 0, Hint: "0=不限；按统计订阅人次过滤"},
			{Key: "tv_enabled", Label: "剧集订阅", Kind: "switch", Default: true},
			{Key: "tv_genres", Label: "剧集风格", Kind: "multi-select", Default: []string{}, Options: tvGenres, Hint: "留空=全部；仅开启剧集订阅时生效"},
			{Key: "tv_page_cnt", Label: "剧集获取条数", Kind: "number", Default: 30},
			{Key: "tv_min_rating", Label: "剧集评分下限(≥)", Kind: "float", Default: 0, Hint: "0=不限；按评分过滤"},
			{Key: "tv_popularity", Label: "剧集订阅人次(≥)", Kind: "number", Default: 0, Hint: "0=不限；按统计订阅人次过滤"},
		},
		FiltersSchema: []asaFieldSpec{},
	}
}

func asaMikanSpec() asaProviderSpec {
	seasonOpts := []map[string]any{
		{"title": "当前季度（自动）", "value": "当前"},
		{"title": "春季", "value": "春"},
		{"title": "夏季", "value": "夏"},
		{"title": "秋季", "value": "秋"},
		{"title": "冬季", "value": "冬"},
	}
	return asaProviderSpec{
		ProviderID:   "mikan",
		ProviderName: "Mikan 季度新番",
		DefaultCron:  "0 10 * * 1",
		OptionsSchema: []asaFieldSpec{
			{Key: "year", Label: "年份(0=当前年)", Kind: "number", Default: 0},
			{Key: "season", Label: "季度", Kind: "select", Default: "当前", Options: seasonOpts},
			{Key: "resolve_bangumi_id", Label: "抓详情补 Bangumi ID/放送年(更准但更慢)", Kind: "switch", Default: true},
			{Key: "proxy", Label: "使用代理访问", Kind: "switch", Default: false},
		},
		FiltersSchema: []asaFieldSpec{
			{Key: "year", Label: "年份≥", Kind: "number", Default: 0},
		},
	}
}

var asaNetflixCountries = []struct{ Code, Name string }{
	{"US", "United States"}, {"HK", "Hong Kong"}, {"TW", "Taiwan"}, {"JP", "Japan"},
	{"KR", "South Korea"}, {"GB", "United Kingdom"}, {"SG", "Singapore"}, {"MY", "Malaysia"},
	{"CA", "Canada"}, {"AU", "Australia"}, {"DE", "Germany"}, {"FR", "France"},
	{"ES", "Spain"}, {"IT", "Italy"}, {"BR", "Brazil"}, {"MX", "Mexico"},
	{"IN", "India"}, {"TH", "Thailand"}, {"VN", "Vietnam"}, {"ID", "Indonesia"},
	{"PH", "Philippines"}, {"NL", "Netherlands"}, {"SE", "Sweden"}, {"NO", "Norway"},
	{"PL", "Poland"}, {"TR", "Turkey"}, {"AR", "Argentina"}, {"CL", "Chile"},
	{"CO", "Colombia"}, {"NZ", "New Zealand"}, {"IE", "Ireland"}, {"CH", "Switzerland"},
	{"AT", "Austria"}, {"BE", "Belgium"}, {"PT", "Portugal"}, {"ZA", "South Africa"},
	{"AE", "United Arab Emirates"}, {"SA", "Saudi Arabia"}, {"IL", "Israel"}, {"EG", "Egypt"},
}

func asaNetflixSpec() asaProviderSpec {
	globalCats := []map[string]any{
		{"title": "英语电影", "value": "Films (English)"},
		{"title": "非英语电影", "value": "Films (Non-English)"},
		{"title": "英语剧集", "value": "TV (English)"},
		{"title": "非英语剧集", "value": "TV (Non-English)"},
	}
	countryCats := []map[string]any{
		{"title": "电影", "value": "Films"},
		{"title": "剧集", "value": "TV"},
	}
	countryOpts := make([]map[string]any, 0, len(asaNetflixCountries))
	for _, c := range asaNetflixCountries {
		countryOpts = append(countryOpts, map[string]any{"title": c.Name, "value": c.Code})
	}
	return asaProviderSpec{
		ProviderID:   "netflix",
		ProviderName: "奈飞榜单",
		DefaultCron:  "0 11 * * 3",
		OptionsSchema: []asaFieldSpec{
			{Key: "global", Label: "全球榜", Kind: "switch", Default: true},
			{
				Key:     "global_dataset",
				Label:   "全球数据源",
				Kind:    "select",
				Default: "all-weeks-global",
				Options: []map[string]any{
					{"title": "最新周榜", "value": "all-weeks-global"},
					{"title": "史上最热(不分周)", "value": "most-popular"},
				},
			},
			{
				Key:     "global_media_types",
				Label:   "全球媒体类型",
				Kind:    "multi-select",
				Default: []string{"Films (English)", "Films (Non-English)", "TV (English)", "TV (Non-English)"},
				Options: globalCats,
			},
			{
				Key:     "country_selections",
				Label:   "国家/地区 × 媒体类型",
				Kind:    "region-media-map",
				Default: map[string]any{},
				Options: countryOpts,
				Columns: countryCats,
				Hint:    "按地区分别选择要监听的媒体类型（可各不相同）",
			},
			{Key: "limit", Label: "每榜取前N", Kind: "number", Default: 10},
			{Key: "proxy", Label: "使用代理访问", Kind: "switch", Default: false},
			{Key: "rich_metadata", Label: "富元数据模式(带年份/干净剧名，更准)", Kind: "switch", Default: false},
			{Key: "max_workers", Label: "并发数", Kind: "number", Default: 4, Advanced: true},
			{Key: "use_cache", Label: "周更缓存(避免重复抓取触发风控)", Kind: "switch", Default: true, Advanced: true},
		},
		FiltersSchema: []asaFieldSpec{},
	}
}

func asaBuildDefaultConfig() map[string]any {
	specs := asaAllProviderSpecs()
	providers := make(map[string]any, len(specs))
	for _, spec := range specs {
		opts := make(map[string]any, len(spec.OptionsSchema))
		for _, f := range spec.OptionsSchema {
			opts[f.Key] = f.Default
		}
		filts := make(map[string]any, len(spec.FiltersSchema))
		for _, f := range spec.FiltersSchema {
			filts[f.Key] = f.Default
		}
		providers[spec.ProviderID] = map[string]any{
			"enabled": false,
			"cron":    spec.DefaultCron,
			"options": opts,
			"filters": filts,
		}
	}
	return map[string]any{
		"global": map[string]any{
			"enabled":  false,
			"username": "自动订阅助手",
			"exist_ok": true,
			"notify":   false,
			"onlyonce": false,
			"clear":    false,
		},
		"providers": providers,
	}
}

func asaProviderHasListening(providerID string, options map[string]any, shareEnabled bool) bool {
	if options == nil {
		options = map[string]any{}
	}
	switch providerID {
	case "douban":
		if len(asaAsStringList(options["ranks"])) > 0 {
			return true
		}
		raw, _ := options["rss_addrs"].(string)
		for _, line := range strings.Split(raw, "\n") {
			if strings.TrimSpace(line) != "" {
				return true
			}
		}
		return false
	case "maoyan":
		if asaAsBool(options["movie_box"], true) {
			return true
		}
		return len(asaResolvePlatformMap(options["web_platform_map"])) > 0
	case "popular":
		if !shareEnabled {
			return false
		}
		return asaAsBool(options["movie_enabled"], true) || asaAsBool(options["tv_enabled"], true)
	case "mikan":
		return true
	case "netflix":
		if asaAsBool(options["global"], true) && len(asaAsStringList(options["global_media_types"])) > 0 {
			return true
		}
		return len(asaResolveRegionMap(options["country_selections"])) > 0
	default:
		return false
	}
}

func asaHTTPClient(proxyHost string, useProxy bool, timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if useProxy && strings.TrimSpace(proxyHost) != "" {
		if u, err := url.Parse(strings.TrimSpace(proxyHost)); err == nil {
			transport.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

// =========================================================================
// 1. 豆瓣榜单 Provider（RSSHub XML + 内置豆瓣 API 智能回退）
// =========================================================================

var (
	asaYearRe     = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	asaDoubanIDRe = regexp.MustCompile(`/(\d+)/?`)
)

type asaRSSFeed struct {
	Channel struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
		} `xml:"item"`
	} `xml:"channel"`
}

func asaFetchDouban(ctx context.Context, deps pluginExtraDeps, options map[string]any, limit int) ([]asaRankItem, error) {
	ranks := asaAsStringList(options["ranks"])
	customRaw, _ := options["rss_addrs"].(string)
	var customAddrs []string
	for _, line := range strings.Split(customRaw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			customAddrs = append(customAddrs, trimmed)
		}
	}
	base, _ := options["rsshub_base"].(string)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = "https://rsshub.app"
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}
	useProxy := asaAsBool(options["proxy"], false)
	client := asaHTTPClient(deps.ProxyHost, useProxy, 20*time.Second)

	items := make([]asaRankItem, 0, 32)
	seen := map[string]struct{}{}
	addItem := func(it asaRankItem) {
		key := it.UniqueSeed
		if key == "" {
			key = strings.ToLower(it.Title) + ":" + it.Year
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		items = append(items, it)
	}

	// 1) 自定义 RSS 地址直接拉取 XML
	for _, addr := range customAddrs {
		if rssItems, err := asaFetchRSSXML(ctx, client, addr); err == nil {
			for _, it := range rssItems {
				addItem(it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}

	// 2) 内置榜单：优先 RSSHub，若不可达/超时则自动回退内置豆瓣 API（保证国内环境开箱即用）
	var lastErr error
	for _, rank := range ranks {
		rel, ok := asaDoubanAddress[rank]
		if !ok {
			continue
		}
		fetched := false
		if rssItems, err := asaFetchRSSXML(ctx, client, base+rel); err == nil && len(rssItems) > 0 {
			fetched = true
			for _, it := range rssItems {
				addItem(it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		} else if err != nil {
			lastErr = err
		}
		if !fetched && deps.Discover != nil {
			if col, ok := asaDoubanFallbackCollection[rank]; ok {
				if medias, err := deps.Discover.DoubanCollection(ctx, col, 1, 30); err == nil {
					for _, m := range medias {
						yearStr := ""
						if m.Year > 0 {
							yearStr = strconv.Itoa(m.Year)
						}
						mtype := normalizePluginMediaType(m.Type)
						addItem(asaRankItem{
							Title:      strings.TrimSpace(m.Title),
							Year:       yearStr,
							TypeHint:   mtype,
							DoubanID:   strings.TrimSpace(m.ID),
							Poster:     m.PosterURL,
							SourceMeta: map[string]any{"vote": m.VoteAverage, "rank": rank},
							UniqueSeed: "douban:" + strings.TrimSpace(m.ID),
						})
						if limit > 0 && len(items) >= limit {
							return items, nil
						}
					}
				} else {
					lastErr = err
				}
			}
		}
	}
	if len(items) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return items, nil
}

func asaFetchRSSXML(ctx context.Context, client *http.Client, addr string) ([]asaRankItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0.0.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var feed asaRSSFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, err
	}
	out := make([]asaRankItem, 0, len(feed.Channel.Items))
	for _, raw := range feed.Channel.Items {
		title := strings.TrimSpace(raw.Title)
		if title == "" {
			continue
		}
		year := ""
		if m := asaYearRe.FindStringSubmatch(raw.Description); len(m) > 1 {
			year = m[1]
		}
		doubanID := ""
		if m := asaDoubanIDRe.FindStringSubmatch(raw.Link); len(m) > 1 {
			doubanID = m[1]
		}
		seed := doubanID
		if seed == "" {
			seed = title + ":" + year
		}
		out = append(out, asaRankItem{
			Title:      title,
			Year:       year,
			DoubanID:   doubanID,
			UniqueSeed: seed,
		})
	}
	return out, nil
}

// =========================================================================
// 2. 猫眼榜单 Provider（piaofang.maoyan.com 电影票房 + 网播热度）
// =========================================================================

var (
	asaMaoyanSeriesType   = map[string]string{"series": "4", "tv": "0", "web": "1", "variety": "2"}
	asaMaoyanPlatformType = map[string]string{"all": "", "tx": "3", "iqiyi": "2", "mgtv": "7", "youku": "1", "sohu": "5", "letv": "4", "pptv": "6"}
	asaDaysAgoRe          = regexp.MustCompile(`(\d+)\s*天`)
)

func asaFetchMaoyan(ctx context.Context, deps pluginExtraDeps, options map[string]any, limit int) ([]asaRankItem, error) {
	num := asaAsInt(options["num"], 10)
	if num <= 0 {
		num = 10
	}
	useProxy := asaAsBool(options["proxy"], false)
	client := asaHTTPClient(deps.ProxyHost, useProxy, 20*time.Second)

	items := make([]asaRankItem, 0, 32)
	seen := map[string]struct{}{}
	var lastErr error

	if asaAsBool(options["movie_box"], true) {
		boxItems, err := asaFetchMaoyanMovieBox(ctx, client, num)
		if err != nil {
			lastErr = err
		} else {
			for _, it := range boxItems {
				key := "movie_" + it.Title
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				items = append(items, it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}

	platformMap := asaResolvePlatformMap(options["web_platform_map"])
	for platform, medias := range platformMap {
		pType := asaMaoyanPlatformType[platform]
		for _, mediaKey := range medias {
			sType, ok := asaMaoyanSeriesType[mediaKey]
			if !ok {
				continue
			}
			webItems, err := asaFetchMaoyanWebHeat(ctx, client, sType, pType, num)
			if err != nil {
				lastErr = err
				continue
			}
			for _, it := range webItems {
				key := "tv_" + it.Title
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				items = append(items, it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}

	if len(items) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return items, nil
}

func asaFetchMaoyanMovieBox(ctx context.Context, client *http.Client, num int) ([]asaRankItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://piaofang.maoyan.com/dashboard-ajax/movie", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://piaofang.maoyan.com/dashboard")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("猫眼票房 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		MovieList struct {
			List []struct {
				MovieInfo struct {
					MovieName   string `json:"movieName"`
					ReleaseInfo string `json:"releaseInfo"`
				} `json:"movieInfo"`
			} `json:"list"`
		} `json:"movieList"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	out := make([]asaRankItem, 0, num)
	for _, entry := range payload.MovieList.List {
		name := strings.TrimSpace(entry.MovieInfo.MovieName)
		if name == "" {
			continue
		}
		year := inferMaoyanYear(entry.MovieInfo.ReleaseInfo)
		out = append(out, asaRankItem{
			Title:      name,
			Year:       year,
			TypeHint:   "电影",
			SourceMeta: map[string]any{"release_info": entry.MovieInfo.ReleaseInfo},
			UniqueSeed: "movie_" + name,
		})
		if len(out) >= num {
			break
		}
	}
	return out, nil
}

func asaFetchMaoyanWebHeat(ctx context.Context, client *http.Client, seriesType, platformType string, num int) ([]asaRankItem, error) {
	endpoint := fmt.Sprintf("https://piaofang.maoyan.com/dashboard/webHeatData?seriesType=%s&platformType=%s&showDate=2",
		url.QueryEscape(seriesType), url.QueryEscape(platformType))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://piaofang.maoyan.com/dashboard/web-heat")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("猫眼网播热度 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		DataList struct {
			List []struct {
				SeriesInfo struct {
					Name        string `json:"name"`
					ReleaseInfo string `json:"releaseInfo"`
				} `json:"seriesInfo"`
			} `json:"list"`
		} `json:"dataList"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	out := make([]asaRankItem, 0, num)
	for _, entry := range payload.DataList.List {
		name := strings.TrimSpace(entry.SeriesInfo.Name)
		if name == "" {
			continue
		}
		year := inferMaoyanYear(entry.SeriesInfo.ReleaseInfo)
		out = append(out, asaRankItem{
			Title:      name,
			Year:       year,
			TypeHint:   "电视剧",
			SourceMeta: map[string]any{"release_info": entry.SeriesInfo.ReleaseInfo},
			UniqueSeed: "tv_" + name,
		})
		if len(out) >= num {
			break
		}
	}
	return out, nil
}

func inferMaoyanYear(releaseInfo string) string {
	if m := asaYearRe.FindStringSubmatch(releaseInfo); len(m) > 1 {
		return m[1]
	}
	if m := asaDaysAgoRe.FindStringSubmatch(releaseInfo); len(m) > 1 {
		if days, err := strconv.Atoi(m[1]); err == nil && days >= 0 && days < 3650 {
			return strconv.Itoa(time.Now().AddDate(0, 0, -days).Year())
		}
	}
	return ""
}

// =========================================================================
// 3. 热门媒体 Provider（MoviePilot 官方 /subscribe/statistic）
// =========================================================================

func asaFetchPopular(ctx context.Context, deps pluginExtraDeps, options map[string]any, shareEnabled bool, limit int) ([]asaRankItem, error) {
	if !shareEnabled {
		return nil, fmt.Errorf("未开启 MoviePilot「订阅数据共享」(SUBSCRIBE_STATISTIC_SHARE)，请在下方打开开关后重试")
	}
	client := asaHTTPClient(deps.ProxyHost, strings.TrimSpace(deps.ProxyHost) != "", 20*time.Second)
	items := make([]asaRankItem, 0, 40)
	seen := map[string]struct{}{}

	for _, cat := range []struct {
		key   string
		stype string
	}{{"movie", "电影"}, {"tv", "电视剧"}} {
		if !asaAsBool(options[cat.key+"_enabled"], true) {
			continue
		}
		genres := asaAsStringList(options[cat.key+"_genres"])
		if len(genres) == 0 {
			genres = []string{""}
		}
		pageCnt := asaAsInt(options[cat.key+"_page_cnt"], 30)
		if pageCnt <= 0 {
			pageCnt = 30
		}
		minRating := asaAsFloat(options[cat.key+"_min_rating"], 0)
		minPop := asaAsInt(options[cat.key+"_popularity"], 0)

		for _, gid := range genres {
			q := url.Values{}
			q.Set("stype", cat.stype)
			q.Set("page", "1")
			q.Set("count", strconv.Itoa(pageCnt))
			if gid != "" {
				q.Set("genre_id", gid)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://movie-pilot.org/subscribe/statistic?"+q.Encode(), nil)
			if err != nil {
				continue
			}
			req.Header.Set("User-Agent", "MoviePilot-Go/2.15.6")
			resp, err := client.Do(req)
			if err != nil {
				return nil, fmt.Errorf("请求官方热门订阅统计失败: %w", err)
			}
			var rawList []map[string]any
			decErr := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rawList)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || decErr != nil {
				continue
			}
			for _, sub := range rawList {
				name := strings.TrimSpace(fmt.Sprint(sub["name"]))
				if name == "" || name == "<nil>" {
					continue
				}
				vote := asaAsFloat(sub["vote"], 0)
				count := asaAsInt(sub["count"], 0)
				if minRating > 0 && vote < minRating {
					continue
				}
				if minPop > 0 && count < minPop {
					continue
				}
				tmdbid := asaAsInt(sub["tmdbid"], 0)
				doubanid := asaAsString(sub["doubanid"])
				bangumiid := asaAsInt(sub["bangumiid"], 0)
				var seasonPtr *int
				if cat.stype == "电视剧" {
					if s := asaAsInt(sub["season"], -1); s >= 0 {
						seasonPtr = &s
					}
				}
				seed := fmt.Sprintf("%s:%d:%s:%s", cat.key, tmdbid, doubanid, name)
				if seasonPtr != nil {
					seed += fmt.Sprintf(":s%d", *seasonPtr)
				}
				if _, dup := seen[seed]; dup {
					continue
				}
				seen[seed] = struct{}{}
				items = append(items, asaRankItem{
					Title:      name,
					Year:       asaAsString(sub["year"]),
					TypeHint:   cat.stype,
					TMDBID:     tmdbid,
					DoubanID:   doubanid,
					BangumiID:  bangumiid,
					Poster:     asaAsString(sub["poster"]),
					Season:     seasonPtr,
					SourceMeta: map[string]any{"vote": vote, "count": count, "category": cat.key},
					UniqueSeed: seed,
				})
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}
	return items, nil
}

// =========================================================================
// 4. Mikan 季度新番 Provider（mikanani.me / mikanime.tv）
// =========================================================================

var (
	asaMikanItemRe = regexp.MustCompile(`(?s)<span[^>]*data-bangumiid="(\d+)"[^>]*data-src="([^"]*)"[^>]*>.*?<a[^>]*class="[^"]*an-text[^"]*"[^>]*title="([^"]+)"`)
	asaBgmIDRe     = regexp.MustCompile(`b(?:gm|angumi)\.tv/subject/(\d+)`)
)

func asaFetchMikan(ctx context.Context, deps pluginExtraDeps, options map[string]any, limit int) ([]asaRankItem, error) {
	year := asaAsInt(options["year"], 0)
	if year <= 0 {
		year = time.Now().Year()
	}
	seasonStr, _ := options["season"].(string)
	seasonStr = strings.TrimSpace(seasonStr)
	if seasonStr == "" || seasonStr == "当前" {
		m := time.Now().Month()
		switch {
		case m >= 1 && m <= 3:
			seasonStr = "冬"
		case m >= 4 && m <= 6:
			seasonStr = "春"
		case m >= 7 && m <= 9:
			seasonStr = "夏"
		default:
			seasonStr = "秋"
		}
	}
	resolveBgm := asaAsBool(options["resolve_bangumi_id"], true)
	useProxy := asaAsBool(options["proxy"], false)
	var siteTr *transport.Transport
	if deps.SiteService != nil {
		siteTr = deps.SiteService.Transport()
	}
	if siteTr == nil {
		var trErr error
		siteTr, trErr = transport.New(4, 25*time.Second, 4<<20)
		if trErr != nil {
			return nil, trErr
		}
		if useProxy && strings.TrimSpace(deps.ProxyHost) != "" {
			_ = siteTr.SetProxy(deps.ProxyHost)
		}
	}

	bases := []string{"https://mikanani.me", "https://mikanime.tv"}
	path := fmt.Sprintf("/Home/BangumiCoverFlowByDayOfWeek?year=%d&seasonStr=%s", year, url.QueryEscape(seasonStr))
	var htmlBody, hitBase string
	var lastErr error
	for _, base := range bases {
		resp := siteTr.Do(ctx, transport.Request{
			SiteName:        "Mikan",
			BaseURL:         base,
			PathOrURL:       path,
			Method:          http.MethodGet,
			UserAgent:       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/113.0.0.0 Safari/537.36 MikanProject/1.0.0",
			Proxy:           useProxy,
			Timeout:         25 * time.Second,
			MaxBodyBytes:    4 << 20,
			SkipPauseCheck:  true,
			BypassAuthCheck: true,
		})
		if !resp.Status.IsFailure() && len(resp.Body) > 0 {
			htmlBody = string(resp.Body)
			hitBase = base
			break
		}
		if resp.Err != nil {
			lastErr = resp.Err
		} else {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
	}
	if htmlBody == "" {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("无法访问 Mikan 站点")
	}

	matches := asaMikanItemRe.FindAllStringSubmatch(htmlBody, -1)
	items := make([]asaRankItem, 0, len(matches))
	seen := map[string]struct{}{}
	for _, m := range matches {
		mikanID := strings.TrimSpace(m[1])
		cover := strings.TrimSpace(m[2])
		title := strings.TrimSpace(m[3])
		if mikanID == "" || title == "" {
			continue
		}
		if _, dup := seen[mikanID]; dup {
			continue
		}
		seen[mikanID] = struct{}{}
		if strings.HasPrefix(cover, "/") {
			cover = hitBase + cover
		}
		itemYear := strconv.Itoa(year)
		bgmID := 0
		if resolveBgm && limit == 0 {
			dResp := siteTr.Do(ctx, transport.Request{
				SiteName:        "Mikan",
				BaseURL:         hitBase,
				PathOrURL:       "/Home/Bangumi/" + mikanID,
				Method:          http.MethodGet,
				UserAgent:       "Mozilla/5.0 MikanProject/1.0.0",
				Proxy:           useProxy,
				Timeout:         20 * time.Second,
				MaxBodyBytes:    1 << 20,
				SkipPauseCheck:  true,
				BypassAuthCheck: true,
			})
			if !dResp.Status.IsFailure() && len(dResp.Body) > 0 {
				if bm := asaBgmIDRe.FindStringSubmatch(string(dResp.Body)); len(bm) > 1 {
					bgmID, _ = strconv.Atoi(bm[1])
				}
			}
		}
		items = append(items, asaRankItem{
			Title:      title,
			Year:       itemYear,
			TypeHint:   "电视剧",
			BangumiID:  bgmID,
			Poster:     cover,
			SourceMeta: map[string]any{"mikan_id": mikanID, "season": seasonStr},
			UniqueSeed: "mikan:" + mikanID,
		})
		if limit > 0 && len(items) >= limit {
			break
		}
	}
	return items, nil
}

// =========================================================================
// 5. 奈飞榜单 Provider（Netflix Tudum Top10 官方 TSV + 周缓存）
// =========================================================================

var (
	asaNetflixSeasonRe = regexp.MustCompile(`(?i)Season\s*(\d+)`)
	asaNetflixCacheMu  sync.Mutex
	asaNetflixCache    = map[string]struct {
		expires time.Time
		items   []asaRankItem
	}{}
)

func asaFetchNetflix(ctx context.Context, deps pluginExtraDeps, options map[string]any, limit int) ([]asaRankItem, error) {
	perRankLimit := asaAsInt(options["limit"], 10)
	if perRankLimit <= 0 {
		perRankLimit = 10
	}
	useProxy := asaAsBool(options["proxy"], false)
	useCache := asaAsBool(options["use_cache"], true) && limit == 0
	cacheKeyBytes, _ := json.Marshal(options)
	cacheKey := string(cacheKeyBytes)
	if useCache {
		asaNetflixCacheMu.Lock()
		entry, ok := asaNetflixCache[cacheKey]
		asaNetflixCacheMu.Unlock()
		if ok && time.Now().Before(entry.expires) {
			return append([]asaRankItem(nil), entry.items...), nil
		}
	}

	client := asaHTTPClient(deps.ProxyHost, useProxy, 45*time.Second)
	items := make([]asaRankItem, 0, 40)
	seen := map[string]struct{}{}
	addItem := func(it asaRankItem) {
		if _, dup := seen[it.UniqueSeed]; dup {
			return
		}
		seen[it.UniqueSeed] = struct{}{}
		items = append(items, it)
	}

	// 1) 全球榜
	if asaAsBool(options["global"], true) {
		cats := asaAsStringList(options["global_media_types"])
		if len(cats) > 0 {
			dataset, _ := options["global_dataset"].(string)
			tsvURL := "https://www.netflix.com/tudum/top10/data/all-weeks-global.tsv"
			isWeekly := true
			if dataset == "most-popular" {
				tsvURL = "https://www.netflix.com/tudum/top10/data/most-popular.tsv"
				isWeekly = false
			}
			rows, err := asaFetchTSV(ctx, client, tsvURL, 16<<20)
			if err != nil {
				return nil, fmt.Errorf("抓取 Netflix 全球榜失败: %w", err)
			}
			parsed := asaParseNetflixGlobalTSV(rows, cats, isWeekly, perRankLimit)
			for _, it := range parsed {
				addItem(it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}

	// 2) 国家/地区榜
	countryMap := asaResolveRegionMap(options["country_selections"])
	if len(countryMap) > 0 {
		rows, err := asaFetchTSV(ctx, client, "https://www.netflix.com/tudum/top10/data/all-weeks-countries.tsv", 40<<20)
		if err != nil {
			if len(items) == 0 {
				return nil, fmt.Errorf("抓取 Netflix 国家榜失败: %w", err)
			}
		} else {
			parsed := asaParseNetflixCountryTSV(rows, countryMap, perRankLimit)
			for _, it := range parsed {
				addItem(it)
				if limit > 0 && len(items) >= limit {
					return items, nil
				}
			}
		}
	}

	if useCache && len(items) > 0 {
		asaNetflixCacheMu.Lock()
		asaNetflixCache[cacheKey] = struct {
			expires time.Time
			items   []asaRankItem
		}{expires: time.Now().Add(24 * time.Hour), items: append([]asaRankItem(nil), items...)}
		asaNetflixCacheMu.Unlock()
	}
	return items, nil
}

func asaFetchTSV(ctx context.Context, client *http.Client, targetURL string, maxBytes int64) ([][]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0.0.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	rows := make([][]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rows = append(rows, strings.Split(line, "\t"))
	}
	return rows, nil
}

func asaParseNetflixGlobalTSV(rows [][]string, wantedCats []string, isWeekly bool, perCatLimit int) []asaRankItem {
	if len(rows) < 2 {
		return nil
	}
	header := asaHeaderIndex(rows[0])
	catSet := map[string]struct{}{}
	for _, c := range wantedCats {
		catSet[c] = struct{}{}
	}
	maxWeek := ""
	if isWeekly {
		if wkIdx, ok := header["week"]; ok {
			for _, r := range rows[1:] {
				if wkIdx < len(r) && r[wkIdx] > maxWeek {
					maxWeek = r[wkIdx]
				}
			}
		}
	}
	counts := map[string]int{}
	out := make([]asaRankItem, 0, len(wantedCats)*perCatLimit)
	for _, r := range rows[1:] {
		if isWeekly {
			if wkIdx, ok := header["week"]; ok && (wkIdx >= len(r) || r[wkIdx] != maxWeek) {
				continue
			}
		}
		cat := asaCol(r, header, "category")
		if _, ok := catSet[cat]; !ok {
			continue
		}
		if counts[cat] >= perCatLimit {
			continue
		}
		title := asaCol(r, header, "show_title")
		if title == "" {
			continue
		}
		seasonTitle := asaCol(r, header, "season_title")
		mtype := "电视剧"
		var seasonPtr *int
		if strings.HasPrefix(cat, "Films") {
			mtype = "电影"
		} else if sm := asaNetflixSeasonRe.FindStringSubmatch(seasonTitle); len(sm) > 1 {
			if s, err := strconv.Atoi(sm[1]); err == nil {
				seasonPtr = &s
			}
		}
		seed := fmt.Sprintf("netflix:%s:%s:%v", mtype, strings.ToLower(title), seasonPtr)
		counts[cat]++
		out = append(out, asaRankItem{
			Title:      title,
			TypeHint:   mtype,
			Season:     seasonPtr,
			SourceMeta: map[string]any{"category": cat, "season_title": seasonTitle, "week": maxWeek},
			UniqueSeed: seed,
		})
	}
	return out
}

func asaParseNetflixCountryTSV(rows [][]string, countryMap map[string][]string, perCatLimit int) []asaRankItem {
	if len(rows) < 2 {
		return nil
	}
	header := asaHeaderIndex(rows[0])
	maxWeek := ""
	if wkIdx, ok := header["week"]; ok {
		for _, r := range rows[1:] {
			if wkIdx < len(r) && r[wkIdx] > maxWeek {
				maxWeek = r[wkIdx]
			}
		}
	}
	counts := map[string]int{}
	out := make([]asaRankItem, 0, 32)
	for _, r := range rows[1:] {
		if wkIdx, ok := header["week"]; ok && (wkIdx >= len(r) || r[wkIdx] != maxWeek) {
			continue
		}
		iso2 := strings.ToUpper(asaCol(r, header, "country_iso2"))
		cats, ok := countryMap[iso2]
		if !ok {
			continue
		}
		cat := asaCol(r, header, "category")
		matched := false
		for _, c := range cats {
			if c == cat {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		ck := iso2 + "|" + cat
		if counts[ck] >= perCatLimit {
			continue
		}
		title := asaCol(r, header, "show_title")
		if title == "" {
			continue
		}
		seasonTitle := asaCol(r, header, "season_title")
		mtype := "电视剧"
		var seasonPtr *int
		if strings.HasPrefix(cat, "Films") {
			mtype = "电影"
		} else if sm := asaNetflixSeasonRe.FindStringSubmatch(seasonTitle); len(sm) > 1 {
			if s, err := strconv.Atoi(sm[1]); err == nil {
				seasonPtr = &s
			}
		}
		seed := fmt.Sprintf("netflix:%s:%s:%v", mtype, strings.ToLower(title), seasonPtr)
		counts[ck]++
		out = append(out, asaRankItem{
			Title:      title,
			TypeHint:   mtype,
			Season:     seasonPtr,
			SourceMeta: map[string]any{"country": iso2, "category": cat, "season_title": seasonTitle, "week": maxWeek},
			UniqueSeed: seed,
		})
	}
	return out
}

func asaHeaderIndex(header []string) map[string]int {
	m := make(map[string]int, len(header))
	for i, col := range header {
		m[strings.TrimSpace(strings.TrimPrefix(col, "\ufeff"))] = i
	}
	return m
}

func asaCol(row []string, header map[string]int, key string) string {
	idx, ok := header[key]
	if !ok || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}

// =========================================================================
// Helper conversions (TypedConfigAccess equivalent)
// =========================================================================

func asaAsBool(v any, def bool) bool {
	if v == nil {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "on" || s == "yes" || s == "1"
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	default:
		return def
	}
}

func asaAsInt(v any, def int) int {
	if v == nil {
		return def
	}
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return int(f)
		}
	}
	return def
}

func asaAsFloat(v any, def float64) float64 {
	if v == nil {
		return def
	}
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return f
		}
	}
	return def
}

func asaAsString(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func asaAsStringList(v any) []string {
	switch t := v.(type) {
	case []string:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s := asaAsString(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, part := range strings.Split(t, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func asaResolvePlatformMap(raw any) map[string][]string {
	return asaResolveRegionMap(raw)
}

func asaResolveRegionMap(raw any) map[string][]string {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := map[string][]string{}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := m[k]
		if sub, isObj := val.(map[string]any); isObj {
			if !asaAsBool(sub["on"], true) {
				continue
			}
			val = sub["cats"]
		}
		cats := asaAsStringList(val)
		if len(cats) > 0 {
			out[k] = cats
		}
	}
	return out
}

// unused import guard for metadata if needed by callers
var _ = metadata.TMDBListQuery{}
