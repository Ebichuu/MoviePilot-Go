package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/pluginengine"
	"github.com/moviepilot-go/moviepilot-go/internal/subtitle"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

type stubWorkflowService struct {
	shared  workflow.WorkflowShare
	deleted int
	created workflow.Workflow
}

func (s *stubWorkflowService) ListWorkflows(context.Context) ([]workflow.Workflow, error) {
	return []workflow.Workflow{}, nil
}
func (s *stubWorkflowService) GetWorkflow(context.Context, int) (workflow.Workflow, bool, error) {
	return workflow.Workflow{}, false, nil
}
func (s *stubWorkflowService) CreateWorkflow(_ context.Context, wf workflow.Workflow) (int, error) {
	s.created = wf
	return 88, nil
}
func (s *stubWorkflowService) GetWorkflowByName(context.Context, string) (workflow.Workflow, bool, error) {
	return workflow.Workflow{}, false, nil
}
func (s *stubWorkflowService) UpdateWorkflow(context.Context, workflow.Workflow) (bool, error) {
	return true, nil
}
func (s *stubWorkflowService) DeleteWorkflow(context.Context, int) (bool, error) {
	return true, nil
}
func (s *stubWorkflowService) RunWorkflow(context.Context, int, bool) (bool, string) {
	return true, ""
}
func (s *stubWorkflowService) StartWorkflow(context.Context, int) (bool, string) {
	return true, ""
}
func (s *stubWorkflowService) PauseWorkflow(context.Context, int) (bool, string) {
	return true, ""
}
func (s *stubWorkflowService) ResetWorkflow(context.Context, int) (bool, string) {
	return true, ""
}
func (s *stubWorkflowService) ListActions() []workflow.ActionDescriptor {
	return []workflow.ActionDescriptor{}
}
func (s *stubWorkflowService) ListPluginActions(string) []map[string]any {
	return []map[string]any{}
}
func (s *stubWorkflowService) ListShares(context.Context, string, int, int) ([]workflow.WorkflowShare, error) {
	return []workflow.WorkflowShare{}, nil
}
func (s *stubWorkflowService) ShareWorkflow(_ context.Context, share workflow.WorkflowShare) (bool, string) {
	s.shared = share
	return true, "分享成功"
}
func (s *stubWorkflowService) DeleteShare(_ context.Context, shareID int) (bool, string) {
	s.deleted = shareID
	return true, "删除分享成功"
}
func (s *stubWorkflowService) ForkWorkflowNotify(context.Context, int) {}

func TestDownloadCardMediaPosterAndEpisodeProjection(t *testing.T) {
	named := NamedDownloadTask{
		Downloader: "qbittorrent",
		Task: downloader.Task{
			Hash:            "dl-hash-1",
			Title:           "Severance.S02E05.2025.2160p.WEB-DL.mkv",
			ProgressPercent: 64.2,
			State:           downloader.TaskStateDownloading,
			Label:           downloadListAliceLabel,
		},
	}
	owner := database.DownloadIntentOwner{
		UserID:      1,
		Username:    "admin",
		MediaSource: "themoviedb",
		MediaID:     "95396",
		MediaTitle:  "人生切割术",
		MediaYear:   "2025",
		MediaType:   "电视剧",
		Season:      2,
		Poster:      "/severance_poster.jpg",
		Backdrop:    "/severance_backdrop.jpg",
	}

	view := projectDownloadTorrentWithDomain(named, owner, "image.tmdb.org")
	if got := view.Media["poster"]; got != "https://image.tmdb.org/t/p/w500/severance_poster.jpg" {
		t.Fatalf("media.poster = %#v, want full TMDB URL", got)
	}
	if view.Media["season"] != "S02" || view.Media["episode"] != "E05" {
		t.Fatalf("media season/episode = %#v / %#v, want S02 / E05", view.Media["season"], view.Media["episode"])
	}
}

func TestHistoryTransferAndDownloadContractEnhancements(t *testing.T) {
	batchID := uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	entry := database.TransferHistoryEntry{
		BatchID:     batchID,
		GroupKey:    "sha256:group",
		TitleYear:   "",
		MediaType:   "tv",
		MediaSource: "themoviedb",
		MediaID:     "1396",
		PosterURL:   "/ggFHVNu6YYI5L9pCfOacjizRGt.jpg",
		SourcePath:  "/downloads/Breaking.Bad.S01E01.2008.1080p.mkv",
		TargetPath:  "alipan:/Media/TV/Breaking Bad (2008)/Season 1/Breaking Bad - S01E01.mkv",
		Mode:        "copy",
		CreatedAt:   time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
		FileFacts: []organization.FileFact{{
			Ordinal:   0,
			Role:      "main",
			SizeBytes: 2_147_483_648,
			Season:    1,
			Episodes:  []int{1},
		}},
	}
	repo := &fakeTransferHistoryRepo{entries: []database.TransferHistoryEntry{entry}}
	deps := Dependencies{TransferHistory: repo}

	code, body := runRawHandler(t, deps.transferHistory, http.MethodGet, "/history/transfer?page=1&count=10", nil)
	if code != http.StatusOK {
		t.Fatalf("status = %d body = %s", code, body)
	}
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			List  []transferHistoryItem `json:"list"`
			Total int                   `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || !resp.Success || len(resp.Data.List) != 1 {
		t.Fatalf("transferHistory decode err=%v body=%s", err, body)
	}
	got := resp.Data.List[0]
	if got.Type != "电视剧" {
		t.Fatalf("got.Type = %q, want 电视剧", got.Type)
	}
	if got.Title == "" {
		t.Fatalf("expected fallback parsed title from filename, got empty")
	}
	if got.SrcStorage != "local" || got.DestStorage != "alipan" {
		t.Fatalf("storages = %q -> %q", got.SrcStorage, got.DestStorage)
	}
	if got.SrcFileItem == nil || got.SrcFileItem.Size != 2_147_483_648 {
		t.Fatalf("src_fileitem = %+v, want size 2147483648", got.SrcFileItem)
	}
	if got.Image != "https://image.tmdb.org/t/p/w500/ggFHVNu6YYI5L9pCfOacjizRGt.jpg" {
		t.Fatalf("got.Image = %q", got.Image)
	}

	// Download history season-pack fallback to ContentPath episode
	dlItem := newDownloadHistoryItem(1, NamedDownloadTask{
		Downloader: "qbittorrent",
		Task: downloader.Task{
			Title:       "Frieren.S01.2023.1080p.WEB-DL",
			ContentPath: "/downloads/Frieren.S01/Frieren.S01E15.1080p.mkv",
			SizeBytes:   500_000_000,
		},
	}, nil)
	if dlItem.Seasons == nil || *dlItem.Seasons != "S01" || dlItem.Episodes == nil || *dlItem.Episodes != "E15" {
		t.Fatalf("downloadHistory season/episode = %v / %v, want S01 / E15", dlItem.Seasons, dlItem.Episodes)
	}
}

func TestTransferQueueV2JobShapeMD5ProgressAndBodyCancel(t *testing.T) {
	tracker := NewTransferTracker()
	canceled := false
	srcPath := "/downloads/Show.S01E03.2024.1080p.mkv"
	taskID := tracker.Start(srcPath, "/media/Show/S01E03.mkv", "local", "u115", "copy", 1000, func() {
		canceled = true
	})
	tracker.UpdateBytes(taskID, 420)
	deps := Dependencies{TransferTracker: tracker}

	// 1. GET /transfer/queue includes V2 media, season, tasks[0].fileitem and percent
	qRec := httptest.NewRecorder()
	deps.transferQueueList(qRec, httptest.NewRequest(http.MethodGet, "/transfer/queue", nil))
	var jobs []TransferTaskView
	if err := json.Unmarshal(qRec.Body.Bytes(), &jobs); err != nil || len(jobs) != 1 {
		t.Fatalf("unmarshal queue err=%v body=%s", err, qRec.Body.String())
	}
	if jobs[0].Media.Title == "" || jobs[0].Media.MediaIDPrefix == "" || len(jobs[0].Tasks) != 1 {
		t.Fatalf("missing V2 job structure: %+v", jobs[0])
	}
	if jobs[0].Tasks[0].FileItem.Path != srcPath || jobs[0].Percent != 42 {
		t.Fatalf("unexpected task fileitem or percent: %+v", jobs[0])
	}

	// 2. GET /system/progress/{md5(fileitem.path)} matches running task
	md5Key := transferPathMD5(srcPath)
	pReq := httptest.NewRequest(http.MethodGet, "/system/progress/"+md5Key, nil)
	pCtx := chi.NewRouteContext()
	pCtx.URLParams.Add("process_type", md5Key)
	pReq = pReq.WithContext(context.WithValue(pReq.Context(), chi.RouteCtxKey, pCtx))
	pRec := httptest.NewRecorder()
	deps.systemProgress(pRec, pReq)
	if !strings.Contains(pRec.Body.String(), `"success":true`) || !strings.Contains(pRec.Body.String(), `"value":42`) {
		t.Fatalf("MD5 progress lookup failed: %s", pRec.Body.String())
	}

	// 3. DELETE /transfer/queue with FileItem JSON body cancels task
	delBody, _ := json.Marshal(jobs[0].Tasks[0].FileItem)
	delRec := httptest.NewRecorder()
	deps.removeTransferQueueItem(delRec, httptest.NewRequest(http.MethodDelete, "/transfer/queue", bytes.NewReader(delBody)))
	if !canceled || len(tracker.List(false)) != 0 {
		t.Fatalf("expected task canceled via JSON body: canceled=%v remaining=%d", canceled, len(tracker.List(false)))
	}
}

func TestTransferNamePathParamAndEpisodeRecommendSingularFileitem(t *testing.T) {
	tmpRoot := t.TempDir()
	seasonDir := filepath.Join(tmpRoot, "downloads", "Anime_S1")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"[Sub] TestAnime - 01 [1080p].mkv", "[Sub] TestAnime - 02 [1080p].mkv"} {
		if err := os.WriteFile(filepath.Join(seasonDir, fn), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deps := Dependencies{Config: config.Config{StorageLocalPath: tmpRoot}}

	// 1. FileManager GET /transfer/name?path=...&filetype=file preserves season_episode
	rec := httptest.NewRecorder()
	deps.transferName(rec, httptest.NewRequest(http.MethodGet, "/transfer/name?path=/downloads/Show.Name.S01E02.2020.mkv&filetype=file", nil))
	var nameResp struct {
		Success bool `json:"success"`
		Data    struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &nameResp); err != nil || !nameResp.Success {
		t.Fatalf("transferName file failed: %s", rec.Body.String())
	}
	if !strings.Contains(nameResp.Data.Name, "S01E02") || !strings.HasSuffix(nameResp.Data.Name, ".mkv") {
		t.Fatalf("expected S01E02 preserved for FileManager file rename, got %q", nameResp.Data.Name)
	}

	// 2. FileManager GET /transfer/name?path=...&filetype=dir does not treat .BluRay as extension
	recDir := httptest.NewRecorder()
	deps.transferName(recDir, httptest.NewRequest(http.MethodGet, "/transfer/name?path=/Movies/Dune.2021.2160p.BluRay&filetype=dir", nil))
	nameResp.Data.Name = ""
	if err := json.Unmarshal(recDir.Body.Bytes(), &nameResp); err != nil || !nameResp.Success || nameResp.Data.Name != "Dune (2021)" {
		t.Fatalf("transferName dir got %q body=%s", nameResp.Data.Name, recDir.Body.String())
	}

	// 3. POST /transfer/episode-format/recommend with singular fileitem (file and dir)
	recEp1 := httptest.NewRecorder()
	deps.recommendEpisodeFormat(recEp1, httptest.NewRequest(
		http.MethodPost,
		"/transfer/episode-format/recommend",
		strings.NewReader(`{"fileitem":{"storage":"local","type":"file","path":"downloads/Show.EP08.1080p.mkv","name":"Show.EP08.1080p.mkv"}}`),
	))
	var epResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recEp1.Body.Bytes(), &epResp); err != nil || !epResp.Success || epResp.Data["episode_format"] != "EP{ep}" {
		t.Fatalf("singular fileitem recommend failed: %s", recEp1.Body.String())
	}

	recEpDir := httptest.NewRecorder()
	deps.recommendEpisodeFormat(recEpDir, httptest.NewRequest(
		http.MethodPost,
		"/transfer/episode-format/recommend",
		strings.NewReader(`{"fileitem":{"storage":"local","type":"dir","path":"downloads/Anime_S1","name":"Anime_S1"}}`),
	))
	epResp = struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}{}
	if err := json.Unmarshal(recEpDir.Body.Bytes(), &epResp); err != nil || !epResp.Success || epResp.Data["episode_format"] != " - {ep}" {
		t.Fatalf("singular directory fileitem recommend failed: %s", recEpDir.Body.String())
	}
}

func TestManualTransferLenientStringNumbersAndSnapshotLogID(t *testing.T) {
	tmpRoot := t.TempDir()
	relVideo := filepath.Join("downloads", "MyShow - 05.mkv")
	absVideo := filepath.Join(tmpRoot, relVideo)
	dstDir := filepath.Join(tmpRoot, "library")
	if err := os.MkdirAll(filepath.Dir(absVideo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absVideo, []byte("episode-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	batchID := uuid.MustParse("12345678-1234-1234-1234-1234567890ab")
	histEntry := database.TransferHistoryEntry{
		BatchID:    batchID,
		GroupKey:   "sha256:hist",
		TitleYear:  "测试番剧 (2025)",
		MediaType:  "电视剧",
		SourcePath: absVideo,
		TargetPath: filepath.Join(dstDir, "测试番剧 (2025)", "Season 1", "测试番剧 - S01E05.mkv"),
		Mode:       "copy",
		CreatedAt:  time.Now().UTC(),
		FileFacts:  []organization.FileFact{{Ordinal: 0, Role: "main", Season: 1, Episodes: []int{5}}},
	}
	stableID := transferHistoryStableID(histEntry, 1)
	deps := Dependencies{
		Config:          config.Config{StorageLocalPath: tmpRoot},
		TransferHistory: &fakeTransferHistoryRepo{entries: []database.TransferHistoryEntry{histEntry}},
		TransferTracker: NewTransferTracker(),
	}

	// 1. ReorganizeDialog payload with string season, empty string min_filesize, relative FileManager path
	payload := `{
		"fileitem": {"storage":"local","type":"file","path":"downloads/MyShow - 05.mkv","name":"MyShow - 05.mkv","size":"12"},
		"target_storage": "local",
		"target_path": ` + strconv.Quote(dstDir) + `,
		"transfer_type": "copy",
		"type_name": "电视剧",
		"tmdbid": "99999",
		"season": "2",
		"episode_format": " - {ep}",
		"episode_offset": "+1",
		"min_filesize": "",
		"preview": "true"
	}`
	rec := httptest.NewRecorder()
	deps.manualTransfer(rec, httptest.NewRequest(http.MethodPost, "/transfer/manual", strings.NewReader(payload)))
	var prevResp struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			Items []v2PreviewItem `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prevResp); err != nil || !prevResp.Success || len(prevResp.Data.Items) != 1 {
		t.Fatalf("lenient manualTransfer preview failed: body=%s err=%v", rec.Body.String(), err)
	}
	if !strings.Contains(prevResp.Data.Items[0].Target, "S02E06") {
		t.Fatalf("expected season=2 and episode 5+1=6 in target, got %q", prevResp.Data.Items[0].Target)
	}

	// 2. Re-transfer from TransferHistoryView using snapshot stable logid (no fileitem passed)
	logPayload := `{"logid":"` + strconv.Itoa(stableID) + `","from_history":true,"min_filesize":"0","preview":true}`
	recLog := httptest.NewRecorder()
	deps.manualTransfer(recLog, httptest.NewRequest(http.MethodPost, "/transfer/manual", strings.NewReader(logPayload)))
	prevResp.Data.Items = nil
	if err := json.Unmarshal(recLog.Body.Bytes(), &prevResp); err != nil || !prevResp.Success || len(prevResp.Data.Items) != 1 {
		t.Fatalf("logid manualTransfer preview failed: body=%s err=%v", recLog.Body.String(), err)
	}
}

func TestWorkflowShareDeleteDataPluginFoldersV2AndLocalScrapeRelativePath(t *testing.T) {
	// 1. Workflow delete share returns data.id & fork accepts string id / array actions
	wfSvc := &stubWorkflowService{}
	cfgStore := &memoryUserConfigStore{values: map[string]any{}}
	reg := newPluginHTTPRegistry(t, pluginengine.Services{})
	if err := reg.Install(context.Background(), pluginengine.PluginSiteStatistic); err != nil {
		t.Fatal(err)
	}
	if err := reg.Enable(context.Background(), pluginengine.PluginSiteStatistic); err != nil {
		t.Fatal(err)
	}

	tmpRoot := t.TempDir()
	relMovie := filepath.Join("downloads", "Dune.2021.2160p.mkv")
	if err := os.MkdirAll(filepath.Join(tmpRoot, "downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpRoot, relMovie), []byte("movie"), 0o600); err != nil {
		t.Fatal(err)
	}
	scraper := &fakeManualScraper{}

	deps := Dependencies{
		Config:      config.Config{StorageLocalPath: tmpRoot, MaxRequestBody: 1 << 20},
		Workflows:   wfSvc,
		UserConfigs: cfgStore,
		Plugins:     reg,
		Scraper:     scraper,
		Users:       fakeUserLookup{user: auth.User{ID: 1, Username: "admin", SuperUser: true}},
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/workflow/share/42", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("share_id", "42")
	delReq = delReq.WithContext(context.WithValue(delReq.Context(), chi.RouteCtxKey, rctx))
	delRec := httptest.NewRecorder()
	deps.deleteWorkflowShare(delRec, delReq)
	var wfDelResp struct {
		Success bool `json:"success"`
		Data    struct {
			ID int `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &wfDelResp); err != nil || !wfDelResp.Success || wfDelResp.Data.ID != 42 {
		t.Fatalf("deleteWorkflowShare body = %s", delRec.Body.String())
	}

	// 2. Plugin folders V2.15.6 object payload round-trip
	folderBody := `{"自动化":{"plugins":["site_statistic"],"order":0,"icon":"mdi-folder","color":"#1976D2","showIcon":true}}`
	saveRec := httptest.NewRecorder()
	deps.savePluginFolders(saveRec, httptest.NewRequest(http.MethodPost, "/plugin/folders", strings.NewReader(folderBody)))
	if got := decodeResponseBody(t, saveRec.Body.Bytes()); !got.Success {
		t.Fatalf("savePluginFolders object payload failed: %s", saveRec.Body.String())
	}
	getRec := httptest.NewRecorder()
	deps.pluginFolders(getRec, httptest.NewRequest(http.MethodGet, "/plugin/folders", nil))
	if !strings.Contains(getRec.Body.String(), `"site_statistic"`) || !strings.Contains(getRec.Body.String(), `"mdi-folder"`) {
		t.Fatalf("pluginFolders did not preserve V2 metadata: %s", getRec.Body.String())
	}

	// 3. Plugin config PUT with enabled=false updates plugin.Enabled (state)
	putRec := httptest.NewRecorder()
	deps.savePluginConfig(putRec, pluginRouteRequest(http.MethodPut, `{"enabled":false,"onlyonce":false,"dashboard_type":"all","notify_type":"none"}`, pluginengine.PluginSiteStatistic))
	if got := decodeResponseBody(t, putRec.Body.Bytes()); !got.Success {
		t.Fatalf("savePluginConfig failed: %s", putRec.Body.String())
	}
	snap, _ := reg.Get(pluginengine.PluginSiteStatistic)
	if snap.Enabled {
		t.Fatalf("expected plugin disabled when enabled=false saved, got Enabled=true")
	}

	// 4. POST /media/scrape/local resolves FileManager relative path against StorageLocalPath
	scrapeReq := httptest.NewRequest(
		http.MethodPost,
		"/media/scrape/local?media_source=themoviedb&media_id=438631&type_name=电影",
		strings.NewReader(`{"storage":"local","type":"file","path":"downloads/Dune.2021.2160p.mkv","name":"Dune.2021.2160p.mkv"}`),
	)
	sCtx := chi.NewRouteContext()
	sCtx.URLParams.Add("storage", "local")
	scrapeReq = scrapeReq.WithContext(context.WithValue(scrapeReq.Context(), chi.RouteCtxKey, sCtx))
	scrapeRec := httptest.NewRecorder()
	deps.scrapeMedia(scrapeRec, scrapeReq)
	if got := decodeResponseBody(t, scrapeRec.Body.Bytes()); !got.Success || len(scraper.movieNFOs) != 1 {
		t.Fatalf("relative local path scrape failed: body=%s calls=%v", scrapeRec.Body.String(), scraper.movieNFOs)
	}

	// 5. POST /download/subtitle accepts empty string tmdbid and string site
	subProvider := &stubSubtitleProvider{
		name:   "OpenSubtitles",
		siteID: 9001,
		dlURL:  "",
	}
	deps.Subtitle = subtitle.NewCoordinator(nil, []string{"zh-cn"}, subProvider)
	subRec := httptest.NewRecorder()
	deps.downloadSubtitle(subRec, httptest.NewRequest(
		http.MethodPost,
		"/download/subtitle",
		strings.NewReader(`{"site":"9001","tmdbid":"","save_path":"local:`+strings.ReplaceAll(filepath.Join(tmpRoot, "downloads"), `\`, "/")+`"}`),
	))
	if subRec.Code != http.StatusOK || !strings.Contains(subRec.Body.String(), "缺少字幕下载链接或字幕ID") {
		t.Fatalf("expected lenient JSON decode on downloadSubtitle, status=%d body=%s", subRec.Code, subRec.Body.String())
	}
}
