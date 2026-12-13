package site

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ErrNotSupported 表示站点不支持该操作（如自动登录换取 Cookie）。
var ErrNotSupported = errors.New("该站点不支持此操作")

// Status 表示一次站点操作或请求的结果状态。
type Status string

const (
	StatusUnknown       Status = "unknown"
	StatusOK            Status = "ok"
	StatusEmpty         Status = "empty"
	StatusNeedLogin     Status = "need_login"
	StatusCloudflare    Status = "cloudflare"
	StatusRateLimited   Status = "rate_limited"
	StatusPaused        Status = "paused"
	StatusParseError    Status = "parse_error"
	StatusMissingConfig Status = "missing_config"
	StatusInvalidDef    Status = "invalid_def"
	StatusNetworkError  Status = "network_error"
)

// IsFailure 仅把连不上、超时、需要登录、被 Cloudflare 拦截、5xx/限流等算作失败。
// 未验证（StatusUnknown）、没结果（StatusEmpty）和成功（StatusOK）不算失败。
func (s Status) IsFailure() bool {
	switch s {
	case StatusUnknown, StatusOK, StatusEmpty:
		return false
	default:
		return true
	}
}

// Label 返回适合展示给用户的中文状态说明。
func (s Status) Label() string {
	switch s {
	case StatusUnknown:
		return "未验证"
	case StatusOK:
		return "成功"
	case StatusEmpty:
		return "无结果"
	case StatusNeedLogin:
		return "需要登录"
	case StatusCloudflare:
		return "被 Cloudflare 拦截"
	case StatusRateLimited:
		return "触发站点限流"
	case StatusPaused:
		return "已暂停"
	case StatusParseError:
		return "解析失败"
	case StatusMissingConfig:
		return "必填设置未填写"
	case StatusInvalidDef:
		return "定义有误"
	case StatusNetworkError:
		return "网络错误"
	default:
		return string(s)
	}
}

// Resource 是站点搜索/浏览/RSS 返回的统一资源模型，字段与含义沿用原 indexer.Resource。
type Resource struct {
	SiteID               int       `json:"site_id,omitempty"`
	Site                 string    `json:"site"`
	ItemKey              string    `json:"-"`
	Title                string    `json:"title"`
	Description          string    `json:"description,omitempty"`
	DetailURL            string    `json:"detail_url"`
	DownloadURL          string    `json:"download_url"`
	SizeBytes            int64     `json:"size_bytes"`
	Seeders              int       `json:"seeders"`
	PriOrder             int       `json:"pri_order,omitempty"`
	SiteOrder            int       `json:"site_order,omitempty"`
	Peers                int       `json:"peers"`
	Grabs                int       `json:"grabs"`
	PublishedAt          time.Time `json:"published_at"`
	IMDBID               string    `json:"imdbid,omitempty"`
	Labels               []string  `json:"labels,omitempty"`
	Category             string    `json:"category,omitempty"`
	CategoryID           string    `json:"-"`
	FreeDate             time.Time `json:"freedate,omitempty"`
	DownloadVolumeFactor *float64  `json:"downloadvolumefactor,omitempty"`
	UploadVolumeFactor   *float64  `json:"uploadvolumefactor,omitempty"`
	HitAndRun            bool      `json:"hit_and_run,omitempty"`
	TorrentID            string    `json:"-"`
	DownloadID           string    `json:"-"`

	RecognizedMediaTitle  string `json:"-"`
	RecognizedMediaSource string `json:"-"`
	RecognizedMediaID     string `json:"-"`
	RecognizedTMDBID      string `json:"-"`
}

// SiteResult 是单个站点一次搜索或浏览的结构化结果。
type SiteResult struct {
	SiteID    int        `json:"site_id"`
	Site      string     `json:"site"`
	Status    Status     `json:"status"`
	Message   string     `json:"message,omitempty"`
	Resources []Resource `json:"resources,omitempty"`
	ElapsedMs int64      `json:"elapsed_ms,omitempty"`
}

// SearchRequest 描述跨站搜索请求。
type SearchRequest struct {
	Keyword    string
	Keywords   []string
	IMDBID     string
	Categories []string
	MediaType  string
	SiteIDs    []int
	Page       int
	MaxPages   int
	Limit      int
	// StopWhenMatched 为 true 时（默认）同一站点多个关键词只要前一个有结果即停止试后续关键词。
	StopWhenMatched *bool
}

// BrowseRequest 描述单站点资源页浏览请求。
type BrowseRequest struct {
	Keyword    string
	Categories []string
	Page       int
	Limit      int
}

// RSSRequest 描述单站点 RSS 增量拉取请求。
type RSSRequest struct {
	RSSURL       string
	ETag         string
	LastModified string
	Limit        int
	NoCache      bool
}

// RSSItem 是一条解析后的 RSS 条目。
type RSSItem struct {
	ItemKey  string
	GUID     string
	Resource Resource
}

// RSSResult 是单站点 RSS 拉取结果。
type RSSResult struct {
	SiteID       int
	Site         string
	Status       Status
	Message      string
	NotModified  bool
	ETag         string
	LastModified string
	CursorKey    string
	NoCache      bool
	Items        []RSSItem
}

// DownloadRef 描述下载种子所需的定位信息。
type DownloadRef struct {
	SiteID          int
	DownloadURL     string
	DownloadID      string
	DetailURL       string
	TorrentID       string
	ResolverKind    string
	ResolverVersion int16
}

// TorrentFile 是已下载的有界种子文件。
type TorrentFile struct {
	Body        []byte
	ContentType string
	Filename    string
}

// UserDataResult 是刷新站点用户数据返回的统一模型。
type UserDataResult struct {
	SiteID                int       `json:"site_id,omitempty"`
	Domain                string    `json:"domain"`
	Username              *string   `json:"username"`
	UserID                any       `json:"userid"`
	UserLevel             *string   `json:"user_level"`
	JoinAt                *string   `json:"join_at"`
	Bonus                 float64   `json:"bonus"`
	Upload                int64     `json:"upload"`
	Download              int64     `json:"download"`
	Ratio                 float64   `json:"ratio"`
	RatioNull             bool      `json:"-"`
	Seeding               int64     `json:"seeding"`
	Leeching              int64     `json:"leeching"`
	SeedingSize           int64     `json:"seeding_size"`
	LeechingSize          int64     `json:"leeching_size"`
	SeedingInfo           [][]int64 `json:"seeding_info"`
	MessageUnread         int       `json:"message_unread"`
	MessageUnreadContents [][]any   `json:"message_unread_contents"`
	ErrMsg                *string   `json:"err_msg"`
	UpdatedDay            string    `json:"updated_day"`
	UpdatedTime           *string   `json:"updated_time"`
	Status                Status    `json:"status,omitempty"`
}

// CheckInResult 表示一次签到结果。
type CheckInResult struct {
	SiteID        int
	Site          string
	Signed        bool
	AlreadySigned bool
	Status        Status
	Message       string
}

// Credentials 用于登录换 Cookie 或验证站点的 passkey/API Key。
type Credentials struct {
	Username string
	Password string
	TwoFA    string
	Passkey  string
	APIKey   string
	Token    string
	Cookie   string
	UID      string
	SiteURL  string
}

// TestResult 表示连接测试或凭据验证的结果。
type TestResult struct {
	SiteID     int
	Site       string
	Success    bool
	Status     Status
	Message    string
	Recordable bool
}

// Icon 表示站点图标。
type Icon struct {
	URL    string
	Base64 string
}

// RateLimit 定义站点请求流控。
type RateLimit struct {
	IntervalSeconds int `yaml:"interval_seconds,omitempty" json:"interval_seconds,omitempty"`
	Count           int `yaml:"count,omitempty" json:"count,omitempty"`
	QPS             int `yaml:"qps,omitempty" json:"qps,omitempty"`
}

// SiteRuntimeState 暴露单个站点当前的暂停与失败状态。
type SiteRuntimeState struct {
	SiteID              int       `json:"site_id"`
	Status              Status    `json:"status"`
	Reason              string    `json:"reason,omitempty"`
	PausedUntil         time.Time `json:"paused_until,omitempty"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
	HalfOpenInFlight    bool      `json:"half_open_in_flight,omitempty"`
}

// UserSetting 表示用户在数据库 sites 表中保存的站点配置。
type UserSetting struct {
	SiteID      int
	Name        string
	Domain      string
	URL         string
	Cookie      string
	APIKey      string
	Token       string
	Passkey     string
	UserAgent   string
	Proxy       bool
	Timeout     int // 秒，<=0 表示使用默认超时
	RateLimit   RateLimit
	RSSURL      string
	RSSInterval int // 分钟，默认 30，最短 1
	Priority    int
	Enabled     bool
	Searchable  bool
	RSSEnabled  bool
	Note        string
	Custom      map[string]any
}

// CategoryOption 是站点分类项。
type CategoryOption struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
	Type string `yaml:"type,omitempty" json:"type,omitempty"` // movie / tv / normal / adult / other
}

// CategoryGroup 是站点分类组（对齐 PT-depiler category 结构）。
type CategoryGroup struct {
	Name    string           `yaml:"name" json:"name"`
	Key     string           `yaml:"key" json:"key"`
	KeyPath string           `yaml:"key_path,omitempty" json:"key_path,omitempty"`
	Cross   string           `yaml:"cross,omitempty" json:"cross,omitempty"` // append / brackets / comma / custom
	Options []CategoryOption `yaml:"options" json:"options"`
}

// FilterSpec 是有名字的值处理步骤（对应引擎内置过滤器）。
type FilterSpec struct {
	Name string   `yaml:"name" json:"name"`
	Args []string `yaml:"args,omitempty" json:"args,omitempty"`
}

// FieldSelector 定义网页选择器或 JSON 路径提取规则。
type FieldSelector struct {
	Selector   []string     `yaml:"selector,omitempty" json:"selector,omitempty"`
	Attr       string       `yaml:"attr,omitempty" json:"attr,omitempty"`
	Text       string       `yaml:"text,omitempty" json:"text,omitempty"`
	JSONPath   string       `yaml:"json_path,omitempty" json:"json_path,omitempty"`
	Filters    []FilterSpec `yaml:"filters,omitempty" json:"filters,omitempty"`
	SwitchMode bool         `yaml:"switch_mode,omitempty" json:"switch_mode,omitempty"`
}

// TagSelector 定义种子标签与促销标记匹配规则。
type TagSelector struct {
	Name     string   `yaml:"name" json:"name"`
	Selector []string `yaml:"selector" json:"selector"`
	Color    string   `yaml:"color,omitempty" json:"color,omitempty"`
}

// SearchRule 描述站点的搜索请求和列表页解析规则。
type SearchRule struct {
	Path              string                   `yaml:"path,omitempty" json:"path,omitempty"`
	Method            string                   `yaml:"method,omitempty" json:"method,omitempty"`
	KeywordParam      string                   `yaml:"keyword_param,omitempty" json:"keyword_param,omitempty"`
	IMDBParam         string                   `yaml:"imdb_param,omitempty" json:"imdb_param,omitempty"`
	PageParam         string                   `yaml:"page_param,omitempty" json:"page_param,omitempty"`
	PageStart         int                      `yaml:"page_start,omitempty" json:"page_start,omitempty"`
	Params            map[string]string        `yaml:"params,omitempty" json:"params,omitempty"`
	Headers           map[string]string        `yaml:"headers,omitempty" json:"headers,omitempty"`
	ResponseType      string                   `yaml:"response_type,omitempty" json:"response_type,omitempty"` // html / json / xml
	RowsSelector      string                   `yaml:"rows_selector,omitempty" json:"rows_selector,omitempty"`
	RowsJSONPath      string                   `yaml:"rows_json_path,omitempty" json:"rows_json_path,omitempty"`
	Selectors         map[string]FieldSelector `yaml:"selectors,omitempty" json:"selectors,omitempty"`
	Tags              []TagSelector            `yaml:"tags,omitempty" json:"tags,omitempty"`
	CategoryParam     string                   `yaml:"category_param,omitempty" json:"category_param,omitempty"`
	CategoryCrossMode string                   `yaml:"category_cross_mode,omitempty" json:"category_cross_mode,omitempty"`
}

// DetailRule 描述详情页解析规则。
type DetailRule struct {
	URLPatterns []string                 `yaml:"url_patterns,omitempty" json:"url_patterns,omitempty"`
	Selectors   map[string]FieldSelector `yaml:"selectors,omitempty" json:"selectors,omitempty"`
}

// DownloadRule 描述下载方式。
type DownloadRule struct {
	Mode         string            `yaml:"mode,omitempty" json:"mode,omitempty"` // direct / detail / api / post
	Method       string            `yaml:"method,omitempty" json:"method,omitempty"`
	Path         string            `yaml:"path,omitempty" json:"path,omitempty"`
	LinkTemplate string            `yaml:"link_template,omitempty" json:"link_template,omitempty"`
	Headers      map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	NeedDetail   bool              `yaml:"need_detail,omitempty" json:"need_detail,omitempty"`
}

// AuthCheckRule 描述未登录判断规则。
type AuthCheckRule struct {
	StatusCodes   []int    `yaml:"status_codes,omitempty" json:"status_codes,omitempty"`
	LoginPaths    []string `yaml:"login_paths,omitempty" json:"login_paths,omitempty"`
	BodyContains  []string `yaml:"body_contains,omitempty" json:"body_contains,omitempty"`
	LoggedInMatch []string `yaml:"logged_in_match,omitempty" json:"logged_in_match,omitempty"`
}

// UserInfoStep 描述用户数据抓取的一个请求步骤。
type UserInfoStep struct {
	Path         string                   `yaml:"path,omitempty" json:"path,omitempty"`
	Method       string                   `yaml:"method,omitempty" json:"method,omitempty"`
	Params       map[string]string        `yaml:"params,omitempty" json:"params,omitempty"`
	ResponseType string                   `yaml:"response_type,omitempty" json:"response_type,omitempty"`
	Requires     []string                 `yaml:"requires,omitempty" json:"requires,omitempty"`
	Selectors    map[string]FieldSelector `yaml:"selectors,omitempty" json:"selectors,omitempty"`
}

// UserInfoRule 描述用户数据读取规则。
type UserInfoRule struct {
	PickLast  []string                 `yaml:"pick_last,omitempty" json:"pick_last,omitempty"`
	Process   []UserInfoStep           `yaml:"process,omitempty" json:"process,omitempty"`
	Selectors map[string]FieldSelector `yaml:"selectors,omitempty" json:"selectors,omitempty"`
}

// CheckInRule 描述站点签到路径和文案规则。
type CheckInRule struct {
	Path           string   `yaml:"path,omitempty" json:"path,omitempty"`
	Method         string   `yaml:"method,omitempty" json:"method,omitempty"`
	SuccessMarkers []string `yaml:"success_markers,omitempty" json:"success_markers,omitempty"`
	AlreadyMarkers []string `yaml:"already_markers,omitempty" json:"already_markers,omitempty"`
}

// UserInputField 描述用户需要填写的配置项（如 API Key、Passkey 等）。
type UserInputField struct {
	Name        string `yaml:"name" json:"name"`
	Label       string `yaml:"label" json:"label"`
	Hint        string `yaml:"hint,omitempty" json:"hint,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Secret      bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
	DefaultVal  string `yaml:"default,omitempty" json:"default,omitempty"`
	Placeholder string `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
}

// DefinitionSource 记录站点定义的来源信息。
type DefinitionSource struct {
	Project string `yaml:"project,omitempty" json:"project,omitempty"`
	File    string `yaml:"file,omitempty" json:"file,omitempty"`
	Version int    `yaml:"version,omitempty" json:"version,omitempty"`
	License string `yaml:"license,omitempty" json:"license,omitempty"`
}

// Definition 是内置或外部覆盖目录中的明文站点定义（对齐计划第三节与 PT-depiler ISiteMetadata）。
type Definition struct {
	ID             int              `yaml:"id" json:"id"`
	Key            string           `yaml:"key" json:"key"`
	Name           string           `yaml:"name" json:"name"`
	ChineseName    string           `yaml:"chinese_name,omitempty" json:"chinese_name,omitempty"`
	Aka            []string         `yaml:"aka,omitempty" json:"aka,omitempty"`
	FoundedAt      string           `yaml:"founded_at,omitempty" json:"founded_at,omitempty"`
	URLs           []string         `yaml:"urls" json:"urls"`
	LegacyURLs     []string         `yaml:"legacy_urls,omitempty" json:"legacy_urls,omitempty"`
	APIURL         string           `yaml:"api_url,omitempty" json:"api_url,omitempty"`
	Public         bool             `yaml:"public,omitempty" json:"public,omitempty"`
	Schema         string           `yaml:"schema" json:"schema"`
	CustomHandler  string           `yaml:"custom_handler,omitempty" json:"custom_handler,omitempty"`
	Encoding       string           `yaml:"encoding,omitempty" json:"encoding,omitempty"`
	TimezoneOffset string           `yaml:"timezone_offset,omitempty" json:"timezone_offset,omitempty"`
	Categories     []CategoryGroup  `yaml:"categories,omitempty" json:"categories,omitempty"`
	Search         *SearchRule      `yaml:"search,omitempty" json:"search,omitempty"`
	Detail         *DetailRule      `yaml:"detail,omitempty" json:"detail,omitempty"`
	Download       *DownloadRule    `yaml:"download,omitempty" json:"download,omitempty"`
	AuthCheck      *AuthCheckRule   `yaml:"auth_check,omitempty" json:"auth_check,omitempty"`
	UserInfo       *UserInfoRule    `yaml:"user_info,omitempty" json:"user_info,omitempty"`
	CheckIn        *CheckInRule     `yaml:"check_in,omitempty" json:"check_in,omitempty"`
	UserInputs     []UserInputField `yaml:"user_inputs,omitempty" json:"user_inputs,omitempty"`
	MinRSSInterval int              `yaml:"min_rss_interval,omitempty" json:"min_rss_interval,omitempty"`
	RateLimit      *RateLimit       `yaml:"rate_limit,omitempty" json:"rate_limit,omitempty"`
	Dead           bool             `yaml:"dead,omitempty" json:"dead,omitempty"`
	Warning        string           `yaml:"warning,omitempty" json:"warning,omitempty"`
	Verified       bool             `yaml:"verified,omitempty" json:"verified,omitempty"`
	Source         DefinitionSource `yaml:"source,omitempty" json:"source,omitempty"`
	FileName       string           `yaml:"-" json:"file_name,omitempty"`
	Overridden     bool             `yaml:"-" json:"overridden,omitempty"`
	CustomAdded    bool             `yaml:"-" json:"custom_added,omitempty"`
}

// PrimaryURL 返回站点首选网址。
func (d Definition) PrimaryURL() string {
	for _, u := range d.URLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// DisplayName 返回用于展示的名称（优先中文名或英文名）。
func (d Definition) DisplayName() string {
	if strings.TrimSpace(d.ChineseName) != "" {
		return strings.TrimSpace(d.ChineseName)
	}
	if strings.TrimSpace(d.Name) != "" {
		return strings.TrimSpace(d.Name)
	}
	return strings.TrimSpace(d.Key)
}

// FlatCategories 返回扁平化分类列表（便于兼容 V2 `/site/category/{id}` 接口）。
func (d Definition) FlatCategories() []CategoryOption {
	var out []CategoryOption
	seen := make(map[string]struct{})
	for _, group := range d.Categories {
		for _, opt := range group.Options {
			key := opt.ID + "\x00" + opt.Name
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, opt)
		}
	}
	return out
}

// InvalidDefinition 记录解析失败的站点定义文件信息。
type InvalidDefinition struct {
	FileName string `json:"file_name"`
	SiteID   int    `json:"site_id,omitempty"`
	Key      string `json:"key,omitempty"`
	Error    string `json:"error"`
}

// MergedSite 是站点定义与用户设置合并后的不可变副本，运行期不修改 Definition 本身。
type MergedSite struct {
	Def     Definition
	Setting UserSetting
}

// EffectiveURL 返回合并后实际使用的站点根地址。
func (m MergedSite) EffectiveURL() string {
	if u := strings.TrimSpace(m.Setting.URL); u != "" {
		return u
	}
	return m.Def.PrimaryURL()
}

// EffectiveName 返回合并后站点显示名称。
func (m MergedSite) EffectiveName() string {
	if n := strings.TrimSpace(m.Setting.Name); n != "" {
		return n
	}
	return m.Def.DisplayName()
}

// EffectiveRateLimit 返回生效的流控设置（用户配置优先，否则沿用站点定义）。
func (m MergedSite) EffectiveRateLimit() RateLimit {
	if m.Setting.RateLimit.IntervalSeconds > 0 || m.Setting.RateLimit.Count > 0 || m.Setting.RateLimit.QPS > 0 {
		return m.Setting.RateLimit
	}
	if m.Def.RateLimit != nil {
		return *m.Def.RateLimit
	}
	return RateLimit{}
}

// EffectiveRSSInterval 返回生效的 RSS 刷新间隔（分钟），默认 30，最短 1。
func (m MergedSite) EffectiveRSSInterval() int {
	interval := m.Setting.RSSInterval
	if interval <= 0 {
		interval = 30
	}
	if m.Def.MinRSSInterval > 0 && interval < m.Def.MinRSSInterval {
		interval = m.Def.MinRSSInterval
	}
	if interval < 1 {
		interval = 1
	}
	return interval
}

// Catalog 提供对内置定义与外部覆盖目录的只读查询。
type Catalog interface {
	ByID(id int) (Definition, bool)
	ByKey(key string) (Definition, bool)
	ByDomain(domainOrURL string) (Definition, bool)
	All() []Definition
	Available() []Definition
	Invalid() []InvalidDefinition
}

// Service 是程序其他部分使用站点的唯一服务入口（对齐计划第七节）。
type Service interface {
	Search(ctx context.Context, req SearchRequest, onSite func(SiteResult)) ([]SiteResult, error)
	Browse(ctx context.Context, siteID int, req BrowseRequest) (SiteResult, error)
	FetchRSS(ctx context.Context, siteID int, req RSSRequest) (RSSResult, error)
	Download(ctx context.Context, ref DownloadRef) (TorrentFile, error)
	UserData(ctx context.Context, siteID int) (UserDataResult, error)
	CheckIn(ctx context.Context, siteID int) (CheckInResult, error)
	RenewCookie(ctx context.Context, siteID int, cred Credentials) (string, error)
	Test(ctx context.Context, siteID int) (TestResult, error)
	VerifyCredential(ctx context.Context, siteID int, cred Credentials) (TestResult, error)
	Icon(ctx context.Context, siteID int) (Icon, error)
	DiscoverRSS(ctx context.Context, siteID int) (string, error)
	Catalog() Catalog
	Reload(ctx context.Context) error
}

// Context 辅助：控制 UserData 是否抓站内信。
type fetchMessagesContextKey struct{}

// WithFetchMessages 控制 UserData 调用是否抓取站内信。
func WithFetchMessages(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, fetchMessagesContextKey{}, enabled)
}

// FetchMessagesEnabled 读取上下文中的站内信抓取开关，默认开启。
func FetchMessagesEnabled(ctx context.Context) bool {
	if ctx == nil {
		return true
	}
	v, ok := ctx.Value(fetchMessagesContextKey{}).(bool)
	return !ok || v
}

// DownloadResolver 为下载流程和订阅执行提供二阶段种子解析能力，底层统一经 Service.Download 走唯一出口。
type DownloadResolver interface {
	ResolveDownload(ctx context.Context, resourceID string) (TorrentFile, error)
}

// VersionedDownloadResolver 为持久化下载计划提供按架构命名的 resolver_kind 与版本号（从 1 开始）。
type VersionedDownloadResolver interface {
	DownloadResolver
	ResolverKind() string
	ResolverVersion() int16
}
