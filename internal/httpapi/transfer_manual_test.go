package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

// fakeStorageProvider 只实现手动整理需要的 Rename，其余能力返回零值。
type fakeStorageProvider struct {
	renameOK   bool
	renameErr  error
	renameArgs []struct {
		Storage   string
		Path      string
		Target    string
		Recursive bool
	}
}

func (f *fakeStorageProvider) List(context.Context, string, string, string, string) ([]storage.Item, error) {
	return nil, nil
}

func (f *fakeStorageProvider) Mkdir(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakeStorageProvider) Delete(context.Context, string, string) (bool, error) {
	return false, nil
}

func (f *fakeStorageProvider) Rename(_ context.Context, storageName, path, newName string, recursive bool) (bool, error) {
	f.renameArgs = append(f.renameArgs, struct {
		Storage   string
		Path      string
		Target    string
		Recursive bool
	}{storageName, path, newName, recursive})
	return f.renameOK, f.renameErr
}

func (f *fakeStorageProvider) Usage(context.Context, string) (storage.Usage, error) {
	return storage.Usage{}, nil
}

func (f *fakeStorageProvider) TransType(context.Context, string) (map[string]any, error) {
	return map[string]any{}, nil
}

func manualTransferRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/transfer/manual", strings.NewReader(body))
}

func TestManualTransferValidatesInputAndProvider(t *testing.T) {
	// 坏 JSON。
	recorder := httptest.NewRecorder()
	Dependencies{}.manualTransfer(recorder, manualTransferRequest(`{"source_path":`))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "请求体不是合法 JSON" {
		t.Fatalf("坏 JSON = %+v", body)
	}

	// 缺路径（含只有空白的情况）。
	for _, payload := range []string{
		`{"source_path":"","target_path":"/x"}`,
		`{"source_path":"/a","target_path":"   "}`,
		`{}`,
	} {
		recorder = httptest.NewRecorder()
		Dependencies{}.manualTransfer(recorder, manualTransferRequest(payload))
		if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success ||
			body.Message != "source_path 与 target_path 不能为空" {
			t.Fatalf("%s = %+v", payload, body)
		}
	}

	// 没有存储实现。
	recorder = httptest.NewRecorder()
	Dependencies{}.manualTransfer(recorder, manualTransferRequest(`{"source_path":"/a","target_path":"/b"}`))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success || body.Message != "未配置存储，无法手动整理" {
		t.Fatalf("无存储 = %+v", body)
	}
}

func TestManualTransferUsesProviderAndSkipsRecordingWithoutStore(t *testing.T) {
	provider := &fakeStorageProvider{renameOK: true}
	deps := Dependencies{Storage: provider}

	recorder := httptest.NewRecorder()
	deps.manualTransfer(recorder, manualTransferRequest(`{"source_path":" /src/a.mkv ","target_path":"/dst/a.mkv"}`))
	var body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			SourcePath string `json:"source_path"`
			TargetPath string `json:"target_path"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应: %v; body=%s", err, recorder.Body.String())
	}
	if !body.Success || body.Message != "整理完成" {
		t.Fatalf("成功响应 = %s", recorder.Body.String())
	}
	if body.Data.SourcePath != "/src/a.mkv" || body.Data.TargetPath != "/dst/a.mkv" {
		t.Fatalf("data = %+v", body.Data)
	}
	if len(provider.renameArgs) != 1 {
		t.Fatalf("Rename 调用次数 = %d", len(provider.renameArgs))
	}
	call := provider.renameArgs[0]
	if call.Storage != "local" || call.Path != "/src/a.mkv" || call.Target != "/dst/a.mkv" || call.Recursive {
		t.Fatalf("Rename 参数 = %+v", call)
	}

	// 显式 storage 透传。
	recorder = httptest.NewRecorder()
	deps.manualTransfer(recorder, manualTransferRequest(`{"source_path":"/s","target_path":"/t","storage":"alist"}`))
	if provider.renameArgs[1].Storage != "alist" {
		t.Fatalf("storage 未透传: %+v", provider.renameArgs[1])
	}
}

func TestManualTransferReportsProviderFailures(t *testing.T) {
	failing := &fakeStorageProvider{renameErr: errors.New("磁盘只读")}
	recorder := httptest.NewRecorder()
	Dependencies{Storage: failing}.manualTransfer(recorder, manualTransferRequest(`{"source_path":"/s","target_path":"/t"}`))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success ||
		body.Message != "整理失败：磁盘只读" {
		t.Fatalf("Rename 失败 = %+v", body)
	}

	noop := &fakeStorageProvider{renameOK: false}
	recorder = httptest.NewRecorder()
	Dependencies{Storage: noop}.manualTransfer(recorder, manualTransferRequest(`{"source_path":"/s","target_path":"/t"}`))
	if body := decodeResponseBody(t, recorder.Body.Bytes()); body.Success ||
		body.Message != "整理失败：存储未执行该操作" {
		t.Fatalf("Rename 未执行 = %+v", body)
	}
}

func TestManualTransferHistoryAndTargetPath(t *testing.T) {
	// 没有存储：历史直接返回空数组。
	recorder := httptest.NewRecorder()
	Dependencies{}.manualTransferHistory(recorder, httptest.NewRequest(http.MethodPost, "/transfer/manual/history?count=5", nil))
	if strings.TrimSpace(recorder.Body.String()) != "[]" {
		t.Fatalf("历史 = %s", recorder.Body.String())
	}

	// 空请求体返回参数校验提示；合法参数用命名模板计算目标路径。
	recorder = httptest.NewRecorder()
	Dependencies{}.manualTransferTargetPath(recorder, httptest.NewRequest(http.MethodPost, "/transfer/manual/target-path", nil))
	body := decodeResponseBody(t, recorder.Body.Bytes())
	if body.Success {
		t.Fatalf("空请求体不应成功 = %+v", body)
	}

	recorder = httptest.NewRecorder()
	req := manualTransferRequest(`{"source_path":"/downloads/Dune.2021.2160p.mkv","target_path":"/media/movies","media_type":"电影","title":"沙丘","year":"2021"}`)
	Dependencies{}.manualTransferTargetPath(recorder, req)
	var targetResp struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &targetResp); err != nil {
		t.Fatalf("解析目标路径响应失败: %v", err)
	}
	if !targetResp.Success {
		t.Fatalf("目标路径计算失败 = %+v", targetResp)
	}
	if got := targetResp.Data["target_path"]; got != "/media/movies/沙丘 (2021)/沙丘 (2021) - 2160p.mkv" {
		t.Fatalf("target_path = %v", got)
	}
}

func TestManualTransferV2DialogPreviewAndModes(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "downloads")
	dstDir := filepath.Join(tmp, "media")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "Dune.2021.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("small-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	deps := Dependencies{TransferTracker: NewTransferTracker()}

	// 1. V2 manual/history returns {success:true, data:{history_count, reorganize}}
	histPayload, _ := json.Marshal(map[string]any{
		"fileitem": map[string]any{"storage": "local", "type": "file", "path": srcFile, "name": "Dune.2021.1080p.mkv"},
	})
	rec := httptest.NewRecorder()
	deps.manualTransferHistory(rec, httptest.NewRequest(http.MethodPost, "/transfer/manual/history", strings.NewReader(string(histPayload))))
	var histResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &histResp); err != nil || !histResp.Success {
		t.Fatalf("v2 manual history = %s err=%v", rec.Body.String(), err)
	}
	if _, ok := histResp.Data["history_count"]; !ok {
		t.Fatalf("missing history_count: %+v", histResp.Data)
	}

	// 2. V2 preview mode returns planned target without creating file
	previewPayload, _ := json.Marshal(map[string]any{
		"fileitem":            map[string]any{"storage": "local", "type": "file", "path": srcFile, "name": "Dune.2021.1080p.mkv"},
		"target_storage":      "local",
		"target_path":         dstDir,
		"transfer_type":       "link",
		"type_name":           "电影",
		"library_type_folder": true,
		"preview":             true,
	})
	rec = httptest.NewRecorder()
	deps.manualTransfer(rec, manualTransferRequest(string(previewPayload)))
	var prevResp struct {
		Success bool `json:"success"`
		Data    struct {
			Summary map[string]int  `json:"summary"`
			Items   []v2PreviewItem `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prevResp); err != nil || !prevResp.Success {
		t.Fatalf("v2 preview = %s err=%v", rec.Body.String(), err)
	}
	if prevResp.Data.Summary["success"] != 1 || len(prevResp.Data.Items) != 1 || !strings.Contains(prevResp.Data.Items[0].Target, "Dune (2021)") {
		t.Fatalf("unexpected preview result: %+v", prevResp.Data)
	}

	// 3. Execute hardlink and then test overwrite_mode=size with a larger file
	execPayload, _ := json.Marshal(map[string]any{
		"fileitem":            map[string]any{"storage": "local", "type": "file", "path": srcFile, "name": "Dune.2021.1080p.mkv"},
		"target_storage":      "local",
		"target_path":         dstDir,
		"transfer_type":       "link",
		"type_name":           "电影",
		"library_type_folder": true,
		"overwrite_mode":      "size",
	})
	rec = httptest.NewRecorder()
	deps.manualTransfer(rec, manualTransferRequest(string(execPayload)))
	if body := decodeResponseBody(t, rec.Body.Bytes()); !body.Success {
		t.Fatalf("v2 hardlink exec failed: %s", rec.Body.String())
	}
	targetFile := prevResp.Data.Items[0].Target
	srcInfo, err1 := os.Stat(srcFile)
	dstInfo, err2 := os.Stat(targetFile)
	if err1 != nil || err2 != nil || !os.SameFile(srcInfo, dstInfo) {
		t.Fatalf("expected hardlink SameFile=true, err1=%v err2=%v", err1, err2)
	}

	// Larger replacement source with overwrite_mode=size replaces existing target
	largerSrc := filepath.Join(srcDir, "sub", "Dune.2021.1080p.mkv")
	_ = os.MkdirAll(filepath.Dir(largerSrc), 0o755)
	_ = os.WriteFile(largerSrc, []byte("much-larger-remux-video-payload"), 0o644)
	overwritePayload, _ := json.Marshal(map[string]any{
		"fileitem":            map[string]any{"storage": "local", "type": "file", "path": largerSrc, "name": "Dune.2021.1080p.mkv"},
		"target_storage":      "local",
		"target_path":         dstDir,
		"transfer_type":       "copy",
		"type_name":           "电影",
		"library_type_folder": true,
		"overwrite_mode":      "size",
	})
	rec = httptest.NewRecorder()
	deps.manualTransfer(rec, manualTransferRequest(string(overwritePayload)))
	if body := decodeResponseBody(t, rec.Body.Bytes()); !body.Success {
		t.Fatalf("v2 overwrite_mode=size failed: %s", rec.Body.String())
	}
	gotBytes, _ := os.ReadFile(targetFile)
	if string(gotBytes) != "much-larger-remux-video-payload" {
		t.Fatalf("overwrite_mode=size content = %q", string(gotBytes))
	}
}

func TestTransferV2ParityFixes(t *testing.T) {
	tmp := t.TempDir()
	dlDir := filepath.Join(tmp, "dl")
	libDir := filepath.Join(tmp, "lib")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dlDir, "Dune.2021.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("movie-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgStore := &memoryUserConfigStore{values: map[string]any{
		"Directories": []map[string]any{{
			"name":          "default",
			"storage":       "local",
			"download_path": dlDir,
			"library_path":  libDir,
			"monitor_type":  "monitor",
			"transfer_type": "copy",
		}},
	}}
	deps := Dependencies{
		UserConfigs:     cfgStore,
		TransferTracker: NewTransferTracker(),
	}

	// 1. GET /transfer/now returns V2 Response{Success: true}
	rec := httptest.NewRecorder()
	deps.transferNowList(rec, httptest.NewRequest(http.MethodGet, "/transfer/now", nil))
	if env := decodeResponseBody(t, rec.Body.Bytes()); !env.Success {
		t.Fatalf("transferNowList = %+v", env)
	}

	// 2. POST /transfer/manual/target-path accepts V2 ManualTransferItem with fileitem
	tpBody, _ := json.Marshal(map[string]any{
		"fileitem": map[string]any{"storage": "local", "type": "file", "path": srcFile},
	})
	rec = httptest.NewRecorder()
	deps.manualTransferTargetPath(rec, httptest.NewRequest(http.MethodPost, "/transfer/manual/target-path", strings.NewReader(string(tpBody))))
	var tpResp struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tpResp); err != nil || !tpResp.Success || tpResp.Data["target_path"] != libDir {
		t.Fatalf("v2 manual target-path = %s err=%v", rec.Body.String(), err)
	}

	// 3. POST /transfer/manual rejects invalid type_name without mutating disk
	badTypeBody, _ := json.Marshal(map[string]any{
		"fileitem":  map[string]any{"storage": "local", "type": "file", "path": srcFile},
		"type_name": "not_a_media_type",
	})
	rec = httptest.NewRecorder()
	deps.manualTransfer(rec, manualTransferRequest(string(badTypeBody)))
	if env := decodeResponseBody(t, rec.Body.Bytes()); env.Success || !strings.Contains(env.Message, "不支持的媒体类型") {
		t.Fatalf("invalid type_name = %+v", env)
	}

	// 4. POST /transfer/manual honors episode_part and V2 full-template episode_format
	partBody, _ := json.Marshal(map[string]any{
		"fileitem":      map[string]any{"storage": "local", "type": "file", "path": srcFile},
		"target_path":   libDir,
		"transfer_type": "copy",
		"type_name":     "电影",
		"episode_part":  "part1",
	})
	rec = httptest.NewRecorder()
	deps.manualTransfer(rec, manualTransferRequest(string(partBody)))
	if env := decodeResponseBody(t, rec.Body.Bytes()); !env.Success {
		t.Fatalf("episode_part transfer failed: %s", rec.Body.String())
	}
	wantPart := filepath.Join(libDir, "Dune (2021)", "Dune (2021)-part1 - 1080p.mkv")
	if _, err := os.Stat(wantPart); err != nil {
		t.Fatalf("expected part1 target %s, err=%v", wantPart, err)
	}

	re := compileEpisodeFormatRegex("{t1} - {ep} {t2}")
	if eps := extractEpisodesWithRegex("[Sub] Breaking Bad - 04 [1080p].mkv", re); len(eps) != 1 || eps[0] != 4 {
		t.Fatalf("V2 full template episode extraction = %v, want [4]", eps)
	}
}
