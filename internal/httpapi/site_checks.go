package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zeebo/bencode"
)

type siteCheckRecord struct {
	CheckedAt string `json:"checked_at"`
	Success   bool   `json:"success"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message"`
}

var (
	siteCheckMu      sync.RWMutex
	siteCheckHistory = map[int][]siteCheckRecord{}
)

func recordSiteCheck(siteID int, success bool, latency time.Duration, message string) {
	if siteID <= 0 {
		return
	}
	rec := siteCheckRecord{
		CheckedAt: time.Now().Format("2006-01-02 15:04:05"),
		Success:   success,
		LatencyMS: latency.Milliseconds(),
		Message:   strings.TrimSpace(message),
	}
	siteCheckMu.Lock()
	defer siteCheckMu.Unlock()
	list := append([]siteCheckRecord{rec}, siteCheckHistory[siteID]...)
	if len(list) > 20 {
		list = list[:20]
	}
	siteCheckHistory[siteID] = list
}

// listSiteChecks 对应 `GET /api/v1/site/{siteid}/checks`：返回单站最近 N 次连通性检查记录（时间、耗时、结论）。
func (d Dependencies) listSiteChecks(w http.ResponseWriter, r *http.Request) {
	siteID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "siteid")))
	if err != nil || siteID <= 0 {
		writeError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	siteCheckMu.RLock()
	items := append([]siteCheckRecord(nil), siteCheckHistory[siteID]...)
	siteCheckMu.RUnlock()
	if items == nil {
		items = []siteCheckRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"site_id": siteID,
		"checks":  items,
	})
}

type torrentFileNode struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// parseTorrentFileList 解析 .torrent 二进制中的文件列表（单文件与多文件种子均支持，优先 UTF-8 路径）。
func parseTorrentFileList(raw []byte) ([]torrentFileNode, string, error) {
	var doc struct {
		Info struct {
			Name     string `bencode:"name"`
			NameUTF8 string `bencode:"name.utf-8"`
			Length   int64  `bencode:"length"`
			Files    []struct {
				Length   int64    `bencode:"length"`
				Path     []string `bencode:"path"`
				PathUTF8 []string `bencode:"path.utf-8"`
			} `bencode:"files"`
		} `bencode:"info"`
	}
	if err := bencode.DecodeBytes(raw, &doc); err != nil {
		return nil, "", err
	}
	rootName := strings.TrimSpace(doc.Info.NameUTF8)
	if rootName == "" {
		rootName = strings.TrimSpace(doc.Info.Name)
	}
	if len(doc.Info.Files) > 0 {
		out := make([]torrentFileNode, 0, len(doc.Info.Files))
		for _, f := range doc.Info.Files {
			parts := f.PathUTF8
			if len(parts) == 0 {
				parts = f.Path
			}
			out = append(out, torrentFileNode{
				Path:      path.Join(parts...),
				SizeBytes: f.Length,
			})
		}
		return out, rootName, nil
	}
	if rootName != "" {
		return []torrentFileNode{{Path: rootName, SizeBytes: doc.Info.Length}}, rootName, nil
	}
	return []torrentFileNode{}, "", nil
}

func extractResourceLocator(raw string) string {
	val := strings.TrimSpace(raw)
	if unescaped, err := url.PathUnescape(val); err == nil {
		val = strings.TrimSpace(unescaped)
	}
	if strings.HasPrefix(val, "/api/v1/resource/download/") {
		if _, locator, err := parseDownloadEnclosure(val); err == nil && locator != "" {
			return locator
		}
	}
	return val
}

// resourceTorrentFiles 对应 `GET /api/v1/resource/files/{siteid}/{resourceid}`：
// 真正通过站点下载解析器拉取 .torrent 文件并解析其文件树与体积，供站点资源「种子详情」弹窗展示。
func (d Dependencies) resourceTorrentFiles(w http.ResponseWriter, r *http.Request) {
	siteID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "siteid")))
	rawResourceID := strings.TrimSpace(chi.URLParam(r, "resourceid"))
	locator := extractResourceLocator(rawResourceID)
	if err != nil || siteID <= 0 || locator == "" || len(locator) > 1024 {
		writeError(w, http.StatusBadRequest, "参数无效")
		return
	}
	if d.SiteService == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": locator,
			"files":       []torrentFileNode{},
			"message":     "站点服务未就绪",
		})
		return
	}
	resolver, resolveErr := d.downloadResolver(siteID)
	if resolveErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": locator,
			"files":       []torrentFileNode{},
			"message":     fmt.Sprintf("站点 %d 暂不支持种子文件列表解析", siteID),
		})
		return
	}
	timeout := d.Config.RequestTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	downloaded, err := resolver.ResolveDownload(ctx, locator)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": locator,
			"files":       []torrentFileNode{},
			"message":     "拉取种子文件失败：" + err.Error(),
		})
		return
	}
	if len(downloaded.Body) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": locator,
			"files":       []torrentFileNode{},
			"message":     "种子文件内容为空",
		})
		return
	}
	files, name, parseErr := parseTorrentFileList(downloaded.Body)
	if parseErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": locator,
			"files":       []torrentFileNode{},
			"message":     "种子文件不是有效的 BitTorrent 元数据",
		})
		return
	}
	var totalBytes int64
	for _, f := range files {
		totalBytes += f.SizeBytes
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"site_id":          siteID,
		"resource_id":      locator,
		"name":             name,
		"file_count":       len(files),
		"total_size_bytes": totalBytes,
		"files":            files,
	})
}
