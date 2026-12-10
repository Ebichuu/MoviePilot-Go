package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/app"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationhistory"
	"github.com/moviepilot-go/moviepilot-go/internal/siteflow"
)

const (
	bgSyncDiffSiteDomain        = "diff_bg_site_sync"
	bgSyncDiffMediaServerDomain = "diff_bg_mediaserver_sync"
	bgSyncDiffSiteUA            = "MoviePilot-BG-Parity/1.0"
	bgSyncDiffEmbyAPIKey        = "parity-bg-emby-key-2026"
	bgSyncDiffJellyfinAPIKey    = "parity-bg-jellyfin-key-2026"
)

// ============================================================================
// Shared Probe Wire Payloads (Python V2 <-> Go)
// ============================================================================

type bgSyncDiffSeedSite struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	URL      string `json:"url"`
	Pri      int    `json:"pri"`
	Cookie   string `json:"cookie"`
	UA       string `json:"ua"`
	Schema   string `json:"schema"`
	Adapter  string `json:"adapter"`
	Timeout  int    `json:"timeout"`
	IsActive bool   `json:"is_active"`
}

type bgSyncDiffSigninCase struct {
	ID            string `json:"id"`
	Domain        string `json:"domain"`
	URL           string `json:"url"`
	AttendanceURL string `json:"attendance_url"`
	Cookie        string `json:"cookie"`
	UA            string `json:"ua"`
	IsActive      bool   `json:"is_active"`
}

type bgSyncDiffSiteProbeInput struct {
	Mode        string                 `json:"mode"`
	SiteMessage bool                   `json:"site_message"`
	SeedSites   []bgSyncDiffSeedSite   `json:"seed_sites"`
	SigninCases []bgSyncDiffSigninCase `json:"signin_cases"`
}

type bgSyncDiffSigninSnap struct {
	Domain                  string `json:"domain"`
	Skipped                 bool   `json:"skipped"`
	TestOK                  bool   `json:"test_ok"`
	TestMessage             string `json:"test_message"`
	IndexLoggedIn           bool   `json:"index_logged_in"`
	IndexCheckedIn          bool   `json:"index_checked_in"`
	AttendanceStatusCode    int    `json:"attendance_status_code"`
	AttendanceLoggedIn      bool   `json:"attendance_logged_in"`
	AttendanceCheckedIn     bool   `json:"attendance_checked_in"`
	AttendanceAlreadySigned bool   `json:"attendance_already_signed"`
	Signed                  bool   `json:"signed"`
	StatSuccess             int    `json:"stat_success"`
	StatFail                int    `json:"stat_fail"`
	StatLstState            int    `json:"stat_lst_state"`
}

type bgSyncDiffUserDataSnap struct {
	Domain        string    `json:"domain"`
	Name          string    `json:"name"`
	Username      string    `json:"username"`
	UserID        string    `json:"userid"`
	UserLevel     string    `json:"user_level"`
	JoinAt        string    `json:"join_at"`
	Bonus         float64   `json:"bonus"`
	Upload        float64   `json:"upload"`
	Download      float64   `json:"download"`
	Ratio         float64   `json:"ratio"`
	Seeding       float64   `json:"seeding"`
	Leeching      float64   `json:"leeching"`
	SeedingSize   float64   `json:"seeding_size"`
	LeechingSize  float64   `json:"leeching_size"`
	SeedingInfo   [][]int64 `json:"seeding_info"`
	MessageUnread int       `json:"message_unread"`
	ErrMsg        string    `json:"err_msg"`
	UpdatedDay    string    `json:"updated_day"`
}

type bgSyncDiffNotificationSnap struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Link  string `json:"link"`
}

type bgSyncDiffSiteProbeOutput struct {
	OK              bool                            `json:"ok"`
	Error           string                          `json:"error,omitempty"`
	Traceback       string                          `json:"traceback,omitempty"`
	Mode            string                          `json:"mode,omitempty"`
	V2Version       string                          `json:"v2_version,omitempty"`
	PythonVersion   string                          `json:"python_version,omitempty"`
	StubNote        string                          `json:"stub_note,omitempty"`
	SigninResults   map[string]bgSyncDiffSigninSnap `json:"signin_results"`
	ParsedUserData  map[string]map[string]any       `json:"parsed_userdata"`
	DBUserData      []bgSyncDiffUserDataSnap        `json:"db_userdata"`
	RefreshedEvents []map[string]any                `json:"refreshed_events"`
	Notifications   []bgSyncDiffNotificationSnap    `json:"notifications"`
}

type bgSyncDiffMediaProbeInput struct {
	Mode               string           `json:"mode"`
	SeedSettings       map[string]any   `json:"seed_settings"`
	PhaseControlURLs   []string         `json:"phase_control_urls"`
	Phase3MediaServers []map[string]any `json:"phase3_media_servers,omitempty"`
}

type bgSyncDiffMediaItemSnap struct {
	Server        string           `json:"server"`
	Library       string           `json:"library"`
	ItemID        string           `json:"item_id"`
	ItemType      string           `json:"item_type"`
	Title         string           `json:"title"`
	OriginalTitle string           `json:"original_title"`
	Year          string           `json:"year"`
	TMDBID        int64            `json:"tmdbid"`
	IMDBID        string           `json:"imdbid"`
	TVDBID        string           `json:"tvdbid"`
	Path          string           `json:"path"`
	SeasonInfo    map[string][]int `json:"seasoninfo"`
}

type bgSyncDiffMediaProbeOutput struct {
	OK            bool                      `json:"ok"`
	Error         string                    `json:"error,omitempty"`
	Traceback     string                    `json:"traceback,omitempty"`
	Mode          string                    `json:"mode,omitempty"`
	V2Version     string                    `json:"v2_version,omitempty"`
	PythonVersion string                    `json:"python_version,omitempty"`
	Phase1Items   []bgSyncDiffMediaItemSnap `json:"phase1_items"`
	Phase2Items   []bgSyncDiffMediaItemSnap `json:"phase2_items"`
	Phase3Items   []bgSyncDiffMediaItemSnap `json:"phase3_items"`
}

// ============================================================================
// Shared Local Fake NexusPHP Site Cluster (Flow 4)
// ============================================================================

type bgSyncDiffNexusFixtureSet struct {
	alphaSrv       *httptest.Server
	betaSrv        *httptest.Server
	alreadySrv     *httptest.Server
	expiredSrv     *httptest.Server
	error500Srv    *httptest.Server
	unreachableURL string
	mu             sync.Mutex
	hitLog         map[string]int
}

func newBGSyncDiffNexusFixtureSet() *bgSyncDiffNexusFixtureSet {
	fs := &bgSyncDiffNexusFixtureSet{
		hitLog: make(map[string]int),
	}
	recordHit := func(tag string) {
		fs.mu.Lock()
		fs.hitLog[tag]++
		fs.mu.Unlock()
	}

	// 1) NexusAlpha: standard NexusPHP site with fresh signin, realistic #info_block,
	//    userdetails.php (rowhead/rowfollow + img@title class + join date),
	//    getusertorrentlistajax.php (seeding table), mybonus.php, and unread message count.
	fs.alphaSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordHit("alpha:" + r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !strings.Contains(r.Header.Get("Cookie"), "c_secure_uid=alpha_ok") {
			_, _ = io.WriteString(w, bgSyncDiffLoginHTML())
			return
		}
		switch r.URL.Path {
		case "/", "/index.php":
			_, _ = io.WriteString(w, `<!doctype html><html><head><title>NexusAlpha</title></head><body>
<table id="info_block"><tr><td>
欢迎回来, <span class="nowrap"><a href="userdetails.php?id=10086" class="PowerUser_Name"><b>AlphaUser</b></a></span>
[<a href="logout.php">退出</a>] [<a href="attendance.php">签到得魔力</a>]
服务器时间 (12:30)
<font class="color_bonus">魔力值 </font>[<a href="mybonus.php">使用</a>]: 12,345.6
<font class="color_ratio">分享率:</font> 4.520
<font class="color_uploaded">上传量:</font> 1.25 TB
<font class="color_downloaded">下载量:</font> 283.12 GB
<font class="color_active">当前活动:</font>
<img class="arrowup" alt="Torrents seeding" title="当前做种" src="pic/trans.gif" /> 3
<img class="arrowdown" alt="Torrents leeching" title="当前下载" src="pic/trans.gif" /> 2
<a href="messages.php">信息箱</a> (3)
</td></tr></table>
</body></html>`)
		case "/attendance.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="info_block"><a href="userdetails.php?id=10086"><b>AlphaUser</b></a> [<a href="logout.php">退出</a>] <a href="mybonus.php">12,370.6</a></div>
<div class="outer">这是您的第 15 次签到，已连续签到 5 天，本次签到获得 25 个魔力值。</div>
</body></html>`)
		case "/userdetails.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<table id="info_block"><a href="logout.php">退出</a></table>
<table class="main">
<tr><td class="rowhead">加入日期</td><td class="rowfollow">2022-05-15 10:20:30 (3年前)</td></tr>
<tr><td class="rowhead">等级</td><td class="rowfollow"><img alt="Power User" title="Power User" src="pic/pu.gif" /></td></tr>
<tr><td class="rowhead">魔力值</td><td class="rowfollow">12,345.6</td></tr>
</table>
</body></html>`)
		case "/getusertorrentlistajax.php":
			_, _ = io.WriteString(w, `<table class="torrents">
<tr><td class="colhead">类型</td><td class="colhead">标题</td><td class="colhead">大小</td><td class="colhead">在做种</td><td class="colhead">下载中</td></tr>
<tr><td>Movie</td><td>Dune.2021.2160p</td><td>10.50 GB</td><td><b><a href="#">12</a></b></td><td>1</td></tr>
<tr><td>TV</td><td>Andor.S01.1080p</td><td>2.25 GB</td><td><b><a href="#">5</a></b></td><td>0</td></tr>
<tr><td>Doc</td><td>Planet.Earth.1080p</td><td>512.00 MB</td><td><b><a href="#">8</a></b></td><td>2</td></tr>
</table>`)
		case "/mybonus.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body><a href="logout.php">退出</a><div>当前魔力值: 12,345.6</div></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))

	// 2) NexusBeta: realistic NexusPHP variant with:
	//    - site-wide "总上传量" / "总下载量" decoys before user stats,
	//    - low ratio (0.505) on non-VIP user (triggers low-ratio notification!),
	//    - bonus absent from index.php -> fallback to userdetails.php "魔力值" row,
	//    - plain <td> rows (no rowhead/rowfollow) + traditional Chinese "等級",
	//    - date-only join_at ("2023-11-01 (2年前)") -> normalized to "2023-11-01 00:00:00",
	//    - empty AJAX seeding response -> fallback to userdetails.php "做种统计".
	fs.betaSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordHit("beta:" + r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !strings.Contains(r.Header.Get("Cookie"), "c_secure_uid=beta_ok") {
			_, _ = io.WriteString(w, bgSyncDiffLoginHTML())
			return
		}
		switch r.URL.Path {
		case "/", "/index.php":
			_, _ = io.WriteString(w, `<!doctype html><html><head><title>NexusBeta</title></head><body>
<div class="site-stats">全站总上传量: 999.00 TB | 全站总下载量: 500.00 TB</div>
<table id="info_block"><tr><td>
<a href="userdetails.php?id=20480"><b>BetaUser</b></a>
[<a href="logout.php">退出</a>] [<a href="attendance.php">签到</a>]
魔力值: <a href="mybonus.php">使用</a>
分享率: 0.505
上传量: 50.50 GB
下载量: 100.00 GB
下载中: 1
<span class="msg"><a href="messages.php">信息箱</a> (0)</span>
</td></tr></table>
</body></html>`)
		case "/attendance.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="info_block"><a href="userdetails.php?id=20480"><b>BetaUser</b></a> [<a href="logout.php">退出</a>]</div>
<div>签到成功，获得魔力值 10</div>
</body></html>`)
		case "/userdetails.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<table>
<tr><td>加入日期</td><td>2023-11-01 (2年前)</td></tr>
<tr><td>等級</td><td>User</td></tr>
<tr><td>魔力值</td><td>8,765.4</td></tr>
<tr><td>做种统计</td><td>总做种数: 4 总做种体积: 25.50 GB</td></tr>
</table>
</body></html>`)
		case "/getusertorrentlistajax.php":
			_, _ = io.WriteString(w, `<div>暂无做种数据</div>`)
		case "/mybonus.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body><a href="logout.php">退出</a><div>当前魔力值: 8,765.4</div></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))

	// 3) NexusAlready: already signed in today.
	fs.alreadySrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordHit("already:" + r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !strings.Contains(r.Header.Get("Cookie"), "c_secure_uid=already_ok") {
			_, _ = io.WriteString(w, bgSyncDiffLoginHTML())
			return
		}
		switch r.URL.Path {
		case "/", "/index.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="info_block"><a href="userdetails.php?id=30001"><b>AlreadyUser</b></a> [<a href="logout.php">退出</a>] <span>[今日已签]</span> <a href="mybonus.php">500.0</a> 上传量: 10.00 GB 下载量: 5.00 GB 分享率: 2.00</div>
</body></html>`)
		case "/attendance.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<div id="info_block"><a href="userdetails.php?id=30001"><b>AlreadyUser</b></a> [<a href="logout.php">退出</a>]</div>
<div class="outer">您今天已经签到过了，请勿重复刷新。</div>
</body></html>`)
		case "/userdetails.php":
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<table>
<tr><td class="rowhead">加入日期</td><td class="rowfollow">2024-02-20 08:00:00 (1年前)</td></tr>
<tr><td class="rowhead">等级</td><td class="rowfollow">Elite User</td></tr>
</table>
</body></html>`)
		case "/getusertorrentlistajax.php":
			_, _ = io.WriteString(w, `<div></div>`)
		default:
			http.NotFound(w, r)
		}
	}))

	// 4) NexusExpired: invalid/expired cookie -> login page on every route.
	fs.expiredSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordHit("expired:" + r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, bgSyncDiffLoginHTML())
	}))

	// 5) NexusError500: returns HTTP 500 server error.
	fs.error500Srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordHit("error500:" + r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `<html><body>500 Internal Server Error</body></html>`)
	}))

	// 6) Unreachable site: allocate a loopback port and close immediately.
	tmpDead := httptest.NewServer(http.NotFoundHandler())
	fs.unreachableURL = tmpDead.URL
	tmpDead.Close()

	return fs
}

func bgSyncDiffLoginHTML() string {
	return `<!doctype html><html><head><title>Login</title></head><body>
<form method="post" action="takelogin.php">
<input type="text" name="username" />
<input type="password" name="password" />
<p>请先登录后继续访问</p>
</form></body></html>`
}

func (fs *bgSyncDiffNexusFixtureSet) Close() {
	if fs == nil {
		return
	}
	for _, srv := range []*httptest.Server{fs.alphaSrv, fs.betaSrv, fs.alreadySrv, fs.expiredSrv, fs.error500Srv} {
		if srv != nil {
			srv.Close()
		}
	}
}

func (fs *bgSyncDiffNexusFixtureSet) ResetHits() {
	fs.mu.Lock()
	fs.hitLog = make(map[string]int)
	fs.mu.Unlock()
}

func (fs *bgSyncDiffNexusFixtureSet) TotalHits() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	total := 0
	for _, n := range fs.hitLog {
		total += n
	}
	return total
}

func bgSyncDiffSiteInput(fs *bgSyncDiffNexusFixtureSet) bgSyncDiffSiteProbeInput {
	return bgSyncDiffSiteProbeInput{
		Mode:        "site_sync",
		SiteMessage: false,
		SeedSites: []bgSyncDiffSeedSite{
			{
				ID:       1,
				Name:     "NexusAlpha",
				Domain:   "alpha.example",
				URL:      fs.alphaSrv.URL + "/",
				Pri:      1,
				Cookie:   "c_secure_uid=alpha_ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: true,
			},
			{
				ID:       2,
				Name:     "NexusBeta",
				Domain:   "beta.example",
				URL:      fs.betaSrv.URL + "/",
				Pri:      2,
				Cookie:   "c_secure_uid=beta_ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: true,
			},
			{
				ID:       3,
				Name:     "NexusAlready",
				Domain:   "already.example",
				URL:      fs.alreadySrv.URL + "/",
				Pri:      3,
				Cookie:   "c_secure_uid=already_ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: true,
			},
			{
				ID:       4,
				Name:     "NexusExpired",
				Domain:   "expired.example",
				URL:      fs.expiredSrv.URL + "/",
				Pri:      4,
				Cookie:   "c_secure_uid=bad_cookie",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: true,
			},
			{
				ID:       5,
				Name:     "NexusError500",
				Domain:   "error500.example",
				URL:      fs.error500Srv.URL + "/",
				Pri:      5,
				Cookie:   "c_secure_uid=ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: true,
			},
			{
				ID:       6,
				Name:     "NexusUnreachable",
				Domain:   "down.example",
				URL:      fs.unreachableURL + "/",
				Pri:      6,
				Cookie:   "c_secure_uid=ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  2,
				IsActive: true,
			},
			{
				ID:       7,
				Name:     "NexusDisabled",
				Domain:   "disabled.example",
				URL:      fs.alphaSrv.URL + "/",
				Pri:      7,
				Cookie:   "c_secure_uid=alpha_ok",
				UA:       bgSyncDiffSiteUA,
				Schema:   "NexusPhp",
				Adapter:  "nexusphp",
				Timeout:  5,
				IsActive: false,
			},
		},
		SigninCases: []bgSyncDiffSigninCase{
			{
				ID:            "signin_fresh_success",
				Domain:        "alpha.example",
				URL:           fs.alphaSrv.URL + "/index.php",
				AttendanceURL: fs.alphaSrv.URL + "/attendance.php",
				Cookie:        "c_secure_uid=alpha_ok",
				UA:            bgSyncDiffSiteUA,
				IsActive:      true,
			},
			{
				ID:            "signin_already_signed",
				Domain:        "already.example",
				URL:           fs.alreadySrv.URL + "/index.php",
				AttendanceURL: fs.alreadySrv.URL + "/attendance.php",
				Cookie:        "c_secure_uid=already_ok",
				UA:            bgSyncDiffSiteUA,
				IsActive:      true,
			},
			{
				ID:            "signin_invalid_cookie",
				Domain:        "expired.example",
				URL:           fs.expiredSrv.URL + "/index.php",
				AttendanceURL: fs.expiredSrv.URL + "/attendance.php",
				Cookie:        "c_secure_uid=bad_cookie",
				UA:            bgSyncDiffSiteUA,
				IsActive:      true,
			},
			{
				ID:            "signin_http_500_failure",
				Domain:        "error500.example",
				URL:           fs.error500Srv.URL + "/index.php",
				AttendanceURL: fs.error500Srv.URL + "/attendance.php",
				Cookie:        "c_secure_uid=ok",
				UA:            bgSyncDiffSiteUA,
				IsActive:      true,
			},
			{
				ID:            "signin_unreachable_site",
				Domain:        "down.example",
				URL:           fs.unreachableURL + "/index.php",
				AttendanceURL: fs.unreachableURL + "/attendance.php",
				Cookie:        "c_secure_uid=ok",
				UA:            bgSyncDiffSiteUA,
				IsActive:      true,
			},
			{
				ID:            "signin_disabled_site",
				Domain:        "disabled.example",
				URL:           fs.alphaSrv.URL + "/index.php",
				AttendanceURL: fs.alphaSrv.URL + "/attendance.php",
				Cookie:        "c_secure_uid=alpha_ok",
				UA:            bgSyncDiffSiteUA,
				IsActive:      false,
			},
		},
	}
}

// ============================================================================
// Go Isolated SQLite Store for Site Sync (Flow 4)
// ============================================================================

type bgSyncDiffSiteSQLiteStore struct {
	db     *sql.DB
	mu     sync.Mutex
	tmpDir string
	sites  []database.Site
	notifs []bgSyncDiffNotificationSnap
}

func newBGSyncDiffSiteSQLiteStore(seed []bgSyncDiffSeedSite) (*bgSyncDiffSiteSQLiteStore, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-site-sqlite-*")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(tmpDir, "site_sync.db"))
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	schema := `
	CREATE TABLE IF NOT EXISTS site_userdata (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		domain TEXT NOT NULL,
		name TEXT NOT NULL,
		username TEXT,
		userid TEXT,
		user_level TEXT,
		join_at TEXT,
		bonus REAL NOT NULL DEFAULT 0,
		upload REAL NOT NULL DEFAULT 0,
		download REAL NOT NULL DEFAULT 0,
		ratio REAL NOT NULL DEFAULT 0,
		seeding REAL NOT NULL DEFAULT 0,
		leeching REAL NOT NULL DEFAULT 0,
		seeding_size REAL NOT NULL DEFAULT 0,
		leeching_size REAL NOT NULL DEFAULT 0,
		seeding_info TEXT NOT NULL DEFAULT '[]',
		message_unread INTEGER NOT NULL DEFAULT 0,
		message_unread_contents TEXT NOT NULL DEFAULT '[]',
		err_msg TEXT NOT NULL DEFAULT '',
		updated_day TEXT NOT NULL,
		updated_time TEXT NOT NULL
	);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	sites := make([]database.Site, 0, len(seed))
	for _, s := range seed {
		sites = append(sites, database.Site{
			ID:      s.ID,
			Name:    s.Name,
			Domain:  s.Domain,
			URL:     s.URL,
			Adapter: s.Adapter,
			Enabled: s.IsActive,
			Config: map[string]any{
				"cookie":  s.Cookie,
				"ua":      s.UA,
				"pri":     s.Pri,
				"timeout": s.Timeout,
			},
		})
	}
	return &bgSyncDiffSiteSQLiteStore{db: db, tmpDir: tmpDir, sites: sites}, nil
}

func (s *bgSyncDiffSiteSQLiteStore) Close() {
	if s.db != nil {
		_ = s.db.Close()
	}
	if s.tmpDir != "" {
		_ = os.RemoveAll(s.tmpDir)
	}
}

func (s *bgSyncDiffSiteSQLiteStore) ListSites(_ context.Context) ([]database.Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]database.Site, len(s.sites))
	copy(cp, s.sites)
	return cp, nil
}

func (s *bgSyncDiffSiteSQLiteStore) RuntimeSiteByID(_ context.Context, id int) (database.Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, site := range s.sites {
		if site.ID == id {
			return site, nil
		}
	}
	return database.Site{}, fmt.Errorf("site %d not found", id)
}

func (s *bgSyncDiffSiteSQLiteStore) UpdateSite(_ context.Context, updated database.Site) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.sites {
		if s.sites[i].ID == updated.ID {
			s.sites[i] = updated
			return nil
		}
	}
	return fmt.Errorf("site %d not found", updated.ID)
}

func bgSyncDiffLocation() *time.Location {
	for _, key := range []string{"MOVIEPILOT_TIMEZONE", "TZ"} {
		if tz := strings.TrimSpace(os.Getenv(key)); tz != "" {
			if loc, err := time.LoadLocation(tz); err == nil {
				return loc
			}
		}
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

func (s *bgSyncDiffSiteSQLiteStore) SaveSiteUserData(
	_ context.Context,
	domain string,
	name string,
	payload database.SiteUserData,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().In(bgSyncDiffLocation())
	day := now.Format("2006-01-02")
	tm := now.Format("15:04:05")
	errMsg := ""
	if payload.ErrMsg != nil {
		errMsg = *payload.ErrMsg
	}
	seedingJSON := "[]"
	if len(payload.SeedingInfo) > 0 && string(payload.SeedingInfo) != "null" {
		seedingJSON = string(payload.SeedingInfo)
	}
	msgJSON := "[]"
	if len(payload.MessageUnreadContents) > 0 && string(payload.MessageUnreadContents) != "null" {
		msgJSON = string(payload.MessageUnreadContents)
	}

	var existingID int64
	err := s.db.QueryRow(`SELECT id FROM site_userdata WHERE domain = ? AND updated_day = ? LIMIT 1`, domain, day).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.db.Exec(`
			INSERT INTO site_userdata (
				domain, name, username, userid, user_level, join_at,
				bonus, upload, download, ratio, seeding, leeching, seeding_size, leeching_size,
				seeding_info, message_unread, message_unread_contents, err_msg, updated_day, updated_time
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			domain, name, bgSyncDiffDerefStr(payload.Username), bgSyncDiffDerefStr(payload.UserID),
			bgSyncDiffDerefStr(payload.UserLevel), bgSyncDiffDerefStr(payload.JoinAt),
			bgSyncDiffDerefFloat(payload.Bonus), bgSyncDiffDerefFloat(payload.Upload),
			bgSyncDiffDerefFloat(payload.Download), bgSyncDiffDerefFloat(payload.Ratio),
			bgSyncDiffDerefFloat(payload.Seeding), bgSyncDiffDerefFloat(payload.Leeching),
			bgSyncDiffDerefFloat(payload.SeedingSize), bgSyncDiffDerefFloat(payload.LeechingSize),
			seedingJSON, bgSyncDiffDerefInt(payload.MessageUnread), msgJSON, errMsg, day, tm,
		)
		return err
	}
	if err != nil {
		return err
	}
	if errMsg != "" {
		return nil
	}
	_, err = s.db.Exec(`
		UPDATE site_userdata SET
			name=?, username=?, userid=?, user_level=?, join_at=?,
			bonus=?, upload=?, download=?, ratio=?, seeding=?, leeching=?, seeding_size=?, leeching_size=?,
			seeding_info=?, message_unread=?, message_unread_contents=?, err_msg=?, updated_time=?
		WHERE id=?`,
		name, bgSyncDiffDerefStr(payload.Username), bgSyncDiffDerefStr(payload.UserID),
		bgSyncDiffDerefStr(payload.UserLevel), bgSyncDiffDerefStr(payload.JoinAt),
		bgSyncDiffDerefFloat(payload.Bonus), bgSyncDiffDerefFloat(payload.Upload),
		bgSyncDiffDerefFloat(payload.Download), bgSyncDiffDerefFloat(payload.Ratio),
		bgSyncDiffDerefFloat(payload.Seeding), bgSyncDiffDerefFloat(payload.Leeching),
		bgSyncDiffDerefFloat(payload.SeedingSize), bgSyncDiffDerefFloat(payload.LeechingSize),
		seedingJSON, bgSyncDiffDerefInt(payload.MessageUnread), msgJSON, errMsg, tm, existingID,
	)
	return err
}

func (s *bgSyncDiffSiteSQLiteStore) SnapshotUserData() ([]bgSyncDiffUserDataSnap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
		SELECT domain, name, COALESCE(username,''), COALESCE(userid,''), COALESCE(user_level,''), COALESCE(join_at,''),
		       bonus, upload, download, ratio, seeding, leeching, seeding_size, leeching_size,
		       seeding_info, message_unread, err_msg, updated_day
		FROM site_userdata
		ORDER BY domain ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]bgSyncDiffUserDataSnap, 0)
	for rows.Next() {
		var row bgSyncDiffUserDataSnap
		var seedingRaw string
		if err := rows.Scan(
			&row.Domain, &row.Name, &row.Username, &row.UserID, &row.UserLevel, &row.JoinAt,
			&row.Bonus, &row.Upload, &row.Download, &row.Ratio, &row.Seeding, &row.Leeching,
			&row.SeedingSize, &row.LeechingSize, &seedingRaw, &row.MessageUnread, &row.ErrMsg, &row.UpdatedDay,
		); err != nil {
			return nil, err
		}
		row.SeedingInfo = [][]int64{}
		_ = json.Unmarshal([]byte(seedingRaw), &row.SeedingInfo)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *bgSyncDiffSiteSQLiteStore) PublishNotificationHistory(_ context.Context, plan notificationhistory.Plan) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifs = append(s.notifs, bgSyncDiffNotificationSnap{
		Title: bgSyncDiffDerefStr(plan.Title),
		Text:  bgSyncDiffDerefStr(plan.Text),
		Link:  bgSyncDiffDerefStr(plan.Link),
	})
	return true, nil
}

type bgSyncDiffNoopSender struct{}

func (bgSyncDiffNoopSender) Send(_ context.Context, _ notification.Message) error { return nil }

func bgSyncDiffDerefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func bgSyncDiffDerefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func bgSyncDiffDerefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// ============================================================================
// Go Runner for Flow 4 (Site Signin + Site Userdata Refresh)
// ============================================================================

func bgSyncDiffRunGoSiteSync(input bgSyncDiffSiteProbeInput) (bgSyncDiffSiteProbeOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := newBGSyncDiffSiteSQLiteStore(input.SeedSites)
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, err
	}
	defer store.Close()

	httpClient, err := indexer.NewHTTPClient(4, 3*time.Second, 2<<20)
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, err
	}
	httpClient.SetAllowPrivateHosts(true)

	buildAdapter := func(site database.Site) (indexer.Adapter, error) {
		return indexer.NewAdapterFromConfig(httpClient, site.ID, site.Name, site.URL, site.Adapter, site.Config)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Part A: Run Go's real background SiteSigninRunner (`internal/app/site_signin.go`)
	// AND direct `HTTPClient.SignInSite` to capture AlreadySigned + exact error classification.
	updater := siteflow.NewCookieUpdater(store, buildAdapter)
	signinRunner := app.NewSiteSigninRunner(store, updater, httpClient, logger)
	sweepReport, err := signinRunner.SigninEnabledSites(ctx)
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, fmt.Errorf("Go SigninEnabledSites failed: %w", err)
	}

	sweepByDomain := make(map[string]struct {
		status string
		reason string
	})
	siteByID := make(map[int]bgSyncDiffSeedSite)
	for _, s := range input.SeedSites {
		siteByID[s.ID] = s
	}
	for _, item := range sweepReport.Items {
		if s, ok := siteByID[item.SiteID]; ok {
			sweepByDomain[s.Domain] = struct {
				status string
				reason string
			}{status: item.Status, reason: item.Reason}
		}
	}

	signinResults := make(map[string]bgSyncDiffSigninSnap, len(input.SigninCases))
	for _, c := range input.SigninCases {
		sw := sweepByDomain[c.Domain]
		if !c.IsActive {
			signinResults[c.ID] = bgSyncDiffSigninSnap{
				Domain:      c.Domain,
				Skipped:     sw.status == "skipped",
				TestOK:      false,
				TestMessage: sw.reason,
				Signed:      false,
			}
			continue
		}

		outcome, signErr := httpClient.SignInSite(ctx, indexer.SiteSignInRequest{
			URL:       c.URL,
			Adapter:   "nexusphp",
			Cookie:    c.Cookie,
			UserAgent: c.UA,
		})

		// Run real NexusPHPAdapter.TestSite for connectivity parity with V2 SiteChain.test.
		testOK := false
		testMsg := ""
		if adapter, aErr := indexer.NewNexusPHPAdapter(httpClient, 1, c.Domain, c.URL, map[string]any{
			"cookie": c.Cookie,
			"ua":     c.UA,
		}); aErr == nil {
			if tErr := adapter.TestSite(ctx); tErr == nil {
				testOK = true
				testMsg = "连接成功"
			} else {
				testMsg = tErr.Error()
			}
		} else {
			testMsg = aErr.Error()
		}

		signed := signErr == nil && outcome.Signed && sw.status == "signed"
		signinResults[c.ID] = bgSyncDiffSigninSnap{
			Domain:                  c.Domain,
			Skipped:                 sw.status == "skipped",
			TestOK:                  testOK,
			TestMessage:             testMsg,
			AttendanceLoggedIn:      signErr == nil,
			AttendanceCheckedIn:     signErr == nil && outcome.Signed,
			AttendanceAlreadySigned: signErr == nil && outcome.AlreadySigned,
			Signed:                  signed,
		}
	}

	// Part B: Run Go's real background SiteUserDataRefresher (`internal/app/site_userdata_refresh.go`).
	coord, err := indexer.NewCoordinator(4)
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, err
	}
	effects, err := siteflow.NewService(store, bgSyncDiffNoopSender{}, nil, logger)
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, err
	}
	bus := events.New(logger, 32)
	var eventsMu sync.Mutex
	var refreshedEvents []map[string]any
	bus.Subscribe("parity", func(_ context.Context, ev events.Event) {
		if ev.Type == events.TypeSiteRefreshed {
			eventsMu.Lock()
			refreshedEvents = append(refreshedEvents, ev.Payload)
			eventsMu.Unlock()
		}
	})

	refresher := app.NewSiteUserDataRefresher(store, coord, buildAdapter, effects, bus, input.SiteMessage, logger)
	if err := refresher.HandleSiteUserDataRefresh(ctx); err != nil {
		bus.Close()
		return bgSyncDiffSiteProbeOutput{}, fmt.Errorf("Go HandleSiteUserDataRefresh failed: %w", err)
	}
	bus.Close()

	dbRows, err := store.SnapshotUserData()
	if err != nil {
		return bgSyncDiffSiteProbeOutput{}, err
	}

	store.mu.Lock()
	notifs := append([]bgSyncDiffNotificationSnap(nil), store.notifs...)
	store.mu.Unlock()

	return bgSyncDiffSiteProbeOutput{
		OK:              true,
		Mode:            "site_sync",
		SigninResults:   signinResults,
		DBUserData:      dbRows,
		RefreshedEvents: refreshedEvents,
		Notifications:   notifs,
	}, nil
}

// ============================================================================
// Shared Local Fake Emby / Jellyfin HTTP Servers (Flow 5)
// ============================================================================

type bgSyncDiffFakeMediaServer struct {
	server     *httptest.Server
	serverType string
	serverID   string
	userID     string
	mu         sync.Mutex
	phase      int
	hits       int
}

func newBGSyncDiffFakeMediaServer(serverType, serverID, userID string) *bgSyncDiffFakeMediaServer {
	f := &bgSyncDiffFakeMediaServer{
		serverType: serverType,
		serverID:   serverID,
		userID:     userID,
		phase:      1,
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *bgSyncDiffFakeMediaServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *bgSyncDiffFakeMediaServer) URL() string {
	return f.server.URL
}

func (f *bgSyncDiffFakeMediaServer) SetPhase(phase int) {
	f.mu.Lock()
	f.phase = phase
	f.mu.Unlock()
}

func (f *bgSyncDiffFakeMediaServer) ResetHits() {
	f.mu.Lock()
	f.hits = 0
	f.mu.Unlock()
}

func (f *bgSyncDiffFakeMediaServer) Hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

func (f *bgSyncDiffFakeMediaServer) currentCatalog() (
	views []map[string]any,
	byParent map[string][]map[string]any,
	byID map[string]map[string]any,
	episodes map[string][]map[string]any,
) {
	f.mu.Lock()
	phase := f.phase
	f.mu.Unlock()

	prefix := f.serverType
	views = []map[string]any{
		{"Id": prefix + "-lib-movies", "Name": "Movies", "CollectionType": "movies", "Path": "/media/movies", "ServerId": f.serverID},
		{"Id": prefix + "-lib-tv", "Name": "TV Shows", "CollectionType": "tvshows", "Path": "/media/tv", "ServerId": f.serverID},
		{"Id": prefix + "-lib-hidden", "Name": "Private", "CollectionType": "movies", "Path": "/media/private", "ServerId": f.serverID},
	}

	movieDune := map[string]any{
		"Id":             prefix + "-mov-1",
		"Name":           "沙丘",
		"OriginalTitle":  "Dune",
		"Type":           "Movie",
		"ProductionYear": 2021,
		"ParentId":       prefix + "-lib-movies",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/Dune (2021)/Dune.2021.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "438631", "Imdb": "tt1160419"},
	}
	movieOld := map[string]any{
		"Id":             prefix + "-mov-old",
		"Name":           "黑客帝国",
		"OriginalTitle":  "The Matrix",
		"Type":           "Movie",
		"ProductionYear": 1999,
		"ParentId":       prefix + "-lib-movies",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/The Matrix (1999)/Matrix.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "603", "Imdb": "tt0133093"},
	}
	movieArrival := map[string]any{
		"Id":             prefix + "-mov-nested",
		"Name":           "降临",
		"OriginalTitle":  "Arrival",
		"Type":           "Movie",
		"ProductionYear": 2016,
		"ParentId":       prefix + "-folder-scifi",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/SciFi/Arrival (2016)/Arrival.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "329865", "Imdb": "tt2543164"},
	}
	movieNew := map[string]any{
		"Id":             prefix + "-mov-new",
		"Name":           "星际穿越",
		"OriginalTitle":  "Interstellar",
		"Type":           "Movie",
		"ProductionYear": 2014,
		"ParentId":       prefix + "-lib-movies",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/Interstellar (2014)/Interstellar.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "157336", "Imdb": "tt0816692"},
	}
	movieBrokenTMDB := map[string]any{
		"Id":             prefix + "-mov-bad-tmdb",
		"Name":           "Broken Metadata",
		"OriginalTitle":  "Broken Metadata",
		"Type":           "Movie",
		"ProductionYear": 2020,
		"ParentId":       prefix + "-lib-movies",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/Broken/broken.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "not-an-integer"},
	}
	movieNoTMDB := map[string]any{
		"Id":             prefix + "-mov-notmdb",
		"Name":           "肖申克的救赎",
		"OriginalTitle":  "The Shawshank Redemption",
		"Type":           "Movie",
		"ProductionYear": 1994,
		"ParentId":       prefix + "-lib-movies",
		"ServerId":       f.serverID,
		"Path":           "/media/movies/Shawshank (1994)/Shawshank.mkv",
		"ProviderIds":    map[string]string{"Imdb": "tt0111161"},
	}
	folderSciFi := map[string]any{
		"Id":       prefix + "-folder-scifi",
		"Name":     "SciFi",
		"Type":     "Folder",
		"ParentId": prefix + "-lib-movies",
		"ServerId": f.serverID,
	}
	seriesAndor := map[string]any{
		"Id":             prefix + "-tv-1",
		"Name":           "安多",
		"OriginalTitle":  "Andor",
		"Type":           "Series",
		"ProductionYear": 2022,
		"ParentId":       prefix + "-lib-tv",
		"ServerId":       f.serverID,
		"Path":           "/media/tv/Andor (2022)",
		"ProviderIds":    map[string]string{"Tmdb": "83867", "Imdb": "tt9253284", "Tvdb": "391065"},
	}
	movieHidden := map[string]any{
		"Id":             prefix + "-mov-hidden",
		"Name":           "私密影片",
		"OriginalTitle":  "Hidden Film",
		"Type":           "Movie",
		"ProductionYear": 2023,
		"ParentId":       prefix + "-lib-hidden",
		"ServerId":       f.serverID,
		"Path":           "/media/private/Hidden.mkv",
		"ProviderIds":    map[string]string{"Tmdb": "999001"},
	}

	var movieLibItems []map[string]any
	var andorEpisodes []map[string]any
	if phase == 1 {
		movieLibItems = []map[string]any{folderSciFi, movieDune, movieOld, movieNoTMDB, movieBrokenTMDB}
		andorEpisodes = []map[string]any{
			{"Id": prefix + "-ep-001", "ParentIndexNumber": 0, "IndexNumber": 1},
			{"Id": prefix + "-ep-103", "ParentIndexNumber": 1, "IndexNumber": 3},
			{"Id": prefix + "-ep-101", "ParentIndexNumber": 1, "IndexNumber": 1},
			{"Id": prefix + "-ep-102", "ParentIndexNumber": 1, "IndexNumber": 2},
			{"Id": prefix + "-ep-202", "ParentIndexNumber": 2, "IndexNumber": 2},
			{"Id": prefix + "-ep-201", "ParentIndexNumber": 2, "IndexNumber": 1},
		}
	} else {
		// Phase 2: movieOld removed, movieNew added, Andor S02E03 added.
		movieLibItems = []map[string]any{folderSciFi, movieDune, movieNew, movieNoTMDB, movieBrokenTMDB}
		andorEpisodes = []map[string]any{
			{"Id": prefix + "-ep-001", "ParentIndexNumber": 0, "IndexNumber": 1},
			{"Id": prefix + "-ep-103", "ParentIndexNumber": 1, "IndexNumber": 3},
			{"Id": prefix + "-ep-101", "ParentIndexNumber": 1, "IndexNumber": 1},
			{"Id": prefix + "-ep-102", "ParentIndexNumber": 1, "IndexNumber": 2},
			{"Id": prefix + "-ep-202", "ParentIndexNumber": 2, "IndexNumber": 2},
			{"Id": prefix + "-ep-201", "ParentIndexNumber": 2, "IndexNumber": 1},
			{"Id": prefix + "-ep-203", "ParentIndexNumber": 2, "IndexNumber": 3},
		}
	}

	byParent = map[string][]map[string]any{
		prefix + "-lib-movies":   movieLibItems,
		prefix + "-folder-scifi": {movieArrival},
		prefix + "-lib-tv":       {seriesAndor},
		prefix + "-lib-hidden":   {movieHidden},
	}

	byID = map[string]map[string]any{
		prefix + "-mov-1":      movieDune,
		prefix + "-mov-nested": movieArrival,
		prefix + "-mov-notmdb": movieNoTMDB,
		prefix + "-tv-1":       seriesAndor,
		prefix + "-mov-hidden": movieHidden,
	}
	if phase == 1 {
		byID[prefix+"-mov-old"] = movieOld
	} else {
		byID[prefix+"-mov-new"] = movieNew
	}

	episodes = map[string][]map[string]any{
		prefix + "-tv-1": andorEpisodes,
	}
	return views, byParent, byID, episodes
}

func (f *bgSyncDiffFakeMediaServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_parity_phase" {
		if p, err := strconv.Atoi(r.URL.Query().Get("phase")); err == nil && (p == 1 || p == 2) {
			f.SetPhase(p)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}

	f.mu.Lock()
	f.hits++
	f.mu.Unlock()

	p := strings.TrimPrefix(r.URL.Path, "/emby")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json")
	views, byParent, byID, episodes := f.currentCatalog()

	switch {
	case p == "/System/Info":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":                     f.serverID,
			"ServerName":             f.serverType,
			"Version":                "4.8.10",
			"ProductName":            f.serverType,
			"StartupWizardCompleted": true,
		})
	case p == "/Users":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Id":     f.userID,
				"Name":   "admin",
				"Policy": map[string]any{"IsAdministrator": true, "EnableAllFolders": true},
			},
		})
	case p == "/Users/Query":
		_ = json.NewEncoder(w).Encode(map[string]any{"TotalRecordCount": 1})
	case p == "/Items/Counts":
		_ = json.NewEncoder(w).Encode(map[string]any{"MovieCount": 4, "SeriesCount": 1, "EpisodeCount": 5})
	case p == "/Library/SelectableMediaFolders":
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Views"):
		_ = json.NewEncoder(w).Encode(map[string]any{"Items": views})
	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Items"):
		parentID := q.Get("ParentId")
		if q.Get("Limit") == "0" && strings.EqualFold(q.Get("Recursive"), "true") {
			count := len(byParent[parentID])
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}, "TotalRecordCount": count, "StartIndex": 0})
			return
		}
		items := byParent[parentID]
		if items == nil {
			items = []map[string]any{}
		}
		start, _ := strconv.Atoi(q.Get("StartIndex"))
		limit, _ := strconv.Atoi(q.Get("Limit"))
		slice := items
		if start >= len(items) {
			slice = []map[string]any{}
		} else if start > 0 {
			slice = items[start:]
		}
		if limit > 0 && len(slice) > limit {
			slice = slice[:limit]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            slice,
			"TotalRecordCount": len(items),
			"StartIndex":       start,
		})
	case strings.HasPrefix(p, "/Users/") && strings.Contains(p, "/Items/"):
		parts := strings.Split(p, "/Items/")
		if len(parts) == 2 {
			if item, ok := byID[parts[1]]; ok {
				_ = json.NewEncoder(w).Encode(item)
				return
			}
		}
		http.NotFound(w, r)
	case strings.HasPrefix(p, "/Shows/") && strings.HasSuffix(p, "/Episodes"):
		seriesID := strings.TrimSuffix(strings.TrimPrefix(p, "/Shows/"), "/Episodes")
		eps := episodes[seriesID]
		if eps == nil {
			eps = []map[string]any{}
		}
		start, _ := strconv.Atoi(q.Get("StartIndex"))
		limit, _ := strconv.Atoi(q.Get("Limit"))
		slice := eps
		if start >= len(eps) {
			slice = []map[string]any{}
		} else if start > 0 {
			slice = eps[start:]
		}
		if limit > 0 && len(slice) > limit {
			slice = slice[:limit]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            slice,
			"TotalRecordCount": len(eps),
			"StartIndex":       start,
		})
	default:
		http.NotFound(w, r)
	}
}

// ============================================================================
// Go Isolated SQLite Store for MediaServer Sync (Flow 5)
// ============================================================================

type bgSyncDiffMediaSQLiteStore struct {
	db     *sql.DB
	mu     sync.Mutex
	tmpDir string
}

func newBGSyncDiffMediaSQLiteStore() (*bgSyncDiffMediaSQLiteStore, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-bg-ms-sqlite-*")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(tmpDir, "mediaserver_sync.db"))
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	schema := `
	CREATE TABLE IF NOT EXISTS media_server_items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		server TEXT NOT NULL,
		library TEXT,
		item_id TEXT NOT NULL,
		item_type TEXT NOT NULL,
		title TEXT,
		original_title TEXT,
		year TEXT,
		tmdbid INTEGER,
		imdbid TEXT,
		tvdbid TEXT,
		path TEXT,
		seasoninfo TEXT NOT NULL DEFAULT '{}',
		lst_mod_date TEXT,
		UNIQUE(server, item_id)
	);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	return &bgSyncDiffMediaSQLiteStore{db: db, tmpDir: tmpDir}, nil
}

func (s *bgSyncDiffMediaSQLiteStore) Close() {
	if s.db != nil {
		_ = s.db.Close()
	}
	if s.tmpDir != "" {
		_ = os.RemoveAll(s.tmpDir)
	}
}

func (s *bgSyncDiffMediaSQLiteStore) UpsertMediaServerItem(_ context.Context, item mediaserver.Item) error {
	if !item.Valid() {
		return mediaserver.ErrInvalidItem
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seasonMap := make(map[string][]int, len(item.SeasonInfo))
	for season, eps := range item.SeasonInfo {
		cp := make([]int, len(eps))
		copy(cp, eps)
		sort.Ints(cp)
		seasonMap[strconv.Itoa(season)] = cp
	}
	seasonJSON, err := json.Marshal(seasonMap)
	if err != nil {
		return err
	}
	var tmdbID any
	if item.TMDBID > 0 {
		tmdbID = item.TMDBID
	}
	_, err = s.db.Exec(`
		INSERT INTO media_server_items (
			server, library, item_id, item_type, title, original_title, year,
			tmdbid, imdbid, tvdbid, path, seasoninfo, lst_mod_date
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(server, item_id) DO UPDATE SET
			library=excluded.library,
			item_type=excluded.item_type,
			title=excluded.title,
			original_title=excluded.original_title,
			year=excluded.year,
			tmdbid=excluded.tmdbid,
			imdbid=excluded.imdbid,
			tvdbid=excluded.tvdbid,
			path=excluded.path,
			seasoninfo=excluded.seasoninfo,
			lst_mod_date=excluded.lst_mod_date`,
		strings.TrimSpace(item.Server), item.Library, strings.TrimSpace(item.ItemID),
		item.ItemType, item.Title, item.OriginalTitle, item.Year,
		tmdbID, item.IMDBID, item.TVDBID, item.Path, string(seasonJSON),
		strings.TrimSpace(item.LstModDate),
	)
	return err
}

func (s *bgSyncDiffMediaSQLiteStore) DeleteStaleMediaServerItems(_ context.Context, server, syncTime string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`DELETE FROM media_server_items WHERE server = ? AND (lst_mod_date IS NULL OR lst_mod_date <> ?)`,
		strings.TrimSpace(server), strings.TrimSpace(syncTime),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *bgSyncDiffMediaSQLiteStore) DeleteExcludedMediaServerItems(_ context.Context, servers []string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(servers) == 0 {
		res, err := s.db.Exec(`DELETE FROM media_server_items`)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	placeholders := make([]string, len(servers))
	args := make([]any, len(servers))
	for i, srv := range servers {
		placeholders[i] = "?"
		args[i] = strings.TrimSpace(srv)
	}
	res, err := s.db.Exec(
		`DELETE FROM media_server_items WHERE server IS NULL OR server NOT IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *bgSyncDiffMediaSQLiteStore) FindMediaServerItemID(_ context.Context, _ mediaserver.Query) (string, bool, error) {
	return "", false, nil
}

func (s *bgSyncDiffMediaSQLiteStore) SnapshotItems() ([]bgSyncDiffMediaItemSnap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
		SELECT server, COALESCE(library,''), item_id, item_type, COALESCE(title,''),
		       COALESCE(original_title,''), COALESCE(year,''), COALESCE(tmdbid,0),
		       COALESCE(imdbid,''), COALESCE(tvdbid,''), COALESCE(path,''), COALESCE(seasoninfo,'{}')
		FROM media_server_items
		ORDER BY server ASC, item_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]bgSyncDiffMediaItemSnap, 0)
	for rows.Next() {
		var row bgSyncDiffMediaItemSnap
		var seasonRaw string
		if err := rows.Scan(
			&row.Server, &row.Library, &row.ItemID, &row.ItemType, &row.Title,
			&row.OriginalTitle, &row.Year, &row.TMDBID, &row.IMDBID, &row.TVDBID,
			&row.Path, &seasonRaw,
		); err != nil {
			return nil, err
		}
		row.SeasonInfo = map[string][]int{}
		_ = json.Unmarshal([]byte(seasonRaw), &row.SeasonInfo)
		for k := range row.SeasonInfo {
			sort.Ints(row.SeasonInfo[k])
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ============================================================================
// Go Runner for Flow 5 (MediaServer Library Sync)
// ============================================================================

func bgSyncDiffMediaInput(embySrv, jfSrv *bgSyncDiffFakeMediaServer) bgSyncDiffMediaProbeInput {
	embyConf := map[string]any{
		"name":    "emby",
		"type":    "emby",
		"enabled": true,
		"config": map[string]any{
			"host":     embySrv.URL(),
			"apikey":   bgSyncDiffEmbyAPIKey,
			"username": "admin",
		},
		"sync_libraries": []string{"emby-lib-movies", "emby-lib-tv"},
	}
	jfConf := map[string]any{
		"name":    "jellyfin",
		"type":    "jellyfin",
		"enabled": true,
		"config": map[string]any{
			"host":     jfSrv.URL(),
			"apikey":   bgSyncDiffJellyfinAPIKey,
			"username": "admin",
		},
		"sync_libraries": []string{"all"},
	}
	jfDisabled := map[string]any{
		"name":    "jellyfin",
		"type":    "jellyfin",
		"enabled": false,
		"config": map[string]any{
			"host":     jfSrv.URL(),
			"apikey":   bgSyncDiffJellyfinAPIKey,
			"username": "admin",
		},
		"sync_libraries": []string{"all"},
	}
	return bgSyncDiffMediaProbeInput{
		Mode: "mediaserver_sync",
		SeedSettings: map[string]any{
			"MediaServers": []map[string]any{embyConf, jfConf},
		},
		PhaseControlURLs:   []string{embySrv.URL() + "/_parity_phase", jfSrv.URL() + "/_parity_phase"},
		Phase3MediaServers: []map[string]any{embyConf, jfDisabled},
	}
}

func bgSyncDiffRunGoMediaServerSync(embySrv, jfSrv *bgSyncDiffFakeMediaServer) (bgSyncDiffMediaProbeOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := newBGSyncDiffMediaSQLiteStore()
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}
	defer store.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	phase12Snapshot := mediaconfig.Snapshot{
		Servers: []mediaconfig.Server{
			{
				ID:            "bg-parity-emby-1",
				Name:          "emby",
				Type:          "emby",
				Enabled:       true,
				SyncLibraries: []string{"emby-lib-movies", "emby-lib-tv"},
				Config: mediaconfig.Config{
					Host:     embySrv.URL(),
					APIKey:   bgSyncDiffEmbyAPIKey,
					Username: "admin",
				},
			},
			{
				ID:            "bg-parity-jf-1",
				Name:          "jellyfin",
				Type:          "jellyfin",
				Enabled:       true,
				SyncLibraries: []string{"all"},
				Config: mediaconfig.Config{
					Host:     jfSrv.URL(),
					APIKey:   bgSyncDiffJellyfinAPIKey,
					Username: "admin",
				},
			},
		},
	}

	rt, err := app.NewMediaServerSyncRuntime(phase12Snapshot, 5*time.Second, logger)
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, fmt.Errorf("NewMediaServerSyncRuntime failed: %w", err)
	}
	defer rt.CloseIdleConnections()
	if err := rt.SetItemCache(store, store, "admin"); err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}

	// Phase 1: Initial full sync.
	embySrv.SetPhase(1)
	jfSrv.SetPhase(1)
	if err := rt.SyncMediaServerItems(ctx, ""); err != nil {
		return bgSyncDiffMediaProbeOutput{}, fmt.Errorf("Go phase1 SyncMediaServerItems failed: %w", err)
	}
	phase1Items, err := store.SnapshotItems()
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}

	// Ensure strictly newer sync_time in phase 2.
	time.Sleep(20 * time.Millisecond)

	// Phase 2: Incremental sync (+1 movie, +1 TV episode, -1 deleted movie).
	embySrv.SetPhase(2)
	jfSrv.SetPhase(2)
	if err := rt.SyncMediaServerItems(ctx, ""); err != nil {
		return bgSyncDiffMediaProbeOutput{}, fmt.Errorf("Go phase2 SyncMediaServerItems failed: %w", err)
	}
	phase2Items, err := store.SnapshotItems()
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}

	// Phase 3: Disable jellyfin server -> verify excluded server pruning.
	time.Sleep(20 * time.Millisecond)
	phase3Snapshot := mediaconfig.Snapshot{
		Servers: []mediaconfig.Server{
			phase12Snapshot.Servers[0],
			{
				ID:            phase12Snapshot.Servers[1].ID,
				Name:          phase12Snapshot.Servers[1].Name,
				Type:          phase12Snapshot.Servers[1].Type,
				Enabled:       false,
				SyncLibraries: phase12Snapshot.Servers[1].SyncLibraries,
				Config:        phase12Snapshot.Servers[1].Config,
			},
		},
	}
	rt3, err := app.NewMediaServerSyncRuntime(phase3Snapshot, 5*time.Second, logger)
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, fmt.Errorf("NewMediaServerSyncRuntime(phase3) failed: %w", err)
	}
	defer rt3.CloseIdleConnections()
	if err := rt3.SetItemCache(store, store, "admin"); err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}
	if err := rt3.SyncMediaServerItems(ctx, ""); err != nil {
		return bgSyncDiffMediaProbeOutput{}, fmt.Errorf("Go phase3 SyncMediaServerItems failed: %w", err)
	}
	phase3Items, err := store.SnapshotItems()
	if err != nil {
		return bgSyncDiffMediaProbeOutput{}, err
	}

	return bgSyncDiffMediaProbeOutput{
		OK:          true,
		Mode:        "mediaserver_sync",
		Phase1Items: phase1Items,
		Phase2Items: phase2Items,
		Phase3Items: phase3Items,
	}, nil
}

// ============================================================================
// Python V2 Probe Invoker
// ============================================================================

func bgSyncDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input any, out any) (string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_bg_sync.py")
	if _, err := os.Stat(probeScript); err != nil {
		return "", fmt.Errorf("probe_bg_sync.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return resolvedPy, fmt.Errorf("marshal probe_bg_sync input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), out); unmarshalErr != nil {
			return resolvedPy, fmt.Errorf(
				"decode probe_bg_sync output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()),
			)
		}
	}
	var envelope struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		Traceback string `json:"traceback"`
	}
	_ = json.Unmarshal(stdout.Bytes(), &envelope)
	if runErr != nil || !envelope.OK {
		detail := envelope.Error
		if envelope.Traceback != "" {
			detail += "\n" + envelope.Traceback
		}
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resolvedPy, fmt.Errorf("probe_bg_sync.py failed using %s: %s", resolvedPy, detail)
	}
	return resolvedPy, nil
}

// ============================================================================
// Flow 4 Differential Evaluator (`diff_bg_site_sync`)
// ============================================================================

func evaluateBGSiteSyncDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: bgSyncDiffSiteDomain}
	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(bgSyncDiffSiteDomain, item, ok, detail)
		}
	}

	fs := newBGSyncDiffNexusFixtureSet()
	defer fs.Close()

	input := bgSyncDiffSiteInput(fs)

	// 1. Run REAL Python V2 against the shared fake NexusPHP servers.
	fs.ResetHits()
	var v2Out bgSyncDiffSiteProbeOutput
	resolvedPy, err := bgSyncDiffRunPythonProbe(repoRoot, v2Root, v2Python, input, &v2Out)
	if err != nil {
		return stats, err
	}
	v2Hits := fs.TotalHits()

	// 2. Run REAL Go site signin & userdata refresh against the SAME fake NexusPHP servers.
	fs.ResetHits()
	goOut, err := bgSyncDiffRunGoSiteSync(input)
	if err != nil {
		return stats, err
	}
	goHits := fs.TotalHits()

	record(
		"harness:live_nexusphp_traffic",
		v2Hits > 0 && goHits > 0 && v2Out.StubNote != "",
		fmt.Sprintf("v2(%s,%s) hits=%d go hits=%d; %s", v2Out.V2Version, filepath.Base(resolvedPy), v2Hits, goHits, v2Out.StubNote),
	)

	// 3. Compare Signin scenarios.
	for _, sc := range input.SigninCases {
		v2s, okV2 := v2Out.SigninResults[sc.ID]
		gos, okGo := goOut.SigninResults[sc.ID]
		if !okV2 || !okGo {
			record("signin:"+sc.ID, false, fmt.Sprintf("missing signin result v2=%v go=%v", okV2, okGo))
			continue
		}
		var diffs []string
		if v2s.Skipped != gos.Skipped {
			diffs = append(diffs, fmt.Sprintf("skipped v2=%v go=%v", v2s.Skipped, gos.Skipped))
		}
		if v2s.TestOK != gos.TestOK {
			diffs = append(diffs, fmt.Sprintf("test_ok v2=%v(%q) go=%v(%q)", v2s.TestOK, v2s.TestMessage, gos.TestOK, gos.TestMessage))
		}
		if v2s.Signed != gos.Signed {
			diffs = append(diffs, fmt.Sprintf("signed v2=%v go=%v", v2s.Signed, gos.Signed))
		}
		if v2s.AttendanceAlreadySigned != gos.AttendanceAlreadySigned {
			diffs = append(diffs, fmt.Sprintf("already_signed v2=%v go=%v", v2s.AttendanceAlreadySigned, gos.AttendanceAlreadySigned))
		}
		// Verify V2 recorded SiteStatistic consistently for active sites.
		if !sc.IsActive {
			if v2s.StatSuccess != 0 || v2s.StatFail != 0 {
				diffs = append(diffs, fmt.Sprintf("disabled site should not touch SiteStatistic, got s=%d f=%d", v2s.StatSuccess, v2s.StatFail))
			}
		} else if v2s.TestOK {
			if v2s.StatSuccess < 1 || v2s.StatLstState != 0 {
				diffs = append(diffs, fmt.Sprintf("expected SiteStatistic success>=1 lst_state=0, got s=%d state=%d", v2s.StatSuccess, v2s.StatLstState))
			}
		} else {
			if v2s.StatFail < 1 || v2s.StatLstState != 1 {
				diffs = append(diffs, fmt.Sprintf("expected SiteStatistic fail>=1 lst_state=1, got f=%d state=%d", v2s.StatFail, v2s.StatLstState))
			}
		}
		if len(diffs) > 0 {
			record("signin:"+sc.ID, false, strings.Join(diffs, "; "))
		} else {
			record("signin:"+sc.ID, true, fmt.Sprintf("matched (skipped=%v test_ok=%v signed=%v already=%v)", gos.Skipped, gos.TestOK, gos.Signed, gos.AttendanceAlreadySigned))
		}
	}

	// 4. Compare Userdata Refresh parsed & persisted DB records for each successful active site.
	v2DBByDomain := make(map[string]bgSyncDiffUserDataSnap)
	for _, r := range v2Out.DBUserData {
		v2DBByDomain[r.Domain] = r
	}
	goDBByDomain := make(map[string]bgSyncDiffUserDataSnap)
	for _, r := range goOut.DBUserData {
		goDBByDomain[r.Domain] = r
	}

	for _, domain := range []string{"alpha.example", "beta.example", "already.example"} {
		v2Row, okV2 := v2DBByDomain[domain]
		goRow, okGo := goDBByDomain[domain]
		if !okV2 || !okGo {
			record("userdata:"+domain, false, fmt.Sprintf("missing SiteUserData row v2=%v go=%v", okV2, okGo))
			continue
		}
		diffs := bgSyncDiffCompareUserData(v2Row, goRow)
		if len(diffs) > 0 {
			record("userdata:"+domain, false, strings.Join(diffs, "; "))
		} else {
			record(
				"userdata:"+domain,
				true,
				fmt.Sprintf("matched all 13 fields + seeding_info (user=%s/%s level=%s up=%.0f down=%.0f ratio=%.3f bonus=%.1f seed=%.0f/%.0f leech=%.0f unread=%d join=%s)",
					goRow.Username, goRow.UserID, goRow.UserLevel, goRow.Upload, goRow.Download,
					goRow.Ratio, goRow.Bonus, goRow.Seeding, goRow.SeedingSize, goRow.Leeching,
					goRow.MessageUnread, goRow.JoinAt),
			)
		}
	}

	// 5. Verify disabled site was NOT refreshed/persisted in EITHER V2 or Go.
	_, v2HasDisabled := v2DBByDomain["disabled.example"]
	_, goHasDisabled := goDBByDomain["disabled.example"]
	record(
		"userdata:disabled_skipped",
		!v2HasDisabled && !goHasDisabled,
		fmt.Sprintf("disabled.example persisted v2=%v go=%v (want false/false)", v2HasDisabled, goHasDisabled),
	)

	// 6. Verify expired site persists an err_msg row with empty username and zero metrics in BOTH V2 and Go.
	v2Exp, v2HasExp := v2DBByDomain["expired.example"]
	goExp, goHasExp := goDBByDomain["expired.example"]
	var expDiffs []string
	if !v2HasExp || !goHasExp {
		expDiffs = append(expDiffs, fmt.Sprintf("persisted v2=%v go=%v (want true/true)", v2HasExp, goHasExp))
	} else {
		if v2Exp.ErrMsg == "" || goExp.ErrMsg == "" {
			expDiffs = append(expDiffs, fmt.Sprintf("err_msg v2=%q go=%q (want non-empty)", v2Exp.ErrMsg, goExp.ErrMsg))
		}
		if v2Exp.Username != "" || goExp.Username != "" {
			expDiffs = append(expDiffs, fmt.Sprintf("username v2=%q go=%q (want empty)", v2Exp.Username, goExp.Username))
		}
		expDiffs = append(expDiffs, bgSyncDiffCompareUserData(v2Exp, goExp)...)
	}
	expDetail := fmt.Sprintf("both V2 and Go persisted err_msg=%q with empty username and zero metrics", goExp.ErrMsg)
	if len(expDiffs) > 0 {
		expDetail = strings.Join(expDiffs, "; ")
	}
	record(
		"userdata:expired_cookie_rejected",
		len(expDiffs) == 0,
		expDetail,
	)

	// 7. Verify low-ratio warning & unread-message notifications fired on BOTH V2 and Go.
	v2HasLowRatio, v2HasUnread := bgSyncDiffClassifyNotifs(v2Out.Notifications)
	goHasLowRatio, goHasUnread := bgSyncDiffClassifyNotifs(goOut.Notifications)
	record(
		"userdata:side_effect_notifications",
		v2HasLowRatio && goHasLowRatio && v2HasUnread && goHasUnread,
		fmt.Sprintf("low_ratio(v2=%v,go=%v) unread_msg(v2=%v,go=%v)", v2HasLowRatio, goHasLowRatio, v2HasUnread, goHasUnread),
	)

	return stats, nil
}

func bgSyncDiffClassifyNotifs(notifs []bgSyncDiffNotificationSnap) (hasLowRatio, hasUnread bool) {
	for _, n := range notifs {
		if strings.Contains(n.Title, "分享率低预警") {
			hasLowRatio = true
		}
		if strings.Contains(n.Title, "条新消息") || strings.Contains(n.Title, "消息") {
			hasUnread = true
		}
	}
	return
}

func bgSyncDiffCompareUserData(v2, g bgSyncDiffUserDataSnap) []string {
	var diffs []string
	if v2.Name != g.Name {
		diffs = append(diffs, fmt.Sprintf("name v2=%q go=%q", v2.Name, g.Name))
	}
	if v2.Username != g.Username {
		diffs = append(diffs, fmt.Sprintf("username v2=%q go=%q", v2.Username, g.Username))
	}
	if v2.UserID != g.UserID {
		diffs = append(diffs, fmt.Sprintf("userid v2=%q go=%q", v2.UserID, g.UserID))
	}
	if v2.UserLevel != g.UserLevel {
		diffs = append(diffs, fmt.Sprintf("user_level v2=%q go=%q", v2.UserLevel, g.UserLevel))
	}
	if v2.JoinAt != g.JoinAt {
		diffs = append(diffs, fmt.Sprintf("join_at v2=%q go=%q", v2.JoinAt, g.JoinAt))
	}
	if math.Abs(v2.Bonus-g.Bonus) > 0.01 {
		diffs = append(diffs, fmt.Sprintf("bonus v2=%v go=%v", v2.Bonus, g.Bonus))
	}
	if v2.Upload != g.Upload {
		diffs = append(diffs, fmt.Sprintf("upload v2=%.0f go=%.0f", v2.Upload, g.Upload))
	}
	if v2.Download != g.Download {
		diffs = append(diffs, fmt.Sprintf("download v2=%.0f go=%.0f", v2.Download, g.Download))
	}
	if math.Abs(v2.Ratio-g.Ratio) > 0.001 {
		diffs = append(diffs, fmt.Sprintf("ratio v2=%v go=%v", v2.Ratio, g.Ratio))
	}
	if v2.Seeding != g.Seeding {
		diffs = append(diffs, fmt.Sprintf("seeding v2=%.0f go=%.0f", v2.Seeding, g.Seeding))
	}
	if v2.SeedingSize != g.SeedingSize {
		diffs = append(diffs, fmt.Sprintf("seeding_size v2=%.0f go=%.0f", v2.SeedingSize, g.SeedingSize))
	}
	if v2.Leeching != g.Leeching {
		diffs = append(diffs, fmt.Sprintf("leeching v2=%.0f go=%.0f", v2.Leeching, g.Leeching))
	}
	if v2.LeechingSize != g.LeechingSize {
		diffs = append(diffs, fmt.Sprintf("leeching_size v2=%.0f go=%.0f", v2.LeechingSize, g.LeechingSize))
	}
	if v2.MessageUnread != g.MessageUnread {
		diffs = append(diffs, fmt.Sprintf("message_unread v2=%d go=%d", v2.MessageUnread, g.MessageUnread))
	}
	if !reflect.DeepEqual(v2.SeedingInfo, g.SeedingInfo) {
		diffs = append(diffs, fmt.Sprintf("seeding_info v2=%v go=%v", v2.SeedingInfo, g.SeedingInfo))
	}
	if v2.ErrMsg != g.ErrMsg {
		diffs = append(diffs, fmt.Sprintf("err_msg v2=%q go=%q", v2.ErrMsg, g.ErrMsg))
	}
	if v2.UpdatedDay != g.UpdatedDay {
		diffs = append(diffs, fmt.Sprintf("updated_day v2=%q go=%q", v2.UpdatedDay, g.UpdatedDay))
	}
	return diffs
}

// ============================================================================
// Flow 5 Differential Evaluator (`diff_bg_mediaserver_sync`)
// ============================================================================

func evaluateBGMediaServerSyncDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: bgSyncDiffMediaServerDomain}
	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(bgSyncDiffMediaServerDomain, item, ok, detail)
		}
	}

	embySrv := newBGSyncDiffFakeMediaServer("emby", "emby-bg-srv-01", "emby-bg-admin")
	defer embySrv.Close()
	jfSrv := newBGSyncDiffFakeMediaServer("jellyfin", "jf-bg-srv-01", "jf-bg-admin")
	defer jfSrv.Close()

	input := bgSyncDiffMediaInput(embySrv, jfSrv)

	// 1. Run REAL Python V2 MediaServerChain.sync across Phase 1, Phase 2, Phase 3.
	embySrv.ResetHits()
	jfSrv.ResetHits()
	var v2Out bgSyncDiffMediaProbeOutput
	resolvedPy, err := bgSyncDiffRunPythonProbe(repoRoot, v2Root, v2Python, input, &v2Out)
	if err != nil {
		return stats, err
	}
	v2EmbyHits, v2JFHits := embySrv.Hits(), jfSrv.Hits()

	// 2. Run REAL Go mediaServerRuntime.SyncMediaServerItems across the SAME Phase 1, Phase 2, Phase 3.
	embySrv.ResetHits()
	jfSrv.ResetHits()
	goOut, err := bgSyncDiffRunGoMediaServerSync(embySrv, jfSrv)
	if err != nil {
		return stats, err
	}
	goEmbyHits, goJFHits := embySrv.Hits(), jfSrv.Hits()

	record(
		"harness:live_emby_jellyfin_traffic",
		v2EmbyHits > 0 && v2JFHits > 0 && goEmbyHits > 0 && goJFHits > 0,
		fmt.Sprintf("v2(%s,%s) emby=%d jf=%d | go emby=%d jf=%d",
			v2Out.V2Version, filepath.Base(resolvedPy), v2EmbyHits, v2JFHits, goEmbyHits, goJFHits),
	)

	// 3. Compare Phase 1 (Initial Full Sync) item-by-item and set-wide.
	bgSyncDiffCompareMediaPhase("phase1_initial_full_sync", v2Out.Phase1Items, goOut.Phase1Items, record)

	// 4. Compare Phase 2 (Incremental Sync: +1 movie, +1 TV episode, -1 pruned movie).
	bgSyncDiffCompareMediaPhase("phase2_incremental_sync", v2Out.Phase2Items, goOut.Phase2Items, record)

	// Explicit Phase 2 delta assertions on both sides.
	v2P2 := bgSyncDiffIndexMediaItems(v2Out.Phase2Items)
	goP2 := bgSyncDiffIndexMediaItems(goOut.Phase2Items)
	for _, srv := range []string{"emby", "jellyfin"} {
		_, v2HasOld := v2P2[srv+"|"+srv+"-mov-old"]
		_, goHasOld := goP2[srv+"|"+srv+"-mov-old"]
		record(
			"phase2_prune_deleted_movie:"+srv,
			!v2HasOld && !goHasOld,
			fmt.Sprintf("deleted movie still present v2=%v go=%v (want false/false)", v2HasOld, goHasOld),
		)

		_, v2HasNew := v2P2[srv+"|"+srv+"-mov-new"]
		_, goHasNew := goP2[srv+"|"+srv+"-mov-new"]
		record(
			"phase2_add_new_movie:"+srv,
			v2HasNew && goHasNew,
			fmt.Sprintf("new movie synced v2=%v go=%v (want true/true)", v2HasNew, goHasNew),
		)

		v2TV := v2P2[srv+"|"+srv+"-tv-1"]
		goTV := goP2[srv+"|"+srv+"-tv-1"]
		wantS2 := []int{1, 2, 3}
		tvOK := reflect.DeepEqual(v2TV.SeasonInfo["2"], wantS2) && reflect.DeepEqual(goTV.SeasonInfo["2"], wantS2)
		record(
			"phase2_tv_seasoninfo_updated:"+srv,
			tvOK,
			fmt.Sprintf("season 2 episodes v2=%v go=%v (want %v)", v2TV.SeasonInfo["2"], goTV.SeasonInfo["2"], wantS2),
		)
	}

	// Verify Emby sync_libraries filter excluded private library while Jellyfin "all" included it.
	_, v2EmbyHidden := v2P2["emby|emby-mov-hidden"]
	_, goEmbyHidden := goP2["emby|emby-mov-hidden"]
	_, v2JFHidden := v2P2["jellyfin|jellyfin-mov-hidden"]
	_, goJFHidden := goP2["jellyfin|jellyfin-mov-hidden"]
	record(
		"sync_libraries_filter_parity",
		!v2EmbyHidden && !goEmbyHidden && v2JFHidden && goJFHidden,
		fmt.Sprintf("emby_hidden(v2=%v,go=%v) jf_all_hidden(v2=%v,go=%v)", v2EmbyHidden, goEmbyHidden, v2JFHidden, goJFHidden),
	)

	// 5. Compare Phase 3 (Disabled server excluded-server pruning).
	bgSyncDiffCompareMediaPhase("phase3_excluded_server_prune", v2Out.Phase3Items, goOut.Phase3Items, record)

	return stats, nil
}

func bgSyncDiffIndexMediaItems(items []bgSyncDiffMediaItemSnap) map[string]bgSyncDiffMediaItemSnap {
	m := make(map[string]bgSyncDiffMediaItemSnap, len(items))
	for _, it := range items {
		m[it.Server+"|"+it.ItemID] = it
	}
	return m
}

func bgSyncDiffCompareMediaPhase(
	phaseName string,
	v2Items, goItems []bgSyncDiffMediaItemSnap,
	record func(item string, ok bool, detail string),
) {
	v2Map := bgSyncDiffIndexMediaItems(v2Items)
	goMap := bgSyncDiffIndexMediaItems(goItems)

	keysMap := make(map[string]struct{}, len(v2Map)+len(goMap))
	for k := range v2Map {
		keysMap[k] = struct{}{}
	}
	for k := range goMap {
		keysMap[k] = struct{}{}
	}
	keys := make([]string, 0, len(keysMap))
	for k := range keysMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	record(
		phaseName+":item_count",
		len(v2Items) == len(goItems) && len(goItems) > 0,
		fmt.Sprintf("count v2=%d go=%d", len(v2Items), len(goItems)),
	)

	for _, k := range keys {
		v2It, okV2 := v2Map[k]
		goIt, okGo := goMap[k]
		if !okV2 || !okGo {
			record(phaseName+":"+k, false, fmt.Sprintf("presence mismatch v2=%v go=%v", okV2, okGo))
			continue
		}
		var diffs []string
		if v2It.Server != goIt.Server {
			diffs = append(diffs, fmt.Sprintf("server v2=%q go=%q", v2It.Server, goIt.Server))
		}
		if v2It.Library != goIt.Library {
			diffs = append(diffs, fmt.Sprintf("library v2=%q go=%q", v2It.Library, goIt.Library))
		}
		if v2It.ItemType != goIt.ItemType {
			diffs = append(diffs, fmt.Sprintf("item_type v2=%q go=%q", v2It.ItemType, goIt.ItemType))
		}
		if v2It.Title != goIt.Title {
			diffs = append(diffs, fmt.Sprintf("title v2=%q go=%q", v2It.Title, goIt.Title))
		}
		if v2It.OriginalTitle != goIt.OriginalTitle {
			diffs = append(diffs, fmt.Sprintf("original_title v2=%q go=%q", v2It.OriginalTitle, goIt.OriginalTitle))
		}
		if v2It.Year != goIt.Year {
			diffs = append(diffs, fmt.Sprintf("year v2=%q go=%q", v2It.Year, goIt.Year))
		}
		if v2It.TMDBID != goIt.TMDBID {
			diffs = append(diffs, fmt.Sprintf("tmdbid v2=%d go=%d", v2It.TMDBID, goIt.TMDBID))
		}
		if v2It.IMDBID != goIt.IMDBID {
			diffs = append(diffs, fmt.Sprintf("imdbid v2=%q go=%q", v2It.IMDBID, goIt.IMDBID))
		}
		if v2It.TVDBID != goIt.TVDBID {
			diffs = append(diffs, fmt.Sprintf("tvdbid v2=%q go=%q", v2It.TVDBID, goIt.TVDBID))
		}
		if v2It.Path != goIt.Path {
			diffs = append(diffs, fmt.Sprintf("path v2=%q go=%q", v2It.Path, goIt.Path))
		}
		if !reflect.DeepEqual(v2It.SeasonInfo, goIt.SeasonInfo) {
			diffs = append(diffs, fmt.Sprintf("seasoninfo v2=%v go=%v", v2It.SeasonInfo, goIt.SeasonInfo))
		}
		if len(diffs) > 0 {
			record(phaseName+":"+k, false, strings.Join(diffs, "; "))
		} else {
			record(phaseName+":"+k, true, fmt.Sprintf("matched (%s %q tmdb=%d seasons=%v)", goIt.ItemType, goIt.Title, goIt.TMDBID, goIt.SeasonInfo))
		}
	}
}
