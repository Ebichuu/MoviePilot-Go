package indexer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPClientSignInSiteAttendanceAndExpiredCookie(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/attendance.php":
			switch r.Header.Get("Cookie") {
			case "c_secure_uid=ok":
				_, _ = w.Write([]byte(`<html><body>签到成功，这是您的第 5 次签到，获得魔力值 20</body></html>`))
			case "c_secure_uid=dup":
				_, _ = w.Write([]byte(`<html><body>您今日已经签到过了</body></html>`))
			default:
				_, _ = w.Write([]byte(`<html><body><form action="takelogin.php">请先登录</form></body></html>`))
			}
		case "/signin.php":
			_, _ = w.Write([]byte(`<html><body>打卡成功</body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewHTTPClient(2, 5*time.Second, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	client.SetAllowPrivateHosts(true)

	out, err := client.SignInSite(context.Background(), SiteSignInRequest{
		URL:     srv.URL,
		Adapter: "nexusphp",
		Cookie:  "c_secure_uid=ok",
	})
	if err != nil || !out.Signed || out.AlreadySigned {
		t.Fatalf("first signin = (%+v, %v), want signed=true already=false", out, err)
	}

	dupOut, err := client.SignInSite(context.Background(), SiteSignInRequest{
		URL:     srv.URL,
		Adapter: "nexusphp",
		Cookie:  "c_secure_uid=dup",
	})
	if err != nil || !dupOut.Signed || !dupOut.AlreadySigned {
		t.Fatalf("dup signin = (%+v, %v), want signed=true already=true", dupOut, err)
	}

	_, err = client.SignInSite(context.Background(), SiteSignInRequest{
		URL:     srv.URL,
		Adapter: "nexusphp",
		Cookie:  "c_secure_uid=expired",
	})
	if !errors.Is(err, ErrSiteCookieExpired) {
		t.Fatalf("expired signin err = %v, want ErrSiteCookieExpired", err)
	}

	hdOut, err := client.SignInSite(context.Background(), SiteSignInRequest{
		URL:     srv.URL,
		Adapter: "haidan",
		Cookie:  "c_secure_uid=ok",
	})
	if err != nil || !hdOut.Signed {
		t.Fatalf("haidan signin = (%+v, %v), want signed=true", hdOut, err)
	}
}

func TestBuiltinSiteCatalogLookupAndMirrors(t *testing.T) {
	catalog := BuiltinSiteCatalog()
	if len(catalog) < 50 {
		t.Fatalf("len(BuiltinSiteCatalog()) = %d, want >= 50", len(catalog))
	}
	dir := NewSiteDirectory(catalog)
	for _, tc := range []struct {
		domain      string
		wantAdapter string
	}{
		{"kp.m-team.cc", "mtorrent"},
		{"m-team.cc", "mtorrent"},
		{"rousi.pro", "rousi"},
		{"audiences.me", "nexusphp"},
		{"hhanclub.top", "nexusphp"},
		{"nyaa.si", "rss"},
	} {
		entry, ok := dir.Lookup(tc.domain)
		if !ok {
			t.Fatalf("expected built-in catalog lookup for %q to succeed", tc.domain)
		}
		if entry.Adapter != tc.wantAdapter {
			t.Fatalf("domain %q adapter = %q, want %q", tc.domain, entry.Adapter, tc.wantAdapter)
		}
	}
}
