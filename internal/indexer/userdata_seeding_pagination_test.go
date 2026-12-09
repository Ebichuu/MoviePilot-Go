package indexer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestNexusPHPModernSeedingTableAndPagination(t *testing.T) {
	t.Setenv("MOVIEPILOT_TIMEZONE", "Asia/Shanghai")

	var requestedPages []string
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.php":
			_, _ = w.Write([]byte(`<html><body>
				<table id="info_block"><tr><td>
					<a href="userdetails.php?id=23308" class="Retiree_Name"><b>Ebichu</b></a>
					分享率: 44.368 上传量: 336.363 TB 下载量: 7.581 TB
					当前活动: <img class="arrowup" src="pic/trans.gif" />3 <img class="arrowdown" src="pic/trans.gif" />0
					<a href="mybonus.php">电力值 1,094,468.2</a>
				</td></tr></table>
			</body></html>`))
		case "/userdetails.php":
			_, _ = w.Write([]byte(`<html><body>
				<table>
					<tr><td class="rowhead">加入日期</td><td class="rowfollow">2025-08-31 21:58:09 (1年前)</td></tr>
					<tr><td class="rowhead">等级</td><td class="rowfollow"><img alt="养老族" title="养老族" src="pic/12.gif" /></td></tr>
				</table>
			</body></html>`))
		case "/getusertorrentlistajax.php":
			page := r.URL.Query().Get("page")
			requestedPages = append(requestedPages, page)
			if page == "1" {
				_, _ = w.Write([]byte(`
					<table border="1">
						<tr>
							<td class="colhead">类型</td>
							<td class="colhead">标题</td>
							<td class="colhead">发布时间</td>
							<td class="colhead"><img class="size" src="pic/trans.gif" alt="size" title="大小" /></td>
							<td class="colhead"><img class="seeders" src="pic/trans.gif" alt="seeders" title="种子数" /></td>
						</tr>
						<tr>
							<td class="rowfollow">TV</td>
							<td class="rowfollow"><table class="torrentname"><tr><td class="embedded"><b> Ep03 </b></td><td class="embedded">Free</td></tr></table></td>
							<td class="rowfollow">2026-12-09<br/>20:00:00</td>
							<td class="rowfollow">2.00<br />GB</td>
							<td class="rowfollow">35</td>
						</tr>
					</table>`))
				return
			}
			_, _ = w.Write([]byte(`
				<div><div><b>3</b> 条记录 | 总大小：6.00 GB</div></div>
				<p class="nexus-pagination">
					<font class="gray"><b>1 - 2</b></font> |
					<a href="getusertorrentlistajax.php?page=1"><b>3 - 3</b></a>
				</p>
				<table border="1">
					<tr>
						<td class="colhead">类型</td>
						<td class="colhead">标题</td>
						<td class="colhead">发布时间</td>
						<td class="colhead"><img class="size" src="pic/trans.gif" alt="size" title="大小" /></td>
						<td class="colhead"><img class="seeders" src="pic/trans.gif" alt="seeders" title="种子数" /></td>
					</tr>
					<tr>
						<td class="rowfollow">TV</td>
						<td class="rowfollow"><table class="torrentname"><tr><td class="embedded"><a href="details.php?id=1"><b>Ep01</b></a></td><td class="embedded">Star</td></tr></table></td>
						<td class="rowfollow">2026-12-09<br/>18:23:39</td>
						<td class="rowfollow">1.50<br />GB</td>
						<td class="rowfollow">20</td>
					</tr>
					<tr>
						<td class="rowfollow">Movie</td>
						<td class="rowfollow"><a href="details.php?id=2"><b>MovieA</b></a></td>
						<td class="rowfollow">2026-12-09<br/>19:10:00</td>
						<td class="rowfollow">2.50<br />GB</td>
						<td class="rowfollow">12</td>
					</tr>
				</table>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	client := newIndexerHTTPClient(t, 4)
	client.SetAllowPrivateHosts(true)
	adapter, err := NewNexusPHPAdapter(client, 3, "ZMPT", serverURL, map[string]any{
		"cookie": "c_secure_uid=1; c_secure_pass=ok",
	})
	if err != nil {
		t.Fatalf("NewNexusPHPAdapter: %v", err)
	}

	got, err := adapter.FetchSiteUserData(t.Context())
	if err != nil {
		t.Fatalf("FetchSiteUserData: %v", err)
	}

	const gib = int64(1024 * 1024 * 1024)
	wantSize := int64(6) * gib
	if got.Seeding != 3 {
		t.Fatalf("Seeding = %d, want 3", got.Seeding)
	}
	if got.SeedingSize != wantSize {
		t.Fatalf("SeedingSize = %d, want %d", got.SeedingSize, wantSize)
	}
	wantInfo := [][]int64{
		{20, int64(1.5 * float64(gib))},
		{12, int64(2.5 * float64(gib))},
		{35, 2 * gib},
	}
	if !reflect.DeepEqual(got.SeedingInfo, wantInfo) {
		t.Fatalf("SeedingInfo = %#v, want %#v", got.SeedingInfo, wantInfo)
	}
	if len(requestedPages) != 2 {
		t.Fatalf("requestedPages = %#v, want 2 page calls", requestedPages)
	}
}

func TestNexusPHPSeedingSummaryFallbackWhenPageTruncated(t *testing.T) {
	htmlText := `<div><div><b>1218</b> 条记录 | 总大小：30.042 TB</div></div>
	<table>
		<tr>
			<td class="colhead">类型</td>
			<td class="colhead">标题</td>
			<td class="colhead">发布时间</td>
			<td class="colhead"><img class="size" title="大小" /></td>
			<td class="colhead"><img class="seeders" title="种子数" /></td>
		</tr>
		<tr>
			<td>TV</td><td>Demo</td><td>2026-12-09 18:00:00</td><td>1.00 GB</td><td>8</td>
		</tr>
	</table>`
	var data SiteUserData
	parseGenericSeedingTable(&data, htmlText, 2, 3)
	if data.Seeding != 1218 {
		t.Fatalf("Seeding = %d, want 1218", data.Seeding)
	}
	wantSummaryBytes := parseHumanFileSize("30.042 TB")
	if data.SeedingSize != wantSummaryBytes {
		t.Fatalf("SeedingSize = %d, want %d", data.SeedingSize, wantSummaryBytes)
	}
	if len(data.SeedingInfo) != 1 || data.SeedingInfo[0][0] != 8 {
		t.Fatalf("SeedingInfo = %#v", data.SeedingInfo)
	}
}

func TestMTorrentFetchSiteUserDataStatusSeedersAndEmptyPageGuard(t *testing.T) {
	var pageCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/member/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"id": 42, "username": "mt"}})
		case "/api/msg/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"data": []any{}}})
		case "/api/member/getUserTorrentList":
			pageCalls++
			if pageCalls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"data": []any{
					map[string]any{"torrent": map[string]any{
						"size":   "4096",
						"source": "1",
						"status": map[string]any{"seeders": "28"},
					}},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "data": map[string]any{"data": []any{}}})
		case "/api/tracker/myPeerStatus":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"seeder": "5", "leecher": "2"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter, err := NewMTorrentAdapter(newIndexerHTTPClient(t, 1), 1, "M-Team", "https://tracker.example.test", map[string]any{
		"api_url": server.URL, "apikey": "fixture-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := adapter.FetchSiteUserData(t.Context())
	if err != nil {
		t.Fatalf("FetchSiteUserData: %v", err)
	}
	if pageCalls != 2 {
		t.Fatalf("pageCalls = %d, want 2 (must stop on empty page)", pageCalls)
	}
	if got.Leeching != 2 || got.Seeding != 1 || got.SeedingSize != 4096 {
		t.Fatalf("unexpected mtorrent counts: %#v", got)
	}
	if !reflect.DeepEqual(got.SeedingInfo, [][]int64{{28, 4096}}) {
		t.Fatalf("SeedingInfo = %#v, want [[28 4096]]", got.SeedingInfo)
	}
}

func TestNexusPHPSearchPubdateUsesConfiguredTimezone(t *testing.T) {
	t.Setenv("MOVIEPILOT_TIMEZONE", "Asia/Shanghai")
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body>
			<table class="torrents">
				<tr>
					<td><img alt="电影 / Movies" /></td>
					<td><a href="details.php?id=101" title="Demo.Movie.2026.2160p">Demo.Movie.2026.2160p</a><a href="download.php?id=101">DL</a></td>
					<td>0</td>
					<td><span title="2026-12-10 00:04:14">5分钟前</span></td>
					<td>10.5 GB</td>
					<td>18</td>
					<td>2</td>
					<td>50</td>
				</tr>
			</table>
		</body></html>`))
	}))
	defer server.Close()

	client := newIndexerHTTPClient(t, 1)
	client.SetAllowPrivateHosts(true)
	adapter, err := NewNexusPHPAdapter(client, 3, "ZMPT", server.URL, map[string]any{
		"cookie": "c_secure_uid=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := adapter.Search(t.Context(), Query{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("Search: items=%#v err=%v", items, err)
	}
	formatted := items[0].PublishedAt.In(shanghai).Format("2006-01-02 15:04:05")
	if formatted != "2026-12-10 00:04:14" {
		t.Fatalf("PublishedAt in Asia/Shanghai = %q, want 2026-12-10 00:04:14", formatted)
	}
}
