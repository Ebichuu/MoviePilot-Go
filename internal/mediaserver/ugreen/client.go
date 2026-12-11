package ugreen

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultTimeout      = 20 * time.Second
	maxResponseBytes    = 8 << 20
	defaultClientVer    = "76363"
	defaultLanguage     = "zh-CN"
	defaultUGAgent      = "PC/WEB"
	ClassificationMovie = -102
	ClassificationTV    = -103
	MediaServicePort    = "9443"
	ModeAuto            = "auto"
	ModeInternal        = "internal"
	ModeMediaService    = "media_service"
)

// Config 描述绿联影视连接配置（对齐 V2/V3 `app/modules/ugreen/ugreen.py`）。
type Config struct {
	BaseURL    string
	PlayHost   string
	Username   string
	Password   string
	Mode       string // "" / "auto" / "internal" / "media_service"
	ScanType   int
	VerifySSL  bool
	Timeout    time.Duration
	HTTPClient *http.Client
}

// Library 对应绿联媒体库集合条目。
type Library struct {
	ID    string
	Name  string
	Paths []string
}

// MediaItem 对应绿联搜索/分类返回的影片或剧集摘要。
type MediaItem struct {
	ID            string
	Title         string
	OriginalTitle string
	MediaType     string // "movie" | "tv"
	Year          string
	TMDBID        int64
	MediaLibSetID string
	Path          string
}

// Client 封装绿联加密会话与 9443 媒体库服务双模式操作（V3 8536cc08a、ff84dcdfe）。
type Client struct {
	client   *http.Client
	cfg      Config
	clientID string
	deviceID string

	mu           sync.Mutex
	explicitMode bool
	mode         string // ModeInternal | ModeMediaService
	token        string
	mediaUserID  string
	crypto       *Crypto
}

// NewClient 创建绿联影视客户端。
func NewClient(cfg Config) (*Client, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.PlayHost = strings.TrimRight(strings.TrimSpace(cfg.PlayHost), "/")
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.BaseURL == "" || cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("绿联影视配置不完整")
	}
	if cfg.ScanType <= 0 || cfg.ScanType > 3 {
		cfg.ScanType = 2
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		jar, _ := cookiejar.New(nil)
		tr := &http.Transport{}
		if !cfg.VerifySSL {
			tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
		httpClient = &http.Client{Timeout: timeout, Jar: jar, Transport: tr}
	}
	mode, explicit := resolveConnectionMode(cfg.BaseURL, cfg.Mode)
	return &Client{
		client:       httpClient,
		cfg:          cfg,
		clientID:     uuid.NewString() + "-WEB",
		deviceID:     "moviepilot-ugreen-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
		explicitMode: explicit,
		mode:         mode,
	}, nil
}

func resolveConnectionMode(baseURL, configuredMode string) (mode string, explicit bool) {
	switch strings.ToLower(strings.TrimSpace(configuredMode)) {
	case ModeMediaService, "media-server", "media_server", "emby":
		return ModeMediaService, true
	case ModeInternal, "ugreen":
		return ModeInternal, true
	}
	parsed, err := url.Parse(baseURL)
	if err == nil && parsed.Port() == MediaServicePort {
		return ModeMediaService, false
	}
	return ModeInternal, false
}

func formatTLSError(err error, verifySSL bool) error {
	if err == nil {
		return nil
	}
	if !verifySSL {
		return err
	}
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostErr x509.HostnameError
	var recordErr tls.RecordHeaderError
	msg := err.Error()
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) || errors.As(err, &recordErr) ||
		strings.Contains(msg, "x509:") || strings.Contains(msg, "CERTIFICATE_VERIFY_FAILED") || strings.Contains(msg, "tls:") {
		return fmt.Errorf("%w（如使用自签名 HTTPS 证书，请关闭「校验 SSL 证书」）", err)
	}
	return err
}

// ConnectionMode 返回当前生效的连接模式（internal 或 media_service）。
func (c *Client) ConnectionMode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// CloseIdleConnections 释放空闲连接。
func (c *Client) CloseIdleConnections() {
	if c != nil && c.client != nil {
		c.client.CloseIdleConnections()
	}
}

// PlayURL 返回绿联网页根地址（V3 ff84dcdfe：UGOS Pro 不提供 Emby Web 深链，统一回落 NAS 根地址避免 404）。
func (c *Client) PlayURL(itemID string) string {
	if c == nil || strings.TrimSpace(itemID) == "" {
		return ""
	}
	host := c.cfg.PlayHost
	if host == "" {
		host = c.cfg.BaseURL
	}
	return strings.TrimRight(host, "/") + "/"
}

// Login 执行绿联二阶段 RSA 登录并建立 AES-GCM 会话通道。
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	if c.mode == ModeMediaService {
		statusCode, err := c.loginMediaServiceLocked(ctx)
		if err == nil {
			return nil
		}
		// 仅在自动模式（9443 端口未显式锁定模式）且收到 401/403/404 时回退绿联内部接口；
		// 显式指定 media_service 或发生 TLS/网络异常（statusCode == 0）时直接把错误报出来。
		if c.explicitMode || (statusCode != http.StatusUnauthorized && statusCode != http.StatusForbidden && statusCode != http.StatusNotFound) {
			return err
		}
		c.mode = ModeInternal
		if internalErr := c.loginInternalLocked(ctx); internalErr != nil {
			c.mode = ModeMediaService
			return internalErr
		}
		return nil
	}
	return c.loginInternalLocked(ctx)
}

func (c *Client) mediaServiceAuthHeader(token string) string {
	header := fmt.Sprintf(`MediaBrowser Client="MoviePilot", Device="go-http", DeviceId="%s", Version="1.0.0"`, c.deviceID)
	if strings.TrimSpace(token) != "" {
		header += fmt.Sprintf(`, Token="%s"`, token)
	}
	return header
}

func (c *Client) loginMediaServiceLocked(ctx context.Context) (int, error) {
	body, _ := json.Marshal(map[string]string{
		"Username": c.cfg.Username,
		"Pw":       c.cfg.Password,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/emby/Users/AuthenticateByName", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-Emby-Authorization", c.mediaServiceAuthHeader(""))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("绿联媒体库服务连接失败: %w", formatTLSError(err, c.cfg.VerifySSL))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("绿联媒体库服务认证失败: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, err
	}
	var payload struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			ID string `json:"Id"`
		} `json:"User"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return resp.StatusCode, err
	}
	if strings.TrimSpace(payload.AccessToken) == "" || strings.TrimSpace(payload.User.ID) == "" {
		return resp.StatusCode, errors.New("绿联媒体库服务认证未返回有效会话")
	}
	c.token = strings.TrimSpace(payload.AccessToken)
	c.mediaUserID = strings.TrimSpace(payload.User.ID)
	return resp.StatusCode, nil
}

func (c *Client) loginInternalLocked(ctx context.Context) error {
	// Step 1: POST /ugreen/v1/verify/check 获取 RSA 登录公钥
	checkBody, _ := json.Marshal(map[string]any{"username": c.cfg.Username})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/ugreen/v1/verify/check", bytes.NewReader(checkBody))
	if err != nil {
		return err
	}
	c.setCommonHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("绿联获取登录公钥失败: %w", formatTLSError(err, c.cfg.VerifySSL))
	}
	defer resp.Body.Close()
	rawCheck, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	var checkMap map[string]any
	if err := json.Unmarshal(rawCheck, &checkMap); err != nil {
		return err
	}
	if codeOf(checkMap) != 200 {
		return fmt.Errorf("绿联获取登录公钥失败: %v", checkMap["msg"])
	}
	rsaToken := extractRSAToken(checkMap, resp.Header)
	loginPubPEM := decodeMaybeBase64PublicKey(rsaToken)
	if loginPubPEM == "" {
		return errors.New("绿联获取登录公钥失败：公钥为空")
	}
	loginCrypto, err := NewCrypto(loginPubPEM, "", c.clientID, defaultClientVer, defaultUGAgent, defaultLanguage)
	if err != nil {
		return err
	}
	encPassword, err := loginCrypto.RSAEncryptLong(c.cfg.Password)
	if err != nil {
		return err
	}

	// Step 2: POST /ugreen/v1/verify/login
	loginBody, _ := json.Marshal(map[string]any{
		"username":  c.cfg.Username,
		"password":  encPassword,
		"keepalive": true,
		"otp":       true,
		"is_simple": true,
	})
	req2, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/ugreen/v1/verify/login", bytes.NewReader(loginBody))
	if err != nil {
		return err
	}
	c.setCommonHeaders(req2)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := c.client.Do(req2)
	if err != nil {
		return fmt.Errorf("绿联登录请求失败: %w", formatTLSError(err, c.cfg.VerifySSL))
	}
	defer resp2.Body.Close()
	rawLogin, err := io.ReadAll(io.LimitReader(resp2.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	var loginMap map[string]any
	if err := json.Unmarshal(rawLogin, &loginMap); err != nil {
		return err
	}
	if codeOf(loginMap) != 200 {
		return fmt.Errorf("绿联登录失败: %v", loginMap["msg"])
	}
	dataMap, _ := loginMap["data"].(map[string]any)
	token := firstNonEmptyString(dataMap, "token", "token_id", "tokenId")
	if token == "" {
		return errors.New("绿联登录未返回 token")
	}
	sessionPub := decodeMaybeBase64PublicKey(firstNonEmptyString(dataMap, "public_key", "publicKey"))
	if sessionPub == "" {
		sessionPub = loginPubPEM
	}
	sessCrypto, err := NewCrypto(sessionPub, token, c.clientID, defaultClientVer, defaultUGAgent, defaultLanguage)
	if err != nil {
		return err
	}
	c.token = token
	c.crypto = sessCrypto
	return nil
}

func (c *Client) ensureLoggedIn(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mode == ModeMediaService {
		if c.token != "" && c.mediaUserID != "" {
			return nil
		}
		return c.loginLocked(ctx)
	}
	if c.token != "" && c.crypto != nil {
		return nil
	}
	return c.loginLocked(ctx)
}

// Request 通过绿联 AES-GCM + RSA 加密通道调用任意业务接口并自动解密响应，会话过期时自动重登并重试一次。
func (c *Client) Request(ctx context.Context, method, apiPath string, params map[string]any, body any) (int, any, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.ensureLoggedIn(ctx); err != nil {
			return -1, nil, err
		}
		httpStatus, code, data, err := c.requestOnce(ctx, method, apiPath, params, body)
		if err != nil {
			return -1, nil, err
		}
		if attempt == 0 && (httpStatus == http.StatusUnauthorized || code == http.StatusUnauthorized || code == 100401) {
			c.invalidateSession()
			continue
		}
		return code, data, nil
	}
	return -1, nil, errors.New("绿联会话已过期且重新登录失败")
}

func (c *Client) invalidateSession() {
	c.mu.Lock()
	c.token = ""
	c.mediaUserID = ""
	c.crypto = nil
	c.mu.Unlock()
}

func (c *Client) requestOnce(ctx context.Context, method, apiPath string, params map[string]any, body any) (int, int, any, error) {
	c.mu.Lock()
	cr := c.crypto
	c.mu.Unlock()
	if cr == nil {
		return 0, -1, nil, errors.New("绿联加密会话未初始化")
	}

	aesKey, err := GenerateAESKey()
	if err != nil {
		return 0, -1, nil, err
	}
	plainQuery := EncodeQuery(params)
	encQuery, err := AESGCMEncrypt(plainQuery, aesKey)
	if err != nil {
		return 0, -1, nil, err
	}
	cleanPath := "/" + strings.TrimLeft(apiPath, "/")
	fullURL := c.cfg.BaseURL + "/ugreen/" + strings.TrimLeft(cleanPath, "/") + "?encrypt_query=" + url.QueryEscape(encQuery)

	var reader io.Reader
	if body != nil {
		encBody, encErr := EncryptBody(body, aesKey)
		if encErr != nil {
			return 0, -1, nil, encErr
		}
		raw, _ := json.Marshal(encBody)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return 0, -1, nil, err
	}
	headers, err := cr.BuildHeaders(aesKey)
	if err != nil {
		return 0, -1, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, -1, nil, formatTLSError(err, c.cfg.VerifySSL)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, -1, nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return resp.StatusCode, http.StatusUnauthorized, nil, nil
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return resp.StatusCode, -1, nil, err
	}
	if encResp, ok := envelope["encrypt_resp_body"].(string); ok && strings.TrimSpace(encResp) != "" {
		plain, decErr := AESGCMDecrypt(encResp, aesKey)
		if decErr != nil {
			return resp.StatusCode, -1, nil, decErr
		}
		var decrypted map[string]any
		if json.Unmarshal([]byte(plain), &decrypted) == nil {
			envelope = decrypted
		}
	}
	return resp.StatusCode, codeOf(envelope), envelope["data"], nil
}

// ListLibraries 获取绿联全部媒体库集合（内部接口 `v1/video/media_lib/get_all` 或 9443 媒体库服务 `/emby/Library/VirtualFolders`）。
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	if c.ConnectionMode() == ModeMediaService {
		return c.listMediaServiceLibraries(ctx)
	}
	code, data, err := c.Request(ctx, http.MethodGet, "v1/video/media_lib/get_all", map[string]any{
		"mediaLib_get_all_req_type": 2,
		"language":                  defaultLanguage,
	}, nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("ugreen list libraries code=%d", code)
	}
	var rawList []any
	switch typed := data.(type) {
	case []any:
		rawList = typed
	case map[string]any:
		for _, k := range []string{"list", "media_lib_list", "media_libs", "data"} {
			if arr, ok := typed[k].([]any); ok {
				rawList = arr
				break
			}
		}
	}
	libs := make([]Library, 0, len(rawList))
	for _, elem := range rawList {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		id := firstNonEmptyString(m, "media_lib_set_id", "id", "mediaLibSetId")
		name := firstNonEmptyString(m, "media_lib_set_name", "name", "title")
		if id != "" {
			libs = append(libs, Library{ID: id, Name: name, Paths: extractLibraryPaths(m)})
		}
	}
	return libs, nil
}

func extractLibraryPaths(m map[string]any) []string {
	var paths []string
	for _, key := range []string{"dir_list", "paths", "locations", "folder_list", "directory_list"} {
		arr, ok := m[key].([]any)
		if !ok {
			continue
		}
		for _, entry := range arr {
			switch typed := entry.(type) {
			case string:
				if p := strings.TrimSpace(typed); p != "" {
					paths = append(paths, p)
				}
			case map[string]any:
				if p := firstNonEmptyString(typed, "path", "dir", "folder_path", "dir_path"); p != "" {
					paths = append(paths, p)
				}
			}
		}
	}
	return paths
}

func (c *Client) listMediaServiceLibraries(ctx context.Context) ([]Library, error) {
	raw, err := c.mediaServiceRequest(ctx, http.MethodGet, "/emby/Library/VirtualFolders", nil)
	if err != nil {
		return nil, err
	}
	var folders []struct {
		ItemID    string   `json:"ItemId"`
		Name      string   `json:"Name"`
		Locations []string `json:"Locations"`
	}
	if err := json.Unmarshal(raw, &folders); err != nil {
		return nil, err
	}
	libs := make([]Library, 0, len(folders))
	for _, f := range folders {
		if strings.TrimSpace(f.ItemID) == "" {
			continue
		}
		libs = append(libs, Library{
			ID:    strings.TrimSpace(f.ItemID),
			Name:  strings.TrimSpace(f.Name),
			Paths: append([]string(nil), f.Locations...),
		})
	}
	return libs, nil
}

func (c *Client) mediaServiceRequest(ctx context.Context, method, apiPath string, body any) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.ensureLoggedIn(ctx); err != nil {
			return nil, err
		}
		statusCode, raw, err := c.mediaServiceRequestOnce(ctx, method, apiPath, body)
		if err != nil {
			return nil, err
		}
		if attempt == 0 && (statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden) {
			c.invalidateSession()
			continue
		}
		if statusCode < 200 || statusCode >= 300 {
			return nil, fmt.Errorf("绿联媒体库接口失败: HTTP %d", statusCode)
		}
		return raw, nil
	}
	return nil, errors.New("绿联媒体库会话已过期且重新登录失败")
}

func (c *Client) mediaServiceRequestOnce(ctx context.Context, method, apiPath string, body any) (int, []byte, error) {
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	fullURL := c.cfg.BaseURL + apiPath
	if token != "" {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + "api_key=" + url.QueryEscape(token)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Emby-Authorization", c.mediaServiceAuthHeader(token))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, formatTLSError(err, c.cfg.VerifySSL)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

// Search 按关键词搜索绿联媒体（自动适配内部加密通道与 9443 媒体库服务）。
func (c *Client) Search(ctx context.Context, keyword string) ([]MediaItem, error) {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return nil, err
	}
	if c.ConnectionMode() == ModeMediaService {
		return c.searchMediaService(ctx, keyword)
	}
	code, data, err := c.Request(ctx, http.MethodGet, "v1/video/search", map[string]any{
		"language":    defaultLanguage,
		"search_type": 1,
		"offset":      0,
		"limit":       50,
		"keyword":     keyword,
	}, nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("ugreen search code=%d", code)
	}
	m, _ := data.(map[string]any)
	return extractUgreenMediaItems(m), nil
}

func (c *Client) searchMediaService(ctx context.Context, keyword string) ([]MediaItem, error) {
	c.mu.Lock()
	userID := c.mediaUserID
	c.mu.Unlock()
	if strings.TrimSpace(userID) == "" {
		return nil, errors.New("绿联媒体库服务缺少用户标识")
	}
	params := url.Values{}
	params.Set("SearchTerm", strings.TrimSpace(keyword))
	params.Set("Recursive", "true")
	params.Set("IncludeItemTypes", "Movie,Series")
	params.Set("Fields", "Path,ProviderIds,OriginalTitle,ProductionYear")
	params.Set("Limit", "50")
	apiPath := "/emby/Users/" + url.PathEscape(userID) + "/Items?" + params.Encode()
	raw, err := c.mediaServiceRequest(ctx, http.MethodGet, apiPath, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			ID             string            `json:"Id"`
			Name           string            `json:"Name"`
			OriginalTitle  string            `json:"OriginalTitle"`
			Type           string            `json:"Type"`
			ProductionYear int               `json:"ProductionYear"`
			Path           string            `json:"Path"`
			ProviderIds    map[string]string `json:"ProviderIds"`
		} `json:"Items"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := make([]MediaItem, 0, len(payload.Items))
	for _, item := range payload.Items {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		mt := "movie"
		if strings.EqualFold(item.Type, "Series") || strings.EqualFold(item.Type, "Episode") {
			mt = "tv"
		}
		var tmdbID int64
		for k, v := range item.ProviderIds {
			if strings.EqualFold(k, "Tmdb") {
				tmdbID, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				break
			}
		}
		year := ""
		if item.ProductionYear > 0 {
			year = strconv.Itoa(item.ProductionYear)
		}
		out = append(out, MediaItem{
			ID:            strings.TrimSpace(item.ID),
			Title:         strings.TrimSpace(item.Name),
			OriginalTitle: strings.TrimSpace(item.OriginalTitle),
			MediaType:     mt,
			Year:          year,
			TMDBID:        tmdbID,
			Path:          strings.TrimSpace(item.Path),
		})
	}
	return out, nil
}

// ScanLibrary 触发指定媒体库扫描（内部接口 `v1/video/media_lib/scan` 或 9443 媒体库服务 `/emby/Items/{id}/Refresh`）。
func (c *Client) ScanLibrary(ctx context.Context, libID string) error {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return err
	}
	if c.ConnectionMode() == ModeMediaService {
		_, err := c.mediaServiceRequest(ctx, http.MethodPost, "/emby/Items/"+url.PathEscape(strings.TrimSpace(libID))+"/Refresh?Recursive=true", nil)
		return err
	}
	code, _, err := c.Request(ctx, http.MethodGet, "v1/video/media_lib/scan", map[string]any{
		"op_type":             2,
		"media_lib_set_id":    libID,
		"media_lib_scan_type": c.cfg.ScanType,
	}, nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("ugreen scan code=%d", code)
	}
	return nil
}

// RefreshPaths 按整理后的路径定位所属绿联媒体库并逐个扫描；未命中任一媒体库时回落为全库扫描。
func (c *Client) RefreshPaths(ctx context.Context, paths []string) error {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		if norm := normalizeUgreenPath(p); norm != "" {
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
				normDir := normalizeUgreenPath(dir)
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
		if err := c.ScanLibrary(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func normalizeUgreenPath(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

// RefreshAll 扫描绿联所有媒体库。
func (c *Client) RefreshAll(ctx context.Context) error {
	if err := c.ensureLoggedIn(ctx); err != nil {
		return err
	}
	if c.ConnectionMode() == ModeMediaService {
		_, err := c.mediaServiceRequest(ctx, http.MethodPost, "/emby/Library/Refresh", nil)
		return err
	}
	libs, err := c.ListLibraries(ctx)
	if err != nil {
		return err
	}
	for _, lib := range libs {
		if err := c.ScanLibrary(ctx, lib.ID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) setCommonHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Client-Id", c.clientID)
	req.Header.Set("Client-Version", defaultClientVer)
	req.Header.Set("UG-Agent", defaultUGAgent)
	req.Header.Set("UG-Client-Id", c.clientID)
	req.Header.Set("X-Specify-Language", defaultLanguage)
}

func extractRSAToken(body map[string]any, headers http.Header) string {
	for _, k := range []string{"X-Rsa-Token", "x-rsa-token"} {
		if v := strings.TrimSpace(headers.Get(k)); v != "" {
			return v
		}
	}
	if v := firstNonEmptyString(body, "xRsaToken", "x-rsa-token"); v != "" {
		return v
	}
	if data, ok := body["data"].(map[string]any); ok {
		return firstNonEmptyString(data, "xRsaToken", "x-rsa-token")
	}
	return ""
}

func extractUgreenMediaItems(m map[string]any) []MediaItem {
	if m == nil {
		return nil
	}
	var out []MediaItem
	for _, key := range []string{"list", "movies", "tvs", "video_list", "items"} {
		arr, ok := m[key].([]any)
		if !ok {
			continue
		}
		for _, elem := range arr {
			item, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			id := firstNonEmptyString(item, "ug_video_info_id", "id")
			title := firstNonEmptyString(item, "video_name", "name", "title")
			if id == "" && title == "" {
				continue
			}
			mtype := "movie"
			if key == "tvs" || strings.EqualFold(firstNonEmptyString(item, "type"), "tv") {
				mtype = "tv"
			}
			var tmdbID int64
			if raw := firstNonEmptyString(item, "tmdb_id", "tmdbid"); raw != "" {
				tmdbID, _ = strconv.ParseInt(raw, 10, 64)
			}
			out = append(out, MediaItem{
				ID:            id,
				Title:         title,
				OriginalTitle: firstNonEmptyString(item, "original_title", "origin_name"),
				MediaType:     mtype,
				Year:          firstNonEmptyString(item, "year", "release_year"),
				TMDBID:        tmdbID,
				MediaLibSetID: firstNonEmptyString(item, "media_lib_set_id"),
				Path:          firstNonEmptyString(item, "path", "file_path"),
			})
		}
	}
	return out
}

func codeOf(m map[string]any) int {
	if m == nil {
		return -1
	}
	switch v := m["code"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil {
			return n
		}
	}
	return -1
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if raw, exists := m[k]; exists && raw != nil {
			s := strings.TrimSpace(fmt.Sprint(raw))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}
