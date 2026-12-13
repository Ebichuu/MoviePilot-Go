package custom_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/custom"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	"github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestSanitizedPageSampleReplay(t *testing.T) {
	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatalf("defs.Load: %v", err)
	}
	reg := custom.NewDefaultRegistry()

	type sampleCase struct {
		siteID    int
		setting   site.UserSetting
		responses map[string]transport.RawResponse
		wantTitle string
		checkRSS  bool
		checkUser bool
		checkDL   bool
	}

	sampleRSS := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Sample Feed</title>
<item><title>Sample.Movie.2026.2160p.WEB-DL</title><link>https://springsunday.net/details.php?id=9001</link>
<guid>ssd-9001</guid><enclosure url="https://springsunday.net/download.php?id=9001" length="10737418240" type="application/x-bittorrent"/>
</item></channel></rss>`

	cases := []sampleCase{
		{
			siteID: 5, // SpringSunDay (NexusPHP)
			setting: site.UserSetting{
				SiteID: 5, URL: "https://springsunday.net/", Cookie: "c_secure_uid=1",
				RSSURL: "https://springsunday.net/torrentrss.php", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/torrents.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body: []byte(`<html><body><table class="torrents"><tbody>
<tr><td class="colhead">类型</td><td class="colhead">标题</td><td class="colhead">大小</td><td class="colhead">做种</td><td class="colhead">下载</td><td class="colhead">完成</td></tr>
<tr>
  <td><img alt="Movies"/></td>
  <td><a href="details.php?id=5001&amp;hit=1" title="Inception.2010.2160p.UHD.BluRay"><b>Inception.2010.2160p.UHD.BluRay</b></a><br/>盗梦空间 2010 <img class="pro_free" alt="Free"/> <a href="download.php?id=5001">DL</a></td>
  <td><span title="2026-12-01 12:00:00">12天</span></td>
  <td>45.2 GB</td>
  <td>120</td>
  <td>5</td>
  <td>888</td>
</tr>
</tbody></table></body></html>`),
				},
				"/index.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body:       []byte(`<html><body><div id="info_block"><a href="userdetails.php?id=10086" class="PowerUser_Name">demo_user</a> 上传量: 1.50 TB 下载量: 500.00 GB 分享率: 3.07 魔力值: 12345.6</div></body></html>`),
				},
				"/userdetails.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body:       []byte(`<html><body>加入日期: 2020-01-02 03:04:05</body></html>`),
				},
				"/torrentrss.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/rss+xml"}},
					Body:       []byte(sampleRSS),
				},
			},
			wantTitle: "Inception.2010.2160p.UHD.BluRay",
			checkRSS:  true,
			checkUser: true,
		},
		{
			siteID: 23, // M-Team (mTorrent)
			setting: site.UserSetting{
				SiteID: 23, URL: "https://kp.m-team.cc/", APIKey: "mock-apikey", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/api/torrent/search": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"code":"0","message":"SUCCESS","data":{"data":[{"id":"88001","name":"Dune.Part.Two.2024.2160p","smallDescr":"沙丘2","category":"419","size":"21474836480","createdDate":"2026-12-10 08:00:00","imdb":"https://www.imdb.com/title/tt15239678/","status":{"seeders":"250","leechers":"12","timesCompleted":"999","discount":"FREE"}}]}}`),
				},
				"/api/member/profile": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"code":"0","message":"SUCCESS","data":{"id":"123","username":"mt_user","memberCount":{"uploaded":"1099511627776","downloaded":"549755813888","bonus":"9876.5","shareRate":"2.0"}}}`),
				},
				"/api/torrent/genDlToken": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"code":"0","message":"SUCCESS","data":"https://api.m-team.cc/dl/temp/88001.torrent"}`),
				},
				"/dl/temp/88001.torrent": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/x-bittorrent"}},
					Body:       []byte("d8:announce10:http://a/ae"),
				},
			},
			wantTitle: "Dune.Part.Two.2024.2160p",
			checkUser: true,
			checkDL:   true,
		},
		{
			siteID: 11, // TTG
			setting: site.UserSetting{
				SiteID: 11, URL: "https://totheglory.im/", Cookie: "uid=1", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/browse.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body: []byte(`<html><body><table id="torrent_table"><tbody>
<tr id="77001">
  <td><a href="#"><img alt="电影1080i/p"/></a></td>
  <td><div class="name_left"><a href="/t/77001/"><b><font>Interstellar.2014.1080p.BluRay<br/>星际穿越</font></b></a><a class="dl_a" href="/dl/77001/abc">DL</a></div></td>
  <td></td><td></td><td>2026-12-0110:20:30</td><td></td><td>18.5 GB</td><td>321</td><td>45/3</td><td>anon</td>
</tr></tbody></table></body></html>`),
				},
			},
			wantTitle: "Interstellar.2014.1080p.BluRay",
		},
		{
			siteID: 73, // HHanClub
			setting: site.UserSetting{
				SiteID: 73, URL: "https://hhanclub.net/", Cookie: "uid=1", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/torrents.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"text/html"}},
					Body: []byte(`<html><body><div class="torrent-table-sub-info">
  <div class="torrent-title"><a href="details.php?id=73001">Oppenheimer.2023.2160p.HHWEB</a><div class="torrent-info-text-small_name">奥本海默</div></div>
  <a href="download.php?id=73001">DL</a>
  <div class="torrent-info-text-size">30.5 GB</div>
  <div class="torrent-info-text-seeders">99</div>
  <div class="torrent-info-text-leechers">4</div>
  <div class="torrent-info-text-finished">500</div>
</div></body></html>`),
				},
			},
			wantTitle: "Oppenheimer.2023.2160p.HHWEB",
		},
		{
			siteID: 52, // HDDolby
			setting: site.UserSetting{
				SiteID: 52, URL: "https://www.uhddolby.com/", Cookie: "uid=1", APIKey: "dolby-key", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/api/v1/torrent/search": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"data":[{"id":52001,"name":"Avatar.2009.2160p.DolbyVision","small_descr":"阿凡达","downhash":"hash123","size":53687091200,"seeders":80,"leechers":2,"times_completed":400,"promotion_time_type":2}]}`),
				},
			},
			wantTitle: "Avatar.2009.2160p.DolbyVision",
		},
		{
			siteID: 54, // Aither (Unit3D)
			setting: site.UserSetting{
				SiteID: 54, URL: "https://aither.cc/", APIKey: "u3d-token", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/api/torrents/filter": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"data":[{"id":"54001","attributes":{"name":"Arrival.2016.2160p.REMUX","size":42949672960,"seeders":33,"leechers":1,"times_completed":120,"freeleech":"100%","download_link":"https://aither.cc/torrents/download/54001"}}]}`),
				},
			},
			wantTitle: "Arrival.2016.2160p.REMUX",
		},
		{
			siteID: 37, // Redacted (GazelleJSONAPI)
			setting: site.UserSetting{
				SiteID: 37, URL: "https://redacted.sh/", APIKey: "red-key", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/ajax.php": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"status":"success","response":{"results":[{"groupId":3701,"groupName":"Hans Zimmer - Interstellar OST","torrents":[{"torrentId":37001,"format":"FLAC","encoding":"24bit Lossless","size":1073741824,"seeders":50,"leechers":0,"snatches":300,"isFreeleech":true}]}]}}`),
				},
			},
			wantTitle: "Hans Zimmer - Interstellar OST [FLAC] 24bit Lossless",
		},
		{
			siteID: 86, // Rousi
			setting: site.UserSetting{
				SiteID: 86, URL: "https://rousi.pro/", Passkey: "rousi-passkey", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/api/v1/torrents": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"code":0,"data":{"torrents":[{"id":86001,"uuid":"u-86001","title":"Matrix.1999.2160p","size":32212254720,"seeders":66,"leechers":2,"downloads":200}]}}`),
				},
			},
			wantTitle: "Matrix.1999.2160p",
		},
		{
			siteID: 97, // YemaPT
			setting: site.UserSetting{
				SiteID: 97, URL: "https://web.yemapt.org/", APIKey: "yema-auth", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/openApi/torrent/fetchOpenTorrentList.json": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"success":true,"data":[{"id":97001,"showName":"Blade.Runner.2049.2160p","fileSize":21474836480,"seedNum":40,"leechNum":1,"completedNum":150,"downloadPromotion":"FREE"}]}`),
				},
			},
			wantTitle: "Blade.Runner.2049.2160p",
		},
		{
			siteID: 102, // SunnyPT
			setting: site.UserSetting{
				SiteID: 102, URL: "https://sunnypt.top/", APIKey: "sunny-key", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/torrents": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"code":0,"data":{"items":[{"id":102001,"title":"Parasite.2019.2160p","size":16106127360,"seeders":55,"leechers":3,"completed":310}]}}`),
				},
			},
			wantTitle: "Parasite.2019.2160p",
		},
		{
			siteID: 2, // TorrentLeech
			setting: site.UserSetting{
				SiteID: 2, URL: "https://www.torrentleech.cc/", Cookie: "tl=1", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/torrents/browse/list": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"torrentList":[{"fid":"2001","name":"Tenet.2020.2160p.UHD","filename":"Tenet.torrent","size":40000000000,"seeders":120,"leechers":4,"completed":900,"download_multiplier":0}]}`),
				},
			},
			wantTitle: "Tenet.2020.2160p.UHD",
		},
		{
			siteID: 138, // ColaPT (Open API /api/v1/*)
			setting: site.UserSetting{
				SiteID: 138, URL: "https://www.colapt.com/", APIKey: "mock-cola-key",
				RSSURL: "https://www.colapt.com/rss/feed.xml", Enabled: true, Searchable: true,
			},
			responses: map[string]transport.RawResponse{
				"/api/v1/media": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"items":[{"best_promotion":{"type":"FREE"},"media":{"title":"沙丘2","year":2024,"category":"movie","imdb_id":"tt15239678"},"versions":[{"id":13801,"release_name":"Dune.Part.Two.2024.2160p.ColaPT","size_bytes":"21474836480","seeders":88,"leechers":4,"completions":210,"published_at":"2026-12-12T08:00:00Z","tags":["4K","HDR"]}]}],"page":1,"page_size":50,"total":1,"total_pages":1}`),
				},
				"/api/v1/me/stats": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"user":{"id":1,"username":"cola_user"},"class_name":"Power User","billed_uploaded_bytes":"1099511627776","billed_downloaded_bytes":"1073741824","ratio":1024,"points_balance":"500.5","seeding":10,"seeding_bytes":"53687091200","leeching":0,"unread_messages":0}`),
				},
				"/api/v1/me/seeding": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"items":[{"id":13801,"seeders":88,"size_bytes":"21474836480"}],"page":1,"page_size":100,"total":1,"total_pages":1}`),
				},
				"/api/v1/torrents/13801/download-links": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"download_url":"https://www.colapt.com/downloads/signed/13801.torrent"}`),
				},
				"/downloads/signed/13801.torrent": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/x-bittorrent"}},
					Body:       []byte("d8:announce10:http://a/ae"),
				},
				"/rss/feed.xml": {
					StatusCode: 200,
					Headers:    http.Header{"Content-Type": []string{"application/rss+xml"}},
					Body:       []byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>ColaPT</title><item><title>Dune.Part.Two.2024.2160p.ColaPT</title><link>https://www.colapt.com/torrents/13801</link><enclosure url="https://www.colapt.com/downloads/signed/13801.torrent" length="21474836480" type="application/x-bittorrent"/></item></channel></rss>`),
				},
			},
			wantTitle: "Dune.Part.Two.2024.2160p.ColaPT",
			checkRSS:  true,
			checkUser: true,
			checkDL:   true,
		},
	}

	for _, tc := range cases {
		tr, err := transport.New(4, 5*time.Second, 2<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
			for suffix, resp := range tc.responses {
				if strings.Contains(endpoint, suffix) {
					resp.FinalURL = endpoint
					return resp, nil
				}
			}
			return transport.RawResponse{StatusCode: 404, FinalURL: endpoint, Body: []byte("not found")}, nil
		}))
		if err != nil {
			t.Fatalf("site %d New transport: %v", tc.siteID, err)
		}
		svc, err := service.New(service.Config{
			Transport: tr,
			Catalog:   cat,
			Drivers:   reg,
		})
		if err != nil {
			t.Fatalf("site %d New service: %v", tc.siteID, err)
		}
		svc.SetSettings([]site.UserSetting{tc.setting})

		results, err := svc.Search(context.Background(), site.SearchRequest{Keyword: "test", SiteIDs: []int{tc.siteID}}, nil)
		if err != nil || len(results) != 1 || results[0].Status != site.StatusOK {
			t.Fatalf("site %d search failed: err=%v results=%+v", tc.siteID, err, results)
		}
		if len(results[0].Resources) == 0 || results[0].Resources[0].Title != tc.wantTitle {
			t.Fatalf("site %d unexpected title: got %+v want %q", tc.siteID, results[0].Resources, tc.wantTitle)
		}
		if tc.checkRSS {
			rssRes, rssErr := svc.FetchRSS(context.Background(), tc.siteID, site.RSSRequest{})
			if rssErr != nil || len(rssRes.Items) != 1 {
				t.Fatalf("site %d rss failed: err=%v res=%+v", tc.siteID, rssErr, rssRes)
			}
		}
		if tc.checkUser {
			ud, udErr := svc.UserData(context.Background(), tc.siteID)
			if udErr != nil || ud.Upload <= 0 {
				t.Fatalf("site %d userdata failed: err=%v ud=%+v", tc.siteID, udErr, ud)
			}
		}
		if tc.checkDL {
			tf, dlErr := svc.Download(context.Background(), site.DownloadRef{
				SiteID:     tc.siteID,
				DownloadID: results[0].Resources[0].DownloadID,
			})
			if dlErr != nil || len(tf.Body) == 0 {
				t.Fatalf("site %d download failed: err=%v", tc.siteID, dlErr)
			}
		}
	}

	// 验证没有脱敏样本的站点均标为 verified: false（解析未验证）
	unverifiedCount := 0
	for _, d := range cat.All() {
		if !d.Verified {
			unverifiedCount++
		}
	}
	if unverifiedCount == 0 {
		t.Fatal("expected sites without sanitized page samples to be marked verified: false")
	}
}
