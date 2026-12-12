package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const (
	// ruleTestGroupsSetting 是用户过滤规则组的持久化键，与订阅流程共用同一份数据。
	ruleTestGroupsSetting = "UserFilterRuleGroups"
	// ruleTestCustomRulesSetting 是用户自定义过滤规则的持久化键。
	ruleTestCustomRulesSetting = "CustomFilterRules"
)

// systemRuleTest 对应 V2 `GET /system/ruletest?title=&rulegroup_name=&subtitle=`：
// 用真实过滤引擎（含自定义规则与内置洗版规则）验证规则组是否命中并返回优先级档位。
func (d Dependencies) systemRuleTest(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	title := strings.TrimSpace(query.Get("title"))
	subtitle := strings.TrimSpace(query.Get("subtitle"))
	groupName := strings.TrimSpace(query.Get("rulegroup_name"))
	if title == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "标题不能为空"})
		return
	}

	parsed := media.ParseWithSubtitle(title, subtitle, d.mediaParseOptions(r.Context(), nil))
	torrentInfo := map[string]any{
		"site":                 nil,
		"site_name":            nil,
		"site_cookie":          nil,
		"site_ua":              nil,
		"site_proxy":           false,
		"site_order":           0,
		"site_downloader":      nil,
		"title":                title,
		"description":          optionalText(subtitle),
		"imdbid":               nil,
		"enclosure":            nil,
		"page_url":             nil,
		"size":                 0.0,
		"seeders":              0,
		"peers":                0,
		"grabs":                0,
		"pubdate":              nil,
		"date_elapsed":         nil,
		"freedate":             nil,
		"uploadvolumefactor":   nil,
		"downloadvolumefactor": nil,
		"hit_and_run":          false,
		"labels":               []string{},
		"pri_order":            0,
		"volume_factor":        "",
		"freedate_diff":        "",
	}
	result := map[string]any{
		"title": title, "subtitle": subtitle, "rulegroup_name": groupName,
		"rulegroup": nil, "meta_info": ruleTestMetaInfoFromParsed(parsed),
		"media_info": nil, "torrent_info": torrentInfo, "priority": nil, "matched": false,
	}
	if groupName == "" {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "请选择过滤规则组", Data: result,
		})
		return
	}

	groups := []subscription.V2FilterRuleGroup{}
	customRules := []subscription.V2CustomFilterRule{}
	if store := d.userConfigStore(); store != nil {
		if _, err := store.GetSetting(r.Context(), ruleTestGroupsSetting, &groups); err != nil {
			if d.Logger != nil {
				d.Logger.Warn("读取过滤规则组失败", "request_id", requestID(r.Context()), "error", err)
			}
		}
		if _, err := store.GetSetting(r.Context(), ruleTestCustomRulesSetting, &customRules); err != nil {
			if d.Logger != nil {
				d.Logger.Warn("读取自定义过滤规则失败", "request_id", requestID(r.Context()), "error", err)
			}
		}
	}

	var matched *subscription.V2FilterRuleGroup
	for index := range groups {
		if groups[index].Name == groupName {
			matched = &groups[index]
			break
		}
	}
	if matched == nil && groupName == subscription.DefaultBestVersionRuleGroupName {
		def := subscription.DefaultBestVersionRuleGroup()
		matched = &def
		groups = append(groups, def)
	}
	if matched == nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "过滤规则组 " + groupName + " 不存在！", Data: result,
		})
		return
	}
	result["rulegroup"] = map[string]any{
		"name":        matched.Name,
		"rule_string": matched.RuleString,
		"media_type":  matched.MediaType,
		"category":    matched.Category,
	}

	mediaFacts := subscription.V2FilterMedia{}
	if parsed.Type == media.TypeMovie || parsed.Type == media.TypeTV {
		mediaFacts.MediaType = string(parsed.Type)
	}
	mediaRecognized := false
	if d.Metadata != nil {
		if item, found, err := d.identifyMedia(r.Context(), parsed, "", title); err == nil && found {
			info := v2MediaInfoToDict(item, parsed.BeginSeason)
			mType, _ := info["type"].(string)
			cat := metadata.V2Category(mType, item)
			if cat != "" {
				info["category"] = cat
			}
			result["media_info"] = info
			if mType != "" {
				mediaFacts.MediaType = mType
			}
			mediaFacts.Category = cat
			mediaFacts.OriginalLanguage = item.OriginalLanguage
			mediaRecognized = true
		}
	}

	if d.Metadata != nil && !mediaRecognized && (matched.MediaType != "" || matched.Category != "") {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "未识别到媒体信息！", Data: result,
		})
		return
	}

	if strings.TrimSpace(matched.RuleString) == "" {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "不符合过滤规则！", Data: result,
		})
		return
	}

	if matched.MediaType != "" && mediaFacts.MediaType != "" && matched.MediaType != mediaFacts.MediaType {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "不符合过滤规则！", Data: result,
		})
		return
	}
	if mediaRecognized && matched.Category != "" && matched.Category != mediaFacts.Category {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "不符合过滤规则！", Data: result,
		})
		return
	}

	// 未连接媒体源识别出具体二级分类时，对齐 V2 `if mediainfo:` 语义，放行当前选中的规则组进入正则求值。
	evalFacts := mediaFacts
	if !mediaRecognized {
		if evalFacts.MediaType == "" {
			evalFacts.MediaType = matched.MediaType
		}
		if evalFacts.Category == "" {
			evalFacts.Category = matched.Category
		}
	}

	candidate := subscription.Candidate{
		Key:      "ruletest",
		Resource: sitesvc.Resource{Title: title, Description: subtitle},
		Parsed:   parsed,
	}
	eval, err := subscription.EvaluateBestVersionUpgrade(
		candidate, nil, groups, []string{groupName}, customRules,
		evalFacts, time.Now(),
	)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "规则执行失败：" + err.Error(), Data: result,
		})
		return
	}
	if !eval.Matched || eval.PriOrder <= 0 {
		result["matched"] = false
		result["priority"] = nil
		writeJSON(w, http.StatusOK, Response{
			Success: false, Message: "不符合过滤规则！", Data: result,
		})
		return
	}
	torrentInfo["pri_order"] = eval.PriOrder
	result["matched"] = true
	result["priority"] = eval.Rank
	result["pri_order"] = eval.PriOrder
	result["matched_level"] = eval.MatchedLevel
	result["will_complete_best_version"] = eval.WillComplete
	writeJSON(w, http.StatusOK, Response{Success: true, Data: result})
}

// ruleTestMetaInfo 复刻 V2 `MetaInfo(title, subtitle).to_dict()` 的关键字段。
func ruleTestMetaInfo(title, subtitle string) map[string]any {
	return ruleTestMetaInfoFromParsed(media.ParseWithSubtitle(title, subtitle, media.Options{}))
}

func ruleTestMetaInfoFromParsed(parsed media.ParseResult) map[string]any {
	name := strings.TrimSpace(parsed.Name())
	season := strings.TrimSpace(parsed.Season())
	episode := strings.TrimSpace(parsed.Episode())
	resType := strings.TrimSpace(parsed.ResourceType)
	team := strings.TrimSpace(parsed.ResourceTeam)
	applied := parsed.AppliedWords
	if applied == nil {
		applied = []string{}
	}
	return map[string]any{
		"name":            name,
		"title":           name,
		"cn_name":         strings.TrimSpace(parsed.ChineseName),
		"en_name":         strings.TrimSpace(parsed.EnglishName),
		"en_title":        name,
		"year":            strings.TrimSpace(parsed.Year),
		"season":          season,
		"episode":         episode,
		"season_episode":  season + episode,
		"type":            string(parsed.Type),
		"original_name":   strings.TrimSpace(parsed.OriginalName),
		"resource_pix":    strings.TrimSpace(parsed.Resolution),
		"resource_type":   resType,
		"edition":         resType,
		"resource_effect": strings.TrimSpace(parsed.ResourceEffect),
		"resource_team":   optionalText(team),
		"release_group":   optionalText(team),
		"customization":   optionalText(strings.TrimSpace(parsed.Customization)),
		"video_encode":    strings.TrimSpace(parsed.VideoEncode),
		"audio_encode":    strings.TrimSpace(parsed.AudioEncode),
		"apply_words":     applied,
	}
}

// systemUpgrade 对应 V2 `POST /system/upgrade`：本项目以容器镜像交付，
// 不在进程内自改镜像，明确要求由编排侧更新。
// V2 签名为 `mode: Annotated[str | None, Body()] = None`，非空请求体必须是 JSON 字符串或 null。
func systemUpgrade(w http.ResponseWriter, r *http.Request) {
	if r != nil && r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "升级模式参数无效")
			return
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && string(trimmed) != "null" {
			var mode string
			if err := json.Unmarshal(trimmed, &mode); err != nil {
				writeError(w, http.StatusUnprocessableEntity, "升级模式参数无效")
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, Response{
		Success: false,
		Message: "请通过容器编排更新镜像",
		Data:    map[string]any{},
	})
}

// systemSyncPluginWiki 对应 V2 `POST /system/setting/PLUGIN_MARKET/sync-wiki`：
// 需要从 GitHub 拉取插件市场 Wiki，本实现不内置该能力。
func systemSyncPluginWiki(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Response{Success: false, Message: "当前版本不支持插件市场 Wiki 同步"})
}
