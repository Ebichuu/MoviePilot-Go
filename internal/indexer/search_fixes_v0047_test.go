package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestCoordinatorSearchReturnsAllSitesFailedAndAllowsPartialSuccess(t *testing.T) {
	coord, err := NewCoordinator(2)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	_, err = coord.Search(context.Background(), []Adapter{
		errorAdapter{name: "SiteA", err: errors.New("Cookie 已失效")},
		errorAdapter{name: "SiteB", err: errors.New("HTTP 403")},
	}, Query{Keyword: "Dune"}, nil)
	if !errors.Is(err, ErrAllSitesFailed) {
		t.Fatalf("all-failed err = %v, want ErrAllSitesFailed", err)
	}
	if !strings.Contains(err.Error(), "SiteA: Cookie 已失效") || !strings.Contains(err.Error(), "SiteB: HTTP 403") {
		t.Fatalf("all-failed err missing site details: %v", err)
	}

	resources, err := coord.Search(context.Background(), []Adapter{
		errorAdapter{name: "SiteFail", err: errors.New("timeout")},
		staticAdapter{name: "SiteOK", resources: []Resource{{Title: "Dune.2024", DownloadURL: "/dl/1"}}},
	}, Query{Keyword: "Dune"}, nil)
	if err != nil || len(resources) != 1 || resources[0].Site != "SiteOK" {
		t.Fatalf("partial success got (%+v, %v)", resources, err)
	}
}

func TestSanitizeHTTPRequestErrorPreservesCauseWithoutLeakingURLSecrets(t *testing.T) {
	t.Parallel()

	rawErr := &url.Error{
		Op:  "Get",
		URL: "https://pt.example.com/api?apikey=super-secret-key&passkey=pk123",
		Err: errors.New("dial tcp 1.2.3.4:443: connect: connection refused"),
	}
	got := sanitizeHTTPRequestError("站点 HTTP 请求失败", rawErr)
	if got == nil {
		t.Fatal("expected non-nil error")
	}
	if !strings.Contains(got.Error(), "connection refused") {
		t.Fatalf("underlying error lost: %v", got)
	}
	if strings.Contains(got.Error(), "super-secret-key") || strings.Contains(got.Error(), "pk123") {
		t.Fatalf("secret leaked in error: %v", got)
	}
}

func TestMTorrentDefaultAPIDomainAndCategoriesWithoutMode(t *testing.T) {
	t.Parallel()

	client, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	client.SetAllowPrivateHosts(true)

	cases := map[string]string{
		"https://kp.m-team.cc":     "https://api.m-team.cc",
		"https://xp.m-team.io/":    "https://api.m-team.io",
		"https://pt.m-team.cc":     "https://api.m-team.cc",
		"https://api.m-team.cc":    "https://api.m-team.cc",
		"https://m-team.cc":        "https://api.m-team.cc",
		"https://www.colapt.com/":  "https://api.colapt.com",
		"https://sub.site.co.uk/":  "https://api.site.co.uk",
	}
	for rawBase, wantAPI := range cases {
		adapter, err := NewMTorrentAdapter(client, 1, "M-Team", rawBase, map[string]any{"apikey": "k"})
		if err != nil {
			t.Fatalf("NewMTorrentAdapter(%q) error = %v", rawBase, err)
		}
		if adapter.api.String() != wantAPI {
			t.Errorf("deriveMTorrentAPIURL(%q) = %q, want %q", rawBase, adapter.api.String(), wantAPI)
		}
	}

	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"0","data":{"data":[{"id":"99","name":"Dune.2024","category":"419","size":"1024","status":{"seeders":"5"}}]}}`))
	}))
	defer srv.Close()

	adapter, err := NewMTorrentAdapter(client, 1, "M-Team", "https://kp.m-team.cc", map[string]any{
		"apikey":  "k",
		"api_url": srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := adapter.Search(context.Background(), Query{Keyword: "Dune", Categories: []string{"419"}, Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("Search() = (%+v, %v)", items, err)
	}
	if _, hasMode := gotPayload["mode"]; hasMode {
		t.Fatalf("mTorrent payload must not inject mode field: %#v", gotPayload)
	}
	cats, _ := gotPayload["categories"].([]any)
	if len(cats) != 1 || cats[0] != "419" {
		t.Fatalf("categories = %#v, want [419]", gotPayload["categories"])
	}
	if items[0].Category != "电影" || items[0].CategoryID != "419" {
		t.Fatalf("item category = (%q, %q), want (电影, 419)", items[0].Category, items[0].CategoryID)
	}
}

func TestCoordinatorInjectsProxyContextForAllProxyEnabledAdapters(t *testing.T) {
	proxyHits := 0
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/api/v1/torrents"):
			_, _ = w.Write([]byte(`{"code":"0","data":{"torrents":[{"id":1,"title":"Rousi.Movie","category":"movie","size":1024}]}}`))
		case strings.Contains(r.URL.Path, "/openApi/torrent/fetchOpenTorrentList.json"):
			_, _ = w.Write([]byte(`{"success":true,"data":[{"id":2,"showName":"Yema.Movie","categoryId":4,"fileSize":1024}]}`))
		case strings.Contains(r.URL.Path, "/api/v1/torrent/search"):
			_, _ = w.Write([]byte(`{"data":[{"id":3,"name":"Dolby.Movie","downhash":"abc","category":401,"size":1024}]}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"id":4,"title":"Sunny.Movie","media_type":"movie","size":1024}]}}`))
		}
	}))
	defer proxySrv.Close()

	client, err := NewHTTPClient(4, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetProxy(proxySrv.URL); err != nil {
		t.Fatal(err)
	}

	rousi, err := NewAdapterFromConfig(client, 1, "Rousi", "http://rousi.invalid", "rousi", map[string]any{"apikey": "k", "proxy": 1})
	if err != nil {
		t.Fatal(err)
	}
	yema, err := NewAdapterFromConfig(client, 2, "Yema", "http://yema.invalid", "yema", map[string]any{"apikey": "k", "proxy": true})
	if err != nil {
		t.Fatal(err)
	}
	dolby, err := NewAdapterFromConfig(client, 3, "HDDolby", "http://dolby.invalid", "hddolby", map[string]any{"apikey": "k", "cookie": "c=1", "proxy": "1"})
	if err != nil {
		t.Fatal(err)
	}
	sunny, err := NewAdapterFromConfig(client, 4, "Sunny", "http://sunny.invalid", "sunnypt", map[string]any{"apikey": "k", "api_url": "http://api.sunny.invalid/api/v1/mp", "proxy": 1})
	if err != nil {
		t.Fatal(err)
	}

	coord, err := NewCoordinator(4)
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	items, err := coord.Search(context.Background(), []Adapter{rousi, yema, dolby, sunny}, Query{Keyword: "Movie"}, nil)
	if err != nil {
		t.Fatalf("proxied Coordinator.Search() error = %v", err)
	}
	if len(items) != 4 || proxyHits != 4 {
		t.Fatalf("items=%d proxyHits=%d, want 4/4", len(items), proxyHits)
	}
}

func TestBuiltinCatalogRemovesNonNexusPHPAndConfiguresPublicRSS(t *testing.T) {
	t.Parallel()

	dir := NewSiteDirectory(BuiltinSiteCatalog())
	for _, removed := range []string{
		"iptorrents.com", "filelist.io", "redacted.sh", "orpheus.network",
		"blutopia.cc", "aither.cc", "privatehd.to", "avistaz.to", "cinemaz.to",
		"eztvx.to", "yts.mx", "1337x.to",
	} {
		if entry, found := dir.Lookup(removed); found {
			t.Errorf("removed/unsupported domain %q should not be in BuiltinSiteCatalog, got %+v", removed, entry)
		}
	}

	client, err := NewHTTPClient(1, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		domain         string
		wantSearchSub  string
		wantBrowseSub  string
		forbidSub      string
	}{
		{"nyaa.si", "page=rss", "page=rss", "page=0"},
		{"mikanani.me", "/RSS/Search?searchstr=Frieren", "/RSS/Classic", "page=0"},
		{"share.dmhy.org", "/topics/rss/rss.xml?keyword=Frieren", "/topics/rss/rss.xml", "page=0"},
	} {
		entry, found := dir.Lookup(tc.domain)
		if !found || entry.Adapter != "rss" {
			t.Fatalf("Lookup(%q) = (%+v, %v), want rss entry", tc.domain, entry, found)
		}
		adapterAny, err := NewAdapterFromConfig(client, 10, entry.Name, "https://"+entry.Domain, entry.Adapter, entry.Config)
		if err != nil {
			t.Fatalf("NewAdapterFromConfig(%q) error = %v", tc.domain, err)
		}
		rssAdapter, ok := adapterAny.(*declarativeRSSAdapter)
		if !ok {
			t.Fatalf("%q adapter type = %T, want *declarativeRSSAdapter", tc.domain, adapterAny)
		}
		searchURL, err := rssAdapter.endpoint(Query{Keyword: "Frieren", Page: 0, Limit: 20})
		if err != nil {
			t.Fatalf("%q search endpoint error = %v", tc.domain, err)
		}
		if !strings.Contains(searchURL, tc.wantSearchSub) || strings.Contains(searchURL, tc.forbidSub) {
			t.Errorf("%q search URL = %q, want %q and forbid %q", tc.domain, searchURL, tc.wantSearchSub, tc.forbidSub)
		}
		browseURL, err := rssAdapter.endpoint(Query{Keyword: "", Page: 0, Limit: 20})
		if err != nil {
			t.Fatalf("%q browse endpoint error = %v", tc.domain, err)
		}
		if !strings.Contains(browseURL, tc.wantBrowseSub) {
			t.Errorf("%q browse URL = %q, want %q", tc.domain, browseURL, tc.wantBrowseSub)
		}
	}
}

func TestDialResolvedIPAddrsFallsBackFromIPv6ToIPv4AndHintsAllowPrivate(t *testing.T) {
	t.Parallel()

	// 1. IPv6 failure falls back to IPv4 immediately.
	var tried []string
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	addrs := []net.IPAddr{
		{IP: net.ParseIP("2606:4700:4700::1111")},
		{IP: net.ParseIP("2606:4700:4700::1001")},
		{IP: net.ParseIP("1.1.1.1")},
	}
	conn, err := dialResolvedIPAddrs(context.Background(), "tcp", "443", addrs, false, func(_ context.Context, _, addr string) (net.Conn, error) {
		tried = append(tried, addr)
		if strings.HasPrefix(addr, "[2606:") {
			return nil, errors.New("network is unreachable")
		}
		return clientConn, nil
	})
	if err != nil || conn == nil {
		t.Fatalf("expected IPv4 fallback success, got (%v, %v)", conn, err)
	}
	if len(tried) != 2 || tried[1] != "1.1.1.1:443" {
		t.Fatalf("dial order = %v, want IPv6 then immediate IPv4 fallback", tried)
	}

	// 2. Fake-IP / CGNAT / private IP is still rejected on every address with ALLOW_PRIVATE_SITE_HOSTS hint.
	fakeIPAddrs := []net.IPAddr{
		{IP: net.ParseIP("1.1.1.1")},
		{IP: net.ParseIP("198.18.0.1")},
	}
	_, err = dialResolvedIPAddrs(context.Background(), "tcp", "443", fakeIPAddrs, false, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("dial should not run when any resolved address is blocked")
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "ALLOW_PRIVATE_SITE_HOSTS") {
		t.Fatalf("blocked IP err = %v, want ALLOW_PRIVATE_SITE_HOSTS guidance", err)
	}
}

func TestNexusPHPParseSkipsPosterLinkAndPicksTitledDetailLink(t *testing.T) {
	t.Parallel()

	const htmlWithPoster = `<!doctype html><html><body>
<table class="torrents">
  <tr><th>类型</th><th>标题</th><th>评论</th><th>时间</th><th>大小</th><th>做种</th><th>下载</th><th>完成</th></tr>
  <tr>
    <td><a href="?cat=401"><img alt="Movies" /></a></td>
    <td>
      <table class="torrentname"><tr>
        <td class="embedded"><a href="details.php?id=55555"><img class="nexus-lazy-load" src="/cover.jpg" /></a></td>
        <td class="embedded">
          <a title="Interstellar.2014.2160p.UHD.BluRay" href="details.php?id=55555&hit=1"><b>Interstellar 2014</b></a>
          <br />星际穿越 4K 原盘
        </td>
      </tr></table>
      <a href="download.php?id=55555">下载</a>
    </td>
    <td><a href="details.php?id=55555#startcomments">12</a></td>
    <td><span title="2026-12-10 08:00:00">2小时前</span></td>
    <td>65.00 GB</td>
    <td>88</td>
    <td>4</td>
    <td>320</td>
  </tr>
</table></body></html>`

	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(htmlWithPoster))
	}))
	defer srv.Close()

	client, err := NewHTTPClient(1, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	client.SetAllowPrivateHosts(true)

	adapter, err := NewNexusPHPAdapter(client, 9, "PosterNexus", srv.URL, map[string]any{"cookie": "c=1"})
	if err != nil {
		t.Fatal(err)
	}
	items, err := adapter.Search(context.Background(), Query{Keyword: "Interstellar", Categories: []string{"401"}, Limit: 10})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1 (must skip empty poster link)", len(items))
	}
	if items[0].Title != "Interstellar.2014.2160p.UHD.BluRay" || items[0].TorrentID != "55555" || items[0].CategoryID != "401" {
		t.Fatalf("parsed item mismatch: %+v", items[0])
	}
	if gotQuery.Get("cat401") != "1" {
		t.Fatalf("expected cat401=1 in query, got %v", gotQuery)
	}
}
