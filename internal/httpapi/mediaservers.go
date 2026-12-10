package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/mediaconfig"
)

const mediaServersReloadTimeout = 5 * time.Second

// MediaServerSettingStore 是 MediaServers 专用加密设置的最小持久化契约。
type MediaServerSettingStore interface {
	LoadMediaServers(context.Context) (mediaconfig.Snapshot, bool, error)
	SaveMediaServers(context.Context, []mediaconfig.Server) (mediaconfig.Snapshot, error)
}

type MediaServerClient struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type MediaServerClientSource interface {
	ListMediaServerClients(context.Context) []MediaServerClient
}

type MediaServerPlayback struct {
	URL        string `json:"url"`
	ItemID     string `json:"item_id"`
	ServerID   string `json:"server_id"`
	ServerType string `json:"server_type"`
}

type MediaServerPlaybackSource interface {
	PlayMediaServerItem(context.Context, string) (MediaServerPlayback, bool, error)
}

type MediaServerLibrary struct {
	Name       string   `json:"name"`
	Server     string   `json:"server"`
	Type       string   `json:"type,omitempty"`
	Collection string   `json:"collection_type,omitempty"`
	Locations  []string `json:"locations,omitempty"`
	ItemID     string   `json:"item_id,omitempty"`
	Hidden     bool     `json:"hidden,omitempty"`
	ID         string   `json:"id,omitempty"`
	ServerID   string   `json:"server_id,omitempty"`
	ServerType string   `json:"server_type,omitempty"`
	Path       []string `json:"path,omitempty"`
	Image      string   `json:"image,omitempty"`
	Link       string   `json:"link,omitempty"`
	ItemCount  *int     `json:"item_count,omitempty"`
}

type MediaServerPlayItem struct {
	ID                string   `json:"id,omitempty"`
	ItemID            string   `json:"item_id,omitempty"`
	ServerID          string   `json:"server_id,omitempty"`
	Title             string   `json:"title,omitempty"`
	Subtitle          string   `json:"subtitle,omitempty"`
	Type              string   `json:"type,omitempty"`
	Image             string   `json:"image,omitempty"`
	Link              string   `json:"link,omitempty"`
	URL               string   `json:"url,omitempty"`
	Percent           *float64 `json:"percent,omitempty"`
	BackdropImageTags []string `json:"BackdropImageTags,omitempty"`
	ServerType        string   `json:"server_type,omitempty"`
}

type MediaServerLibrarySource interface {
	ListMediaServerLibraries(context.Context, string, bool) ([]MediaServerLibrary, error)
	ListMediaServerLatest(context.Context, string, int) ([]MediaServerPlayItem, error)
	ListMediaServerPlaying(context.Context, string, int) ([]MediaServerPlayItem, error)
}

type LocalMediaExistsQuery struct {
	Title  string
	Year   string
	Type   string
	TMDBID int64
	Season *int
}

type LocalMediaIndexSource interface {
	FindLocalMediaServerItem(context.Context, LocalMediaExistsQuery) (string, bool, error)
}

type RemoteMediaInfo struct {
	Title        string        `json:"title"`
	Type         string        `json:"type"`
	Year         string        `json:"year"`
	TMDBID       int64         `json:"tmdb_id"`
	LegacyTMDBID int64         `json:"tmdbid,omitempty"`
	Season       *int          `json:"season"`
	Seasons      map[int][]int `json:"seasons,omitempty"`
	TotalEpisode int           `json:"total_episode"`
	Path         string        `json:"path"`
}

type RemoteMediaSource interface {
	ExistingEpisodes(context.Context, RemoteMediaInfo) (map[int][]int, error)
	MissingEpisodes(context.Context, RemoteMediaInfo) ([]map[string]any, error)
}

func (d Dependencies) mediaServerSettingStore() (MediaServerSettingStore, error) {
	if d.MediaServerSettings != nil {
		return d.MediaServerSettings, nil
	}
	if d.Store != nil {
		return d.Store, nil
	}
	return nil, errors.New("媒体服务器设置存储不可用")
}

func (d Dependencies) getMediaServersSetting(w http.ResponseWriter, r *http.Request) {
	store, err := d.mediaServerSettingStore()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取媒体服务器设置失败")
		return
	}
	snapshot, found, err := store.LoadMediaServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取媒体服务器设置失败")
		return
	}
	if !found {
		writeSuccess(w, map[string]any{"value": nil, "required": ""})
		return
	}
	redacted := mediaconfig.RedactSecrets(snapshot)
	writeSuccess(w, map[string]any{"value": redacted.Servers, "required": redacted.RequiredID})
}

func (d Dependencies) setMediaServersSetting(w http.ResponseWriter, r *http.Request) {
	incoming, err := readMediaServersRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeError(w, http.StatusBadRequest, "媒体服务器设置无效")
		return
	}
	incomingSnapshot, _, err := mediaconfig.Normalize(incoming)
	if err != nil {
		writeError(w, http.StatusBadRequest, "媒体服务器设置无效")
		return
	}
	incoming = incomingSnapshot.Servers
	store, err := d.mediaServerSettingStore()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存媒体服务器设置失败")
		return
	}
	existing, found, err := store.LoadMediaServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存媒体服务器设置失败")
		return
	}
	if found {
		incoming, err = mediaconfig.MergeSecrets(incoming, existing.Servers)
		if err != nil {
			writeError(w, http.StatusBadRequest, "媒体服务器设置无效")
			return
		}
	}
	if err := mediaconfig.Validate(incoming); err != nil {
		writeError(w, http.StatusBadRequest, "媒体服务器设置无效")
		return
	}
	saved, err := store.SaveMediaServers(r.Context(), incoming)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存媒体服务器设置失败")
		return
	}
	if d.ReloadMediaServers != nil {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), mediaServersReloadTimeout)
		reloadErr := d.ReloadMediaServers(reloadCtx)
		cancel()
		if reloadErr != nil {
			if d.Logger != nil {
				d.Logger.Warn("媒体服务器运行态重载失败", "error", reloadErr)
			}
			writeJSON(w, http.StatusServiceUnavailable, Response{
				Success: false,
				Message: "媒体服务器配置已持久化，但运行态重载失败，旧快照仍在使用，请稍后重试",
				Data:    map[string]any{"reload": false},
			})
			return
		}
	}
	redacted := mediaconfig.RedactSecrets(saved)
	writeSuccess(w, map[string]any{"value": redacted.Servers, "required": redacted.RequiredID})
}

func readMediaServersRequest(r *http.Request, maxBytes int64) ([]mediaconfig.Server, error) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	value, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil || int64(len(value)) > maxBytes {
		return nil, errors.New("读取媒体服务器设置请求失败")
	}
	return mediaconfig.Decode(sanitizeMediaServersRawJSON(value))
}

// sanitizeMediaServersRawJSON 兼容前端 VTextField(clearable/number) 在清空 sync_interval
// 或传入数字字符串时的输出，并剥离 V2 历史配置中的 `switchs` 字段，保持其余严格校验不变。
func sanitizeMediaServersRawJSON(raw []byte) []byte {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var items []map[string]any
	if err := decoder.Decode(&items); err != nil || items == nil {
		return raw
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return raw
	}

	changed := false
	for _, item := range items {
		if item == nil {
			continue
		}
		if _, hasSwitchs := item["switchs"]; hasSwitchs {
			delete(item, "switchs")
			changed = true
		}
		if v, exists := item["sync_interval"]; exists {
			switch typed := v.(type) {
			case nil:
				item["sync_interval"] = 0
				changed = true
			case string:
				trimmed := strings.TrimSpace(typed)
				if trimmed == "" {
					item["sync_interval"] = 0
					changed = true
				} else if parsed, err := strconv.Atoi(trimmed); err == nil {
					item["sync_interval"] = parsed
					changed = true
				}
			}
		}
		if cfgMap, ok := item["config"].(map[string]any); ok && cfgMap != nil {
			if v, exists := cfgMap["scan_type"]; exists {
				switch typed := v.(type) {
				case nil:
					cfgMap["scan_type"] = 0
					changed = true
				case string:
					trimmed := strings.TrimSpace(typed)
					if trimmed == "" {
						cfgMap["scan_type"] = 0
						changed = true
					} else if parsed, err := strconv.Atoi(trimmed); err == nil {
						cfgMap["scan_type"] = parsed
						changed = true
					}
				}
			}
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	return encoded
}

func (d Dependencies) mediaServerClients(w http.ResponseWriter, r *http.Request) {
	if d.MediaServerClients == nil {
		writeJSON(w, http.StatusOK, []MediaServerClient{})
		return
	}
	clients := d.MediaServerClients.ListMediaServerClients(r.Context())
	if clients == nil {
		clients = []MediaServerClient{}
	}
	writeJSON(w, http.StatusOK, clients)
}

func (d Dependencies) mediaServerExists(w http.ResponseWriter, r *http.Request) {
	query := LocalMediaExistsQuery{
		Title: r.URL.Query().Get("title"), Year: r.URL.Query().Get("year"), Type: r.URL.Query().Get("mtype"),
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("tmdbid")); raw != "" {
		parsed, parseErr := strconv.ParseInt(raw, 10, 64)
		if parseErr != nil {
			writeError(w, http.StatusUnprocessableEntity, "tmdbid 参数无效")
			return
		}
		query.TMDBID = parsed
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("season")); raw != "" {
		season, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			writeError(w, http.StatusUnprocessableEntity, "season 参数无效")
			return
		}
		query.Season = &season
	}
	if d.LocalMediaIndex == nil {
		writeError(w, http.StatusOK, "未找到媒体")
		return
	}
	itemID, found, err := d.LocalMediaIndex.FindLocalMediaServerItem(r.Context(), query)
	if err != nil {
		writeError(w, http.StatusBadGateway, "媒体索引查询失败")
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, Response{Success: false, Data: map[string]any{"item": map[string]any{}}})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{"item": map[string]any{"id": itemID}}})
}

func (d Dependencies) mediaServerExistsRemote(w http.ResponseWriter, r *http.Request) {
	input, err := readRemoteMediaInfoRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeError(w, http.StatusBadRequest, "媒体参数无效")
		return
	}
	if source, ok := d.MediaServerRemote.(RemoteMediaSource); ok && source != nil {
		result, err := source.ExistingEpisodes(r.Context(), input)
		if err != nil {
			writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
			return
		}
		if len(result) == 0 {
			writeJSON(w, http.StatusOK, map[int][]int{})
			return
		}
		if input.Season != nil {
			eps := result[*input.Season]
			if eps == nil {
				eps = []int{}
			}
			writeJSON(w, http.StatusOK, map[int][]int{*input.Season: eps})
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	writeJSON(w, http.StatusOK, map[int][]int{})
}

func (d Dependencies) mediaServerNotExists(w http.ResponseWriter, r *http.Request) {
	input, err := readRemoteMediaInfoRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeError(w, http.StatusBadRequest, "媒体参数无效")
		return
	}
	if source, ok := d.MediaServerRemote.(RemoteMediaSource); ok && source != nil {
		result, err := source.MissingEpisodes(r.Context(), input)
		if err != nil {
			writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
			return
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	writeJSON(w, http.StatusOK, []map[string]any{})
}

func readRemoteMediaInfoRequest(r *http.Request, maxBytes int64) (RemoteMediaInfo, error) {
	if r == nil || r.Body == nil {
		return RemoteMediaInfo{}, errors.New("invalid media server request")
	}
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil || int64(len(body)) > maxBytes {
		return RemoteMediaInfo{}, errors.New("invalid media server request")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	var input RemoteMediaInfo
	if err := decoder.Decode(&input); err != nil {
		return RemoteMediaInfo{}, errors.New("invalid media server request")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return RemoteMediaInfo{}, errors.New("invalid media server request")
	}
	if input.TMDBID == 0 && input.LegacyTMDBID != 0 {
		input.TMDBID = input.LegacyTMDBID
	}
	return input, nil
}

func (d Dependencies) mediaServerLatest(w http.ResponseWriter, r *http.Request) {
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	if server == "" {
		writeError(w, http.StatusUnprocessableEntity, "缺少媒体服务器名称")
		return
	}
	count, err := mediaServerStrictCount(r, 20, 100)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "count 参数无效")
		return
	}
	if d.MediaServerLibraries == nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mediaServerLibraryTimeout)
	defer cancel()
	result, err := d.MediaServerLibraries.ListMediaServerLatest(ctx, server, count)
	if err != nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	if result == nil {
		result = []MediaServerPlayItem{}
	}
	for i := range result {
		result[i].Link = rewriteContainerBrowserURL(result[i].Link, r)
		result[i].URL = rewriteContainerBrowserURL(result[i].URL, r)
		result[i].Image = signMediaServerImageURL(result[i].Image, d.Config.ResourceSecret)
	}
	writeJSON(w, http.StatusOK, result)
}

func (d Dependencies) mediaServerPlaying(w http.ResponseWriter, r *http.Request) {
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	if server == "" {
		writeError(w, http.StatusUnprocessableEntity, "缺少媒体服务器名称")
		return
	}
	count, err := mediaServerStrictCount(r, 12, 100)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "count 参数无效")
		return
	}
	if d.MediaServerLibraries == nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mediaServerLibraryTimeout)
	defer cancel()
	result, err := d.MediaServerLibraries.ListMediaServerPlaying(ctx, server, count)
	if err != nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	if result == nil {
		result = []MediaServerPlayItem{}
	}
	for i := range result {
		result[i].Link = rewriteContainerBrowserURL(result[i].Link, r)
		result[i].URL = rewriteContainerBrowserURL(result[i].URL, r)
		result[i].Image = signMediaServerImageURL(result[i].Image, d.Config.ResourceSecret)
	}
	writeJSON(w, http.StatusOK, result)
}

// mediaServerLibraryTimeout 限制一次媒体库列表调用的总耗时。
const mediaServerLibraryTimeout = 10 * time.Second

func (d Dependencies) mediaServerLibrary(w http.ResponseWriter, r *http.Request) {
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	if server == "" {
		writeError(w, http.StatusUnprocessableEntity, "缺少媒体服务器名称")
		return
	}
	if d.MediaServerLibraries == nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	hidden := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("hidden")), "true")
	// 媒体服务器不可达时，客户端自身会重试（15 秒 × 2），dashboard 就要等 30 秒。
	// 这里给整次调用一个上限，快速返回如实的失败信息，而不是把前端挂住。
	ctx, cancel := context.WithTimeout(r.Context(), mediaServerLibraryTimeout)
	defer cancel()
	result, err := d.MediaServerLibraries.ListMediaServerLibraries(ctx, server, hidden)
	if err != nil {
		writeError(w, http.StatusBadGateway, "媒体服务器请求失败")
		return
	}
	if result == nil {
		result = []MediaServerLibrary{}
	}
	if d.Store != nil {
		for i := range result {
			if result[i].ItemCount != nil {
				continue
			}
			locs := make([]string, 0, len(result[i].Locations)+len(result[i].Path))
			locs = append(locs, result[i].Locations...)
			locs = append(locs, result[i].Path...)
			if count, ok := d.Store.CountMediaServerLibraryItems(ctx, result[i].Server, result[i].ID, result[i].ItemID, locs); ok {
				result[i].ItemCount = &count
			}
		}
	}
	for i := range result {
		result[i].Link = rewriteContainerBrowserURL(result[i].Link, r)
		result[i].Image = signMediaServerImageURL(result[i].Image, d.Config.ResourceSecret)
	}
	writeJSON(w, http.StatusOK, result)
}

const mediaServerImageProxyPurpose = "image-proxy"

// signMediaServerImageURL 对齐 V2 `MediaServerChain._sign_image_url`（app/utils/security.py:429-502）：
// 当配置了 ResourceSecret 时，为 http/https 图片地址追加确定性 HMAC-SHA256 fragment 签名
// `#mp_sig=<hex>&mp_purpose=image-proxy`，确保与 V2 返回的图片地址逐字节一致。
func signMediaServerImageURL(rawURL, resourceSecret string) string {
	if rawURL == "" || resourceSecret == "" {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return rawURL
	}
	parsed.Fragment = ""
	cleanURL := parsed.String()
	mac := hmac.New(sha256.New, []byte(resourceSecret))
	mac.Write([]byte(mediaServerImageProxyPurpose + "\n" + cleanURL))
	sig := hex.EncodeToString(mac.Sum(nil))
	parsed.Fragment = "mp_sig=" + sig + "&mp_purpose=" + mediaServerImageProxyPurpose
	return parsed.String()
}

// rewriteContainerBrowserURL 在未显式配置外部 play_host 时，把形如 `http://emby:8096/...`
// 的单标签 Docker 容器服务名替换为当前浏览器访问 MoviePilot 的宿主主机名（如 `localhost:8096`
// 或局域网 IP `:8096`），确保前端 `window.open` 能在浏览器侧正常跳转。
func rewriteContainerBrowserURL(rawURL string, r *http.Request) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || r == nil {
		return rawURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) {
		return rawURL
	}
	port := parsed.Port()
	targetHost := parsed.Hostname()
	if port == "" || targetHost == "" || strings.EqualFold(targetHost, "localhost") ||
		strings.Contains(targetHost, ".") || net.ParseIP(targetHost) != nil {
		return rawURL
	}
	reqHost := strings.TrimSpace(r.Host)
	if reqHost == "" {
		return rawURL
	}
	if h, _, splitErr := net.SplitHostPort(reqHost); splitErr == nil {
		reqHost = h
	}
	reqHost = strings.Trim(reqHost, "[]")
	if reqHost == "" || strings.EqualFold(reqHost, "example.com") {
		return rawURL
	}
	parsed.Host = net.JoinHostPort(reqHost, port)
	return parsed.String()
}

func mediaServerCount(r *http.Request, fallback, max int) int {
	count, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("count")))
	if err != nil || count < 1 {
		return fallback
	}
	if count > max {
		return max
	}
	return count
}

func mediaServerStrictCount(r *http.Request, fallback, max int) (int, error) {
	values, exists := r.URL.Query()["count"]
	if !exists || len(values) == 0 {
		return fallback, nil
	}
	raw := strings.TrimSpace(values[len(values)-1])
	if raw == "" {
		return 0, errors.New("empty count")
	}
	count, err := strconv.Atoi(raw)
	if err != nil {
		return 0, err
	}
	if count < 1 {
		return fallback, nil
	}
	if count > max {
		return max, nil
	}
	return count, nil
}
