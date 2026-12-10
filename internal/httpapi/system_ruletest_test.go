package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type fakeSchedulerRunner struct {
	triggered bool
	err       error
	jobs      []string
}

func (f *fakeSchedulerRunner) RunScheduler(_ context.Context, jobID string) (bool, error) {
	f.jobs = append(f.jobs, jobID)
	return f.triggered, f.err
}

type fakeMediaServerPlayback struct {
	playback MediaServerPlayback
	found    bool
	err      error
	items    []string
}

func (f *fakeMediaServerPlayback) PlayMediaServerItem(_ context.Context, itemID string) (MediaServerPlayback, bool, error) {
	f.items = append(f.items, itemID)
	return f.playback, f.found, f.err
}

func TestRuleTestMetaInfoParsesTitle(t *testing.T) {
	info := ruleTestMetaInfo("Show.Name.S01E02.2020.1080p", "简中字幕")
	if info["title"] != "Show Name" || info["year"] != "2020" {
		t.Fatalf("meta_info = %#v", info)
	}
	if info["type"] != "电视剧" {
		t.Fatalf("type = %#v", info["type"])
	}
	if info["season"] == "" || info["episode"] == "" {
		t.Fatalf("季集未识别: %#v", info)
	}
	if info["original_name"] == nil || info["en_title"] != info["title"] {
		t.Fatalf("original/en 字段 = %#v", info)
	}

	// 只有副标题时也不 panic，字段齐全。
	empty := ruleTestMetaInfo("", "")
	for _, key := range []string{"title", "en_title", "year", "season", "episode", "type", "original_name"} {
		if _, ok := empty[key]; !ok {
			t.Fatalf("缺少字段 %q: %#v", key, empty)
		}
	}
}

func TestSystemRuleTestGuards(t *testing.T) {
	// 空标题。
	recorder := httptest.NewRecorder()
	Dependencies{}.systemRuleTest(recorder, httptest.NewRequest(http.MethodGet, "/system/ruletest?rulegroup_name=默认", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "标题不能为空" {
		t.Fatalf("空标题 = %+v", body)
	}

	// 没有设置存储 → 规则组为空 → 报「不存在」并带上回显数据。
	recorder = httptest.NewRecorder()
	Dependencies{}.systemRuleTest(recorder, httptest.NewRequest(http.MethodGet,
		"/system/ruletest?title=Show.S01E01&subtitle=%E5%AD%97%E5%B9%95&rulegroup_name=%E9%BB%98%E8%AE%A4", nil))
	var body struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应: %v; body=%s", err, recorder.Body.String())
	}
	if body.Success || body.Message != "过滤规则组 默认 不存在！" {
		t.Fatalf("缺规则组 = %s", recorder.Body.String())
	}
	if body.Data["title"] != "Show.S01E01" || body.Data["subtitle"] != "字幕" ||
		body.Data["rulegroup_name"] != "默认" || body.Data["matched"] != false ||
		body.Data["rulegroup"] != nil || body.Data["media_info"] != nil || body.Data["priority"] != nil {
		t.Fatalf("回显数据 = %#v", body.Data)
	}
	if meta, ok := body.Data["meta_info"].(map[string]any); !ok || meta["title"] == "" {
		t.Fatalf("meta_info = %#v", body.Data["meta_info"])
	}
}

func TestSystemUpgradeAndWikiStubs(t *testing.T) {
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		message string
	}{
		{name: "升级", handler: systemUpgrade, message: "请通过容器编排更新镜像"},
		{name: "Wiki 同步", handler: systemSyncPluginWiki, message: "当前版本不支持插件市场 Wiki 同步"},
	} {
		recorder := httptest.NewRecorder()
		test.handler(recorder, httptest.NewRequest(http.MethodPost, "/system", nil))
		body := decodeResponseBody(t, recorder.Body.Bytes())
		if body.Success || body.Message != test.message {
			t.Fatalf("%s = %+v", test.name, body)
		}
	}
}

func TestSystemRunScheduler(t *testing.T) {
	// 缺 jobid。
	recorder := httptest.NewRecorder()
	Dependencies{}.systemRunScheduler(recorder, httptest.NewRequest(http.MethodGet, "/system/runscheduler", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "命令不能为空！" {
		t.Fatalf("空 jobid = %+v", body)
	}

	// 没有调度器。
	recorder = httptest.NewRecorder()
	Dependencies{}.systemRunScheduler(recorder, httptest.NewRequest(http.MethodGet, "/system/runscheduler?jobid=rss", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "后台服务不可用" {
		t.Fatalf("无调度器 = %+v", body)
	}

	// 调度器不认识该服务时对齐 V2 返回 success=true（静默 no-op）；执行报错返回 success=false。
	unknownRunner := &fakeSchedulerRunner{triggered: false}
	recorder = httptest.NewRecorder()
	Dependencies{Scheduler: unknownRunner}.systemRunScheduler(recorder, httptest.NewRequest(http.MethodGet, "/system/runscheduler?jobid=unknown", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); !body.Success {
		t.Fatalf("未知 jobid = %+v, want success=true", body)
	}
	if len(unknownRunner.jobs) != 1 || unknownRunner.jobs[0] != "unknown" {
		t.Fatalf("jobid 未透传: %v", unknownRunner.jobs)
	}

	errRunner := &fakeSchedulerRunner{triggered: true, err: errors.New("boom")}
	recorder = httptest.NewRecorder()
	Dependencies{Scheduler: errRunner}.systemRunScheduler(recorder, httptest.NewRequest(http.MethodGet, "/system/runscheduler?jobid=rss", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "后台服务不存在" {
		t.Fatalf("调度失败 = %+v", body)
	}
	if len(errRunner.jobs) != 1 || errRunner.jobs[0] != "rss" {
		t.Fatalf("jobid 未透传: %v", errRunner.jobs)
	}

	// 成功触发。
	runner := &fakeSchedulerRunner{triggered: true}
	recorder = httptest.NewRecorder()
	Dependencies{Scheduler: runner}.systemRunScheduler(recorder, httptest.NewRequest(http.MethodGet, "/system/runscheduler?jobid=rss", nil))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); !body.Success {
		t.Fatalf("成功触发 = %+v", body)
	}
}

func TestMediaServerPlaybackResolution(t *testing.T) {
	playRequest := func(itemID string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, "/mediaserver/play/item", nil)
		routeContext := chi.NewRouteContext()
		routeContext.URLParams.Add("*", itemID)
		return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	}

	// 空 itemid。
	recorder := httptest.NewRecorder()
	Dependencies{}.mediaServerPlay(recorder, playRequest("   "))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "参数错误" {
		t.Fatalf("空 itemid = %+v", body)
	}

	// 未配置媒体服务器。
	recorder = httptest.NewRecorder()
	Dependencies{}.mediaServerPlay(recorder, playRequest("/library/item/1"))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "未配置媒体服务器" {
		t.Fatalf("无媒体服务器 = %+v", body)
	}

	// 未找到 / 报错 / 空 URL 同一文案。
	for _, source := range []*fakeMediaServerPlayback{
		{found: false},
		{found: true, err: errors.New("boom")},
		{found: true, playback: MediaServerPlayback{URL: "  "}},
	} {
		recorder = httptest.NewRecorder()
		Dependencies{MediaServerPlayback: source}.mediaServerPlay(recorder, playRequest("/library/item/1"))
		if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "未找到播放地址" {
			t.Fatalf("未找到播放地址 = %+v", body)
		}
	}

	// 命中：itemid 去掉首尾斜杠后透传，返回成功与播放结构。
	source := &fakeMediaServerPlayback{
		found:    true,
		playback: MediaServerPlayback{URL: "https://emby.test/web/index.html#!/item?id=1", ItemID: "1", ServerType: "emby"},
	}
	recorder = httptest.NewRecorder()
	Dependencies{MediaServerPlayback: source}.mediaServerPlay(recorder, playRequest("/library/item/1/"))
	if len(source.items) != 1 || source.items[0] != "library/item/1" {
		t.Fatalf("itemid = %v", source.items)
	}
	var body struct {
		Success bool                `json:"success"`
		Data    MediaServerPlayback `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析播放响应: %v; body=%s", err, recorder.Body.String())
	}
	if !body.Success || body.Data.URL != source.playback.URL || body.Data.ServerType != "emby" {
		t.Fatalf("播放响应 = %s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "error") {
		t.Fatalf("响应不应包含错误字段: %s", recorder.Body.String())
	}
}

func TestSystemRuleTestBuiltinBestVersionPreset(t *testing.T) {
	rec := httptest.NewRecorder()
	Dependencies{}.systemRuleTest(rec, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Dune.2021.2160p.UHD.BluRay.REMUX.HEVC&subtitle=%E4%B8%AD%E5%AD%97&rulegroup_name=%E5%86%85%E7%BD%AE%E6%B4%97%E7%89%88",
		nil,
	))
	var resp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}
	if !resp.Success || resp.Data["matched"] != true || resp.Data["priority"] != float64(2) || resp.Data["pri_order"] != float64(99) || resp.Data["will_complete_best_version"] != false {
		t.Fatalf("unexpected builtin wash ruletest response: %+v", resp)
	}
}

func TestSystemRuleTestEmptyGroupAndTypedCategorizedEvaluation(t *testing.T) {
	// 1. 空规则组名应给出明确提示而非 "过滤规则组  不存在！"
	recEmptyGroup := httptest.NewRecorder()
	Dependencies{}.systemRuleTest(recEmptyGroup, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Dune.2021.2160p&rulegroup_name=",
		nil,
	))
	emptyBody := decodeResponseBody(t, recEmptyGroup.Body.Bytes())
	if emptyBody.Success || emptyBody.Message != "请选择过滤规则组" {
		t.Fatalf("empty rulegroup_name = %+v", emptyBody)
	}

	// 2. 带 media_type/category 的规则组在未命中正则时绝不能误判 matched:true，在命中时返回正确 priority
	kv := &memorySettingsKV{}
	_ = kv.SetSetting(context.Background(), ruleTestGroupsSetting, []map[string]any{
		{"name": "电影4K", "rule_string": "4K > 1080P", "media_type": "电影", "category": "动画电影"},
		{"name": "空规则组", "rule_string": "", "media_type": "", "category": ""},
	}, false)
	deps := Dependencies{UserConfigs: kv}

	// 720p 电影未命中 "4K > 1080P" -> success=false, matched=false, priority=nil
	recMiss := httptest.NewRecorder()
	deps.systemRuleTest(recMiss, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Spirited.Away.2001.720p.WEB-DL&rulegroup_name=%E7%94%B5%E5%BD%B14K",
		nil,
	))
	var missResp struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recMiss.Body.Bytes(), &missResp); err != nil {
		t.Fatalf("unmarshal miss: %v", err)
	}
	if missResp.Success || missResp.Data["matched"] != false || missResp.Data["priority"] != nil || missResp.Message != "不符合过滤规则！" {
		t.Fatalf("expected non-match for 720p against 4K>1080P group, got %+v", missResp)
	}
	if _, hasTI := missResp.Data["torrent_info"].(map[string]any); !hasTI {
		t.Fatalf("expected torrent_info in ruletest response: %+v", missResp.Data)
	}

	// 电视剧标题测电影规则组 -> 类型不匹配 success=false, matched=false
	recTypeMismatch := httptest.NewRecorder()
	deps.systemRuleTest(recTypeMismatch, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Show.S01E01.2160p.WEB-DL&rulegroup_name=%E7%94%B5%E5%BD%B14K",
		nil,
	))
	if err := json.Unmarshal(recTypeMismatch.Body.Bytes(), &missResp); err != nil {
		t.Fatalf("unmarshal type mismatch: %v", err)
	}
	if missResp.Success || missResp.Data["matched"] != false || missResp.Message != "不符合过滤规则！" {
		t.Fatalf("expected media_type mismatch, got %+v", missResp)
	}

	// 2160p 电影命中第 1 档 -> matched=true, priority=1
	recHit := httptest.NewRecorder()
	deps.systemRuleTest(recHit, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Spirited.Away.2001.2160p.WEB-DL&rulegroup_name=%E7%94%B5%E5%BD%B14K",
		nil,
	))
	var hitResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recHit.Body.Bytes(), &hitResp); err != nil {
		t.Fatalf("unmarshal hit: %v", err)
	}
	if !hitResp.Success || hitResp.Data["matched"] != true || hitResp.Data["priority"] != float64(1) {
		t.Fatalf("expected priority 1 match, got %+v", hitResp)
	}

	// 空 rule_string 规则组 -> success=false, matched=false
	recEmptyRule := httptest.NewRecorder()
	deps.systemRuleTest(recEmptyRule, httptest.NewRequest(
		http.MethodGet,
		"/system/ruletest?title=Spirited.Away.2001.2160p&rulegroup_name=%E7%A9%BA%E8%A7%84%E5%88%99%E7%BB%84",
		nil,
	))
	if err := json.Unmarshal(recEmptyRule.Body.Bytes(), &missResp); err != nil {
		t.Fatalf("unmarshal empty rule: %v", err)
	}
	if missResp.Success || missResp.Data["matched"] != false || missResp.Data["priority"] != nil {
		t.Fatalf("expected matched=false on empty rule_string, got %+v", missResp)
	}
}

func TestSystemModuleHealthAndSettingDefaultsAndMediaServerSanitize(t *testing.T) {
	deps := Dependencies{Storage: &storageFake{}}

	recList := httptest.NewRecorder()
	deps.systemModuleList(recList, httptest.NewRequest(http.MethodGet, "/api/v1/system/modulelist", nil))
	var listResp struct {
		Success bool `json:"success"`
		Data    struct {
			Modules []map[string]any `json:"modules"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil || !listResp.Success || len(listResp.Data.Modules) != 9 {
		t.Fatalf("systemModuleList = %s (err=%v)", recList.Body.String(), err)
	}

	modReq := func(id string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/system/moduletest/"+id, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("moduleid", id)
		return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	}

	// StorageModule 已注入 Storage -> success=true
	recStorageMod := httptest.NewRecorder()
	deps.systemModuleTest(recStorageMod, modReq("StorageModule"))
	if body := decodeResponseBody(t, recStorageMod.Body.Bytes()); !body.Success {
		t.Fatalf("StorageModule = %+v", body)
	}

	// DownloaderModule 未配置 -> success=false 且 message=""（前端显示灰色「未启用」而非红错）
	recDlMod := httptest.NewRecorder()
	deps.systemModuleTest(recDlMod, modReq("DownloaderModule"))
	if body := decodeResponseBody(t, recDlMod.Body.Bytes()); body.Success || body.Message != "" {
		t.Fatalf("DownloaderModule unconfigured = %+v", body)
	}

	// SetupWizard 具体模块 ID -> success=true；WechatClawBotModule -> success=false + 明确拒绝
	recWiz := httptest.NewRecorder()
	deps.systemModuleTest(recWiz, modReq("QbittorrentModule"))
	if body := decodeResponseBody(t, recWiz.Body.Bytes()); !body.Success {
		t.Fatalf("QbittorrentModule = %+v", body)
	}
	recClaw := httptest.NewRecorder()
	deps.systemModuleTest(recClaw, modReq("WechatClawBotModule"))
	if body := decodeResponseBody(t, recClaw.Body.Bytes()); body.Success || body.Message == "" {
		t.Fatalf("WechatClawBotModule = %+v", body)
	}

	// normalizeLoadedSettingValue 默认值与未知键 null 契约
	if got := deps.normalizeLoadedSettingValue("SEARCH_SOURCE", nil, false); got != "themoviedb" {
		t.Fatalf("SEARCH_SOURCE default = %#v", got)
	}
	if got, ok := deps.normalizeLoadedSettingValue("TorrentsPriority", "torrent, seeder", true).([]string); !ok || len(got) != 2 || got[1] != "seeder" {
		t.Fatalf("TorrentsPriority csv = %#v", got)
	}
	if got := deps.normalizeLoadedSettingValue("MissingUnknownKey", nil, false); got != nil {
		t.Fatalf("unknown key = %#v, want nil", got)
	}

	// sanitizeMediaServersRawJSON 兼容空串 sync_interval 与 V2 switchs 字段
	sanitized := sanitizeMediaServersRawJSON([]byte(`[{"name":"Emby","type":"emby","enabled":true,"sync_interval":"","switchs":[],"config":{"host":"http://127.0.0.1:8096","apikey":"k","scan_type":""}}]`))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/setting/MediaServers", strings.NewReader(string(sanitized)))
	servers, err := readMediaServersRequest(req, 1<<20)
	if err != nil || len(servers) != 1 || servers[0].SyncInterval != 0 {
		t.Fatalf("readMediaServersRequest after sanitize: servers=%+v err=%v", servers, err)
	}
}

func TestSystemUpgradeBodyValidationParity(t *testing.T) {
	// Empty body or JSON string mode returns 200 with success=false and empty data map.
	for _, body := range []string{"", `"release"`, "null"} {
		rec := httptest.NewRecorder()
		systemUpgrade(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("body=%q status=%d want=200", body, rec.Code)
		}
		decoded := decodeResponseBody(t, rec.Body.Bytes())
		if decoded.Success || decoded.Message == "" || !strings.Contains(rec.Body.String(), `"data":{}`) {
			t.Fatalf("body=%q decoded=%+v raw=%s", body, decoded, rec.Body.String())
		}
	}
	// Object body fails V2 Body() string validation with 422.
	recBad := httptest.NewRecorder()
	systemUpgrade(recBad, httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade", strings.NewReader(`{"mode":"release"}`)))
	if recBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("object body status=%d want=422 body=%s", recBad.Code, recBad.Body.String())
	}
}
