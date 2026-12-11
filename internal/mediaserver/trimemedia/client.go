// Package trimemedia 实现 MoviePilot V2 兼容的飞牛影视（fnOS TrimeMedia）客户端。
package trimemedia

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAPIKey    = "16CCEB3D-AB42-077D-36A1-F355324E4237"
	authxSalt        = "NDzZTVxnRKP8Z0jXg1VAMonaG8akvh"
	defaultTimeout   = 15 * time.Second
	maxResponseBytes = 8 << 20
	defaultUserAgent = "MoviePilot-Go/1.0"
)

// Config 描述飞牛影视连接配置（对齐 V2 `app/modules/trimemedia/trimemedia.py`）。
type Config struct {
	BaseURL    string
	PlayHost   string
	Username   string
	Password   string
	AccessCode string
	APIKey     string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Library 对应飞牛媒体库（MediaDb）。
type Library struct {
	GUID     string   `json:"guid"`
	Name     string   `json:"name"`
	Title    string   `json:"title"`
	Category string   `json:"category"`
	DirList  []string `json:"dir_list"`
}

// Item 对应飞牛媒体条目（Movie / TV / Season / Episode）。
type Item struct {
	GUID          string `json:"guid"`
	AncestorGUID  string `json:"ancestor_guid"`
	Type          string `json:"type"`
	TVTitle       string `json:"tv_title"`
	ParentTitle   string `json:"parent_title"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title"`
	Overview      string `json:"overview"`
	Poster        string `json:"poster"`
	DoubanID      int64  `json:"douban_id"`
	IMDBID        string `json:"imdb_id"`
	TrimID        string `json:"trim_id"`
	ReleaseDate   string `json:"release_date"`
	AirDate       string `json:"air_date"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
}

// TMDBID 解析飞牛带前缀的 trim_id（`tm123` / `tt123`）。
func (i Item) TMDBID() int64 {
	id := strings.TrimSpace(i.TrimID)
	if len(id) > 2 && (strings.HasPrefix(id, "tm") || strings.HasPrefix(id, "tt")) {
		if parsed, err := strconv.ParseInt(id[2:], 10, 64); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

// Year 提取条目发行年份。
func (i Item) Year() string {
	for _, raw := range []string{i.ReleaseDate, i.AirDate} {
		raw = strings.TrimSpace(raw)
		if len(raw) >= 4 {
			return raw[:4]
		}
	}
	return ""
}

// Summary 对应 `/mediadb/sum` 统计结果。
type Summary struct {
	Favorite int `json:"favorite"`
	Movie    int `json:"movie"`
	TV       int `json:"tv"`
	Video    int `json:"video"`
	Total    int `json:"total"`
}

// Client 封装飞牛影视 HTTP 会话与 authx 签名。
type Client struct {
	client *http.Client
	cfg    Config

	mu          sync.Mutex
	resolvedURL string
	token       string
	now         func() time.Time
}

// NewClient 创建飞牛影视客户端（懒加载登录，不阻塞启动）。
func NewClient(cfg Config) (*Client, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.PlayHost = strings.TrimRight(strings.TrimSpace(cfg.PlayHost), "/")
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.BaseURL == "" || cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("飞牛影视配置不完整")
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		cfg.APIKey = defaultAPIKey
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		jar, _ := cookiejar.New(nil)
		httpClient = &http.Client{Timeout: timeout, Jar: jar}
	}
	resolved := cfg.BaseURL
	if !strings.HasSuffix(resolved, "/v") {
		resolved += "/v"
	}
	return &Client{
		client:      httpClient,
		cfg:         cfg,
		resolvedURL: resolved,
		now:         time.Now,
	}, nil
}

// CloseIdleConnections 释放空闲 HTTP 连接。
func (c *Client) CloseIdleConnections() {
	if c != nil && c.client != nil {
		c.client.CloseIdleConnections()
	}
}

// PlayURL 构造飞牛影视 Web 详情页链接。
func (c *Client) PlayURL(guid, itemType string) string {
	if c == nil || strings.TrimSpace(guid) == "" {
		return ""
	}
	host := c.cfg.PlayHost
	if host == "" {
		host = c.cfg.BaseURL
	}
	host = strings.TrimRight(host, "/")
	if !strings.HasSuffix(host, "/v") {
		host += "/v"
	}
	segment := "movie"
	if strings.EqualFold(itemType, "TV") || strings.EqualFold(itemType, "Series") || strings.EqualFold(itemType, "Episode") {
		segment = "tv"
	}
	return fmt.Sprintf("%s/%s/%s", host, segment, url.PathEscape(strings.TrimSpace(guid)))
}

// Login 执行访问码校验（如有）与用户名密码登录。
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	if code := strings.TrimSpace(c.cfg.AccessCode); code != "" {
		root := strings.TrimSuffix(c.resolvedURL, "/v")
		accessURL := fmt.Sprintf("%s/c/%s", root, url.PathEscape(code))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, accessURL, nil)
		if err != nil {
			return err
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 400 {
			return fmt.Errorf("飞牛访问码校验失败: HTTP %d", resp.StatusCode)
		}
	}
	token, err := c.attemptLoginAtCurrentBase(ctx)
	if err != nil {
		// 若带 `/v` 失败且原始 BaseURL 本身不带 `/v`，回退尝试原始 BaseURL。
		if strings.HasSuffix(c.resolvedURL, "/v") && c.resolvedURL != c.cfg.BaseURL && !errors.Is(err, errTrimeAPIError) {
			c.resolvedURL = c.cfg.BaseURL
			token, err = c.attemptLoginAtCurrentBase(ctx)
		}
		if err != nil {
			return err
		}
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("飞牛登录未返回 token")
	}
	c.token = strings.TrimSpace(token)
	return nil
}

// attemptLoginAtCurrentBase 优先走飞牛新版 v2 登录协议（POST /api/v2/user/loginByPassword，
// 密码传 SHA256 小写十六进制摘要）；仅在 v2 接口不可用（如旧版服务端 404）时回退 v1 明文登录。
func (c *Client) attemptLoginAtCurrentBase(ctx context.Context) (string, error) {
	var loginData struct {
		Token string `json:"token"`
	}
	passSum := sha256.Sum256([]byte(c.cfg.Password))
	passHash := hex.EncodeToString(passSum[:])
	v2Err := c.doLockedWithPrefix(ctx, "/api/v2", http.MethodPost, "/user/loginByPassword", nil, map[string]any{
		"username": c.cfg.Username,
		"password": passHash,
		"app_name": "trimemedia-web",
	}, &loginData)
	if v2Err == nil {
		return loginData.Token, nil
	}
	// v2 接口已返回业务错误码（如账号密码错误），回退 v1 也无法成功，直接返回。
	if errors.Is(v2Err, errTrimeAPIError) {
		return "", v2Err
	}
	// v2 接口不可用（旧版服务端 404 等），回退 v1 明文登录。
	loginData.Token = ""
	if v1Err := c.doLockedWithPrefix(ctx, "/api/v1", http.MethodPost, "/login", nil, map[string]any{
		"username": c.cfg.Username,
		"password": c.cfg.Password,
		"app_name": "trimemedia-web",
	}, &loginData); v1Err != nil {
		return "", v1Err
	}
	return loginData.Token, nil
}

func (c *Client) ensureLoggedIn(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return nil
	}
	return c.loginLocked(ctx)
}

// ListLibraries 获取飞牛媒体库列表（优先管理员 `/mdb/list`，回退 `/mediadb/list`）。
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	var libs []Library
	if err := c.call(ctx, http.MethodGet, "/mdb/list", nil, nil, &libs); err != nil {
		if err2 := c.call(ctx, http.MethodGet, "/mediadb/list", nil, nil, &libs); err2 != nil {
			return nil, err2
		}
	}
	for i := range libs {
		if strings.TrimSpace(libs[i].Name) == "" {
			libs[i].Name = libs[i].Title
		}
	}
	return libs, nil
}

// ListItems 分页列出指定媒体库的媒体条目。
func (c *Client) ListItems(ctx context.Context, libraryGUID string, page, pageSize int) ([]Item, int, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, 0, err
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 100
	}
	body := map[string]any{
		"tags":                  map[string]any{"type": []string{"Movie", "TV", "Directory", "Video"}},
		"sort_type":             "DESC",
		"sort_column":           "create_time",
		"page":                  page,
		"page_size":             pageSize,
		"exclude_grouped_video": 1,
	}
	if strings.TrimSpace(libraryGUID) != "" {
		body["ancestor_guid"] = libraryGUID
	}
	var resp struct {
		List       []Item `json:"list"`
		Total      int    `json:"total"`
		TotalCount int    `json:"total_count"`
	}
	if err := c.call(ctx, http.MethodPost, "/item/list", nil, body, &resp); err != nil {
		return nil, 0, err
	}
	total := resp.Total
	if total == 0 {
		total = resp.TotalCount
	}
	return resp.List, total, nil
}

// SearchItems 按关键词搜索飞牛影视条目。
func (c *Client) SearchItems(ctx context.Context, keyword string) ([]Item, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	var items []Item
	if err := c.call(ctx, http.MethodGet, "/search/list", map[string]string{"q": keyword}, nil, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// GetItem 查询单个媒体条目详情。
func (c *Client) GetItem(ctx context.Context, guid string) (Item, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return Item{}, err
	}
	var item Item
	if err := c.call(ctx, http.MethodGet, "/item/"+url.PathEscape(guid), nil, nil, &item); err != nil {
		return Item{}, err
	}
	return item, nil
}

// ListSeasons 查询剧集季列表。
func (c *Client) ListSeasons(ctx context.Context, tvGUID string) ([]Item, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	var items []Item
	if err := c.call(ctx, http.MethodGet, "/season/list/"+url.PathEscape(tvGUID), nil, nil, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ListEpisodes 查询季下的分集列表。
func (c *Client) ListEpisodes(ctx context.Context, seasonGUID string) ([]Item, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	var items []Item
	if err := c.call(ctx, http.MethodGet, "/episode/list/"+url.PathEscape(seasonGUID), nil, nil, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ScanLibrary 扫描指定飞牛媒体库（`/mdb/scan/{guid}`）。
func (c *Client) ScanLibrary(ctx context.Context, guid string) error {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return errors.New("飞牛媒体库 GUID 不能为空")
	}
	if err := c.ensureLoggedIn(ctx); err != nil {
		return err
	}
	// 对齐 V2 trimemedia.py：先查询运行任务，避免服务端误报 -14 Task duplicate。
	_ = c.call(ctx, http.MethodGet, "/task/running", nil, nil, nil)
	return c.call(ctx, http.MethodPost, "/mdb/scan/"+url.PathEscape(guid), nil, map[string]any{}, nil)
}

// RefreshPaths 按目标文件路径匹配所属飞牛媒体库并逐库扫描，任一路径未命中或单库扫描失败时回落全库扫描。
func (c *Client) RefreshPaths(ctx context.Context, paths []string) error {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		if norm := normalizeTrimePath(p); norm != "" {
			cleaned = append(cleaned, norm)
		}
	}
	if len(cleaned) == 0 {
		return c.RefreshAll(ctx)
	}
	libs, err := c.ListLibraries(ctx)
	if err != nil || len(libs) == 0 {
		return c.RefreshAll(ctx)
	}
	seen := make(map[string]struct{}, len(cleaned))
	matchedGUIDs := make([]string, 0, len(cleaned))
	for _, target := range cleaned {
		bestGUID := ""
		bestLen := -1
		for _, lib := range libs {
			guid := strings.TrimSpace(lib.GUID)
			if guid == "" {
				continue
			}
			for _, dir := range lib.DirList {
				normDir := normalizeTrimePath(dir)
				if normDir == "" {
					continue
				}
				if target == normDir || strings.HasPrefix(target, normDir+"/") || (normDir == "/" && strings.HasPrefix(target, "/")) {
					if len(normDir) > bestLen {
						bestLen = len(normDir)
						bestGUID = guid
					}
				}
			}
		}
		if bestGUID == "" {
			return c.RefreshAll(ctx)
		}
		if _, dup := seen[bestGUID]; !dup {
			seen[bestGUID] = struct{}{}
			matchedGUIDs = append(matchedGUIDs, bestGUID)
		}
	}
	_ = c.call(ctx, http.MethodGet, "/task/running", nil, nil, nil)
	for _, guid := range matchedGUIDs {
		if err := c.call(ctx, http.MethodPost, "/mdb/scan/"+url.PathEscape(guid), nil, map[string]any{}, nil); err != nil {
			return c.RefreshAll(ctx)
		}
	}
	return nil
}

func normalizeTrimePath(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

// RefreshAll 扫描所有飞牛媒体库。
func (c *Client) RefreshAll(ctx context.Context) error {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return err
	}
	_ = c.call(ctx, http.MethodGet, "/task/running", nil, nil, nil)
	return c.call(ctx, http.MethodPost, "/mdb/scanall", nil, nil, nil)
}

// MediaSummary 查询媒体库数量统计。
func (c *Client) MediaSummary(ctx context.Context) (Summary, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return Summary{}, err
	}
	var sum Summary
	if err := c.call(ctx, http.MethodGet, "/mediadb/sum", nil, nil, &sum); err != nil {
		return Summary{}, err
	}
	return sum, nil
}

func (c *Client) call(ctx context.Context, method, api string, params map[string]string, body any, out any) error {
	c.mu.Lock()
	err := c.doLocked(ctx, method, api, params, body, out)
	if err != nil && errors.Is(err, errTrimeAuthExpired) {
		c.token = ""
		if loginErr := c.loginLocked(ctx); loginErr == nil {
			err = c.doLocked(ctx, method, api, params, body, out)
		}
	}
	c.mu.Unlock()
	return err
}

var (
	errTrimeAuthExpired = errors.New("trimemedia auth expired")
	errTrimeAPIError    = errors.New("trimemedia api error")
)

func (c *Client) doLocked(ctx context.Context, method, api string, params map[string]string, body any, out any) error {
	return c.doLockedWithPrefix(ctx, "/api/v1", method, api, params, body, out)
}

func (c *Client) doLockedWithPrefix(ctx context.Context, prefix, method, api string, params map[string]string, body any, out any) error {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		prefix = "/api/v1"
	}
	apiPath := prefix + api
	if !strings.HasPrefix(api, "/") {
		apiPath = prefix + "/" + api
	}
	fullURL := c.resolvedURL + apiPath
	var rawBody []byte
	var signPayload string
	if body != nil && method != http.MethodGet {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rawBody = encoded
		signPayload = string(encoded)
	}
	if len(params) > 0 {
		q := url.Values{}
		parts := make([]string, 0, len(params))
		for k, v := range params {
			q.Set(k, v)
			parts = append(parts, k+"="+v)
		}
		fullURL += "?" + q.Encode()
		if signPayload == "" {
			signPayload = strings.Join(parts, "&")
		}
	}

	var reader io.Reader
	if len(rawBody) > 0 {
		reader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", c.resolvedURL)
	if c.token != "" {
		req.Header.Set("Authorization", c.token)
	}
	req.Header.Set("authx", BuildAuthX(apiPath, signPayload, c.cfg.APIKey, strconv.Itoa(100000+rand.IntN(900000)), strconv.FormatInt(c.now().UnixMilli(), 10)))
	if len(rawBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errTrimeAuthExpired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("trimemedia HTTP %d", resp.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	var envelope struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return err
	}
	if envelope.Code == 401 || envelope.Code == 100401 {
		return errTrimeAuthExpired
	}
	if envelope.Code != 0 {
		return fmt.Errorf("%w %d: %s", errTrimeAPIError, envelope.Code, envelope.Msg)
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		return json.Unmarshal(envelope.Data, out)
	}
	return nil
}

// BuildAuthX 严格对齐 V2 `Api.__get_authx`（`app/modules/trimemedia/api.py:481-506`）。
func BuildAuthX(apiPath, payload, apiKey, nonce, ts string) string {
	if !strings.HasPrefix(apiPath, "/v") {
		apiPath = "/v" + apiPath
	}
	bodySum := md5.Sum([]byte(payload))
	dataHash := hex.EncodeToString(bodySum[:])
	joined := strings.Join([]string{authxSalt, apiPath, nonce, ts, dataHash, apiKey}, "_")
	signSum := md5.Sum([]byte(joined))
	sign := hex.EncodeToString(signSum[:])
	return fmt.Sprintf("nonce=%s&timestamp=%s&sign=%s", nonce, ts, sign)
}
