package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

const siteProbeTestWaitTimeout = time.Second

type recordedSiteStatistic struct {
	domain     string
	success    bool
	elapsed    time.Duration
	contextErr error
}

type fakeSiteStatisticStore struct {
	mu                 sync.Mutex
	records            []recordedSiteStatistic
	statistics         []database.SiteStatistic
	statisticsByDomain map[string]database.SiteStatistic
	queriedDomains     []string
	recordErr          error
	listErr            error
	lookupErr          error
}

func (s *fakeSiteStatisticStore) RecordSiteTest(ctx context.Context, domain string, success bool, elapsed time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, recordedSiteStatistic{
		domain: domain, success: success, elapsed: elapsed, contextErr: ctx.Err(),
	})
	return s.recordErr
}

func (s *fakeSiteStatisticStore) ListSiteStatistics(context.Context) ([]database.SiteStatistic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	return append([]database.SiteStatistic(nil), s.statistics...), nil
}

func (s *fakeSiteStatisticStore) SiteStatisticByDomain(_ context.Context, domain string) (database.SiteStatistic, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queriedDomains = append(s.queriedDomains, domain)
	if s.lookupErr != nil {
		return database.SiteStatistic{}, false, s.lookupErr
	}
	statistic, found := s.statisticsByDomain[domain]
	if !found {
		return database.SiteStatistic{Domain: domain, Note: map[string]int{}}, false, nil
	}
	return statistic, true, nil
}

func (s *fakeSiteStatisticStore) recorded() []recordedSiteStatistic {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedSiteStatistic(nil), s.records...)
}

func (s *fakeSiteStatisticStore) queried() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queriedDomains...)
}

func TestSiteProbeRecordsStatisticsWithoutChangingProbeResult(t *testing.T) {
	tests := []struct {
		name        string
		site        database.Site
		probeErr    error
		recordErr   error
		wantSuccess bool
		wantMessage string
		wantDomain  string
	}{
		{
			name: "成功使用持久化域名",
			site: database.Site{
				ID: 7, Name: "Fixture", Domain: " Fixture.EXAMPLE. ", URL: "https://ignored.example", Adapter: "fixture", Enabled: true,
			},
			wantSuccess: true,
			wantMessage: "连接成功",
			wantDomain:  "fixture.example",
		},
		{
			name: "失败从站点地址推导域名",
			site: database.Site{
				ID: 7, Name: "Fixture", URL: "https://Fallback.EXAMPLE./path", Adapter: "fixture", Enabled: true,
			},
			probeErr:    errors.New("upstream cookie=session-secret"),
			wantMessage: "站点连接失败",
			wantDomain:  "fallback.example",
		},
		{
			name: "统计写入失败不覆盖成功响应",
			site: database.Site{
				ID: 7, Name: "Fixture", Domain: "fixture.example", URL: "https://fixture.example", Adapter: "fixture", Enabled: true,
			},
			recordErr:   errors.New("database unavailable"),
			wantSuccess: true,
			wantMessage: "连接成功",
			wantDomain:  "fixture.example",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statistics := &fakeSiteStatisticStore{recordErr: tt.recordErr}
			siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
				ID: tt.site.ID, Key: "fixture", Name: tt.site.Name, URL: tt.site.URL,
				Driver: &httpapiFakeDriver{
					testFn: func(_ context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
						if tt.probeErr != nil {
							return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNetworkError, Message: "站点连接失败", Recordable: true}, tt.probeErr
						}
						return sitesvc.TestResult{SiteID: ms.Def.ID, Success: true, Status: sitesvc.StatusOK, Message: "连接成功", Recordable: true}, nil
					},
				},
			})
			deps := Dependencies{
				Sites:          &fakeSiteStore{sites: map[int]database.Site{tt.site.ID: tt.site}},
				SiteStatistics: statistics,
				SiteService:    siteSvc,
			}
			router := chi.NewRouter()
			deps.registerSiteCompatibility(router)

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/site/test/7", nil))

			var result Response
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || result.Success != tt.wantSuccess || result.Message != tt.wantMessage {
				t.Fatalf("探测响应不匹配: status=%d result=%#v", response.Code, result)
			}
			records := statistics.recorded()
			if len(records) != 1 {
				t.Fatalf("统计记录数=%d, want 1", len(records))
			}
			if records[0].domain != tt.wantDomain || records[0].success != tt.wantSuccess || records[0].contextErr != nil {
				t.Fatalf("统计记录不匹配: %#v", records[0])
			}
			if records[0].elapsed < 0 {
				t.Fatalf("探测耗时为负数: %s", records[0].elapsed)
			}
		})
	}
}

func TestSiteProbeRequestCancellationDoesNotRecordSiteFailure(t *testing.T) {
	probeStarted := make(chan struct{})
	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 8, Key: "cancelled", Name: "Cancelled", URL: "https://cancelled.example",
		Driver: &httpapiFakeDriver{
			testFn: func(ctx context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
				close(probeStarted)
				<-ctx.Done()
				return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusNetworkError, Message: "连接测试已取消", Recordable: false}, ctx.Err()
			},
		},
	})
	statistics := &fakeSiteStatisticStore{}
	deps := Dependencies{
		Sites: &fakeSiteStore{sites: map[int]database.Site{8: {
			ID: 8, Name: "Cancelled", Domain: "cancelled.example", URL: "https://cancelled.example", Adapter: "fixture", Enabled: true,
		}}},
		SiteStatistics: statistics,
		SiteService:    siteSvc,
	}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)

	requestContext, cancelRequest := context.WithCancel(t.Context())
	t.Cleanup(cancelRequest)
	request := httptest.NewRequest(http.MethodGet, "/site/test/8", nil).WithContext(requestContext)
	cancelDone := make(chan struct{})
	var cancelErr error
	go func() {
		defer close(cancelDone)
		timer := time.NewTimer(siteProbeTestWaitTimeout)
		defer timer.Stop()
		select {
		case <-probeStarted:
		case <-timer.C:
			cancelErr = errors.New("站点探测未在超时内开始")
		case <-t.Context().Done():
			cancelErr = t.Context().Err()
		}
		cancelRequest()
	}()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	waitForSiteProbeTestSignal(t, cancelDone, "取消请求的 goroutine 未结束")
	if cancelErr != nil {
		t.Fatal(cancelErr)
	}

	var result Response
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Success || result.Message != "连接测试已取消" {
		t.Fatalf("取消响应不匹配: status=%d result=%#v", response.Code, result)
	}
	if records := statistics.recorded(); len(records) != 0 {
		t.Fatalf("请求取消被错误记录为站点失败: %#v", records)
	}
}

func TestSiteProbeStatisticWriteUsesDetachedContext(t *testing.T) {
	requestContext, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	statistics := &fakeSiteStatisticStore{}
	deps := Dependencies{SiteStatistics: statistics}
	request := httptest.NewRequest(http.MethodGet, "/site/test/10", nil).WithContext(requestContext)
	deps.recordSiteTestStatistic(request, database.Site{
		ID: 10, Domain: "detached.example", URL: "https://detached.example",
	}, false, time.Second)

	records := statistics.recorded()
	if len(records) != 1 || records[0].success || records[0].contextErr != nil {
		t.Fatalf("统计写入未脱离已取消的请求上下文: %#v", records)
	}
}

func TestSiteProbeDoesNotRecordUnrecordableResult(t *testing.T) {
	statistics := &fakeSiteStatisticStore{}
	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: 9, Key: "busy", Name: "Busy", URL: "https://busy.example",
		Driver: &httpapiFakeDriver{
			testFn: func(_ context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
				return sitesvc.TestResult{SiteID: ms.Def.ID, Success: false, Status: sitesvc.StatusPaused, Message: "站点暂停中", Recordable: false}, nil
			},
		},
	})
	deps := Dependencies{
		Sites: &fakeSiteStore{sites: map[int]database.Site{9: {
			ID: 9, Name: "Busy", Domain: "busy.example", URL: "https://busy.example", Adapter: "fixture", Enabled: true,
		}}},
		SiteStatistics: statistics,
		SiteService:    siteSvc,
	}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/site/test/9", nil))
	var result Response
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Success || result.Message != "站点暂停中" {
		t.Fatalf("暂停响应不匹配: status=%d result=%#v", response.Code, result)
	}
	if records := statistics.recorded(); len(records) != 0 {
		t.Fatalf("非可记录状态被错误记入统计: %#v", records)
	}
}

func TestSiteProbeUsesSiteService(t *testing.T) {
	var currentCalls atomic.Int32
	statistics := &fakeSiteStatisticStore{}
	site := database.Site{
		ID: 11, Name: "Current", Domain: "current.example", URL: "https://current.example", Adapter: "fixture", Enabled: true,
	}
	siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
		ID: site.ID, Key: "current", Name: site.Name, URL: site.URL,
		Driver: &httpapiFakeDriver{
			testFn: func(_ context.Context, ms sitesvc.MergedSite) (sitesvc.TestResult, error) {
				currentCalls.Add(1)
				return sitesvc.TestResult{SiteID: ms.Def.ID, Success: true, Status: sitesvc.StatusOK, Message: "连接成功", Recordable: true}, nil
			},
		},
	})
	deps := Dependencies{
		Sites:          &fakeSiteStore{sites: map[int]database.Site{site.ID: site}},
		SiteStatistics: statistics,
		SiteService:    siteSvc,
	}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/site/test/11", nil))

	if response.Code != http.StatusOK || currentCalls.Load() != 1 {
		t.Fatalf("探测未调用站点服务: status=%d current=%d body=%s",
			response.Code, currentCalls.Load(), response.Body.String())
	}
	records := statistics.recorded()
	if len(records) != 1 || records[0].domain != "current.example" || !records[0].success {
		t.Fatalf("当前站点统计不匹配: %#v", records)
	}
}

func TestSiteStatisticHandlers(t *testing.T) {
	want := database.SiteStatistic{
		Domain: "fixture.example", Success: 3, Fail: 1, Seconds: 2,
		LastState: 0, LastModified: "2026-08-11 12:00:00",
		Note: map[string]int{"2026-08-11 12:00:00": 2},
	}
	statistics := &fakeSiteStatisticStore{
		statistics:         []database.SiteStatistic{want},
		statisticsByDomain: map[string]database.SiteStatistic{"fixture.example": want},
	}
	deps := Dependencies{SiteStatistics: statistics}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)

	listResponse := httptest.NewRecorder()
	router.ServeHTTP(listResponse, httptest.NewRequest(http.MethodGet, "/site/statistic", nil))
	var list []database.SiteStatistic
	if err := json.Unmarshal(listResponse.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if listResponse.Code != http.StatusOK || !reflect.DeepEqual(list, []database.SiteStatistic{want}) {
		t.Fatalf("统计列表不匹配: status=%d list=%#v", listResponse.Code, list)
	}

	detailResponse := httptest.NewRecorder()
	router.ServeHTTP(detailResponse, httptest.NewRequest(http.MethodGet, "/site/statistic/Fixture.EXAMPLE.", nil))
	var detail database.SiteStatistic
	if err := json.Unmarshal(detailResponse.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detailResponse.Code != http.StatusOK || !reflect.DeepEqual(detail, want) {
		t.Fatalf("单站统计不匹配: status=%d detail=%#v", detailResponse.Code, detail)
	}
	if got := statistics.queried(); !reflect.DeepEqual(got, []string{"fixture.example"}) {
		t.Fatalf("查询域名未规范化: %#v", got)
	}

	missingResponse := httptest.NewRecorder()
	router.ServeHTTP(missingResponse, httptest.NewRequest(http.MethodGet, "/site/statistic/Missing.EXAMPLE.", nil))
	var missing map[string]json.RawMessage
	if err := json.Unmarshal(missingResponse.Body.Bytes(), &missing); err != nil {
		t.Fatal(err)
	}
	if missingResponse.Code != http.StatusOK || string(missing["domain"]) != `"missing.example"` ||
		string(missing["success"]) != "0" || string(missing["fail"]) != "0" ||
		string(missing["lst_mod_date"]) != "null" || string(missing["note"]) != "null" {
		t.Fatalf("缺失统计的兼容响应不匹配: status=%d detail=%s", missingResponse.Code, missingResponse.Body.String())
	}
}

func TestSiteStatisticHandlersReportStoreErrors(t *testing.T) {
	tests := []struct {
		name  string
		path  string
		store *fakeSiteStatisticStore
	}{
		{name: "列表查询失败", path: "/site/statistic", store: &fakeSiteStatisticStore{listErr: errors.New("database unavailable")}},
		{name: "单站查询失败", path: "/site/statistic/fixture.example", store: &fakeSiteStatisticStore{lookupErr: errors.New("database unavailable")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deps := Dependencies{SiteStatistics: tt.store}
			router := chi.NewRouter()
			deps.registerSiteCompatibility(router)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestSiteStatisticDomainParam(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "普通域名", raw: " Example.COM. ", want: "example.com"},
		{name: "完整地址", raw: "https://Example.COM./path?q=1", want: "example.com"},
		{name: "路径转义地址", raw: "https%3A%2F%2FExample.COM.%2Fpath", want: "example.com"},
		{name: "空值", raw: " ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := siteStatisticDomainParam(tt.raw); got != tt.want {
				t.Fatalf("siteStatisticDomainParam(%q)=%q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func waitForSiteProbeTestSignal(t *testing.T, signal <-chan struct{}, timeoutMessage string) {
	t.Helper()
	timer := time.NewTimer(siteProbeTestWaitTimeout)
	defer timer.Stop()
	select {
	case <-signal:
	case <-timer.C:
		t.Fatal(timeoutMessage)
	}
}

func TestSiteReadParityFixes(t *testing.T) {
	store := &fakeSiteStore{sites: map[int]database.Site{
		1: {
			ID: 1, Name: "AlphaPT", Domain: "alpha.example", URL: "https://alpha.example/",
			Adapter: "nexusphp", Enabled: true, Config: map[string]any{"pri": 1},
		},
	}}
	deps := Dependencies{Sites: store}
	router := chi.NewRouter()
	deps.registerSiteCompatibility(router)

	// 1. siteView defaults limit_interval / limit_count / limit_seconds to 0 (matching V2 Site model).
	view := siteView(store.sites[1])
	if view["limit_interval"] != 0 || view["limit_count"] != 0 || view["limit_seconds"] != 0 {
		t.Fatalf("siteView rate-limit defaults = (%v, %v, %v), want (0, 0, 0)",
			view["limit_interval"], view["limit_count"], view["limit_seconds"])
	}

	// 2. GET /site/domain/{site_url} matches subdomains against registered site domain.
	subRec := httptest.NewRecorder()
	router.ServeHTTP(subRec, httptest.NewRequest(http.MethodGet, "/site/domain/sub.alpha.example", nil))
	if subRec.Code != http.StatusOK {
		t.Fatalf("subdomain lookup status = %d body=%s", subRec.Code, subRec.Body.String())
	}
	var siteBody map[string]any
	if err := json.Unmarshal(subRec.Body.Bytes(), &siteBody); err != nil || siteBody["domain"] != "alpha.example" {
		t.Fatalf("subdomain lookup body = %s", subRec.Body.String())
	}

	// 3. GET /site/resource/{site_id} returns 404 when site does not exist (matching V2).
	missingRes := httptest.NewRecorder()
	deps.siteResources(missingRes, siteParamRequest(http.MethodGet, "/site/resource/999", "site_id", "999", ""))
	if missingRes.Code != http.StatusNotFound {
		t.Fatalf("missing site resource status = %d, want 404; body=%s", missingRes.Code, missingRes.Body.String())
	}
}
