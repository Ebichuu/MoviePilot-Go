package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

// testDownloaderClient 对应 `POST /api/v1/download/clients/test`：保存前实时测试下载器连通性。
func (d Dependencies) testDownloaderClient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type     string `json:"type"`
		Host     string `json:"host"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写下载器地址"})
		return
	}
	latency, err := probeHTTPOrTCP(r.Context(), host)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: "连接下载器失败：" + err.Error(),
			Data:    map[string]any{"latency_ms": latency.Milliseconds()},
		})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: fmt.Sprintf("下载器连接正常（%d ms）", latency.Milliseconds()),
		Data:    map[string]any{"latency_ms": latency.Milliseconds()},
	})
}

// testMediaServerClient 对应 `POST /api/v1/mediaserver/clients/test`：保存前测试 Emby/Jellyfin/Plex 连通性。
func (d Dependencies) testMediaServerClient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type   string `json:"type"`
		Host   string `json:"host"`
		APIKey string `json:"apikey"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写媒体服务器地址"})
		return
	}
	latency, err := probeHTTPOrTCP(r.Context(), host)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: "连接媒体服务器失败：" + err.Error(),
			Data:    map[string]any{"latency_ms": latency.Milliseconds()},
		})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: fmt.Sprintf("媒体服务器连接正常（%d ms）", latency.Milliseconds()),
		Data:    map[string]any{"latency_ms": latency.Milliseconds()},
	})
}

// testStorageConfig 对应 `POST /api/v1/storage/test/{name}`：测试本地、115、阿里云盘、SMB、Alist、rclone 连通性。
func (d Dependencies) testStorageConfig(w http.ResponseWriter, r *http.Request) {
	name := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "name")))
	var req struct {
		Type string `json:"type"`
		Host string `json:"host"`
		Port int    `json:"port"`
		Path string `json:"path"`
		URL  string `json:"url"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	started := time.Now()

	switch name {
	case "local":
		p := strings.TrimSpace(req.Path)
		if p == "" {
			p = "."
		}
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "本地目录不存在或不可访问"})
			return
		}
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: "本地目录可访问",
			Data:    map[string]any{"latency_ms": time.Since(started).Milliseconds()},
		})
	case "smb":
		host := strings.TrimSpace(req.Host)
		if host == "" {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写 SMB 主机地址"})
			return
		}
		port := req.Port
		if port <= 0 {
			port = 445
		}
		dialer := net.Dialer{Timeout: 5 * time.Second}
		conn, err := dialer.DialContext(r.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "SMB 连接失败：" + err.Error()})
			return
		}
		_ = conn.Close()
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: fmt.Sprintf("SMB 端口连通正常（%d ms）", time.Since(started).Milliseconds()),
			Data:    map[string]any{"latency_ms": time.Since(started).Milliseconds()},
		})
	case "alist", "rclone":
		target := strings.TrimSpace(req.URL)
		if target == "" {
			target = strings.TrimSpace(req.Host)
		}
		if target == "" {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写服务地址"})
			return
		}
		latency, err := probeHTTPOrTCP(r.Context(), target)
		if err != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "连接失败：" + err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: fmt.Sprintf("服务连接正常（%d ms）", latency.Milliseconds()),
			Data:    map[string]any{"latency_ms": latency.Milliseconds()},
		})
	default:
		if d.Storage != nil {
			if _, err := d.Storage.Usage(r.Context(), name); err == nil {
				writeJSON(w, http.StatusOK, Response{
					Success: true,
					Message: "存储源鉴权有效",
					Data:    map[string]any{"latency_ms": time.Since(started).Milliseconds()},
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储源尚未完成授权或配置"})
	}
}

// listRcloneRemotes 对应 `GET /api/v1/storage/rclone/remotes`：列出 rclone 已配置的远程名称。
func (d Dependencies) listRcloneRemotes(w http.ResponseWriter, r *http.Request) {
	remotes := []string{}
	if fs := strings.TrimSpace(d.Config.StorageRcloneFS); fs != "" {
		remotes = append(remotes, strings.TrimSuffix(fs, ":"))
	}
	writeJSON(w, http.StatusOK, map[string]any{"remotes": remotes})
}

// testTelegramNotification 对应 `POST /api/v1/notification/test`：发送 Telegram 测试消息（按定稿仅支持 Telegram）。
func (d Dependencies) testTelegramNotification(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BotToken string `json:"bot_token"`
		ChatID   string `json:"chat_id"`
		APIURL   string `json:"api_url"`
		Message  string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	token := strings.TrimSpace(req.BotToken)
	chatID := strings.TrimSpace(req.ChatID)
	if token == "" || chatID == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请填写 Telegram Bot Token 和 Chat ID"})
		return
	}
	apiBase := strings.TrimRight(strings.TrimSpace(req.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://api.telegram.org"
	}
	text := strings.TrimSpace(req.Message)
	if text == "" {
		text = "MoviePilot-Go Telegram 通知测试消息"
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", apiBase, token)
	payload, _ := json.Marshal(map[string]string{
		"chat_id": chatID,
		"text":    text,
	})
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "构造请求失败"})
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "Telegram 发送失败：" + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: fmt.Sprintf("Telegram 接口返回 HTTP %d", resp.StatusCode)})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Message: "已发送 Telegram 测试消息"})
}

func probeHTTPOrTCP(ctx context.Context, rawHost string) (time.Duration, error) {
	started := time.Now()
	target := strings.TrimSpace(rawHost)
	if !strings.Contains(target, "://") {
		target = "http://" + target
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return 0, fmt.Errorf("地址格式无效")
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return time.Since(started), err
	}
	_ = conn.Close()
	return time.Since(started), nil
}

// ruleTestBatch 对应 `POST /api/v1/system/ruletest/batch`：批量试算候选资源，输出淘汰原因与优先级得分。
func (d Dependencies) ruleTestBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RuleString  string   `json:"rule_string"`
		Include     string   `json:"include"`
		Exclude     string   `json:"exclude"`
		MinSeeders  int      `json:"min_seeders"`
		MinSizeGB   float64  `json:"min_size_gb"`
		MaxSizeGB   float64  `json:"max_size_gb"`
		Resolutions []string `json:"resolutions"`
		Candidates  []struct {
			Title     string `json:"title"`
			Site      string `json:"site"`
			SizeBytes int64  `json:"size_bytes"`
			Episodes  int    `json:"episodes"`
			Seeders   int    `json:"seeders"`
			Promo     string `json:"promo"`
		} `json:"candidates"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}

	var incRe, excRe *regexp.Regexp
	if strings.TrimSpace(req.Include) != "" {
		incRe, _ = regexp.Compile("(?i)" + strings.TrimSpace(req.Include))
	}
	if strings.TrimSpace(req.Exclude) != "" {
		excRe, _ = regexp.Compile("(?i)" + strings.TrimSpace(req.Exclude))
	}

	resSet := map[string]bool{}
	for _, rs := range req.Resolutions {
		if trimmed := strings.ToLower(strings.TrimSpace(rs)); trimmed != "" {
			resSet[trimmed] = true
		}
	}

	results := make([]map[string]any, 0, len(req.Candidates))
	for _, cand := range req.Candidates {
		parsed := media.Parse(cand.Title, media.Options{})
		matched := true
		reasons := make([]string, 0)
		score := 50

		if excRe != nil && excRe.MatchString(cand.Title) {
			matched = false
			reasons = append(reasons, "命中排除词")
		}
		if incRe != nil && !incRe.MatchString(cand.Title) {
			matched = false
			reasons = append(reasons, "未命中包含词")
		}
		if req.MinSeeders > 0 && cand.Seeders < req.MinSeeders {
			matched = false
			reasons = append(reasons, fmt.Sprintf("做种数 %d 低于下限 %d", cand.Seeders, req.MinSeeders))
		}
		if cand.SizeBytes > 0 {
			sizeGB := float64(cand.SizeBytes) / (1024 * 1024 * 1024)
			if cand.Episodes > 1 {
				sizeGB /= float64(cand.Episodes)
			}
			if req.MinSizeGB > 0 && sizeGB < req.MinSizeGB {
				matched = false
				reasons = append(reasons, fmt.Sprintf("体积 %.2f GB 低于下限", sizeGB))
			}
			if req.MaxSizeGB > 0 && sizeGB > req.MaxSizeGB {
				matched = false
				reasons = append(reasons, fmt.Sprintf("体积 %.2f GB 超出上限", sizeGB))
			}
		}
		if len(resSet) > 0 {
			gotRes := strings.ToLower(strings.TrimSpace(parsed.Resolution))
			if gotRes == "" || !resSet[gotRes] {
				matched = false
				reasons = append(reasons, fmt.Sprintf("清晰度 %s 不在允许列表", defaultNonEmpty(parsed.Resolution, "未知")))
			}
		}

		// 计算排序参考得分
		switch strings.ToLower(parsed.Resolution) {
		case "2160p", "4k":
			score += 30
		case "1080p":
			score += 20
		case "720p":
			score += 10
		}
		if strings.Contains(strings.ToLower(cand.Promo), "free") || strings.Contains(cand.Promo, "免费") {
			score += 12
		}
		if cand.Seeders >= 20 {
			score += 8
		}
		if !matched {
			score = 0
		}

		results = append(results, map[string]any{
			"title":      cand.Title,
			"site":       cand.Site,
			"matched":    matched,
			"reason":     strings.Join(reasons, "；"),
			"score":      score,
			"resolution": parsed.Resolution,
			"source":     parsed.ResourceType,
			"codec":      parsed.VideoEncode,
			"team":       parsed.ResourceTeam,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// mediaRecognizePreview 对应 `POST /api/v1/media/recognize/preview`：自定义识别词无副作用分步预览。
func (d Dependencies) mediaRecognizePreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title         string   `json:"title"`
		ReplaceWords  []string `json:"replace_words"`
		ExcludeWords  []string `json:"exclude_words"`
		EpisodeOffset int      `json:"episode_offset"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	current := strings.TrimSpace(req.Title)
	steps := make([]map[string]any, 0)

	for _, rule := range req.ExcludeWords {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if re, err := regexp.Compile("(?i)" + rule); err == nil && re.MatchString(current) {
			next := strings.TrimSpace(re.ReplaceAllString(current, ""))
			steps = append(steps, map[string]any{
				"kind":   "屏蔽词",
				"rule":   rule,
				"before": current,
				"after":  next,
			})
			current = next
		}
	}
	for _, rule := range req.ReplaceWords {
		rule = strings.TrimSpace(rule)
		if !strings.Contains(rule, " => ") {
			continue
		}
		parts := strings.SplitN(rule, " => ", 2)
		if re, err := regexp.Compile("(?i)" + strings.TrimSpace(parts[0])); err == nil && re.MatchString(current) {
			next := strings.TrimSpace(re.ReplaceAllString(current, strings.TrimSpace(parts[1])))
			steps = append(steps, map[string]any{
				"kind":   "替换词",
				"rule":   rule,
				"before": current,
				"after":  next,
			})
			current = next
		}
	}

	parsed := media.Parse(current, media.Options{})
	beginEp := parsed.BeginEpisode
	if beginEp > 0 && req.EpisodeOffset != 0 {
		nextEp := beginEp + req.EpisodeOffset
		if nextEp < 1 {
			nextEp = 1
		}
		steps = append(steps, map[string]any{
			"kind":   "集数偏移",
			"rule":   fmt.Sprintf("%+d", req.EpisodeOffset),
			"before": fmt.Sprintf("E%02d", beginEp),
			"after":  fmt.Sprintf("E%02d", nextEp),
		})
		beginEp = nextEp
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"original": current,
		"steps":    steps,
		"parsed": map[string]any{
			"name":       parsed.Name(),
			"year":       parsed.Year,
			"type":       string(parsed.Type),
			"season":     parsed.BeginSeason,
			"episode":    beginEp,
			"resolution": parsed.Resolution,
			"source":     parsed.ResourceType,
			"codec":      parsed.VideoEncode,
		},
	})
}

// storageListEnriched 对应 `POST /api/v1/storage/list_enriched`：文件管理增强列表（分页、搜索、识别预览、NFO 刮削标记）。
func (d Dependencies) storageListEnriched(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Storage string `json:"storage"`
		Path    string `json:"path"`
		Keyword string `json:"keyword"`
		Page    int    `json:"page"`
		Count   int    `json:"count"`
		Sort    string `json:"sort"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	storageName := strings.TrimSpace(req.Storage)
	if storageName == "" {
		storageName = "local"
	}
	if req.Page < 1 {
		req.Page = 1
	}
	if req.Count < 1 || req.Count > 200 {
		req.Count = 50
	}

	var items []storage.Item
	if d.Storage != nil {
		list, err := d.Storage.List(r.Context(), storageName, strings.TrimSpace(req.Path), req.Sort, "")
		if err == nil {
			items = list
		}
	}

	// 建立同目录 .nfo 存在集合
	nfoBasenames := map[string]bool{}
	for _, it := range items {
		if strings.EqualFold(it.Extension, "nfo") || strings.HasSuffix(strings.ToLower(it.Name), ".nfo") {
			base := strings.TrimSuffix(it.Name, filepath.Ext(it.Name))
			nfoBasenames[strings.ToLower(base)] = true
		}
	}

	kw := strings.ToLower(strings.TrimSpace(req.Keyword))
	enriched := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if kw != "" && !strings.Contains(strings.ToLower(it.Name), kw) {
			continue
		}
		var sz int64
		if it.Size != nil {
			sz = *it.Size
		}
		var mt float64
		if it.ModifyTime != nil {
			mt = *it.ModifyTime
		}
		row := map[string]any{
			"storage":     storageName,
			"type":        it.Type,
			"name":        it.Name,
			"path":        it.Path,
			"extension":   it.Extension,
			"size":        sz,
			"modify_time": mt,
		}
		if it.Type != "dir" {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(it.Name), "."))
			isMedia := !strings.HasPrefix(it.Name, ".") && isRecognizableMediaExt(ext)
			base := strings.ToLower(strings.TrimSuffix(it.Name, filepath.Ext(it.Name)))
			row["has_nfo"] = isMedia && nfoBasenames[base]
			if isMedia {
				parsed := media.Parse(it.Name, media.Options{})
				row["recognized_title"] = parsed.Name()
				row["season_episode"] = parsed.Season() + parsed.Episode()
				row["resolution"] = parsed.Resolution
			}
		}
		enriched = append(enriched, row)
	}

	sort.Slice(enriched, func(i, j int) bool {
		di := enriched[i]["type"] == "dir"
		dj := enriched[j]["type"] == "dir"
		if di != dj {
			return di
		}
		switch req.Sort {
		case "size":
			return enriched[i]["size"].(int64) > enriched[j]["size"].(int64)
		case "time":
			return enriched[i]["modify_time"].(float64) > enriched[j]["modify_time"].(float64)
		default:
			return enriched[i]["name"].(string) < enriched[j]["name"].(string)
		}
	})

	total := len(enriched)
	start := (req.Page - 1) * req.Count
	if start > total {
		start = total
	}
	end := start + req.Count
	if end > total {
		end = total
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"storage": storageName,
		"path":    req.Path,
		"total":   total,
		"page":    req.Page,
		"count":   req.Count,
		"items":   enriched[start:end],
	})
}

func isRecognizableMediaExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case "mkv", "mp4", "avi", "ts", "m2ts", "mov", "wmv", "flv", "webm", "rmvb", "mpg", "mpeg", "vob", "iso", "strm", "bdmv", "m4v":
		return true
	default:
		return false
	}
}
