package custom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestColaDriverOpenAPIFullFlow(t *testing.T) {
	t.Parallel()

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me/stats":
			if r.Method != http.MethodGet ||
				r.Header.Get("X-API-Key") != "cola-open-key" ||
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
			if r.Method != http.MethodGet ||
				r.Header.Get("X-API-Key") != "cola-open-key" ||
				r.Header.Get("Cookie") != "" ||
				r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("view") != "torrents" || r.URL.Query().Get("sort") != "latest" {
				t.Errorf("unexpected media query: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("q") == "" && r.URL.Query().Get("imdb_id") == "" {
				t.Errorf("expected q or imdb_id query param, got %s", r.URL.RawQuery)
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
			if r.Header.Get("X-API-Key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Errorf("RSS fetch must not send credentials: %+v", r.Header)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Header.Get("If-None-Match") == `"etag-1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag-1"`)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Cola</title><item><title>Synthetic.Coast.2026.2160p.WEB.HEVC</title><link>` + serverURL + `/torrents/301</link><enclosure url="` + serverURL + `/downloads/signed-token/301?exp=1799999999&amp;sig=abc" length="1024" type="application/x-bittorrent"/></item></channel></rss>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	tr, err := transport.New(4, 5*time.Second, 2<<20)
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}
	tr.SetAllowPrivateHosts(true)

	drv := &ColaDriver{}
	ms := site.MergedSite{
		Def: site.Definition{
			ID:            138,
			Key:           "colapt",
			Name:          "ColaPT",
			Schema:        "mTorrent",
			CustomHandler: "colapt",
			URLs:          []string{srv.URL},
		},
		Setting: site.UserSetting{
			SiteID:  138,
			Name:    "ColaPT",
			URL:     srv.URL,
			APIKey:  "cola-open-key",
			Cookie:  "should-not-be-sent=1",
			Token:   "should-not-be-sent-token",
			RSSURL:  "/rss.xml",
			Enabled: true,
		},
	}

	// 1. Test 连通性
	testRes, err := drv.Test(context.Background(), tr, ms)
	if err != nil || !testRes.Success || testRes.Status != site.StatusOK {
		t.Fatalf("Test() = (%+v, %v)", testRes, err)
	}

	// 2. 关键词搜索 + IMDb 搜索
	sr, err := drv.SearchPage(context.Background(), tr, ms, "Synthetic", "", nil, 0)
	if err != nil || sr.Status != site.StatusOK || len(sr.Resources) != 1 {
		t.Fatalf("SearchPage(keyword) = (%+v, %v)", sr, err)
	}
	item := sr.Resources[0]
	if item.TorrentID != "301" || item.Category != "电影" || item.IMDBID != "tt1234567" ||
		item.SizeBytes != 9007199254740993 || item.Description != "合成海岸 (2026)" ||
		item.DownloadVolumeFactor == nil || *item.DownloadVolumeFactor != 0 ||
		item.UploadVolumeFactor == nil || *item.UploadVolumeFactor != 1 {
		t.Fatalf("unexpected search resource: %+v", item)
	}

	imdbRes, err := drv.SearchPage(context.Background(), tr, ms, "", "tt1234567", nil, 0)
	if err != nil || imdbRes.Status != site.StatusOK || len(imdbRes.Resources) != 1 {
		t.Fatalf("SearchPage(imdb) = (%+v, %v)", imdbRes, err)
	}

	// 3. 两阶段下载（数字种子 ID）
	tf, err := drv.Download(context.Background(), tr, ms, site.DownloadRef{SiteID: 138, DownloadID: "301"})
	if err != nil || string(tf.Body) != "d4:infod4:name4:colaee" || tf.Filename != "301.torrent" {
		t.Fatalf("Download(301) = (%+v, %v)", tf, err)
	}

	// 4. RSS 拉取 + 304 + RSS 直链下载
	rssRes, err := drv.FetchRSS(context.Background(), tr, ms, site.RSSRequest{Limit: 10})
	if err != nil || rssRes.Status != site.StatusOK || len(rssRes.Items) != 1 || !rssRes.NoCache || rssRes.CursorKey == "" {
		t.Fatalf("FetchRSS() = (%+v, %v)", rssRes, err)
	}
	rss304, err := drv.FetchRSS(context.Background(), tr, ms, site.RSSRequest{ETag: rssRes.ETag})
	if err != nil || !rss304.NotModified {
		t.Fatalf("FetchRSS(304) = (%+v, %v)", rss304, err)
	}
	rssDL, err := drv.Download(context.Background(), tr, ms, site.DownloadRef{SiteID: 138, DownloadID: rssRes.Items[0].Resource.DownloadID})
	if err != nil || string(rssDL.Body) != "d4:infod4:name4:colaee" {
		t.Fatalf("Download(rss url) = (%+v, %v)", rssDL, err)
	}

	// 5. 不受信任的主域下载链接必须拒绝
	if _, err := drv.Download(context.Background(), tr, ms, site.DownloadRef{SiteID: 138, DownloadID: "https://evil.example.net/steal.torrent"}); err == nil {
		t.Fatal("expected untrusted download host to be rejected")
	}

	// 6. UserData（stats + seeding + unread conversations + RatioNull）
	ud, err := drv.UserData(context.Background(), tr, ms)
	if err != nil || ud.Status != site.StatusOK {
		t.Fatalf("UserData() = (%+v, %v)", ud, err)
	}
	if ud.UserID != "7" || ud.Username == nil || *ud.Username != "cola_member" ||
		ud.UserLevel == nil || *ud.UserLevel != "Power User" ||
		!ud.RatioNull || ud.Upload != 9007199254740993 || ud.Download != 0 ||
		ud.Seeding != 2 || len(ud.SeedingInfo) != 1 || len(ud.MessageUnreadContents) != 1 {
		t.Fatalf("unexpected Cola UserData: %+v", ud)
	}
}

func TestColaDriverNormalizesAPISubdomainAndErrorDiagnostics(t *testing.T) {
	t.Parallel()

	// 误填 api.colapt.com 时自动规范到 www.colapt.com，防止落到不存在的 /api/torrent/search
	var gotURL string
	trNorm, err := transport.New(2, 5*time.Second, 1<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
		gotURL = endpoint
		return transport.RawResponse{
			StatusCode: http.StatusOK,
			FinalURL:   endpoint,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"items":[]}`),
		}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	drv := &ColaDriver{}
	ms := site.MergedSite{
		Def:     site.Definition{ID: 138, Key: "colapt", Name: "ColaPT", URLs: []string{"https://www.colapt.com/"}},
		Setting: site.UserSetting{SiteID: 138, Name: "ColaPT", URL: "https://api.colapt.com/", APIKey: "k123456"},
	}
	sr, err := drv.SearchPage(context.Background(), trNorm, ms, "1080", "", nil, 0)
	if err != nil || sr.Status != site.StatusEmpty {
		t.Fatalf("SearchPage = (%+v, %v)", sr, err)
	}
	if !strings.HasPrefix(gotURL, "https://www.colapt.com/api/v1/media?") {
		t.Fatalf("expected normalized www.colapt.com /api/v1/media URL, got %q", gotURL)
	}

	// 错误诊断
	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
		wantStatus site.Status
		wantSub    string
	}{
		{
			name:       "invalid_credentials",
			statusCode: http.StatusUnauthorized,
			body:       `{"error":{"code":"invalid_credentials","message":"The API key is wrong"}}`,
			wantStatus: site.StatusNeedLogin,
			wantSub:    "API Key 无效或已吊销",
		},
		{
			name:       "api_key_scope_denied",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"code":"api_key_scope_denied","message":"lacks scope"}}`,
			wantStatus: site.StatusNeedLogin,
			wantSub:    "读取（read）",
		},
		{
			name:       "rate_limited",
			statusCode: http.StatusTooManyRequests,
			body:       `{"error":{"code":"rate_limited","message":"too fast"}}`,
			wantStatus: site.StatusRateLimited,
			wantSub:    "频率限制",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trErr, err := transport.New(2, 5*time.Second, 1<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
				return transport.RawResponse{
					StatusCode: tc.statusCode,
					FinalURL:   endpoint,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(tc.body),
				}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			res, err := drv.Test(context.Background(), trErr, ms)
			if err == nil || res.Success || res.Status != tc.wantStatus || !strings.Contains(res.Message, tc.wantSub) {
				t.Fatalf("Test() = (%+v, %v), want status=%s msg containing %q", res, err, tc.wantStatus, tc.wantSub)
			}
		})
	}
}
