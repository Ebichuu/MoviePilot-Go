package siteflow

import (
	"context"
	"errors"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

type fakeCookieStore struct {
	site    database.Site
	updated database.Site
	updates int
}

func (f *fakeCookieStore) RuntimeSiteByID(context.Context, int) (database.Site, error) {
	return f.site, nil
}

func (f *fakeCookieStore) UpdateSite(_ context.Context, record database.Site) error {
	f.updated = record
	f.updates++
	return nil
}

type fakeCookieRenewer struct {
	gotSiteID int
	gotCred   site.Credentials
	cookie    string
	err       error
}

func (f *fakeCookieRenewer) RenewCookie(_ context.Context, siteID int, cred site.Credentials) (string, error) {
	f.gotSiteID = siteID
	f.gotCred = cred
	return f.cookie, f.err
}

func TestCookieUpdaterPersistsSignInCookie(t *testing.T) {
	t.Parallel()

	store := &fakeCookieStore{site: database.Site{ID: 75, Name: "Zmpt", URL: "https://zmpt.cc"}}
	renewer := &fakeCookieRenewer{cookie: "c_secure_uid=NzM; c_secure_pass=abc123"}
	updater := NewCookieUpdater(store, renewer)

	success, message, err := updater.UpdateSiteCookie(t.Context(), 75, "user", "pass", "")
	if err != nil {
		t.Fatalf("UpdateSiteCookie() error = %v", err)
	}
	if !success || message != "站点 Cookie 更新成功" {
		t.Fatalf("UpdateSiteCookie() = (%t, %q), want success", success, message)
	}
	if store.updates != 1 {
		t.Fatalf("UpdateSite 调用次数 = %d, want 1", store.updates)
	}
	if got := store.updated.Config["cookie"]; got != "c_secure_uid=NzM; c_secure_pass=abc123" {
		t.Fatalf("持久化 Cookie = %v", got)
	}
}

func TestCookieUpdaterReportsSignInFailure(t *testing.T) {
	t.Parallel()

	store := &fakeCookieStore{site: database.Site{ID: 75, Name: "Zmpt"}}
	renewer := &fakeCookieRenewer{err: errors.New("站点未返回登录 Cookie")}
	updater := NewCookieUpdater(store, renewer)

	success, message, err := updater.UpdateSiteCookie(t.Context(), 75, "user", "pass", "")
	if err != nil {
		t.Fatalf("UpdateSiteCookie() error = %v", err)
	}
	if success || message != "站点未返回登录 Cookie" {
		t.Fatalf("UpdateSiteCookie() = (%t, %q), want failure message", success, message)
	}
	if store.updates != 0 {
		t.Fatalf("失败时不应写库，调用次数 = %d", store.updates)
	}
}

func TestCookieUpdaterPasses2FACode(t *testing.T) {
	t.Parallel()

	renewer := &fakeCookieRenewer{cookie: "c_secure_uid=99; c_secure_pass=ok2fa"}
	store := &fakeCookieStore{site: database.Site{
		ID:     5,
		Name:   "NexusSite",
		URL:    "https://springsunday.net",
		Config: map[string]any{},
	}}
	updater := NewCookieUpdater(store, renewer)

	success, message, err := updater.UpdateSiteCookie(t.Context(), 5, "alice", "secret", "654321")
	if err != nil {
		t.Fatalf("UpdateSiteCookie() error = %v", err)
	}
	if !success || message != "站点 Cookie 更新成功" {
		t.Fatalf("UpdateSiteCookie() = (%t, %q)", success, message)
	}
	if renewer.gotCred.TwoFA != "654321" || renewer.gotSiteID != 5 {
		t.Fatalf("got siteID=%d cred=%+v", renewer.gotSiteID, renewer.gotCred)
	}
}
