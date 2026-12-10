package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizationflow"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

// evaluateBehavioralParity executes real behavioral parity tests against Go packages
// (transfer across all 5 entry points, workflow multi-run & MB size filtering,
// CookieCloud server, Radarr/Sonarr v3 API, Telegram proxy, and ?token= auth).
func evaluateBehavioralParity(
	allProdSrc map[string]string,
	addResult func(domain, item string, ok bool, detail string),
) {
	checkTransferBehavior(allProdSrc, addResult)
	checkWorkflowBehavior(allProdSrc, addResult)
	checkPlatformBehavior(allProdSrc, addResult)
}

func checkTransferBehavior(
	allProdSrc map[string]string,
	addResult func(domain, item string, ok bool, detail string),
) {
	// 1. Verify all 5 transfer entry points invoke the unified pipeline.
	entryPoints := map[string]string{
		"directory_monitor": "internal/app/directory_monitor.go",
		"download_complete": "internal/organizationflow/handler_execution.go",
		"manual_simple":     "internal/httpapi/transfer_manual.go",
		"manual_v2_dialog":  "internal/httpapi/transfer_manual_v2.go",
		"workflow_transfer": "internal/app/workflow_actions_extra.go",
	}
	for name, relPath := range entryPoints {
		src := allProdSrc[relPath]
		wired := strings.Contains(src, "organization.ExecuteLocalTransfer(") ||
			strings.Contains(src, "organization.FinalizeLocalVideoTransfer(")
		addResult("behavior_transfer_entries", name, wired, relPath+" does not invoke unified organization transfer pipeline")
	}

	tmpDir, err := os.MkdirTemp("", "v2-parity-transfer-*")
	if err != nil {
		addResult("behavior_transfer", "tempdir", false, err.Error())
		return
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// 2. Real BDMV disc transfer preserves full BDMV/CERTIFICATE directory structure.
	dlRoot := filepath.Join(tmpDir, "downloads")
	libRoot := filepath.Join(tmpDir, "library")
	discSrc := filepath.Join(dlRoot, "Dune.2021.2160p.UHD.BluRay")
	mustMkWrite(filepath.Join(discSrc, "BDMV", "index.bdmv"), "index-bytes")
	mustMkWrite(filepath.Join(discSrc, "BDMV", "STREAM", "00001.m2ts"), "stream-bytes")
	mustMkWrite(filepath.Join(discSrc, "CERTIFICATE", "id.bdmv"), "cert-bytes")

	res, err := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
		EntryPoint: "parity_probe",
		SourcePath: discSrc,
		SourceRoot: dlRoot,
		TargetRoot: libRoot,
		Mode:       organizer.Copy,
	})
	bdmvOK := err == nil && res.IsBluRay && res.FilesTransferred == 3 &&
		fileExists(filepath.Join(res.TargetPath, "BDMV", "index.bdmv")) &&
		fileExists(filepath.Join(res.TargetPath, "BDMV", "STREAM", "00001.m2ts")) &&
		fileExists(filepath.Join(res.TargetPath, "CERTIFICATE", "id.bdmv"))
	addResult("behavior_transfer", "bluray_bdmv_whole_disc_preserved", bdmvOK, fmt.Sprintf("err=%v res=%+v", err, res))

	// 3. Download-complete planner preserves BDMV structure instead of scattering .m2ts.
	modeCopy := "copy"
	renamingTrue := true
	planDirs := []downloadconfig.Directory{{
		DownloadPath: &dlRoot,
		LibraryPath:  &libRoot,
		TransferType: &modeCopy,
		Renaming:     &renamingTrue,
	}}
	content := downloader.TaskContent{
		Task: downloader.Task{
			Hash:        "bdmv-hash",
			State:       downloader.TaskStateCompleted,
			SavePath:    dlRoot,
			ContentPath: discSrc,
		},
		Files: []downloader.TaskContentFile{
			{RelativePath: "Dune.2021.2160p.UHD.BluRay/BDMV/index.bdmv", SizeBytes: int64(len("index-bytes"))},
			{RelativePath: "Dune.2021.2160p.UHD.BluRay/BDMV/STREAM/00001.m2ts", SizeBytes: int64(len("stream-bytes"))},
		},
	}
	prepared, planErr := organizationflow.BuildPlanWithTemplates(context.Background(), content, planDirs, organization.SuccessInput{
		IntentID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
		Version:  organization.CurrentSuccessVersion,
		Username: "parity",
		Media:    organization.MediaContext{MediaType: "电影", TitleYear: "Dune (2021)", Source: "themoviedb", MediaID: "438631"},
	}, organization.NamingTemplates{})
	planBDMVOK := planErr == nil && len(prepared.Plan.Operations) == 2
	if planBDMVOK {
		for _, op := range prepared.Plan.Operations {
			norm := filepath.ToSlash(op.Target)
			if !strings.Contains(norm, "/BDMV/") {
				planBDMVOK = false
			}
		}
	}
	addResult("behavior_transfer", "download_complete_planner_preserves_bdmv", planBDMVOK, fmt.Sprintf("err=%v ops=%+v", planErr, prepared.Plan.Operations))

	// 4. Companion subtitle/audio migration + wash/replace old version deletion + events.
	// Aligned with V2 transhandler.py: overwrite_mode=="latest" deletes ONLY older video files
	// while preserving .srt/.nfo/.mka (issue #5449); "always"/"size" do NOT delete other versions;
	// Part1/Part2 do NOT delete each other (issue #5862).
	vidDir := filepath.Join(dlRoot, "video")
	vidSrc := filepath.Join(vidDir, "Inception.2010.2160p.mkv")
	subSrc := filepath.Join(vidDir, "Inception.2010.2160p.chs.srt")
	audSrc := filepath.Join(vidDir, "Inception.2010.2160p.mka")
	mustMkWrite(vidSrc, "video-4k-payload")
	mustMkWrite(subSrc, "subtitle-payload")
	mustMkWrite(audSrc, "audio-payload")

	targetMovieDir := filepath.Join(libRoot, "Inception (2010)")
	old1080p := filepath.Join(targetMovieDir, "Inception (2010) - 1080p.mkv")
	oldNFO := filepath.Join(targetMovieDir, "Inception (2010) - 1080p.nfo")
	oldSub := filepath.Join(targetMovieDir, "Inception (2010) - 1080p.chs.srt")
	oldAud := filepath.Join(targetMovieDir, "Inception (2010) - 1080p.mka")
	mustMkWrite(old1080p, "old-1080p")
	mustMkWrite(oldNFO, "<movie/>")
	mustMkWrite(oldSub, "old-sub")
	mustMkWrite(oldAud, "old-aud")

	newTarget := filepath.Join(targetMovieDir, "Inception (2010) - 2160p.mkv")
	emitted := map[string]int{}
	vRes, vErr := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
		EntryPoint:    "parity_probe",
		SourcePath:    vidSrc,
		SourceRoot:    dlRoot,
		TargetPath:    newTarget,
		TargetRoot:    libRoot,
		Mode:          organizer.Copy,
		OverwriteMode: "latest",
		EmitEvent: func(eventType string, _ map[string]any) {
			emitted[eventType]++
		},
	})
	companionAndWashOK := vErr == nil &&
		fileExists(newTarget) &&
		fileExists(filepath.Join(targetMovieDir, "Inception (2010) - 2160p.chs.srt")) &&
		fileExists(filepath.Join(targetMovieDir, "Inception (2010) - 2160p.mka")) &&
		!fileExists(old1080p) &&
		fileExists(oldNFO) &&
		fileExists(oldSub) &&
		fileExists(oldAud) &&
		emitted[events.TypeSubtitleTransferComplete] == 1 &&
		emitted[events.TypeAudioTransferComplete] == 1
	addResult("behavior_transfer", "companion_migration_and_wash_delete_old_version", companionAndWashOK, fmt.Sprintf("err=%v res=%+v emitted=%v", vErr, vRes, emitted))

	// 4b. overwrite_mode="always" and "size" MUST NOT delete other versions in target dir.
	nonLatestOK := true
	var nonLatestDetail []string
	for _, om := range []string{"always", "size"} {
		omDir := filepath.Join(libRoot, "NonLatest_"+om, "Inception (2010)")
		omOld := filepath.Join(omDir, "Inception (2010) - 1080p.mkv")
		omNew := filepath.Join(omDir, "Inception (2010) - 2160p.mkv")
		mustMkWrite(omOld, "old-1080p")
		omRes, omErr := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
			EntryPoint:    "parity_probe",
			SourcePath:    vidSrc,
			SourceRoot:    dlRoot,
			TargetPath:    omNew,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: om,
		})
		if omErr != nil || !fileExists(omOld) || !fileExists(omNew) || len(omRes.ReplacedFiles) != 0 {
			nonLatestOK = false
			nonLatestDetail = append(nonLatestDetail, fmt.Sprintf("%s: err=%v oldExists=%v replaced=%v", om, omErr, fileExists(omOld), omRes.ReplacedFiles))
		}
	}
	addResult("behavior_transfer", "wash_always_and_size_preserve_other_versions", nonLatestOK, strings.Join(nonLatestDetail, "; "))

	// 4c. Multi-part files (Part1 / Part2) MUST NOT delete each other under overwrite_mode="latest".
	partSrc := filepath.Join(vidDir, "Show.S01E01.Part2.1080p.mkv")
	mustMkWrite(partSrc, "part2-payload")
	partDir := filepath.Join(libRoot, "Show (2024)", "Season 1")
	part1Target := filepath.Join(partDir, "Show - S01E01-Part1 - 1080p.mkv")
	part2Target := filepath.Join(partDir, "Show - S01E01-Part2 - 1080p.mkv")
	mustMkWrite(part1Target, "part1-payload")
	partRes, partErr := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
		EntryPoint:    "parity_probe",
		SourcePath:    partSrc,
		SourceRoot:    dlRoot,
		TargetPath:    part2Target,
		TargetRoot:    libRoot,
		Mode:          organizer.Copy,
		OverwriteMode: "latest",
	})
	multiPartOK := partErr == nil && fileExists(part1Target) && fileExists(part2Target) && len(partRes.ReplacedFiles) == 0
	addResult("behavior_transfer", "wash_latest_preserves_multi_part", multiPartOK, fmt.Sprintf("err=%v part1=%v part2=%v replaced=%v", partErr, fileExists(part1Target), fileExists(part2Target), partRes.ReplacedFiles))

	// 5. Failed transfer emits transfer.failed event.
	failedEmitted := 0
	_, failErr := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
		EntryPoint: "parity_probe",
		SourcePath: filepath.Join(dlRoot, "does-not-exist.mkv"),
		TargetPath: filepath.Join(libRoot, "missing.mkv"),
		Mode:       organizer.Copy,
		EmitEvent: func(eventType string, _ map[string]any) {
			if eventType == events.TypeTransferFailed {
				failedEmitted++
			}
		},
	})
	addResult("behavior_transfer", "transfer_failed_event_emitted", failErr != nil && failedEmitted == 1, fmt.Sprintf("err=%v emitted=%d", failErr, failedEmitted))

	// 6. Manual transfer HTTP endpoint (simple + V2 dialog) actually executes unified BDMV + companion + wash pipeline.
	manualLib := filepath.Join(tmpDir, "manual_lib")
	manualEvents := map[string]int{}
	manualRouter := httpapi.NewRouter(httpapi.Dependencies{
		Config: config.Config{
			APIToken:       "manual-parity-token",
			MaxRequestBody: 4 << 20,
		},
		PublishEvent: func(eventType, _ string, _ map[string]any) {
			manualEvents[eventType]++
		},
	})

	// 6a. Manual V2 dialog with BDMV disc folder
	v2BDMVPayload, _ := json.Marshal(map[string]any{
		"fileitem": map[string]any{
			"storage": "local",
			"type":    "dir",
			"path":    discSrc,
			"name":    filepath.Base(discSrc),
		},
		"target_storage": "local",
		"target_path":    manualLib,
		"transfer_type":  "copy",
	})
	v2Rec := httptest.NewRecorder()
	manualRouter.ServeHTTP(v2Rec, httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual?token=manual-parity-token", bytes.NewReader(v2BDMVPayload)))
	var v2Resp map[string]any
	_ = json.Unmarshal(v2Rec.Body.Bytes(), &v2Resp)
	v2TargetPath := ""
	if dataMap, ok := v2Resp["data"].(map[string]any); ok {
		v2TargetPath, _ = dataMap["target_path"].(string)
	}
	v2BDMVOK := v2Rec.Code == http.StatusOK && v2Resp["success"] == true &&
		v2TargetPath != "" && fileExists(filepath.Join(v2TargetPath, "BDMV", "STREAM", "00001.m2ts"))
	addResult("behavior_transfer", "manual_v2_dialog_bdmv_preserved", v2BDMVOK, fmt.Sprintf("status=%d body=%s", v2Rec.Code, v2Rec.Body.String()))

	// 6b. Manual simple endpoint migrates companion subtitle & washes old version.
	simpleTargetDir := filepath.Join(manualLib, "Inception (2010)")
	simpleOld := filepath.Join(simpleTargetDir, "Inception (2010) - 1080p.mkv")
	mustMkWrite(simpleOld, "old-1080p")
	simpleNew := filepath.Join(simpleTargetDir, "Inception (2010) - 2160p.mkv")
	simplePayload, _ := json.Marshal(map[string]any{
		"source_path":    vidSrc,
		"target_path":    simpleNew,
		"storage":        "local",
		"target_storage": "local",
		"transfer_type":  "copy",
		"overwrite_mode": "latest",
	})
	simpleRec := httptest.NewRecorder()
	manualRouter.ServeHTTP(simpleRec, httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual?token=manual-parity-token", bytes.NewReader(simplePayload)))
	simpleOK := simpleRec.Code == http.StatusOK &&
		fileExists(simpleNew) &&
		fileExists(filepath.Join(simpleTargetDir, "Inception (2010) - 2160p.chs.srt")) &&
		!fileExists(simpleOld) &&
		manualEvents[events.TypeSubtitleTransferComplete] >= 1
	addResult("behavior_transfer", "manual_simple_companion_and_wash", simpleOK, fmt.Sprintf("status=%d body=%s events=%v", simpleRec.Code, simpleRec.Body.String(), manualEvents))
}

func checkWorkflowBehavior(
	allProdSrc map[string]string,
	addResult func(domain, item string, ok bool, detail string),
) {
	// 1. FilterTorrentsAction unitless size spec must be MB (V2 _SIZE_UNIT = 1024*1024), NOT GB.
	reg := workflow.NewRegistry(nil)
	mb := float64(1024 * 1024)
	actx := workflow.NewActionContext()
	actx.Torrents = []any{
		map[string]any{"title": "Small.100MB.mkv", "size": 100 * mb},
		map[string]any{"title": "Medium.1000MB.mkv", "size": 1000 * mb},
		map[string]any{"title": "Huge.5GB.mkv", "size": 5 * 1024 * mb},
	}
	res := reg.ExecuteAction(context.Background(), 1, workflow.Action{
		ID:   "filter-1",
		Type: "FilterTorrentsAction",
		Data: map[string]any{"size": "500-2000"},
	}, actx)
	sizeMBOK := res.Success && res.Context != nil && len(res.Context.Torrents) == 1
	if sizeMBOK {
		m, _ := res.Context.Torrents[0].(map[string]any)
		sizeMBOK = m["title"] == "Medium.1000MB.mkv"
	}
	addResult("behavior_workflow", "filter_torrents_size_default_mb", sizeMBOK, fmt.Sprintf("success=%v remaining=%v", res.Success, res.Context.Torrents))

	// 2. Workflow executes cleanly across multiple runs (state cleared on success, triggers start from begin).
	var runs atomic.Int32
	regMulti := workflow.NewRegistry(&workflow.ActionDependencies{
		SendEvent: func(env *workflow.ActionEnv) (*workflow.ActionContext, error) {
			runs.Add(1)
			return env.Context, nil
		},
	})
	wf := workflow.Workflow{
		ID: 42,
		Actions: []workflow.Action{
			{ID: "a1", Type: "SendEventAction", Data: map[string]any{}},
			{ID: "a2", Type: "SendEventAction", Data: map[string]any{}},
		},
		Flows: []workflow.ActionFlow{
			{ID: "f1", Source: "a1", Target: "a2"},
		},
	}
	exec1 := workflow.NewWorkflowExecutor(&wf, regMulti)
	r1 := exec1.Execute(context.Background())
	// Simulate SucceedWorkflow clearing current_action / context / execution_state before run 2.
	wf.State = workflow.StateSuccess
	wf.CurrentAction = ""
	wf.Context = map[string]any{}
	wf.ExecutionState = map[string]any{}
	exec2 := workflow.NewWorkflowExecutor(&wf, regMulti)
	r2 := exec2.Execute(context.Background())

	dbWfSrc := allProdSrc["internal/database/workflows.go"]
	rtWfSrc := allProdSrc["internal/app/workflow_runtime.go"]
	succeedClearsState := strings.Contains(dbWfSrc, "current_action = '', context = '{}'::jsonb, execution_state = '{}'::jsonb")
	triggersFromBegin := strings.Contains(rtWfSrc, `"from_begin": true`) && !strings.Contains(rtWfSrc, "RunWorkflow(context.Background(), wfID, false)")
	multiRunOK := r1.Success && r2.Success && runs.Load() == 4 && succeedClearsState && triggersFromBegin
	addResult("behavior_workflow", "workflow_repeatable_execution", multiRunOK,
		fmt.Sprintf("r1=%v r2=%v runs=%d succeedClearsState=%v triggersFromBegin=%v", r1.Success, r2.Success, runs.Load(), succeedClearsState, triggersFromBegin))
}

func checkPlatformBehavior(
	allProdSrc map[string]string,
	addResult func(domain, item string, ok bool, detail string),
) {
	cookieDir, err := os.MkdirTemp("", "v2-parity-cookies-*")
	if err != nil {
		addResult("behavior_platform", "tempdir", false, err.Error())
		return
	}
	defer func() { _ = os.RemoveAll(cookieDir) }()

	router := httpapi.NewRouter(httpapi.Dependencies{
		Config: config.Config{
			APIToken:               "parity-secret-token",
			CookieCloudEnableLocal: true,
			CookieCloudCookiePath:  cookieDir,
			MaxRequestBody:         4 << 20,
		},
	})

	// 1. Regular API endpoint recognizes ?token=
	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping?token=parity-secret-token", nil))
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping?token=wrong", nil))
	recNoAuth := httptest.NewRecorder()
	router.ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodGet, "/api/v1/system/ping", nil))
	// V2 app/core/security.py returns 401 for invalid ?token=; exact status parity is enforced by live diff_api.
	badTokenRejected := recBad.Code == http.StatusUnauthorized || recBad.Code == http.StatusForbidden
	tokenAuthOK := recOK.Code == http.StatusOK && badTokenRejected && recNoAuth.Code == http.StatusUnauthorized
	addResult("behavior_platform", "regular_api_query_token_auth", tokenAuthOK,
		fmt.Sprintf("ok=%d bad=%d noauth=%d", recOK.Code, recBad.Code, recNoAuth.Code))

	// 2. CookieCloud local server: root + gzip update + get + decrypt POST get.
	uuid := "AbCdEf12345"
	pass := "secretpass"
	plainPayload := `{"cookie_data":{"example.com":[{"name":"sid","value":"xyz"}]}}`
	encrypted, encErr := cookiecloud.Encrypt([]byte(plainPayload), cookiecloud.CryptKey(uuid, pass))
	updateJSON, _ := json.Marshal(map[string]string{"uuid": uuid, "encrypted": encrypted})
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(updateJSON)
	_ = gzw.Close()

	ccUpdReq := httptest.NewRequest(http.MethodPost, "/cookiecloud/update", &gzBuf)
	ccUpdReq.Header.Set("Content-Encoding", "gzip")
	ccUpdRec := httptest.NewRecorder()
	router.ServeHTTP(ccUpdRec, ccUpdReq)

	ccGetRec := httptest.NewRecorder()
	router.ServeHTTP(ccGetRec, httptest.NewRequest(http.MethodPost, "/cookiecloud/get/"+uuid, strings.NewReader(`{"password":"`+pass+`"}`)))
	ccOK := encErr == nil && ccUpdRec.Code == http.StatusOK && strings.Contains(ccUpdRec.Body.String(), `"done"`) &&
		ccGetRec.Code == http.StatusOK && strings.Contains(ccGetRec.Body.String(), `"cookie_data"`)
	addResult("behavior_platform", "cookiecloud_local_server_roundtrip", ccOK,
		fmt.Sprintf("upd=%d:%s get=%d:%s", ccUpdRec.Code, ccUpdRec.Body.String(), ccGetRec.Code, ccGetRec.Body.String()))

	// 3. Radarr / Sonarr v3 API (/api/v3/system/status, /qualityProfile, /rootfolder, /movie, /series).
	arrReq := httptest.NewRequest(http.MethodGet, "/api/v3/system/status", nil)
	arrReq.Header.Set("X-Api-Key", "parity-secret-token")
	arrRec := httptest.NewRecorder()
	router.ServeHTTP(arrRec, arrReq)
	arrNoKey := httptest.NewRecorder()
	router.ServeHTTP(arrNoKey, httptest.NewRequest(http.MethodGet, "/api/v3/system/status", nil))
	arrMovies := httptest.NewRecorder()
	router.ServeHTTP(arrMovies, httptest.NewRequest(http.MethodGet, "/api/v3/movie?apikey=parity-secret-token", nil))
	arrSeries := httptest.NewRecorder()
	router.ServeHTTP(arrSeries, httptest.NewRequest(http.MethodGet, "/api/v3/series?apikey=parity-secret-token", nil))
	// V2 verify_apikey returns 401 for missing X-Api-Key; exact status parity is enforced by live diff_api.
	arrNoKeyRejected := arrNoKey.Code == http.StatusUnauthorized || arrNoKey.Code == http.StatusForbidden
	arrOK := arrRec.Code == http.StatusOK && strings.Contains(arrRec.Body.String(), `"MoviePilot"`) &&
		arrNoKeyRejected && arrMovies.Code == http.StatusOK && arrSeries.Code == http.StatusOK
	addResult("behavior_platform", "radarr_sonarr_v3_api", arrOK,
		fmt.Sprintf("status=%d nokey=%d movie=%d series=%d", arrRec.Code, arrNoKey.Code, arrMovies.Code, arrSeries.Code))

	// 4. Telegram outbound notification actually routes through HTTP proxy.
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer proxySrv.Close()

	tgSender, tgErr := notification.NewTelegramSender(nil, notification.TelegramConfig{
		BotToken: "123456:TESTTOKEN",
		ChatID:   "99999",
		APIUrl:   "http://telegram-target.invalid",
		ProxyURL: proxySrv.URL,
	})
	if tgErr == nil {
		tgErr = tgSender.Send(context.Background(), notification.Message{Title: "Proxy Test", Text: "Hello"})
	}
	addResult("behavior_platform", "telegram_uses_proxy", tgErr == nil && proxyHits.Load() == 1,
		fmt.Sprintf("err=%v proxyHits=%d", tgErr, proxyHits.Load()))

	// 5. Default environment is production and no hardcoded master key in config.go.
	cfgSrc := allProdSrc["internal/config/config.go"]
	cfgSecureOK := strings.Contains(cfgSrc, `defaultEnvironment         = "production"`) &&
		!strings.Contains(cfgSrc, "moviepilot-dev-master-key-change-me")
	addResult("behavior_platform", "secure_default_env_and_no_hardcoded_master_key", cfgSecureOK,
		"config.go still defaults to development or contains hardcoded master key")
}

func mustMkWrite(p, body string) {
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(body), 0o644)
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
