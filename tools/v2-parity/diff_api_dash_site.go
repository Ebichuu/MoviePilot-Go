package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
)

const (
	dashSiteDiffAPIToken    = "parity-dash-site-token-2026"
	dashSiteDiffValidCookie = "uid=100; pass=valid-cookie"
	dashSiteDiffStaleCookie = "uid=200; pass=expired-cookie"
	dashSiteDiffIconBase64  = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dIAAAAASUVORK5CYII="
)

// dashSiteDiffProbeInput is fed identically to BOTH probe_api_dash_site.py and Go.
type dashSiteDiffProbeInput struct {
	Module               string                          `json:"module"`
	APIToken             string                          `json:"api_token"`
	SitesAuthLevel       int                             `json:"sites_auth_level,omitempty"`
	SeedSettings         map[string]any                  `json:"seed_settings,omitempty"`
	SeedTransfers        []dashSiteDiffSeedTransfer      `json:"seed_transfers,omitempty"`
	SeedSchedules        []dashSiteDiffSeedSchedule      `json:"seed_schedules,omitempty"`
	SeedScheduleProgress map[string]dashSiteDiffSeedProg `json:"seed_schedule_progress,omitempty"`
	SeedSites            []dashSiteDiffSeedSite          `json:"seed_sites,omitempty"`
	SeedSiteIcons        []dashSiteDiffSeedSiteIcon      `json:"seed_site_icons,omitempty"`
	SeedSiteStatistics   []dashSiteDiffSeedSiteStatistic `json:"seed_site_statistics,omitempty"`
	SeedSiteUserData     []dashSiteDiffSeedSiteUserData  `json:"seed_site_userdata,omitempty"`
	SeedIndexers         map[string]map[string]any       `json:"seed_indexers,omitempty"`
	SeedAuthSites        map[string]map[string]any       `json:"seed_auth_sites,omitempty"`
	Requests             []APIProbeRequest               `json:"requests"`
}

type dashSiteDiffSeedTransfer struct {
	Src      string `json:"src"`
	Dest     string `json:"dest"`
	Mode     string `json:"mode"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	Year     string `json:"year"`
	TMDBID   int    `json:"tmdbid,omitempty"`
	Seasons  string `json:"seasons,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Status   bool   `json:"status"`
	Date     string `json:"date"`
}

type dashSiteDiffSeedSchedule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Status   string `json:"status"`
	NextRun  string `json:"next_run"`
}

type dashSiteDiffSeedProg struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Provider string         `json:"provider"`
	Enable   bool           `json:"enable"`
	Value    float64        `json:"value"`
	Text     string         `json:"text"`
	Status   string         `json:"status"`
	Data     map[string]any `json:"data,omitempty"`
}

type dashSiteDiffSeedSite struct {
	ID         int    `json:"id,omitempty"`
	Name       string `json:"name"`
	Domain     string `json:"domain"`
	URL        string `json:"url"`
	Pri        int    `json:"pri"`
	RSS        string `json:"rss,omitempty"`
	Cookie     string `json:"cookie,omitempty"`
	UA         string `json:"ua,omitempty"`
	APIKey     string `json:"apikey,omitempty"`
	Token      string `json:"token,omitempty"`
	Proxy      int    `json:"proxy,omitempty"`
	Filter     string `json:"filter,omitempty"`
	Render     int    `json:"render,omitempty"`
	Public     int    `json:"public,omitempty"`
	Timeout    int    `json:"timeout,omitempty"`
	IsActive   bool   `json:"is_active"`
	Downloader string `json:"downloader,omitempty"`
}

type dashSiteDiffSeedSiteIcon struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
	URL    string `json:"url"`
	Base64 string `json:"base64,omitempty"`
}

type dashSiteDiffSeedSiteStatistic struct {
	Domain       string         `json:"domain"`
	Success      int            `json:"success"`
	Fail         int            `json:"fail"`
	Seconds      int            `json:"seconds"`
	LastState    int            `json:"lst_state"`
	LastModified string         `json:"lst_mod_date"`
	Note         map[string]int `json:"note"`
}

type dashSiteDiffSeedSiteUserData struct {
	Domain                string  `json:"domain"`
	Name                  string  `json:"name"`
	Username              string  `json:"username"`
	UserID                string  `json:"userid"`
	UserLevel             string  `json:"user_level"`
	JoinAt                string  `json:"join_at"`
	Bonus                 float64 `json:"bonus"`
	Upload                float64 `json:"upload"`
	Download              float64 `json:"download"`
	Ratio                 float64 `json:"ratio"`
	Seeding               float64 `json:"seeding"`
	Leeching              float64 `json:"leeching"`
	SeedingSize           float64 `json:"seeding_size"`
	LeechingSize          float64 `json:"leeching_size"`
	SeedingInfo           []any   `json:"seeding_info"`
	MessageUnread         int     `json:"message_unread"`
	MessageUnreadContents []any   `json:"message_unread_contents"`
	ErrMsg                *string `json:"err_msg"`
	UpdatedDay            string  `json:"updated_day"`
	UpdatedTime           string  `json:"updated_time"`
}

type dashSiteDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
}

// ============================================================================
// Shared Local Fake HTTP Servers (qBittorrent, Jellyfin, NexusPHP Site + RSS)
// ============================================================================

type dashSiteDiffFakeQBServer struct {
	server *httptest.Server
}

func newDashSiteDiffFakeQBServer() *dashSiteDiffFakeQBServer {
	f := &dashSiteDiffFakeQBServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "dash-parity-sid", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("v4.6.5"))
		case "/api/v2/app/webapiVersion":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("2.9.3"))
		case "/api/v2/transfer/info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"dl_info_speed":1048576,"up_info_speed":524288,"dl_info_data":10737418240,"up_info_data":21474836480,"connection_status":"connected"}`))
		case "/api/v2/sync/maindata":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"rid":1,"full_update":true,"server_state":{"free_space_on_disk":536870912000},"torrents":{"aaa":{"size":2147483648,"total_size":2147483648}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

func (f *dashSiteDiffFakeQBServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *dashSiteDiffFakeQBServer) URL() string {
	return f.server.URL
}

type dashSiteDiffFakeJellyfinServer struct {
	server *httptest.Server
}

func newDashSiteDiffFakeJellyfinServer() *dashSiteDiffFakeJellyfinServer {
	f := &dashSiteDiffFakeJellyfinServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Users":
			_, _ = w.Write([]byte(`[{"Id":"u1","Name":"admin","Policy":{"IsAdministrator":true,"EnableAllFolders":true}},{"Id":"u2","Name":"viewer","Policy":{"IsAdministrator":false,"EnableAllFolders":false}}]`))
		case "/System/Info":
			_, _ = w.Write([]byte(`{"Id":"jf-parity-01","ServerName":"ParityJF"}`))
		case "/Users/u1/Views":
			_, _ = w.Write([]byte(`{"Items":[]}`))
		case "/Items/Counts":
			_, _ = w.Write([]byte(`{"MovieCount":14,"SeriesCount":5,"EpisodeCount":42}`))
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

func (f *dashSiteDiffFakeJellyfinServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *dashSiteDiffFakeJellyfinServer) URL() string {
	return f.server.URL
}

// dashSiteDiffFakeNexusPHPServer serves deterministic NexusPHP HTML + RSS XML
// on 127.0.0.1 for BOTH V2 (SiteChain.test + SiteSpider) and Go (NexusPHPAdapter).
type dashSiteDiffFakeNexusPHPServer struct {
	server *httptest.Server
}

func newDashSiteDiffFakeNexusPHPServer() *dashSiteDiffFakeNexusPHPServer {
	f := &dashSiteDiffFakeNexusPHPServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		isLoggedIn := strings.Contains(cookie, "valid-cookie")

		if strings.HasPrefix(r.URL.Path, "/stale") || !isLoggedIn {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Login</title></head><body><form action="takelogin.php" method="post"><input type="text" name="username"/><input type="password" name="password"/></form></body></html>`))
			return
		}

		switch r.URL.Path {
		case "/", "/index.php":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>AlphaPT</title></head><body><div id="info_block"><a href="usercp.php">UserCP</a> <a href="logout.php">Logout</a></div></body></html>`))
		case "/torrents.php":
			keyword := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search")))
			rowDune := `<tr>
				<td class="rowfollow"><a href="?cat=401"><img alt="Movies" title="Movies" /></a></td>
				<td class="rowfollow"><table class="torrentname"><tr><td class="embedded"><a title="Dune.2021.2160p.WEB-DL.mkv" href="details.php?id=101"><b>Dune.2021.2160p.WEB-DL.mkv</b></a><br/>沙丘 4K</td><td class="embedded"><a href="download.php?id=101">DL</a></td></tr></table></td>
				<td class="rowfollow">0</td>
				<td class="rowfollow"><span title="2026-08-01 12:00:00">1d</span></td>
				<td class="rowfollow">4.00 GB</td>
				<td class="rowfollow">12</td>
				<td class="rowfollow">3</td>
				<td class="rowfollow">45</td>
			</tr>`
			rowAndor := `<tr>
				<td class="rowfollow"><a href="?cat=402"><img alt="TV" title="TV" /></a></td>
				<td class="rowfollow"><table class="torrentname"><tr><td class="embedded"><a title="Andor.S01E01.1080p.WEB-DL.mkv" href="details.php?id=102"><b>Andor.S01E01.1080p.WEB-DL.mkv</b></a><br/>安多 第一季</td><td class="embedded"><a href="download.php?id=102">DL</a></td></tr></table></td>
				<td class="rowfollow">0</td>
				<td class="rowfollow"><span title="2026-08-02 15:30:00">12h</span></td>
				<td class="rowfollow">2.00 GB</td>
				<td class="rowfollow">8</td>
				<td class="rowfollow">1</td>
				<td class="rowfollow">20</td>
			</tr>`
			var rows strings.Builder
			if keyword == "" || strings.Contains("dune.2021.2160p.web-dl.mkv", keyword) {
				rows.WriteString(rowDune)
			}
			if keyword == "" || strings.Contains("andor.s01e01.1080p.web-dl.mkv", keyword) {
				rows.WriteString(rowAndor)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Torrents</title></head><body><a href="logout.php">Logout</a><table class="torrents"><tbody><tr><th>Type</th><th>Name</th><th>Comments</th><th>Time</th><th>Size</th><th>Seeders</th><th>Leechers</th><th>Snatched</th></tr>` + rows.String() + `</tbody></table></body></html>`))
		case "/rss.xml":
			w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>AlphaPT RSS</title><item><title>Dune.2021.2160p.WEB-DL.mkv</title><link>http://127.0.0.1/details.php?id=101</link><enclosure url="http://127.0.0.1/download.php?id=101" length="4294967296" type="application/x-bittorrent" /></item></channel></rss>`))
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

func (f *dashSiteDiffFakeNexusPHPServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *dashSiteDiffFakeNexusPHPServer) URL() string {
	return f.server.URL
}

// ============================================================================
// Go Dashboard Source & Scheduler Stub for Dashboard Differential Suite
// ============================================================================

type dashSiteDiffDashboardSource struct {
	qbClient     *downloader.QBittorrent
	movieCount   int64
	tvCount      int64
	episodeCount int64
	userCount    int64
	movieMonth   int64
	tvMonth      int64
	episodeMonth int64
	startedAt    time.Time
}

func (s *dashSiteDiffDashboardSource) Statistic(_ context.Context) (httpapi.DashboardStatistic, error) {
	return httpapi.DashboardStatistic{
		MovieCount:        s.movieCount,
		TVCount:           s.tvCount,
		EpisodeCount:      s.episodeCount,
		UserCount:         s.userCount,
		MovieCountMonth:   s.movieMonth,
		TVCountMonth:      s.tvMonth,
		EpisodeCountMonth: s.episodeMonth,
	}, nil
}

func (s *dashSiteDiffDashboardSource) Storage(ctx context.Context) (httpapi.DashboardStorage, error) {
	stats, err := s.qbClient.TransferStats(ctx)
	if err != nil {
		return httpapi.DashboardStorage{}, err
	}
	return httpapi.DashboardStorage{
		TotalStorage: stats.UsedSpace + stats.FreeSpace,
		UsedStorage:  stats.UsedSpace,
	}, nil
}

func (s *dashSiteDiffDashboardSource) Downloader(ctx context.Context) (httpapi.DashboardDownloaderInfo, error) {
	stats, err := s.qbClient.TransferStats(ctx)
	if err != nil {
		return httpapi.DashboardDownloaderInfo{}, err
	}
	return httpapi.DashboardDownloaderInfo{
		DownloadSpeed: stats.DownloadSpeed,
		UploadSpeed:   stats.UploadSpeed,
		DownloadSize:  stats.DownloadSize,
		UploadSize:    stats.UploadSize,
		FreeSpace:     stats.FreeSpace,
	}, nil
}

func (s *dashSiteDiffDashboardSource) Memory(_ context.Context) (httpapi.DashboardMemoryInfo, error) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	used := int64(ms.Sys)
	if used <= 0 {
		used = 64 << 20
	}
	total := int64(16 << 30)
	available := total - used
	usage := float64(used) / float64(total) * 100.0
	return httpapi.DashboardMemoryInfo{
		Total:     total,
		Used:      used,
		Cached:    0,
		Available: available,
		Usage:     usage,
	}, nil
}

func (s *dashSiteDiffDashboardSource) CPU(_ context.Context) (float64, error) {
	return 12.5, nil
}

func (s *dashSiteDiffDashboardSource) System(_ context.Context) (httpapi.DashboardSystemInfo, error) {
	host, _ := os.Hostname()
	if host == "" {
		host = "localhost"
	}
	return httpapi.DashboardSystemInfo{
		Hostname:        host,
		OperatingSystem: runtime.GOOS,
		RuntimeSeconds:  int64(time.Since(s.startedAt).Seconds()),
	}, nil
}

func (s *dashSiteDiffDashboardSource) Network(_ context.Context) (int64, int64, error) {
	return 1024, 2048, nil
}

type dashSiteDiffScheduler struct {
	items    []httpapi.ScheduleInfo
	progress map[string]httpapi.ScheduleProgress
}

func (s *dashSiteDiffScheduler) RunScheduler(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (s *dashSiteDiffScheduler) ListSchedules(_ context.Context) []httpapi.ScheduleInfo {
	return append([]httpapi.ScheduleInfo(nil), s.items...)
}

func (s *dashSiteDiffScheduler) ScheduleProgress(_ context.Context, jobID string) (httpapi.ScheduleProgress, bool) {
	p, ok := s.progress[jobID]
	return p, ok
}

type dashSiteDiffTransferStore struct {
	dailyCounts []int
}

func (s *dashSiteDiffTransferStore) ListTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) ([]database.TransferHistoryEntry, error) {
	return nil, nil
}

func (s *dashSiteDiffTransferStore) CountTransferHistoryFiltered(context.Context, database.TransferHistoryFilter) (int, error) {
	return 0, nil
}

func (s *dashSiteDiffTransferStore) DeleteFailedTransferHistory(context.Context, int64) (bool, error) {
	return false, nil
}

func (s *dashSiteDiffTransferStore) CountTransferHistoryByDayInLocation(_ context.Context, _ int, _ *time.Location) ([]int, error) {
	return append([]int(nil), s.dailyCounts...), nil
}

// ============================================================================
// Go Isolated SQLite Store for Site Read Differential Suite
// ============================================================================

type dashSiteDiffSQLiteStore struct {
	db     *sql.DB
	mu     sync.Mutex
	tmpDir string
}

func newDashSiteDiffSQLiteStore() (*dashSiteDiffSQLiteStore, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-dash-site-sqlite-*")
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(tmpDir, "site_read.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	schema := `
	CREATE TABLE IF NOT EXISTS systemconfig (
		key TEXT PRIMARY KEY,
		value TEXT
	);
	CREATE TABLE IF NOT EXISTS sites (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		domain TEXT NOT NULL UNIQUE,
		url TEXT NOT NULL,
		adapter TEXT NOT NULL DEFAULT 'nexusphp',
		enabled INTEGER NOT NULL DEFAULT 1,
		config TEXT NOT NULL DEFAULT '{}'
	);
	CREATE TABLE IF NOT EXISTS site_icons (
		domain TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		url TEXT NOT NULL DEFAULT '',
		base64 TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE IF NOT EXISTS site_statistics (
		domain TEXT PRIMARY KEY,
		success INTEGER NOT NULL DEFAULT 0,
		fail INTEGER NOT NULL DEFAULT 0,
		seconds INTEGER NOT NULL DEFAULT 0,
		lst_state INTEGER NOT NULL DEFAULT 0,
		lst_mod_date TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '{}'
	);
	CREATE TABLE IF NOT EXISTS site_userdata (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		domain TEXT NOT NULL,
		name TEXT NOT NULL,
		username TEXT,
		userid TEXT,
		user_level TEXT,
		join_at TEXT,
		bonus REAL,
		upload REAL,
		download REAL,
		ratio REAL,
		seeding REAL,
		leeching REAL,
		seeding_size REAL,
		leeching_size REAL,
		seeding_info TEXT,
		message_unread INTEGER,
		message_unread_contents TEXT,
		err_msg TEXT,
		updated_day TEXT NOT NULL,
		updated_time TEXT NOT NULL
	);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	return &dashSiteDiffSQLiteStore{db: db, tmpDir: tmpDir}, nil
}

func (s *dashSiteDiffSQLiteStore) Close() {
	if s.db != nil {
		_ = s.db.Close()
	}
	if s.tmpDir != "" {
		_ = os.RemoveAll(s.tmpDir)
	}
}

func (s *dashSiteDiffSQLiteStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	err := s.db.QueryRow(`SELECT value FROM systemconfig WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if dest != nil {
		if err := json.Unmarshal([]byte(raw), dest); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *dashSiteDiffSQLiteStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO systemconfig(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, string(raw),
	)
	return err
}

func (s *dashSiteDiffSQLiteStore) ListSites(_ context.Context) ([]database.Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, name, domain, url, adapter, enabled, config FROM sites ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []database.Site
	for rows.Next() {
		var site database.Site
		var enabled int
		var cfgRaw string
		if err := rows.Scan(&site.ID, &site.Name, &site.Domain, &site.URL, &site.Adapter, &enabled, &cfgRaw); err != nil {
			return nil, err
		}
		site.Enabled = enabled != 0
		site.Config = map[string]any{}
		_ = json.Unmarshal([]byte(cfgRaw), &site.Config)
		out = append(out, site)
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi := dashSiteDiffSitePri(out[i].Config)
		pj := dashSiteDiffSitePri(out[j].Config)
		if pi != pj {
			return pi < pj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func dashSiteDiffSitePri(cfg map[string]any) int {
	if cfg == nil {
		return 1
	}
	switch v := cfg["pri"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 1
}

func (s *dashSiteDiffSQLiteStore) SiteByID(_ context.Context, id int) (database.Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var site database.Site
	var enabled int
	var cfgRaw string
	err := s.db.QueryRow(`SELECT id, name, domain, url, adapter, enabled, config FROM sites WHERE id = ?`, id).
		Scan(&site.ID, &site.Name, &site.Domain, &site.URL, &site.Adapter, &enabled, &cfgRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return database.Site{}, pgx.ErrNoRows
	}
	if err != nil {
		return database.Site{}, err
	}
	site.Enabled = enabled != 0
	site.Config = map[string]any{}
	_ = json.Unmarshal([]byte(cfgRaw), &site.Config)
	return site, nil
}

func (s *dashSiteDiffSQLiteStore) RuntimeSiteByID(ctx context.Context, id int) (database.Site, error) {
	return s.SiteByID(ctx, id)
}

func (s *dashSiteDiffSQLiteStore) UpsertSite(_ context.Context, site database.Site) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfgBytes, err := json.Marshal(site.Config)
	if err != nil {
		return 0, err
	}
	enabled := 0
	if site.Enabled {
		enabled = 1
	}
	res, err := s.db.Exec(
		`INSERT INTO sites(name, domain, url, adapter, enabled, config) VALUES(?, ?, ?, ?, ?, ?)`,
		site.Name, site.Domain, site.URL, site.Adapter, enabled, string(cfgBytes),
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (s *dashSiteDiffSQLiteStore) UpdateSite(_ context.Context, _ database.Site) error { return nil }
func (s *dashSiteDiffSQLiteStore) DeleteSite(_ context.Context, _ int) (bool, error) {
	return false, nil
}

func (s *dashSiteDiffSQLiteStore) SeedIcon(icon dashSiteDiffSeedSiteIcon) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO site_icons(domain, name, url, base64) VALUES(?, ?, ?, ?)`,
		strings.ToLower(icon.Domain), icon.Name, icon.URL, icon.Base64,
	)
	return err
}

func (s *dashSiteDiffSQLiteStore) SiteIconByDomain(_ context.Context, domain string) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b64, iconURL string
	err := s.db.QueryRow(`SELECT base64, url FROM site_icons WHERE lower(domain) = lower(?)`, domain).Scan(&b64, &iconURL)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return b64, iconURL, true, nil
}

func (s *dashSiteDiffSQLiteStore) SeedStatistic(st dashSiteDiffSeedSiteStatistic) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	noteBytes, _ := json.Marshal(st.Note)
	_, err := s.db.Exec(
		`INSERT INTO site_statistics(domain, success, fail, seconds, lst_state, lst_mod_date, note) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		strings.ToLower(st.Domain), st.Success, st.Fail, st.Seconds, st.LastState, st.LastModified, string(noteBytes),
	)
	return err
}

func (s *dashSiteDiffSQLiteStore) RecordSiteTest(_ context.Context, domain string, success bool, elapsed time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dom := strings.ToLower(strings.TrimSpace(domain))
	var curSuccess, curFail, curSec, curState int
	var curMod, curNote string
	err := s.db.QueryRow(`SELECT success, fail, seconds, lst_state, lst_mod_date, note FROM site_statistics WHERE domain = ?`, dom).
		Scan(&curSuccess, &curFail, &curSec, &curState, &curMod, &curNote)
	if errors.Is(err, sql.ErrNoRows) {
		curNote = "{}"
	} else if err != nil {
		return err
	}
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	sec := int(elapsed.Seconds())
	noteMap := map[string]int{}
	_ = json.Unmarshal([]byte(curNote), &noteMap)
	if success {
		curSuccess++
		curState = 0
		noteMap[nowStr] = sec
		curSec = sec
	} else {
		curFail++
		curState = 1
	}
	noteBytes, _ := json.Marshal(noteMap)
	_, err = s.db.Exec(
		`INSERT INTO site_statistics(domain, success, fail, seconds, lst_state, lst_mod_date, note)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(domain) DO UPDATE SET success=excluded.success, fail=excluded.fail, seconds=excluded.seconds, lst_state=excluded.lst_state, lst_mod_date=excluded.lst_mod_date, note=excluded.note`,
		dom, curSuccess, curFail, curSec, curState, nowStr, string(noteBytes),
	)
	return err
}

func (s *dashSiteDiffSQLiteStore) ListSiteStatistics(_ context.Context) ([]database.SiteStatistic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT domain, success, fail, seconds, lst_state, lst_mod_date, note FROM site_statistics ORDER BY domain ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]database.SiteStatistic, 0)
	for rows.Next() {
		var st database.SiteStatistic
		var noteRaw string
		if err := rows.Scan(&st.Domain, &st.Success, &st.Fail, &st.Seconds, &st.LastState, &st.LastModified, &noteRaw); err != nil {
			return nil, err
		}
		if noteRaw != "" && noteRaw != "null" {
			_ = json.Unmarshal([]byte(noteRaw), &st.Note)
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *dashSiteDiffSQLiteStore) SiteStatisticByDomain(_ context.Context, domain string) (database.SiteStatistic, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var st database.SiteStatistic
	var noteRaw string
	err := s.db.QueryRow(`SELECT domain, success, fail, seconds, lst_state, lst_mod_date, note FROM site_statistics WHERE lower(domain) = lower(?)`, domain).
		Scan(&st.Domain, &st.Success, &st.Fail, &st.Seconds, &st.LastState, &st.LastModified, &noteRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return database.SiteStatistic{Domain: domain}, false, nil
	}
	if err != nil {
		return database.SiteStatistic{}, false, err
	}
	if noteRaw != "" && noteRaw != "null" {
		_ = json.Unmarshal([]byte(noteRaw), &st.Note)
	}
	return st, true, nil
}

func (s *dashSiteDiffSQLiteStore) SeedUserData(ud dashSiteDiffSeedSiteUserData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	siBytes, _ := json.Marshal(ud.SeedingInfo)
	mcBytes, _ := json.Marshal(ud.MessageUnreadContents)
	var errMsg any
	if ud.ErrMsg != nil {
		errMsg = *ud.ErrMsg
	}
	_, err := s.db.Exec(
		`INSERT INTO site_userdata(domain, name, username, userid, user_level, join_at, bonus, upload, download, ratio, seeding, leeching, seeding_size, leeching_size, seeding_info, message_unread, message_unread_contents, err_msg, updated_day, updated_time)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ud.Domain, ud.Name, ud.Username, ud.UserID, ud.UserLevel, ud.JoinAt,
		ud.Bonus, ud.Upload, ud.Download, ud.Ratio, ud.Seeding, ud.Leeching,
		ud.SeedingSize, ud.LeechingSize, string(siBytes), ud.MessageUnread,
		string(mcBytes), errMsg, ud.UpdatedDay, ud.UpdatedTime,
	)
	return err
}

func dashSiteDiffScanUserData(rows *sql.Rows) ([]database.SiteUserData, error) {
	out := make([]database.SiteUserData, 0)
	for rows.Next() {
		var u database.SiteUserData
		var username, userid, level, joinAt, errMsg sql.NullString
		var bonus, upload, download, ratio, seeding, leeching, seedingSize, leechingSize sql.NullFloat64
		var msgUnread sql.NullInt64
		var siRaw, mcRaw sql.NullString
		if err := rows.Scan(
			&u.ID, &u.Domain, &u.Name, &username, &userid, &level, &joinAt,
			&bonus, &upload, &download, &ratio, &seeding, &leeching, &seedingSize, &leechingSize,
			&siRaw, &msgUnread, &mcRaw, &errMsg, &u.UpdatedDay, &u.UpdatedTime,
		); err != nil {
			return nil, err
		}
		if username.Valid {
			v := username.String
			u.Username = &v
		}
		if userid.Valid {
			v := userid.String
			u.UserID = &v
		}
		if level.Valid {
			v := level.String
			u.UserLevel = &v
		}
		if joinAt.Valid {
			v := joinAt.String
			u.JoinAt = &v
		}
		if bonus.Valid {
			v := bonus.Float64
			u.Bonus = &v
		}
		if upload.Valid {
			v := upload.Float64
			u.Upload = &v
		}
		if download.Valid {
			v := download.Float64
			u.Download = &v
		}
		if ratio.Valid {
			v := ratio.Float64
			u.Ratio = &v
		}
		if seeding.Valid {
			v := seeding.Float64
			u.Seeding = &v
		}
		if leeching.Valid {
			v := leeching.Float64
			u.Leeching = &v
		}
		if seedingSize.Valid {
			v := seedingSize.Float64
			u.SeedingSize = &v
		}
		if leechingSize.Valid {
			v := leechingSize.Float64
			u.LeechingSize = &v
		}
		if siRaw.Valid && siRaw.String != "" {
			u.SeedingInfo = json.RawMessage(siRaw.String)
		}
		if msgUnread.Valid {
			v := int(msgUnread.Int64)
			u.MessageUnread = &v
		}
		if mcRaw.Valid && mcRaw.String != "" {
			u.MessageUnreadContents = json.RawMessage(mcRaw.String)
		}
		if errMsg.Valid {
			v := errMsg.String
			u.ErrMsg = &v
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *dashSiteDiffSQLiteStore) LatestSiteUserData(_ context.Context) ([]database.SiteUserData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
		SELECT u.id, u.domain, u.name, u.username, u.userid, u.user_level, u.join_at,
		       u.bonus, u.upload, u.download, u.ratio, u.seeding, u.leeching, u.seeding_size, u.leeching_size,
		       u.seeding_info, u.message_unread, u.message_unread_contents, u.err_msg, u.updated_day, u.updated_time
		FROM site_userdata u
		JOIN (
			SELECT domain, MAX(updated_day) AS max_day
			FROM site_userdata
			WHERE err_msg IS NULL OR err_msg = ''
			GROUP BY domain
		) latest ON u.domain = latest.domain AND u.updated_day = latest.max_day
		ORDER BY u.updated_time DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return dashSiteDiffScanUserData(rows)
}

func (s *dashSiteDiffSQLiteStore) SiteUserDataByDomain(_ context.Context, domain, workdate string) ([]database.SiteUserData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows *sql.Rows
	var err error
	if workdate != "" {
		rows, err = s.db.Query(`
			SELECT id, domain, name, username, userid, user_level, join_at,
			       bonus, upload, download, ratio, seeding, leeching, seeding_size, leeching_size,
			       seeding_info, message_unread, message_unread_contents, err_msg, updated_day, updated_time
			FROM site_userdata
			WHERE domain = ? AND updated_day = ?
			ORDER BY id ASC`, domain, workdate)
	} else {
		rows, err = s.db.Query(`
			SELECT id, domain, name, username, userid, user_level, join_at,
			       bonus, upload, download, ratio, seeding, leeching, seeding_size, leeching_size,
			       seeding_info, message_unread, message_unread_contents, err_msg, updated_day, updated_time
			FROM site_userdata
			WHERE domain = ?
			ORDER BY id ASC`, domain)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return dashSiteDiffScanUserData(rows)
}

type dashSiteDiffCatalog struct {
	categories map[string][]map[string]any
}

func (c dashSiteDiffCatalog) SiteCategories(_ context.Context, domain string) ([]map[string]any, bool, error) {
	cats, ok := c.categories[strings.ToLower(strings.TrimSpace(domain))]
	if !ok {
		return nil, false, nil
	}
	return cats, true, nil
}

// ============================================================================
// Fixture Builders (Dashboard 19 endpoints, Site Read 15 endpoints)
// ============================================================================

func dashSiteDiffDashboardInput(qbURL, jfURL string) dashSiteDiffProbeInput {
	now := time.Now()
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	// Keep both dates inside the current month so monthly_media_statistics sees deterministic rows.
	if now.Day() == 1 {
		yesterday = today
	}

	jwtHeaders := map[string]string{"Authorization": "Bearer __SUPERUSER_JWT__"}

	return dashSiteDiffProbeInput{
		Module:   "dashboard",
		APIToken: dashSiteDiffAPIToken,
		SeedSettings: map[string]any{
			"Downloaders": []map[string]any{
				{
					"name":    "ParityQB",
					"type":    "qbittorrent",
					"default": true,
					"enabled": true,
					"config": map[string]any{
						"host":     qbURL,
						"username": "admin",
						"password": "password",
					},
				},
			},
			"MediaServers": []map[string]any{
				{
					"name":    "ParityJF",
					"type":    "jellyfin",
					"enabled": true,
					"config": map[string]any{
						"host":   jfURL,
						"apikey": "jf-parity-key",
					},
				},
			},
			"Directories": []map[string]any{
				{
					"name":            "LocalLibrary",
					"storage":         "local",
					"download_path":   "__TMP_DIR__",
					"library_storage": "local",
					"library_path":    "__TMP_DIR__",
				},
			},
		},
		SeedTransfers: []dashSiteDiffSeedTransfer{
			{
				Src: "/downloads/Dune.2021.mkv", Dest: "/library/Dune.2021.mkv",
				Mode: "link", Type: "电影", Title: "Dune", Year: "2021", TMDBID: 438631,
				Status: true, Date: yesterday + " 10:00:00",
			},
			{
				Src: "/downloads/Andor.S01E01.mkv", Dest: "/library/Andor.S01E01.mkv",
				Mode: "link", Type: "电视剧", Title: "Andor", Year: "2022", TMDBID: 83867,
				Seasons: "S01", Episodes: "E01", Status: true, Date: today + " 11:00:00",
			},
			{
				Src: "/downloads/Andor.S01E02.mkv", Dest: "/library/Andor.S01E02.mkv",
				Mode: "link", Type: "电视剧", Title: "Andor", Year: "2022", TMDBID: 83867,
				Seasons: "S01", Episodes: "E02", Status: true, Date: today + " 12:00:00",
			},
		},
		SeedSchedules: []dashSiteDiffSeedSchedule{
			{
				ID:       "cookiecloud",
				Name:     "同步CookieCloud站点",
				Provider: "[系统]",
				Status:   "等待",
				NextRun:  "5分钟",
			},
		},
		SeedScheduleProgress: map[string]dashSiteDiffSeedProg{
			"cookiecloud": {
				ID:       "cookiecloud",
				Name:     "同步CookieCloud站点",
				Provider: "[系统]",
				Enable:   true,
				Value:    45.0,
				Text:     "正在同步 CookieCloud 站点",
				Status:   "running",
				Data:     map[string]any{"total": 2, "finished": 1},
			},
		},
		Requests: []APIProbeRequest{
			// Negative auth checks
			{ID: "dashboard:statistic_no_auth", Method: http.MethodGet, Path: "/api/v1/dashboard/statistic"},
			{ID: "dashboard:statistic2_no_token", Method: http.MethodGet, Path: "/api/v1/dashboard/statistic2"},
			{ID: "dashboard:cpu2_bad_token", Method: http.MethodGet, Path: "/api/v1/dashboard/cpu2?token=wrong-token"},
			// All 19 V2 dashboard.py endpoints (JWT + API_TOKEN *2 variants)
			{ID: "dashboard:statistic", Method: http.MethodGet, Path: "/api/v1/dashboard/statistic", Headers: jwtHeaders},
			{ID: "dashboard:statistic2", Method: http.MethodGet, Path: "/api/v1/dashboard/statistic2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:storage", Method: http.MethodGet, Path: "/api/v1/dashboard/storage", Headers: jwtHeaders},
			{ID: "dashboard:storage2", Method: http.MethodGet, Path: "/api/v1/dashboard/storage2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:processes", Method: http.MethodGet, Path: "/api/v1/dashboard/processes", Headers: jwtHeaders},
			{ID: "dashboard:system", Method: http.MethodGet, Path: "/api/v1/dashboard/system", Headers: jwtHeaders},
			{ID: "dashboard:downloader", Method: http.MethodGet, Path: "/api/v1/dashboard/downloader", Headers: jwtHeaders},
			{ID: "dashboard:downloader2", Method: http.MethodGet, Path: "/api/v1/dashboard/downloader2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:schedule", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule", Headers: jwtHeaders},
			{ID: "dashboard:schedule2", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:schedule_progress_found", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule/cookiecloud/progress", Headers: jwtHeaders},
			{ID: "dashboard:schedule_progress_missing", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule/nonexistent_job/progress", Headers: jwtHeaders},
			{ID: "dashboard:schedule2_progress_found", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule2/cookiecloud/progress?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:schedule2_progress_missing", Method: http.MethodGet, Path: "/api/v1/dashboard/schedule2/nonexistent_job/progress?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:transfer_7d", Method: http.MethodGet, Path: "/api/v1/dashboard/transfer?days=7", Headers: jwtHeaders},
			{ID: "dashboard:cpu", Method: http.MethodGet, Path: "/api/v1/dashboard/cpu", Headers: jwtHeaders},
			{ID: "dashboard:cpu2", Method: http.MethodGet, Path: "/api/v1/dashboard/cpu2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:memory", Method: http.MethodGet, Path: "/api/v1/dashboard/memory", Headers: jwtHeaders},
			{ID: "dashboard:memory2", Method: http.MethodGet, Path: "/api/v1/dashboard/memory2?token=" + dashSiteDiffAPIToken},
			{ID: "dashboard:network", Method: http.MethodGet, Path: "/api/v1/dashboard/network", Headers: jwtHeaders},
			{ID: "dashboard:network2", Method: http.MethodGet, Path: "/api/v1/dashboard/network2?token=" + dashSiteDiffAPIToken},
		},
	}
}

func dashSiteDiffSiteReadInput(fakeSiteURL string) dashSiteDiffProbeInput {
	baseURL := strings.TrimRight(fakeSiteURL, "/") + "/"
	staleURL := strings.TrimRight(fakeSiteURL, "/") + "/stale/"
	rssURL := strings.TrimRight(fakeSiteURL, "/") + "/rss.xml"
	errMsg := "Cookie expired"
	jwtHeaders := map[string]string{"Authorization": "Bearer __SUPERUSER_JWT__"}

	return dashSiteDiffProbeInput{
		Module:         "site_read",
		APIToken:       dashSiteDiffAPIToken,
		SitesAuthLevel: 2,
		SeedSettings: map[string]any{
			"RssSites": []int{1},
		},
		SeedSites: []dashSiteDiffSeedSite{
			{
				ID:       1,
				Name:     "AlphaPT",
				Domain:   "alpha.example",
				URL:      baseURL,
				Pri:      1,
				RSS:      rssURL,
				Cookie:   dashSiteDiffValidCookie,
				UA:       "ParityAgent/1.0",
				Timeout:  15,
				IsActive: true,
			},
			{
				ID:       2,
				Name:     "StalePT",
				Domain:   "stale.example",
				URL:      staleURL,
				Pri:      2,
				Cookie:   dashSiteDiffStaleCookie,
				UA:       "ParityAgent/1.0",
				Timeout:  15,
				IsActive: true,
			},
		},
		SeedSiteIcons: []dashSiteDiffSeedSiteIcon{
			{
				Name:   "AlphaPT",
				Domain: "alpha.example",
				URL:    baseURL + "favicon.ico",
				Base64: dashSiteDiffIconBase64,
			},
		},
		SeedSiteStatistics: []dashSiteDiffSeedSiteStatistic{
			{
				Domain:       "alpha.example",
				Success:      5,
				Fail:         1,
				Seconds:      2,
				LastState:    0,
				LastModified: "2026-08-11 12:00:00",
				Note:         map[string]int{"2026-08-11 12:00:00": 2},
			},
		},
		SeedSiteUserData: []dashSiteDiffSeedSiteUserData{
			{
				Domain: "alpha.example", Name: "AlphaPT",
				Username: "alice", UserID: "100", UserLevel: "Power User", JoinAt: "2024-01-01",
				Bonus: 1000.5, Upload: 536870912, Download: 268435456, Ratio: 2.0,
				Seeding: 8, Leeching: 1, SeedingSize: 400000000, LeechingSize: 5000000,
				SeedingInfo: []any{}, MessageUnread: 0, MessageUnreadContents: []any{},
				UpdatedDay: "2026-08-15", UpdatedTime: "10:00:00",
			},
			{
				Domain: "alpha.example", Name: "AlphaPT",
				Username: "alice", UserID: "100", UserLevel: "Power User", JoinAt: "2024-01-01",
				Bonus: 1234.5, Upload: 1073741824, Download: 536870912, Ratio: 2.0,
				Seeding: 10, Leeching: 1, SeedingSize: 500000000, LeechingSize: 10000000,
				SeedingInfo: []any{}, MessageUnread: 2, MessageUnreadContents: []any{},
				UpdatedDay: "2026-08-16", UpdatedTime: "12:00:00",
			},
			{
				Domain: "stale.example", Name: "StalePT",
				Username: "bob", UserID: "200", UserLevel: "User", JoinAt: "2024-02-01",
				Bonus: 10, Upload: 0, Download: 0, Ratio: 0,
				Seeding: 0, Leeching: 0, SeedingSize: 0, LeechingSize: 0,
				SeedingInfo: []any{}, MessageUnread: 0, MessageUnreadContents: []any{},
				ErrMsg: &errMsg, UpdatedDay: "2026-08-16", UpdatedTime: "12:05:00",
			},
		},
		// Closed-source V2 SitesHelper deterministic stub fixture (shared with Go catalog).
		SeedIndexers: map[string]map[string]any{
			"alpha.example": {
				"id":      1,
				"name":    "AlphaPT",
				"domain":  baseURL,
				"url":     baseURL,
				"cookie":  dashSiteDiffValidCookie,
				"ua":      "ParityAgent/1.0",
				"pri":     1,
				"public":  false,
				"proxy":   0,
				"timeout": 15,
				"category": map[string]any{
					"movie": []map[string]any{
						{"id": 401, "cat": "Movies", "desc": "电影"},
					},
					"tv": []map[string]any{
						{"id": 402, "cat": "TV", "desc": "电视剧"},
					},
				},
				"search": map[string]any{
					"paths": []map[string]any{
						{"path": "torrents.php", "method": "get"},
					},
					"params": map[string]any{
						"search": "{keyword}",
					},
				},
				"torrents": map[string]any{
					"list": map[string]any{
						"selector": "table.torrents > tbody > tr:has(table.torrentname)",
					},
					"fields": map[string]any{
						"id": map[string]any{
							"selector":  "a[href*=\"details.php?id=\"]",
							"attribute": "href",
							"filters":   []map[string]any{{"name": "re_search", "args": []any{`id=(\d+)`, 1}}},
						},
						"title": map[string]any{
							"selector":  "table.torrentname a[href*=\"details.php\"]",
							"attribute": "title",
						},
						"details": map[string]any{
							"selector":  "table.torrentname a[href*=\"details.php\"]",
							"attribute": "href",
						},
						"download": map[string]any{
							"selector":  "table.torrentname a[href*=\"download.php\"]",
							"attribute": "href",
						},
						"size": map[string]any{
							"selector": "td:nth-child(5)",
						},
						"seeders": map[string]any{
							"selector": "td:nth-child(6)",
						},
						"leechers": map[string]any{
							"selector": "td:nth-child(7)",
						},
						"grabs": map[string]any{
							"selector": "td:nth-child(8)",
						},
						"date_added": map[string]any{
							"selector":  "td:nth-child(4) > span",
							"attribute": "title",
						},
					},
				},
			},
		},
		SeedAuthSites: map[string]map[string]any{
			"iyuu": {
				"name":   "IYUU (爱语飞飞)",
				"params": map[string]any{"sign": map[string]any{"name": "IYUU令牌", "type": "password"}},
			},
		},
		Requests: []APIProbeRequest{
			// 1. GET /site/
			{ID: "site_read:list_sites", Method: http.MethodGet, Path: "/api/v1/site/", Headers: jwtHeaders},
			// 2. GET /site/{site_id}
			{ID: "site_read:get_site_by_id", Method: http.MethodGet, Path: "/api/v1/site/1", Headers: jwtHeaders},
			{ID: "site_read:get_site_missing", Method: http.MethodGet, Path: "/api/v1/site/999", Headers: jwtHeaders},
			// 3. GET /site/domain/{site_url}
			{ID: "site_read:get_site_by_domain", Method: http.MethodGet, Path: "/api/v1/site/domain/alpha.example", Headers: jwtHeaders},
			{ID: "site_read:get_site_by_domain_subdomain", Method: http.MethodGet, Path: "/api/v1/site/domain/sub.alpha.example", Headers: jwtHeaders},
			{ID: "site_read:get_site_by_domain_missing", Method: http.MethodGet, Path: "/api/v1/site/domain/unknown.example", Headers: jwtHeaders},
			// 4. GET /site/statistic and /site/statistic/{site_url} (clean seeded state before browse/test mutations)
			{ID: "site_read:statistic_list", Method: http.MethodGet, Path: "/api/v1/site/statistic", Headers: jwtHeaders},
			{ID: "site_read:statistic_by_domain_found", Method: http.MethodGet, Path: "/api/v1/site/statistic/alpha.example", Headers: jwtHeaders},
			{ID: "site_read:statistic_by_domain_missing", Method: http.MethodGet, Path: "/api/v1/site/statistic/missing.example", Headers: jwtHeaders},
			// 5. GET /site/icon/{site_id}
			{ID: "site_read:icon_found", Method: http.MethodGet, Path: "/api/v1/site/icon/1", Headers: jwtHeaders},
			{ID: "site_read:icon_not_found", Method: http.MethodGet, Path: "/api/v1/site/icon/2", Headers: jwtHeaders},
			{ID: "site_read:icon_missing_site", Method: http.MethodGet, Path: "/api/v1/site/icon/999", Headers: jwtHeaders},
			// 6. GET /site/category/{site_id}
			{ID: "site_read:category_supported", Method: http.MethodGet, Path: "/api/v1/site/category/1", Headers: jwtHeaders},
			{ID: "site_read:category_unsupported", Method: http.MethodGet, Path: "/api/v1/site/category/2", Headers: jwtHeaders},
			{ID: "site_read:category_missing_site", Method: http.MethodGet, Path: "/api/v1/site/category/999", Headers: jwtHeaders},
			// 7. GET /site/resource/{site_id}
			{ID: "site_read:resource_browse", Method: http.MethodGet, Path: "/api/v1/site/resource/1", Headers: jwtHeaders},
			{ID: "site_read:resource_keyword", Method: http.MethodGet, Path: "/api/v1/site/resource/1?keyword=Dune", Headers: jwtHeaders},
			{ID: "site_read:resource_missing_site", Method: http.MethodGet, Path: "/api/v1/site/resource/999", Headers: jwtHeaders},
			// 8. GET /site/rss
			{ID: "site_read:rss_sites_filtered", Method: http.MethodGet, Path: "/api/v1/site/rss", Headers: jwtHeaders},
			// 9. GET /site/userdata/latest
			{ID: "site_read:userdata_latest", Method: http.MethodGet, Path: "/api/v1/site/userdata/latest", Headers: jwtHeaders},
			// 10. GET /site/userdata/{site_id}
			{ID: "site_read:userdata_by_site", Method: http.MethodGet, Path: "/api/v1/site/userdata/1", Headers: jwtHeaders},
			{ID: "site_read:userdata_by_site_workdate", Method: http.MethodGet, Path: "/api/v1/site/userdata/1?workdate=2026-08-15", Headers: jwtHeaders},
			{ID: "site_read:userdata_by_site_empty_workdate", Method: http.MethodGet, Path: "/api/v1/site/userdata/1?workdate=2099-01-01", Headers: jwtHeaders},
			{ID: "site_read:userdata_missing_site", Method: http.MethodGet, Path: "/api/v1/site/userdata/999", Headers: jwtHeaders},
			// 11. GET /site/test/{site_id} (against shared local fake NexusPHP HTTP server) + post-test stat check
			{ID: "site_read:test_site_ok", Method: http.MethodGet, Path: "/api/v1/site/test/1", Headers: jwtHeaders},
			{ID: "site_read:test_site_stale_cookie", Method: http.MethodGet, Path: "/api/v1/site/test/2", Headers: jwtHeaders},
			{ID: "site_read:test_site_missing", Method: http.MethodGet, Path: "/api/v1/site/test/999", Headers: jwtHeaders},
			{ID: "site_read:statistic_after_test", Method: http.MethodGet, Path: "/api/v1/site/statistic/alpha.example", Headers: jwtHeaders},
			// 12. GET /site/auth, /site/mapping, /site/supporting
			{ID: "site_read:auth_sites", Method: http.MethodGet, Path: "/api/v1/site/auth", Headers: jwtHeaders},
			{ID: "site_read:mapping", Method: http.MethodGet, Path: "/api/v1/site/mapping", Headers: jwtHeaders},
			{ID: "site_read:supporting", Method: http.MethodGet, Path: "/api/v1/site/supporting", Headers: jwtHeaders},
		},
	}
}

// ============================================================================
// Probe Runners (Python V2 & Go)
// ============================================================================

func dashSiteDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input dashSiteDiffProbeInput) (dashSiteDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_dash_site.py")
	if _, err := os.Stat(probeScript); err != nil {
		return dashSiteDiffProbeOutput{}, "", fmt.Errorf("probe_api_dash_site.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return dashSiteDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return dashSiteDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal dash/site probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp dashSiteDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return dashSiteDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_dash_site output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()),
			)
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		if resp.Traceback != "" {
			detail = detail + "\n" + resp.Traceback
		}
		return resp, resolvedPy, fmt.Errorf("probe_api_dash_site.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func dashSiteDiffLocation() *time.Location {
	for _, key := range []string{"MOVIEPILOT_TIMEZONE", "TZ"} {
		if name := strings.TrimSpace(os.Getenv(key)); name != "" {
			if loc, err := time.LoadLocation(name); err == nil {
				return loc
			}
		}
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

func dashSiteDiffRunGoProbe(input dashSiteDiffProbeInput, qbURL string) (dashSiteDiffProbeOutput, error) {
	authSvc := auth.NewService(nil, "dash-site-diff-jwt-secret", "dash-site-diff-res-secret", time.Hour)
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	superuserJWT, err := authSvc.AccessToken(adminUser)
	if err != nil {
		return dashSiteDiffProbeOutput{}, fmt.Errorf("issue Go superuser JWT: %w", err)
	}

	deps := httpapi.Dependencies{
		Auth:  authSvc,
		Users: apiDiffUserLookup{},
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			MaxRequestBody:    4 << 20,
			RequestTimeout:    15 * time.Second,
			Location:          dashSiteDiffLocation(),
		},
	}

	var cleanups []func()
	defer func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}()

	switch input.Module {
	case "dashboard":
		qbClient, qbErr := downloader.NewQBittorrent(downloader.QBittorrentConfig{
			URL:      qbURL,
			Username: "admin",
			Password: "password",
			Timeout:  5 * time.Second,
		})
		if qbErr != nil {
			return dashSiteDiffProbeOutput{}, fmt.Errorf("create Go QB client: %w", qbErr)
		}
		cleanups = append(cleanups, qbClient.CloseIdleConnections)

		// Compute daily & monthly transfer counts from input.SeedTransfers identically to V2.
		byDay := map[string]int{}
		var movieMonth, tvMonth, epMonth int64
		seenTV := map[string]struct{}{}
		seenMovie := map[string]struct{}{}
		monthPrefix := time.Now().Format("2006-01-")
		for _, tr := range input.SeedTransfers {
			if len(tr.Date) >= 10 {
				day := tr.Date[:10]
				byDay[day]++
			}
			if tr.Status && strings.HasPrefix(tr.Date, monthPrefix) {
				key := fmt.Sprintf("%d|%s|%s", tr.TMDBID, tr.Title, tr.Year)
				if tr.Type == "电影" {
					if _, dup := seenMovie[key]; !dup {
						seenMovie[key] = struct{}{}
						movieMonth++
					}
				} else if tr.Type == "电视剧" {
					if _, dup := seenTV[key]; !dup {
						seenTV[key] = struct{}{}
						tvMonth++
					}
					epMonth++
				}
			}
		}
		dayKeys := make([]string, 0, len(byDay))
		for k := range byDay {
			dayKeys = append(dayKeys, k)
		}
		sort.Strings(dayKeys)
		dailyCounts := make([]int, 0, len(dayKeys))
		for _, k := range dayKeys {
			dailyCounts = append(dailyCounts, byDay[k])
		}

		deps.Dashboard = &dashSiteDiffDashboardSource{
			qbClient:     qbClient,
			movieCount:   14,
			tvCount:      5,
			episodeCount: 42,
			userCount:    2,
			movieMonth:   movieMonth,
			tvMonth:      tvMonth,
			episodeMonth: epMonth,
			startedAt:    time.Now().Add(-5 * time.Second),
		}
		deps.TransferHistory = &dashSiteDiffTransferStore{dailyCounts: dailyCounts}

		schedItems := make([]httpapi.ScheduleInfo, 0, len(input.SeedSchedules))
		for _, s := range input.SeedSchedules {
			schedItems = append(schedItems, httpapi.ScheduleInfo{
				ID:       s.ID,
				Name:     s.Name,
				Provider: s.Provider,
				Status:   s.Status,
				NextRun:  s.NextRun,
			})
		}
		schedProg := make(map[string]httpapi.ScheduleProgress, len(input.SeedScheduleProgress))
		for jid, p := range input.SeedScheduleProgress {
			statusCopy := p.Status
			schedProg[jid] = httpapi.ScheduleProgress{
				ID:       p.ID,
				Name:     p.Name,
				Provider: p.Provider,
				Enable:   p.Enable,
				Value:    p.Value,
				Text:     p.Text,
				Status:   &statusCopy,
				Data:     p.Data,
			}
		}
		deps.Scheduler = &dashSiteDiffScheduler{items: schedItems, progress: schedProg}

	case "site_read":
		store, storeErr := newDashSiteDiffSQLiteStore()
		if storeErr != nil {
			return dashSiteDiffProbeOutput{}, fmt.Errorf("create Go site_read SQLite store: %w", storeErr)
		}
		cleanups = append(cleanups, store.Close)

		for k, v := range input.SeedSettings {
			if err := store.SetSetting(context.Background(), k, v, false); err != nil {
				return dashSiteDiffProbeOutput{}, err
			}
		}
		for _, s := range input.SeedSites {
			cfg := map[string]any{
				"pri":     s.Pri,
				"proxy":   s.Proxy,
				"render":  s.Render,
				"public":  s.Public,
				"timeout": s.Timeout,
			}
			if s.RSS != "" {
				cfg["rss"] = s.RSS
			}
			if s.Cookie != "" {
				cfg["cookie"] = s.Cookie
			}
			if s.UA != "" {
				cfg["ua"] = s.UA
			}
			if s.APIKey != "" {
				cfg["apikey"] = s.APIKey
			}
			if s.Token != "" {
				cfg["token"] = s.Token
			}
			if s.Filter != "" {
				cfg["filter"] = s.Filter
			}
			if s.Downloader != "" {
				cfg["downloader"] = s.Downloader
			}
			if _, err := store.UpsertSite(context.Background(), database.Site{
				Name:    s.Name,
				Domain:  s.Domain,
				URL:     s.URL,
				Adapter: "nexusphp",
				Enabled: s.IsActive,
				Config:  cfg,
			}); err != nil {
				return dashSiteDiffProbeOutput{}, err
			}
		}
		for _, icon := range input.SeedSiteIcons {
			if err := store.SeedIcon(icon); err != nil {
				return dashSiteDiffProbeOutput{}, err
			}
		}
		for _, st := range input.SeedSiteStatistics {
			if err := store.SeedStatistic(st); err != nil {
				return dashSiteDiffProbeOutput{}, err
			}
		}
		for _, ud := range input.SeedSiteUserData {
			if err := store.SeedUserData(ud); err != nil {
				return dashSiteDiffProbeOutput{}, err
			}
		}

		// Build category catalog from the exact same SeedIndexers fixture used by V2's SitesHelper stub.
		catMap := make(map[string][]map[string]any, len(input.SeedIndexers))
		for dom, idx := range input.SeedIndexers {
			var flat []map[string]any
			if rawCat, ok := idx["category"].(map[string]any); ok {
				for _, groupKey := range []string{"movie", "tv"} {
					if list, ok := rawCat[groupKey].([]map[string]any); ok {
						flat = append(flat, list...)
					} else if listAny, ok := rawCat[groupKey].([]any); ok {
						for _, item := range listAny {
							if m, ok := item.(map[string]any); ok {
								flat = append(flat, m)
							}
						}
					}
				}
			}
			catMap[strings.ToLower(dom)] = flat
		}

		httpClient, hcErr := indexer.NewHTTPClient(4, 10*time.Second, 2<<20)
		if hcErr != nil {
			return dashSiteDiffProbeOutput{}, fmt.Errorf("create indexer HTTP client: %w", hcErr)
		}
		httpClient.SetAllowPrivateHosts(true)

		coord, coordErr := indexer.NewCoordinator(4)
		if coordErr != nil {
			return dashSiteDiffProbeOutput{}, fmt.Errorf("create indexer coordinator: %w", coordErr)
		}
		cleanups = append(cleanups, coord.Close)

		deps.Sites = store
		deps.SiteIcons = store
		deps.SiteStatistics = store
		deps.SiteCatalog = dashSiteDiffCatalog{categories: catMap}
		deps.Search = coord
		deps.BuildSiteAdapter = func(site database.Site) (indexer.Adapter, error) {
			return indexer.NewNexusPHPAdapter(httpClient, site.ID, site.Name, site.URL, site.Config)
		}
	}

	router := httpapi.NewRouter(deps)
	results := make(map[string]APIProbeResponse, len(input.Requests))

	for _, spec := range input.Requests {
		var bodyReader *bytes.Reader
		if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return dashSiteDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}

		req := httptest.NewRequest(spec.Method, spec.Path, bodyReader)
		for k, v := range spec.Headers {
			req.Header.Set(k, strings.ReplaceAll(v, "__SUPERUSER_JWT__", superuserJWT))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		bodyText := rec.Body.String()
		var parsed any
		isJSON := false
		if strings.TrimSpace(bodyText) != "" {
			if err := json.Unmarshal([]byte(bodyText), &parsed); err == nil {
				isJSON = true
			}
		}
		results[spec.ID] = APIProbeResponse{
			StatusCode:  rec.Code,
			ContentType: rec.Header().Get("Content-Type"),
			BodyText:    bodyText,
			IsJSON:      isJSON,
			JSON:        parsed,
		}
	}

	return dashSiteDiffProbeOutput{
		OK:      true,
		Results: results,
	}, nil
}

// ============================================================================
// Public Domain Evaluators (signature matches diff_api.go)
// ============================================================================

func evaluateAPIDashboardDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_dashboard"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for dashboard differential evaluation")
	}

	fakeQB := newDashSiteDiffFakeQBServer()
	defer fakeQB.Close()
	fakeJF := newDashSiteDiffFakeJellyfinServer()
	defer fakeJF.Close()

	input := dashSiteDiffDashboardInput(fakeQB.URL(), fakeJF.URL())

	v2Out, _, err := dashSiteDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := dashSiteDiffRunGoProbe(input, fakeQB.URL())
	if err != nil {
		return stats, fmt.Errorf("run Go dashboard differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_dashboard", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := dashSiteDiffCompareDashboard(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	return stats, nil
}

func evaluateAPISiteReadDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_site_read"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for site_read differential evaluation")
	}

	fakeSite := newDashSiteDiffFakeNexusPHPServer()
	defer fakeSite.Close()

	input := dashSiteDiffSiteReadInput(fakeSite.URL())

	v2Out, _, err := dashSiteDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := dashSiteDiffRunGoProbe(input, "")
	if err != nil {
		return stats, fmt.Errorf("run Go site_read differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_site_read", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := dashSiteDiffCompareSiteRead(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	return stats, nil
}

// ============================================================================
// Comparators: Dashboard
// ============================================================================

func dashSiteDiffCompareDashboard(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "dashboard:statistic_no_auth",
		"dashboard:statistic2_no_token",
		"dashboard:cpu2_bad_token":
		return dashSiteDiffCompareAuthError(v2Res, goRes)

	case "dashboard:statistic", "dashboard:statistic2":
		return compareExactJSON(v2Res, goRes)

	case "dashboard:storage", "dashboard:storage2":
		return dashSiteDiffCompareNumericObjectShape(v2Res, goRes, []string{"total_storage", "used_storage"}, false)

	case "dashboard:processes":
		return dashSiteDiffCompareProcesses(v2Res, goRes)

	case "dashboard:system":
		return dashSiteDiffCompareSystemInfo(v2Res, goRes)

	case "dashboard:downloader", "dashboard:downloader2":
		return dashSiteDiffCompareDownloader(v2Res, goRes)

	case "dashboard:schedule", "dashboard:schedule2":
		return dashSiteDiffCompareSchedules(v2Res, goRes)

	case "dashboard:schedule_progress_found", "dashboard:schedule2_progress_found":
		return dashSiteDiffCompareScheduleProgressFound(v2Res, goRes)

	case "dashboard:schedule_progress_missing", "dashboard:schedule2_progress_missing":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, false, true)

	case "dashboard:transfer_7d":
		return compareExactJSON(v2Res, goRes)

	case "dashboard:cpu", "dashboard:cpu2":
		return dashSiteDiffCompareFloatRange(v2Res, goRes, 0, 100)

	case "dashboard:memory", "dashboard:memory2":
		return dashSiteDiffCompareMemory(v2Res, goRes)

	case "dashboard:network", "dashboard:network2":
		return dashSiteDiffCompareNetwork(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func dashSiteDiffCompareAuthError(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !v2Res.IsJSON || !goRes.IsJSON {
		diffs = append(diffs, fmt.Sprintf("is_json: V2=%v vs Go=%v", v2Res.IsJSON, goRes.IsJSON))
	} else {
		v2Map, v2OK := v2Res.JSON.(map[string]any)
		goMap, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			diffs = append(diffs, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON))
		} else {
			if _, ok := v2Map["detail"]; !ok && v2Map["success"] != false {
				diffs = append(diffs, fmt.Sprintf("v2_unexpected_err=%v", v2Map))
			}
			if _, ok := goMap["detail"]; !ok && goMap["success"] != false {
				diffs = append(diffs, fmt.Sprintf("go_unexpected_err=%v", goMap))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d auth error matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=(status=%d body=%s) vs Go=(status=%d body=%s)",
		strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func dashSiteDiffCompareNumericObjectShape(v2Res, goRes APIProbeResponse, requiredKeys []string, mustBePositive bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	for _, k := range requiredKeys {
		v2v, ok1 := v2Map[k].(float64)
		gov, ok2 := goMap[k].(float64)
		if !ok1 || !ok2 {
			diffs = append(diffs, fmt.Sprintf("%s numeric: V2=%T vs Go=%T", k, v2Map[k], goMap[k]))
			continue
		}
		if v2v < 0 || gov < 0 || (mustBePositive && (v2v <= 0 || gov <= 0)) {
			diffs = append(diffs, fmt.Sprintf("%s bounds: V2=%v vs Go=%v", k, v2v, gov))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d numeric object keys=%v matched", goRes.StatusCode, sortedMapKeys(goMap))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareProcesses(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) == 0 || len(goList) == 0 {
		diffs = append(diffs, fmt.Sprintf("non_empty: V2=%d vs Go=%d", len(v2List), len(goList)))
	} else {
		v2First, ok1 := v2List[0].(map[string]any)
		goFirst, ok2 := goList[0].(map[string]any)
		if !ok1 || !ok2 {
			diffs = append(diffs, fmt.Sprintf("elem_object: V2=%T vs Go=%T", v2List[0], goList[0]))
		} else if !reflect.DeepEqual(sortedMapKeys(v2First), sortedMapKeys(goFirst)) {
			diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2First), sortedMapKeys(goFirst)))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d process schema matched (V2=%d Go=%d procs)", goRes.StatusCode, len(v2List), len(goList))
	}
	return false, strings.Join(diffs, "; ")
}

func dashSiteDiffCompareSystemInfo(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	for _, k := range []string{"hostname", "operating_system", "version"} {
		v2s, ok1 := v2Map[k].(string)
		gos, ok2 := goMap[k].(string)
		if !ok1 || !ok2 || strings.TrimSpace(v2s) == "" || strings.TrimSpace(gos) == "" {
			diffs = append(diffs, fmt.Sprintf("%s non-empty string: V2=%#v vs Go=%#v", k, v2Map[k], goMap[k]))
		}
	}
	v2Rt, ok1 := v2Map["runtime"].(float64)
	goRt, ok2 := goMap["runtime"].(float64)
	if !ok1 || !ok2 || v2Rt < 0 || goRt < 0 {
		diffs = append(diffs, fmt.Sprintf("runtime non-negative int: V2=%#v vs Go=%#v", v2Map["runtime"], goMap["runtime"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d system info schema matched (hostname=%v)", goRes.StatusCode, goMap["hostname"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareDownloader(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	// Exact value parity for qBittorrent transfer speeds & totals from the shared local fake qB server.
	for _, k := range []string{"download_speed", "upload_speed", "download_size", "upload_size"} {
		if !reflect.DeepEqual(v2Map[k], goMap[k]) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%v vs Go=%v", k, v2Map[k], goMap[k]))
		}
	}
	if _, ok := v2Map["free_space"].(float64); !ok {
		diffs = append(diffs, fmt.Sprintf("v2 free_space not numeric: %T", v2Map["free_space"]))
	}
	if _, ok := goMap["free_space"].(float64); !ok {
		diffs = append(diffs, fmt.Sprintf("go free_space not numeric: %T", goMap["free_space"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d downloader speeds/sizes matched exact fake qB values", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareSchedules(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d | V2=%s vs Go=%s",
			len(v2List), len(goList), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	for i := range v2List {
		v2Obj, ok1 := v2List[i].(map[string]any)
		goObj, ok2 := goList[i].(map[string]any)
		if !ok1 || !ok2 {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T vs Go=%T", i, v2List[i], goList[i]))
			continue
		}
		if !reflect.DeepEqual(sortedMapKeys(v2Obj), sortedMapKeys(goObj)) {
			diffs = append(diffs, fmt.Sprintf("[%d] keys: V2=%v vs Go=%v", i, sortedMapKeys(v2Obj), sortedMapKeys(goObj)))
		}
		for _, k := range []string{"id", "name", "provider", "status", "next_run", "progress", "progress_enable", "progress_text"} {
			if !reflect.DeepEqual(v2Obj[k], goObj[k]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, k, v2Obj[k], goObj[k]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d schedules matched V2 ScheduleInfo schema", goRes.StatusCode, len(goList))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareScheduleProgressFound(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, ok1 := v2Map["data"].(map[string]any)
	goData, ok2 := goMap["data"].(map[string]any)
	if !ok1 || !ok2 {
		diffs = append(diffs, fmt.Sprintf("data object: V2=%T vs Go=%T", v2Map["data"], goMap["data"]))
	} else {
		if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
			diffs = append(diffs, fmt.Sprintf("data.keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData)))
		}
		for _, k := range []string{"id", "name", "provider", "enable", "value", "text", "status", "data"} {
			if !reflect.DeepEqual(v2Data[k], goData[k]) {
				diffs = append(diffs, fmt.Sprintf("data.%s: V2=%#v vs Go=%#v", k, v2Data[k], goData[k]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d schedule progress schema & fields matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareFloatRange(v2Res, goRes APIProbeResponse, minVal, maxVal float64) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2v, ok1 := v2Res.JSON.(float64)
	gov, ok2 := goRes.JSON.(float64)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("number_type: V2=%T(%s) vs Go=%T(%s)", v2Res.JSON, truncBody(v2Res.BodyText), goRes.JSON, truncBody(goRes.BodyText))
	}
	if math.IsNaN(v2v) || v2v < minVal || v2v > maxVal {
		diffs = append(diffs, fmt.Sprintf("v2 out of range [%v,%v]: %v", minVal, maxVal, v2v))
	}
	if math.IsNaN(gov) || gov < minVal || gov > maxVal {
		diffs = append(diffs, fmt.Sprintf("go out of range [%v,%v]: %v", minVal, maxVal, gov))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d float matched range (V2=%.2f Go=%.2f)", goRes.StatusCode, v2v, gov)
	}
	return false, strings.Join(diffs, "; ")
}

func dashSiteDiffCompareMemory(v2Res, goRes APIProbeResponse) (bool, string) {
	ok, detail := dashSiteDiffCompareNumericObjectShape(v2Res, goRes, []string{"total", "used", "cached", "available", "usage"}, false)
	if !ok {
		return false, detail
	}
	v2Map := v2Res.JSON.(map[string]any)
	goMap := goRes.JSON.(map[string]any)
	if v2Map["total"].(float64) <= 0 || goMap["total"].(float64) <= 0 {
		return false, fmt.Sprintf("total must be > 0: V2=%v Go=%v", v2Map["total"], goMap["total"])
	}
	if v2Map["usage"].(float64) < 0 || v2Map["usage"].(float64) > 100 || goMap["usage"].(float64) < 0 || goMap["usage"].(float64) > 100 {
		return false, fmt.Sprintf("usage out of [0,100]: V2=%v Go=%v", v2Map["usage"], goMap["usage"])
	}
	return true, detail
}

func dashSiteDiffCompareNetwork(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2List, ok1 := v2Res.JSON.([]any)
	goList, ok2 := goRes.JSON.([]any)
	if !ok1 || !ok2 || len(v2List) != 2 || len(goList) != 2 {
		return false, fmt.Sprintf("2-element array required: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	for i := 0; i < 2; i++ {
		v2v, f1 := v2List[i].(float64)
		gov, f2 := goList[i].(float64)
		if !f1 || !f2 || v2v < 0 || gov < 0 {
			diffs = append(diffs, fmt.Sprintf("[%d] non-negative int: V2=%#v vs Go=%#v", i, v2List[i], goList[i]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d network [up,down] shape matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

// ============================================================================
// Comparators: Site Read Operations
// ============================================================================

func dashSiteDiffCompareSiteRead(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "site_read:list_sites", "site_read:rss_sites_filtered":
		return dashSiteDiffCompareSiteList(v2Res, goRes)

	case "site_read:get_site_by_id",
		"site_read:get_site_by_domain",
		"site_read:get_site_by_domain_subdomain":
		return dashSiteDiffCompareSiteObject(v2Res, goRes)

	case "site_read:get_site_missing",
		"site_read:get_site_by_domain_missing",
		"site_read:icon_missing_site",
		"site_read:category_unsupported",
		"site_read:category_missing_site",
		"site_read:resource_missing_site",
		"site_read:userdata_missing_site",
		"site_read:test_site_missing":
		return dashSiteDiffCompareNotFound(v2Res, goRes)

	case "site_read:icon_found":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, true, false)

	case "site_read:icon_not_found":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, false, true)

	case "site_read:category_supported":
		return compareExactJSON(v2Res, goRes)

	case "site_read:resource_browse", "site_read:resource_keyword":
		return dashSiteDiffCompareResources(v2Res, goRes)

	case "site_read:userdata_latest":
		return dashSiteDiffCompareUserDataList(v2Res, goRes)

	case "site_read:userdata_by_site", "site_read:userdata_by_site_workdate":
		return dashSiteDiffCompareUserDataHistory(v2Res, goRes, true)

	case "site_read:userdata_by_site_empty_workdate":
		return dashSiteDiffCompareUserDataHistory(v2Res, goRes, false)

	case "site_read:statistic_list",
		"site_read:statistic_by_domain_found",
		"site_read:statistic_by_domain_missing":
		return compareExactJSON(v2Res, goRes)

	case "site_read:statistic_after_test":
		return dashSiteDiffCompareSiteStatisticCounts(v2Res, goRes, "alpha.example", 6, 1)

	case "site_read:test_site_ok":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, true, true)

	case "site_read:test_site_stale_cookie":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, false, false)

	case "site_read:auth_sites":
		return dashSiteDiffCompareAuthSites(v2Res, goRes)

	case "site_read:mapping":
		return dashSiteDiffCompareResponseEnvelope(v2Res, goRes, true, false)

	case "site_read:supporting":
		return dashSiteDiffCompareSupportingSites(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func dashSiteDiffCompareNotFound(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != http.StatusNotFound || goRes.StatusCode != http.StatusNotFound {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if !v2Res.IsJSON || !goRes.IsJSON {
		return false, fmt.Sprintf("is_json: V2=%v vs Go=%v", v2Res.IsJSON, goRes.IsJSON)
	}
	return true, "status=404 JSON error matched"
}

func dashSiteDiffCompareResponseEnvelope(v2Res, goRes APIProbeResponse, wantSuccess, checkExactMessage bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != wantSuccess || goMap["success"] != wantSuccess {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v want=%v", v2Map["success"], goMap["success"], wantSuccess))
	}
	if checkExactMessage && v2Map["message"] != goMap["message"] {
		diffs = append(diffs, fmt.Sprintf("message: V2=%#v vs Go=%#v", v2Map["message"], goMap["message"]))
	}
	if wantSuccess {
		v2Data := v2Map["data"]
		goData := goMap["data"]
		if !dashSiteDiffDataEqual(v2Data, goData) {
			diffs = append(diffs, fmt.Sprintf("data: V2=%#v vs Go=%#v", v2Data, goData))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v envelope matched", goRes.StatusCode, wantSuccess)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffDataEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if ma, ok := a.(map[string]any); ok && len(ma) == 0 {
		if mb, ok2 := b.(map[string]any); ok2 && len(mb) == 0 {
			return true
		}
		if b == nil {
			return true
		}
	}
	return reflect.DeepEqual(a, b)
}

func dashSiteDiffCompareSiteFields(v2Site, goSite map[string]any) []string {
	// All 21 V2 schemas.Site keys must be present in Go's siteView.
	// Go intentionally redacts cookie/apikey/token to nil for security; all other fields must match V2.
	var diffs []string
	redacted := map[string]bool{"cookie": true, "apikey": true, "token": true}
	for k, v2Val := range v2Site {
		goVal, exists := goSite[k]
		if !exists {
			diffs = append(diffs, fmt.Sprintf("missing_key=%s", k))
			continue
		}
		if redacted[k] {
			continue
		}
		if !reflect.DeepEqual(v2Val, goVal) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2Val, goVal))
		}
	}
	return diffs
}

func dashSiteDiffCompareSiteObject(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Obj, ok1 := v2Res.JSON.(map[string]any)
	goObj, ok2 := goRes.JSON.(map[string]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if diffs := dashSiteDiffCompareSiteFields(v2Obj, goObj); len(diffs) > 0 {
		return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d site object matched (domain=%v)", goRes.StatusCode, goObj["domain"])
}

func dashSiteDiffCompareSiteList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2List, ok1 := v2Res.JSON.([]any)
	goList, ok2 := goRes.JSON.([]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2List), len(goList))
	}
	var diffs []string
	for i := range v2List {
		v2Obj, m1 := v2List[i].(map[string]any)
		goObj, m2 := goList[i].(map[string]any)
		if !m1 || !m2 {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T vs Go=%T", i, v2List[i], goList[i]))
			continue
		}
		for _, d := range dashSiteDiffCompareSiteFields(v2Obj, goObj) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d sites matched in pri order", goRes.StatusCode, len(goList))
	}
	return false, strings.Join(diffs, "; ")
}

func dashSiteDiffCompareResources(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2List, ok1 := v2Res.JSON.([]any)
	goList, ok2 := goRes.JSON.([]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) || len(v2List) == 0 {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d | V2=%s vs Go=%s",
			len(v2List), len(goList), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	var diffs []string
	for i := range v2List {
		v2T, m1 := v2List[i].(map[string]any)
		goT, m2 := goList[i].(map[string]any)
		if !m1 || !m2 {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T vs Go=%T", i, v2List[i], goList[i]))
			continue
		}
		for _, k := range []string{"site", "site_name", "title", "size", "seeders", "peers", "grabs", "page_url", "pubdate"} {
			if !reflect.DeepEqual(v2T[k], goT[k]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, k, v2T[k], goT[k]))
			}
		}
		v2Enc, _ := v2T["enclosure"].(string)
		goEnc, _ := goT["enclosure"].(string)
		if strings.TrimSpace(v2Enc) == "" || strings.TrimSpace(goEnc) == "" {
			diffs = append(diffs, fmt.Sprintf("[%d].enclosure non-empty: V2=%q vs Go=%q", i, v2Enc, goEnc))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d torrent resources matched", goRes.StatusCode, len(goList))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareUserDataList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2List, ok1 := v2Res.JSON.([]any)
	goList, ok2 := goRes.JSON.([]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2List), len(goList))
	}
	var diffs []string
	for i := range v2List {
		v2Obj, m1 := v2List[i].(map[string]any)
		goObj, m2 := goList[i].(map[string]any)
		if !m1 || !m2 {
			diffs = append(diffs, fmt.Sprintf("[%d] object: V2=%T vs Go=%T", i, v2List[i], goList[i]))
			continue
		}
		if !reflect.DeepEqual(sortedMapKeys(v2Obj), sortedMapKeys(goObj)) {
			diffs = append(diffs, fmt.Sprintf("[%d] keys: V2=%v vs Go=%v", i, sortedMapKeys(v2Obj), sortedMapKeys(goObj)))
		}
		for k, v2Val := range v2Obj {
			if !reflect.DeepEqual(v2Val, goObj[k]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%#v vs Go=%#v", i, k, v2Val, goObj[k]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d latest userdata rows matched exactly", goRes.StatusCode, len(goList))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareUserDataHistory(v2Res, goRes APIProbeResponse, wantSuccess bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, ok1 := v2Res.JSON.(map[string]any)
	goMap, ok2 := goRes.JSON.(map[string]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != wantSuccess || goMap["success"] != wantSuccess {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v want=%v", v2Map["success"], goMap["success"], wantSuccess))
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("envelope_keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	v2List, l1 := v2Map["data"].([]any)
	goList, l2 := goMap["data"].([]any)
	if !l1 || !l2 {
		diffs = append(diffs, fmt.Sprintf("data_array: V2=%T vs Go=%T", v2Map["data"], goMap["data"]))
	} else if len(v2List) != len(goList) {
		diffs = append(diffs, fmt.Sprintf("data_count: V2=%d vs Go=%d", len(v2List), len(goList)))
	} else {
		for i := range v2List {
			v2Row, r1 := v2List[i].(map[string]any)
			goRow, r2 := goList[i].(map[string]any)
			if !r1 || !r2 {
				diffs = append(diffs, fmt.Sprintf("data[%d] object", i))
				continue
			}
			if !reflect.DeepEqual(sortedMapKeys(v2Row), sortedMapKeys(goRow)) {
				diffs = append(diffs, fmt.Sprintf("data[%d] keys: V2=%v vs Go=%v", i, sortedMapKeys(v2Row), sortedMapKeys(goRow)))
			}
			for k, v2Val := range v2Row {
				if !reflect.DeepEqual(v2Val, goRow[k]) {
					diffs = append(diffs, fmt.Sprintf("data[%d].%s: V2=%#v vs Go=%#v", i, k, v2Val, goRow[k]))
				}
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v %d history rows matched", goRes.StatusCode, wantSuccess, len(goList))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func dashSiteDiffCompareAuthSites(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, ok1 := v2Res.JSON.(map[string]any)
	goMap, ok2 := goRes.JSON.(map[string]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	// V2 uses a deterministic SitesHelper stub (closed-source module absent in OSS checkout).
	// Verify every stubbed auth site key exists in Go's catalog with matching {name, params} shape.
	var diffs []string
	for siteKey, v2EntryRaw := range v2Map {
		goEntryRaw, exists := goMap[siteKey]
		if !exists {
			diffs = append(diffs, fmt.Sprintf("missing auth site %q in Go", siteKey))
			continue
		}
		v2Entry, e1 := v2EntryRaw.(map[string]any)
		goEntry, e2 := goEntryRaw.(map[string]any)
		if !e1 || !e2 {
			diffs = append(diffs, fmt.Sprintf("%s entry object: V2=%T vs Go=%T", siteKey, v2EntryRaw, goEntryRaw))
			continue
		}
		if v2Entry["name"] != goEntry["name"] {
			diffs = append(diffs, fmt.Sprintf("%s.name: V2=%v vs Go=%v", siteKey, v2Entry["name"], goEntry["name"]))
		}
		if _, hasParams := goEntry["params"].(map[string]any); !hasParams {
			diffs = append(diffs, fmt.Sprintf("%s.params missing/non-object in Go", siteKey))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d auth sites dict shape matched (V2 stub=%d, Go builtin=%d)", goRes.StatusCode, len(v2Map), len(goMap))
	}
	return false, strings.Join(diffs, "; ")
}

func dashSiteDiffCompareSupportingSites(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, ok1 := v2Res.JSON.(map[string]any)
	goMap, ok2 := goRes.JSON.(map[string]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	// V2 uses deterministic SitesHelper stub (closed-source module absent in OSS checkout).
	// Verify every stubbed domain exists in Go's /site/supporting response with exact {name, url, public} keys.
	var diffs []string
	for dom, v2EntryRaw := range v2Map {
		goEntryRaw, exists := goMap[dom]
		if !exists {
			diffs = append(diffs, fmt.Sprintf("missing supporting domain %q in Go", dom))
			continue
		}
		v2Entry, e1 := v2EntryRaw.(map[string]any)
		goEntry, e2 := goEntryRaw.(map[string]any)
		if !e1 || !e2 {
			diffs = append(diffs, fmt.Sprintf("%s entry object: V2=%T vs Go=%T", dom, v2EntryRaw, goEntryRaw))
			continue
		}
		if !reflect.DeepEqual(sortedMapKeys(v2Entry), sortedMapKeys(goEntry)) {
			diffs = append(diffs, fmt.Sprintf("%s keys: V2=%v vs Go=%v", dom, sortedMapKeys(v2Entry), sortedMapKeys(goEntry)))
		}
		if !reflect.DeepEqual(v2Entry, goEntry) {
			diffs = append(diffs, fmt.Sprintf("%s value: V2=%#v vs Go=%#v", dom, v2Entry, goEntry))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d supporting sites dict matched (V2 stub=%d, Go catalog=%d)", goRes.StatusCode, len(v2Map), len(goMap))
	}
	return false, strings.Join(diffs, "; ")
}

func dashSiteDiffCompareSiteStatisticCounts(v2Res, goRes APIProbeResponse, wantDomain string, wantSuccess, wantFail float64) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, ok1 := v2Res.JSON.(map[string]any)
	goMap, ok2 := goRes.JSON.(map[string]any)
	if !ok1 || !ok2 {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap)))
	}
	if v2Map["domain"] != wantDomain || goMap["domain"] != wantDomain {
		diffs = append(diffs, fmt.Sprintf("domain: V2=%v Go=%v want=%s", v2Map["domain"], goMap["domain"], wantDomain))
	}
	if v2Map["success"] != wantSuccess || goMap["success"] != wantSuccess {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v want=%v", v2Map["success"], goMap["success"], wantSuccess))
	}
	if v2Map["fail"] != wantFail || goMap["fail"] != wantFail {
		diffs = append(diffs, fmt.Sprintf("fail: V2=%v Go=%v want=%v", v2Map["fail"], goMap["fail"], wantFail))
	}
	if v2Map["lst_state"] != float64(0) || goMap["lst_state"] != float64(0) {
		diffs = append(diffs, fmt.Sprintf("lst_state: V2=%v Go=%v want=0", v2Map["lst_state"], goMap["lst_state"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d post-test statistic matched (success=%.0f fail=%.0f)", goRes.StatusCode, wantSuccess, wantFail)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}
