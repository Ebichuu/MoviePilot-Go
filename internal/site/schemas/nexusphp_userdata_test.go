package schemas

import (
	"context"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func TestNexusPHPUserDataScopesToInfoBlockAndParsesZMPTFullMetrics(t *testing.T) {
	t.Parallel()

	// 模拟 ZMPT 首页：顶部或动态区包含其他用户的“获得 上传量 100 GB”噪声，
	// 而 #info_block 内标签（<font> / <a> / <img class="arrowup">）分隔标签与数值。
	indexHTML := `<!DOCTYPE html><html><body>
<div class="site-notice">动态：某人 抽奖获得 上传量 100 GB，下载量 50 GB，分享率 2.0</div>
<table id="info_block" class="mainouter"><tr><td>
  <span class="medium">
    欢迎回来, <span class="nowrap"><a href="userdetails.php?id=54321" class="Retiree_Name"><b>zm_owner</b></a></span>
    [<a href="logout.php">退出</a>]
    <font class="color_bonus">织梦币 </font>[<a href="mybonus.php">使用</a>]: 1,749,158.5
    <br />
    <font class="color_ratio">分享率:</font> <font color="#009900">44.366</font>
    <font class="color_uploaded">上传量:</font> 336.388 TB
    <font class="color_downloaded">下载量:</font> 7.582 TB
    <font class="color_active">当前活动:</font>
    <img class="arrowup" alt="Torrents seeding" title="当前做种" src="pic/trans.gif" />1220
    <img class="arrowdown" alt="Torrents leeching" title="当前下载" src="pic/trans.gif" />1
    <a href="messages.php">短讯</a> (2)
  </span>
</td></tr></table>
<div class="shoutbox">某人 获得 上传量 25 GB</div>
</body></html>`

	detailHTML := `<!DOCTYPE html><html><body>
<table>
  <tr><td class="rowhead">加入日期</td><td class="rowfollow">2025-08-31 21:58:09 (1年3个月前)</td></tr>
  <tr><td class="rowhead">等级</td><td class="rowfollow"><img alt="养老族" title="养老族" src="pic/retiree.gif" /></td></tr>
  <tr><td class="rowhead">传输</td><td class="rowfollow"><table><tr><td>分享率: 44.366</td><td>上传量: 336.388 TB</td><td>下载量: 7.582 TB</td></tr></table></td></tr>
  <tr><td class="rowhead">做种积分</td><td class="rowfollow">1,749,158.5</td></tr>
  <tr><td class="rowhead">当前活动</td><td class="rowfollow"><img class="arrowup" src="pic/trans.gif"/>1220 <img class="arrowdown" src="pic/trans.gif"/>1</td></tr>
</table>
<script>getusertorrentlistajax('54321', 'seeding', 'ka1');</script>
</body></html>`

	seedingAJAXHTML := `<div><b>1220</b> 条记录 | 总大小: 58.25 TB</div>
<table>
  <tr><td class="colhead">类型</td><td class="colhead">标题</td><td class="colhead">大小</td><td class="colhead">做种</td></tr>
  <tr><td>电影</td><td>Sample.1</td><td>10.00 GB</td><td>12</td></tr>
  <tr><td>电影</td><td>Sample.2</td><td>20.00 GB</td><td>5</td></tr>
</table>`

	tr, err := transport.New(4, 5*time.Second, 2<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
		switch {
		case strings.Contains(endpoint, "userdetails.php?id=54321"):
			return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Headers: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(detailHTML)}, nil
		case strings.Contains(endpoint, "getusertorrentlistajax.php?userid=54321&type=seeding"):
			return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Headers: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(seedingAJAXHTML)}, nil
		default:
			return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Headers: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(indexHTML)}, nil
		}
	}))
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}

	drv := &NexusPHPDriver{}
	ms := site.MergedSite{
		Def: site.Definition{ID: 75, Key: "zmpt", Name: "ZMPT", Schema: "NexusPHP", URLs: []string{"https://zmpt.cc/"}},
		Setting: site.UserSetting{
			SiteID: 75, Name: "ZMPT", Domain: "zmpt.cc", URL: "https://zmpt.cc/", Cookie: "c_secure_uid=54321",
		},
	}

	ud, err := drv.UserData(context.Background(), tr, ms)
	if err != nil {
		t.Fatalf("UserData() error = %v", err)
	}

	wantUpload := engine.ParseSize("336.388 TB")
	wantDownload := engine.ParseSize("7.582 TB")
	wantSeedingSize := engine.ParseSize("58.25 TB")
	if ud.Upload != wantUpload {
		t.Fatalf("Upload = %d, want %d (must not pick up shoutbox 100 GB)", ud.Upload, wantUpload)
	}
	if ud.Download != wantDownload {
		t.Fatalf("Download = %d, want %d", ud.Download, wantDownload)
	}
	if math.Abs(ud.Ratio-44.366) > 0.001 {
		t.Fatalf("Ratio = %v, want 44.366", ud.Ratio)
	}
	if ud.Seeding != 1220 || ud.Leeching != 1 {
		t.Fatalf("Seeding/Leeching = %d/%d, want 1220/1", ud.Seeding, ud.Leeching)
	}
	if ud.SeedingSize != wantSeedingSize {
		t.Fatalf("SeedingSize = %d, want %d", ud.SeedingSize, wantSeedingSize)
	}
	if math.Abs(ud.Bonus-1749158.5) > 0.01 {
		t.Fatalf("Bonus = %v, want 1749158.5", ud.Bonus)
	}
	if ud.JoinAt == nil || *ud.JoinAt != "2025-08-31 21:58:09" {
		t.Fatalf("JoinAt = %v, want 2025-08-31 21:58:09", ud.JoinAt)
	}
	if ud.UserLevel == nil || *ud.UserLevel != "养老族" {
		t.Fatalf("UserLevel = %v, want 养老族 (must override Retiree_Name fallback)", ud.UserLevel)
	}
	if ud.Username == nil || *ud.Username != "zm_owner" {
		t.Fatalf("Username = %v, want zm_owner", ud.Username)
	}
	if ud.MessageUnread != 2 {
		t.Fatalf("MessageUnread = %d, want 2", ud.MessageUnread)
	}
}

func TestNexusPHPUserDataFallbackToUserDetailsTableAndInfiniteRatio(t *testing.T) {
	t.Parallel()

	// 首页 #info_block 缺少流量与积分，全部从 userdetails.php 表格补齐；同时测试无限分享率。
	indexHTML := `<html><body>
<div id="info_block"><a href="userdetails.php?id=99" class="User_Name">fresh_user</a></div>
<div>公告：某人上传量 999 GB</div>
</body></html>`

	detailHTML := `<html><body>
<table>
  <tr><td class="rowhead">加入日期</td><td class="rowfollow">2026-01-02 03:04:05</td></tr>
  <tr><td class="rowhead">等级</td><td class="rowfollow">养老族</td></tr>
  <tr><td class="rowhead">上传量</td><td class="rowfollow">500.5 GB</td></tr>
  <tr><td class="rowhead">下载量</td><td class="rowfollow">0 B</td></tr>
  <tr><td class="rowhead">分享率</td><td class="rowfollow">无限</td></tr>
  <tr><td class="rowhead">做种积分</td><td class="rowfollow">88,888.8</td></tr>
  <tr><td class="rowhead">做种统计</td><td class="rowfollow">总做种数: 18 总做种体积: 1.25 TB</td></tr>
</table>
</body></html>`

	tr, err := transport.New(2, 5*time.Second, 1<<20, transport.WithRawDo(func(ctx context.Context, method, endpoint string, headers http.Header, body []byte, maxBodyBytes int64, timeout time.Duration, noRedirect bool) (transport.RawResponse, error) {
		if strings.Contains(endpoint, "userdetails.php") {
			return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Headers: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(detailHTML)}, nil
		}
		return transport.RawResponse{StatusCode: 200, FinalURL: endpoint, Headers: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(indexHTML)}, nil
	}))
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}

	drv := &NexusPHPDriver{}
	ms := site.MergedSite{
		Def:     site.Definition{ID: 75, Key: "zmpt", Name: "ZMPT", Schema: "NexusPHP", URLs: []string{"https://zmpt.cc/"}},
		Setting: site.UserSetting{SiteID: 75, Name: "ZMPT", Domain: "zmpt.cc", URL: "https://zmpt.cc/", Cookie: "uid=99"},
	}

	ud, err := drv.UserData(context.Background(), tr, ms)
	if err != nil {
		t.Fatalf("UserData() error = %v", err)
	}
	if ud.Upload != engine.ParseSize("500.5 GB") || ud.Download != 0 {
		t.Fatalf("Upload/Download = %d/%d", ud.Upload, ud.Download)
	}
	if !ud.RatioNull || ud.Ratio != 0 {
		t.Fatalf("expected infinite ratio (RatioNull=true, Ratio=0), got RatioNull=%v Ratio=%v", ud.RatioNull, ud.Ratio)
	}
	if math.Abs(ud.Bonus-88888.8) > 0.01 {
		t.Fatalf("Bonus = %v, want 88888.8", ud.Bonus)
	}
	if ud.Seeding != 18 || ud.SeedingSize != engine.ParseSize("1.25 TB") {
		t.Fatalf("Seeding/SeedingSize = %d/%d", ud.Seeding, ud.SeedingSize)
	}
	if ud.UserLevel == nil || *ud.UserLevel != "养老族" {
		t.Fatalf("UserLevel = %v, want 养老族", ud.UserLevel)
	}
	if ud.JoinAt == nil || *ud.JoinAt != "2026-01-02 03:04:05" {
		t.Fatalf("JoinAt = %v", ud.JoinAt)
	}
}
