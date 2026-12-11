package indexer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestColaAdapterOpenAPIFullFlow(t *testing.T) {
	t.Parallel()

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me/stats":
			if r.Header.Get("X-API-Key") != "cola-open-key" ||
				r.Header.Get("Cookie") != "" ||
				r.Header.Get("Authorization") != "" ||
				r.Header.Get("Origin") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid_credentials","message":"The API key is wrong or revoked"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"billed_downloaded_bytes": "0",
				"billed_uploaded_bytes": "9007199254740993",
				"class_name": "Power User",
				"completions": 12,
				"joined_at": "2026-01-01T00:00:00Z",
				"leeching": 1,
				"points_balance": "123.4500",
				"ratio": null,
				"raw_downloaded_bytes": "1048576",
				"raw_uploaded_bytes": "9007199254740993",
				"seeding": 2,
				"seeding_bytes": "8589934592",
				"unread_messages": 1,
				"user": {"id": 7, "username": "cola_member"}
			}`))
		case "/api/v1/me/seeding":
			if r.Header.Get("X-API-Key") != "cola-open-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":42,"seeders":7,"size_bytes":"8589934592"}],"page":1,"page_size":100,"total":1,"total_pages":1}`))
		case "/api/v1/me/conversations":
			if r.Header.Get("X-API-Key") != "cola-open-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("tab") == "personal" {
				_, _ = w.Write([]byte(`{"items":[{"id":7,"title":"关于字幕","last_message_at":"2026-12-11T08:00:00Z","last_message":{"created_at":"2026-12-11T08:00:00Z","excerpt":"已经补上了"}}],"page":1,"page_size":50,"total":1,"total_pages":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[],"page":1,"page_size":50,"total":0,"total_pages":0}`))
		case "/api/v1/media":
			if r.Header.Get("X-API-Key") != "cola-open-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("view") != "torrents" {
				t.Errorf("expected view=torrents, got %q", r.URL.Query().Get("view"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"items": [{
					"best_promotion": {"type": "FREE", "ends_at": "2026-12-31T00:00:00Z"},
					"group_id": "media:201",
					"media": {"title": "合成海岸", "year": 2026, "category": "movie", "imdb_id": "tt1234567"},
					"versions": [{
						"id": 301,
						"release_name": "Synthetic.Coast.2026.2160p.WEB.HEVC",
						"size_bytes": "9007199254740993",
						"seeders": 5,
						"leechers": 1,
						"completions": 9,
						"published_at": "2026-09-18T00:00:00Z",
						"tags": ["official", "4K", "HDR"]
					}]
				}],
				"page": 1, "page_size": 50, "total": 1, "total_pages": 1
			}`))
		case "/api/v1/torrents/301/download-links":
			if r.Method != http.MethodPost || r.Header.Get("X-API-Key") != "cola-open-key" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"download_url":"` + serverURL + `/downloads/signed-token/301?exp=1799999999&sig=abc"}`))
		case "/downloads/signed-token/301":
			if r.Header.Get("X-API-Key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Errorf("signed download URL must not carry credentials: %+v", r.Header)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("d4:infod4:name4:colaee"))
		case "/rss.xml":
			if r.Header.Get("X-API-Key") != "" {
				t.Errorf("RSS fetch must not send X-API-Key")
			}
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Cola</title><item><title>Synthetic.Coast.2026.2160p.WEB.HEVC</title><link>` + serverURL + `/torrents/301</link><enclosure url="` + serverURL + `/downloads/signed-token/301?exp=1799999999&amp;sig=abc" length="1024" type="application/x-bittorrent"/></item></channel></rss>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	client, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	client.SetAllowPrivateHosts(true)

	adapter, err := NewColaAdapter(client, 2, "Cola", srv.URL, map[string]any{
		"apikey": "cola-open-key",
		"rss":    "/rss.xml",
	})
	if err != nil {
		t.Fatalf("NewColaAdapter() error = %v", err)
	}
	if err := adapter.TestSite(context.Background()); err != nil {
		t.Fatalf("TestSite() error = %v", err)
	}

	items, err := adapter.Search(context.Background(), Query{Keyword: "Synthetic", Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("Search() = (%+v, %v)", items, err)
	}
	if items[0].TorrentID != "301" || items[0].Category != "电影" || items[0].IMDBID != "tt1234567" ||
		items[0].DownloadVolumeFactor == nil || *items[0].DownloadVolumeFactor != 0 {
		t.Fatalf("unexpected search resource: %+v", items[0])
	}

	dl, err := adapter.ResolveDownload(context.Background(), "301")
	if err != nil || string(dl.Body) != "d4:infod4:name4:colaee" {
		t.Fatalf("ResolveDownload(301) = (%q, %v)", string(dl.Body), err)
	}

	rssResp, err := adapter.FetchRSS(context.Background(), RSSRequest{Limit: 10})
	if err != nil || len(rssResp.Items) != 1 || adapter.RSSCursorKey() == "" {
		t.Fatalf("FetchRSS() = (%+v, %v)", rssResp, err)
	}
	rssDL, err := adapter.ResolveDownload(context.Background(), rssResp.Items[0].Resource.DownloadID)
	if err != nil || string(rssDL.Body) != "d4:infod4:name4:colaee" {
		t.Fatalf("ResolveDownload(rss url) = (%q, %v)", string(rssDL.Body), err)
	}

	ud, err := adapter.FetchSiteUserData(context.Background())
	if err != nil {
		t.Fatalf("FetchSiteUserData() error = %v", err)
	}
	if valueString(ud.UserID) != "7" || ud.Username == nil || *ud.Username != "cola_member" ||
		ud.UserLevel == nil || *ud.UserLevel != "Power User" ||
		!ud.RatioNull || ud.Upload != 9007199254740993 || ud.Download != 0 ||
		ud.Seeding != 2 || len(ud.SeedingInfo) != 1 || len(ud.MessageUnreadContents) != 1 {
		t.Fatalf("unexpected Cola SiteUserData: %+v", ud)
	}
}

func TestColaAdapterAutoRoutesLegacyMTorrentAndNexusPHP(t *testing.T) {
	t.Parallel()

	client, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacyAdapter := range []string{"mtorrent", "mTorrent", "nexusphp", "cola"} {
		built, err := NewAdapterFromConfig(client, 2, "www.colapt.com", "https://www.colapt.com/", legacyAdapter, map[string]any{
			"apikey": "cola-key",
		})
		if err != nil {
			t.Fatalf("NewAdapterFromConfig(%q) error = %v", legacyAdapter, err)
		}
		if _, ok := built.(*ColaAdapter); !ok {
			t.Fatalf("NewAdapterFromConfig(%q) = %T, want *ColaAdapter", legacyAdapter, built)
		}
	}
}

func TestColaAdapterTestSiteErrorDiagnostics(t *testing.T) {
	t.Parallel()

	client, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	client.SetAllowPrivateHosts(true)

	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "invalid credentials",
			status: http.StatusUnauthorized,
			body:   `{"error":{"code":"invalid_credentials","message":"The API key is wrong"}}`,
			want:   "API Key 无效或已吊销",
		},
		{
			name:   "scope denied",
			status: http.StatusForbidden,
			body:   `{"error":{"code":"api_key_scope_denied","message":"lacks scope"}}`,
			want:   "读取（read）",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			adapter, err := NewColaAdapter(client, 2, "Cola", srv.URL, map[string]any{"apikey": "bad"})
			if err != nil {
				t.Fatal(err)
			}
			err = adapter.TestSite(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("TestSite() = %v, want substring %q", err, tc.want)
			}
		})
	}
}
