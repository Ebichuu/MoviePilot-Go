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
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/scraper"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

func (r *workflowRuntime) fetchWorkflowRSS(ctx context.Context, env *workflow.ActionEnv, siteSvc *siteservice.DefaultService) ([]any, error) {
	rawURL := strings.TrimSpace(env.ParamString("url"))
	if rawURL == "" {
		return nil, errors.New("RSS 地址不能为空")
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (!strings.EqualFold(parsedURL.Scheme, "http") && !strings.EqualFold(parsedURL.Scheme, "https")) {
		return nil, errors.New("RSS 地址必须是有效的 HTTP/HTTPS URL")
	}
	matchMedia := env.ParamBool("match_media")
	// 计划 9.2：地址属于已添加站点的，走统一站点服务（带 Cookie、代理、流控）；其他地址按普通外部链接处理。
	if siteSvc != nil {
		urlHost := defs.NormalizeHost(rawURL)
		for _, setting := range siteSvc.AllSiteSettings() {
			settingHost := defs.NormalizeHost(setting.URL)
			if settingHost == "" {
				settingHost = defs.NormalizeHost(setting.Domain)
			}
			if urlHost != "" && settingHost != "" && (urlHost == settingHost || strings.TrimPrefix(urlHost, "www.") == strings.TrimPrefix(settingHost, "www.")) {
				rssRes, rssErr := siteSvc.FetchRSS(ctx, setting.SiteID, sitesvc.RSSRequest{RSSURL: rawURL, Limit: 200})
				if rssErr != nil || rssRes.Status.IsFailure() {
					msg := rssRes.Message
					if msg == "" && rssErr != nil {
						msg = rssErr.Error()
					}
					return nil, fmt.Errorf("站点 RSS 拉取失败: %s", msg)
				}
				out := make([]any, 0, len(rssRes.Items))
				for _, it := range rssRes.Items {
					pubdate := ""
					if !it.Resource.PublishedAt.IsZero() {
						pubdate = it.Resource.PublishedAt.Format(workflowRuntimeTimeLayout)
					}
					entry := map[string]any{
						"site":        it.Resource.SiteID,
						"site_name":   it.Resource.Site,
						"title":       it.Resource.Title,
						"description": it.Resource.Description,
						"enclosure":   it.Resource.DownloadURL,
						"page_url":    it.Resource.DetailURL,
						"size":        it.Resource.SizeBytes,
						"pubdate":     pubdate,
					}
					if matchMedia {
						parsed := media.Parse(it.Resource.Title, media.Options{})
						r.enrichTorrentMediaInfo(ctx, entry, parsed)
					}
					out = append(out, entry)
				}
				return out, nil
			}
		}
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
	if ct := strings.TrimSpace(env.ParamString("content_type")); ct != "" {
		req.Header.Set("Accept", ct)
		req.Header.Set("Content-Type", ct)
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
		entry := map[string]any{
			"title":       strings.TrimSpace(item.Title),
			"description": strings.TrimSpace(item.Description),
			"enclosure":   enclosure,
			"page_url":    strings.TrimSpace(item.Link),
			"size":        size,
			"pubdate":     pubdate,
		}
		if matchMedia {
			parsed := media.Parse(strings.TrimSpace(item.Title), media.Options{})
			r.enrichTorrentMediaInfo(ctx, entry, parsed)
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *workflowRuntime) addWorkflowDownloads(
	ctx context.Context,
	env *workflow.ActionEnv,
	siteSvc *siteservice.DefaultService,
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
	customLabels := strings.TrimSpace(env.ParamString("labels"))
	onlyLack := env.ParamBool("only_lack")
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
		if onlyLack && r.workflowMediaExistsLocally(ctx, item, title) {
			continue
		}
		downloadURL := enclosure
		// 如果 enclosure 为内部下载路径 `/api/v1/resource/download/{site_id}/{download_id}`，尝试解析。
		var resolvedBody []byte
		var resolvedName string
		if strings.HasPrefix(enclosure, "/api/v1/resource/download/") && siteSvc != nil {
			parts := strings.Split(strings.TrimPrefix(enclosure, "/api/v1/resource/download/"), "/")
			if len(parts) >= 2 {
				siteID, _ := strconv.Atoi(parts[0])
				if res, rerr := siteSvc.Download(ctx, sitesvc.DownloadRef{SiteID: siteID, DownloadID: parts[1], TorrentID: parts[1]}); rerr == nil && len(res.Body) > 0 {
					resolvedBody = res.Body
					resolvedName = res.Filename
				}
			}
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("wf:%d:%s:%s", env.WorkflowID, title, enclosure)))
		label := "mp-" + hex.EncodeToString(sum[:16])
		if customLabels != "" {
			label = customLabels
		}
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
			"labels":      label,
		})
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type: events.TypeDownloadAdded,
				Payload: map[string]any{
					"downloader":  entry.name,
					"download_id": label,
					"title":       title,
					"save_path":   savePath,
					"labels":      label,
				},
			})
		}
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
	switch sourceKind {
	case "fileitems":
		rawItems = env.List("fileitems")
	case "downloads":
		rawItems = env.List("downloads")
	default:
		if items := env.List("fileitems"); len(items) > 0 {
			rawItems = items
		} else {
			rawItems = env.List("downloads")
		}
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

		parsed := media.ParsePath(srcPath, media.Options{})
		isLocalPair := strings.EqualFold(srcStorage, "local") && strings.EqualFold(dstStorage, "local")
		isBluRay := isLocalPair && (organization.IsBluRayDir(srcPath) || func() bool { _, ok := organization.FindBluRayRoot(srcPath); return ok }())

		var targetPath string
		if !isBluRay {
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
			if strings.EqualFold(dstStorage, "local") {
				targetPath = filepath.Clean(filepath.Join(targetRoot, filepath.FromSlash(rel)))
			} else {
				targetPath = path.Join(strings.TrimRight(strings.ReplaceAll(targetRoot, `\`, "/"), "/"), rel)
			}
		}

		var execErr error
		localHandledFailureEvent := false
		if isLocalPair {
			orgMode, ok := organization.ParseTransferMode(modeStr)
			if !ok {
				orgMode = organizer.Move
			}
			var res organization.TransferResult
			res, execErr = organization.ExecuteLocalTransfer(ctx, organization.TransferRequest{
				EntryPoint:     "workflow",
				SourcePath:     srcPath,
				TargetPath:     targetPath,
				TargetRoot:     targetRoot,
				Mode:           orgMode,
				OverwriteMode:  overwriteMode,
				Templates:      templates,
				MediaType:      string(parsed.Type),
				TypeFolder:     matched.LibraryTypeFolder != nil && *matched.LibraryTypeFolder,
				CategoryFolder: matched.LibraryCategoryFolder != nil && *matched.LibraryCategoryFolder,
				EmitEvent:      organization.EventBusEmitter(r.bus),
			})
			localHandledFailureEvent = true
			if res.TargetPath != "" {
				targetPath = res.TargetPath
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
			if !localHandledFailureEvent && r.bus != nil {
				r.bus.Publish(events.Event{
					Type: events.TypeTransferFailed,
					Payload: map[string]any{
						"source":      "workflow",
						"source_path": srcPath,
						"target_path": targetPath,
						"mode":        modeStr,
						"error":       execErr.Error(),
					},
				})
			}
			continue
		}
		_ = r.services.Subscriptions.RecordManualOrganizationWithMode(ctx, srcPath, targetPath, modeStr)
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type: events.TypeTransferComplete,
				Payload: map[string]any{
					"source":  srcPath,
					"target":  targetPath,
					"storage": dstStorage,
					"mode":    modeStr,
				},
			})
		}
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
		st = strings.TrimSpace(st)
		isRemote := st != "" && !strings.EqualFold(st, "local")
		parsed := media.ParsePath(p, media.Options{})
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
		isTV := match.Media.Type == "tv" || parsed.Type == media.TypeTV
		if isRemote {
			writer, ok := r.services.Storage.(storage.FileWriter)
			if !ok {
				continue
			}
			if _, serr := scraper.ScrapeRemote(ctx, r.services.Scraper, writer, st, p, isTV, tmdbID, parsed.BeginSeason, parsed.BeginEpisode); serr != nil {
				continue
			}
		} else if isTV {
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
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type: events.TypeMetadataScrape,
				Payload: map[string]any{
					"path":    p,
					"storage": st,
					"tmdb_id": tmdbID,
				},
			})
		}
	}
	return scraped, nil
}

func parseWorkflowIntSlice(raw any) []int {
	if raw == nil {
		return nil
	}
	var out []int
	switch v := raw.(type) {
	case []int:
		for _, id := range v {
			if id > 0 {
				out = append(out, id)
			}
		}
	case []any:
		for _, item := range v {
			if id, ok := anyToInt(item); ok && id > 0 {
				out = append(out, id)
			}
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && id > 0 {
				out = append(out, id)
			}
		}
	}
	return out
}


func anyToInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func (r *workflowRuntime) enrichTorrentMediaInfo(ctx context.Context, entry map[string]any, parsed media.ParseResult) {
	if r == nil || r.services.Metadata == nil || parsed.Name() == "" {
		return
	}
	q := metadata.Query{Keyword: parsed.Name()}
	if parsed.Year != "" {
		if y, err := strconv.Atoi(parsed.Year); err == nil {
			q.Year = y
		}
	}
	switch parsed.Type {
	case media.TypeMovie:
		q.Type = "movie"
	case media.TypeTV:
		q.Type = "tv"
	}
	match, found, err := r.services.Metadata.Recognize(ctx, q)
	if err != nil || !found {
		return
	}
	entry["media_info"] = map[string]any{
		"source": match.Media.Source,
		"id":     match.Media.ID,
		"title":  match.Media.Title,
		"year":   match.Media.Year,
		"type":   match.Media.Type,
	}
}

func (r *workflowRuntime) workflowMediaExistsLocally(ctx context.Context, item map[string]any, title string) bool {
	if r == nil || r.services.LocalMediaIndex == nil {
		return false
	}
	parsed := media.Parse(title, media.Options{})
	q := httpapi.LocalMediaExistsQuery{
		Title: parsed.Name(),
		Year:  parsed.Year,
	}
	if parsed.Type == media.TypeTV {
		q.Type = "电视剧"
	} else if parsed.Type == media.TypeMovie {
		q.Type = "电影"
	}
	if parsed.BeginSeason > 0 {
		s := parsed.BeginSeason
		q.Season = &s
	}
	if mi, ok := item["media_info"].(map[string]any); ok {
		if t, _ := mi["title"].(string); strings.TrimSpace(t) != "" {
			q.Title = strings.TrimSpace(t)
		}
		if y, _ := mi["year"].(string); strings.TrimSpace(y) != "" {
			q.Year = strings.TrimSpace(y)
		}
		if id, ok := anyToInt64(mi["tmdb_id"]); ok && id > 0 {
			q.TMDBID = id
		}
	}
	if q.Title == "" && q.TMDBID == 0 {
		return false
	}
	_, exists, err := r.services.LocalMediaIndex.FindLocalMediaServerItem(ctx, q)
	return err == nil && exists
}
