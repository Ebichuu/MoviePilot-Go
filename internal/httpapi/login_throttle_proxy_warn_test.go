package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWarnUntrustedForwardedProxyLogsOnceOnlyForInternalProxy(t *testing.T) {
	t.Parallel()

	t.Run("private peer with X-Forwarded-For and empty TrustedProxies logs once", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		handler := captureDirectRemoteAddr(
			warnUntrustedForwardedProxy(nil, logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})),
		)

		for range 3 {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
			req.RemoteAddr = "172.18.0.2:41234"
			req.Header.Set("X-Forwarded-For", "203.0.113.10")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200", rec.Code)
			}
		}

		out := buf.String()
		if count := strings.Count(out, "level=WARN"); count != 1 {
			t.Fatalf("warning count=%d, want 1; log=%s", count, out)
		}
		if !strings.Contains(out, "MOVIEPILOT_TRUSTED_PROXIES") || !strings.Contains(out, "peer_ip=172.18.0.2") {
			t.Fatalf("expected MOVIEPILOT_TRUSTED_PROXIES and peer_ip in log, got: %s", out)
		}
	})

	t.Run("configured TrustedProxies produces no warning", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		handler := captureDirectRemoteAddr(
			warnUntrustedForwardedProxy([]string{"127.0.0.1", "172.16.0.0/12"}, logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})),
		)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
		req.RemoteAddr = "172.18.0.2:41234"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		handler.ServeHTTP(httptest.NewRecorder(), req)

		if buf.Len() != 0 {
			t.Fatalf("expected no warning when TrustedProxies configured, got: %s", buf.String())
		}
	})

	t.Run("public proxy peer with X-Forwarded-For and empty TrustedProxies also logs once", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		handler := captureDirectRemoteAddr(
			warnUntrustedForwardedProxy(nil, logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})),
		)

		for range 2 {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", nil)
			req.RemoteAddr = "198.51.100.25:55555"
			req.Header.Set("X-Forwarded-For", "203.0.113.10")
			handler.ServeHTTP(httptest.NewRecorder(), req)
		}

		out := buf.String()
		if count := strings.Count(out, "level=WARN"); count != 1 {
			t.Fatalf("warning count=%d, want 1; log=%s", count, out)
		}
		if !strings.Contains(out, "MOVIEPILOT_TRUSTED_PROXIES") || !strings.Contains(out, "peer_ip=198.51.100.25") {
			t.Fatalf("expected MOVIEPILOT_TRUSTED_PROXIES and peer_ip in log, got: %s", out)
		}
	})

	t.Run("private peer without forwarded headers produces no warning", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		handler := captureDirectRemoteAddr(
			warnUntrustedForwardedProxy(nil, logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})),
		)

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = "127.0.0.1:50000"
		handler.ServeHTTP(httptest.NewRecorder(), req)

		if buf.Len() != 0 {
			t.Fatalf("expected no warning without forwarded headers, got: %s", buf.String())
		}
	})
}
