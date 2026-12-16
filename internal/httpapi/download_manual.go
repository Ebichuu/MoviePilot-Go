package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zeebo/bencode"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
)

type manualDownloadRequest struct {
	Magnet     string   `json:"magnet"`
	Downloader string   `json:"downloader"`
	SavePath   string   `json:"save_path"`
	Tags       []string `json:"tags"`
	Paused     bool     `json:"paused"`
}

// addManualDownload 支持手动添加磁力链接（JSON）或上传 .torrent 种子文件（multipart/form-data），可附带自定义标签。
func (d Dependencies) addManualDownload(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok || strings.TrimSpace(claims.Username) == "" {
		writeError(w, http.StatusForbidden, "用户身份无效")
		return
	}

	var req manualDownloadRequest
	var torrentBytes []byte
	var torrentFilename string

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			writeError(w, http.StatusBadRequest, "解析种子表单失败")
			return
		}
		req.Magnet = strings.TrimSpace(r.FormValue("magnet"))
		req.Downloader = strings.TrimSpace(r.FormValue("downloader"))
		req.SavePath = strings.TrimSpace(r.FormValue("save_path"))
		req.Paused = strings.EqualFold(strings.TrimSpace(r.FormValue("paused")), "true")
		if rawTags := strings.TrimSpace(r.FormValue("tags")); rawTags != "" {
			for _, t := range strings.Split(rawTags, ",") {
				if trimmed := strings.TrimSpace(t); trimmed != "" {
					req.Tags = append(req.Tags, trimmed)
				}
			}
		}
		if file, header, err := r.FormFile("file"); err == nil && file != nil {
			defer file.Close()
			torrentFilename = header.Filename
			data, readErr := io.ReadAll(io.LimitReader(file, 8<<20))
			if readErr != nil || len(data) == 0 {
				writeError(w, http.StatusBadRequest, "种子文件内容无效")
				return
			}
			torrentBytes = data
		}
	} else {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "请求参数格式无效")
			return
		}
		req.Magnet = strings.TrimSpace(req.Magnet)
		req.Downloader = strings.TrimSpace(req.Downloader)
		req.SavePath = strings.TrimSpace(req.SavePath)
	}

	if req.Magnet == "" && len(torrentBytes) == 0 {
		writeError(w, http.StatusBadRequest, "请提供磁力链接或上传 .torrent 种子文件")
		return
	}
	if req.Magnet != "" && !strings.HasPrefix(strings.ToLower(req.Magnet), "magnet:?") {
		writeError(w, http.StatusBadRequest, "仅支持 magnet:? 开头的磁力链接")
		return
	}

	title := torrentFilename
	if len(torrentBytes) > 0 {
		var meta struct {
			Info struct {
				Name string `bencode:"name"`
			} `bencode:"info"`
		}
		if err := bencode.DecodeBytes(torrentBytes, &meta); err != nil {
			writeError(w, http.StatusBadRequest, "种子文件格式损坏，无法解析")
			return
		}
		if strings.TrimSpace(meta.Info.Name) != "" {
			title = strings.TrimSpace(meta.Info.Name)
		}
	} else {
		title = extractMagnetDisplayName(req.Magnet)
	}

	selectedDownloader, err := d.selectDownloadClient(r.Context(), req.Downloader, "")
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "没有可用的下载器，请先在设置中配置下载器"})
		return
	}

	savePath, err := d.allowedDownloadSavePath(r.Context(), req.SavePath)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "保存路径不在允许的下载目录中"})
		return
	}

	// 1. 若测试/运行时注入了自定义 ManualDownloadAdder 则优先使用
	type manualAdder interface {
		AddManualDownload(r *http.Request, downloaderID, magnet string, torrent []byte, savePath string, tags []string, paused bool) (string, error)
	}
	var submittedHash string
	if adder, ok := d.DownloadSubmissions.(manualAdder); ok {
		hash, addErr := adder.AddManualDownload(r, selectedDownloader.ID, req.Magnet, bytes.Clone(torrentBytes), savePath, req.Tags, req.Paused)
		if addErr != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "添加下载任务失败：" + addErr.Error()})
			return
		}
		submittedHash = hash
	} else {
		// 2. 真实提交给已配置的下载器（qBittorrent / Transmission / rTorrent），绝不伪造成功
		timeout := d.Config.RequestTimeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		pushCtx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if pushErr := submitManualDownloadToDownloader(pushCtx, selectedDownloader, req.Magnet, torrentBytes, savePath, req.Tags, req.Paused, timeout); pushErr != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "添加下载任务失败：" + pushErr.Error()})
			return
		}
		if req.Magnet != "" {
			submittedHash = extractMagnetInfoHash(req.Magnet)
		}
	}

	if d.PublishEvent != nil {
		d.PublishEvent("download.manual_submitted", claims.Username, map[string]any{
			"hash":       submittedHash,
			"title":      title,
			"downloader": selectedDownloader.Name,
			"save_path":  savePath,
			"tags":       req.Tags,
		})
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "已添加下载任务",
		Data: map[string]any{
			"hash":       submittedHash,
			"title":      title,
			"downloader": selectedDownloader.Name,
			"save_path":  savePath,
			"tags":       req.Tags,
		},
	})
}

func submitManualDownloadToDownloader(
	ctx context.Context,
	setting downloadconfig.Downloader,
	magnet string,
	torrentBytes []byte,
	savePath string,
	tags []string,
	paused bool,
	timeout time.Duration,
) error {
	rt, err := setting.Runtime()
	if err != nil {
		return errors.New("下载器连接配置无效")
	}
	authCfg := rt.Authentication()
	cleanedTags := make([]string, 0, len(tags)+1)
	hasMP := false
	for _, t := range tags {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			if strings.EqualFold(trimmed, "MOVIEPILOT") {
				hasMP = true
			}
			cleanedTags = append(cleanedTags, trimmed)
		}
	}
	if !hasMP {
		cleanedTags = append(cleanedTags, "MOVIEPILOT")
	}
	labelStr := strings.Join(cleanedTags, ",")

	switch strings.ToLower(strings.TrimSpace(setting.Type)) {
	case "qbittorrent", "":
		client, err := downloader.NewQBittorrent(downloader.QBittorrentConfig{
			URL:             rt.Host,
			Username:        authCfg.Username(),
			Password:        authCfg.Password(),
			APIKey:          authCfg.APIKey(),
			Timeout:         timeout,
			MaxConnsPerHost: 4,
			ForceResume:     rt.ForceResume(),
		})
		if err != nil {
			return fmt.Errorf("初始化 qBittorrent 失败: %w", err)
		}
		if len(torrentBytes) > 0 {
			return client.AddTorrentBytes(ctx, torrentBytes, savePath, labelStr, paused)
		}
		return client.Add(ctx, downloader.Candidate{
			DownloadURL: magnet,
			SavePath:    savePath,
			Paused:      paused,
		}, labelStr)
	case "transmission":
		client, err := downloader.NewTransmission(downloader.TransmissionConfig{
			URL:             rt.Host,
			Username:        authCfg.Username(),
			Password:        authCfg.Password(),
			Timeout:         timeout,
			MaxConnsPerHost: 4,
		})
		if err != nil {
			return fmt.Errorf("初始化 Transmission 失败: %w", err)
		}
		if len(torrentBytes) > 0 {
			return client.AddTorrentBytes(ctx, torrentBytes, savePath, labelStr, paused)
		}
		return client.AddMagnet(ctx, magnet, savePath, labelStr, paused)
	case "rtorrent":
		client, err := downloader.NewRTorrent(downloader.RTorrentConfig{
			URL:             rt.Host,
			Username:        authCfg.Username(),
			Password:        authCfg.Password(),
			Timeout:         timeout,
			MaxConnsPerHost: 4,
		})
		if err != nil {
			return fmt.Errorf("初始化 rTorrent 失败: %w", err)
		}
		if len(torrentBytes) > 0 {
			return client.AddTorrentBytes(ctx, torrentBytes, savePath, labelStr, paused)
		}
		return client.AddMagnet(ctx, magnet, savePath, labelStr, paused)
	default:
		return fmt.Errorf("暂不支持的下载器类型: %s", setting.Type)
	}
}

func extractMagnetInfoHash(magnet string) string {
	lower := strings.ToLower(magnet)
	idx := strings.Index(lower, "xt=urn:btih:")
	if idx < 0 {
		return ""
	}
	rest := magnet[idx+len("xt=urn:btih:"):]
	if amp := strings.IndexByte(rest, '&'); amp >= 0 {
		rest = rest[:amp]
	}
	return strings.ToUpper(strings.TrimSpace(rest))
}

func extractMagnetDisplayName(magnet string) string {
	idx := strings.Index(magnet, "?")
	if idx < 0 {
		return "磁力下载任务"
	}
	for _, part := range strings.Split(magnet[idx+1:], "&") {
		if strings.HasPrefix(part, "dn=") {
			val := strings.TrimSpace(strings.TrimPrefix(part, "dn="))
			if val != "" {
				return strings.ReplaceAll(val, "+", " ")
			}
		}
	}
	return "磁力下载任务"
}

func downloadBucketForState(state string, progress float64) string {
	s := strings.ToLower(strings.TrimSpace(state))
	switch {
	case strings.Contains(s, "error") || strings.Contains(s, "missing") || strings.Contains(s, "fail"):
		return "error"
	case strings.Contains(s, "seed") || strings.Contains(s, "upload") || strings.Contains(s, "complete") || progress >= 100:
		return "seeding"
	case strings.Contains(s, "queue") || strings.Contains(s, "wait") || strings.Contains(s, "pause") || strings.Contains(s, "stop") || strings.Contains(s, "check"):
		return "waiting"
	default:
		return "downloading"
	}
}
