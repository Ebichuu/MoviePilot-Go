package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const searchSSEBatchSize = 48

func (d Dependencies) searchTitleStream(w http.ResponseWriter, r *http.Request) {
	d.streamSearch(w, r, strings.TrimSpace(r.URL.Query().Get("keyword")))
}

func validateSearchMediaKey(mediaKey string) string {
	source, id, ok := splitMediaKey(strings.TrimSpace(mediaKey))
	if !ok {
		return ""
	}
	switch strings.ToLower(source) {
	case "themoviedb", "tmdb", "bangumi", "anilist":
		clean := strings.TrimPrefix(strings.TrimPrefix(id, "movie:"), "tv:")
		if clean == "" {
			return "媒体ID格式错误"
		}
		for _, ch := range clean {
			if ch < '0' || ch > '9' {
				return "媒体ID格式错误"
			}
		}
	}
	return ""
}

func (d Dependencies) searchMediaStream(w http.ResponseWriter, r *http.Request) {
	if msg := validateSearchMediaKey(mediaKeyParam(r, "mediaid")); msg != "" {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("X-Accel-Buffering", "no")
		_ = writeSSEEvent(w, map[string]any{"type": "error", "success": false, "message": msg})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		return
	}
	keyword, target := d.resolveSearchMediaTarget(r)
	d.streamSearchWithTarget(w, r, keyword, target)
}

func (d Dependencies) searchTitle(w http.ResponseWriter, r *http.Request) {
	d.searchJSON(w, r, strings.TrimSpace(r.URL.Query().Get("keyword")))
}

func (d Dependencies) searchMedia(w http.ResponseWriter, r *http.Request) {
	if msg := validateSearchMediaKey(mediaKeyParam(r, "mediaid")); msg != "" {
		writeError(w, http.StatusOK, msg)
		return
	}
	keyword, target := d.resolveSearchMediaTarget(r)
	d.searchJSONWithTarget(w, r, keyword, target)
}

type searchMediaTarget struct {
	mediaInfo map[string]any
	names     []string
	year      string
	imdbID    string
}

func (d Dependencies) resolveSearchMediaTarget(r *http.Request) (string, *searchMediaTarget) {
	query := r.URL.Query()
	keyword := strings.TrimSpace(query.Get("title"))
	year := strings.TrimSpace(query.Get("year"))
	mtypeRaw := strings.TrimSpace(query.Get("mtype"))
	area := strings.ToLower(strings.TrimSpace(query.Get("area")))
	season, _ := strconv.Atoi(strings.TrimSpace(query.Get("season")))
	mediaKey := strings.TrimSpace(mediaKeyParam(r, "mediaid"))

	var target *searchMediaTarget
	if d.Metadata != nil && mediaKey != "" {
		if source, id, ok := splitMediaKey(mediaKey); ok {
			var parsedType media.MediaType
			switch strings.ToLower(mtypeRaw) {
			case "movie", "电影":
				parsedType = media.TypeMovie
			case "tv", "电视剧":
				parsedType = media.TypeTV
			}
			lookupCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			item, err := d.Metadata.Detail(lookupCtx, source, typedMetadataID(source, id, parsedType))
			var imdbID string
			if area == "imdbid" && strings.EqualFold(source, "themoviedb") {
				if tmdb, ok := d.tmdbClient(); ok {
					tmdbKind := "movie"
					if parsedType == media.TypeTV || strings.EqualFold(item.Type, "tv") {
						tmdbKind = "tv"
					}
					cleanID := strings.TrimPrefix(strings.TrimPrefix(id, "movie:"), "tv:")
					if ext, extErr := tmdb.Raw(lookupCtx, tmdbKind+"/"+cleanID+"/external_ids", nil); extErr == nil {
						if rawIMDB, _ := ext["imdb_id"].(string); strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawIMDB)), "tt") {
							imdbID = strings.TrimSpace(rawIMDB)
						}
					}
				}
			}
			cancel()
			if err == nil && strings.TrimSpace(item.Title) != "" {
				if keyword == "" {
					keyword = strings.TrimSpace(item.Title)
				}
				if area == "imdbid" && imdbID != "" {
					keyword = imdbID
				}
				if year == "" && item.Year > 0 {
					year = strconv.Itoa(item.Year)
				}
				info := v2MediaInfoToDict(item, season)
				if imdbID != "" {
					info["imdb_id"] = imdbID
				}
				rawNames := append([]string{keyword, item.Title, item.OriginalTitle}, item.Aliases...)
				if imdbID != "" {
					rawNames = append(rawNames, imdbID)
				}
				names := collectSearchTargetNames(rawNames...)
				target = &searchMediaTarget{
					mediaInfo: info,
					names:     names,
					year:      year,
					imdbID:    imdbID,
				}
			} else if area == "imdbid" && imdbID != "" {
				keyword = imdbID
			}
		}
	}
	if keyword == "" {
		keyword = mediaKey
	}
	if target == nil && strings.TrimSpace(query.Get("title")) != "" {
		info := v2MediaInfoToDictDefaults()
		info["title"] = keyword
		if year != "" {
			info["year"] = year
		}
		if mtypeRaw != "" {
			info["type"] = mtypeRaw
		}
		if mediaKey != "" {
			info["mediaid_prefix"], info["media_id"], _ = splitMediaKey(mediaKey)
		}
		target = &searchMediaTarget{
			mediaInfo: info,
			names:     collectSearchTargetNames(keyword),
			year:      year,
		}
	}
	return keyword, target
}

func (d Dependencies) envIntSetting(key string, fallback int) int {
	if d.EnvironmentSettings == nil {
		return fallback
	}
	raw, ok := d.EnvironmentSettings.Snapshot()[key]
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case int64:
		return int(v)
	case int:
		return v
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

func (d Dependencies) envBoolSetting(key string, fallback bool) bool {
	if d.EnvironmentSettings == nil {
		return fallback
	}
	raw, ok := d.EnvironmentSettings.Snapshot()[key]
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "true" || s == "1" {
			return true
		}
		if s == "false" || s == "0" {
			return false
		}
	}
	return fallback
}

func (d Dependencies) expandSearchKeywords(keyword string, target *searchMediaTarget) []string {
	primary := strings.TrimSpace(keyword)
	if primary == "" {
		return []string{""}
	}
	out := []string{primary}
	if target == nil || !d.envBoolSetting("SEARCH_MULTIPLE_NAME", false) {
		return out
	}
	limit := d.envIntSetting("MAX_SEARCH_NAME_LIMIT", 3)
	if limit < 1 {
		limit = 1
	}
	seen := map[string]struct{}{strings.ToLower(primary): {}}
	if namesRaw, ok := target.mediaInfo["names"].([]string); ok {
		for _, alias := range namesRaw {
			alias = strings.TrimSpace(alias)
			if alias == "" {
				continue
			}
			key := strings.ToLower(alias)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, alias)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func collectSearchTargetNames(values ...string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		norm := normalizeSearchMatchText(raw)
		if norm == "" {
			continue
		}
		if _, exists := seen[norm]; exists {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func normalizeSearchMatchText(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch r {
		case ' ', '.', '-', '_', ':', '：', '/', '\\', '(', ')', '[', ']', '【', '】', '·', ',', '，', '!', '！', '?', '？', '\'', '"':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (t *searchMediaTarget) matches(parsed media.ParseResult, rawTitle, description, resourceIMDBID string) bool {
	if t == nil {
		return false
	}
	if t.imdbID != "" && resourceIMDBID != "" && strings.EqualFold(strings.TrimSpace(t.imdbID), strings.TrimSpace(resourceIMDBID)) {
		return true
	}
	if len(t.names) == 0 {
		return false
	}
	if t.year != "" && parsed.Year != "" && parsed.Year != t.year {
		return false
	}
	haystacks := []string{
		normalizeSearchMatchText(parsed.Name()),
		normalizeSearchMatchText(rawTitle),
		normalizeSearchMatchText(description),
	}
	for _, name := range t.names {
		if len(name) < 2 {
			continue
		}
		for _, hay := range haystacks {
			if hay != "" && (hay == name || strings.Contains(hay, name)) {
				return true
			}
		}
	}
	return false
}

func (d Dependencies) resolveResourceDownload(w http.ResponseWriter, r *http.Request) {
	siteID, err := strconv.Atoi(chi.URLParam(r, "siteid"))
	resourceID := strings.TrimSpace(chi.URLParam(r, "resourceid"))
	if err != nil || siteID <= 0 || resourceID == "" || len(resourceID) > 1024 {
		writeError(w, http.StatusBadRequest, "资源下载参数无效")
		return
	}
	if d.SiteService == nil {
		writeError(w, http.StatusNotFound, "站点资源下载器不存在")
		return
	}
	resolver, ok := d.SiteService.DownloadResolverForSite(siteID)
	if !ok {
		writeError(w, http.StatusNotFound, "站点资源下载器不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), d.Config.RequestTimeout)
	defer cancel()
	download, err := resolver.ResolveDownload(ctx, resourceID)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("获取站点种子资源失败", "site_id", siteID, "error", err)
		}
		writeError(w, http.StatusBadGateway, "获取站点资源失败")
		return
	}
	if len(download.Body) == 0 || int64(len(download.Body)) > d.Config.MaxResponseBody {
		writeError(w, http.StatusBadGateway, "站点资源大小无效")
		return
	}
	if err := validateTorrentMetainfo(download.Body); err != nil {
		writeError(w, http.StatusBadGateway, "downloaded resource is not valid torrent metainfo")
		return
	}
	contentType := download.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	filename := strings.ReplaceAll(download.Filename, `"`, "")
	filename = strings.ReplaceAll(filename, "\\", "")
	filename = strings.ReplaceAll(filename, "/", "")
	filename = strings.ReplaceAll(filename, "\r", "")
	filename = strings.ReplaceAll(filename, "\n", "")
	if filename == "" {
		filename = "resource.bin"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(download.Body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(download.Body)
}

func (d Dependencies) streamSearch(w http.ResponseWriter, r *http.Request, keyword string) {
	d.streamSearchWithTarget(w, r, keyword, nil)
}

func (d Dependencies) streamSearchWithTarget(w http.ResponseWriter, r *http.Request, keyword string, target *searchMediaTarget) {
	siteIDs, err := d.selectSearchSiteIDs(r.URL.Query().Get("sites"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	page := parseSearchPage(r.URL.Query().Get("page"))
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "当前响应不支持流式搜索")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	writeEvent := func(event map[string]any) bool {
		if err := writeSSEEvent(w, event); err != nil {
			cancel()
			return false
		}
		flusher.Flush()
		return true
	}
	if !writeEvent(map[string]any{
		"type": "progress", "stage": "searching", "value": 0,
		"text":  fmt.Sprintf("开始搜索，共 %d 个站点 ...", len(siteIDs)),
		"items": []any{}, "finished": 0, "total": len(siteIDs),
	}) {
		return
	}

	if d.SiteService == nil || len(siteIDs) == 0 {
		writeEvent(searchDoneEvent(0))
		return
	}
	parseOpts := d.mediaParseOptions(ctx, nil)
	filterCtx := d.loadSearchFilterContext(ctx, target, parseOpts)
	finished, totalItems, totalRaw := 0, 0, 0
	siteStatuses := make([]map[string]any, 0, len(siteIDs))
	maxPages := d.envIntSetting("SEARCH_RESOURCE_PAGES", 1)
	if maxPages < 1 {
		maxPages = 1
	}
	if maxPages > 5 {
		maxPages = 5
	}
	keywords := d.expandSearchKeywords(keyword, target)
	imdbID := ""
	if target != nil {
		imdbID = strings.TrimSpace(target.imdbID)
	}
	_, searchErr := d.SiteService.Search(ctx, sitesvc.SearchRequest{
		Keyword: keyword, Keywords: keywords, IMDBID: imdbID, SiteIDs: siteIDs, Page: page, MaxPages: maxPages, Limit: 100,
	}, func(res sitesvc.SiteResult) {
		if ctx.Err() != nil {
			return
		}
		finished++
		totalRaw += len(res.Resources)
		siteStatusEntry := map[string]any{
			"site_id":      res.SiteID,
			"site":         res.Site,
			"status":       string(res.Status),
			"status_label": res.Status.Label(),
		}
		if res.Message != "" {
			siteStatusEntry["message"] = res.Message
		}
		siteStatuses = append(siteStatuses, siteStatusEntry)

		filteredResources := filterCtx.filterResources(res.Resources, d.Logger)
		items := searchContextsWithTargetAndOptions(filteredResources, d.Config.Location, target, parseOpts)
		totalItems += len(items)
		if len(items) == 0 {
			payload := searchAppendEvent(res.Site, nil, finished, len(siteIDs), totalItems)
			payload["site_id"] = res.SiteID
			payload["status"] = string(res.Status)
			payload["status_label"] = res.Status.Label()
			if res.Status.IsFailure() {
				errMsg := res.Message
				if errMsg == "" {
					errMsg = res.Status.Label()
				}
				if d.Logger != nil {
					d.Logger.Warn("流式站点搜索失败", "site_id", res.SiteID, "site", res.Site, "status", res.Status, "keyword", keyword, "error", errMsg)
				}
				payload["message"] = errMsg
				payload["success"] = false
			}
			_ = writeEvent(payload)
			return
		}
		for start := 0; start < len(items); start += searchSSEBatchSize {
			end := min(start+searchSSEBatchSize, len(items))
			payload := searchAppendEvent(res.Site, items[start:end], finished, len(siteIDs), totalItems)
			payload["site_id"] = res.SiteID
			payload["status"] = string(res.Status)
			payload["status_label"] = res.Status.Label()
			if !writeEvent(payload) {
				return
			}
		}
	})
	if searchErr != nil && !errors.Is(searchErr, context.Canceled) && !errors.Is(searchErr, siteservice.ErrAllSitesFailed) {
		writeEvent(map[string]any{"type": "error", "success": false, "message": searchErr.Error()})
		return
	}
	if ctx.Err() != nil {
		return
	}
	doneCount := totalRaw
	if len(filterCtx.requestedGroups) > 0 {
		doneCount = totalItems
	}
	doneEvent := searchDoneEvent(doneCount)
	doneEvent["site_statuses"] = siteStatuses
	writeEvent(doneEvent)
}

func (d Dependencies) searchJSON(w http.ResponseWriter, r *http.Request, keyword string) {
	d.searchJSONWithTarget(w, r, keyword, nil)
}

func (d Dependencies) searchJSONWithTarget(w http.ResponseWriter, r *http.Request, keyword string, target *searchMediaTarget) {
	siteIDs, err := d.selectSearchSiteIDs(r.URL.Query().Get("sites"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.SiteService == nil || len(siteIDs) == 0 {
		writeError(w, http.StatusOK, "未搜索到任何资源")
		return
	}
	startPage := parseSearchPage(r.URL.Query().Get("page"))
	maxPages := d.envIntSetting("SEARCH_RESOURCE_PAGES", 1)
	if maxPages < 1 {
		maxPages = 1
	}
	if maxPages > 5 {
		maxPages = 5
	}
	keywords := d.expandSearchKeywords(keyword, target)
	imdbID := ""
	if target != nil {
		imdbID = strings.TrimSpace(target.imdbID)
	}
	siteResults, searchErr := d.SiteService.Search(r.Context(), sitesvc.SearchRequest{
		Keyword:  keyword,
		Keywords: keywords,
		IMDBID:   imdbID,
		SiteIDs:  siteIDs,
		Page:     startPage,
		MaxPages: maxPages,
		Limit:    100,
	}, func(res sitesvc.SiteResult) {
		if res.Status.IsFailure() && d.Logger != nil {
			d.Logger.Warn("站点搜索失败", "site_id", res.SiteID, "site", res.Site, "status", res.Status, "keyword", keyword, "error", res.Message)
		}
	})
	var resources []sitesvc.Resource
	var statusNotes []string
	for _, sr := range siteResults {
		if sr.Status.IsFailure() {
			reason := sr.Message
			if reason == "" {
				reason = sr.Status.Label()
			}
			statusNotes = append(statusNotes, fmt.Sprintf("%s(%s): %s", sr.Site, sr.Status.Label(), reason))
			continue
		}
		resources = append(resources, sr.Resources...)
	}
	resources = siteservice.DeduplicateResources(resources)
	if len(resources) == 0 && searchErr != nil {
		if errors.Is(searchErr, siteservice.ErrAllSitesFailed) {
			writeError(w, http.StatusBadGateway, "搜索资源失败: "+searchErr.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "搜索资源失败")
		return
	}
	parseOpts := d.mediaParseOptions(r.Context(), nil)
	filterCtx := d.loadSearchFilterContext(r.Context(), target, parseOpts)
	resources = filterCtx.filterResources(resources, d.Logger)
	if len(resources) == 0 {
		msg := "未搜索到任何资源"
		if len(statusNotes) > 0 {
			msg = "未搜索到任何资源（" + strings.Join(statusNotes, "；") + "）"
		}
		writeError(w, http.StatusOK, msg)
		return
	}
	contexts := searchContextsWithTargetAndOptions(resources, d.Config.Location, target, parseOpts)
	if len(statusNotes) > 0 {
		writeJSON(w, http.StatusOK, Response{
			Success: true,
			Message: strings.Join(statusNotes, "；"),
			Data:    contexts,
		})
		return
	}
	writeSuccess(w, contexts)
}

func (d Dependencies) selectSearchSiteIDs(sitesParam string) ([]int, error) {
	var loaded []sitesvc.UserSetting
	if d.SiteService != nil {
		loaded = d.SiteService.EnabledSiteSettings()
	}
	if strings.TrimSpace(sitesParam) == "" {
		ids := make([]int, 0, len(loaded))
		for _, s := range loaded {
			if s.Searchable {
				ids = append(ids, s.SiteID)
			}
		}
		return ids, nil
	}
	allowed := make(map[int]struct{})
	orderedAllowed := make([]int, 0)
	for _, raw := range strings.Split(sitesParam, ",") {
		id, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || id <= 0 {
			return nil, errors.New("sites必须是逗号分隔的正整数")
		}
		if _, dup := allowed[id]; !dup {
			allowed[id] = struct{}{}
			orderedAllowed = append(orderedAllowed, id)
		}
	}
	loadedMap := make(map[int]struct{}, len(loaded))
	for _, s := range loaded {
		loadedMap[s.SiteID] = struct{}{}
	}
	selected := make([]int, 0, len(orderedAllowed))
	var missing []int
	for _, id := range orderedAllowed {
		if _, ok := loadedMap[id]; ok {
			selected = append(selected, id)
		} else {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		sort.Ints(missing)
		slog.Warn("搜索跳过不可用站点（站点未启用或未添加）", "missing_sites", missing, "loaded_sites", len(selected))
	}
	return selected, nil
}

func parseSearchPage(value string) int {
	page, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || page < 0 {
		return 0
	}
	return page
}

type searchFilterContext struct {
	requestedGroups []string
	groups          []subscription.V2FilterRuleGroup
	customRules     []subscription.V2CustomFilterRule
	mediaFacts      subscription.V2FilterMedia
	parseOpts       media.Options
}

func (d Dependencies) loadSearchFilterContext(ctx context.Context, target *searchMediaTarget, parseOpts media.Options) searchFilterContext {
	fc := searchFilterContext{parseOpts: parseOpts}
	store := d.userConfigStore()
	if store == nil {
		return fc
	}
	var rawGroups any
	if found, err := store.GetSetting(ctx, "SearchFilterRuleGroups", &rawGroups); err != nil || !found {
		return fc
	}
	fc.requestedGroups = ParseSettingLines(rawGroups)
	if len(fc.requestedGroups) == 0 {
		return fc
	}
	_, _ = store.GetSetting(ctx, "UserFilterRuleGroups", &fc.groups)
	_, _ = store.GetSetting(ctx, "CustomFilterRules", &fc.customRules)
	if target != nil && target.mediaInfo != nil {
		if mType, _ := target.mediaInfo["type"].(string); strings.TrimSpace(mType) != "" {
			fc.mediaFacts.MediaType = strings.TrimSpace(mType)
		}
		if cat, _ := target.mediaInfo["category"].(string); strings.TrimSpace(cat) != "" {
			fc.mediaFacts.Category = strings.TrimSpace(cat)
		}
		if lang, _ := target.mediaInfo["original_language"].(string); strings.TrimSpace(lang) != "" {
			fc.mediaFacts.OriginalLanguage = strings.TrimSpace(lang)
		}
	}
	return fc
}

func (fc searchFilterContext) filterResources(resources []sitesvc.Resource, logger interface{ Warn(string, ...any) }) []sitesvc.Resource {
	if len(fc.requestedGroups) == 0 || len(resources) == 0 {
		return resources
	}
	candidates := make([]subscription.Candidate, len(resources))
	for i, res := range resources {
		candidates[i] = subscription.Candidate{
			Key:      fmt.Sprintf("%d:%s:%d", res.SiteID, res.DownloadID, i),
			Resource: res,
			Parsed:   media.ParseWithSubtitle(res.Title, res.Description, fc.parseOpts),
		}
	}
	filtered, err := subscription.FilterV2Candidates(
		candidates, fc.requestedGroups, fc.groups, fc.customRules, fc.mediaFacts, time.Now(),
	)
	if err != nil {
		if logger != nil {
			logger.Warn("搜索优先级规则组执行失败，回退未过滤结果", "error", err)
		}
		return resources
	}
	out := make([]sitesvc.Resource, len(filtered))
	for i, item := range filtered {
		out[i] = item.Resource
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].PriOrder != out[j].PriOrder {
			return out[i].PriOrder > out[j].PriOrder
		}
		return out[i].Seeders > out[j].Seeders
	})
	return out
}

func searchContexts(resources []sitesvc.Resource, location *time.Location) []map[string]any {
	return searchContextsWithTarget(resources, location, nil)
}

func searchContextsWithTarget(resources []sitesvc.Resource, location *time.Location, target *searchMediaTarget) []map[string]any {
	return searchContextsWithTargetAndOptions(resources, location, target, media.Options{})
}

func searchContextsWithTargetAndOptions(resources []sitesvc.Resource, location *time.Location, target *searchMediaTarget, parseOpts media.Options) []map[string]any {
	items := make([]map[string]any, 0, len(resources))
	for _, resource := range resources {
		parsed := media.ParseWithSubtitle(resource.Title, resource.Description, parseOpts)
		var mediaInfo any
		matchSource := "unknown"
		recognized := false
		isTarget := false
		if target != nil && target.matches(parsed, resource.Title, resource.Description, resource.IMDBID) {
			mediaInfo = target.mediaInfo
			matchSource = "title"
			if target.imdbID != "" && strings.EqualFold(strings.TrimSpace(target.imdbID), strings.TrimSpace(resource.IMDBID)) {
				matchSource = "imdbid"
			}
			recognized = true
			isTarget = true
		}
		dlFactor := 1.0
		if resource.DownloadVolumeFactor != nil {
			dlFactor = *resource.DownloadVolumeFactor
		}
		ulFactor := 1.0
		if resource.UploadVolumeFactor != nil {
			ulFactor = *resource.UploadVolumeFactor
		}
		factorResource := resource
		factorResource.DownloadVolumeFactor = &dlFactor
		factorResource.UploadVolumeFactor = &ulFactor
		items = append(items, map[string]any{
			"meta_info": v2MetaInfo(parsed, resource.Title, resource.Description),
			"torrent_info": map[string]any{
				"title": resource.Title, "description": resource.Description, "site": resource.SiteID, "site_name": resource.Site,
				// 凭据永远不投影到 V2 响应；下载通过服务端资源地址完成。
				"site_cookie": nil, "site_ua": nil, "site_proxy": false, "site_order": resource.SiteOrder, "site_downloader": nil,
				"page_url": resource.DetailURL, "enclosure": localResourceEnclosure(resource),
				"size": resource.SizeBytes, "seeders": resource.Seeders, "peers": resource.Peers, "grabs": resource.Grabs,
				"pubdate": publishedDate(resource.PublishedAt, location), "date_elapsed": elapsed(resource.PublishedAt),
				"imdbid": optionalText(resource.IMDBID), "labels": normalizedLabels(resource.Labels), "category": optionalText(resource.Category), "pri_order": resource.PriOrder,
				"freedate": publishedDate(resource.FreeDate, location), "freedate_diff": freedateDiff(resource.FreeDate, location), "volume_factor": volumeFactor(factorResource), "hit_and_run": resource.HitAndRun,
				"downloadvolumefactor": dlFactor, "uploadvolumefactor": ulFactor,
			},
			"media_info": mediaInfo, "resource_source": "search", "match_source": matchSource,
			"candidate_recognized": recognized, "media_info_is_target": isTarget,
		})
	}
	return items
}

func localResourceEnclosure(resource sitesvc.Resource) string {
	if resource.SiteID <= 0 || strings.TrimSpace(resource.DownloadID) == "" {
		return ""
	}
	return fmt.Sprintf("/api/v1/resource/download/%d/%s", resource.SiteID, url.PathEscape(strings.TrimSpace(resource.DownloadID)))
}

func publishedDate(value time.Time, location *time.Location) any {
	if value.IsZero() {
		return nil
	}
	if location == nil {
		location = time.UTC
	}
	return value.In(location).Format("2006-01-02 15:04:05")
}

func elapsed(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	minutes := int(time.Since(value).Minutes())
	if minutes < 0 {
		return ""
	}
	if minutes < 60 {
		return fmt.Sprintf("%d分钟", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		return fmt.Sprintf("%d小时%d分钟", hours, minutes%60)
	}
	return fmt.Sprintf("%d天%d小时", hours/24, hours%24)
}

func searchAppendEvent(site string, items []map[string]any, finished, total, totalItems int) map[string]any {
	if items == nil {
		items = []map[string]any{}
	}
	value := 100.0
	if total > 0 {
		value = float64(finished) / float64(total) * 100
	}
	return map[string]any{
		"type": "append", "stage": "searching", "value": value,
		"text":  fmt.Sprintf("正在搜索，已完成 %d / %d 个站点 ...", finished, total),
		"items": items, "site": site, "finished": finished, "total": total, "total_items": totalItems,
	}
}

func searchDoneEvent(total int) map[string]any {
	return map[string]any{
		"type": "done", "stage": "done", "value": 100,
		"text": fmt.Sprintf("搜索完成，共 %d 个资源", total), "items": []any{}, "total_items": total,
	}
}

func writeSSEEvent(w http.ResponseWriter, event map[string]any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}
