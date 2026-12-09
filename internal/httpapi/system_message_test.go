package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

type safeSSERecorder struct {
	mu      sync.Mutex
	header  http.Header
	code    int
	body    strings.Builder
	flushes int
}

func newSafeSSERecorder() *safeSSERecorder {
	return &safeSSERecorder{header: make(http.Header)}
}

func (r *safeSSERecorder) Header() http.Header {
	return r.header
}

func (r *safeSSERecorder) WriteHeader(statusCode int) {
	r.mu.Lock()
	if r.code == 0 {
		r.code = statusCode
	}
	r.mu.Unlock()
}

func (r *safeSSERecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	if r.code == 0 {
		r.code = http.StatusOK
	}
	n, err := r.body.Write(p)
	r.mu.Unlock()
	return n, err
}

func (r *safeSSERecorder) WriteString(s string) (int, error) {
	r.mu.Lock()
	if r.code == 0 {
		r.code = http.StatusOK
	}
	n, err := r.body.WriteString(s)
	r.mu.Unlock()
	return n, err
}

func (r *safeSSERecorder) Flush() {
	r.mu.Lock()
	r.flushes++
	r.mu.Unlock()
}

func (r *safeSSERecorder) BodyString() string {
	r.mu.Lock()
	s := r.body.String()
	r.mu.Unlock()
	return s
}

func TestSystemMessageHubDedupAndOfflineBacklog(t *testing.T) {
	hub := NewSystemMessageHub()
	fixed := time.Date(2026, 12, 9, 19, 40, 0, 0, time.UTC)
	hub.now = func() time.Time { return fixed }

	// 插件消息缺省标题自动补全为「插件通知」。
	if !hub.Put("plugin", "", "自动订阅已命中 3 条规则", nil) {
		t.Fatal("首次 Put 应当入队成功")
	}
	// 60 秒窗口内相同消息被去重。
	if hub.Put("plugin", "", "自动订阅已命中 3 条规则", nil) {
		t.Fatal("60 秒内重复消息应当被去重")
	}
	// 推进超过 60 秒后允许再次推送。
	fixed = fixed.Add(61 * time.Second)
	if !hub.Put("system", "目录监控", "已完成本地目录扫描", nil) {
		t.Fatal("超过 60 秒窗口后应当允许发送")
	}

	deps := Dependencies{SystemMessages: hub}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/message?role=notification", nil).WithContext(ctx)
	rec := newSafeSSERecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		deps.systemMessage(rec, req)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(rec.BodyString(), "\n\n") >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	rawBody := rec.BodyString()
	frames := strings.Split(strings.TrimSpace(rawBody), "\n\n")
	if len(frames) < 2 {
		t.Fatalf("期望至少收到 2 条离线缓冲 SSE 帧，实际 = %q", rawBody)
	}
	var first SystemMessage
	if err := json.Unmarshal([]byte(strings.TrimPrefix(frames[0], "data: ")), &first); err != nil {
		t.Fatalf("解析第一帧 JSON 失败: %v (%s)", err, frames[0])
	}
	if first.Type != "plugin" || first.Title != "插件通知" || first.Text != "自动订阅已命中 3 条规则" {
		t.Fatalf("第一帧内容不符 = %#v", first)
	}
}

func TestSystemMessageSSELiveBroadcastToMultipleSubscribers(t *testing.T) {
	hub := NewSystemMessageHub()
	authSvc := auth.NewService(nil, "jwt-secret-0123456789abcdef", "res-secret-0123456789abcdef", time.Hour)
	resToken, err := authSvc.ResourceToken(auth.User{ID: 1, Username: "admin", SuperUser: true}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	router := NewRouter(Dependencies{
		Auth:           authSvc,
		SystemMessages: hub,
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	openStream := func(role string) (*http.Response, context.CancelFunc) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/system/message?role="+role, nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.AddCookie(&http.Cookie{Name: resourceCookieName, Value: resToken})
		resp, doErr := srv.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		return resp, cancel
	}

	resp1, cancel1 := openStream("notification")
	defer cancel1()
	defer resp1.Body.Close()

	resp2, cancel2 := openStream("system")
	defer cancel2()
	defer resp2.Body.Close()

	reader1 := bufio.NewReader(resp1.Body)
	reader2 := bufio.NewReader(resp2.Body)
	// 读取连接建立后的初始空心跳帧。
	if line, err := reader1.ReadString('\n'); err != nil || !strings.HasPrefix(line, "data:") {
		t.Fatalf("stream1 initial frame = %q err=%v", line, err)
	}
	_, _ = reader1.ReadString('\n')
	if line, err := reader2.ReadString('\n'); err != nil || !strings.HasPrefix(line, "data:") {
		t.Fatalf("stream2 initial frame = %q err=%v", line, err)
	}
	_, _ = reader2.ReadString('\n')

	if !hub.Publish(SystemMessage{
		Type:   "notification",
		MType:  "整理入库",
		Title:  "沙丘2 (2024) 已入库",
		Text:   "共整理 1 个文件",
		Image:  "https://image.tmdb.org/t/p/w500/dune2.jpg",
		Link:   "#/history",
		Action: 1,
	}) {
		t.Fatal("Publish 返回 false")
	}

	for idx, r := range []*bufio.Reader{reader1, reader2} {
		line, readErr := r.ReadString('\n')
		if readErr != nil {
			t.Fatalf("stream%d read live event: %v", idx+1, readErr)
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var msg SystemMessage
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			t.Fatalf("stream%d decode JSON: %v (%s)", idx+1, err, payload)
		}
		if msg.MType != "整理入库" || msg.Title != "沙丘2 (2024) 已入库" || msg.Action != 1 {
			t.Fatalf("stream%d msg = %#v", idx+1, msg)
		}
	}
}
