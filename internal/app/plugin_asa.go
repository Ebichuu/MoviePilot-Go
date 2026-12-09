package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const (
	asaConfigDataKey    = "asa_config"
	asaHistoryDataKey   = "history"
	asaHandledDataKey   = "history_handled"
	asaShareSettingKey  = "SUBSCRIBE_STATISTIC_SHARE"
	asaDefaultUsername  = "自动订阅助手"
	asaTestThrottleSecs = 2.0
)

type asaHistoryRecord struct {
	Unique       string       `json:"unique"`
	CandidateKey string       `json:"candidate_key,omitempty"`
	SourceItem   *asaRankItem `json:"source_item,omitempty"`
	Provider     string       `json:"provider"`
	Title        string       `json:"title"`
	Year         string       `json:"year,omitempty"`
	Type         string       `json:"type,omitempty"`
	TMDBID       *int         `json:"tmdbid"`
	DoubanID     *string      `json:"doubanid"`
	BangumiID    *int         `json:"bangumiid"`
	Poster       string       `json:"poster,omitempty"`
	Season       *int         `json:"season"`
	Status       string       `json:"status"`
	Reason       string       `json:"reason,omitempty"`
	Time         string       `json:"time"`
}

type asaRunState struct {
	ProviderID string `json:"provider_id"`
	Name       string `json:"name"`
	Processed  int    `json:"processed"`
	Started    string `json:"started"`
}

// asaRuntime 1:1 复刻 Aqr-K/Moviepilot-Plugins AutomaticSubscriptionAssistant v0.2.14 后端运行时。
type asaRuntime struct {
	deps pluginExtraDeps

	mu        sync.Mutex
	kvMu      sync.Mutex
	running   map[string]*asaRunState
	testLast  map[string]time.Time
	lastShare *bool
}

func newASARuntime(deps pluginExtraDeps) *asaRuntime {
	return &asaRuntime{
		deps:     deps,
		running:  map[string]*asaRunState{},
		testLast: map[string]time.Time{},
	}
}

func (a *asaRuntime) handleAPI(ctx context.Context, req pluginengine.APIRequest) (pluginengine.APIResponse, error) {
	ep := strings.Trim(strings.TrimSpace(req.Endpoint), "/")
	method := strings.ToUpper(strings.TrimSpace(req.Method))

	switch {
	case method == "GET" && ep == "providers":
		return pluginengine.APIResponse{Status: 200, Data: map[string]any{"providers": asaAllProviderSpecs()}}, nil

	case method == "GET" && ep == "config":
		cfg := a.loadConfig(ctx, req.Data)
		return pluginengine.APIResponse{Status: 200, Data: map[string]any{"config": cfg}}, nil

	case method == "POST" && ep == "config":
		return a.apiSaveConfig(ctx, req.Data, req.Body), nil

	case method == "GET" && ep == "status":
		return pluginengine.APIResponse{Status: 200, Data: a.apiStatus(ctx, req.Data)}, nil

	case method == "POST" && ep == "run":
		pid := strings.TrimSpace(req.Query["provider_id"])
		if pid == "" && req.Body != nil {
			pid = asaAsString(req.Body["provider_id"])
		}
		return pluginengine.APIResponse{Status: 200, Data: a.apiRunProvider(req.Data, pid)}, nil

	case method == "POST" && ep == "providers/test":
		pid := strings.TrimSpace(req.Query["provider_id"])
		if pid == "" && req.Body != nil {
			pid = asaAsString(req.Body["provider_id"])
		}
		return pluginengine.APIResponse{Status: 200, Data: a.apiTestProvider(ctx, req.Data, pid)}, nil

	case method == "GET" && ep == "history":
		return pluginengine.APIResponse{Status: 200, Data: a.apiQueryHistory(ctx, req.Data, req.Query)}, nil

	case method == "DELETE" && ep == "history":
		unique := strings.TrimSpace(req.Query["unique"])
		return pluginengine.APIResponse{Status: 200, Data: a.apiDeleteHistory(ctx, req.Data, unique)}, nil

	case method == "POST" && ep == "history/delete":
		unique := asaAsString(req.Body["unique"])
		return pluginengine.APIResponse{Status: 200, Data: a.apiDeleteHistory(ctx, req.Data, unique)}, nil

	case method == "POST" && ep == "history/batch-delete":
		uniques := asaAsStringList(req.Body["uniques"])
		return pluginengine.APIResponse{Status: 200, Data: a.apiBatchDeleteHistory(ctx, req.Data, uniques)}, nil

	case method == "POST" && ep == "history/recognize":
		unique := asaAsString(req.Body["unique"])
		return pluginengine.APIResponse{Status: 200, Data: a.apiRecognizeHistory(ctx, req.Data, unique)}, nil

	case method == "GET" && ep == "subscribes":
		return pluginengine.APIResponse{Status: 200, Data: a.apiListSubscribes(ctx, req.Data)}, nil

	case method == "POST" && ep == "subscribes/delete":
		return pluginengine.APIResponse{Status: 200, Data: a.apiDeleteSubscribes(ctx, req.Body)}, nil

	case method == "POST" && ep == "subscribes/state":
		return pluginengine.APIResponse{Status: 200, Data: a.apiSetSubscribesState(ctx, req.Body)}, nil

	case method == "GET" && ep == "system/share":
		return pluginengine.APIResponse{Status: 200, Data: map[string]any{"code": 0, "enabled": a.getShareEnabled(ctx)}}, nil

	case method == "POST" && ep == "system/share":
		return pluginengine.APIResponse{Status: 200, Data: a.apiSetShare(ctx, req.Body)}, nil
	}

	return pluginengine.APIResponse{Status: 404, Data: map[string]any{"code": 1, "message": "未知接口: " + ep}}, nil
}

func (a *asaRuntime) runAllEnabled(ctx context.Context, data pluginengine.DataStore) (pluginengine.Result, error) {
	cfg := a.loadConfig(ctx, data)
	providersRaw, _ := cfg["providers"].(map[string]any)
	ran := 0
	totalSubscribed := 0
	for _, spec := range asaAllProviderSpecs() {
		pRaw, _ := providersRaw[spec.ProviderID].(map[string]any)
		if !asaAsBool(pRaw["enabled"], false) {
			continue
		}
		stats, err := a.executeProvider(ctx, data, spec.ProviderID)
		if err != nil {
			if a.deps.Logger != nil {
				a.deps.Logger.Warn("自动订阅助手运行来源失败", "provider", spec.ProviderID, "error", err)
			}
			continue
		}
		ran++
		totalSubscribed += stats["subscribed"]
	}
	if ran == 0 {
		return pluginengine.Result{Message: "当前没有已启用的榜单来源，请在插件配置页开启并保存"}, nil
	}
	return pluginengine.Result{
		Message: fmt.Sprintf("已运行 %d 个启用来源，共新增订阅 %d 条", ran, totalSubscribed),
		Details: map[string]any{"providers_ran": ran, "subscribed": totalSubscribed},
	}, nil
}

func (a *asaRuntime) loadConfig(ctx context.Context, data pluginengine.DataStore) map[string]any {
	defaults := asaBuildDefaultConfig()
	if data == nil {
		return defaults
	}
	var stored map[string]any
	if ok, err := data.Get(ctx, pluginengine.PluginAutoSubscribe, asaConfigDataKey, &stored); err == nil && ok && stored != nil {
		// 补全新增的默认字段与来源，防止前端读到 undefined。
		if g, ok := stored["global"].(map[string]any); ok {
			defG := defaults["global"].(map[string]any)
			for k, v := range defG {
				if _, exists := g[k]; !exists {
					g[k] = v
				}
			}
		} else {
			stored["global"] = defaults["global"]
		}
		defP := defaults["providers"].(map[string]any)
		pMap, ok := stored["providers"].(map[string]any)
		if !ok || pMap == nil {
			stored["providers"] = defP
		} else {
			for pid, dv := range defP {
				if _, exists := pMap[pid]; !exists {
					pMap[pid] = dv
				}
			}
		}
		return stored
	}
	return defaults
}

func (a *asaRuntime) apiSaveConfig(ctx context.Context, data pluginengine.DataStore, body map[string]any) pluginengine.APIResponse {
	if body == nil {
		return pluginengine.APIResponse{Status: 200, Data: map[string]any{"code": 1, "message": "请求体必须为配置对象"}}
	}
	shareEnabled := a.getShareEnabled(ctx)
	if providersCfg, ok := body["providers"].(map[string]any); ok {
		for _, spec := range asaAllProviderSpecs() {
			pconf, ok := providersCfg[spec.ProviderID].(map[string]any)
			if !ok || !asaAsBool(pconf["enabled"], false) {
				continue
			}
			opts, _ := pconf["options"].(map[string]any)
			if !asaProviderHasListening(spec.ProviderID, opts, shareEnabled) {
				pconf["enabled"] = false
			}
		}
	}

	gcfg, _ := body["global"].(map[string]any)
	onlyOnce := asaAsBool(gcfg["onlyonce"], false)
	clearHist := asaAsBool(gcfg["clear"], false)
	if gcfg != nil {
		gcfg["onlyonce"] = false
		gcfg["clear"] = false
	}

	if data != nil {
		if err := data.Set(ctx, pluginengine.PluginAutoSubscribe, asaConfigDataKey, body); err != nil {
			return pluginengine.APIResponse{Status: 200, Data: map[string]any{"code": 1, "message": "保存失败：" + err.Error()}}
		}
		if clearHist {
			a.kvMu.Lock()
			_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHistoryDataKey, []asaHistoryRecord{})
			_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, map[string]any{})
			a.kvMu.Unlock()
		}
	}
	if onlyOnce {
		go func() {
			runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = a.runAllEnabled(runCtx, data)
		}()
	}
	return pluginengine.APIResponse{Status: 200, Data: map[string]any{"code": 0, "message": "保存成功"}}
}

func (a *asaRuntime) apiStatus(ctx context.Context, data pluginengine.DataStore) map[string]any {
	cfg := a.loadConfig(ctx, data)
	gcfg, _ := cfg["global"].(map[string]any)
	pMap, _ := cfg["providers"].(map[string]any)
	specs := asaAllProviderSpecs()
	providers := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		pRaw, _ := pMap[spec.ProviderID].(map[string]any)
		cronStr := asaAsString(pRaw["cron"])
		if cronStr == "" {
			cronStr = spec.DefaultCron
		}
		providers = append(providers, map[string]any{
			"provider_id":   spec.ProviderID,
			"provider_name": spec.ProviderName,
			"enabled":       asaAsBool(pRaw["enabled"], false),
			"cron":          cronStr,
		})
	}

	records := a.readHistory(ctx, data)
	byProvider := map[string]int{}
	byStatus := map[string]int{}
	for _, rec := range records {
		p := rec.Provider
		if p == "" {
			p = "unknown"
		}
		s := rec.Status
		if s == "" {
			s = "unknown"
		}
		byProvider[p]++
		byStatus[s]++
	}

	a.mu.Lock()
	running := make([]asaRunState, 0, len(a.running))
	for _, st := range a.running {
		running = append(running, *st)
	}
	a.mu.Unlock()

	return map[string]any{
		"enabled":   asaAsBool(gcfg["enabled"], false),
		"providers": providers,
		"stats": map[string]any{
			"total":       len(records),
			"by_provider": byProvider,
			"by_status":   byStatus,
		},
		"running": running,
	}
}

func (a *asaRuntime) apiRunProvider(data pluginengine.DataStore, pid string) map[string]any {
	if pid == "" {
		return map[string]any{"code": 1, "message": "缺少 provider_id"}
	}
	spec, ok := asaFindSpec(pid)
	if !ok {
		return map[string]any{"code": 1, "message": "未知来源: " + pid}
	}
	go func() {
		time.Sleep(1 * time.Second)
		runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		_, _ = a.executeProvider(runCtx, data, pid)
	}()
	return map[string]any{"code": 0, "message": fmt.Sprintf("%s 已触发，即将后台运行", spec.ProviderName)}
}

func (a *asaRuntime) apiTestProvider(ctx context.Context, data pluginengine.DataStore, pid string) map[string]any {
	if pid == "" {
		return map[string]any{"code": 1, "message": "缺少 provider_id"}
	}
	spec, ok := asaFindSpec(pid)
	if !ok {
		return map[string]any{"code": 1, "message": "未知来源: " + pid}
	}
	now := time.Now()
	a.mu.Lock()
	if last, exists := a.testLast[pid]; exists && now.Sub(last).Seconds() < asaTestThrottleSecs {
		a.mu.Unlock()
		return map[string]any{"code": 1, "throttled": true, "message": "操作过于频繁，请稍后再试"}
	}
	a.testLast[pid] = now
	a.mu.Unlock()

	cfg := a.loadConfig(ctx, data)
	opts := a.effectiveProviderOptions(cfg, spec)
	opts["use_cache"] = false

	testCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	items, err := a.fetchByProvider(testCtx, pid, opts, 3)
	if err != nil {
		return map[string]any{"code": 0, "ok": false, "message": "连通失败：" + err.Error()}
	}
	if len(items) > 0 {
		return map[string]any{
			"code":    0,
			"ok":      true,
			"count":   len(items),
			"sample":  items[0].Title,
			"message": fmt.Sprintf("连通正常，取到示例：%s", items[0].Title),
		}
	}
	return map[string]any{"code": 0, "ok": false, "count": 0, "message": "已连通但未取到条目（可能暂无数据或配置为空）"}
}

func (a *asaRuntime) executeProvider(ctx context.Context, data pluginengine.DataStore, pid string) (map[string]int, error) {
	spec, ok := asaFindSpec(pid)
	if !ok {
		return nil, fmt.Errorf("未知来源: %s", pid)
	}
	a.mu.Lock()
	a.running[pid] = &asaRunState{
		ProviderID: pid,
		Name:       spec.ProviderName,
		Processed:  0,
		Started:    time.Now().Format("2006-01-02 15:04:05"),
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.running, pid)
		a.mu.Unlock()
	}()

	cfg := a.loadConfig(ctx, data)
	gcfg, _ := cfg["global"].(map[string]any)
	opts := a.effectiveProviderOptions(cfg, spec)
	filts := a.effectiveProviderFilters(cfg, spec)

	items, err := a.fetchByProvider(ctx, pid, opts, 0)
	if err != nil {
		return nil, err
	}

	stats := map[string]int{}
	addedCount := 0
	for idx, item := range items {
		a.mu.Lock()
		if st := a.running[pid]; st != nil {
			st.Processed = idx + 1
		}
		a.mu.Unlock()
		rec := a.processItem(ctx, data, pid, item, gcfg, filts)
		stats[rec.Status]++
		if rec.Status == "subscribed" {
			addedCount++
		}
	}
	if addedCount > 0 && a.deps.JobManager != nil {
		_ = a.deps.JobManager.EnqueueSubscriptionSearchSweep(ctx)
	}
	if asaAsBool(gcfg["notify"], false) && a.deps.Notifier != nil && len(stats) > 0 {
		parts := make([]string, 0, len(stats))
		for k, v := range stats {
			parts = append(parts, fmt.Sprintf("%s:%d", k, v))
		}
		_ = a.deps.Notifier.Send(ctx, notification.Message{
			Type:  notification.TypeSubscribe,
			Title: "自动订阅助手",
			Text:  fmt.Sprintf("%s 运行完成（%s）", spec.ProviderName, strings.Join(parts, "，")),
		})
	}
	return stats, nil
}

func (a *asaRuntime) processItem(
	ctx context.Context,
	data pluginengine.DataStore,
	pid string,
	item asaRankItem,
	gcfg map[string]any,
	filts map[string]any,
) asaHistoryRecord {
	candKey := asaCandidateKey(item)
	if a.isHandled(ctx, data, candKey) {
		return asaHistoryRecord{Status: "already_handled"}
	}

	// 元数据识别（补充 TMDB/Douban/年份/海报/评分）
	recognizedTitle := strings.TrimSpace(item.Title)
	recognizedYear := strings.TrimSpace(item.Year)
	recognizedType := item.TypeHint
	tmdbID := item.TMDBID
	doubanID := strings.TrimSpace(item.DoubanID)
	bangumiID := item.BangumiID
	poster := strings.TrimSpace(item.Poster)
	backdrop := ""
	overview := ""
	vote := asaAsFloat(item.SourceMeta["vote"], 0)

	if a.deps.Metadata != nil && (tmdbID == 0 || poster == "" || recognizedType == "") {
		qType := ""
		if recognizedType == "电影" {
			qType = "movie"
		} else if recognizedType == "电视剧" {
			qType = "tv"
		}
		yearInt, _ := strconv.Atoi(recognizedYear)
		lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		if match, found, err := a.deps.Metadata.Recognize(lookupCtx, metadata.Query{
			Keyword: recognizedTitle,
			Type:    qType,
			Year:    yearInt,
		}); err == nil && found {
			m := match.Media
			if strings.TrimSpace(m.Title) != "" {
				recognizedTitle = strings.TrimSpace(m.Title)
			}
			if m.Year > 0 && recognizedYear == "" {
				recognizedYear = strconv.Itoa(m.Year)
			}
			if recognizedType == "" {
				recognizedType = normalizePluginMediaType(m.Type)
			}
			if strings.EqualFold(m.Source, "themoviedb") {
				if parsedID, err := strconv.Atoi(strings.TrimSpace(m.ID)); err == nil && parsedID > 0 {
					tmdbID = parsedID
				}
			} else if strings.TrimSpace(m.TMDBID) != "" {
				if parsedID, err := strconv.Atoi(strings.TrimSpace(m.TMDBID)); err == nil && parsedID > 0 {
					tmdbID = parsedID
				}
			}
			if poster == "" {
				poster = m.PosterURL
			}
			if backdrop == "" {
				backdrop = m.BackdropURL
			}
			if overview == "" {
				overview = m.Overview
			}
			if vote == 0 && m.VoteAverage > 0 {
				vote = m.VoteAverage
			}
		}
		cancel()
	}
	if a.deps.Metadata != nil && poster == "" && doubanID != "" {
		lookupCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		if detail, dErr := a.deps.Metadata.Detail(lookupCtx, "douban", doubanID); dErr == nil {
			if poster == "" {
				poster = detail.PosterURL
			}
			if backdrop == "" {
				backdrop = detail.BackdropURL
			}
			if overview == "" {
				overview = detail.Overview
			}
			if vote == 0 && detail.VoteAverage > 0 {
				vote = detail.VoteAverage
			}
		}
		cancel()
	}
	if recognizedType == "" {
		recognizedType = "电影"
	}

	unique := asaMediaIdentity(tmdbID, doubanID, bangumiID, recognizedType == "电视剧", item.Season, recognizedTitle, recognizedYear)
	itemCopy := item
	rec := asaHistoryRecord{
		Unique:       unique,
		CandidateKey: candKey,
		SourceItem:   &itemCopy,
		Provider:     pid,
		Title:        recognizedTitle,
		Year:         recognizedYear,
		Type:         recognizedType,
		Poster:       poster,
		Season:       item.Season,
		Time:         time.Now().Format("2006-01-02 15:04:05"),
	}
	if tmdbID > 0 {
		v := tmdbID
		rec.TMDBID = &v
	}
	if doubanID != "" {
		v := doubanID
		rec.DoubanID = &v
	}
	if bangumiID > 0 {
		v := bangumiID
		rec.BangumiID = &v
	}

	// 1) 过滤条件检查（media_type / year / vote）
	if mt := asaAsString(filts["media_type"]); mt != "" && mt != "all" {
		want := "电影"
		if mt == "tv" || mt == "电视剧" {
			want = "电视剧"
		}
		if recognizedType != want {
			rec.Status = "filtered"
			rec.Reason = "类型不匹配"
			a.recordHistory(ctx, data, rec)
			return rec
		}
	}
	if minYear := asaAsInt(filts["year"], 0); minYear > 0 {
		y, _ := strconv.Atoi(recognizedYear)
		if y > 0 && y < minYear {
			rec.Status = "filtered"
			rec.Reason = fmt.Sprintf("年份 %d < %d", y, minYear)
			a.recordHistory(ctx, data, rec)
			return rec
		}
	}
	if minVote := asaAsFloat(filts["vote"], 0); minVote > 0 && vote > 0 && vote < minVote {
		rec.Status = "filtered"
		rec.Reason = fmt.Sprintf("评分 %.1f < %.1f", vote, minVote)
		a.recordHistory(ctx, data, rec)
		return rec
	}

	// 2) 未识别保护
	if tmdbID == 0 && doubanID == "" && bangumiID == 0 {
		rec.Status = "unrecognized"
		rec.Reason = "未识别到有效媒体 ID"
		a.recordHistory(ctx, data, rec)
		return rec
	}

	// 3) 已有订阅查重
	mediaSource := "themoviedb"
	mediaID := ""
	switch {
	case tmdbID > 0:
		mediaSource = "themoviedb"
		mediaID = strconv.Itoa(tmdbID)
	case doubanID != "":
		mediaSource = "douban"
		mediaID = doubanID
	case bangumiID > 0:
		mediaSource = "bangumi"
		mediaID = strconv.Itoa(bangumiID)
	}
	if a.deps.Store != nil {
		if subs, err := a.deps.Store.ListSubscriptions(ctx, "", true); err == nil {
			for _, sub := range subs {
				sameID := strings.EqualFold(sub.MediaSource, mediaSource) && sub.MediaID == mediaID
				sameTitle := strings.EqualFold(strings.TrimSpace(sub.Name), recognizedTitle) && strings.TrimSpace(sub.Year) == recognizedYear
				if !sameID && !sameTitle {
					continue
				}
				if recognizedType == "电视剧" && item.Season != nil && sub.Season != nil && *sub.Season != *item.Season {
					continue
				}
				rec.Status = "subscription_exists"
				rec.Reason = "订阅已存在"
				a.recordHistory(ctx, data, rec)
				return rec
			}
		}
	}

	// 4) 媒体库已存在查重（受 global.exist_ok 控制）
	existOK := asaAsBool(gcfg["exist_ok"], true)
	if !existOK && a.deps.MediaServers != nil {
		if _, exists, err := a.deps.MediaServers.FindLocalMediaServerItem(ctx, httpapi.LocalMediaExistsQuery{
			TMDBID: int64(tmdbID),
			Title:  recognizedTitle,
			Year:   recognizedYear,
			Type:   recognizedType,
		}); err == nil && exists {
			rec.Status = "media_exists"
			rec.Reason = "媒体库已存在"
			a.recordHistory(ctx, data, rec)
			return rec
		}
	}

	// 5) 落地创建订阅
	if a.deps.Store == nil {
		rec.Status = "error"
		rec.Reason = "数据库未初始化"
		a.recordHistory(ctx, data, rec)
		return rec
	}
	username := asaAsString(gcfg["username"])
	if username == "" {
		username = asaDefaultUsername
	}
	seasonPtr := item.Season
	if recognizedType == "电视剧" && seasonPtr == nil {
		s := 1
		seasonPtr = &s
	}
	subCfg := map[string]any{
		"source_plugin": "AutomaticSubscriptionAssistant",
		"provider":      pid,
		"poster":        poster,
	}
	if backdrop != "" {
		subCfg["backdrop"] = backdrop
	}
	if overview != "" {
		subCfg["description"] = overview
	}
	if vote > 0 {
		subCfg["vote"] = vote
	}
	subID, err := a.deps.Store.CreateSubscription(ctx, database.NewSubscription{
		Username:    username,
		Name:        recognizedTitle,
		MediaType:   recognizedType,
		Year:        recognizedYear,
		Season:      seasonPtr,
		MediaSource: mediaSource,
		MediaID:     mediaID,
		State:       subscription.PendingSearch,
		Config:      subCfg,
	})
	if err != nil {
		rec.Status = "error"
		rec.Reason = "创建订阅失败：" + err.Error()
		a.recordHistory(ctx, data, rec)
		return rec
	}
	rec.Status = "subscribed"
	rec.Reason = fmt.Sprintf("订阅 #%d", subID)
	a.recordHistory(ctx, data, rec)
	return rec
}

func (a *asaRuntime) fetchByProvider(ctx context.Context, pid string, opts map[string]any, limit int) ([]asaRankItem, error) {
	switch pid {
	case "douban":
		return asaFetchDouban(ctx, a.deps, opts, limit)
	case "maoyan":
		return asaFetchMaoyan(ctx, a.deps, opts, limit)
	case "popular":
		return asaFetchPopular(ctx, a.deps, opts, a.getShareEnabled(ctx), limit)
	case "mikan":
		return asaFetchMikan(ctx, a.deps, opts, limit)
	case "netflix":
		return asaFetchNetflix(ctx, a.deps, opts, limit)
	default:
		return nil, fmt.Errorf("未知来源: %s", pid)
	}
}

func (a *asaRuntime) effectiveProviderOptions(cfg map[string]any, spec asaProviderSpec) map[string]any {
	out := make(map[string]any, len(spec.OptionsSchema))
	for _, f := range spec.OptionsSchema {
		out[f.Key] = f.Default
	}
	if pMap, ok := cfg["providers"].(map[string]any); ok {
		if pRaw, ok := pMap[spec.ProviderID].(map[string]any); ok {
			if opts, ok := pRaw["options"].(map[string]any); ok {
				for k, v := range opts {
					out[k] = v
				}
			}
		}
	}
	return out
}

func (a *asaRuntime) effectiveProviderFilters(cfg map[string]any, spec asaProviderSpec) map[string]any {
	out := make(map[string]any, len(spec.FiltersSchema))
	for _, f := range spec.FiltersSchema {
		out[f.Key] = f.Default
	}
	if pMap, ok := cfg["providers"].(map[string]any); ok {
		if pRaw, ok := pMap[spec.ProviderID].(map[string]any); ok {
			if filts, ok := pRaw["filters"].(map[string]any); ok {
				for k, v := range filts {
					out[k] = v
				}
			}
		}
	}
	return out
}

// =========================================================================
// History & Subscribes & System Share APIs
// =========================================================================

func (a *asaRuntime) readHistory(ctx context.Context, data pluginengine.DataStore) []asaHistoryRecord {
	if data == nil {
		return []asaHistoryRecord{}
	}
	var records []asaHistoryRecord
	if ok, err := data.Get(ctx, pluginengine.PluginAutoSubscribe, asaHistoryDataKey, &records); err == nil && ok && records != nil {
		return records
	}
	return []asaHistoryRecord{}
}

func (a *asaRuntime) isHandled(ctx context.Context, data pluginengine.DataStore, key string) bool {
	if data == nil || key == "" {
		return false
	}
	a.kvMu.Lock()
	defer a.kvMu.Unlock()
	var handled map[string]any
	if ok, err := data.Get(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, &handled); err == nil && ok {
		if _, exists := handled[key]; exists {
			return true
		}
	}
	return false
}

func (a *asaRuntime) recordHistory(ctx context.Context, data pluginengine.DataStore, rec asaHistoryRecord) {
	if data == nil {
		return
	}
	a.kvMu.Lock()
	defer a.kvMu.Unlock()
	records := a.readHistory(ctx, data)
	isPositive := rec.Status == "subscribed" || rec.Status == "media_exists" || rec.Status == "subscription_exists"
	if isPositive {
		handled := map[string]any{}
		_, _ = data.Get(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, &handled)
		handled[rec.Unique] = map[string]any{"canonical": rec.Unique, "provider": rec.Provider}
		if rec.CandidateKey != "" {
			handled[rec.CandidateKey] = map[string]any{"canonical": rec.Unique, "provider": rec.Provider}
		}
		_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, handled)
	}
	next := make([]asaHistoryRecord, 0, len(records)+1)
	for _, row := range records {
		if row.Unique == rec.Unique {
			if row.Status == "subscribed" || row.Status == "media_exists" || row.Status == "subscription_exists" {
				return
			}
			continue
		}
		next = append(next, row)
	}
	next = append(next, rec)
	_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHistoryDataKey, next)
}

func (a *asaRuntime) apiQueryHistory(ctx context.Context, data pluginengine.DataStore, q map[string]string) map[string]any {
	records := a.readHistory(ctx, data)
	provFilter := asaMultiSet(q["provider"])
	statusFilter := asaMultiSet(q["status"])
	typeFilter := asaMultiSet(q["mtype"])
	kw := strings.ToLower(strings.TrimSpace(q["keyword"]))
	yearMin, hasYMin := asaOptInt(q["year_min"])
	yearMax, hasYMax := asaOptInt(q["year_max"])
	page := asaAsInt(q["page"], 1)
	if page < 1 {
		page = 1
	}
	count := asaAsInt(q["count"], 50)
	if count < 1 {
		count = 50
	}

	filtered := make([]asaHistoryRecord, 0, len(records))
	for _, r := range records {
		if provFilter != nil && !provFilter[r.Provider] {
			continue
		}
		if statusFilter != nil && !statusFilter[r.Status] {
			continue
		}
		if typeFilter != nil && !typeFilter[r.Type] {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(r.Title), kw) {
			continue
		}
		if hasYMin || hasYMax {
			y, err := strconv.Atoi(strings.TrimSpace(r.Year))
			if err != nil {
				continue
			}
			if hasYMin && y < yearMin {
				continue
			}
			if hasYMax && y > yearMax {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	// 按时间倒序
	for i := 0; i < len(filtered)-1; i++ {
		for j := i + 1; j < len(filtered); j++ {
			if filtered[j].Time > filtered[i].Time {
				filtered[i], filtered[j] = filtered[j], filtered[i]
			}
		}
	}
	total := len(filtered)
	start := (page - 1) * count
	if start >= total {
		return map[string]any{"list": []asaHistoryRecord{}, "total": total, "page": page, "count": count}
	}
	end := min(start+count, total)
	return map[string]any{"list": filtered[start:end], "total": total, "page": page, "count": count}
}

func (a *asaRuntime) apiDeleteHistory(ctx context.Context, data pluginengine.DataStore, unique string) map[string]any {
	if unique == "" {
		return map[string]any{"code": 1, "message": "缺少 unique"}
	}
	res := a.apiBatchDeleteHistory(ctx, data, []string{unique})
	if removed, _ := res["removed"].(int); removed > 0 {
		return map[string]any{"code": 0, "message": "删除成功"}
	}
	return map[string]any{"code": 1, "message": "未找到该记录"}
}

func (a *asaRuntime) apiBatchDeleteHistory(ctx context.Context, data pluginengine.DataStore, uniques []string) map[string]any {
	if len(uniques) == 0 {
		return map[string]any{"code": 1, "message": "缺少 uniques 列表"}
	}
	if data == nil {
		return map[string]any{"code": 0, "message": "已删除 0 条", "removed": 0}
	}
	targets := map[string]bool{}
	for _, u := range uniques {
		if u != "" {
			targets[u] = true
		}
	}
	a.kvMu.Lock()
	defer a.kvMu.Unlock()
	records := a.readHistory(ctx, data)
	remaining := make([]asaHistoryRecord, 0, len(records))
	for _, r := range records {
		if targets[r.Unique] {
			continue
		}
		remaining = append(remaining, r)
	}
	removed := len(records) - len(remaining)
	if removed > 0 {
		_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHistoryDataKey, remaining)
	}
	handled := map[string]any{}
	if ok, err := data.Get(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, &handled); err == nil && ok {
		for k, v := range handled {
			canonical := ""
			if m, ok := v.(map[string]any); ok {
				canonical = asaAsString(m["canonical"])
			}
			if targets[k] || targets[canonical] {
				delete(handled, k)
			}
		}
		_ = data.Set(ctx, pluginengine.PluginAutoSubscribe, asaHandledDataKey, handled)
	}
	return map[string]any{"code": 0, "message": fmt.Sprintf("已删除 %d 条", removed), "removed": removed}
}

func (a *asaRuntime) apiRecognizeHistory(ctx context.Context, data pluginengine.DataStore, unique string) map[string]any {
	if unique == "" {
		return map[string]any{"code": 1, "message": "缺少 unique"}
	}
	records := a.readHistory(ctx, data)
	var target *asaHistoryRecord
	for i := range records {
		if records[i].Unique == unique {
			target = &records[i]
			break
		}
	}
	if target == nil {
		return map[string]any{"code": 1, "message": "未找到该记录"}
	}
	item := asaRankItem{
		Title:    target.Title,
		Year:     target.Year,
		TypeHint: target.Type,
		Season:   target.Season,
		Poster:   target.Poster,
	}
	if target.SourceItem != nil {
		item = *target.SourceItem
	}
	cfg := a.loadConfig(ctx, data)
	gcfg, _ := cfg["global"].(map[string]any)
	spec, _ := asaFindSpec(target.Provider)
	filts := a.effectiveProviderFilters(cfg, spec)
	outcome := a.processItem(ctx, data, target.Provider, item, gcfg, filts)
	if outcome.Unique != unique && outcome.Unique != "" {
		a.apiBatchDeleteHistory(ctx, data, []string{unique})
	}
	return map[string]any{"code": 0, "status": outcome.Status, "reason": outcome.Reason, "message": "重新识别完成"}
}

func (a *asaRuntime) apiListSubscribes(ctx context.Context, data pluginengine.DataStore) map[string]any {
	if a.deps.Store == nil {
		return map[string]any{"list": []any{}, "total": 0}
	}
	cfg := a.loadConfig(ctx, data)
	gcfg, _ := cfg["global"].(map[string]any)
	username := asaAsString(gcfg["username"])
	if username == "" {
		username = asaDefaultUsername
	}
	all, err := a.deps.Store.ListSubscriptions(ctx, "", true)
	if err != nil {
		return map[string]any{"list": []any{}, "total": 0, "message": "读取失败：" + err.Error()}
	}
	rows := make([]map[string]any, 0)
	for _, sub := range all {
		sourcePlugin, _ := sub.Config["source_plugin"].(string)
		if sub.Username != username && sourcePlugin != "AutomaticSubscriptionAssistant" && sourcePlugin != pluginengine.PluginAutoSubscribe {
			continue
		}
		v2 := sub.V2()
		rows = append(rows, map[string]any{
			"id":            v2["id"],
			"name":          v2["name"],
			"year":          v2["year"],
			"type":          v2["type"],
			"tmdbid":        v2["tmdbid"],
			"doubanid":      v2["doubanid"],
			"bangumiid":     v2["bangumiid"],
			"season":        v2["season"],
			"poster":        v2["poster"],
			"state":         v2["state"],
			"total_episode": v2["total_episode"],
			"lack_episode":  v2["lack_episode"],
			"date":          v2["date"],
			"last_update":   v2["last_update"],
		})
	}
	return map[string]any{"list": rows, "total": len(rows)}
}

func (a *asaRuntime) apiDeleteSubscribes(ctx context.Context, body map[string]any) map[string]any {
	ids := asaInt64List(body["ids"])
	if len(ids) == 0 {
		return map[string]any{"code": 1, "message": "缺少 ids 列表"}
	}
	okCnt, failCnt := 0, 0
	okIDs := []int64{}
	failIDs := []int64{}
	for _, id := range ids {
		deleted, err := a.deps.Store.DeleteSubscription(ctx, id, "", true)
		if err != nil || !deleted {
			failCnt++
			failIDs = append(failIDs, id)
		} else {
			okCnt++
			okIDs = append(okIDs, id)
		}
	}
	msg := fmt.Sprintf("已退订 %d 个", okCnt)
	if failCnt > 0 {
		msg += fmt.Sprintf("，%d 个失败", failCnt)
	}
	return map[string]any{"code": 0, "message": msg, "ok": okCnt, "failed": failCnt, "ok_ids": okIDs, "failed_ids": failIDs}
}

func (a *asaRuntime) apiSetSubscribesState(ctx context.Context, body map[string]any) map[string]any {
	ids := asaInt64List(body["ids"])
	state := strings.TrimSpace(asaAsString(body["state"]))
	if len(ids) == 0 {
		return map[string]any{"code": 1, "message": "缺少 ids 列表"}
	}
	if state != "R" && state != "P" && state != "S" {
		return map[string]any{"code": 1, "message": "非法订阅状态: " + state}
	}
	okCnt, failCnt := 0, 0
	okIDs := []int64{}
	failIDs := []int64{}
	for _, id := range ids {
		if err := a.deps.Store.SetSubscriptionV2State(ctx, id, "", true, state); err != nil {
			failCnt++
			failIDs = append(failIDs, id)
		} else {
			okCnt++
			okIDs = append(okIDs, id)
		}
	}
	label := "恢复"
	if state == "S" {
		label = "暂停"
	}
	msg := fmt.Sprintf("已%s %d 个", label, okCnt)
	if failCnt > 0 {
		msg += fmt.Sprintf("，%d 个失败", failCnt)
	}
	return map[string]any{"code": 0, "message": msg, "ok": okCnt, "failed": failCnt, "ok_ids": okIDs, "failed_ids": failIDs}
}

func (a *asaRuntime) getShareEnabled(ctx context.Context) bool {
	if a.deps.Store != nil {
		var val bool
		if found, err := a.deps.Store.GetSetting(ctx, asaShareSettingKey, &val); err == nil && found {
			return val
		}
	}
	// Go 版默认开启热门订阅数据共享（与 /api/v1/subscribe/popular 开箱可用保持一致）。
	return true
}

func (a *asaRuntime) apiSetShare(ctx context.Context, body map[string]any) map[string]any {
	if body == nil {
		return map[string]any{"code": 1, "message": "缺少 enabled"}
	}
	raw, exists := body["enabled"]
	if !exists {
		return map[string]any{"code": 1, "message": "缺少 enabled"}
	}
	enabled := asaAsBool(raw, true)
	if a.deps.Store != nil {
		if err := a.deps.Store.SetSetting(ctx, asaShareSettingKey, enabled, false); err != nil {
			return map[string]any{"code": 1, "enabled": a.getShareEnabled(ctx), "message": "设置失败：" + err.Error()}
		}
	}
	return map[string]any{"code": 0, "enabled": enabled, "message": "已更新"}
}

func asaFindSpec(pid string) (asaProviderSpec, bool) {
	for _, s := range asaAllProviderSpecs() {
		if s.ProviderID == pid {
			return s, true
		}
	}
	return asaProviderSpec{}, false
}

func asaCandidateKey(item asaRankItem) string {
	clean := map[string]any{
		"title":      strings.ToLower(strings.TrimSpace(item.Title)),
		"year":       item.Year,
		"type_hint":  item.TypeHint,
		"douban_id":  item.DoubanID,
		"tmdb_id":    item.TMDBID,
		"bangumi_id": item.BangumiID,
		"season":     item.Season,
	}
	raw, _ := json.Marshal(clean)
	sum := sha256.Sum256(raw)
	return "candidate:" + hex.EncodeToString(sum[:])
}

func asaMediaIdentity(tmdbID int, doubanID string, bangumiID int, isTV bool, season *int, title, year string) string {
	if tmdbID > 0 {
		if isTV {
			if season != nil {
				return fmt.Sprintf("tmdb:tv:%d:s%d", tmdbID, *season)
			}
			return fmt.Sprintf("tmdb:tv:%d", tmdbID)
		}
		return fmt.Sprintf("tmdb:movie:%d", tmdbID)
	}
	if doubanID != "" {
		if isTV {
			if season != nil {
				return fmt.Sprintf("douban:tv:%s:s%d", doubanID, *season)
			}
			return fmt.Sprintf("douban:tv:%s", doubanID)
		}
		return fmt.Sprintf("douban:%s", doubanID)
	}
	if bangumiID > 0 {
		if isTV {
			if season != nil {
				return fmt.Sprintf("bangumi:tv:%d:s%d", bangumiID, *season)
			}
			return fmt.Sprintf("bangumi:tv:%d", bangumiID)
		}
		return fmt.Sprintf("bangumi:%d", bangumiID)
	}
	return fmt.Sprintf("name:%s:%s", strings.ToLower(strings.TrimSpace(title)), strings.TrimSpace(year))
}

func asaMultiSet(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(p); s != "" {
			out[s] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func asaOptInt(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

func asaInt64List(raw any) []int64 {
	var out []int64
	switch t := raw.(type) {
	case []any:
		for _, v := range t {
			if n := asaAsInt(v, 0); n > 0 {
				out = append(out, int64(n))
			}
		}
	case []int64:
		out = append(out, t...)
	case []int:
		for _, v := range t {
			out = append(out, int64(v))
		}
	}
	return out
}

func normalizePluginMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "series", "show", "anime", "电视剧", "剧集", "番剧", "动漫":
		return "电视剧"
	case "movie", "film", "电影":
		return "电影"
	default:
		return ""
	}
}
