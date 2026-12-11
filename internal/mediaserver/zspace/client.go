// Package zspace 实现 MoviePilot V2 兼容的极空间（极影视 Emby 4.7 兼容层）客户端。
package zspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	clientAuthHeader = `MediaBrowser Client="MoviePilot", Device="requests", DeviceId="1", Version="1.0.0"`
	defaultTimeout   = 15 * time.Second
	maxBodyBytes     = 8 << 20
)

// Config 描述极影视服务器连接配置（对齐 V2 `app/modules/zspace/zspace.py`）。
type Config struct {
	BaseURL    string
	PlayHost   string
	Username   string
	Password   string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Library 对应极影视媒体库视图/虚拟目录。
type Library struct {
	ID             string
	Name           string
	CollectionType string
	Paths          []string
}

// Item 对应极影视 Emby 兼容条目。
type Item struct {
	ID                string            `json:"Id"`
	Name              string            `json:"Name"`
	Type              string            `json:"Type"`
	Path              string            `json:"Path"`
	ParentID          string            `json:"ParentId"`
	OriginalTitle     string            `json:"OriginalTitle"`
	ProductionYear    int               `json:"ProductionYear"`
	IndexNumber       *int              `json:"IndexNumber"`
	ParentIndexNumber *int              `json:"ParentIndexNumber"`
	ProviderIDs       map[string]string `json:"ProviderIds"`
}

// ItemsResponse 封装分页列表响应。
type ItemsResponse struct {
	Items            []Item `json:"Items"`
	TotalRecordCount int    `json:"TotalRecordCount"`
	StartIndex       int    `json:"StartIndex"`
}

// MediaCounts 对应媒体数量统计。
type MediaCounts struct {
	MovieCount   int `json:"MovieCount"`
	SeriesCount  int `json:"SeriesCount"`
	EpisodeCount int `json:"EpisodeCount"`
}

// Client 封装极影视用户名密码登录与 `X-Emby-Token` 认证请求。
type Client struct {
	client *http.Client
	cfg    Config

	mu       sync.Mutex
	token    string
	userID   string
	serverID string
}

// NewClient 创建极影视客户端。
func NewClient(cfg Config) (*Client, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.PlayHost = strings.TrimRight(strings.TrimSpace(cfg.PlayHost), "/")
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.BaseURL == "" || cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("极影视服务器配置不完整")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	return &Client{client: httpClient, cfg: cfg}, nil
}

// CloseIdleConnections 释放空闲连接。
func (c *Client) CloseIdleConnections() {
	if c != nil && c.client != nil {
		c.client.CloseIdleConnections()
	}
}

// PlayURL 返回极影视 Web 播放地址。
func (c *Client) PlayURL(itemID string) string {
	if c == nil || strings.TrimSpace(itemID) == "" {
		return ""
	}
	host := c.cfg.PlayHost
	if host == "" {
		host = c.cfg.BaseURL
	}
	c.mu.Lock()
	sid := c.serverID
	c.mu.Unlock()
	q := url.Values{"id": {itemID}}
	if sid != "" {
		q.Set("serverId", sid)
	}
	return strings.TrimRight(host, "/") + "/web/index.html#!/item?" + q.Encode()
}

// Login 通过 `/emby/Users/AuthenticateByName` 获取 `AccessToken` 与 `User.Id`。
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	body, _ := json.Marshal(map[string]string{
		"Username": c.cfg.Username,
		"Pw":       c.cfg.Password,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/emby/Users/AuthenticateByName", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Authorization", clientAuthHeader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("zspace login HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	var parsed struct {
		AccessToken string `json:"AccessToken"`
		ServerID    string `json:"ServerId"`
		User        struct {
			ID string `json:"Id"`
		} `json:"User"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	if strings.TrimSpace(parsed.AccessToken) == "" || strings.TrimSpace(parsed.User.ID) == "" {
		return errors.New("极影视登录未返回 AccessToken 或 User.Id")
	}
	c.token = strings.TrimSpace(parsed.AccessToken)
	c.userID = strings.TrimSpace(parsed.User.ID)
	if strings.TrimSpace(parsed.ServerID) != "" {
		c.serverID = strings.TrimSpace(parsed.ServerID)
	}
	return nil
}

func (c *Client) ensureSession(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" || c.userID == "" {
		if err := c.loginLocked(ctx); err != nil {
			return "", err
		}
	}
	return c.userID, nil
}

// ListLibraries 优先请求 `/emby/Library/VirtualFolders/Query`，404/失败时按 V2 语义回退到 `/emby/Users/{uid}/Views`。
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	uid, err := c.ensureSession(ctx)
	if err != nil {
		return nil, err
	}
	var vfResp struct {
		Items []struct {
			ItemID         string `json:"ItemId"`
			Name           string `json:"Name"`
			CollectionType string `json:"CollectionType"`
			LibraryOptions struct {
				PathInfos []struct {
					Path        string `json:"Path"`
					NetworkPath string `json:"NetworkPath"`
				} `json:"PathInfos"`
			} `json:"LibraryOptions"`
		} `json:"Items"`
	}
	if err := c.getJSON(ctx, "/emby/Library/VirtualFolders/Query", nil, &vfResp); err == nil && len(vfResp.Items) > 0 {
		out := make([]Library, 0, len(vfResp.Items))
		for _, it := range vfResp.Items {
			paths := make([]string, 0, len(it.LibraryOptions.PathInfos))
			for _, pi := range it.LibraryOptions.PathInfos {
				if p := strings.TrimSpace(pi.NetworkPath); p != "" {
					paths = append(paths, p)
				} else if p := strings.TrimSpace(pi.Path); p != "" {
					paths = append(paths, p)
				}
			}
			out = append(out, Library{ID: it.ItemID, Name: it.Name, CollectionType: it.CollectionType, Paths: paths})
		}
		return out, nil
	}
	var viewsResp struct {
		Items []struct {
			ID             string `json:"Id"`
			Name           string `json:"Name"`
			CollectionType string `json:"CollectionType"`
		} `json:"Items"`
	}
	if err := c.getJSON(ctx, "/emby/Users/"+url.PathEscape(uid)+"/Views", nil, &viewsResp); err != nil {
		return nil, err
	}
	out := make([]Library, 0, len(viewsResp.Items))
	for _, v := range viewsResp.Items {
		out = append(out, Library{ID: v.ID, Name: v.Name, CollectionType: v.CollectionType})
	}
	return out, nil
}

// ListLibraryItems 列出单个媒体库分页条目。
func (c *Client) ListLibraryItems(ctx context.Context, parentID string, startIndex, limit int) (ItemsResponse, error) {
	uid, err := c.ensureSession(ctx)
	if err != nil {
		return ItemsResponse{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	q := url.Values{
		"ParentId":   {parentID},
		"Recursive":  {"true"},
		"StartIndex": {strconv.Itoa(startIndex)},
		"Limit":      {strconv.Itoa(limit)},
		"Fields":     {"ProviderIds,OriginalTitle,ProductionYear,Path,ParentId"},
	}
	var resp ItemsResponse
	if err := c.getJSON(ctx, "/emby/Users/"+url.PathEscape(uid)+"/Items", q, &resp); err != nil {
		return ItemsResponse{}, err
	}
	return resp, nil
}

// SearchItems 按标题和类型搜索极影视条目。
func (c *Client) SearchItems(ctx context.Context, itemType, term string, limit int) (ItemsResponse, error) {
	uid, err := c.ensureSession(ctx)
	if err != nil {
		return ItemsResponse{}, err
	}
	if limit <= 0 {
		limit = 10
	}
	q := url.Values{
		"SearchTerm":       {term},
		"IncludeItemTypes": {itemType},
		"Recursive":        {"true"},
		"Limit":            {strconv.Itoa(limit)},
		"Fields":           {"ProviderIds,OriginalTitle,ProductionYear,Path"},
	}
	var resp ItemsResponse
	if err := c.getJSON(ctx, "/emby/Users/"+url.PathEscape(uid)+"/Items", q, &resp); err != nil {
		return ItemsResponse{}, err
	}
	return resp, nil
}

// ListEpisodes 查询剧集分集列表。
func (c *Client) ListEpisodes(ctx context.Context, seriesID string) (ItemsResponse, error) {
	uid, err := c.ensureSession(ctx)
	if err != nil {
		return ItemsResponse{}, err
	}
	q := url.Values{
		"UserId": {uid},
		"Fields": {"ProductionYear,Path,ProviderIds"},
	}
	var resp ItemsResponse
	if err := c.getJSON(ctx, "/emby/Shows/"+url.PathEscape(seriesID)+"/Episodes", q, &resp); err != nil {
		return ItemsResponse{}, err
	}
	return resp, nil
}

// RefreshLibrary 按媒体库 ID 刷新单个极影视媒体库（`/emby/Items/{id}/Refresh`）。
func (c *Client) RefreshLibrary(ctx context.Context, libraryID string) error {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return errors.New("极影视媒体库 ID 不能为空")
	}
	if _, err := c.ensureSession(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/emby/Items/"+url.PathEscape(libraryID)+"/Refresh?Recursive=true", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Authorization", clientAuthHeader)
	req.Header.Set("X-Emby-Token", token)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("zspace refresh library HTTP %d", resp.StatusCode)
	}
	return nil
}

// RefreshPaths 按整理后的路径定位所属极影视媒体库并逐库刷新（修复 V2 循环提前返回仅刷首库缺陷，Neo 0b75f40f）；
// 任一路径未命中时回落为整库刷新。
func (c *Client) RefreshPaths(ctx context.Context, paths []string) error {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		if norm := normalizeZSpacePath(p); norm != "" {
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
	matchedIDs := make([]string, 0, len(cleaned))
	for _, target := range cleaned {
		bestID := ""
		bestLen := -1
		for _, lib := range libs {
			id := strings.TrimSpace(lib.ID)
			if id == "" {
				continue
			}
			for _, dir := range lib.Paths {
				normDir := normalizeZSpacePath(dir)
				if normDir == "" {
					continue
				}
				if target == normDir || strings.HasPrefix(target, normDir+"/") || (normDir == "/" && strings.HasPrefix(target, "/")) {
					if len(normDir) > bestLen {
						bestLen = len(normDir)
						bestID = id
					}
				}
			}
		}
		if bestID == "" {
			return c.RefreshAll(ctx)
		}
		if _, dup := seen[bestID]; !dup {
			seen[bestID] = struct{}{}
			matchedIDs = append(matchedIDs, bestID)
		}
	}
	var errs []error
	for _, id := range matchedIDs {
		if err := c.RefreshLibrary(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func normalizeZSpacePath(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

// RefreshAll 触发极影视整库刷新。
func (c *Client) RefreshAll(ctx context.Context) error {
	if _, err := c.ensureSession(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/emby/Library/Refresh", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Authorization", clientAuthHeader)
	req.Header.Set("X-Emby-Token", token)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("zspace refresh HTTP %d", resp.StatusCode)
	}
	return nil
}

// GetMediaCounts 优先调用 `/emby/Items/Counts`，失败则按 V2 极影视兜底逻辑逐库采样统计。
func (c *Client) GetMediaCounts(ctx context.Context) (MediaCounts, error) {
	if _, err := c.ensureSession(ctx); err != nil {
		return MediaCounts{}, err
	}
	var counts MediaCounts
	if err := c.getJSON(ctx, "/emby/Items/Counts", nil, &counts); err == nil {
		return counts, nil
	}
	libs, err := c.ListLibraries(ctx)
	if err != nil {
		return MediaCounts{}, err
	}
	for _, lib := range libs {
		resp, err := c.ListLibraryItems(ctx, lib.ID, 0, 1)
		if err != nil || resp.TotalRecordCount <= 0 {
			continue
		}
		bucket := lib.CollectionType
		if bucket == "" && len(resp.Items) > 0 {
			switch resp.Items[0].Type {
			case "Movie":
				bucket = "movies"
			case "Series", "Episode", "Season":
				bucket = "tvshows"
			}
		}
		switch bucket {
		case "movies":
			counts.MovieCount += resp.TotalRecordCount
		case "tvshows":
			counts.SeriesCount += resp.TotalRecordCount
		}
	}
	return counts, nil
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, out any) error {
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	fullURL := c.cfg.BaseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Authorization", clientAuthHeader)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.token = ""
		reloginErr := c.loginLocked(ctx)
		newToken := c.token
		c.mu.Unlock()
		if reloginErr == nil && newToken != "" {
			req2, err2 := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
			if err2 == nil {
				req2.Header.Set("X-Emby-Authorization", clientAuthHeader)
				req2.Header.Set("X-Emby-Token", newToken)
				resp2, err2 := c.client.Do(req2)
				if err2 == nil {
					defer resp2.Body.Close()
					if resp2.StatusCode >= 200 && resp2.StatusCode < 300 {
						raw, err := io.ReadAll(io.LimitReader(resp2.Body, maxBodyBytes))
						if err != nil {
							return err
						}
						return json.Unmarshal(raw, out)
					}
				}
			}
		}
		return fmt.Errorf("zspace HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("zspace HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
