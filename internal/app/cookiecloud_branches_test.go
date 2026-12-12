package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
)

// TestCookieCloudConnectivityTesterSiteHTTPBranches 覆盖公开站点探测、登录页探测
// 与探测失败时的固定提示。
func TestCookieCloudConnectivityTesterSiteHTTPBranches(t *testing.T) {
	loggedIn := `<html><body><a href="/logout">退出</a></body></html>`
	loginPage := `<html><body><form><input type="text" name="username">` +
		`<input type="password" name="password"></form></body></html>`
	status := http.StatusOK
	body := loggedIn
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	tester := &cookieCloudConnectivityTester{
		siteSvc: newTestSiteServiceForCookieCloud(t),
	}

	// 公开站点：首页 200 即可连通。
	ok, message, err := tester.Test(context.Background(), cookiecloud.Site{
		Name: "Public", URL: server.URL, Public: true,
	})
	if err != nil || !ok || message != "连接成功" {
		t.Fatalf("公开站点探测 = (%v, %q, %v)", ok, message, err)
	}

	// 非公开站点：已登录页面视为连通。
	ok, message, err = tester.Test(context.Background(), cookiecloud.Site{
		Name: "Private", URL: server.URL,
	})
	if err != nil || !ok || message != "连接成功" {
		t.Fatalf("登录页探测 = (%v, %q, %v)", ok, message, err)
	}

	// 非公开站点 + 登录表单：判定 Cookie 失效。
	body = loginPage
	ok, message, err = tester.Test(context.Background(), cookiecloud.Site{
		Name: "Expired", URL: server.URL,
	})
	if ok || message == "" || err == nil {
		t.Fatalf("失效 Cookie 探测 = (%v, %q, %v)", ok, message, err)
	}

	// 公开站点返回 404：判定不可用。
	status = http.StatusNotFound
	body = "not found"
	ok, message, err = tester.Test(context.Background(), cookiecloud.Site{
		Name: "Missing", URL: server.URL, Public: true,
	})
	if ok || message == "" || err == nil {
		t.Fatalf("404 探测 = (%v, %q, %v)", ok, message, err)
	}

	// 非公开站点返回 401：登录页探测认为无法确认登录状态。
	status = http.StatusUnauthorized
	ok, message, err = tester.Test(context.Background(), cookiecloud.Site{
		Name: "Unauthorized", URL: server.URL,
	})
	if ok || message == "" || err == nil {
		t.Fatalf("401 探测 = (%v, %q, %v)", ok, message, err)
	}
}

// TestCookieCloudCacheSiteIconBranches 覆盖缺少站点服务与抓取图标失败两个提前返回。
func TestCookieCloudCacheSiteIconBranches(t *testing.T) {
	if u, b := (&cookieCloudSiteStore{store: &database.Store{}}).fetchIconViaTransport(context.Background(), "", "", "", false); u != "" || b != "" {
		t.Fatalf("缺客户端应返回空图标: (%q, %q)", u, b)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "icon unavailable", http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)
	if u, b := (&cookieCloudSiteStore{siteSvc: newTestSiteServiceForCookieCloud(t)}).
		fetchIconViaTransport(context.Background(), broken.URL, "", "", false); u != "" || b != "" {
		t.Fatalf("抓取失败应返回空图标: (%q, %q)", u, b)
	}

	var nilStore *cookieCloudSiteStore
	nilStore.fetchIconViaTransport(context.Background(), "", "", "", false)
	nilStore.markDirty()
}

// TestCookieCloudConnectivityTesterRejectsUnsafeInput 覆盖 cookie 带换行时的失败。
func TestCookieCloudConnectivityTesterRejectsUnsafeInput(t *testing.T) {
	tester := &cookieCloudConnectivityTester{
		siteSvc: newTestSiteServiceForCookieCloud(t),
	}
	ok, message, err := tester.Test(context.Background(), cookiecloud.Site{
		URL: "http://127.0.0.1:1", Public: true, Cookie: "a\r\nb",
	})
	if ok || message == "" || err == nil {
		t.Fatalf("非法 cookie 探测 = (%v, %q, %v)", ok, message, err)
	}
}
