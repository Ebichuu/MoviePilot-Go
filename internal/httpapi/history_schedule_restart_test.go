package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
)

type fakeTransferHistoryRepo struct {
	mu            sync.Mutex
	entries       []database.TransferHistoryEntry
	deletedFailed []int64
}

func (r *fakeTransferHistoryRepo) ListTransferHistoryFiltered(_ context.Context, filter database.TransferHistoryFilter) ([]database.TransferHistoryEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]database.TransferHistoryEntry, 0, len(r.entries))
	for _, entry := range r.entries {
		if filter.Status != nil {
			wantSuccess := *filter.Status
			if wantSuccess == entry.Failed {
				continue
			}
		}
		out = append(out, entry)
	}
	if filter.Offset >= len(out) {
		return []database.TransferHistoryEntry{}, nil
	}
	out = out[filter.Offset:]
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (r *fakeTransferHistoryRepo) CountTransferHistoryFiltered(ctx context.Context, filter database.TransferHistoryFilter) (int, error) {
	cp := filter
	cp.Limit = 0
	cp.Offset = 0
	list, err := r.ListTransferHistoryFiltered(ctx, cp)
	return len(list), err
}

func (r *fakeTransferHistoryRepo) DeleteFailedTransferHistory(_ context.Context, fileID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deletedFailed = append(r.deletedFailed, fileID)
	for i, entry := range r.entries {
		if entry.FileID == fileID && entry.Failed {
			r.entries = append(r.entries[:i], r.entries[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

type fakeProgressScheduler struct {
	progress map[string]ScheduleProgress
}

type fakeAdminUserLookup struct{}

func (fakeAdminUserLookup) UserByID(_ context.Context, id int64) (auth.User, error) {
	return auth.User{ID: id, Username: "admin", SuperUser: true}, nil
}

func (f *fakeProgressScheduler) RunScheduler(_ context.Context, jobID string) (bool, error) {
	_, ok := f.progress[jobID]
	return ok, nil
}

func (f *fakeProgressScheduler) ScheduleProgress(_ context.Context, jobID string) (ScheduleProgress, bool) {
	prog, ok := f.progress[jobID]
	return prog, ok
}

func TestDownloadHistoryArchivePersistenceSitePosterAndDelete(t *testing.T) {
	completed := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeDownloadHistorySource{
		tasks: []NamedDownloadTask{
			{
				Downloader: "qbittorrent",
				Task: downloader.Task{
					Title:       "Dune.Part.Two.2024.2160p.WEB-DL",
					Hash:        "abc123def456",
					SizeBytes:   10_000_000,
					Label:       "mp-dune",
					SavePath:    "/downloads/dune2",
					CompletedAt: completed,
				},
			},
		},
	}
	owners := &fakeDownloadIntentOwnerStore{
		owners: map[string]database.DownloadIntentOwner{
			"mp-dune": {
				UserID:     1,
				Username:   "admin",
				SiteName:   "M-Team",
				MediaTitle: "沙丘2",
				MediaYear:  "2024",
				MediaType:  "电影",
				Poster:     "https://image.tmdb.org/t/p/w500/dune2.jpg",
			},
		},
	}
	cfgStore := &memoryUserConfigStore{values: map[string]any{}}
	deps := Dependencies{
		DownloadTasks:  source,
		DownloadOwners: owners,
		UserConfigs:    cfgStore,
	}

	// 1. 初次拉取：归档落盘并补全站点名称与海报字段
	code, body := runRawHandler(t, deps.downloadHistory, http.MethodGet, "/history/download?page=1&count=30", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /history/download status=%d body=%s", code, body)
	}
	var items []downloadHistoryItem
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("unmarshal download history: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items)=%d, want 1", len(items))
	}
	if items[0].TorrentSite == nil || *items[0].TorrentSite != "M-Team" {
		t.Fatalf("torrent_site=%v, want M-Team", items[0].TorrentSite)
	}
	if items[0].Poster == nil || *items[0].Poster == "" || items[0].Image == nil || *items[0].Image == "" {
		t.Fatalf("poster/image missing: poster=%v image=%v", items[0].Poster, items[0].Image)
	}
	if items[0].Title == nil || *items[0].Title != "沙丘2" {
		t.Fatalf("title=%v, want 沙丘2", items[0].Title)
	}

	// 2. 模拟下载器中种子被清理移除：本地归档历史仍能正常展示
	source.tasks = nil
	code, body = runRawHandler(t, deps.downloadHistory, http.MethodGet, "/history/download?page=1&count=30", nil)
	if code != http.StatusOK {
		t.Fatalf("archived GET /history/download status=%d", code)
	}
	items = nil
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("unmarshal archived download history: %v", err)
	}
	if len(items) != 1 || items[0].TorrentSite == nil || *items[0].TorrentSite != "M-Team" {
		t.Fatalf("archived items=%+v, want persisted M-Team item", items)
	}

	// 3. 前端软删除该历史记录（哪怕下载器仍在保种，也不会复活且不触碰下载器）
	source.tasks = []NamedDownloadTask{
		{
			Downloader: "qbittorrent",
			Task: downloader.Task{
				Title:       "Dune.Part.Two.2024.2160p.WEB-DL",
				Hash:        "abc123def456",
				CompletedAt: completed,
			},
		},
	}
	delPayload, _ := json.Marshal(map[string]any{
		"id":            items[0].ID,
		"download_hash": "abc123def456",
	})
	delReq := httptest.NewRequest(http.MethodDelete, "/history/download", bytes.NewReader(delPayload))
	delRec := httptest.NewRecorder()
	deps.deleteDownloadHistory(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /history/download status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var delResp Response
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil || !delResp.Success {
		t.Fatalf("DELETE /history/download resp=%+v err=%v", delResp, err)
	}

	code, body = runRawHandler(t, deps.downloadHistory, http.MethodGet, "/history/download?page=1&count=30", nil)
	if code != http.StatusOK || string(bytes.TrimSpace(body)) != "[]" {
		t.Fatalf("after DELETE /history/download got (%d, %s), want empty []", code, body)
	}
}

func TestTransferHistorySoftDeleteFileCleanupAndEmptyWatermark(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile1 := filepath.Join(tmpDir, "src1.mkv")
	destFile1 := filepath.Join(tmpDir, "dest1.mkv")
	if err := os.WriteFile(srcFile1, []byte("src"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destFile1, []byte("dest"), 0o600); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Now().UTC().Add(-10 * time.Minute)
	batch1 := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	batch2 := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	repo := &fakeTransferHistoryRepo{
		entries: []database.TransferHistoryEntry{
			{
				BatchID:    batch1,
				GroupKey:   "movie-1",
				TitleYear:  "星际穿越 (2014)",
				MediaType:  "电影",
				SourcePath: srcFile1,
				TargetPath: destFile1,
				Mode:       "copy",
				CreatedAt:  baseTime,
			},
			{
				BatchID:    batch2,
				GroupKey:   "movie-2",
				TitleYear:  "盗梦空间 (2010)",
				MediaType:  "电影",
				SourcePath: filepath.Join(tmpDir, "src2.mkv"),
				TargetPath: filepath.Join(tmpDir, "dest2.mkv"),
				Mode:       "hardlink",
				CreatedAt:  baseTime.Add(time.Minute),
			},
		},
	}
	cfgStore := &memoryUserConfigStore{values: map[string]any{}}
	deps := Dependencies{
		TransferHistory: repo,
		UserConfigs:     cfgStore,
	}

	// 1. 初始查询包含 2 条快照记录，且分配了稳定的非零 ID（>= snapshotHistoryIDBase）
	code, body := runRawHandler(t, deps.transferHistory, http.MethodGet, "/history/transfer?page=1&count=30", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /history/transfer status=%d body=%s", code, body)
	}
	var listResp struct {
		Success bool `json:"success"`
		Data    struct {
			List  []transferHistoryItem `json:"list"`
			Total int                   `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil || !listResp.Success {
		t.Fatalf("unmarshal transfer history: %v body=%s", err, body)
	}
	if listResp.Data.Total != 2 || len(listResp.Data.List) != 2 {
		t.Fatalf("initial transfer history=%+v, want 2 items", listResp.Data)
	}
	targetItem := listResp.Data.List[0]
	if targetItem.ID < snapshotHistoryIDBase {
		t.Fatalf("snapshot ID=%d, want >= %d", targetItem.ID, snapshotHistoryIDBase)
	}

	// 2. 单条软删除并勾选 deletesrc=true（不删目标文件，且底层幂等快照不丢失）
	delBody, _ := json.Marshal(targetItem)
	delReq := httptest.NewRequest(http.MethodDelete, "/history/transfer?deletesrc=true&deletedest=false", bytes.NewReader(delBody))
	delRec := httptest.NewRecorder()
	deps.deleteTransferHistory(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /history/transfer status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, err := os.Stat(srcFile1); !os.IsNotExist(err) {
		t.Fatalf("expected srcFile1 to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(destFile1); err != nil {
		t.Fatalf("expected destFile1 to remain intact, stat err=%v", err)
	}
	if len(repo.entries) != 2 {
		t.Fatalf("underlying snapshot entries mutated: len=%d, want 2", len(repo.entries))
	}

	_, body = runRawHandler(t, deps.transferHistory, http.MethodGet, "/history/transfer?page=1&count=30", nil)
	_ = json.Unmarshal(body, &listResp)
	if listResp.Data.Total != 1 || len(listResp.Data.List) != 1 || listResp.Data.List[0].Title != "盗梦空间" {
		t.Fatalf("after single soft-delete transfer history=%+v", listResp.Data)
	}

	// 3. 一键清空历史视图：旧快照全部隐藏，后续新产生的快照正常展示
	emptyReq := httptest.NewRequest(http.MethodGet, "/history/empty/transfer", nil)
	emptyRec := httptest.NewRecorder()
	deps.emptyTransferHistory(emptyRec, emptyReq)
	var emptyResp Response
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &emptyResp); err != nil || !emptyResp.Success {
		t.Fatalf("GET /history/empty/transfer resp=%+v err=%v", emptyResp, err)
	}

	_, body = runRawHandler(t, deps.transferHistory, http.MethodGet, "/history/transfer?page=1&count=30", nil)
	_ = json.Unmarshal(body, &listResp)
	if listResp.Data.Total != 0 || len(listResp.Data.List) != 0 {
		t.Fatalf("after empty transfer history=%+v, want 0", listResp.Data)
	}
	if len(repo.entries) != 2 {
		t.Fatalf("underlying snapshot entries should never be deleted on empty: len=%d", len(repo.entries))
	}

	// 新增一条晚于水位线的整理记录，应可见
	repo.entries = append(repo.entries, database.TransferHistoryEntry{
		BatchID:   uuid.MustParse("33333333-3333-3333-3333-333333333333"),
		GroupKey:  "movie-3",
		TitleYear: "信条 (2020)",
		MediaType: "电影",
		CreatedAt: time.Now().UTC().Add(2 * time.Second),
	})
	_, body = runRawHandler(t, deps.transferHistory, http.MethodGet, "/history/transfer?page=1&count=30", nil)
	_ = json.Unmarshal(body, &listResp)
	if listResp.Data.Total != 1 || len(listResp.Data.List) != 1 || listResp.Data.List[0].Title != "信条" {
		t.Fatalf("new snapshot after empty should be visible, got %+v", listResp.Data)
	}
}

func TestDashboardScheduleProgressAndRestartRoutes(t *testing.T) {
	restarted := 0
	scheduler := &fakeProgressScheduler{
		progress: map[string]ScheduleProgress{
			"mediaserver_sync:EmbyMain": {
				Enable: true,
				Value:  65,
				Text:   "正在同步媒体库条目 (EmbyMain)...",
			},
		},
	}
	authSvc := auth.NewService(nil, "test-jwt-secret-key-for-router-1234", "test-resource-secret-key-1234", time.Hour)
	adminToken, err := authSvc.AccessToken(auth.User{ID: 1, Username: "admin", SuperUser: true})
	if err != nil {
		t.Fatalf("AccessToken: %v", err)
	}

	router := NewRouter(Dependencies{
		Config: config.Config{
			APIToken:       "mp-api-token",
			MaxRequestBody: 1 << 20,
		},
		Auth:      authSvc,
		Users:     fakeAdminUserLookup{},
		Scheduler: scheduler,
		Restart: func() error {
			restarted++
			return nil
		},
	})

	// 1. 验证 URL 编码的含冒号任务 ID（如 mediaserver_sync%3AEmbyMain）在进度接口正常解码并返回实时进度
	req := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/schedule/mediaserver_sync%3AEmbyMain/progress", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("schedule progress status=%d body=%s", rec.Code, rec.Body.String())
	}
	var progResp struct {
		Success bool             `json:"success"`
		Data    ScheduleProgress `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &progResp); err != nil || !progResp.Success {
		t.Fatalf("unmarshal schedule progress: %v body=%s", err, rec.Body.String())
	}
	if !progResp.Data.Enable || progResp.Data.Value != 65 || progResp.Data.Text != "正在同步媒体库条目 (EmbyMain)..." {
		t.Fatalf("unexpected progress data: %+v", progResp.Data)
	}

	// 2. 验证 API_TOKEN 公开路由 `/dashboard/schedule2/{job_id}/progress` 同步可用
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/schedule2/mediaserver_sync%3AEmbyMain/progress?token=mp-api-token", nil)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("schedule2 progress status=%d", rec2.Code)
	}
	progResp = struct {
		Success bool             `json:"success"`
		Data    ScheduleProgress `json:"data"`
	}{}
	if err := json.Unmarshal(rec2.Body.Bytes(), &progResp); err != nil || !progResp.Success || !progResp.Data.Enable {
		t.Fatalf("schedule2 progress=%+v err=%v", progResp, err)
	}

	// 3. 验证未知任务 ID 保持「后台服务不存在」语义
	unknownReq := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/schedule/nonexistent_job/progress", nil)
	unknownReq.Header.Set("Authorization", "Bearer "+adminToken)
	unknownRec := httptest.NewRecorder()
	router.ServeHTTP(unknownRec, unknownReq)
	var unknownResp Response
	if err := json.Unmarshal(unknownRec.Body.Bytes(), &unknownResp); err != nil || unknownResp.Success || unknownResp.Message != "后台服务不存在" {
		t.Fatalf("unknown schedule progress=%+v err=%v", unknownResp, err)
	}

	// 4. 验证管理端优雅重启路由 `/api/v1/system/restart`
	restartReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/restart", nil)
	restartReq.Header.Set("Authorization", "Bearer "+adminToken)
	restartRec := httptest.NewRecorder()
	router.ServeHTTP(restartRec, restartReq)
	if restartRec.Code != http.StatusOK {
		t.Fatalf("system/restart status=%d body=%s", restartRec.Code, restartRec.Body.String())
	}
	var restartResp Response
	if err := json.Unmarshal(restartRec.Body.Bytes(), &restartResp); err != nil || !restartResp.Success {
		t.Fatalf("system/restart resp=%+v err=%v", restartResp, err)
	}
	if restarted != 1 {
		t.Fatalf("restarted=%d, want 1", restarted)
	}
}

func TestSystemSettingGetValueEnvelopeAndEmptyBodyPost(t *testing.T) {
	cfgStore := &memoryUserConfigStore{values: map[string]any{}}
	authSvc := auth.NewService(nil, "test-jwt-secret-key-for-router-1234", "test-resource-secret-key-1234", time.Hour)
	adminToken, err := authSvc.AccessToken(auth.User{ID: 1, Username: "admin", SuperUser: true})
	if err != nil {
		t.Fatalf("AccessToken: %v", err)
	}
	router := NewRouter(Dependencies{
		Config:      config.Config{MaxRequestBody: 1 << 20},
		Auth:        authSvc,
		Users:       fakeAdminUserLookup{},
		UserConfigs: cfgStore,
	})

	// 1. POST 非空数组设置后，GET 返回 V2 标准 {"data":{"value":[...]}} 结构
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/setting/SubscribeFilterRuleGroups", bytes.NewBufferString(`["官种优先"]`))
	postReq.Header.Set("Authorization", "Bearer "+adminToken)
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST SubscribeFilterRuleGroups status=%d body=%s", postRec.Code, postRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/setting/SubscribeFilterRuleGroups", nil)
	getReq.Header.Set("Authorization", "Bearer "+adminToken)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	var getResp struct {
		Success bool `json:"success"`
		Data    struct {
			Value []string `json:"value"`
		} `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil || !getResp.Success || len(getResp.Data.Value) != 1 || getResp.Data.Value[0] != "官种优先" {
		t.Fatalf("GET SubscribeFilterRuleGroups=%+v body=%s", getResp, getRec.Body.String())
	}

	// 2. 前端未勾选洗版规则组时 Axios 发送空请求体（undefined -> EOF），应按 V2 Body(default=None) 视为 null 返回 200 success:true
	emptyPostReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/setting/BestVersionFilterRuleGroups", nil)
	emptyPostReq.Header.Set("Authorization", "Bearer "+adminToken)
	emptyPostRec := httptest.NewRecorder()
	router.ServeHTTP(emptyPostRec, emptyPostReq)
	if emptyPostRec.Code != http.StatusOK {
		t.Fatalf("empty POST BestVersionFilterRuleGroups status=%d body=%s", emptyPostRec.Code, emptyPostRec.Body.String())
	}
	var emptyResp Response
	if err := json.Unmarshal(emptyPostRec.Body.Bytes(), &emptyResp); err != nil || !emptyResp.Success {
		t.Fatalf("empty POST resp=%+v err=%v", emptyResp, err)
	}
}

type fakeTransferHistoryWithDownloadFiles struct {
	fakeTransferHistoryRepo
	deletedPaths []string
}

func (r *fakeTransferHistoryWithDownloadFiles) DeleteDownloadFileByPath(_ context.Context, fullPath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deletedPaths = append(r.deletedPaths, fullPath)
	return nil
}

func TestDeleteTransferHistoryV2ParityGuardsAndSideEffects(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "dl", "Movie.2021.mkv")
	destFile := filepath.Join(tmpDir, "lib", "Movie.2021.mkv")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(destFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcFile, []byte("src"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destFile, []byte("dst"), 0o600); err != nil {
		t.Fatal(err)
	}

	repo := &fakeTransferHistoryWithDownloadFiles{
		fakeTransferHistoryRepo: fakeTransferHistoryRepo{
			entries: []database.TransferHistoryEntry{
				{
					FileID:       10,
					TitleYear:    "Movie (2021)",
					SourcePath:   srcFile,
					TargetPath:   destFile,
					Mode:         "copy",
					DownloadHash: "hash-abc",
					CreatedAt:    time.Now().UTC(),
				},
				{
					FileID:       11,
					TitleYear:    "Shallow",
					SourcePath:   "/shallow.mkv",
					Mode:         "copy",
					DownloadHash: "hash-shallow",
					Failed:       true,
					CreatedAt:    time.Now().UTC(),
				},
			},
		},
	}
	var events []map[string]any
	deps := Dependencies{
		TransferHistory: repo,
		UserConfigs:     &memoryUserConfigStore{values: map[string]any{}},
		PublishEvent: func(eventType, _ string, payload map[string]any) {
			if eventType == "downloadfile.deleted" {
				events = append(events, payload)
			}
		},
	}

	// 1. Missing record returns success=false ("记录不存在")
	rec := httptest.NewRecorder()
	deps.deleteTransferHistory(rec, httptest.NewRequest(http.MethodDelete, "/history/transfer", bytes.NewBufferString(`{"id":9999}`)))
	if got := decodeResponseBody(t, rec.Body.Bytes()); got.Success || got.Message != "记录不存在" {
		t.Fatalf("missing record = %+v", got)
	}

	// 2. Shallow root-level source path is rejected on deletesrc=true, leaving record intact
	rec = httptest.NewRecorder()
	deps.deleteTransferHistory(rec, httptest.NewRequest(http.MethodDelete, "/history/transfer?deletesrc=true", bytes.NewBufferString(`{"id":11}`)))
	if got := decodeResponseBody(t, rec.Body.Bytes()); got.Success {
		t.Fatalf("shallow path should be rejected: %+v", got)
	}
	if len(events) != 0 || len(repo.deletedPaths) != 0 {
		t.Fatalf("shallow rejection should not emit events or delete download_files: events=%v paths=%v", events, repo.deletedPaths)
	}

	// 3. ID-only body looks up src/dest/hash from store, deletes src only, syncs download_files, and emits downloadfile.deleted with hash
	rec = httptest.NewRecorder()
	deps.deleteTransferHistory(rec, httptest.NewRequest(http.MethodDelete, "/history/transfer?deletesrc=true&deletedest=false", bytes.NewBufferString(`{"id":10}`)))
	if got := decodeResponseBody(t, rec.Body.Bytes()); !got.Success {
		t.Fatalf("id-only deletesrc failed: %+v", got)
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("expected srcFile deleted, stat err=%v", err)
	}
	if _, err := os.Stat(destFile); err != nil {
		t.Fatalf("expected destFile intact, stat err=%v", err)
	}
	if len(repo.deletedPaths) != 1 {
		t.Fatalf("expected DeleteDownloadFileByPath called once, got %v", repo.deletedPaths)
	}
	if len(events) != 1 || events[0]["hash"] != "hash-abc" {
		t.Fatalf("expected downloadfile.deleted event with hash-abc, got %v", events)
	}
}
