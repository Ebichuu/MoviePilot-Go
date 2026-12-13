package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFileWritersAcrossProviders(t *testing.T) {
	ctx := context.Background()

	// 1. LocalProvider Write
	localRoot := t.TempDir()
	local := NewLocalProvider(map[string]string{"local": localRoot})
	if err := local.Write(ctx, "local", "/Movies/Demo/demo.mkv", strings.NewReader("local-video"), 11); err != nil {
		t.Fatalf("local Write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(localRoot, "Movies", "Demo", "demo.mkv"))
	if err != nil || string(got) != "local-video" {
		t.Fatalf("local content = %q err=%v", string(got), err)
	}
	if err := local.Write(ctx, "local", "/", strings.NewReader("x"), 1); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("local Write virtual root '/' err = %v, want ErrInvalidRequest", err)
	}
	if err := local.Write(ctx, "local", ".", strings.NewReader("x"), 1); !errors.Is(err, ErrPathRejected) {
		t.Fatalf("local Write '.' err = %v, want ErrPathRejected", err)
	}

	// 2. SMBProvider Write
	fakeSMB := newFakeSMBFS()
	smb, err := NewSMBProvider(SMBConfig{Host: "127.0.0.1", Share: "media"})
	if err != nil {
		t.Fatalf("NewSMBProvider: %v", err)
	}
	smb.dial = func(context.Context, SMBConfig) (smbFS, error) { return fakeSMB, nil }
	if err := smb.Write(ctx, "smb", "/Movies/Uploaded.mkv", strings.NewReader("smb-video"), 9); err != nil {
		t.Fatalf("smb Write: %v", err)
	}
	if string(fakeSMB.files["Movies/Uploaded.mkv"]) != "smb-video" {
		t.Fatalf("smb uploaded bytes = %q", string(fakeSMB.files["Movies/Uploaded.mkv"]))
	}

	// 3. AlistProvider Write + Open
	var alistPutBody []byte
	var alistSrv *httptest.Server
	alistSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/put":
			alistPutBody, _ = io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success"})
		case "/api/fs/get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{"name": "movie.mkv", "is_dir": false, "raw_url": alistSrv.URL + "/raw"},
			})
		case "/raw":
			_, _ = w.Write(alistPutBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer alistSrv.Close()
	alist, err := NewAlistProvider(AlistConfig{URL: alistSrv.URL})
	if err != nil {
		t.Fatalf("NewAlistProvider: %v", err)
	}
	if err := alist.Write(ctx, "alist", "/Movies/movie.mkv", strings.NewReader("alist-bytes"), 11); err != nil {
		t.Fatalf("alist Write: %v", err)
	}
	rc, _, err := alist.Open(ctx, "alist", "/Movies/movie.mkv")
	if err != nil {
		t.Fatalf("alist Open: %v", err)
	}
	readBack, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(readBack) != "alist-bytes" {
		t.Fatalf("alist readBack = %q", string(readBack))
	}

	// 4. AlipanProvider Write (chunk upload + complete)
	var alipanPart []byte
	alipanCompleted := false
	var alipanSrv *httptest.Server
	alipanSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/adrive/v1.0/openFile/get_by_path":
			_ = json.NewEncoder(w).Encode(map[string]any{"drive_id": "drv-1", "file_id": "dir-1", "type": "folder"})
		case "/adrive/v1.0/openFile/create":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_id": "f-1", "upload_id": "u-1",
				"part_info_list": []map[string]any{{"part_number": 1, "upload_url": alipanSrv.URL + "/part/1"}},
			})
		case "/part/1":
			alipanPart, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case "/adrive/v1.0/openFile/complete":
			alipanCompleted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f-1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer alipanSrv.Close()
	alipan, _ := NewAlipanProvider(AlipanConfig{BaseURL: alipanSrv.URL, AccessToken: "tok", DriveID: "drv-1"})
	if err := alipan.Write(ctx, "alipan", "/Movies/demo.mkv", bytes.NewReader([]byte("alipan-payload")), 14); err != nil {
		t.Fatalf("alipan Write: %v", err)
	}
	if !alipanCompleted || string(alipanPart) != "alipan-payload" {
		t.Fatalf("alipan upload incomplete: completed=%v part=%q", alipanCompleted, string(alipanPart))
	}

	// 5. U115Provider Write (rapid upload hit)
	u115Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0, "data": map[string]any{"file_id": "100"}})
		case "/open/upload/init":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0, "data": map[string]any{"status": 2}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer u115Srv.Close()
	u115, _ := NewU115Provider(U115Config{BaseURL: u115Srv.URL, AccessToken: "tok"})
	if err := u115.Write(ctx, "u115", "/Movies/fast.mkv", strings.NewReader("rapid-bytes"), 11); err != nil {
		t.Fatalf("u115 Write: %v", err)
	}

	// 6. Registry delegates Write cleanly
	reg := NewProviderRegistry()
	reg.Register("local", local)
	reg.Register("smb", smb)
	if err := reg.Write(ctx, "smb", "/Movies/ViaRegistry.mkv", strings.NewReader("reg"), 3); err != nil {
		t.Fatalf("registry Write: %v", err)
	}
	if string(fakeSMB.files["Movies/ViaRegistry.mkv"]) != "reg" {
		t.Fatalf("registry write mismatch")
	}
}

func TestU115MoveCopyAndOSSUpload(t *testing.T) {
	ctx := context.Background()

	var (
		movedToCID  string
		copiedToPID string
		renamedTo   string
		initCalls   int
		gotSignVal  string
		gotOSSAuth  string
		gotOSSCB    string
		gotOSSBody  []byte
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			p := r.URL.Query().Get("path")
			if p == "/downloads/demo.mkv" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0,
					"data": map[string]any{"file_id": "501", "file_name": "demo.mkv", "file_category": "1"},
				})
				return
			}
			if p == "/media/电影/demo.mkv" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0,
					"data": map[string]any{"file_id": "602", "file_name": "demo.mkv", "file_category": "1"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{"file_id": "200", "file_name": "电影", "file_category": "0"},
			})
		case "/open/ufile/move":
			_ = r.ParseForm()
			movedToCID = r.FormValue("to_cid")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0})
		case "/open/ufile/copy":
			_ = r.ParseForm()
			copiedToPID = r.FormValue("pid")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0})
		case "/open/ufile/update":
			_ = r.ParseForm()
			renamedTo = r.FormValue("file_name")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0})
		case "/open/upload/init":
			_ = r.ParseForm()
			initCalls++
			if initCalls == 1 {
				// 模拟 115 status==7 二次区间校验
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0,
					"data": map[string]any{"status": 7, "sign_key": "sk-1", "sign_check": "0-4"},
				})
				return
			}
			gotSignVal = r.FormValue("sign_val")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{
					"status": 1,
					"bucket": "u115-bucket",
					"object": "oss/new.mkv",
					"callback": map[string]any{
						"callback":     `{"callbackUrl":"https://cb.115.com"}`,
						"callback_var": `{"x:fid":"1"}`,
					},
				},
			})
		case "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{
					"endpoint":        srv.URL,
					"AccessKeyId":     "ak-test",
					"AccessKeySecret": "sk-secret",
					"SecurityToken":   "sts-token",
				},
			})
		case "/oss/new.mkv":
			gotOSSAuth = r.Header.Get("Authorization")
			gotOSSCB = r.Header.Get("x-oss-callback")
			gotOSSBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u115, err := NewU115Provider(U115Config{BaseURL: srv.URL, AccessToken: "tok"})
	if err != nil {
		t.Fatalf("NewU115Provider: %v", err)
	}
	if ok, err := u115.Move(ctx, "u115", "/downloads/demo.mkv", "/media/电影/renamed.mkv"); err != nil || !ok {
		t.Fatalf("u115 Move = (%v, %v)", ok, err)
	}
	if movedToCID != "200" || renamedTo != "renamed.mkv" {
		t.Fatalf("u115 Move params = cid:%q rename:%q", movedToCID, renamedTo)
	}
	if ok, err := u115.Copy(ctx, "u115", "/downloads/demo.mkv", "/media/电影/copied.mkv"); err != nil || !ok {
		t.Fatalf("u115 Copy = (%v, %v)", ok, err)
	}
	if copiedToPID != "200" || renamedTo != "copied.mkv" {
		t.Fatalf("u115 Copy params = pid:%q rename:%q", copiedToPID, renamedTo)
	}
	if err := u115.Write(ctx, "u115", "/media/电影/new.mkv", strings.NewReader("hello-oss-115"), 13); err != nil {
		t.Fatalf("u115 OSS Write: %v", err)
	}
	if initCalls != 2 || len(gotSignVal) != 40 || !strings.HasPrefix(gotOSSAuth, "OSS ak-test:") || gotOSSCB == "" || string(gotOSSBody) != "hello-oss-115" {
		t.Fatalf("u115 OSS upload mismatch: initCalls=%d signVal=%q auth=%q cb=%q body=%q", initCalls, gotSignVal, gotOSSAuth, gotOSSCB, string(gotOSSBody))
	}
}

func TestU115UploadRefreshesSTSTokenOnSecurityTokenExpired(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var mu sync.Mutex
	var tokenCalls, ossCalls int
	var lastSTSToken string
	var gotBody []byte

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{"file_id": "200", "file_name": "电影", "file_category": "0"},
			})
		case "/open/upload/init":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{
					"status": 1,
					"bucket": "u115-bucket",
					"object": "oss/retry.mkv",
				},
			})
		case "/open/upload/get_token":
			mu.Lock()
			tokenCalls++
			callNum := tokenCalls
			mu.Unlock()
			tok := "sts-expired"
			if callNum >= 2 {
				tok = "sts-fresh"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0,
				"data": map[string]any{
					"endpoint":        srv.URL,
					"AccessKeyId":     "ak-test",
					"AccessKeySecret": "sk-secret",
					"SecurityToken":   tok,
				},
			})
		case "/oss/retry.mkv":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			ossCalls++
			callNum := ossCalls
			lastSTSToken = r.Header.Get("x-oss-security-token")
			gotBody = body
			mu.Unlock()
			if callNum == 1 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<Error><Code>SecurityTokenExpired</Code></Error>`))
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u115, err := NewU115Provider(U115Config{BaseURL: srv.URL, AccessToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if err := u115.Write(ctx, "u115", "/电影/retry.mkv", strings.NewReader("payload-after-refresh"), 21); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	mu.Lock()
	gotTokenCalls, gotOSSCalls, gotToken, bodyStr := tokenCalls, ossCalls, lastSTSToken, string(gotBody)
	mu.Unlock()
	if gotTokenCalls != 2 || gotOSSCalls != 2 {
		t.Fatalf("tokenCalls=%d ossCalls=%d, want 2 each", gotTokenCalls, gotOSSCalls)
	}
	if gotToken != "sts-fresh" || bodyStr != "payload-after-refresh" {
		t.Fatalf("lastSTSToken=%q body=%q", gotToken, bodyStr)
	}
}
