package custom

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestAllSchemasAndCustomDriversUnifiedContract(t *testing.T) {
	reg := NewDefaultRegistry()
	cases := []struct {
		name      string
		def       site.Definition
		emptyBody []byte
		emptyCT   string
	}{
		{
			name:      "NexusPHP",
			def:       site.Definition{ID: 5, Key: "springsunday", Name: "SSD", Schema: "NexusPHP", URLs: []string{"https://springsunday.net/"}},
			emptyBody: []byte(`<html><body><table class="torrents"><tbody><tr><td class="colhead">Title</td></tr></tbody></table></body></html>`),
			emptyCT:   "text/html",
		},
		{
			name:      "mTorrent/MTeam",
			def:       site.Definition{ID: 23, Key: "mteam", Name: "M-Team", Schema: "mTorrent", CustomHandler: "mteam", URLs: []string{"https://kp.m-team.cc/"}},
			emptyBody: []byte(`{"code":"0","message":"SUCCESS","data":{"data":[]}}`),
			emptyCT:   "application/json",
		},
		{
			name:      "ColaPT",
			def:       site.Definition{ID: 138, Key: "colapt", Name: "ColaPT", Schema: "mTorrent", CustomHandler: "colapt", URLs: []string{"https://www.colapt.com/"}},
			emptyBody: []byte(`{"items":[],"page":1,"page_size":50,"total":0,"total_pages":0}`),
			emptyCT:   "application/json",
		},
		{
			name:      "Unit3D",
			def:       site.Definition{ID: 54, Key: "aither", Name: "Aither", Schema: "Unit3D", URLs: []string{"https://aither.cc/"}},
			emptyBody: []byte(`{"data":[]}`),
			emptyCT:   "application/json",
		},
		{
			name:      "Gazelle",
			def:       site.Definition{ID: 37, Key: "redacted", Name: "RED", Schema: "GazelleJSONAPI", URLs: []string{"https://redacted.sh/"}},
			emptyBody: []byte(`{"status":"success","response":{"results":[]}}`),
			emptyCT:   "application/json",
		},
		{
			name:      "Torznab",
			def:       site.Definition{ID: 9001, Key: "tz", Name: "Torznab", Schema: "Torznab", URLs: []string{"https://tz.example.org/"}},
			emptyBody: []byte(`<?xml version="1.0"?><rss><channel></channel></rss>`),
			emptyCT:   "application/xml",
		},
		{
			name:      "RSS",
			def:       site.Definition{ID: 9002, Key: "rss", Name: "RSS", Schema: "RSS", URLs: []string{"https://rss.example.org/feed.xml"}},
			emptyBody: []byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>Feed</title></channel></rss>`),
			emptyCT:   "application/rss+xml",
		},
		{
			name:      "TTG",
			def:       site.Definition{ID: 11, Key: "totheglory", Name: "TTG", Schema: "TBSource", CustomHandler: "totheglory", URLs: []string{"https://totheglory.im/"}},
			emptyBody: []byte(`<html><body><table id="torrent_table"><tbody></tbody></table></body></html>`),
			emptyCT:   "text/html",
		},
		{
			name:      "HHanClub",
			def:       site.Definition{ID: 73, Key: "hhanclub", Name: "HHanClub", Schema: "NexusPHP", CustomHandler: "hhanclub", URLs: []string{"https://hhanclub.net/"}},
			emptyBody: []byte(`<html><body><div class="torrent-table"></div></body></html>`),
			emptyCT:   "text/html",
		},
		{
			name:      "HDDolby",
			def:       site.Definition{ID: 52, Key: "hddolby", Name: "HDDolby", Schema: "NexusPHP", CustomHandler: "hddolby", URLs: []string{"https://www.uhddolby.com/"}},
			emptyBody: []byte(`{"data":[]}`),
			emptyCT:   "application/json",
		},
		{
			name:      "Rousi",
			def:       site.Definition{ID: 86, Key: "rousi", Name: "Rousi", Schema: "RousiPro", CustomHandler: "rousi", URLs: []string{"https://rousi.pro/"}},
			emptyBody: []byte(`{"code":0,"data":{"torrents":[]}}`),
			emptyCT:   "application/json",
		},
		{
			name:      "YemaPT",
			def:       site.Definition{ID: 97, Key: "yemapt", Name: "YemaPT", Schema: "YemaPT", CustomHandler: "yemapt", URLs: []string{"https://web.yemapt.org/"}},
			emptyBody: []byte(`{"success":true,"data":[]}`),
			emptyCT:   "application/json",
		},
		{
			name:      "SunnyPT",
			def:       site.Definition{ID: 102, Key: "sunnypt", Name: "SunnyPT", Schema: "SunnyPT", CustomHandler: "sunnypt", URLs: []string{"https://sunnypt.top/"}},
			emptyBody: []byte(`{"code":0,"data":{"items":[]}}`),
			emptyCT:   "application/json",
		},
		{
			name:      "TorrentLeech",
			def:       site.Definition{ID: 2, Key: "torrentleech", Name: "TL", Schema: "TorrentLeech", CustomHandler: "torrentleech", URLs: []string{"https://www.torrentleech.cc/"}},
			emptyBody: []byte(`{"torrentList":[]}`),
			emptyCT:   "application/json",
		},
	}

	secretCookie := "uid=99; pass=TOPSECRETCOOKIEVALUE"
	secretKey := "TOPSECRETAPIKEYVALUE"
	secretPasskey := "TOPSECRETPASSKEYVALUE"

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drv, ok := reg.Resolve(tc.def)
			if !ok {
				t.Fatalf("driver not resolved for %s", tc.name)
			}
			ms := site.MergedSite{
				Def: tc.def,
				Setting: site.UserSetting{
					SiteID:  tc.def.ID,
					Name:    tc.def.Name,
					URL:     tc.def.PrimaryURL(),
					RSSURL:  tc.def.PrimaryURL(),
					Cookie:  secretCookie,
					APIKey:  secretKey,
					Passkey: secretPasskey,
					Enabled: true,
				},
			}

			scenarios := []struct {
				label  string
				rawDo  transport.RawDoFunc
				expect site.Status
			}{
				{
					label: "empty",
					rawDo: func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
						return transport.RawResponse{
							StatusCode: http.StatusOK,
							FinalURL:   endpoint,
							Headers:    http.Header{"Content-Type": []string{tc.emptyCT}},
							Body:       tc.emptyBody,
						}, nil
					},
					expect: site.StatusEmpty,
				},
				{
					label: "need_login",
					rawDo: func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
						return transport.RawResponse{
							StatusCode: http.StatusUnauthorized,
							FinalURL:   endpoint,
							Body:       []byte("unauthorized"),
						}, nil
					},
					expect: site.StatusNeedLogin,
				},
				{
					label: "cloudflare",
					rawDo: func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
						return transport.RawResponse{
							StatusCode: http.StatusForbidden,
							FinalURL:   endpoint,
							Headers:    http.Header{"Cf-Mitigated": []string{"challenge"}},
							Body:       []byte("Just a moment... __cf_chl"),
						}, nil
					},
					expect: site.StatusCloudflare,
				},
				{
					label: "timeout",
					rawDo: func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
						return transport.RawResponse{}, context.DeadlineExceeded
					},
					expect: site.StatusNetworkError,
				},
			}

			for _, sc := range scenarios {
				tr, err := transport.New(4, 5*time.Second, 1<<20, transport.WithRawDo(sc.rawDo))
				if err != nil {
					t.Fatalf("New transport: %v", err)
				}
				res, _ := drv.SearchPage(context.Background(), tr, ms, "Inception", "", nil, 0)
				if res.Status != sc.expect {
					t.Errorf("%s/%s: expected status %s, got %s (%s)", tc.name, sc.label, sc.expect, res.Status, res.Message)
				}
				// 敏感信息绝不出现在返回消息中
				for _, sec := range []string{secretCookie, secretKey, secretPasskey} {
					if strings.Contains(res.Message, sec) {
						t.Errorf("%s/%s: leaked secret in message: %q", tc.name, sc.label, res.Message)
					}
				}
				// 校验 ResolverKind 非空
				if kind := drv.ResolverKind(ms); kind == "" {
					t.Errorf("%s: empty ResolverKind", tc.name)
				}
			}
		})
	}
}

var _ service.Driver = (*MTeamDriver)(nil)
