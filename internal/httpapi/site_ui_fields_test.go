package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

func TestSiteRSSIntervalDefaultMinAndPersistence(t *testing.T) {
	t.Parallel()

	// 默认 30 分钟
	view := siteView(database.Site{ID: 23, Name: "M-Team", URL: "https://kp.m-team.cc", Enabled: true})
	if view["rss_interval"] != 30 {
		t.Fatalf("默认 rss_interval = %v, want 30", view["rss_interval"])
	}

	// 小于 1 分钟时钳制为 1 分钟
	req := siteRequest{
		Name:        "M-Team",
		URL:         "https://kp.m-team.cc",
		RSSInterval: siteOptionalInt{Set: true, Value: 0},
	}
	rec, err := req.toSite(true, database.Site{}, nil)
	if err != nil {
		t.Fatalf("toSite: %v", err)
	}
	if rec.Config["rss_interval"] != 1 {
		t.Fatalf("rss_interval 钳制 = %v, want 1", rec.Config["rss_interval"])
	}

	// 正常值透传
	req.RSSInterval = siteOptionalInt{Set: true, Value: 15}
	rec, err = req.toSite(true, database.Site{}, nil)
	if err != nil {
		t.Fatalf("toSite(15): %v", err)
	}
	if got := siteView(rec)["rss_interval"]; got != 15 {
		t.Fatalf("rss_interval = %v, want 15", got)
	}
}

func TestReadableSiteViewExposesRuntimeStatusAndSearchStreamStatuses(t *testing.T) {
	t.Parallel()

	siteSvc := newTestHTTPAPISiteService(t,
		testSiteSpec{
			ID: 23, Key: "mteam", Name: "M-Team", URL: "https://kp.m-team.cc",
			Driver: staticSearchDriver(sitesvc.Resource{SiteID: 23, Site: "M-Team", Title: "Dune.2024", DownloadID: "1"}),
		},
		testSiteSpec{
			ID: 73, Key: "hhanclub", Name: "HHanClub", URL: "https://hhanclub.net",
			Driver: &httpapiFakeDriver{
				searchFn: func(_ context.Context, ms sitesvc.MergedSite, _ string, _ string, _ []string, _ int) (sitesvc.SiteResult, error) {
					return sitesvc.SiteResult{
						SiteID:  ms.Def.ID,
						Site:    ms.EffectiveName(),
						Status:  sitesvc.StatusNeedLogin,
						Message: "Cookie 已失效，请重新登录",
					}, nil
				},
			},
		},
	)
	deps := Dependencies{SiteService: siteSvc}

	// 未探测过的新增站点视图返回 unknown / "未验证"，不破坏已有字段。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/site/", nil)
	view := deps.readableSiteView(req, database.Site{ID: 23, Name: "M-Team", URL: "https://kp.m-team.cc", Enabled: true})
	if view["status"] != string(sitesvc.StatusUnknown) || view["status_label"] != "未验证" || view["rss_interval"] != 30 {
		t.Fatalf("readableSiteView 未探测状态字段异常: %#v", view)
	}

	// 流式搜索 SSE 事件带每站 status / status_label，done 事件带 site_statuses。
	rec := httptest.NewRecorder()
	deps.streamSearch(rec, httptest.NewRequest(http.MethodGet, "/search/title/stream?keyword=Dune", nil), "Dune")

	// 搜索成功后站点 23 状态转为 ok / "成功"。
	verifiedView := deps.readableSiteView(req, database.Site{ID: 23, Name: "M-Team", URL: "https://kp.m-team.cc", Enabled: true})
	if verifiedView["status"] != string(sitesvc.StatusOK) || verifiedView["status_label"] != "成功" {
		t.Fatalf("readableSiteView 探测后状态字段异常: %#v", verifiedView)
	}
	events := decodeSSEEvents(t, rec.Body.String())
	if len(events) < 3 {
		t.Fatalf("SSE 事件过少: %#v", events)
	}
	foundNeedLogin := false
	for _, ev := range events {
		if ev["type"] == "append" && ev["status"] == string(sitesvc.StatusNeedLogin) && ev["status_label"] == "需要登录" {
			foundNeedLogin = true
		}
	}
	if !foundNeedLogin {
		t.Fatalf("SSE append 未返回需要登录状态: %#v", events)
	}
	done := events[len(events)-1]
	if done["type"] != "done" || done["site_statuses"] == nil {
		t.Fatalf("done 事件缺少 site_statuses: %#v", done)
	}

	// 非流式搜索部分失败时，仍返回成功结果并在 message 附带失败站状态说明。
	jsonRec := httptest.NewRecorder()
	deps.searchJSON(jsonRec, httptest.NewRequest(http.MethodGet, "/search/title?keyword=Dune", nil), "Dune")
	var resp Response
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解码 JSON 搜索响应: %v", err)
	}
	if !resp.Success || !strings.Contains(resp.Message, "HHanClub") || !strings.Contains(resp.Message, "需要登录") {
		t.Fatalf("部分失败 JSON 响应 = %+v", resp)
	}
}

func TestSupportingSitesUsesFirstWinsHostPrecedence(t *testing.T) {
	t.Parallel()

	siteSvc := newTestHTTPAPISiteService(t,
		testSiteSpec{ID: 5, Key: "first", Name: "FirstSite", URL: "https://shared.example.org"},
		testSiteSpec{ID: 10001, Key: "second", Name: "SecondSite", URL: "https://www.shared.example.org"},
	)
	deps := Dependencies{SiteService: siteSvc}
	rec := httptest.NewRecorder()
	deps.supportingSites(rec, httptest.NewRequest(http.MethodGet, "/api/v1/site/supporting", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("supportingSites status = %d, want 200", rec.Code)
	}
	var payload map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode supportingSites: %v", err)
	}
	entry, ok := payload["shared.example.org"]
	if !ok {
		t.Fatalf("missing shared.example.org in supportingSites: %#v", payload)
	}
	if gotID, _ := entry["id"].(float64); int(gotID) != 5 {
		t.Fatalf("supportingSites host owner id = %v, want first-loaded 5", entry["id"])
	}
}
