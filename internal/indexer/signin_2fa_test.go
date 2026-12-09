package indexer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNexusPHPAndDeclarativeSignInWith2FACode(t *testing.T) {
	t.Parallel()

	var gotUser, gotPass, gotTwoStep, gotCustomOTP string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotUser = r.FormValue("username")
		gotPass = r.FormValue("password")
		gotTwoStep = r.FormValue("two_step_code")
		gotCustomOTP = r.FormValue("otp_code")

		switch r.URL.Path {
		case "/takelogin.php":
			if gotUser == "alice" && gotPass == "s3cr3t" && gotTwoStep == "123456" {
				http.SetCookie(w, &http.Cookie{Name: "c_secure_uid", Value: "MTIz", Path: "/"})
				http.SetCookie(w, &http.Cookie{Name: "c_secure_pass", Value: "YWJj", Path: "/"})
				http.SetCookie(w, &http.Cookie{Name: "c_lang_folder", Value: "deleted", Path: "/"})
				w.Header().Set("Location", "/index.php")
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("2FA code invalid"))
		case "/auth/login":
			if gotCustomOTP == "998877" {
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "decl-2fa-ok", Path: "/"})
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	client := newIndexerHTTPClient(t, 2)

	// 1. NexusPHPAdapter 原生支持 /takelogin.php + two_step_code 两步验证并过滤 deleted Cookie
	nexus, err := NewNexusPHPAdapter(client, 1, "TestNexus", srv.URL, map[string]any{
		"cookie": "__mp_signin_bootstrap__=1",
	})
	if err != nil {
		t.Fatalf("NewNexusPHPAdapter: %v", err)
	}
	cookie, err := nexus.SignInWithCode(context.Background(), "alice", "s3cr3t", "123456")
	if err != nil {
		t.Fatalf("NexusPHP SignInWithCode error: %v", err)
	}
	if !strings.Contains(cookie, "c_secure_uid=MTIz") || !strings.Contains(cookie, "c_secure_pass=YWJj") || strings.Contains(cookie, "deleted") {
		t.Fatalf("unexpected NexusPHP cookie = %q", cookie)
	}

	// 2. DeclarativeAdapter 支持自定义 signin_code_field
	decl, err := NewDeclarativeAdapter(client, Definition{
		ID:             2,
		Name:           "Custom2FA",
		BaseURL:        srv.URL,
		Format:         "html",
		SearchPath:     "/torrents",
		SigninPath:     "/auth/login",
		SigninCodeKey:  "otp_code",
		ResultSelector: "table tr",
	})
	if err != nil {
		t.Fatalf("NewDeclarativeAdapter: %v", err)
	}
	declCookie, err := decl.SignInWithCode(context.Background(), "bob", "pw", "998877")
	if err != nil || declCookie != "sid=decl-2fa-ok" {
		t.Fatalf("Declarative SignInWithCode = (%q, %v)", declCookie, err)
	}
}
