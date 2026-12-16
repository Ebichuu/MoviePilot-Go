package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const workflowRuntimeTimeLayout = "2006-01-02 15:04:05"

type workflowStore interface {
	ListWorkflows(ctx context.Context) ([]workflow.Workflow, error)
	GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error)
	GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error)
	CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error)
	UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error)
	DeleteWorkflow(ctx context.Context, id int) (bool, error)
	DeleteWorkflowCache(ctx context.Context, id int) error
	SetWorkflowState(ctx context.Context, id int, state string) error
	StartWorkflow(ctx context.Context, id int) error
	SucceedWorkflow(ctx context.Context, id int, result, lastTime string) error
	FailWorkflow(ctx context.Context, id int, result, lastTime string) error
	ResetWorkflow(ctx context.Context, id int, resetCount bool) error
	StepWorkflow(ctx context.Context, id int, completedActionID string, contextMap, executionState map[string]any) error
	ListEnabledEventWorkflows(ctx context.Context) ([]workflow.Workflow, error)
	ListEnabledTimerWorkflows(ctx context.Context) ([]workflow.Workflow, error)
}

type workflowActionServices struct {
	Downloads       *downloadRuntime
	Subscriptions   *database.Store
	Notifications   notification.Sender
	Discover        *metadata.Discover
	Metadata        *metadata.Coordinator
	Scraper         httpapi.ManualScraper
	Storage         storage.Provider
	LocalMediaIndex httpapi.LocalMediaIndexSource
	DirMonitor      *directoryMonitor
	NamingTemplates func() organization.NamingTemplates
	DefaultUsername string
	ProxyHost       string
}

type workflowShareCacheEntry struct {
	items     []workflow.WorkflowShare
	fetchedAt time.Time
}

type workflowRuntime struct {
	store    workflowStore
	registry *workflow.Registry
	plugins  *pluginengine.Registry
	services workflowActionServices
	bus      *events.Bus
	logger   *slog.Logger

	stopMu       sync.RWMutex
	stoppedIDs   map[int]bool
	eventMu      sync.RWMutex
	eventRoutes  map[string][]int // event_type -> workflow IDs
	timerMu      sync.Mutex
	lastTickMin  map[int]int64 // workflow ID -> unix minute last triggered
	shareCacheMu sync.Mutex
	shareCache   map[string]workflowShareCacheEntry
}

func (r *workflowRuntime) SetPluginRegistry(plugins *pluginengine.Registry) {
	if r == nil {
		return
	}
	r.plugins = plugins
}

func (r *workflowRuntime) SetActionServices(svc workflowActionServices) {
	if r == nil {
		return
	}
	r.services = svc
}

func newWorkflowRuntime(
	store workflowStore,
	bus *events.Bus,
	siteSvc *siteservice.DefaultService,
	logger *slog.Logger,
) *workflowRuntime {
	if logger == nil {
		logger = slog.Default()
	}
	rt := &workflowRuntime{
		store:       store,
		bus:         bus,
		logger:      logger,
		stoppedIDs:  make(map[int]bool),
		eventRoutes: make(map[string][]int),
		lastTickMin: make(map[int]int64),
	}
	deps := &workflow.ActionDependencies{
		FetchMedias: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.fetchWorkflowMedias(context.Background(), env)
		},
		FetchRSS: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.fetchWorkflowRSS(context.Background(), env, siteSvc)
		},
		AddDownloads: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.addWorkflowDownloads(context.Background(), env, siteSvc)
		},
		TransferFiles: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.transferWorkflowFiles(context.Background(), env)
		},
		ScrapeFiles: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.scrapeWorkflowFiles(context.Background(), env)
		},
		FetchTorrents: func(env *workflow.ActionEnv) ([]any, error) {
			if siteSvc == nil {
				return nil, errors.New("站点搜索服务不可用")
			}
			searchType := strings.ToLower(strings.TrimSpace(env.ParamString("search_type")))
			if searchType == "" {
				searchType = "keyword"
			}
			filterYear := strings.TrimSpace(env.ParamString("year"))
			filterType := strings.TrimSpace(env.ParamString("type"))
			filterSeason := env.ParamInt("season")
			matchMedia := env.ParamBool("match_media")
			siteIDs := env.ParamIntSlice("sites")
			if len(siteSvc.EnabledSiteSettings()) == 0 {
				return []any{}, nil
			}

			type searchTarget struct {
				keyword string
				year    string
				mtype   string
				season  int
			}
			var targets []searchTarget
			if searchType == "media" {
				for _, raw := range env.List("medias") {
					m, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					title, _ := m["title"].(string)
					title = strings.TrimSpace(title)
					if title == "" {
						continue
					}
					y, _ := m["year"].(string)
					if strings.TrimSpace(y) == "" {
						y = filterYear
					}
					mt, _ := m["type"].(string)
					if strings.TrimSpace(mt) == "" {
						mt = filterType
					}
					sn := filterSeason
					if sn <= 0 {
						if s, ok := anyToInt(m["season"]); ok && s > 0 {
							sn = s
						}
					}
					targets = append(targets, searchTarget{keyword: title, year: strings.TrimSpace(y), mtype: strings.TrimSpace(mt), season: sn})
				}
			} else {
				keyword := strings.TrimSpace(env.ParamString("name"))
				if keyword != "" {
					targets = append(targets, searchTarget{
						keyword: keyword,
						year:    filterYear,
						mtype:   filterType,
						season:  filterSeason,
					})
				}
			}
			if len(targets) == 0 {
				return []any{}, nil
			}

			seen := make(map[string]struct{})
			out := make([]any, 0)
			for _, tgt := range targets {
				kw := tgt.keyword
				if tgt.season > 0 {
					kw = fmt.Sprintf("%s S%02d", kw, tgt.season)
				}
				siteResults, err := siteSvc.Search(context.Background(), sitesvc.SearchRequest{
					Keyword: kw,
					SiteIDs: siteIDs,
					Page:    0,
					Limit:   50,
				}, nil)
				if err != nil {
					return nil, err
				}
				var resources []sitesvc.Resource
				for _, sr := range siteResults {
					if !sr.Status.IsFailure() {
						resources = append(resources, sr.Resources...)
					}
				}
				for _, res := range resources {
					parsed := media.Parse(res.Title, media.Options{})
					if tgt.year != "" && parsed.Year != "" && parsed.Year != tgt.year {
						continue
					}
					if tgt.mtype != "" && parsed.Type != "" && parsed.Type != media.TypeUnknown {
						wantTV := strings.EqualFold(tgt.mtype, "tv") || tgt.mtype == "电视剧"
						wantMovie := strings.EqualFold(tgt.mtype, "movie") || tgt.mtype == "电影"
						if (wantTV && parsed.Type != media.TypeTV) || (wantMovie && parsed.Type != media.TypeMovie) {
							continue
						}
					}
					if tgt.season > 0 && parsed.BeginSeason > 0 && parsed.BeginSeason != tgt.season {
						continue
					}
					dedupKey := res.DownloadURL
					if dedupKey == "" {
						dedupKey = fmt.Sprintf("%d:%s", res.SiteID, res.Title)
					}
					if _, dup := seen[dedupKey]; dup {
						continue
					}
					seen[dedupKey] = struct{}{}
					entry := map[string]any{
						"site":        res.SiteID,
						"site_name":   res.Site,
						"title":       res.Title,
						"description": res.Description,
						"enclosure":   res.DownloadURL,
						"page_url":    res.DetailURL,
						"size":        res.SizeBytes,
						"seeders":     res.Seeders,
						"pubdate":     res.PublishedAt.Format(workflowRuntimeTimeLayout),
					}
					if matchMedia {
						rt.enrichTorrentMediaInfo(context.Background(), entry, parsed)
					}
					out = append(out, entry)
				}
			}
			return out, nil
		},
		FilterTorrentRuleGroups: func(env *workflow.ActionEnv, torrents []any) ([]any, error) {
			requestedGroups := env.ParamStringSlice("rule_groups")
			if len(requestedGroups) == 0 || len(torrents) == 0 || rt.services.Subscriptions == nil {
				return torrents, nil
			}
			var groups []subscription.V2FilterRuleGroup
			_, _ = rt.services.Subscriptions.GetSetting(context.Background(), "UserFilterRuleGroups", &groups)
			var customRules []subscription.V2CustomFilterRule
			_, _ = rt.services.Subscriptions.GetSetting(context.Background(), "CustomFilterRules", &customRules)
			if len(groups) == 0 {
				return torrents, nil
			}
			candidates := make([]subscription.Candidate, 0, len(torrents))
			byKey := make(map[string]any, len(torrents))
			for idx, raw := range torrents {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				title, _ := item["title"].(string)
				desc, _ := item["description"].(string)
				enclosure, _ := item["enclosure"].(string)
				siteName, _ := item["site_name"].(string)
				sizeVal, _ := anyToInt64(item["size"])
				seeders, _ := anyToInt(item["seeders"])
				key := fmt.Sprintf("wf-cand-%d", idx)
				byKey[key] = raw
				candidates = append(candidates, subscription.Candidate{
					Key: key,
					Resource: sitesvc.Resource{
						Site:        siteName,
						Title:       title,
						Description: desc,
						DownloadURL: enclosure,
						SizeBytes:   sizeVal,
						Seeders:     seeders,
					},
					Parsed: media.Parse(title, media.Options{}),
				})
			}
			filtered, err := subscription.FilterV2Candidates(
				candidates,
				requestedGroups,
				groups,
				customRules,
				subscription.V2FilterMedia{},
				time.Now(),
			)
			if err != nil {
				return nil, err
			}
			out := make([]any, 0, len(filtered))
			for _, c := range filtered {
				if orig, ok := byKey[c.Key]; ok {
					out = append(out, orig)
				}
			}
			return out, nil
		},
		FetchDownloads: func(env *workflow.ActionEnv) ([]any, error) {
			if rt.services.Downloads == nil {
				return nil, errors.New("下载器运行时未配置")
			}
			tasks, err := rt.services.Downloads.ListDownloading(context.Background(), "")
			if err != nil {
				return nil, err
			}
			filterIDs := make(map[string]struct{})
			for _, raw := range env.List("downloads") {
				if m, ok := raw.(map[string]any); ok {
					for _, k := range []string{"download_id", "hash"} {
						if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
							filterIDs[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
						}
					}
				}
			}
			out := make([]any, 0, len(tasks))
			for _, t := range tasks {
				if len(filterIDs) > 0 {
					_, matchHash := filterIDs[strings.ToLower(strings.TrimSpace(t.Task.Hash))]
					if !matchHash {
						continue
					}
				}
				completed := strings.EqualFold(t.Task.State, "completed") ||
					strings.EqualFold(t.Task.State, "seeding") ||
					t.Task.ProgressPercent >= 100
				out = append(out, map[string]any{
					"downloader":  t.Downloader,
					"download_id": t.Task.Hash,
					"hash":        t.Task.Hash,
					"title":       t.Task.Title,
					"path":        t.Task.SavePath,
					"state":       t.Task.State,
					"progress":    t.Task.ProgressPercent,
					"completed":   completed,
				})
			}
			return out, nil
		},
		AddSubscribes: func(env *workflow.ActionEnv) ([]any, error) {
			if rt.services.Subscriptions == nil {
				return nil, errors.New("订阅存储未配置")
			}
			medias := env.List("medias")
			username := strings.TrimSpace(rt.services.DefaultUsername)
			if username == "" {
				username = "admin"
			}
			added := make([]any, 0, len(medias))
			for _, raw := range medias {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				title, _ := m["title"].(string)
				title = strings.TrimSpace(title)
				if title == "" {
					continue
				}
				mtype := "电影"
				if rawType, _ := m["type"].(string); strings.EqualFold(strings.TrimSpace(rawType), "tv") || strings.TrimSpace(rawType) == "电视剧" {
					mtype = "电视剧"
				}
				var mediaID string
				if id, ok := anyToInt(m["tmdb_id"]); ok && id > 0 {
					mediaID = strconv.Itoa(id)
				}
				var season *int
				if s, ok := anyToInt(m["season"]); ok && s > 0 {
					sv := s
					season = &sv
				}
				subCfg := map[string]any{}
				for _, imgKey := range []string{"poster", "poster_path"} {
					if p, _ := m[imgKey].(string); strings.TrimSpace(p) != "" {
						subCfg["poster"] = strings.TrimSpace(p)
						break
					}
				}
				for _, bgKey := range []string{"backdrop", "backdrop_path"} {
					if b, _ := m[bgKey].(string); strings.TrimSpace(b) != "" {
						subCfg["backdrop"] = strings.TrimSpace(b)
						break
					}
				}
				if rt.services.Metadata != nil && mediaID != "" && (subCfg["poster"] == nil || subCfg["backdrop"] == nil) {
					prefix := "movie:"
					if mtype == "电视剧" {
						prefix = "tv:"
					}
					if detail, dErr := rt.services.Metadata.Detail(context.Background(), "themoviedb", prefix+mediaID); dErr == nil {
						if subCfg["poster"] == nil && strings.TrimSpace(detail.PosterURL) != "" {
							subCfg["poster"] = strings.TrimSpace(detail.PosterURL)
						}
						if subCfg["backdrop"] == nil && strings.TrimSpace(detail.BackdropURL) != "" {
							subCfg["backdrop"] = strings.TrimSpace(detail.BackdropURL)
						}
					}
				}
				subID, err := rt.services.Subscriptions.CreateSubscription(context.Background(), database.NewSubscription{
					Username:    username,
					Name:        title,
					MediaType:   mtype,
					Season:      season,
					MediaSource: "themoviedb",
					MediaID:     mediaID,
					State:       subscription.PendingSearch,
					Config:      subCfg,
				})
				if err != nil {
					continue
				}
				added = append(added, map[string]any{"id": subID, "name": title, "type": mtype})
				if bus != nil {
					bus.Publish(events.Event{
						Type:     events.TypeSubscribeAdded,
						Username: username,
						Payload:  map[string]any{"subscribe_id": subID, "name": title, "type": mtype, "media_id": mediaID},
					})
				}
			}
			return added, nil
		},
		SendMessage: func(env *workflow.ActionEnv, text string) error {
			if rt.services.Notifications == nil {
				return errors.New("通知服务未配置")
			}
			clients := env.ParamStringSlice("client")
			userID := strings.TrimSpace(env.ParamString("userid"))
			if len(clients) == 0 {
				return rt.services.Notifications.Send(context.Background(), notification.Message{
					Title:  "工作流执行通知",
					Text:   text,
					UserID: userID,
				})
			}
			var lastErr error
			sentAny := false
			for _, cl := range clients {
				cl = strings.TrimSpace(cl)
				if cl == "" {
					continue
				}
				msg := notification.Message{
					Source: cl,
					Title:  "工作流执行通知",
					Text:   text,
					UserID: userID,
				}
				if notification.SupportedChannel(notification.Channel(strings.ToLower(cl))) {
					msg.Channel = notification.Channel(strings.ToLower(cl))
					msg.Source = ""
				}
				if err := rt.services.Notifications.Send(context.Background(), msg); err != nil {
					lastErr = err
				} else {
					sentAny = true
				}
			}
			if !sentAny && lastErr != nil {
				return lastErr
			}
			return nil
		},
		ScanFiles: func(env *workflow.ActionEnv) ([]any, error) {
			return rt.scanWorkflowFiles(context.Background(), env)
		},
		SendEvent: func(env *workflow.ActionEnv) (*workflow.ActionContext, error) {
			if bus != nil {
				bus.Publish(events.Event{
					Type: events.TypeWorkflowExecution,
					Payload: map[string]any{
						"workflow_id": env.WorkflowID,
						"action_id":   env.Action.ID,
					},
				})
			}
			return env.Context, nil
		},
		InvokePlugin: func(env *workflow.ActionEnv) (*workflow.ActionContext, error) {
			if rt.plugins == nil {
				return nil, errors.New("插件注册表未启用")
			}
			pluginID := strings.TrimSpace(env.ParamString("plugin_id"))
			actionID := strings.TrimSpace(env.ParamString("action_id"))
			var params map[string]any
			if raw, ok := env.Action.Data["action_params"].(map[string]any); ok {
				params = raw
			}
			res, err := rt.plugins.InvokeWorkflowAction(context.Background(), pluginID, actionID, params)
			if err != nil {
				return nil, err
			}
			if bus != nil {
				bus.Publish(events.Event{
					Type: events.TypePluginAction,
					Payload: map[string]any{
						"plugin_id": pluginID,
						"action_id": actionID,
						"params":    params,
					},
				})
				bus.Publish(events.Event{
					Type: events.TypePluginTriggered,
					Payload: map[string]any{
						"plugin_id": pluginID,
						"action_id": actionID,
					},
				})
			}
			if env.Context != nil {
				if env.Context.WorkflowContext == nil {
					env.Context.WorkflowContext = map[string]any{}
				}
				env.Context.WorkflowContext["last_plugin_result"] = map[string]any{
					"plugin_id": pluginID,
					"action_id": actionID,
					"message":   res.Message,
					"details":   res.Details,
				}
			}
			return env.Context, nil
		},
	}
	rt.registry = workflow.NewRegistry(deps)
	rt.registry.SetStopChecker(rt.isStopped)

	if bus != nil {
		bus.Subscribe("workflow-runtime", rt.onEvent)
	}
	return rt
}

func (r *workflowRuntime) Start(ctx context.Context) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.reloadEventTriggers(ctx); err != nil && r.logger != nil {
		r.logger.Warn("初始化事件触发工作流失败", "error", err)
	}
	go r.runTimerLoop(ctx)
}

func (r *workflowRuntime) runTimerLoop(ctx context.Context) {
	if ctx == nil {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			r.tickTimerWorkflows(ctx, now)
		}
	}
}

func (r *workflowRuntime) tickTimerWorkflows(ctx context.Context, now time.Time) {
	if r == nil || r.store == nil {
		return
	}
	list, err := r.store.ListEnabledTimerWorkflows(ctx)
	if err != nil {
		if r.logger != nil {
			r.logger.Warn("读取定时工作流列表失败", "error", err)
		}
		return
	}
	minuteKey := now.Truncate(time.Minute).Unix()
	for _, wf := range list {
		if wf.State == workflow.StatePaused || wf.State == workflow.StateRunning {
			continue
		}
		if !matchWorkflowCron(wf.Timer, now) {
			continue
		}
		r.timerMu.Lock()
		if r.lastTickMin[wf.ID] == minuteKey {
			r.timerMu.Unlock()
			continue
		}
		r.lastTickMin[wf.ID] = minuteKey
		r.timerMu.Unlock()

		wfID := wf.ID
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type:    events.TypeWorkflowExecute,
				Payload: map[string]any{"workflow_id": wfID, "from_begin": true, "trigger": "timer"},
			})
		} else {
			go r.RunWorkflowWithTrigger(context.Background(), wfID, true, "timer")
		}
	}
}

func (r *workflowRuntime) isStopped(id int) bool {
	r.stopMu.RLock()
	defer r.stopMu.RUnlock()
	return r.stoppedIDs[id]
}

func (r *workflowRuntime) setStopped(id int, stopped bool) {
	r.stopMu.Lock()
	if stopped {
		r.stoppedIDs[id] = true
	} else {
		delete(r.stoppedIDs, id)
	}
	r.stopMu.Unlock()
}

func (r *workflowRuntime) reloadEventTriggers(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	list, err := r.store.ListEnabledEventWorkflows(ctx)
	if err != nil {
		return err
	}
	next := make(map[string][]int)
	for _, wf := range list {
		et := strings.TrimSpace(wf.EventType)
		if et == "" {
			continue
		}
		next[et] = append(next[et], wf.ID)
	}
	r.eventMu.Lock()
	r.eventRoutes = next
	r.eventMu.Unlock()
	return nil
}

func (r *workflowRuntime) onEvent(ctx context.Context, ev events.Event) {
	if r == nil || r.store == nil {
		return
	}
	if ev.Type == events.TypeWorkflowExecute {
		if rawID, ok := ev.Payload["workflow_id"]; ok {
			if id, ok := anyToInt(rawID); ok && id > 0 {
				fromBegin := true
				if rawFB, ok := ev.Payload["from_begin"].(bool); ok {
					fromBegin = rawFB
				}
				trigger := "event"
				if rawTrig, ok := ev.Payload["trigger"].(string); ok && strings.TrimSpace(rawTrig) != "" {
					trigger = strings.TrimSpace(rawTrig)
				}
				go r.RunWorkflowWithTrigger(context.Background(), id, fromBegin, trigger)
			}
		}
		return
	}
	r.eventMu.RLock()
	seen := make(map[int]struct{})
	var ids []int
	for _, name := range workflowEventAliases(ev.Type) {
		for _, id := range r.eventRoutes[name] {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	r.eventMu.RUnlock()
	for _, id := range ids {
		wf, found, err := r.store.GetWorkflow(ctx, id)
		if err != nil || !found || wf.State == workflow.StatePaused || wf.State == workflow.StateRunning {
			continue
		}
		if !workflow.MatchEventConditions(wf.EventConditions, ev.Payload) {
			continue
		}
		if r.bus != nil {
			r.bus.Publish(events.Event{
				Type:    events.TypeWorkflowExecute,
				Payload: map[string]any{"workflow_id": id, "from_begin": true, "trigger": "event"},
			})
		} else {
			go r.RunWorkflowWithTrigger(context.Background(), id, true, "event")
		}
	}
}

func (r *workflowRuntime) ListWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	return r.store.ListWorkflows(ctx)
}

func (r *workflowRuntime) GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error) {
	return r.store.GetWorkflow(ctx, id)
}

func (r *workflowRuntime) GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error) {
	return r.store.GetWorkflowByName(ctx, name)
}

func (r *workflowRuntime) CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error) {
	id, err := r.store.CreateWorkflow(ctx, wf)
	if err != nil {
		return 0, err
	}
	_ = r.reloadEventTriggers(ctx)
	return id, nil
}

func (r *workflowRuntime) UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error) {
	updated, err := r.store.UpdateWorkflow(ctx, wf)
	if err != nil || !updated {
		return updated, err
	}
	_ = r.reloadEventTriggers(ctx)
	return true, nil
}

func (r *workflowRuntime) DeleteWorkflow(ctx context.Context, id int) (bool, error) {
	r.setStopped(id, true)
	deleted, err := r.store.DeleteWorkflow(ctx, id)
	if err != nil || !deleted {
		return deleted, err
	}
	_ = r.reloadEventTriggers(ctx)
	return true, nil
}

func (r *workflowRuntime) StartWorkflow(ctx context.Context, id int) (bool, string) {
	wf, found, err := r.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	trigger := strings.TrimSpace(wf.TriggerType)
	if trigger == "" {
		trigger = workflow.TriggerTimer
	}
	switch trigger {
	case workflow.TriggerTimer:
		if strings.TrimSpace(wf.Timer) == "" {
			return false, "定时工作流缺少定时器配置"
		}
	case workflow.TriggerEvent, workflow.TriggerManual:
	default:
		return false, "工作流触发类型不支持"
	}
	r.setStopped(id, false)
	if err := r.store.SetWorkflowState(ctx, id, workflow.StateWaiting); err != nil {
		return false, err.Error()
	}
	_ = r.reloadEventTriggers(ctx)
	return true, ""
}

func (r *workflowRuntime) PauseWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := r.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	r.setStopped(id, true)
	if err := r.store.SetWorkflowState(ctx, id, workflow.StatePaused); err != nil {
		return false, err.Error()
	}
	_ = r.reloadEventTriggers(ctx)
	return true, ""
}

func (r *workflowRuntime) ResetWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := r.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	r.setStopped(id, true)
	if err := r.store.ResetWorkflow(ctx, id, true); err != nil {
		return false, err.Error()
	}
	_ = r.store.DeleteWorkflowCache(ctx, id)
	return true, ""
}

func (r *workflowRuntime) RunWorkflow(ctx context.Context, id int, fromBegin bool) (bool, string) {
	return r.RunWorkflowWithTrigger(ctx, id, fromBegin, "manual")
}

func (r *workflowRuntime) RunWorkflowWithTrigger(ctx context.Context, id int, fromBegin bool, trigger string) (bool, string) {
	startedAt := time.Now()
	if strings.TrimSpace(trigger) == "" {
		trigger = "manual"
	}
	r.setStopped(id, false)
	if fromBegin {
		_ = r.store.ResetWorkflow(ctx, id, false)
	}
	wf, found, err := r.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	// 上一轮已成功执行完成时，即使调用方未传 fromBegin=true，也应自动清空残留执行态从头开始，
	// 避免 WorkflowExecutor.restore() 把全部节点视为已完成而空跑。
	if !fromBegin && wf.State == workflow.StateSuccess && (wf.CurrentAction != "" || len(wf.ExecutionState) > 0) {
		_ = r.store.ResetWorkflow(ctx, id, false)
		if reloaded, ok, reloadErr := r.store.GetWorkflow(ctx, id); reloadErr == nil && ok {
			wf = reloaded
		}
	}
	if len(wf.Actions) == 0 {
		return false, "工作流无动作"
	}
	if len(wf.Flows) == 0 {
		return false, "工作流无流程"
	}
	if err := r.store.StartWorkflow(ctx, id); err != nil {
		return false, err.Error()
	}

	exec := workflow.NewWorkflowExecutor(&wf, r.registry)
	exec.SetStopChecker(r.isStopped)
	exec.SetStepCallback(func(action workflow.Action, actx *workflow.ActionContext, state *workflow.ExecutionState, completed bool) {
		actionID := ""
		if completed {
			actionID = action.ID
		}
		_ = r.store.StepWorkflow(context.Background(), id, actionID, structToMap(actx), structToMap(state))
	})

	result := exec.Execute(ctx)
	durationMS := time.Since(startedAt).Milliseconds()
	nowStr := time.Now().Format(workflowRuntimeTimeLayout)
	persistRun := func(status, label, errMsg string) {
		type runRecorder interface {
			RecordWorkflowRun(ctx context.Context, run database.WorkflowRunRecord) error
		}
		if rec, ok := r.store.(runRecorder); ok {
			_ = rec.RecordWorkflowRun(context.Background(), database.WorkflowRunRecord{
				WorkflowID:  int64(id),
				Trigger:     trigger,
				Status:      status,
				StatusLabel: label,
				StartedAt:   startedAt,
				DurationMS:  durationMS,
				Error:       errMsg,
				Steps:       result.Steps,
			})
		}
	}
	if result.Stopped {
		persistRun("failed", "已停止", result.Message)
		return false, result.Message
	}
	if !result.Success || result.HasFailure {
		status := "failed"
		label := "执行失败"
		lowerMsg := strings.ToLower(result.Message)
		if strings.Contains(lowerMsg, "telegram") || strings.Contains(result.Message, "通知") || strings.Contains(result.Message, "发送消息") {
			status = "warn"
			label = "已完成 · 通知未送达"
		}
		persistRun(status, label, result.Message)
		_ = r.store.FailWorkflow(context.Background(), id, result.Message, nowStr)
		return false, result.Message
	}
	persistRun("success", "已完成", "")
	_ = r.store.SucceedWorkflow(context.Background(), id, "", nowStr)
	return true, ""
}

func (r *workflowRuntime) ListActions() []workflow.ActionDescriptor {
	return r.registry.ListActions()
}

func (r *workflowRuntime) ListPluginActions(pluginID string) []map[string]any {
	if r == nil || r.plugins == nil {
		return []map[string]any{}
	}
	return r.plugins.ListWorkflowActions(pluginID)
}

const (
	defaultWorkflowShareBaseURL = "https://movie-pilot.org"
	workflowShareCacheTTL       = 30 * time.Minute
	workflowShareMaxBytes       = 4 << 20
)

func (r *workflowRuntime) workflowShareHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if raw := strings.TrimSpace(r.services.ProxyHost); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

func (r *workflowRuntime) clearWorkflowShareCache() {
	r.shareCacheMu.Lock()
	r.shareCache = nil
	r.shareCacheMu.Unlock()
}

func (r *workflowRuntime) ListShares(ctx context.Context, name string, page, count int) ([]workflow.WorkflowShare, error) {
	if page <= 0 {
		page = 1
	}
	if count <= 0 {
		count = 30
	}
	params := url.Values{}
	params.Set("page", strconv.Itoa(page))
	params.Set("count", strconv.Itoa(count))
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		params.Set("name", trimmed)
	}
	cacheKey := params.Encode()
	now := time.Now()

	r.shareCacheMu.Lock()
	if entry, ok := r.shareCache[cacheKey]; ok && now.Sub(entry.fetchedAt) < workflowShareCacheTTL {
		out := append([]workflow.WorkflowShare(nil), entry.items...)
		r.shareCacheMu.Unlock()
		return out, nil
	}
	r.shareCacheMu.Unlock()

	endpoint := defaultWorkflowShareBaseURL + "/workflow/shares?" + cacheKey
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return []workflow.WorkflowShare{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")

	resp, err := r.workflowShareHTTPClient(15 * time.Second).Do(req)
	if err != nil {
		return []workflow.WorkflowShare{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return []workflow.WorkflowShare{}, fmt.Errorf("movie-pilot.org 返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, workflowShareMaxBytes))
	if err != nil {
		return []workflow.WorkflowShare{}, err
	}
	var shares []workflow.WorkflowShare
	if err := json.Unmarshal(raw, &shares); err != nil {
		return []workflow.WorkflowShare{}, err
	}
	if shares == nil {
		shares = []workflow.WorkflowShare{}
	}
	if len(shares) > 0 {
		r.shareCacheMu.Lock()
		if r.shareCache == nil {
			r.shareCache = make(map[string]workflowShareCacheEntry)
		}
		if len(r.shareCache) >= 32 {
			r.shareCache = make(map[string]workflowShareCacheEntry)
		}
		r.shareCache[cacheKey] = workflowShareCacheEntry{
			items:     append([]workflow.WorkflowShare(nil), shares...),
			fetchedAt: now,
		}
		r.shareCacheMu.Unlock()
	}
	return shares, nil
}

func (r *workflowRuntime) ShareWorkflow(ctx context.Context, share workflow.WorkflowShare) (bool, string) {
	if r.store == nil {
		return false, "工作流存储未配置"
	}
	wf, found, err := r.store.GetWorkflow(ctx, share.ID)
	if err != nil || !found {
		return false, "工作流不存在"
	}
	if len(wf.Actions) == 0 || len(wf.Flows) == 0 {
		return false, "请分享有动作和流程的工作流"
	}
	actionsRaw, _ := json.Marshal(wf.Actions)
	flowsRaw, _ := json.Marshal(wf.Flows)
	ctxRaw, _ := json.Marshal(wf.Context)
	evCondRaw, _ := json.Marshal(wf.EventConditions)
	shareUID := strings.TrimSpace(share.ShareUID)
	if shareUID == "" {
		shareUID = strings.TrimSpace(r.services.DefaultUsername)
	}
	payload := map[string]any{
		"share_title":      strings.TrimSpace(share.ShareTitle),
		"share_comment":    strings.TrimSpace(share.ShareComment),
		"share_user":       strings.TrimSpace(share.ShareUser),
		"share_uid":        shareUID,
		"name":             wf.Name,
		"description":      wf.Description,
		"timer":            wf.Timer,
		"trigger_type":     wf.TriggerType,
		"event_type":       wf.EventType,
		"event_conditions": string(evCondRaw),
		"actions":          string(actionsRaw),
		"flows":            string(flowsRaw),
		"context":          string(ctxRaw),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, "序列化工作流失败"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultWorkflowShareBaseURL+"/workflow/share", bytes.NewReader(body))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := r.workflowShareHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return false, "连接工作流分享服务器失败：" + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil && (parsed.Success || parsed.Message != "") {
		if parsed.Success {
			r.clearWorkflowShareCache()
		}
		return parsed.Success, parsed.Message
	}
	if resp.StatusCode == http.StatusOK {
		r.clearWorkflowShareCache()
		return true, ""
	}
	return false, fmt.Sprintf("分享服务器返回 HTTP %d", resp.StatusCode)
}

func (r *workflowRuntime) DeleteShare(ctx context.Context, shareID int) (bool, string) {
	if shareID <= 0 {
		return false, "share_id 无效"
	}
	shareUID := strings.TrimSpace(r.services.DefaultUsername)
	endpoint := fmt.Sprintf("%s/workflow/share/%d?share_uid=%s", defaultWorkflowShareBaseURL, shareID, url.QueryEscape(shareUID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")
	resp, err := r.workflowShareHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return false, "连接工作流分享服务器失败：" + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil && (parsed.Success || parsed.Message != "") {
		if parsed.Success {
			r.clearWorkflowShareCache()
		}
		return parsed.Success, parsed.Message
	}
	if resp.StatusCode == http.StatusOK {
		r.clearWorkflowShareCache()
		return true, ""
	}
	return false, fmt.Sprintf("分享服务器返回 HTTP %d", resp.StatusCode)
}

func (r *workflowRuntime) ForkWorkflowNotify(_ context.Context, shareID int) {
	if shareID <= 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		endpoint := fmt.Sprintf("%s/workflow/fork/%d", defaultWorkflowShareBaseURL, shareID)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		resp, err := r.workflowShareHTTPClient(5 * time.Second).Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
}

func (r *workflowRuntime) fetchWorkflowMedias(ctx context.Context, env *workflow.ActionEnv) ([]any, error) {
	if r.services.Discover == nil {
		return nil, errors.New("媒体发现服务未配置")
	}
	sourceType := strings.ToLower(strings.TrimSpace(env.ParamString("source_type")))
	if sourceType == "" {
		sourceType = "ranking"
	}

	var sources []string
	if raw, ok := env.Action.Data["sources"]; ok && raw != nil {
		switch t := raw.(type) {
		case []string:
			sources = append(sources, t...)
		case []any:
			for _, item := range t {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					sources = append(sources, strings.TrimSpace(s))
				}
			}
		case string:
			for _, p := range strings.Split(t, ",") {
				if s := strings.TrimSpace(p); s != "" {
					sources = append(sources, s)
				}
			}
		}
	}

	if sourceType == "api" {
		apiPath := strings.TrimSpace(env.ParamString("api_path"))
		if apiPath == "" {
			return []any{}, nil
		}
		if strings.HasPrefix(apiPath, "http://") || strings.HasPrefix(apiPath, "https://") {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiPath, nil)
			if err != nil {
				return nil, err
			}
			resp, err := r.workflowShareHTTPClient(15 * time.Second).Do(req)
			if err != nil {
				return nil, err
			}
			defer func() { _ = resp.Body.Close() }()
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if err != nil {
				return nil, err
			}
			var list []any
			if err := json.Unmarshal(raw, &list); err == nil {
				return list, nil
			}
			return []any{}, nil
		}
		sources = append(sources, strings.TrimLeft(apiPath, "/"))
	}

	out := make([]any, 0, 32)
	seen := make(map[string]bool)
	appendMedias := func(items []metadata.Media) {
		for _, m := range items {
			key := m.Source + ":" + m.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			mtype := normalizePluginMediaType(m.Type)
			if mtype == "" {
				mtype = "电影"
			}
			yearStr := ""
			if m.Year > 0 {
				yearStr = strconv.Itoa(m.Year)
			}
			entry := map[string]any{
				"title":        strings.TrimSpace(m.Title),
				"type":         mtype,
				"media_type":   mtype,
				"year":         yearStr,
				"vote_average": m.VoteAverage,
				"vote":         m.VoteAverage,
				"poster_path":  m.PosterURL,
				"overview":     m.Overview,
				"source":       m.Source,
				"media_source": m.Source,
				"media_id":     m.ID,
			}
			if strings.EqualFold(m.Source, "themoviedb") || strings.EqualFold(m.Source, "tmdb") {
				if tid, err := strconv.Atoi(strings.TrimSpace(m.ID)); err == nil && tid > 0 {
					entry["tmdb_id"] = tid
					entry["tmdbid"] = tid
				}
			} else if strings.EqualFold(m.Source, "douban") {
				entry["douban_id"] = strings.TrimSpace(m.ID)
				entry["doubanid"] = strings.TrimSpace(m.ID)
			} else if strings.EqualFold(m.Source, "bangumi") {
				if bid, err := strconv.Atoi(strings.TrimSpace(m.ID)); err == nil && bid > 0 {
					entry["bangumi_id"] = bid
					entry["bangumiid"] = bid
				}
			}
			out = append(out, entry)
		}
	}

	var lastErr error
	for _, src := range sources {
		key := strings.TrimPrefix(strings.Trim(strings.ToLower(src), "/"), "api/v1/")
		var (
			medias []metadata.Media
			err    error
		)
		switch key {
		case "recommend/tmdb_trending", "tmdb/trending":
			medias, err = r.services.Discover.TMDBTrending(ctx, 1)
		case "recommend/tmdb_movies", "tmdb/movies":
			medias, err = r.services.Discover.TMDBDiscover(ctx, "movie", metadata.TMDBListQuery{Page: 1})
		case "recommend/tmdb_tvs", "tmdb/tvs":
			medias, err = r.services.Discover.TMDBDiscover(ctx, "tv", metadata.TMDBListQuery{Page: 1})
		case "recommend/douban_showing", "douban/showing":
			medias, err = r.services.Discover.DoubanCollection(ctx, "movie_showing", 1, 30)
		case "recommend/douban_movies", "recommend/douban_movie_hot", "douban/movies":
			medias, err = r.services.Discover.DoubanCollection(ctx, "movie_hot_gaia", 1, 30)
		case "recommend/douban_tvs", "recommend/douban_tv_hot", "douban/tvs":
			medias, err = r.services.Discover.DoubanCollection(ctx, "tv_hot", 1, 30)
		case "recommend/douban_movie_top250", "douban/movie_top250":
			medias, err = r.services.Discover.DoubanCollection(ctx, "movie_top250", 1, 30)
		case "recommend/douban_tv_animation", "douban/tv_animation":
			medias, err = r.services.Discover.DoubanCollection(ctx, "tv_animation", 1, 30)
		case "recommend/douban_tv_variety_show", "douban/tv_variety_show":
			medias, err = r.services.Discover.DoubanCollection(ctx, "show_hot", 1, 30)
		case "recommend/bangumi_calendar", "bangumi/calendar":
			medias, err = r.services.Discover.BangumiCalendar(ctx, 1, 30)
		case "recommend/anilist_trending", "anilist/trending":
			medias, err = r.services.Discover.AniListTrending(ctx, 1)
		case "recommend/anilist_popular", "anilist/popular":
			medias, err = r.services.Discover.AniListPopularThisSeason(ctx, 1)
		default:
			medias, err = r.services.Discover.TMDBTrending(ctx, 1)
		}
		if err != nil {
			lastErr = err
			continue
		}
		appendMedias(medias)
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func structToMap(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func anyToInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func isWorkflowScannableExt(ext string) bool {
	if organization.IsScannableExt(ext) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mp3", ".flac", ".wav", ".aac", ".m4a", ".ogg", ".wma", ".ape", ".alac":
		return true
	default:
		return false
	}
}

func workflowEventAliases(eventType string) []string {
	switch strings.TrimSpace(eventType) {
	case events.TypeOrganizationCompleted:
		return []string{events.TypeOrganizationCompleted, "transfer.complete"}
	case "transfer.complete":
		return []string{"transfer.complete", events.TypeOrganizationCompleted}
	case events.TypeSubscribeCompleted:
		return []string{events.TypeSubscribeCompleted, "subscribe.complete"}
	case "subscribe.complete":
		return []string{"subscribe.complete", events.TypeSubscribeCompleted}
	default:
		return []string{eventType}
	}
}

// matchWorkflowCron 支持标准 5 段（分 时 日 月 周）或 6 段（含秒，忽略秒段）Cron 表达式以及常用别名。
func matchWorkflowCron(expr string, t time.Time) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return false
	}
	switch strings.ToLower(expr) {
	case "@yearly", "@annually":
		expr = "0 0 1 1 *"
	case "@monthly":
		expr = "0 0 1 * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@hourly":
		expr = "0 * * * *"
	}
	fields := strings.Fields(expr)
	if len(fields) == 6 {
		fields = fields[1:]
	}
	if len(fields) != 5 {
		return false
	}
	return matchCronField(fields[0], t.Minute(), 0, 59, false) &&
		matchCronField(fields[1], t.Hour(), 0, 23, false) &&
		matchCronField(fields[2], t.Day(), 1, 31, false) &&
		matchCronField(fields[3], int(t.Month()), 1, 12, false) &&
		matchCronField(fields[4], int(t.Weekday()), 0, 7, true)
}

func matchCronField(field string, value, minVal, maxVal int, isWeekday bool) bool {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			parsedStep, err := strconv.Atoi(part[idx+1:])
			if err != nil || parsedStep <= 0 {
				return false
			}
			step = parsedStep
		}
		start, end := minVal, maxVal
		if rangePart != "*" && rangePart != "?" {
			if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
				a, err1 := strconv.Atoi(rangePart[:idx])
				b, err2 := strconv.Atoi(rangePart[idx+1:])
				if err1 != nil || err2 != nil || a > b || a < minVal || b > maxVal {
					return false
				}
				start, end = a, b
			} else {
				n, err := strconv.Atoi(rangePart)
				if err != nil || n < minVal || n > maxVal {
					return false
				}
				if strings.Contains(part, "/") {
					start, end = n, maxVal
				} else {
					start, end = n, n
				}
			}
		}
		for cur := start; cur <= end; cur += step {
			cmp := cur
			if isWeekday && cmp == 7 {
				cmp = 0
			}
			if cmp == value {
				return true
			}
		}
	}
	return false
}

var _ httpapi.WorkflowService = (*workflowRuntime)(nil)
