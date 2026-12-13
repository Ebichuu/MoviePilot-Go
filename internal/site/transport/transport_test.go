package transport

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

func TestTransportNeedLoginPausesImmediatelyAndRecoversHalfOpen(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var calls atomic.Int32
	tr, err := New(4, 5*time.Second, 1<<20,
		WithClock(clock),
		WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (RawResponse, error) {
			n := calls.Add(1)
			if n == 1 {
				return RawResponse{
					StatusCode: http.StatusOK,
					FinalURL:   "https://example.org/login.php",
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body:       []byte(`<form action="takelogin.php"><input type="password"/></form>`),
				}, nil
			}
			return RawResponse{
				StatusCode: http.StatusOK,
				FinalURL:   endpoint,
				Headers:    http.Header{"Content-Type": []string{"text/html"}},
				Body:       []byte(`<html><body>torrents ok</body></html>`),
			}, nil
		}),
	)
	if err != nil {
		t.Fatalf("New transport failed: %v", err)
	}

	// 第一次请求命中登录页 -> StatusNeedLogin 且立即暂停。
	resp1 := tr.Do(context.Background(), Request{
		SiteID:  23,
		BaseURL: "https://example.org/",
		Cookie:  "uid=1; pass=secret123",
	})
	if resp1.Status != site.StatusNeedLogin {
		t.Fatalf("expected StatusNeedLogin, got %s", resp1.Status)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call, got %d", calls.Load())
	}

	// 冷却期内直接返回 StatusPaused，不再发网络请求。
	resp2 := tr.Do(context.Background(), Request{
		SiteID:  23,
		BaseURL: "https://example.org/",
		Cookie:  "uid=1; pass=secret123",
	})
	if resp2.Status != site.StatusPaused {
		t.Fatalf("expected StatusPaused, got %s", resp2.Status)
	}
	if calls.Load() != 1 {
		t.Fatalf("paused site should not trigger rawDo, calls=%d", calls.Load())
	}

	// 推进时钟越过冷却期 -> 放行 1 个半开探测请求，成功后恢复。
	advance(DefaultLoginCooldown + time.Second)
	resp3 := tr.Do(context.Background(), Request{
		SiteID:  23,
		BaseURL: "https://example.org/",
		Cookie:  "uid=1; pass=newcookie",
	})
	if resp3.Status != site.StatusOK {
		t.Fatalf("expected StatusOK after cooldown recovery, got %s (%s)", resp3.Status, resp3.Message)
	}
	if state := tr.SiteState(23); state.Status != site.StatusOK {
		t.Fatalf("expected recovered site state OK, got %+v", state)
	}
}

func TestTransportSameSiteSerialExecution(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	tr, err := New(4, 5*time.Second, 1<<20, WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (RawResponse, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)
		return RawResponse{StatusCode: http.StatusOK, FinalURL: endpoint, Body: []byte("ok")}, nil
	}))
	if err != nil {
		t.Fatalf("New transport failed: %v", err)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := tr.Do(context.Background(), Request{SiteID: 5, BaseURL: "https://springsunday.net/"})
			if resp.Status != site.StatusOK {
				t.Errorf("unexpected status: %s", resp.Status)
			}
		}()
	}
	wg.Wait()
	if maxInFlight.Load() != 1 {
		t.Fatalf("same site must execute serially (max 1), got %d", maxInFlight.Load())
	}
}

func TestTransportClassifiesCloudflareRateLimitAndRedactsSecrets(t *testing.T) {
	tr, err := New(2, 5*time.Second, 1<<20, WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (RawResponse, error) {
		switch endpoint {
		case "https://cf.example.org/":
			return RawResponse{
				StatusCode: http.StatusForbidden,
				FinalURL:   endpoint,
				Headers:    http.Header{"Cf-Mitigated": []string{"challenge"}},
				Body:       []byte("Just a moment... __cf_chl"),
			}, nil
		case "https://rl.example.org/":
			return RawResponse{
				StatusCode: http.StatusTooManyRequests,
				FinalURL:   endpoint,
				Body:       []byte("too many requests"),
			}, nil
		default:
			return RawResponse{}, errors.New("dial error with passkey=SUPERSECRET999 and api=MYAPIKEY888")
		}
	}))
	if err != nil {
		t.Fatalf("New transport failed: %v", err)
	}

	cfResp := tr.Do(context.Background(), Request{SiteID: 10, BaseURL: "https://cf.example.org/"})
	if cfResp.Status != site.StatusCloudflare {
		t.Fatalf("expected StatusCloudflare, got %s", cfResp.Status)
	}

	rlResp := tr.Do(context.Background(), Request{SiteID: 11, BaseURL: "https://rl.example.org/"})
	if rlResp.Status != site.StatusRateLimited {
		t.Fatalf("expected StatusRateLimited, got %s", rlResp.Status)
	}

	errResp := tr.Do(context.Background(), Request{
		SiteID:  12,
		BaseURL: "https://err.example.org/",
		APIKey:  "MYAPIKEY888",
	})
	if errResp.Status != site.StatusNetworkError {
		t.Fatalf("expected StatusNetworkError, got %s", errResp.Status)
	}
	if got := errResp.Message; got == "" || containsAny(got, "SUPERSECRET999", "MYAPIKEY888") {
		t.Fatalf("secret leaked in transport error message: %q", got)
	}

	// 从未探测过的站点返回 StatusUnknown（未验证），不误报 StatusOK
	if st := tr.SiteState(99); st.Status != site.StatusUnknown || st.Status.Label() != "未验证" {
		t.Fatalf("unprobed site should report StatusUnknown (未验证), got %+v", st)
	}

	// 验证 StatusEmpty 不触发暂停，且标记为已探测成功
	tr.RecordOutcome(99, site.StatusEmpty, "")
	if st := tr.SiteState(99); st.Status != site.StatusOK {
		t.Fatalf("StatusEmpty should not mark site failed/paused, got %+v", st)
	}

	// ResetSiteState 后重新回到未验证状态
	tr.ResetSiteState(99)
	if st := tr.SiteState(99); st.Status != site.StatusUnknown {
		t.Fatalf("reset site should return StatusUnknown, got %+v", st)
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && indexOf(s, sub) >= 0 {
			return true
		}
	}
	return false
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
