package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

func (r *workflowRuntime) fetchWorkflowRSS(ctx context.Context, env *workflow.ActionEnv) ([]any, error) {
	rawURL := strings.TrimSpace(env.ParamString("url"))
	if rawURL == "" {
		return nil, errors.New("RSS 地址不能为空")
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (!strings.EqualFold(parsedURL.Scheme, "http") && !strings.EqualFold(parsedURL.Scheme, "https")) {
		return nil, errors.New("RSS 地址必须是有效的 HTTP/HTTPS URL")
	}
	timeoutSec := 15
	if v, ok := anyToInt(env.Action.Data["timeout"]); ok && v > 0 && v <= 120 {
		timeoutSec = v
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	useProxy, _ := env.Action.Data["proxy"].(bool)
	if useProxy && strings.TrimSpace(r.services.ProxyHost) != "" {
		if pu, perr := url.Parse(strings.TrimSpace(r.services.ProxyHost)); perr == nil {
			transport.Proxy = http.ProxyURL(pu)
		}
	}
	client := &http.Client{Timeout: time.Duration(timeoutSec) * time.Second, Transport: transport}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(env.ParamString("ua"))
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	if ref := strings.TrimSpace(env.ParamString("referer")); ref != "" {
		req.Header.Set("Referer", ref)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 RSS 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("RSS 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("解析 RSS 失败: %w", err)
	}
	out := make([]any, 0, len(feed.Items))
	for _, item := range feed.Items {
		if item == nil {
			continue
		}
		enclosure := ""
		var size int64
		for _, enc := range item.Enclosures {
			if enc != nil && strings.TrimSpace(enc.URL) != "" {
				enclosure = strings.TrimSpace(enc.URL)
				if parsedSize, perr := strconv.ParseInt(strings.TrimSpace(enc.Length), 10, 64); perr == nil && parsedSize > 0 {
					size = parsedSize
				}
				break
			}
		}
		if enclosure == "" {
			enclosure = strings.TrimSpace(item.Link)
		}
		if enclosure == "" {
			continue
		}
		pubdate := ""
		if item.PublishedParsed != nil {
			pubdate = item.PublishedParsed.Format(workflowRuntimeTimeLayout)
		}
		out = append(out, map[string]any{
			"title":       strings.TrimSpace(item.Title),
			"description": strings.TrimSpace(item.Description),
			"enclosure":   enclosure,
			"page_url":    strings.TrimSpace(item.Link),
			"size":        size,
			"pubdate":     pubdate,
		})
	}
	return out, nil
}

func (r *workflowRuntime) addWorkflowDownloads(
	ctx context.Context,
	env *workflow.ActionEnv,
	siteRegistry *indexer.Registry,
) ([]any, error) {
	if r.services.Downloads == nil {
		return nil, errors.New("下载器运行时未配置")
	}
	torrents := env.List("torrents")
	if len(torrents) == 0 {
		return []any{}, nil
	}
	downloaderName := strings.TrimSpace(env.ParamString("downloader"))
	savePath := strings.TrimSpace(env.ParamString("save_path"))
	entry, ok := r.services.Downloads.controlClient(downloaderName)
	if !ok || entry.client == nil {
		return nil, errors.New("未找到可用的下载器")
	}
	added := make([]any, 0, len(torrents))
	for _, raw := range torrents {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		enclosure, _ := item["enclosure"].(string)
		enclosure = strings.TrimSpace(enclosure)
		if enclosure == "" {
			continue
		}
		title, _ := item["title"].(string)
		title = strings.TrimSpace(title)
		downloadURL := enclosure
		// 如果 enclosure 为内部下载路径 `/api/v1/resource/download/{site_id}/{download_id}`，尝试解析。
		var resolvedBody []byte
		var resolvedName string
		if strings.HasPrefix(enclosure, "/api/v1/resource/download/") && siteRegistry != nil {
			parts := strings.Split(strings.TrimPrefix(enclosure, "/api/v1/resource/download/"), "/")
			if len(parts) >= 2 {
				siteID, _ := strconv.Atoi(parts[0])
				for _, ad := range siteRegistry.Snapshot() {
					idAd, hasID := ad.(indexer.SiteIDAdapter)
					if !hasID || idAd.SiteID() != siteID {
						continue
					}
					if resolver, ok := ad.(indexer.DownloadResolver); ok {
						if res, rerr := resolver.ResolveDownload(ctx, parts[1]); rerr == nil && len(res.Body) > 0 {
							resolvedBody = res.Body
							resolvedName = res.Filename
						}
					}
					break
				}
			}
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("wf:%d:%s:%s", env.WorkflowID, title, enclosure)))
		label := "mp-" + hex.EncodeToString(sum[:16])
		cand := downloader.Candidate{
			Key:         hex.EncodeToString(sum[:]),
			DownloadURL: downloadURL,
			SavePath:    savePath,
		}
		var addErr error
		if len(resolvedBody) > 0 {
			if fileClient, ok := entry.client.(interface {
				AddTorrentFile(context.Context, downloader.Candidate, string, string, []byte) error
			}); ok {
				addErr = fileClient.AddTorrentFile(ctx, cand, label, resolvedName, resolvedBody)
			} else if adder, ok := entry.client.(interface {
				Add(context.Context, downloader.Candidate, string) error
			}); ok {
				addErr = adder.Add(ctx, cand, label)
			} else {
				addErr = errors.New("下载器不支持提交种子")
			}
		} else if adder, ok := entry.client.(interface {
			Add(context.Context, downloader.Candidate, string) error
		}); ok {
			addErr = adder.Add(ctx, cand, label)
		} else {
			addErr = errors.New("下载器不支持提交链接")
		}
		if addErr != nil {
			r.logger.Warn("工作流提交下载失败", "title", title, "downloader", entry.name, "error", addErr)
			continue
		}
		added = append(added, map[string]any{
			"downloader":  entry.name,
			"download_id": label,
			"title":       title,
			"save_path":   savePath,
		})
	}
	return added, nil
}

func (r *workflowRuntime) scanWorkflowFiles(ctx context.Context, env *workflow.ActionEnv) ([]any, error) {
	dir := strings.TrimSpace(env.ParamString("directory"))
	if dir == "" {
		return nil, errors.New("扫描目录不能为空")
	}
	storageType := strings.TrimSpace(env.ParamString("storage"))
	if storageType == "" {
		storageType = "local"
	}
	out := make([]any, 0)
	if strings.EqualFold(storageType, "local") {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !isWorkflowScannableExt(filepath.Ext(d.Name())) {
				return nil
			}
			info, _ := d.Info()
			var size int64
			if info != nil {
				size = info.Size()
			}
			out = append(out, map[string]any{
				"storage": "local",
				"type":    "file",
				"path":    p,
				"name":    d.Name(),
				"size":    size,
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	if r.services.Storage == nil {
		return nil, fmt.Errorf("存储 %s 未配置", storageType)
	}
	var walkRemote func(cur string, depth int)
	walkRemote = func(cur string, depth int) {
		if depth > 8 || ctx.Err() != nil {
			return
		}
		items, err := r.services.Storage.List(ctx, storageType, cur, "name", "")
		if err != nil {
			return
		}
		for _, item := range items {
			if item.Type == "dir" {
				if !strings.HasPrefix(item.Name, ".") {
					walkRemote(item.Path, depth+1)
				}
				continue
			}
			if !isWorkflowScannableExt(path.Ext(item.Name)) {
				continue
			}
			var sz int64
			if item.Size != nil {
				sz = *item.Size
			}
			out = append(out, map[string]any{
				"storage": storageType,
				"type":    "file",
				"path":    item.Path,
				"name":    item.Name,
				"size":    sz,
			})
		}
	}
	walkRemote(dir, 0)
	return out, nil
}

func (r *workflowRuntime) transferWorkflowFiles(ctx context.Context, env *workflow.ActionEnv) ([]any, error) {
	if r.services.Subscriptions == nil {
		return nil, errors.New("存储与目录配置服务未初始化")
	}
	sourceKind := strings.ToLower(strings.TrimSpace(env.ParamString("source")))
	var rawItems []any
	if sourceKind == "fileitems" || len(env.List("fileitems")) > 0 {
		rawItems = env.List("fileitems")
	}
	if len(rawItems) == 0 && (sourceKind == "" || sourceKind == "downloads") {
		rawItems = env.List("downloads")
	}
	if len(rawItems) == 0 {
		// 兜底触发目录监控扫描，整理目录配置中的待处理文件。
		if r.services.DirMonitor != nil {
			_ = r.services.DirMonitor.ScanOnce(ctx)
		}
		return []any{}, nil
	}

	var dirs []downloadconfig.Directory
	_, _ = r.services.Subscriptions.GetSetting(ctx, "Directories", &dirs)
	var templates organization.NamingTemplates
	if r.services.NamingTemplates != nil {
		templates = r.services.NamingTemplates()
	}

	transferred := make([]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		srcPath, _ := item["path"].(string)
		srcPath = strings.TrimSpace(srcPath)
		if srcPath == "" {
			continue
		}
		srcStorage, _ := item["storage"].(string)
		if strings.TrimSpace(srcStorage) == "" {
			srcStorage = "local"
		}
		// 选择最匹配的目录规则。
		var matched *downloadconfig.Directory
		for i := range dirs {
			if dirs[i].LibraryPath == nil || strings.TrimSpace(*dirs[i].LibraryPath) == "" {
				continue
			}
			if matched == nil {
				matched = &dirs[i]
			}
			if dirs[i].DownloadPath != nil {
				dp := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(*dirs[i].DownloadPath), `\`, "/"), "/")
				sp := strings.ReplaceAll(srcPath, `\`, "/")
				if dp != "" && (sp == dp || strings.HasPrefix(sp, dp+"/")) {
					matched = &dirs[i]
					break
				}
			}
		}
		if matched == nil || matched.LibraryPath == nil || strings.TrimSpace(*matched.LibraryPath) == "" {
			continue
		}
		dstStorage := srcStorage
		if matched.LibraryStorage != nil && strings.TrimSpace(*matched.LibraryStorage) != "" {
			dstStorage = strings.TrimSpace(*matched.LibraryStorage)
		}
		targetRoot := strings.TrimSpace(*matched.LibraryPath)
		modeStr := "move"
		if matched.TransferType != nil && strings.TrimSpace(*matched.TransferType) != "" {
			modeStr = strings.ToLower(strings.TrimSpace(*matched.TransferType))
		}
		overwriteMode := "size"
		if matched.OverwriteMode != nil && strings.TrimSpace(*matched.OverwriteMode) != "" {
			overwriteMode = strings.ToLower(strings.TrimSpace(*matched.OverwriteMode))
		}

		parsed := media.Parse(path.Base(strings.ReplaceAll(srcPath, `\`, "/")), media.Options{})
		rel, err := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath: srcPath,
			MediaType:  string(parsed.Type),
		}, templates)
		if err != nil {
			continue
		}
		if matched.LibraryTypeFolder != nil && *matched.LibraryTypeFolder && parsed.Type != "" && parsed.Type != media.TypeUnknown {
			rel = path.Join(string(parsed.Type), rel)
		}
		var targetPath string
		if strings.EqualFold(dstStorage, "local") {
			targetPath = filepath.Clean(filepath.Join(targetRoot, filepath.FromSlash(rel)))
		} else {
			targetPath = path.Join(strings.TrimRight(strings.ReplaceAll(targetRoot, `\`, "/"), "/"), rel)
		}

		var execErr error
		if strings.EqualFold(srcStorage, "local") && strings.EqualFold(dstStorage, "local") {
			orgMode := organizer.Move
			switch modeStr {
			case "copy":
				orgMode = organizer.Copy
			case "link", "hardlink":
				orgMode = organizer.Hardlink
			case "softlink", "symlink":
				orgMode = organizer.Symlink
			}
			size, sum, fpErr := organizer.FingerprintFile(ctx, srcPath)
			if fpErr != nil {
				execErr = fpErr
			} else if plan, perr := organizer.BuildPlan(filepath.Dir(targetPath), []organizer.Operation{{
				Source:         srcPath,
				Target:         targetPath,
				Mode:           orgMode,
				OverwriteMode:  overwriteMode,
				ExpectedSize:   size,
				ExpectedSHA256: sum,
			}}); perr != nil {
				execErr = perr
			} else {
				execErr = organizer.ExecuteWithinSourceRoot(ctx, filepath.Dir(srcPath), plan)
			}
		} else if r.services.Storage != nil {
			if strings.EqualFold(srcStorage, dstStorage) {
				if tf, ok := r.services.Storage.(storage.FileTransferer); ok {
					var done bool
					if modeStr == "copy" {
						done, execErr = tf.Copy(ctx, srcStorage, srcPath, targetPath)
					} else {
						done, execErr = tf.Move(ctx, srcStorage, srcPath, targetPath)
					}
					if execErr == nil && !done {
						execErr = errors.New("云盘整理未执行")
					}
				} else {
					execErr = errors.New("存储不支持同盘移动/复制")
				}
			} else if writer, ok := r.services.Storage.(storage.FileWriter); ok {
				if strings.EqualFold(srcStorage, "local") {
					f, openErr := os.Open(srcPath)
					if openErr != nil {
						execErr = openErr
					} else {
						var sz int64 = -1
						if info, serr := f.Stat(); serr == nil {
							sz = info.Size()
						}
						execErr = writer.Write(ctx, dstStorage, targetPath, f, sz)
						_ = f.Close()
						if execErr == nil && modeStr == "move" {
							_ = os.Remove(srcPath)
						}
					}
				} else if opener, ok := r.services.Storage.(storage.FileOpener); ok {
					rc, _, openErr := opener.Open(ctx, srcStorage, srcPath)
					if openErr != nil {
						execErr = openErr
					} else {
						execErr = writer.Write(ctx, dstStorage, targetPath, rc, -1)
						_ = rc.Close()
						if execErr == nil && modeStr == "move" {
							_, _ = r.services.Storage.Delete(ctx, srcStorage, srcPath)
						}
					}
				}
			}
		}
		if execErr != nil {
			_ = r.services.Subscriptions.RecordFailedOrganization(ctx, srcPath, targetPath, modeStr, execErr.Error())
			continue
		}
		_ = r.services.Subscriptions.RecordManualOrganizationWithMode(ctx, srcPath, targetPath, modeStr)
		transferred = append(transferred, map[string]any{
			"storage": dstStorage,
			"type":    "file",
			"path":    targetPath,
			"name":    path.Base(strings.ReplaceAll(targetPath, `\`, "/")),
		})
	}
	return transferred, nil
}

func (r *workflowRuntime) scrapeWorkflowFiles(ctx context.Context, env *workflow.ActionEnv) ([]any, error) {
	if r.services.Scraper == nil {
		return nil, errors.New("元数据刮削服务未配置（请先配置 TMDB_API_KEY）")
	}
	items := env.List("fileitems")
	scraped := make([]any, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		p, _ := item["path"].(string)
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		st, _ := item["storage"].(string)
		if st != "" && !strings.EqualFold(st, "local") {
			continue
		}
		parsed := media.Parse(filepath.Base(p), media.Options{})
		if parsed.Name() == "" || r.services.Metadata == nil {
			continue
		}
		query := metadata.Query{Keyword: parsed.Name()}
		if parsed.Year != "" {
			if y, err := strconv.Atoi(parsed.Year); err == nil {
				query.Year = y
			}
		}
		if parsed.Type == media.TypeMovie {
			query.Type = "movie"
		} else if parsed.Type == media.TypeTV {
			query.Type = "tv"
		}
		match, found, err := r.services.Metadata.Recognize(ctx, query)
		if err != nil || !found {
			continue
		}
		tmdbID := 0
		if strings.EqualFold(match.Media.Source, "themoviedb") {
			parts := strings.Split(match.Media.ID, ":")
			tmdbID, _ = strconv.Atoi(parts[len(parts)-1])
		}
		if tmdbID <= 0 {
			continue
		}
		if match.Media.Type == "tv" || parsed.Type == media.TypeTV {
			_ = r.services.Scraper.ScrapeTVShowNFO(ctx, tmdbID, p)
			_ = r.services.Scraper.ScrapeTVShowImages(ctx, tmdbID, p)
			if parsed.BeginSeason > 0 && parsed.BeginEpisode > 0 {
				_ = r.services.Scraper.ScrapeEpisodeNFO(ctx, tmdbID, parsed.BeginSeason, parsed.BeginEpisode, p)
				_ = r.services.Scraper.ScrapeEpisodeImages(ctx, tmdbID, parsed.BeginSeason, parsed.BeginEpisode, p)
			}
		} else {
			_ = r.services.Scraper.ScrapeMovieNFO(ctx, tmdbID, p)
			_ = r.services.Scraper.ScrapeMovieImages(ctx, tmdbID, p)
		}
		scraped = append(scraped, item)
	}
	return scraped, nil
}
