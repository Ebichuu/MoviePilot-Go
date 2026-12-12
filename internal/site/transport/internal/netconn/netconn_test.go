package netconn

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"testing"
)

func TestOrderDialIPAddrsAlternatesV6AndV4(t *testing.T) {
	addrs := []net.IPAddr{
		{IP: net.ParseIP("2001:db8::1")},
		{IP: net.ParseIP("2001:db8::2")},
		{IP: net.ParseIP("93.184.216.34")},
	}
	ordered := OrderDialIPAddrs(addrs)
	if len(ordered) != 3 {
		t.Fatalf("expected 3 addrs, got %d", len(ordered))
	}
	if ordered[0].IP.String() != "2001:db8::1" || ordered[1].IP.String() != "93.184.216.34" || ordered[2].IP.String() != "2001:db8::2" {
		t.Fatalf("unexpected alternating order: %v", ordered)
	}
}

func TestDialResolvedIPAddrsBlocksPrivateAndFallsBack(t *testing.T) {
	_, err := DialResolvedIPAddrs(
		context.Background(), "tcp", "443",
		[]net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("127.0.0.1")}},
		false,
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			t.Fatal("dial should not be called when any IP is private")
			return nil, nil
		},
	)
	if err == nil {
		t.Fatal("expected private IP to be blocked")
	}

	var tried []string
	_, err = DialResolvedIPAddrs(
		context.Background(), "tcp", "443",
		[]net.IPAddr{{IP: net.ParseIP("2001:db8::1")}, {IP: net.ParseIP("93.184.216.34")}},
		false,
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			tried = append(tried, addr)
			if len(tried) == 1 {
				return nil, errors.New("ipv6 unreachable")
			}
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	)
	if err != nil {
		t.Fatalf("expected IPv4 fallback to succeed, got %v", err)
	}
	if len(tried) != 2 {
		t.Fatalf("expected 2 dial attempts, got %v", tried)
	}
}

func TestSameHostRedirectAllowsApexWWWAndHTTPSUpgrade(t *testing.T) {
	u1, _ := url.Parse("http://example.org/torrents.php")
	u2, _ := url.Parse("https://www.example.org/torrents.php")
	prevReq := &http.Request{URL: u1, Header: http.Header{"Cookie": []string{"a=1"}}}
	nextReq := &http.Request{URL: u2, Header: make(http.Header)}
	if err := SameHostRedirect(nextReq, []*http.Request{prevReq}); err != nil {
		t.Fatalf("expected apex->www HTTPS upgrade allowed, got %v", err)
	}
	if nextReq.Header.Get("Cookie") != "a=1" {
		t.Fatalf("expected Cookie preserved on safe redirect, got %q", nextReq.Header.Get("Cookie"))
	}

	u3, _ := url.Parse("https://evil.com/torrents.php")
	crossReq := &http.Request{URL: u3, Header: make(http.Header)}
	if err := SameHostRedirect(crossReq, []*http.Request{prevReq}); err == nil {
		t.Fatal("expected cross-host redirect to be rejected")
	}
}
