package plex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout      = 30 * time.Second
	maxResponseBytes    = 16 << 20
	maxSectionLimit     = 500
	defaultSignInURL    = "https://plex.tv/users/sign_in.json"
	defaultResourcesURL = "https://plex.tv/api/v2/resources?includeHttps=1"
)

// Client 是线程安全的 Plex HTTP JSON API 客户端。
type Client struct {
	baseURL      *url.URL
	playHost     *url.URL
	signInURL    string
	resourcesURL string
	token        string
	timeout      time.Duration
	client       *http.Client
	machineMu    sync.RWMutex
	machineID    string
}

// NewClient 校验配置并创建 Plex 客户端。
func NewClient(cfg Config) (*Client, error) {
	baseURL, err := parsePlexURL(cfg.BaseURL)
	if err != nil {
		return nil, &Error{Code: ErrorCodeInvalidConfig}
	}
	playHost := baseURL
	if strings.TrimSpace(cfg.PlayHost) != "" {
		playHost, err = parsePlexURL(cfg.PlayHost)
		if err != nil {
			return nil, &Error{Code: ErrorCodeInvalidConfig}
		}
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, &Error{Code: ErrorCodeInvalidConfig}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	signInURL := strings.TrimSpace(cfg.SignInURL)
	if signInURL == "" {
		signInURL = defaultSignInURL
	}
	resourcesURL := strings.TrimSpace(cfg.ResourcesURL)
	if resourcesURL == "" {
		resourcesURL = defaultResourcesURL
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &Client{
		baseURL:      baseURL,
		playHost:     playHost,
		signInURL:    signInURL,
		resourcesURL: resourcesURL,
		token:        token,
		timeout:      timeout,
		client:       &http.Client{Transport: transport, Timeout: timeout},
	}, nil
}

func parsePlexURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, &Error{Code: ErrorCodeInvalidConfig}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, &Error{Code: ErrorCodeInvalidConfig}
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed, nil
}

// CloseIdleConnections 释放底层 HTTP 连接池空闲连接。
func (c *Client) CloseIdleConnections() {
	if c == nil || c.client == nil {
		return
	}
	c.client.CloseIdleConnections()
}

func (c *Client) endpoint(path string) string {
	return strings.TrimRight(c.baseURL.String(), "/") + path
}

func (c *Client) getJSON(ctx context.Context, fullURL string, target any) error {
	if ctx == nil {
		return &Error{Code: ErrorCodeInvalidArgument}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return &Error{Code: ErrorCodeInvalidArgument, cause: err}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", c.token)
	req.Header.Set("X-Plex-Product", "MoviePilot-Go")
	req.Header.Set("X-Plex-Client-Identifier", "moviepilot-go")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Error{Code: ErrorCodeTransport, cause: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		return &Error{Code: ErrorCodeRateLimited, StatusCode: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &Error{Code: ErrorCodeHTTPStatus, StatusCode: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return &Error{Code: ErrorCodeTransport, cause: err}
	}
	if target == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return &Error{Code: ErrorCodeInvalidResponse, cause: err}
	}
	return nil
}

// MachineIdentifier 查询并缓存 Plex 服务器 machineIdentifier。
func (c *Client) MachineIdentifier(ctx context.Context) (string, error) {
	c.machineMu.RLock()
	cached := c.machineID
	c.machineMu.RUnlock()
	if cached != "" {
		return cached, nil
	}
	var payload struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	if err := c.getJSON(ctx, c.endpoint("/identity"), &payload); err != nil {
		return "", err
	}
	id := strings.TrimSpace(payload.MediaContainer.MachineIdentifier)
	if id != "" {
		c.machineMu.Lock()
		c.machineID = id
		c.machineMu.Unlock()
	}
	return id, nil
}

// ListLibraries 返回 Plex 所有媒体库分区（movie / show）。
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	var payload struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
			Directory         []struct {
				Key       string `json:"key"`
				Title     string `json:"title"`
				Type      string `json:"type"`
				Composite string `json:"composite"`
				Location  []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := c.getJSON(ctx, c.endpoint("/library/sections"), &payload); err != nil {
		return nil, err
	}
	if id := strings.TrimSpace(payload.MediaContainer.MachineIdentifier); id != "" {
		c.machineMu.Lock()
		c.machineID = id
		c.machineMu.Unlock()
	}
	libraries := make([]Library, 0, len(payload.MediaContainer.Directory))
	for _, dir := range payload.MediaContainer.Directory {
		locs := make([]string, 0, len(dir.Location))
		for _, loc := range dir.Location {
			if p := strings.TrimSpace(loc.Path); p != "" {
				locs = append(locs, p)
			}
		}
		libraries = append(libraries, Library{
			Key:       strings.TrimSpace(dir.Key),
			Title:     strings.TrimSpace(dir.Title),
			Type:      strings.ToLower(strings.TrimSpace(dir.Type)),
			Locations: locs,
			Composite: strings.TrimSpace(dir.Composite),
		})
	}
	return libraries, nil
}

type plexMetadataEntry struct {
	RatingKey        string `json:"ratingKey"`
	Type             string `json:"type"`
	Title            string `json:"title"`
	OriginalTitle    string `json:"originalTitle"`
	Year             int    `json:"year"`
	LibrarySectionID any    `json:"librarySectionID"`
	ParentIndex      *int   `json:"parentIndex"`
	Index            *int   `json:"index"`
	Guid             string `json:"guid"`
	Guids            []struct {
		ID string `json:"id"`
	} `json:"Guid"`
	Media []struct {
		Part []struct {
			File string `json:"file"`
		} `json:"Part"`
	} `json:"Media"`
}

func (e plexMetadataEntry) toItem(fallbackLibraryKey string) Item {
	libKey := fallbackLibraryKey
	switch v := e.LibrarySectionID.(type) {
	case string:
		if strings.TrimSpace(v) != "" {
			libKey = strings.TrimSpace(v)
		}
	case float64:
		if v > 0 {
			libKey = strconv.Itoa(int(v))
		}
	}
	filePath := ""
	for _, media := range e.Media {
		for _, part := range media.Part {
			if p := strings.TrimSpace(part.File); p != "" {
				filePath = p
				break
			}
		}
		if filePath != "" {
			break
		}
	}
	providerIDs := parsePlexGuids(e.Guid, e.Guids)
	return Item{
		RatingKey:     strings.TrimSpace(e.RatingKey),
		Type:          strings.ToLower(strings.TrimSpace(e.Type)),
		Title:         strings.TrimSpace(e.Title),
		OriginalTitle: strings.TrimSpace(e.OriginalTitle),
		Year:          e.Year,
		LibraryKey:    libKey,
		ParentIndex:   e.ParentIndex,
		Index:         e.Index,
		Path:          filePath,
		ProviderIDs:   providerIDs,
	}
}

func parsePlexGuids(primary string, list []struct {
	ID string `json:"id"`
}) map[string]string {
	out := make(map[string]string)
	apply := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		lower := strings.ToLower(raw)
		switch {
		case strings.HasPrefix(lower, "tmdb://"):
			out["Tmdb"] = strings.TrimSpace(strings.Split(raw[7:], "?")[0])
		case strings.HasPrefix(lower, "imdb://"):
			out["Imdb"] = strings.TrimSpace(strings.Split(raw[7:], "?")[0])
		case strings.HasPrefix(lower, "tvdb://"):
			out["Tvdb"] = strings.TrimSpace(strings.Split(raw[7:], "?")[0])
		case strings.Contains(lower, "themoviedb://"):
			idx := strings.Index(lower, "themoviedb://")
			out["Tmdb"] = strings.TrimSpace(strings.Split(raw[idx+13:], "?")[0])
		case strings.Contains(lower, "thetvdb://"):
			idx := strings.Index(lower, "thetvdb://")
			rest := strings.Split(raw[idx+10:], "?")[0]
			out["Tvdb"] = strings.TrimSpace(strings.Split(rest, "/")[0])
		}
	}
	apply(primary)
	for _, g := range list {
		apply(g.ID)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ListSectionItems 按分页拉取指定 Plex 媒体库内的电影或剧集条目（含 Guid 与文件路径）。
func (c *Client) ListSectionItems(ctx context.Context, sectionKey string, start, size int) (ItemsPage, error) {
	sectionKey = strings.TrimSpace(sectionKey)
	if sectionKey == "" || start < 0 {
		return ItemsPage{}, &Error{Code: ErrorCodeInvalidArgument}
	}
	if size <= 0 || size > maxSectionLimit {
		size = 200
	}
	params := url.Values{}
	params.Set("includeGuids", "1")
	params.Set("X-Plex-Container-Start", strconv.Itoa(start))
	params.Set("X-Plex-Container-Size", strconv.Itoa(size))

	var payload struct {
		MediaContainer struct {
			TotalSize int                 `json:"totalSize"`
			Size      int                 `json:"size"`
			Offset    int                 `json:"offset"`
			Metadata  []plexMetadataEntry `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	endpoint := c.endpoint("/library/sections/" + url.PathEscape(sectionKey) + "/all?" + params.Encode())
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return ItemsPage{}, err
	}
	items := make([]Item, 0, len(payload.MediaContainer.Metadata))
	for _, entry := range payload.MediaContainer.Metadata {
		items = append(items, entry.toItem(sectionKey))
	}
	total := payload.MediaContainer.TotalSize
	if total == 0 {
		total = start + len(items)
	}
	return ItemsPage{Items: items, StartIndex: start, TotalSize: total}, nil
}

// ListEpisodes 分页列出某部剧集下的全部单集（`/library/metadata/{ratingKey}/allLeaves`）。
func (c *Client) ListEpisodes(ctx context.Context, ratingKey string, start, size int) (ItemsPage, error) {
	ratingKey = strings.TrimSpace(ratingKey)
	if ratingKey == "" || start < 0 {
		return ItemsPage{}, &Error{Code: ErrorCodeInvalidArgument}
	}
	if size <= 0 || size > maxSectionLimit {
		size = 200
	}
	params := url.Values{}
	params.Set("includeGuids", "1")
	params.Set("X-Plex-Container-Start", strconv.Itoa(start))
	params.Set("X-Plex-Container-Size", strconv.Itoa(size))

	var payload struct {
		MediaContainer struct {
			TotalSize int                 `json:"totalSize"`
			Metadata  []plexMetadataEntry `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	endpoint := c.endpoint("/library/metadata/" + url.PathEscape(ratingKey) + "/allLeaves?" + params.Encode())
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return ItemsPage{}, err
	}
	items := make([]Item, 0, len(payload.MediaContainer.Metadata))
	for _, entry := range payload.MediaContainer.Metadata {
		items = append(items, entry.toItem(""))
	}
	total := payload.MediaContainer.TotalSize
	if total == 0 {
		total = start + len(items)
	}
	return ItemsPage{Items: items, StartIndex: start, TotalSize: total}, nil
}

// GetItem 查询单个 Plex 条目详情；404 时返回 found=false, err=nil。
func (c *Client) GetItem(ctx context.Context, ratingKey string) (Item, bool, error) {
	ratingKey = strings.TrimSpace(ratingKey)
	if ratingKey == "" {
		return Item{}, false, &Error{Code: ErrorCodeInvalidArgument}
	}
	var payload struct {
		MediaContainer struct {
			Metadata []plexMetadataEntry `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	endpoint := c.endpoint("/library/metadata/" + url.PathEscape(ratingKey) + "?includeGuids=1")
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		var plexErr *Error
		if err != nil && strings.Contains(err.Error(), "status 404") {
			return Item{}, false, nil
		}
		if e, ok := err.(*Error); ok && e.StatusCode == http.StatusNotFound {
			return Item{}, false, nil
		}
		_ = plexErr
		return Item{}, false, err
	}
	if len(payload.MediaContainer.Metadata) == 0 {
		return Item{}, false, nil
	}
	return payload.MediaContainer.Metadata[0].toItem(""), true, nil
}

// SearchItems 在 Plex 全局按标题与类型检索电影或剧集（mediaType: "movie"|"show"|"episode"|""）。
func (c *Client) SearchItems(ctx context.Context, query string, mediaType string, limit int) ([]Item, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, &Error{Code: ErrorCodeInvalidArgument}
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	params := url.Values{}
	params.Set("query", query)
	params.Set("limit", strconv.Itoa(limit))
	params.Set("includeGuids", "1")

	var payload struct {
		MediaContainer struct {
			Hub []struct {
				Type     string              `json:"type"`
				Metadata []plexMetadataEntry `json:"Metadata"`
			} `json:"Hub"`
		} `json:"MediaContainer"`
	}
	if err := c.getJSON(ctx, c.endpoint("/hubs/search?"+params.Encode()), &payload); err != nil {
		return nil, err
	}
	wantType := strings.ToLower(strings.TrimSpace(mediaType))
	items := make([]Item, 0)
	for _, hub := range payload.MediaContainer.Hub {
		for _, entry := range hub.Metadata {
			item := entry.toItem("")
			if wantType != "" && item.Type != wantType {
				continue
			}
			items = append(items, item)
			if len(items) >= limit {
				return items, nil
			}
		}
	}
	return items, nil
}

// RefreshAll 触发 Plex 刷新所有媒体库分区。
func (c *Client) RefreshAll(ctx context.Context) error {
	return c.doRefresh(ctx, c.endpoint("/library/sections/all/refresh"))
}

// RefreshSectionPath 触发 Plex 仅刷新指定媒体库分区下的单个目录（对齐 V2 `refresh_library_by_items`）。
func (c *Client) RefreshSectionPath(ctx context.Context, sectionKey, dirPath string) error {
	sectionKey = strings.TrimSpace(sectionKey)
	dirPath = strings.TrimSpace(dirPath)
	if sectionKey == "" || dirPath == "" {
		return &Error{Code: ErrorCodeInvalidArgument}
	}
	endpoint := c.endpoint("/library/sections/" + url.PathEscape(sectionKey) + "/refresh?path=" + url.QueryEscape(dirPath))
	return c.doRefresh(ctx, endpoint)
}

// RefreshPaths 按整理后的目标文件路径定位所属 Plex 媒体库与父目录并逐个局部刷新；
// 若路径列表为空、无媒体库或任一路径无法匹配到媒体库目录，则按 V2 回落为刷新全部媒体库。
func (c *Client) RefreshPaths(ctx context.Context, paths []string) error {
	cleaned := make([]string, 0, len(paths))
	for _, raw := range paths {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return c.RefreshAll(ctx)
	}
	libs, err := c.ListLibraries(ctx)
	if err != nil {
		return err
	}
	if len(libs) == 0 {
		return c.RefreshAll(ctx)
	}
	type refreshTarget struct {
		sectionKey string
		dirPath    string
	}
	seen := make(map[refreshTarget]struct{}, len(cleaned))
	targets := make([]refreshTarget, 0, len(cleaned))
	for _, filePath := range cleaned {
		sectionKey, dirPath, matched := findPlexLibraryForPath(filePath, libs)
		if !matched {
			// 与 V2 `if "" in result_dict: self._plex.library.update()` 一致：
			// 只要有任意路径找不到对应媒体库，就回落为全库刷新。
			return c.RefreshAll(ctx)
		}
		target := refreshTarget{sectionKey: sectionKey, dirPath: dirPath}
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		targets = append(targets, target)
	}
	for _, target := range targets {
		if err := c.RefreshSectionPath(ctx, target.sectionKey, target.dirPath); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) doRefresh(ctx context.Context, fullURL string) error {
	if ctx == nil {
		return &Error{Code: ErrorCodeInvalidArgument}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return &Error{Code: ErrorCodeInvalidArgument, cause: err}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", c.token)
	req.Header.Set("X-Plex-Product", "MoviePilot-Go")
	req.Header.Set("X-Plex-Client-Identifier", "moviepilot-go")
	resp, err := c.client.Do(req)
	if err != nil {
		return &Error{Code: ErrorCodeOutcomeUnknown, cause: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &Error{Code: ErrorCodeHTTPStatus, StatusCode: resp.StatusCode}
	}
	return nil
}

func findPlexLibraryForPath(rawPath string, libs []Library) (string, string, bool) {
	cleanPath := normalizePlexPath(rawPath)
	if cleanPath == "" {
		return "", "", false
	}
	pathParts := plexPathParts(cleanPath)
	if len(pathParts) == 0 {
		return "", "", false
	}

	bestKey := ""
	bestLocLen := -1
	bestExact := false
	bestIsRoot := false

	for _, lib := range libs {
		if strings.TrimSpace(lib.Key) == "" || len(lib.Locations) == 0 {
			continue
		}
		for _, rawLoc := range lib.Locations {
			cleanLoc := normalizePlexPath(rawLoc)
			locParts := plexPathParts(cleanLoc)
			if len(locParts) == 0 || len(pathParts) < len(locParts) {
				continue
			}
			exactMatch, foldMatch := matchPlexPathPrefix(pathParts, locParts)
			if !exactMatch && !foldMatch {
				continue
			}
			// 优先精确匹配，其次最长目录前缀匹配（防止嵌套媒体库错配）。
			better := bestLocLen < 0 ||
				(exactMatch && !bestExact) ||
				(exactMatch == bestExact && len(locParts) > bestLocLen)
			if better {
				bestKey = strings.TrimSpace(lib.Key)
				bestLocLen = len(locParts)
				bestExact = exactMatch
				bestIsRoot = len(pathParts) == len(locParts)
			}
		}
	}
	if bestKey == "" {
		return "", "", false
	}
	if bestIsRoot {
		return bestKey, cleanPath, true
	}
	dirPath := path.Dir(cleanPath)
	if dirPath == "." || dirPath == "" {
		return bestKey, cleanPath, true
	}
	return bestKey, dirPath, true
}

func normalizePlexPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	cleaned := path.Clean(slashed)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func plexPathParts(cleanPath string) []string {
	if cleanPath == "" {
		return nil
	}
	rawParts := strings.Split(cleanPath, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p == "" {
			continue
		}
		parts = append(parts, p)
	}
	// 根目录 "/" 单独保留一个标记，确保根路径也能参与前缀判定。
	if len(parts) == 0 && strings.HasPrefix(cleanPath, "/") {
		return []string{"/"}
	}
	return parts
}

func matchPlexPathPrefix(pathParts, locParts []string) (exact bool, fold bool) {
	if len(locParts) == 1 && locParts[0] == "/" {
		return true, true
	}
	if len(pathParts) < len(locParts) {
		return false, false
	}
	exact = true
	for i := range locParts {
		if pathParts[i] != locParts[i] {
			exact = false
			if !strings.EqualFold(pathParts[i], locParts[i]) {
				return false, false
			}
		}
	}
	return exact, true
}

// PlayURL 生成 Plex Web 客户端的条目详情/播放链接。
func (c *Client) PlayURL(itemID string) (string, error) {
	itemID = strings.TrimSpace(itemID)
	if c == nil || c.playHost == nil || itemID == "" || strings.ContainsAny(itemID, "\r\n") {
		return "", &Error{Code: ErrorCodeInvalidArgument}
	}
	c.machineMu.RLock()
	machineID := c.machineID
	c.machineMu.RUnlock()

	key := itemID
	if !strings.HasPrefix(key, "/") {
		key = "/library/metadata/" + key
	}
	base := strings.TrimRight(c.playHost.String(), "/")
	if machineID != "" {
		return base + "/web/index.html#!/server/" + url.PathEscape(machineID) + "/details?key=" + url.QueryEscape(key), nil
	}
	return base + "/web/index.html#!/details?key=" + url.QueryEscape(key), nil
}
