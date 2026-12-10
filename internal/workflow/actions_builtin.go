package workflow

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type builtinAction struct {
	actionType  string
	name        string
	description string
	contract    ActionContract
	data        map[string]any
	run         func(env *ActionEnv) ActionResult
}

func (a builtinAction) Type() string             { return a.actionType }
func (a builtinAction) Name() string             { return a.name }
func (a builtinAction) Description() string      { return a.description }
func (a builtinAction) Contract() ActionContract { return a.contract }
func (a builtinAction) Data() map[string]any     { return cloneAnyMap(a.data) }
func (a builtinAction) Execute(env *ActionEnv) ActionResult {
	if env != nil {
		env.EnsureContext()
	}
	return a.run(env)
}

func contractField(name, label, kind, merge, identity string) ContractField {
	if kind == "" {
		kind = "scalar"
	}
	return ContractField{
		Name:     name,
		Label:    label,
		Kind:     kind,
		Merge:    merge,
		Identity: identity,
	}
}

func makeContract(inputs, outputs []ContractField, concurrencyKey string) ActionContract {
	if inputs == nil {
		inputs = []ContractField{}
	}
	if outputs == nil {
		outputs = []ContractField{}
	}
	condFields := make([]ContractField, len(outputs))
	copy(condFields, outputs)
	return ActionContract{
		Inputs:          inputs,
		Outputs:         outputs,
		ConditionFields: condFields,
		ConcurrencyKey:  concurrencyKey,
	}
}

// registerBuiltinActions 注册全部 15 个 V2 内置工作流动作（严格按 V2 类名作为 Type）。
func registerBuiltinActions(r *Registry) {
	if r == nil {
		return
	}
	actions := []ActionHandler{
		newNoteAction(),
		newFetchMediasAction(),
		newFetchRssAction(),
		newFetchTorrentsAction(),
		newFetchDownloadsAction(),
		newFilterMediasAction(),
		newFilterTorrentsAction(),
		newAddSubscribeAction(),
		newAddDownloadAction(),
		newTransferFileAction(),
		newScanFileAction(),
		newScrapeFileAction(),
		newSendMessageAction(),
		newSendEventAction(),
		newInvokePluginAction(),
	}
	for _, action := range actions {
		r.MustRegister(action)
	}
}

func newNoteAction() ActionHandler {
	return builtinAction{
		actionType:  "NoteAction",
		name:        "备注",
		description: "在画布中添加备注说明，不执行任何操作",
		contract:    makeContract(nil, nil, ""),
		data:        map[string]any{},
		run: func(env *ActionEnv) ActionResult {
			return ActionResult{Success: true, Message: "", Context: env.Context, NextPolicy: PolicyDone}
		},
	}
}

func newFetchMediasAction() ActionHandler {
	return builtinAction{
		actionType:  "FetchMediasAction",
		name:        "获取媒体数据",
		description: "从推荐榜单或自定义 API 获取媒体数据列表",
		contract: makeContract(nil, []ContractField{
			contractField("medias", "媒体数据", "list", MergeAppendUnique, "tmdb_id"),
		}, ""),
		data: map[string]any{
			"source_type": "ranking",
			"sources":     []string{},
			"api_path":    "",
		},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.FetchMedias == nil {
				return ActionResult{Success: false, Message: "未配置媒体数据获取服务", Context: env.Context}
			}
			items, err := env.Dependencies.FetchMedias(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("medias")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("medias", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("获取到 %d 条媒体数据", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"medias": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newFetchRssAction() ActionHandler {
	return builtinAction{
		actionType:  "FetchRssAction",
		name:        "获取RSS资源",
		description: "订阅并解析 RSS 链接中的种子资源",
		contract: makeContract(nil, []ContractField{
			contractField("torrents", "资源列表", "list", MergeAppendUnique, "enclosure"),
		}, ""),
		data: map[string]any{
			"url":          "",
			"proxy":        false,
			"timeout":      15,
			"content_type": "",
			"referer":      "",
			"ua":           "",
			"match_media":  false,
		},
		run: func(env *ActionEnv) ActionResult {
			if strings.TrimSpace(env.ParamString("url")) == "" {
				return ActionResult{Success: false, Message: "RSS地址不能为空", Context: env.Context}
			}
			if env.Dependencies == nil || env.Dependencies.FetchRSS == nil {
				return ActionResult{Success: false, Message: "未配置RSS解析服务", Context: env.Context}
			}
			items, err := env.Dependencies.FetchRSS(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("torrents")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("torrents", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("获取到 %d 条RSS资源", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"torrents": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newFetchTorrentsAction() ActionHandler {
	return builtinAction{
		actionType:  "FetchTorrentsAction",
		name:        "搜索站点资源",
		description: "按关键词或上下文媒体信息搜索站点种子资源",
		contract: makeContract([]ContractField{
			contractField("medias", "媒体数据", "list", MergeAppendUnique, "tmdb_id"),
		}, []ContractField{
			contractField("torrents", "资源列表", "list", MergeAppendUnique, "enclosure"),
		}, ""),
		data: map[string]any{
			"search_type": "keyword",
			"name":        "",
			"year":        "",
			"type":        "",
			"season":      nil,
			"sites":       []int{},
			"match_media": false,
		},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.FetchTorrents == nil {
				return ActionResult{Success: false, Message: "未配置站点搜索服务", Context: env.Context}
			}
			items, err := env.Dependencies.FetchTorrents(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("torrents")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("torrents", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("搜索到 %d 条站点资源", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"torrents": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newFetchDownloadsAction() ActionHandler {
	return builtinAction{
		actionType:  "FetchDownloadsAction",
		name:        "获取下载任务",
		description: "查询上下文下载任务的最新状态与路径",
		contract: makeContract([]ContractField{
			contractField("downloads", "下载任务", "list", MergeAppendUnique, "download_id"),
		}, []ContractField{
			contractField("downloads", "下载任务", "list", MergeReplace, "download_id"),
		}, "download"),
		data: map[string]any{},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.FetchDownloads == nil {
				return ActionResult{Success: false, Message: "未配置下载任务查询服务", Context: env.Context}
			}
			items, err := env.Dependencies.FetchDownloads(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			env.SetList("downloads", items)
			allCompleted := true
			for _, item := range items {
				if completed, ok := readBoolField(item, "completed"); !ok || !completed {
					allCompleted = false
					break
				}
			}
			policy := ""
			if allCompleted {
				policy = PolicyDone
			}
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("已刷新 %d 个下载任务", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"downloads": items},
				NextPolicy: policy,
			}
		},
	}
}

func newFilterMediasAction() ActionHandler {
	return builtinAction{
		actionType:  "FilterMediasAction",
		name:        "过滤媒体数据",
		description: "按类型、评分与年份过滤上下文中的媒体数据",
		contract: makeContract([]ContractField{
			contractField("medias", "媒体数据", "list", MergeAppendUnique, "tmdb_id"),
		}, []ContractField{
			contractField("medias", "媒体数据", "list", MergeReplace, "tmdb_id"),
		}, ""),
		data: map[string]any{
			"type": "",
			"vote": 0,
			"year": "",
		},
		run: func(env *ActionEnv) ActionResult {
			filterType := strings.TrimSpace(env.ParamString("type"))
			minVote := env.ParamFloat("vote")
			filterYear := strings.TrimSpace(env.ParamString("year"))

			medias := env.List("medias")
			filtered := make([]any, 0, len(medias))
			for _, item := range medias {
				if filterType != "" {
					mtype := strings.TrimSpace(firstStringField(item, "type", "media_type"))
					if !strings.EqualFold(mtype, filterType) {
						continue
					}
				}
				if minVote > 0 {
					vote, ok := readFloatField(item, "vote_average", "vote")
					if !ok || vote < minVote {
						continue
					}
				}
				if filterYear != "" {
					year := strings.TrimSpace(firstStringField(item, "year"))
					if year != filterYear {
						continue
					}
				}
				filtered = append(filtered, item)
			}
			env.SetList("medias", filtered)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("过滤后剩余 %d 条媒体数据", len(filtered)),
				Context:    env.Context,
				Outputs:    map[string]any{"medias": filtered},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newFilterTorrentsAction() ActionHandler {
	return builtinAction{
		actionType:  "FilterTorrentsAction",
		name:        "过滤资源",
		description: "按规则组、质量、分辨率、特效、关键词与大小过滤种子资源",
		contract: makeContract([]ContractField{
			contractField("torrents", "资源列表", "list", MergeAppendUnique, "enclosure"),
		}, []ContractField{
			contractField("torrents", "资源列表", "list", MergeReplace, "enclosure"),
		}, ""),
		data: map[string]any{
			"rule_groups": []string{},
			"quality":     "",
			"resolution":  "",
			"effect":      "",
			"include":     "",
			"exclude":     "",
			"size":        "",
		},
		run: func(env *ActionEnv) ActionResult {
			quality := strings.TrimSpace(env.ParamString("quality"))
			resolution := strings.TrimSpace(env.ParamString("resolution"))
			effect := strings.TrimSpace(env.ParamString("effect"))
			include := strings.TrimSpace(env.ParamString("include"))
			exclude := strings.TrimSpace(env.ParamString("exclude"))
			sizeSpec := strings.TrimSpace(env.ParamString("size"))
			ruleGroups := env.ParamStringSlice("rule_groups")

			torrents := env.List("torrents")
			filtered := make([]any, 0, len(torrents))
			for _, item := range torrents {
				if !matchTorrentFilters(item, quality, resolution, effect, include, exclude, sizeSpec) {
					continue
				}
				filtered = append(filtered, item)
			}
			if len(ruleGroups) > 0 && env.Dependencies != nil && env.Dependencies.FilterTorrentRuleGroups != nil {
				var err error
				filtered, err = env.Dependencies.FilterTorrentRuleGroups(env, filtered)
				if err != nil {
					return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
				}
			}
			env.SetList("torrents", filtered)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("过滤后剩余 %d 条资源", len(filtered)),
				Context:    env.Context,
				Outputs:    map[string]any{"torrents": filtered},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newAddSubscribeAction() ActionHandler {
	return builtinAction{
		actionType:  "AddSubscribeAction",
		name:        "添加订阅",
		description: "将上下文中的媒体数据批量添加到订阅列表",
		contract: makeContract([]ContractField{
			contractField("medias", "媒体数据", "list", MergeAppendUnique, "tmdb_id"),
		}, []ContractField{
			contractField("subscribes", "订阅列表", "list", MergeAppendUnique, "id"),
		}, ""),
		data: map[string]any{},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.AddSubscribes == nil {
				return ActionResult{Success: false, Message: "未配置订阅添加服务", Context: env.Context}
			}
			items, err := env.Dependencies.AddSubscribes(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("subscribes")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("subscribes", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("已添加 %d 条订阅", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"subscribes": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newAddDownloadAction() ActionHandler {
	return builtinAction{
		actionType:  "AddDownloadAction",
		name:        "添加下载",
		description: "将上下文中的种子资源提交到下载器",
		contract: makeContract([]ContractField{
			contractField("torrents", "资源列表", "list", MergeAppendUnique, "enclosure"),
		}, []ContractField{
			contractField("downloads", "下载任务", "list", MergeAppendUnique, "download_id"),
		}, "download"),
		data: map[string]any{
			"downloader": "",
			"save_path":  "",
			"labels":     "",
			"only_lack":  false,
		},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.AddDownloads == nil {
				return ActionResult{Success: false, Message: "未配置下载提交服务", Context: env.Context}
			}
			items, err := env.Dependencies.AddDownloads(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("downloads")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("downloads", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("已提交 %d 个下载任务", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"downloads": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newTransferFileAction() ActionHandler {
	return builtinAction{
		actionType:  "TransferFileAction",
		name:        "整理文件",
		description: "将已完成的下载任务或扫描文件整理入库",
		contract: makeContract([]ContractField{
			contractField("downloads", "下载任务", "list", MergeAppendUnique, "download_id"),
			contractField("fileitems", "文件列表", "list", MergeAppendUnique, "path"),
		}, []ContractField{
			contractField("fileitems", "文件列表", "list", MergeAppendUnique, "path"),
		}, "transfer"),
		data: map[string]any{
			"source": "downloads",
		},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.TransferFiles == nil {
				return ActionResult{Success: false, Message: "未配置文件整理服务", Context: env.Context}
			}
			items, err := env.Dependencies.TransferFiles(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			env.SetList("fileitems", items)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("已整理 %d 个文件", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"fileitems": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newScanFileAction() ActionHandler {
	return builtinAction{
		actionType:  "ScanFileAction",
		name:        "扫描目录",
		description: "递归扫描指定存储目录中的媒体、字幕与音频文件",
		contract: makeContract(nil, []ContractField{
			contractField("fileitems", "文件列表", "list", MergeAppendUnique, "path"),
		}, ""),
		data: map[string]any{
			"storage":   "local",
			"directory": "",
		},
		run: func(env *ActionEnv) ActionResult {
			if strings.TrimSpace(env.ParamString("directory")) == "" {
				return ActionResult{Success: false, Message: "扫描目录不能为空", Context: env.Context}
			}
			if env.Dependencies == nil || env.Dependencies.ScanFiles == nil {
				return ActionResult{Success: false, Message: "未配置目录扫描服务", Context: env.Context}
			}
			items, err := env.Dependencies.ScanFiles(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			existing := env.List("fileitems")
			combined := append(append([]any(nil), existing...), items...)
			env.SetList("fileitems", combined)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("扫描到 %d 个文件", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"fileitems": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newScrapeFileAction() ActionHandler {
	return builtinAction{
		actionType:  "ScrapeFileAction",
		name:        "刮削文件",
		description: "对上下文中的文件列表执行元数据与图片刮削",
		contract: makeContract([]ContractField{
			contractField("fileitems", "文件列表", "list", MergeAppendUnique, "path"),
		}, []ContractField{
			contractField("fileitems", "文件列表", "list", MergeAppendUnique, "path"),
		}, ""),
		data: map[string]any{},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.ScrapeFiles == nil {
				return ActionResult{Success: false, Message: "未配置元数据刮削服务", Context: env.Context}
			}
			items, err := env.Dependencies.ScrapeFiles(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			env.SetList("fileitems", items)
			return ActionResult{
				Success:    true,
				Message:    fmt.Sprintf("已刮削 %d 个文件", len(items)),
				Context:    env.Context,
				Outputs:    map[string]any{"fileitems": items},
				NextPolicy: PolicyDone,
			}
		},
	}
}

func newSendMessageAction() ActionHandler {
	return builtinAction{
		actionType:  "SendMessageAction",
		name:        "发送消息",
		description: "将当前工作流执行进度与历史记录发送到指定消息渠道",
		contract:    makeContract(nil, nil, ""),
		data: map[string]any{
			"client": []string{},
			"userid": "",
		},
		run: func(env *ActionEnv) ActionResult {
			if env.Context == nil || len(env.Context.ExecuteHistory) == 0 {
				return ActionResult{Success: true, Message: "无执行历史，跳过发送消息", Context: env.Context, NextPolicy: PolicyDone}
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "当前进度：%d%%\n", env.Context.Progress)
			for i, rec := range env.Context.ExecuteHistory {
				fmt.Fprintf(&sb, "%d. %s：%s\n", i+1, rec.Action, rec.Message)
			}
			text := strings.TrimSpace(sb.String())
			if env.Dependencies == nil || env.Dependencies.SendMessage == nil {
				return ActionResult{Success: false, Message: "未配置消息发送服务", Context: env.Context}
			}
			if err := env.Dependencies.SendMessage(env, text); err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			return ActionResult{Success: true, Message: "发送消息成功", Context: env.Context, NextPolicy: PolicyDone}
		},
	}
}

func newSendEventAction() ActionHandler {
	return builtinAction{
		actionType:  "SendEventAction",
		name:        "发送事件",
		description: "触发 WorkflowExecution 链式事件并允许监听方修改上下文",
		contract:    makeContract(nil, nil, ""),
		data:        map[string]any{},
		run: func(env *ActionEnv) ActionResult {
			if env.Dependencies == nil || env.Dependencies.SendEvent == nil {
				return ActionResult{Success: true, Message: "已发送事件", Context: env.Context, NextPolicy: PolicyDone}
			}
			updated, err := env.Dependencies.SendEvent(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			if updated != nil {
				env.Context = updated
			}
			return ActionResult{Success: true, Message: "发送事件成功", Context: env.Context, NextPolicy: PolicyDone}
		},
	}
}

func newInvokePluginAction() ActionHandler {
	return builtinAction{
		actionType:  "InvokePluginAction",
		name:        "调用插件",
		description: "调用指定插件暴露的工作流扩展动作",
		contract:    makeContract(nil, nil, ""),
		data: map[string]any{
			"plugin_id":     "",
			"action_id":     "",
			"action_params": map[string]any{},
		},
		run: func(env *ActionEnv) ActionResult {
			if strings.TrimSpace(env.ParamString("plugin_id")) == "" || strings.TrimSpace(env.ParamString("action_id")) == "" {
				return ActionResult{Success: false, Message: "plugin_id 和 action_id 不能为空", Context: env.Context}
			}
			if env.Dependencies == nil || env.Dependencies.InvokePlugin == nil {
				return ActionResult{Success: false, Message: "未配置插件动作调用服务", Context: env.Context}
			}
			updated, err := env.Dependencies.InvokePlugin(env)
			if err != nil {
				return ActionResult{Success: false, Message: err.Error(), Context: env.Context}
			}
			if updated != nil {
				env.Context = updated
			}
			return ActionResult{Success: true, Message: "调用插件动作成功", Context: env.Context, NextPolicy: PolicyDone}
		},
	}
}

// ---------------------------------------------------------------------------
// pure-memory filter helpers
// ---------------------------------------------------------------------------

func firstStringField(item any, keys ...string) string {
	for _, k := range keys {
		if v, ok := lookupNested(item, k); ok {
			if s := strings.TrimSpace(stringValue(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func readFloatField(item any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := lookupNested(item, k); ok {
			if f, ok := numberValue(v); ok {
				return f, true
			}
		}
	}
	return 0, false
}

func readBoolField(item any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if v, ok := lookupNested(item, k); ok {
			if b, ok := boolValue(v); ok {
				return b, true
			}
		}
	}
	return false, false
}

func lookupNested(item any, key string) (any, bool) {
	m, ok := asAnyMap(item)
	if !ok {
		return nil, false
	}
	if v, exists := m[key]; exists && v != nil {
		return v, true
	}
	// 兼容 V2 Context 结构：`{torrent_info: {...}, meta_info: {...}, media_info: {...}}`
	for _, sub := range []string{"torrent_info", "meta_info", "media_info"} {
		if child, ok := asAnyMap(m[sub]); ok {
			if v, exists := child[key]; exists && v != nil {
				return v, true
			}
		}
	}
	return nil, false
}

func readStringSliceField(item any, keys ...string) []string {
	for _, k := range keys {
		v, ok := lookupNested(item, k)
		if !ok || v == nil {
			continue
		}
		switch typed := v.(type) {
		case []string:
			out := make([]string, 0, len(typed))
			for _, s := range typed {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			if len(out) > 0 {
				return out
			}
		case []any:
			out := make([]string, 0, len(typed))
			for _, elem := range typed {
				if trimmed := strings.TrimSpace(stringValue(elem)); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			if len(out) > 0 {
				return out
			}
		default:
			if items := toStringSlice(v); len(items) > 0 {
				return items
			}
		}
	}
	return nil
}

func readVolumeFactorField(item any) string {
	if vf := firstStringField(item, "volume_factor"); vf != "" {
		return vf
	}
	up, upOK := readFloatField(item, "uploadvolumefactor")
	down, downOK := readFloatField(item, "downloadvolumefactor")
	if !upOK || !downOK {
		return ""
	}
	// 对齐 V2 TorrentInfo.get_free_string
	switch fmt.Sprintf("%.2f %.2f", up, down) {
	case "1.00 1.00":
		return "普通"
	case "1.00 0.00":
		return "免费"
	case "2.00 1.00":
		return "2X"
	case "4.00 1.00":
		return "4X"
	case "2.00 0.00":
		return "2X免费"
	case "4.00 0.00":
		return "4X免费"
	case "1.00 0.50":
		return "50%"
	case "2.00 0.50":
		return "2X 50%"
	case "1.00 0.70":
		return "70%"
	case "1.00 0.30":
		return "30%"
	case "1.00 0.75":
		return "75%"
	case "1.00 0.25":
		return "25%"
	default:
		return "未知"
	}
}

func matchTorrentFilters(item any, quality, resolution, effect, include, exclude, sizeSpec string) bool {
	title := firstStringField(item, "title")
	desc := firstStringField(item, "description")
	// 对齐 V2 TorrentHelper.filter_torrent:
	// include/exclude 匹配 title + description + labels + volume_factor；
	// quality/resolution/effect 仅匹配显式字段或 title（不搜索 description）。
	contentParts := make([]string, 0, 4)
	if title != "" {
		contentParts = append(contentParts, title)
	}
	if desc != "" {
		contentParts = append(contentParts, desc)
	}
	if labels := strings.Join(readStringSliceField(item, "labels"), " "); labels != "" {
		contentParts = append(contentParts, labels)
	}
	if volumeFactor := readVolumeFactorField(item); volumeFactor != "" {
		contentParts = append(contentParts, volumeFactor)
	}
	content := strings.Join(contentParts, " ")

	if quality != "" {
		itemQuality := firstStringField(item, "resource_type", "quality")
		if !matchRegexOrFold(quality, itemQuality, title) {
			return false
		}
	}
	if resolution != "" {
		itemRes := firstStringField(item, "resource_pix", "resolution")
		if !matchRegexOrFold(resolution, itemRes, title) {
			return false
		}
	}
	if effect != "" {
		itemEffect := firstStringField(item, "resource_effect", "effect")
		if !matchRegexOrFold(effect, itemEffect, title) {
			return false
		}
	}
	if include != "" {
		if !matchRegexOrSubstring(include, content) {
			return false
		}
	}
	if exclude != "" {
		if matchRegexOrSubstring(exclude, content) {
			return false
		}
	}
	if sizeSpec != "" {
		if !matchSizeSpec(item, sizeSpec) {
			return false
		}
	}
	return true
}

func matchRegexOrFold(pattern, fieldVal, title string) bool {
	if fieldVal != "" && strings.EqualFold(fieldVal, pattern) {
		return true
	}
	return matchRegexOrSubstring(pattern, title)
}

func matchRegexOrSubstring(pattern, text string) bool {
	re, err := regexp.Compile("(?i)" + pattern)
	if err == nil {
		return re.MatchString(text)
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(pattern))
}

// matchSizeSpec 对齐 V2 TorrentHelper._parse_filter_size_range 大小过滤：
// 支持 "min-max"、">N"、"<N"、">=N"、"<=N"（无单位数字默认按 MB，对齐原版 _SIZE_UNIT=1024*1024；
// 数值显式含 KB/MB/GB/TB 后缀时按后缀解析；项内 size 单位为字节）。
// 与 V2 一致，不含 "-"、">"、"<" 的单个裸数字返回 "unknown" 语义（不过滤任何种子）。
func matchSizeSpec(item any, spec string) bool {
	spec = strings.TrimSpace(spec)
	if strings.Contains(spec, "-") {
		rawSize, ok := readFloatField(item, "size", "size_bytes")
		if !ok {
			return false
		}
		parts := strings.SplitN(spec, "-", 2)
		if loStr := strings.TrimSpace(parts[0]); loStr != "" {
			if lo, ok := parseSizeBytes(loStr); ok && rawSize < lo {
				return false
			}
		}
		if hiStr := strings.TrimSpace(parts[1]); hiStr != "" {
			if hi, ok := parseSizeBytes(hiStr); ok && rawSize > hi {
				return false
			}
		}
		return true
	}
	for _, prefix := range []string{">=", "<=", ">", "<"} {
		if strings.HasPrefix(spec, prefix) {
			bound, ok := parseSizeBytes(strings.TrimSpace(spec[len(prefix):]))
			if !ok {
				return true
			}
			rawSize, ok := readFloatField(item, "size", "size_bytes")
			if !ok {
				return false
			}
			switch prefix {
			case ">=":
				return rawSize >= bound
			case ">":
				// 对齐 V2 TorrentHelper: ">" 使用 gte（size >= min）或严格大于；
				// 原版 app/helper/torrent.py:554-557 为 torrent_info.size < size_min 则过滤（即 >=）。
				return rawSize >= bound
			case "<=":
				return rawSize <= bound
			case "<":
				// 原版 app/helper/torrent.py:558-561 为 torrent_info.size > size_max 则过滤（即 <=）。
				return rawSize <= bound
			}
		}
	}
	return true
}

func parseSizeBytes(raw string) (float64, bool) {
	const (
		unitKB = 1024.0
		unitMB = 1024.0 * 1024.0
		unitGB = 1024.0 * 1024.0 * 1024.0
		unitTB = 1024.0 * 1024.0 * 1024.0 * 1024.0
	)
	s := strings.ToUpper(strings.TrimSpace(raw))
	mult := unitMB // V2 默认单位为 MB
	switch {
	case strings.HasSuffix(s, "TB"):
		mult = unitTB
		s = strings.TrimSuffix(s, "TB")
	case strings.HasSuffix(s, "GB"):
		mult = unitGB
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult = unitMB
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		mult = unitKB
		s = strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "B"):
		mult = 1.0
		s = strings.TrimSuffix(s, "B")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return v * mult, true
}
