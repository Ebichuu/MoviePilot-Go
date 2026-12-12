package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

// plainResponseWriter 不实现 http.Flusher。
type plainResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *plainResponseWriter) Header() http.Header { return w.header }

func (w *plainResponseWriter) Write(payload []byte) (int, error) { return w.body.Write(payload) }

func (w *plainResponseWriter) WriteHeader(status int) { w.status = status }

func searchStreamErrorDriver(err error) *httpapiFakeDriver {
	return &httpapiFakeDriver{
		searchFn: func(_ context.Context, ms sitesvc.MergedSite, _ string, _ string, _ []string, _ int) (sitesvc.SiteResult, error) {
			return sitesvc.SiteResult{
				SiteID:  ms.Def.ID,
				Site:    ms.EffectiveName(),
				Status:  sitesvc.StatusNetworkError,
				Message: err.Error(),
			}, err
		},
	}
}

// TestStreamSearchBranches 覆盖流式搜索的三条出口与 SSE 事件序列。
func TestStreamSearchBranches(t *testing.T) {
	// 站点参数非法：直接 400，不建立流。
	recorder := httptest.NewRecorder()
	Dependencies{}.streamSearch(recorder, httptest.NewRequest(http.MethodGet, "/search/title/stream?sites=abc", nil), "kw")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("站点参数非法 = %d", recorder.Code)
	}

	// 响应不支持 Flush：500。
	plain := &plainResponseWriter{header: http.Header{}}
	Dependencies{}.streamSearch(plain, httptest.NewRequest(http.MethodGet, "/search/title/stream", nil), "kw")
	if plain.status != http.StatusInternalServerError {
		t.Fatalf("不支持流式 = %d", plain.status)
	}

	// 没有站点服务：先发一帧 progress，再直接 done。
	recorder = httptest.NewRecorder()
	Dependencies{}.streamSearch(recorder, httptest.NewRequest(http.MethodGet, "/search/title/stream", nil), "kw")
	body := recorder.Body.String()
	if !strings.Contains(body, `"stage":"searching"`) || !strings.Contains(body, `"type":"done"`) {
		t.Fatalf("无搜索引擎 = %s", body)
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("Content-Type = %q", contentType)
	}

	// 有资源：append 事件里带资源条目，done 里带总数。
	published := time.Now().Add(-90 * time.Minute)
	recorder = httptest.NewRecorder()
	Dependencies{
		SiteService: newTestHTTPAPISiteService(t, testSiteSpec{
			ID: 7, Key: "site-a", Name: "站A",
			Driver: staticSearchDriver(
				sitesvc.Resource{Site: "站A", SiteID: 7, Title: "某剧.S01E01.1080p", DownloadID: "abc", PublishedAt: published},
				sitesvc.Resource{Site: "站A", SiteID: 7, Title: "另一部.2020", DownloadID: "def"},
			),
		}),
	}.streamSearch(recorder, httptest.NewRequest(http.MethodGet, "/search/title/stream?page=1", nil), "某剧")
	body = recorder.Body.String()
	if !strings.Contains(body, `"type":"append"`) || !strings.Contains(body, "某剧.S01E01.1080p") {
		t.Fatalf("资源事件 = %s", body)
	}
	if !strings.Contains(body, `"total_items":2`) || !strings.Contains(body, "搜索完成，共 2 个资源") {
		t.Fatalf("完成事件 = %s", body)
	}

	// 站点失败不中断流：该站点发一帧 success=false 的 append，随后照常 done。
	recorder = httptest.NewRecorder()
	Dependencies{
		SiteService: newTestHTTPAPISiteService(t, testSiteSpec{
			ID: 8, Key: "site-b", Name: "站B",
			Driver: searchStreamErrorDriver(errors.New("上游 502")),
		}),
	}.streamSearch(recorder, httptest.NewRequest(http.MethodGet, "/search/title/stream", nil), "kw")
	body = recorder.Body.String()
	if !strings.Contains(body, `"success":false`) || !strings.Contains(body, "上游 502") ||
		!strings.Contains(body, `"type":"done"`) {
		t.Fatalf("站点失败 = %s", body)
	}
}

// TestSearchJSONBranches 覆盖 JSON 搜索的四条出口。
func TestSearchJSONBranches(t *testing.T) {
	// 站点参数非法：400。
	recorder := httptest.NewRecorder()
	Dependencies{}.searchJSON(recorder, httptest.NewRequest(http.MethodGet, "/search?sites=abc", nil), "kw")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("站点参数非法 = %d", recorder.Code)
	}

	// 没有搜索引擎：200 + 业务提示。
	recorder = httptest.NewRecorder()
	Dependencies{}.searchJSON(recorder, httptest.NewRequest(http.MethodGet, "/search", nil), "kw")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "未搜索到任何资源") {
		t.Fatalf("无搜索引擎 = %d %s", recorder.Code, recorder.Body.String())
	}

	// 全部站点失败时应返回 502 与具体失败原因，不能静默吞错。
	recorder = httptest.NewRecorder()
	Dependencies{
		SiteService: newTestHTTPAPISiteService(t, testSiteSpec{
			ID: 8, Key: "site-b", Name: "站B",
			Driver: searchStreamErrorDriver(errors.New("上游 502")),
		}),
	}.searchJSON(recorder, httptest.NewRequest(http.MethodGet, "/search", nil), "kw")
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "上游 502") {
		t.Fatalf("站点失败 = %d %s", recorder.Code, recorder.Body.String())
	}

	// 没有结果：200 + 业务提示。
	recorder = httptest.NewRecorder()
	Dependencies{
		SiteService: newTestHTTPAPISiteService(t, testSiteSpec{
			ID: 9, Key: "site-c", Name: "站C",
			Driver: staticSearchDriver(),
		}),
	}.searchJSON(recorder, httptest.NewRequest(http.MethodGet, "/search", nil), "kw")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "未搜索到任何资源") {
		t.Fatalf("空结果 = %d %s", recorder.Code, recorder.Body.String())
	}

	// 正常结果：data 里是 V2 Context 投影。
	recorder = httptest.NewRecorder()
	Dependencies{
		SiteService: newTestHTTPAPISiteService(t, testSiteSpec{
			ID: 3, Key: "site-d", Name: "站D",
			Driver: staticSearchDriver(sitesvc.Resource{
				Site: "站D", SiteID: 3, Title: "某剧.S02E03.2160p", DownloadID: "xyz", Seeders: 12,
			}),
		}),
	}.searchJSON(recorder, httptest.NewRequest(http.MethodGet, "/search?page=2", nil), "某剧")
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, "某剧.S02E03.2160p") ||
		!strings.Contains(body, "/api/v1/resource/download/3/xyz") {
		t.Fatalf("正常结果 = %d %s", recorder.Code, body)
	}
}

// TestSearchProjectionHelpers 覆盖分页、时间与资源落地地址的边界。
func TestSearchProjectionHelpers(t *testing.T) {
	if page := parseSearchPage("abc"); page != 0 {
		t.Fatalf("非法页码 = %d", page)
	}
	if page := parseSearchPage("-2"); page != 0 {
		t.Fatalf("负页码 = %d", page)
	}
	if page := parseSearchPage(" 3 "); page != 3 {
		t.Fatalf("页码 = %d", page)
	}

	if value := publishedDate(time.Time{}, nil); value != nil {
		t.Fatalf("零时间 = %v", value)
	}
	moment := time.Date(2024, 3, 4, 5, 6, 7, 0, time.UTC)
	if value := publishedDate(moment, nil); value != "2024-03-04 05:06:07" {
		t.Fatalf("UTC 时间 = %v", value)
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("缺少时区数据: %v", err)
	}
	if value := publishedDate(moment, shanghai); value != "2024-03-04 13:06:07" {
		t.Fatalf("本地时间 = %v", value)
	}

	if value := elapsed(time.Time{}); value != "" {
		t.Fatalf("零时间间隔 = %q", value)
	}
	if value := elapsed(time.Now().Add(2 * time.Hour)); value != "" {
		t.Fatalf("未来时间间隔 = %q", value)
	}
	if value := elapsed(time.Now().Add(-30 * time.Minute)); !strings.HasSuffix(value, "分钟") {
		t.Fatalf("分钟间隔 = %q", value)
	}
	if value := elapsed(time.Now().Add(-(3*time.Hour + 10*time.Minute))); !strings.Contains(value, "小时") {
		t.Fatalf("小时间隔 = %q", value)
	}
	if value := elapsed(time.Now().Add(-(49 * time.Hour))); !strings.Contains(value, "天") {
		t.Fatalf("天间隔 = %q", value)
	}

	if value := localResourceEnclosure(sitesvc.Resource{SiteID: 0, DownloadID: "abc"}); value != "" {
		t.Fatalf("无站点 ID = %q", value)
	}
	if value := localResourceEnclosure(sitesvc.Resource{SiteID: 7}); value != "" {
		t.Fatalf("无下载 ID = %q", value)
	}
	if value := localResourceEnclosure(sitesvc.Resource{SiteID: 7, DownloadID: "a/b"}); value != "/api/v1/resource/download/7/a%2Fb" {
		t.Fatalf("落地地址 = %q", value)
	}

	if items := searchAppendEvent("站", nil, 1, 0, 0)["items"]; items == nil {
		t.Fatal("空条目应归一成空数组")
	}
	if done := searchDoneEvent(0); done["type"] != "done" {
		t.Fatalf("完成事件 = %v", done)
	}
}
