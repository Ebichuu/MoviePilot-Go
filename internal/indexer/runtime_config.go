package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// V2 索引器运行期环境配置键。
const (
	EnvFlareSolverrURL = "FLARESOLVERR_URL"
	EnvNoCacheSiteKey  = "NO_CACHE_SITE_KEY"
)

var (
	indexerRuntimeMu sync.RWMutex
	flareSolverrURL  string
	noCacheSiteKeys  = map[string]struct{}{"m-team": {}}
)

// SetFlareSolverrURL 热更新 Cloudflare 绕过服务地址（FLARESOLVERR_URL）。
func SetFlareSolverrURL(rawURL string) {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	indexerRuntimeMu.Lock()
	flareSolverrURL = trimmed
	indexerRuntimeMu.Unlock()
}

// FlareSolverrURL 返回当前配置的 FlareSolverr 地址。
func FlareSolverrURL() string {
	indexerRuntimeMu.RLock()
	defer indexerRuntimeMu.RUnlock()
	return flareSolverrURL
}

// SetNoCacheSiteKeys 热更新不缓存种子结果的站点关键词集合（NO_CACHE_SITE_KEY）。
func SetNoCacheSiteKeys(raw string) {
	next := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if k := strings.ToLower(strings.TrimSpace(part)); k != "" {
			next[k] = struct{}{}
		}
	}
	indexerRuntimeMu.Lock()
	noCacheSiteKeys = next
	indexerRuntimeMu.Unlock()
}

// IsNoCacheSite 判断站点名称或域名是否命中 NO_CACHE_SITE_KEY。
func IsNoCacheSite(siteKey string) bool {
	needle := strings.ToLower(strings.TrimSpace(siteKey))
	if needle == "" {
		return false
	}
	indexerRuntimeMu.RLock()
	defer indexerRuntimeMu.RUnlock()
	for k := range noCacheSiteKeys {
		if strings.Contains(needle, k) {
			return true
		}
	}
	return false
}

// isCloudflareChallenge 判断响应是否为 Cloudflare 盾拦截页（403/503 + CF 特征）。
func isCloudflareChallenge(statusCode int, headers http.Header, body []byte) bool {
	if statusCode != http.StatusForbidden && statusCode != http.StatusServiceUnavailable {
		return false
	}
	if strings.EqualFold(headers.Get("cf-mitigated"), "challenge") {
		return true
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "__cf_chl") ||
		strings.Contains(lower, "just a moment...") ||
		strings.Contains(lower, "cf-browser-verification") ||
		strings.Contains(lower, "challenge-platform")
}

// solveWithFlareSolverr 通过 FLARESOLVERR_URL 的 `/v1` 接口代发 GET 请求以穿透 Cloudflare 盾。
func solveWithFlareSolverr(ctx context.Context, targetURL string, cookie string) (int, []byte, error) {
	endpoint := FlareSolverrURL()
	if endpoint == "" {
		return 0, nil, errors.New("未配置 FLARESOLVERR_URL")
	}
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	payload := map[string]any{
		"cmd":        "request.get",
		"url":        targetURL,
		"maxTimeout": 60000,
	}
	if strings.TrimSpace(cookie) != "" {
		var cookies []map[string]string
		for _, pair := range strings.Split(cookie, ";") {
			parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
			if len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
				cookies = append(cookies, map[string]string{
					"name":  strings.TrimSpace(parts[0]),
					"value": strings.TrimSpace(parts[1]),
				})
			}
		}
		if len(cookies) > 0 {
			payload["cookies"] = cookies
		}
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	client := &http.Client{Timeout: 65 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("请求 FlareSolverr 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, nil, err
	}
	var parsed struct {
		Status   string `json:"status"`
		Message  string `json:"message"`
		Solution struct {
			Status   int    `json:"status"`
			Response string `json:"response"`
		} `json:"solution"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return 0, nil, fmt.Errorf("解析 FlareSolverr 响应失败: %w", err)
	}
	if !strings.EqualFold(parsed.Status, "ok") {
		return 0, nil, fmt.Errorf("FlareSolverr 返回失败: %s", parsed.Message)
	}
	status := parsed.Solution.Status
	if status == 0 {
		status = http.StatusOK
	}
	return status, []byte(parsed.Solution.Response), nil
}
