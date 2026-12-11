package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
)

type fakeDashboardSource struct {
	statistic  DashboardStatistic
	storage    DashboardStorage
	downloader DashboardDownloaderInfo
	memory     DashboardMemoryInfo
	cpu        float64
	system     DashboardSystemInfo
	upload     int64
	download   int64
	err        error
}

func (f fakeDashboardSource) Statistic(context.Context) (DashboardStatistic, error) {
	return f.statistic, f.err
}

func (f fakeDashboardSource) Storage(context.Context) (DashboardStorage, error) {
	return f.storage, f.err
}

func (f fakeDashboardSource) Downloader(context.Context) (DashboardDownloaderInfo, error) {
	return f.downloader, f.err
}

func (f fakeDashboardSource) Memory(context.Context) (DashboardMemoryInfo, error) {
	return f.memory, f.err
}

func (f fakeDashboardSource) CPU(context.Context) (float64, error) {
	return f.cpu, f.err
}

func (f fakeDashboardSource) Network(context.Context) (int64, int64, error) {
	return f.upload, f.download, f.err
}

func (f fakeDashboardSource) System(context.Context) (DashboardSystemInfo, error) {
	return f.system, f.err
}

func decodeDashboardBody(t *testing.T, handler http.HandlerFunc, target any) {
	t.Helper()
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), target); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
}

// 仪表盘接口必须原样返回数据源的本机数据，而不是 V2 的零值占位。
func TestDashboardHandlersReturnLocalData(t *testing.T) {
	dependencies := Dependencies{Dashboard: fakeDashboardSource{
		statistic:  DashboardStatistic{MovieCount: 12, TVCount: 3, EpisodeCount: 40, UserCount: 2},
		storage:    DashboardStorage{TotalStorage: 3000, UsedStorage: 1000},
		downloader: DashboardDownloaderInfo{DownloadSpeed: 1024, FreeSpace: 2048},
		memory:     DashboardMemoryInfo{Total: 8000, Used: 400, Available: 7000},
		cpu:        12.5,
		system:     DashboardSystemInfo{Hostname: "media-host", RuntimeSeconds: 90},
	}}

	var statistic DashboardStatistic
	decodeDashboardBody(t, dependencies.dashboardStatistic, &statistic)
	if statistic.MovieCount != 12 || statistic.EpisodeCount != 40 || statistic.UserCount != 2 {
		t.Fatalf("statistic = %#v", statistic)
	}

	var storage DashboardStorage
	decodeDashboardBody(t, dependencies.dashboardStorage, &storage)
	if storage.TotalStorage != 3000 || storage.UsedStorage != 1000 {
		t.Fatalf("storage = %#v", storage)
	}

	var downloader DashboardDownloaderInfo
	decodeDashboardBody(t, dependencies.dashboardDownloaderInfo, &downloader)
	if downloader.DownloadSpeed != 1024 || downloader.FreeSpace != 2048 {
		t.Fatalf("downloader = %#v", downloader)
	}

	var memory DashboardMemoryInfo
	decodeDashboardBody(t, dependencies.dashboardMemoryInfo, &memory)
	if memory.Total != 8000 || memory.Available != 7000 {
		t.Fatalf("memory = %#v", memory)
	}

	var usage float64
	decodeDashboardBody(t, dependencies.dashboardCPUUsage, &usage)
	if usage != 12.5 {
		t.Fatalf("cpu = %v, want 12.5", usage)
	}

	var system DashboardSystemInfo
	decodeDashboardBody(t, dependencies.dashboardSystemInfo, &system)
	if system.Hostname != "media-host" || system.RuntimeSeconds != 90 {
		t.Fatalf("system = %#v", system)
	}
	// 数据源没给版本时由 handler 补上后端版本，前端不会显示空版本。
	if system.Version != backendVersion() {
		t.Fatalf("version = %q, want %q", system.Version, backendVersion())
	}
}

// 没有装载数据源或数据源失败时，接口仍按 V2 的零值返回 200，页面不会整块报错。
func TestDashboardHandlersFallBackToZeroValues(t *testing.T) {
	tests := []struct {
		name         string
		dependencies Dependencies
		handler      http.HandlerFunc
		check        func(t *testing.T, body string)
	}{
		{
			name: "未装载媒体统计", dependencies: Dependencies{}, handler: Dependencies{}.dashboardStatistic,
			check: func(t *testing.T, body string) {
				t.Helper()
				var value DashboardStatistic
				if err := json.Unmarshal([]byte(body), &value); err != nil || value.MovieCount != 0 {
					t.Fatalf("body = %s", body)
				}
			},
		},
		{
			name: "统计失败仍返回零值", dependencies: Dependencies{Dashboard: fakeDashboardSource{err: errors.New("upstream")}},
			handler: Dependencies{Dashboard: fakeDashboardSource{err: errors.New("upstream")}}.dashboardStatistic,
			check: func(t *testing.T, body string) {
				t.Helper()
				var value DashboardStatistic
				if err := json.Unmarshal([]byte(body), &value); err != nil || value.TVCount != 0 {
					t.Fatalf("body = %s", body)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tt.handler(response, httptest.NewRequest(http.MethodGet, "/", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", response.Code)
			}
			tt.check(t, response.Body.String())
		})
	}
}

type fakeTransferHistoryDailyStore struct {
	counts  []int
	err     error
	gotDays int
	gotLoc  *time.Location
}

func (f *fakeTransferHistoryDailyStore) ListTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) ([]database.TransferHistoryEntry, error) {
	return nil, nil
}

func (f *fakeTransferHistoryDailyStore) CountTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) (int, error) {
	return 0, nil
}

func (f *fakeTransferHistoryDailyStore) DeleteFailedTransferHistory(context.Context, int64) (bool, error) {
	return false, nil
}

func (f *fakeTransferHistoryDailyStore) CountTransferHistoryByDayInLocation(_ context.Context, days int, loc *time.Location) ([]int, error) {
	f.gotDays = days
	f.gotLoc = loc
	if f.err != nil {
		return nil, f.err
	}
	return f.counts, nil
}

func TestDashboardTransferPassesConfiguredLocation(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation(Asia/Shanghai): %v", err)
	}

	fake := &fakeTransferHistoryDailyStore{counts: []int{0, 1, 0, 2, 3}}
	deps := Dependencies{
		Config:          config.Config{Location: shanghai},
		TransferHistory: fake,
	}
	rec := httptest.NewRecorder()
	deps.dashboardTransfer(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/transfer?days=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if fake.gotDays != 5 {
		t.Fatalf("days = %d, want 5", fake.gotDays)
	}
	if fake.gotLoc != shanghai {
		t.Fatalf("location = %v, want Asia/Shanghai", fake.gotLoc)
	}
	var got []int
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !slices.Equal(got, []int{0, 1, 0, 2, 3}) {
		t.Fatalf("counts = %v, want [0 1 0 2 3]", got)
	}

	// Verify UTC location is passed through untouched.
	fakeUTC := &fakeTransferHistoryDailyStore{counts: []int{1, 0, 0}}
	depsUTC := Dependencies{
		Config:          config.Config{Location: time.UTC},
		TransferHistory: fakeUTC,
	}
	recUTC := httptest.NewRecorder()
	depsUTC.dashboardTransfer(recUTC, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/transfer?days=3", nil))
	if recUTC.Code != http.StatusOK || fakeUTC.gotLoc != time.UTC || fakeUTC.gotDays != 3 {
		t.Fatalf("UTC pass-through failed: status=%d days=%d loc=%v", recUTC.Code, fakeUTC.gotDays, fakeUTC.gotLoc)
	}

	// Error falls back to an empty slice (matching V2 empty TransferHistory.async_statistic).
	fakeErr := &fakeTransferHistoryDailyStore{err: errors.New("db down")}
	depsErr := Dependencies{
		Config:          config.Config{Location: shanghai},
		TransferHistory: fakeErr,
	}
	recErr := httptest.NewRecorder()
	depsErr.dashboardTransfer(recErr, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/transfer?days=4", nil))
	if recErr.Code != http.StatusOK {
		t.Fatalf("error fallback status = %d, want 200", recErr.Code)
	}
	var gotErr []int
	if err := json.Unmarshal(recErr.Body.Bytes(), &gotErr); err != nil {
		t.Fatalf("unmarshal error fallback: %v", err)
	}
	if len(gotErr) != 0 {
		t.Fatalf("error fallback counts = %v, want []", gotErr)
	}
}

type fakeDashboardScheduleRuntime struct {
	items    []ScheduleInfo
	progress map[string]ScheduleProgress
}

func (f fakeDashboardScheduleRuntime) RunScheduler(context.Context, string) (bool, error) {
	return true, nil
}

func (f fakeDashboardScheduleRuntime) ListSchedules(context.Context) []ScheduleInfo {
	return append([]ScheduleInfo(nil), f.items...)
}

func (f fakeDashboardScheduleRuntime) ScheduleProgress(_ context.Context, jobID string) (ScheduleProgress, bool) {
	p, ok := f.progress[jobID]
	return p, ok
}

func TestDashboardScheduleIncludesV2I18NAndProgressFields(t *testing.T) {
	status := "running"
	deps := Dependencies{
		Scheduler: fakeDashboardScheduleRuntime{
			items: []ScheduleInfo{{
				ID: "cookiecloud", Name: "同步CookieCloud站点", Provider: "[系统]", Status: "等待", NextRun: "5分钟",
			}},
			progress: map[string]ScheduleProgress{
				"cookiecloud": {
					Enable: true, Value: 45, Text: "同步中", Status: &status, Data: map[string]any{"finished": 1},
				},
			},
		},
	}

	rec := httptest.NewRecorder()
	deps.dashboardSchedule(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/schedule", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var items []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatalf("unmarshal schedule: err=%v body=%s", err, rec.Body.String())
	}
	row := items[0]
	for _, key := range []string{
		"id", "name", "name_i18n", "provider", "provider_i18n", "status", "status_i18n",
		"next_run", "next_run_i18n", "progress", "progress_text", "progress_text_i18n",
		"progress_enable", "progress_detail",
	} {
		if _, ok := row[key]; !ok {
			t.Fatalf("missing V2 ScheduleInfo field %q in %v", key, row)
		}
	}
	if row["progress"] != float64(45) || row["progress_enable"] != true || row["progress_text"] != "同步中" {
		t.Fatalf("unexpected progress fields: %v", row)
	}
	detail, ok := row["progress_detail"].(map[string]any)
	if !ok || detail["id"] != "cookiecloud" || detail["name"] != "同步CookieCloud站点" || detail["provider"] != "[系统]" {
		t.Fatalf("unexpected progress_detail: %#v", row["progress_detail"])
	}
}
