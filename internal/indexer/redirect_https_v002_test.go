package indexer

import (
	"net/http"
	"net/url"
	"testing"
)

func TestSameHostRedirectPreservesCookieOnSafeHTTPSUpgrade(t *testing.T) {
	t.Parallel()

	allowCases := [][2]string{
		{"http://hdwing.org/", "https://hdwing.org/"},
		{"http://hdwing.org:80/", "https://hdwing.org:443/index.php"},
		{"http://HDWING.org/index.php", "https://hdwing.org/"},
		{"http://hdwing.org/", "http://hdwing.org/index.php"},
		{"https://hdwing.org/", "https://hdwing.org/index.php"},
		{"http://hdwing.org/", "https://www.hdwing.org/"},
		{"https://hdwing.org/", "https://www.hdwing.org/torrents.php"},
		{"https://www.hdwing.org/", "https://hdwing.org/torrents.php"},
	}
	for _, tc := range allowCases {
		prev, err := http.NewRequest(http.MethodGet, tc[0], nil)
		if err != nil {
			t.Fatal(err)
		}
		prev.Header.Set("Cookie", "uid=1; pass=secret")
		prev.Header.Set("Authorization", "Bearer test")
		prev.Header.Set("Referer", tc[0])

		next, err := http.NewRequest(http.MethodGet, tc[1], nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := sameHostRedirect(next, []*http.Request{prev}); err != nil {
			t.Fatalf("%s -> %s unexpectedly rejected: %v", tc[0], tc[1], err)
		}
		if isSafeHTTPSUpgrade(prev.URL, next.URL) {
			if got := next.Header.Get("Cookie"); got != "uid=1; pass=secret" {
				t.Fatalf("%s -> %s dropped Cookie: got %q", tc[0], tc[1], got)
			}
			if got := next.Header.Get("Authorization"); got != "Bearer test" {
				t.Fatalf("%s -> %s dropped Authorization: got %q", tc[0], tc[1], got)
			}
		}
	}

	rejectCases := [][2]string{
		{"http://hdwing.org/", "https://other.test/"},
		{"http://hdwing.org/", "https://sub.hdwing.org/"},
		{"https://hdwing.org/", "https://sub.hdwing.org/"},
		{"http://hdwing.org:8080/", "https://hdwing.org/"},
		{"http://hdwing.org/", "https://hdwing.org:8443/"},
		{"http://hdwing.org:443/", "https://hdwing.org/"},
		{"http://hdwing.org/", "https://hdwing.org:80/"},
		{"https://hdwing.org/", "http://hdwing.org/"},
		{"https://hdwing.org/", "https://hdwing.org:8443/"},
	}
	for _, tc := range rejectCases {
		prev, _ := http.NewRequest(http.MethodGet, tc[0], nil)
		next, _ := http.NewRequest(http.MethodGet, tc[1], nil)
		if err := sameHostRedirect(next, []*http.Request{prev}); err == nil {
			t.Errorf("%s -> %s should be rejected, got nil", tc[0], tc[1])
		}
	}

	base, _ := url.Parse("http://hdwing.org/index.php")
	if resolved, err := resolveSiteURL(base, "https://hdwing.org/rss.php"); err != nil || resolved != "https://hdwing.org/rss.php" {
		t.Fatalf("resolveSiteURL safe upgrade got (%q, %v)", resolved, err)
	}
}
