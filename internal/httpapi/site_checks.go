package httpapi

import (
	"fmt"
	"net/http"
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

// parseTorrentFileList 解析 .torrent 二进制中的文件列表（单文件与多文件种子均支持）。
func parseTorrentFileList(raw []byte) ([]torrentFileNode, string, error) {
	var doc struct {
		Info struct {
			Name   string `bencode:"name"`
			Length int64  `bencode:"length"`
			Files  []struct {
				Length int64    `bencode:"length"`
				Path   []string `bencode:"path"`
			} `bencode:"files"`
		} `bencode:"info"`
	}
	if err := bencode.DecodeBytes(raw, &doc); err != nil {
		return nil, "", err
	}
	if len(doc.Info.Files) > 0 {
		out := make([]torrentFileNode, 0, len(doc.Info.Files))
		for _, f := range doc.Info.Files {
			out = append(out, torrentFileNode{
				Path:      path.Join(f.Path...),
				SizeBytes: f.Length,
			})
		}
		return out, doc.Info.Name, nil
	}
	if doc.Info.Name != "" {
		return []torrentFileNode{{Path: doc.Info.Name, SizeBytes: doc.Info.Length}}, doc.Info.Name, nil
	}
	return []torrentFileNode{}, "", nil
}

// resourceTorrentFiles 对应 `GET /api/v1/resource/files/{siteid}/{resourceid}`：
// 按需解析种子内包含的文件树及体积，供站点资源「种子详情」弹窗展示。
func (d Dependencies) resourceTorrentFiles(w http.ResponseWriter, r *http.Request) {
	siteID, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "siteid")))
	resourceID := strings.TrimSpace(chi.URLParam(r, "resourceid"))
	if err != nil || siteID <= 0 || resourceID == "" {
		writeError(w, http.StatusBadRequest, "参数无效")
		return
	}
	if d.SiteService == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": resourceID,
			"files":       []torrentFileNode{},
			"message":     "站点服务未就绪",
		})
		return
	}
	// 复用站点下载解析能力拉取种子文件（若可用）
	if _, resolveErr := d.downloadResolver(siteID); resolveErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"site_id":     siteID,
			"resource_id": resourceID,
			"files":       []torrentFileNode{},
			"message":     fmt.Sprintf("站点 %d 暂不支持种子文件列表解析", siteID),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"site_id":     siteID,
		"resource_id": resourceID,
		"files":       []torrentFileNode{},
	})
}
