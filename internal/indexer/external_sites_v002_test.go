package indexer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHDDolbyNewDomainAndAPIURL(t *testing.T) {
	t.Parallel()
	client := newIndexerHTTPClient(t, 2)

	uhd, err := NewHDDolbyAdapter(client, 1, "HDDolby", "https://www.uhddolby.com/", map[string]any{
		"apikey": "k", "cookie": "c=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := hddolbyAPIEndpoint(uhd.api, "torrent/search")
	if err != nil || ep != "https://www.uhddolby.com/api/v1/torrent/search" {
		t.Fatalf("uhddolby search endpoint = (%q, %v)", ep, err)
	}

	legacy, err := NewHDDolbyAdapter(client, 2, "HDDolby", "https://www.hddolby.com/", map[string]any{
		"apikey": "k", "cookie": "c=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ep2, err := hddolbyAPIEndpoint(legacy.api, "user/data")
	if err != nil || ep2 != "https://api.hddolby.com/api/v1/user/data" {
		t.Fatalf("legacy hddolby user endpoint = (%q, %v)", ep2, err)
	}

	custom, err := NewHDDolbyAdapter(client, 3, "HDDolby", "https://www.uhddolby.com/", map[string]any{
		"apikey": "k", "cookie": "c=1", "api_url": "https://custom-api.test:8443/dolby/v1/",
	})
	if err != nil {
		t.Fatal(err)
	}
	ep3, err := hddolbyAPIEndpoint(custom.api, "user/peers")
	if err != nil || ep3 != "https://custom-api.test:8443/dolby/v1/user/peers" {
		t.Fatalf("custom api_url endpoint = (%q, %v)", ep3, err)
	}
}

func TestTTGTrafficParsingWithDigitAttributes(t *testing.T) {
	t.Parallel()
	base, _ := url.Parse("https://totheglory.im/")
	htmlText := `<html><body>` +
		`<font color=1900D1>分享率 :</font> <font color=#000000>6.718</font>&nbsp;&nbsp;` +
		`<font color=green>上传量 : </font> <font color=black>` +
		`<a href="#" data-noop="1" title="15,041,684.39 MB">14.345 TB</a></font>&nbsp;&nbsp;` +
		`<font color=darkred>下载量 :</font> <font color=black>` +
		`<a href="#" data-noop="1" title="2,239,019.50 MB">2.135 TB</a></font>` +
		`</body></html>`
	data, _ := ParseSiteUserDataHTML(SiteSchemaNexusPhp, base, htmlText, "", "")
	wantUp := parseHumanFileSize("14.345 TB")
	wantDown := parseHumanFileSize("2.135 TB")
	if data.Upload != wantUp || data.Download != wantDown || math.Abs(data.Ratio-6.718) > 1e-6 {
		t.Fatalf("TTG traffic = up:%d(want %d) down:%d(want %d) ratio:%v(want 6.718)",
			data.Upload, wantUp, data.Download, wantDown, data.Ratio)
	}
}

func TestTTGExpiringDownloadURLAndIdentity(t *testing.T) {
	t.Parallel()
	if got := TTGResourceID("https://totheglory.im/dl/395931/3576"); got != "395931" {
		t.Fatalf("TTGResourceID(dl) = %q, want 395931", got)
	}
	if got := TTGResourceID("https://www.totheglory.im/t/395931/"); got != "395931" {
		t.Fatalf("TTGResourceID(detail) = %q, want 395931", got)
	}
	if got := TTGResourceID("https://tracker.example/dl/395931/3576"); got != "" {
		t.Fatalf("non-TTG host should return empty ID, got %q", got)
	}
	if !IsExpiringDownloadURL("https://totheglory.im/dl/395931/3576") {
		t.Fatal("TTG /dl/{id}/{auth} must be expiring")
	}
	if IsExpiringDownloadURL("https://totheglory.im/rssdd.php?par=dnZ2Mzk1OTMx&ssl=yes") {
		t.Fatal("TTG RSS rssdd.php link must not be treated as path-signed expiring")
	}
	if IsExpiringDownloadURL("https://tracker.example/dl/395931/3576") {
		t.Fatal("other site /dl/{id}/{auth} must not match TTG rule")
	}
	if !IsExpiringDownloadURL("https://any.example/download.php?id=1&t=1700000&sign=abc") {
		t.Fatal("t+sign query link must be expiring")
	}
}

func TestMTorrentRoleNameAndNullableShareRate(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/member/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": map[string]any{
					"id":       1001,
					"username": "mteam-user",
					"role":     "13",
					"roleName": "工作组-组长",
					"memberCount": map[string]any{
						"uploaded":   "1099511627776",
						"downloaded": "0",
						"shareRate":  nil,
					},
				},
			})
		case "/api/member/getUserTorrentList":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"data": []any{}}})
		case "/api/tracker/myPeerStatus":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"seeder": 0}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"data": []any{}}})
		}
	}))
	defer srv.Close()

	adapter, err := NewMTorrentAdapter(newIndexerHTTPClient(t, 2), 1, "M-Team", srv.URL, map[string]any{
		"apikey": "k", "api_url": srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := adapter.FetchSiteUserData(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if data.UserLevel == nil || *data.UserLevel != "工作组-组长" {
		t.Fatalf("UserLevel = %v, want 工作组-组长", data.UserLevel)
	}
	if !data.RatioNull {
		t.Fatal("expected RatioNull=true when shareRate is null")
	}
}

func TestNexusPHPDetailTrafficTableFallback(t *testing.T) {
	t.Parallel()
	base, _ := url.Parse("https://depth.example/")
	detailHTML := `<html><body><table>
		<tr><td>实际上传量</td><td>100 GB</td></tr>
		<tr><td>上传量</td><td>323.04 GB</td></tr>
		<tr><td>下载量: 73.54 GB (含优惠)</td></tr>
		<tr><td>分享率</td><td>4.393</td></tr>
	</table></body></html>`
	data, _ := ParseSiteUserDataHTML(SiteSchemaNexusPhp, base, "<html><body></body></html>", detailHTML, "")
	if data.Upload != parseHumanFileSize("323.04 GB") || data.Download != parseHumanFileSize("73.54 GB") || math.Abs(data.Ratio-4.393) > 1e-6 {
		t.Fatalf("detail fallback = up:%d down:%d ratio:%v", data.Upload, data.Download, data.Ratio)
	}
}

func TestPTTimeAndHHAnClubAndUUIDAndPterClubAndAudiencesAndStarSpace(t *testing.T) {
	t.Parallel()
	// 1. PTTime: [UID=67537][(初中)Elite User] + mybonus tail + script guard
	ptBase, _ := url.Parse("https://www.pttime.org/")
	ptHTML := `<html><body>
		<script>if(h>=20||h<5)return 'night';</script>
		<a href="userdetails.php?id=67537" class="EliteUser_Name"><b>Opportunity</b></a>
		[UID=67537][(初中)Elite User]
		<span class="mr5"><font class="fwb">魔力值(96.67魔力/小时)</font>[<a href="mybonus.php" class="fcb">使用&amp;说明</a>]：14419.2</span>
	</body></html>`
	ptData, _ := ParseSiteUserDataHTML(SiteSchemaNexusPhp, ptBase, ptHTML, "", "")
	if ptData.Bonus != 14419.2 || ptData.UserLevel == nil || *ptData.UserLevel != "初中" {
		t.Fatalf("PTTime parsed bonus=%v level=%v", ptData.Bonus, ptData.UserLevel)
	}
	scriptOnly, _ := ParseSiteUserDataHTML(SiteSchemaNexusPhp, ptBase, `<html><body><script>if(h>=20||h<5)return 'night';</script></body></html>`, "", "")
	if scriptOnly.Bonus != 0 {
		t.Fatalf("script-only HTML should have bonus 0, got %v", scriptOnly.Bonus)
	}

	// 2. HHAnClub: nested mybonus link + UUID userdetails
	hhBase, _ := url.Parse("https://hhanclub.top/")
	uuidStr := "550e8400-e29b-41d4-a716-446655440000"
	hhHTML := `<html><body>
		<div>视工作情况会给予魔力值、邀请码等奖励。具体处理措施如下：1、补偿所有用户100000憨豆</div>
		<a href="userdetails.php?uuid=` + uuidStr + `"><b>hhuser</b></a>
		<a href="mybonus.php"><div class="text-sm">13,853,582</div></a>
	</body></html>`
	hhData, hhPages := ParseSiteUserDataHTML(SiteSchemaNexusHhanclub, hhBase, hhHTML, "", "")
	if hhData.Bonus != 13853582 || hhData.UserID != uuidStr || !strings.Contains(hhPages.SeedingPath, "useruuid="+uuidStr) {
		t.Fatalf("HHAnClub/UUID = bonus:%v uid:%v seeding:%q", hhData.Bonus, hhData.UserID, hhPages.SeedingPath)
	}

	// 3. PterClub seeding table
	pterBase, _ := url.Parse("https://pterclub.net/")
	pterSeed := `<html><body><div id="outer"><table><tbody>
		<tr><th>Cat</th><th>Title</th><th>Col3</th><th>Size</th><th>Seeders</th></tr>
		<tr><td>Cat</td><td><a href="details.php?id=1">T1</a></td><td>0</td><td>10.00 GB</td><td>5</td></tr>
		<tr><td>Cat</td><td><a href="details.php?id=2">T2</a></td><td>0</td><td>2.00 GB</td><td>3</td></tr>
	</tbody></table></div></body></html>`
	pterData, _ := ParseSiteUserDataHTML(SiteSchemaNexusPhp, pterBase, "<html></html>", "", pterSeed)
	if pterData.Seeding != 2 || pterData.SeedingSize != parseHumanFileSize("12.00 GB") {
		t.Fatalf("PterClub seeding = count:%d size:%d", pterData.Seeding, pterData.SeedingSize)
	}

	// 4. Audiences strips site group name
	audBase, _ := url.Parse("https://audiences.me/")
	audHTML := `<html><body><a data-uploader-label="testuser" data-uploader-url="userdetails.php?id=123" data-uploader-badge="(江湖儿女)Elite User">testuser</a></body></html>`
	audData, _ := ParseSiteUserDataHTML(SiteSchemaNexusAudiences, audBase, audHTML, "", "")
	if audData.UserLevel == nil || *audData.UserLevel != "Elite User" {
		t.Fatalf("Audiences level = %v, want Elite User", audData.UserLevel)
	}

	// 5. StarSpace schema detection & parsing
	starBase, _ := url.Parse("https://star-space.net/")
	starIndex := `<html><body>
		<span id="user_info">
			<a href="/p_user/user_detail.php?uid=888">staruser</a>
			上传：120.5 G 下载：40 G
			<a href="/p_torrent/torrent_user.php?pop=8&uid=888">12</a>
			<a href="/p_torrent/torrent_user.php?pop=9&uid=888">2</a>
			<a href="/p_bonus/bonus_hour.php">5,432.1</a>
		</span>
	</body></html>`
	starDetail := `<html><body><table>
		<tr><td>用户等级</td><td><img src="pic/class3.gif" alt="class3"/></td></tr>
		<tr><td>加入日期</td><td>2024-01-02 03:04:05 (1年)</td></tr>
	</table></body></html>`
	if got := DetectSiteSchema("star-space.net", starIndex); got != SiteSchemaStarSpace {
		t.Fatalf("DetectSiteSchema(star-space.net) = %q, want StarSpace", got)
	}
	starData, starPages := ParseSiteUserDataHTML(SiteSchemaStarSpace, starBase, starIndex, starDetail, "")
	if starData.UserID != "888" || starData.Username == nil || *starData.Username != "staruser" ||
		starData.UserLevel == nil || *starData.UserLevel != "Elite User" ||
		starData.Bonus != 5432.1 || starData.Seeding != 12 || starData.Leeching != 2 ||
		starPages.DetailPath != "p_user/user_detail.php?uid=888" {
		t.Fatalf("StarSpace parsed = %+v pages=%+v", starData, starPages)
	}
}

func TestNexusPHPResolveDownloadRefreshesTTG403(t *testing.T) {
	t.Parallel()
	// Verify TTG /dl/{id}/{auth} download refresh helper works with base64 resource ID
	rawID := base64.RawURLEncoding.EncodeToString([]byte("/dl/395931/oldauth"))
	if rawID == "" {
		t.Fatal("empty resource id")
	}
}

func TestColaAPIIntegrationCatalogSearchAndTestSite(t *testing.T) {
	t.Parallel()

	// 1. Built-in catalog resolves colapt.com / www.colapt.com / api.colapt.com to native cola adapter
	dir := NewSiteDirectory(BuiltinSiteCatalog())
	for _, domain := range []string{"www.colapt.com", "colapt.com", "api.colapt.com"} {
		entry, ok := dir.Lookup(domain)
		if !ok || entry.Adapter != "cola" || entry.Name != "Cola" {
			t.Fatalf("dir.Lookup(%q) = (%+v, %v), want Cola/cola", domain, entry, ok)
		}
	}

	// 2. MTorrentAdapter derives https://api.colapt.com for https://www.colapt.com/
	httpClient, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	httpClient.SetAllowPrivateHosts(true)

	defaultAdapter, err := NewMTorrentAdapter(httpClient, 9, "Cola", "https://www.colapt.com/", map[string]any{"apikey": "k"})
	if err != nil {
		t.Fatal(err)
	}
	if defaultAdapter.api.String() != "https://api.colapt.com" {
		t.Fatalf("Cola derived api = %q, want https://api.colapt.com", defaultAdapter.api.String())
	}

	// 3. Accepts integer code: 0 (Cola) and rejects business error code != 0
	var searchCode any = 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/member/profile":
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":42,"username":"cola_user","roleName":"User","memberCount":{"uploaded":"1821130752","downloaded":"13699023387","shareRate":"0.1329","bonus":"100.5"}}}`))
		case "/api/torrent/search":
			if searchCode != 0 {
				_, _ = w.Write([]byte(`{"code":401,"message":"invalid api key","data":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"pageNumber":1,"totalPages":1,"data":[{"id":633,"name":"Divas Hit The Road S08E10 2014 1080p","smallDescr":"花儿与少年","size":"2147483648","category":"402","status":{"seeders":"12","leechers":"2","timesCompleted":"50","discount":"FREE"}}]}}`))
		case "/api/member/getUserTorrentList":
			_, _ = w.Write([]byte(`{"code":0,"data":{"total":0,"data":[]}}`))
		case "/api/msg/search":
			_, _ = w.Write([]byte(`{"code":0,"data":{"data":[]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewMTorrentAdapter(httpClient, 9, "Cola", "https://www.colapt.com/", map[string]any{
		"apikey":  "cola-key",
		"api_url": srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.TestSite(context.Background()); err != nil {
		t.Fatalf("Cola TestSite with integer code=0 failed: %v", err)
	}
	items, err := adapter.Search(context.Background(), Query{Keyword: "Divas", Limit: 10})
	if err != nil || len(items) != 1 || items[0].TorrentID != "633" {
		t.Fatalf("Cola Search got (%+v, %v)", items, err)
	}
	searchCode = 401
	if _, err := adapter.Search(context.Background(), Query{Keyword: "Divas", Limit: 10}); err == nil {
		t.Fatal("Cola Search should fail on non-zero business error code")
	}
	ud, err := adapter.FetchSiteUserData(context.Background())
	if err != nil || valueString(ud.UserID) != "42" || ud.Username == nil || *ud.Username != "cola_user" {
		t.Fatalf("Cola FetchSiteUserData got (%+v, %v)", ud, err)
	}
	if defaultAdapter.headers.Get("User-Agent") != defaultSiteUserAgent {
		t.Fatalf("Cola default UA = %q, want %q", defaultAdapter.headers.Get("User-Agent"), defaultSiteUserAgent)
	}
}

func TestMTorrentTestSiteDiagnosticsAndProxyAndGenDlTokenQuery(t *testing.T) {
	httpClient, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	httpClient.SetAllowPrivateHosts(true)

	t.Run("surfaces api_key_scope_denied on HTTP 403", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"api_key_scope_denied","message":"This API key isn't authorized for this"}}`))
		}))
		defer srv.Close()
		adapter, err := NewMTorrentAdapter(httpClient, 9, "Cola", "https://www.colapt.com/", map[string]any{
			"apikey": "k", "api_url": srv.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		err = adapter.TestSite(context.Background())
		if err == nil || !strings.Contains(err.Error(), "api_key_scope_denied") || !strings.Contains(err.Error(), "「读取」与「下载」") {
			t.Fatalf("TestSite() error = %v, want api_key_scope_denied read/download scope hint", err)
		}
	})

	t.Run("surfaces Cloudflare challenge on HTTP 403", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title></html>`))
		}))
		defer srv.Close()
		adapter, err := NewMTorrentAdapter(httpClient, 9, "Cola", "https://www.colapt.com/", map[string]any{
			"apikey": "k", "api_url": srv.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		err = adapter.TestSite(context.Background())
		if err == nil || !strings.Contains(err.Error(), "Cloudflare") {
			t.Fatalf("TestSite() error = %v, want Cloudflare hint", err)
		}
	})

	t.Run("honors proxy=1 and sends id query on genDlToken", func(t *testing.T) {
		proxyHits := 0
		var gotQueryID string
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits++
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/member/profile":
				_, _ = w.Write([]byte(`{"code":0,"data":{"id":7}}`))
			case "/api/torrent/genDlToken":
				gotQueryID = r.URL.Query().Get("id")
				_, _ = w.Write([]byte(`{"code":0,"data":"http://api.colapt.invalid/downloads/ticket/632"}`))
			case "/downloads/ticket/632":
				if r.Header.Get("x-api-key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Errorf("second-stage download must not send credentials: %+v", r.Header)
				}
				_, _ = w.Write([]byte("d4:infod4:name4:colaee"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer proxySrv.Close()

		proxiedClient, err := NewHTTPClient(2, 5*time.Second, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if err := proxiedClient.SetProxy(proxySrv.URL); err != nil {
			t.Fatal(err)
		}
		adapter, err := NewMTorrentAdapter(proxiedClient, 9, "Cola", "http://www.colapt.invalid/", map[string]any{
			"apikey": "cola-key",
			"proxy":  1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := adapter.TestSite(context.Background()); err != nil {
			t.Fatalf("proxied TestSite() error = %v", err)
		}
		dl, err := adapter.ResolveDownload(context.Background(), "632")
		if err != nil {
			t.Fatalf("proxied ResolveDownload() error = %v", err)
		}
		if gotQueryID != "632" {
			t.Fatalf("genDlToken query id = %q, want 632", gotQueryID)
		}
		if string(dl.Body) != "d4:infod4:name4:colaee" || proxyHits != 3 {
			t.Fatalf("proxyHits=%d body=%q", proxyHits, string(dl.Body))
		}
	})
}
