package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

func newTestSiteServiceForCookieCloud(t *testing.T) *siteservice.DefaultService {
	t.Helper()
	return newTestAppSiteService(t, siteservice.Config{})
}

func TestCookieCloudConnectivityTesterUsesSiteService(t *testing.T) {
	t.Parallel()

	loggedIn := `<html><body><a href="/logout">退出</a></body></html>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(loggedIn))
	}))
	t.Cleanup(server.Close)

	tester := &cookieCloudConnectivityTester{siteSvc: newTestSiteServiceForCookieCloud(t)}
	target := cookiecloud.Site{Name: "站点", URL: server.URL}

	success, message, err := tester.Test(t.Context(), target)
	if err != nil || !success || message == "" {
		t.Fatalf("探测成功 = (%t, %q, %v)", success, message, err)
	}

	if ok, msg, err := (&cookieCloudConnectivityTester{}).Test(t.Context(), target); ok || msg == "" || err == nil {
		t.Fatalf("未初始化 = (%t, %q, %v)", ok, msg, err)
	}
}

func TestCookieCloudRSSResolverReadsAdvertisedFeed(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><link rel="alternate" type="application/rss+xml" href="/feed.xml"></head></html>`))
	}))
	t.Cleanup(server.Close)

	resolver := cookieCloudRSSResolver{siteSvc: newTestSiteServiceForCookieCloud(t)}

	feed, reason := resolver.RSSLink(t.Context(), cookiecloud.Site{URL: server.URL}, "")
	if reason != "" {
		t.Fatalf("RSS 解析失败: %q", reason)
	}
	if feed != server.URL+"/feed.xml" {
		t.Fatalf("feed = %q", feed)
	}

	feed, reason = resolver.RSSLink(t.Context(), cookiecloud.Site{URL: "http://127.0.0.1:1/"}, "")
	if feed != "" || reason != "读取站点 RSS 声明失败" {
		t.Fatalf("不可达站点 = (%q, %q)", feed, reason)
	}
}
