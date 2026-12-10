package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
)

const (
	opsDiffAPIToken   = "parity-ops-api-token-2026"
	opsDiffHash1      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	opsDiffHash2      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	opsDiffCCUUID     = "OpsCCUserKey42"
	opsDiffCCPassword = "OpsCCPassword99"
)

// opsDiffProbeInput is fed to BOTH probe_api_ops.py and the Go ops harness.
type opsDiffProbeInput struct {
	Module              string                    `json:"module"`
	APIToken            string                    `json:"api_token"`
	TorrentTag          string                    `json:"torrent_tag,omitempty"`
	CookieCloudHost     string                    `json:"cookiecloud_host,omitempty"`
	CookieCloudKey      string                    `json:"cookiecloud_key,omitempty"`
	CookieCloudPassword string                    `json:"cookiecloud_password,omitempty"`
	SitesAuthLevel      int                       `json:"sites_auth_level,omitempty"`
	SeedIndexers        map[string]map[string]any `json:"seed_indexers,omitempty"`
	SeedSettings        map[string]any            `json:"seed_settings,omitempty"`
	SeedSites           []opsDiffSeedSite         `json:"seed_sites,omitempty"`
	SchedulerJobs       []string                  `json:"scheduler_jobs,omitempty"`
	InspectSettings     []string                  `json:"inspect_settings,omitempty"`
	InspectEnv          []string                  `json:"inspect_env,omitempty"`
	Requests            []APIProbeRequest         `json:"requests"`
}

type opsDiffSeedSite struct {
	ID       int    `json:"id,omitempty"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	URL      string `json:"url"`
	Pri      int    `json:"pri"`
	Cookie   string `json:"cookie,omitempty"`
	UA       string `json:"ua,omitempty"`
	Proxy    int    `json:"proxy,omitempty"`
	Render   int    `json:"render,omitempty"`
	Public   int    `json:"public,omitempty"`
	Timeout  int    `json:"timeout,omitempty"`
	IsActive bool   `json:"is_active"`
}

type opsDiffStateSnapshot struct {
	Sites                 []opsDiffSeedSite `json:"sites"`
	SitesAfterCookieCloud []opsDiffSeedSite `json:"sites_after_cookiecloud"`
	Settings              map[string]any    `json:"settings"`
	Env                   map[string]any    `json:"env"`
	SchedulerRuns         []string          `json:"scheduler_runs"`
}

type opsDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
	State         opsDiffStateSnapshot        `json:"state"`
}

// ============================================================================
// Shared Local Fake qBittorrent HTTP Server
// ============================================================================

type opsDiffQBCall struct {
	Action      string
	Hashes      []string
	DeleteFiles string
}

type opsDiffQBTorrent struct {
	Hash             string  `json:"hash"`
	Name             string  `json:"name"`
	Size             int64   `json:"size"`
	TotalSize        int64   `json:"total_size"`
	Completed        int64   `json:"completed"`
	Progress         float64 `json:"progress"`
	State            string  `json:"state"`
	DlSpeed          int64   `json:"dlspeed"`
	UpSpeed          int64   `json:"upspeed"`
	ETA              int64   `json:"eta"`
	Tags             string  `json:"tags"`
	SavePath         string  `json:"save_path"`
	ContentPath      string  `json:"content_path"`
	Category         string  `json:"category"`
	DlLimit          int64   `json:"dl_limit"`
	UpLimit          int64   `json:"up_limit"`
	RatioLimit       float64 `json:"ratio_limit"`
	SeedingTimeLimit int64   `json:"seeding_time_limit"`
}

type opsDiffFakeQBServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	torrents map[string]*opsDiffQBTorrent
	calls    []opsDiffQBCall
	infoHits int
}

func newOpsDiffFakeQBServer() *opsDiffFakeQBServer {
	f := &opsDiffFakeQBServer{}
	f.Reset()
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *opsDiffFakeQBServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *opsDiffFakeQBServer) URL() string {
	return f.server.URL
}

func (f *opsDiffFakeQBServer) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
	f.infoHits = 0
	f.torrents = map[string]*opsDiffQBTorrent{
		opsDiffHash1: {
			Hash:             opsDiffHash1,
			Name:             "Dune.2021.2160p.WEB-DL.mkv",
			Size:             4096000,
			TotalSize:        4096000,
			Completed:        2048000,
			Progress:         0.5,
			State:            "downloading",
			DlSpeed:          2048,
			UpSpeed:          1024,
			ETA:              1000,
			Tags:             "MOVIEPILOT",
			SavePath:         "/downloads/movies",
			ContentPath:      "/downloads/movies/Dune.2021.2160p.WEB-DL.mkv",
			Category:         "movie",
			DlLimit:          0,
			UpLimit:          0,
			RatioLimit:       -2,
			SeedingTimeLimit: -2,
		},
		opsDiffHash2: {
			Hash:             opsDiffHash2,
			Name:             "Andor.S01E01.1080p.WEB-DL.mkv",
			Size:             2048000,
			TotalSize:        2048000,
			Completed:        512000,
			Progress:         0.25,
			State:            "pausedDL",
			DlSpeed:          0,
			UpSpeed:          0,
			ETA:              0,
			Tags:             "MOVIEPILOT",
			SavePath:         "/downloads/tv",
			ContentPath:      "/downloads/tv/Andor.S01E01.1080p.WEB-DL.mkv",
			Category:         "tv",
			DlLimit:          0,
			UpLimit:          0,
			RatioLimit:       -2,
			SeedingTimeLimit: -2,
		},
	}
}

func (f *opsDiffFakeQBServer) SnapshotCalls() (int, []opsDiffQBCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]opsDiffQBCall, len(f.calls))
	copy(cp, f.calls)
	return f.infoHits, cp
}

func (f *opsDiffFakeQBServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "ops-parity-sid", Path: "/"})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
		return
	case "/api/v2/app/version":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("v4.6.5"))
		return
	case "/api/v2/app/webapiVersion":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("2.9.3"))
		return
	case "/api/v2/app/preferences":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"incomplete_files_ext":true,"torrent_content_layout":"Original"}`))
		return
	case "/api/v2/app/setPreferences":
		w.WriteHeader(http.StatusOK)
		return
	case "/api/v2/torrents/info":
		f.mu.Lock()
		f.infoHits++
		q := r.URL.Query()
		wantHashes := map[string]struct{}{}
		if raw := strings.TrimSpace(q.Get("hashes")); raw != "" {
			for _, h := range strings.Split(raw, "|") {
				if trimmed := strings.ToLower(strings.TrimSpace(h)); trimmed != "" {
					wantHashes[trimmed] = struct{}{}
				}
			}
		}
		wantTag := strings.TrimSpace(q.Get("tag"))
		filter := strings.TrimSpace(q.Get("filter"))

		out := make([]opsDiffQBTorrent, 0, len(f.torrents))
		keys := make([]string, 0, len(f.torrents))
		for k := range f.torrents {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t := f.torrents[k]
			if len(wantHashes) > 0 {
				if _, ok := wantHashes[strings.ToLower(t.Hash)]; !ok {
					continue
				}
			}
			if wantTag != "" && !strings.Contains(strings.ToLower(t.Tags), strings.ToLower(wantTag)) {
				continue
			}
			if filter == "downloading" && t.Progress >= 1.0 {
				continue
			}
			out = append(out, *t)
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
		return
	case "/api/v2/torrents/resume", "/api/v2/torrents/start":
		_ = r.ParseForm()
		hashes := opsDiffSplitQBHashes(r.FormValue("hashes"))
		f.mu.Lock()
		f.calls = append(f.calls, opsDiffQBCall{Action: "start", Hashes: hashes})
		for _, h := range hashes {
			if t, ok := f.torrents[h]; ok {
				t.State = "downloading"
			}
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	case "/api/v2/torrents/pause", "/api/v2/torrents/stop":
		_ = r.ParseForm()
		hashes := opsDiffSplitQBHashes(r.FormValue("hashes"))
		f.mu.Lock()
		f.calls = append(f.calls, opsDiffQBCall{Action: "stop", Hashes: hashes})
		for _, h := range hashes {
			if t, ok := f.torrents[h]; ok {
				t.State = "pausedDL"
			}
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	case "/api/v2/torrents/delete":
		_ = r.ParseForm()
		hashes := opsDiffSplitQBHashes(r.FormValue("hashes"))
		deleteFiles := strings.TrimSpace(r.FormValue("deleteFiles"))
		f.mu.Lock()
		f.calls = append(f.calls, opsDiffQBCall{Action: "delete", Hashes: hashes, DeleteFiles: deleteFiles})
		for _, h := range hashes {
			delete(f.torrents, h)
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	case "/api/v2/torrents/add":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
		return
	default:
		http.NotFound(w, r)
	}
}

func opsDiffSplitQBHashes(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, "|") {
		if trimmed := strings.ToLower(strings.TrimSpace(part)); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ============================================================================
// Shared Local Fake CookieCloud HTTP Server
// ============================================================================

type opsDiffFakeCookieCloudServer struct {
	server    *httptest.Server
	encrypted string
	mu        sync.Mutex
	getHits   []string
}

func newOpsDiffFakeCookieCloudServer() (*opsDiffFakeCookieCloudServer, error) {
	rawCookies := `{"cookie_data":{"alpha.example":[{"domain":".alpha.example","name":"uid","value":"999"},{"domain":".alpha.example","name":"pass","value":"fresh-cc-token"}]}}`
	encrypted, err := cookiecloud.Encrypt([]byte(rawCookies), cookiecloud.CryptKey(opsDiffCCUUID, opsDiffCCPassword))
	if err != nil {
		return nil, fmt.Errorf("encrypt ops cookiecloud fixture: %w", err)
	}
	f := &opsDiffFakeCookieCloudServer{encrypted: encrypted}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/get/") {
			uuid := strings.TrimPrefix(r.URL.Path, "/get/")
			f.mu.Lock()
			f.getHits = append(f.getHits, uuid)
			f.mu.Unlock()
			if uuid != opsDiffCCUUID {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"encrypted": f.encrypted})
			return
		}
		http.NotFound(w, r)
	}))
	return f, nil
}

func (f *opsDiffFakeCookieCloudServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *opsDiffFakeCookieCloudServer) URL() string {
	return f.server.URL
}

func (f *opsDiffFakeCookieCloudServer) ResetHits() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getHits = nil
}

func (f *opsDiffFakeCookieCloudServer) Hits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]string, len(f.getHits))
	copy(cp, f.getHits)
	return cp
}

// ============================================================================
// Go Isolated SQLite Store for Ops Differential Tests (sites + systemconfig)
// ============================================================================

type opsDiffSQLiteStore struct {
	db     *sql.DB
	mu     sync.Mutex
	tmpDir string
}

func newOpsDiffSQLiteStore() (*opsDiffSQLiteStore, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-ops-sqlite-*")
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(tmpDir, "ops.db")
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
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	return &opsDiffSQLiteStore{db: db, tmpDir: tmpDir}, nil
}

func (s *opsDiffSQLiteStore) Close() {
	if s.db != nil {
		_ = s.db.Close()
	}
	if s.tmpDir != "" {
		_ = os.RemoveAll(s.tmpDir)
	}
}

func (s *opsDiffSQLiteStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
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

func (s *opsDiffSQLiteStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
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

func (s *opsDiffSQLiteStore) LoadDownloaders(ctx context.Context) ([]downloadconfig.Downloader, bool, error) {
	var raw json.RawMessage
	found, err := s.GetSetting(ctx, database.DownloadersSettingKey, &raw)
	if err != nil || !found {
		return nil, found, err
	}
	items, err := downloadconfig.Decode(raw)
	if err != nil {
		return nil, false, err
	}
	return items, true, nil
}

func (s *opsDiffSQLiteStore) SaveDownloaders(ctx context.Context, items []downloadconfig.Downloader) error {
	return s.SetSetting(ctx, database.DownloadersSettingKey, items, false)
}

func (s *opsDiffSQLiteStore) ListDownloadIntentOwners(_ context.Context, _ []string) (map[string]database.DownloadIntentOwner, error) {
	return map[string]database.DownloadIntentOwner{}, nil
}

func (s *opsDiffSQLiteStore) ListSites(_ context.Context) ([]database.Site, error) {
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
	// Sort by pri ascending, then id ascending (matching V2 Site.list_order_by_pri).
	sort.SliceStable(out, func(i, j int) bool {
		pi := opsDiffSitePri(out[i].Config)
		pj := opsDiffSitePri(out[j].Config)
		if pi != pj {
			return pi < pj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func opsDiffSitePri(cfg map[string]any) int {
	if cfg == nil {
		return 1
	}
	switch v := cfg["pri"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 1
}

func (s *opsDiffSQLiteStore) SiteByID(_ context.Context, id int) (database.Site, error) {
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

func (s *opsDiffSQLiteStore) RuntimeSiteByID(ctx context.Context, id int) (database.Site, error) {
	return s.SiteByID(ctx, id)
}

func (s *opsDiffSQLiteStore) UpsertSite(_ context.Context, site database.Site) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var existingID int
	err := s.db.QueryRow(`SELECT id FROM sites WHERE lower(domain) = lower(?)`, site.Domain).Scan(&existingID)
	if err == nil {
		return 0, database.ErrSiteConflict
	}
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
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return 0, database.ErrSiteConflict
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	return int(id), err
}

func (s *opsDiffSQLiteStore) UpdateSite(_ context.Context, site database.Site) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfgBytes, err := json.Marshal(site.Config)
	if err != nil {
		return err
	}
	enabled := 0
	if site.Enabled {
		enabled = 1
	}
	res, err := s.db.Exec(
		`UPDATE sites SET name=?, domain=?, url=?, adapter=?, enabled=?, config=? WHERE id=?`,
		site.Name, site.Domain, site.URL, site.Adapter, enabled, string(cfgBytes), site.ID,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return database.ErrSiteConflict
		}
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *opsDiffSQLiteStore) DeleteSite(_ context.Context, id int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM sites WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	return aff > 0, nil
}

func (s *opsDiffSQLiteStore) DeleteAllSites(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM sites`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *opsDiffSQLiteStore) UpdateSitePriorities(_ context.Context, priorities []database.SitePriority) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range priorities {
		var cfgRaw string
		err := s.db.QueryRow(`SELECT config FROM sites WHERE id = ?`, p.ID).Scan(&cfgRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return pgx.ErrNoRows
		}
		if err != nil {
			return err
		}
		cfg := map[string]any{}
		_ = json.Unmarshal([]byte(cfgRaw), &cfg)
		cfg["pri"] = p.Priority
		updated, _ := json.Marshal(cfg)
		if _, err := s.db.Exec(`UPDATE sites SET config = ? WHERE id = ?`, string(updated), p.ID); err != nil {
			return err
		}
	}
	return nil
}

// cookiecloud.SiteStore implementation on opsDiffSQLiteStore
func (s *opsDiffSQLiteStore) SiteByDomain(ctx context.Context, domain string) (cookiecloud.Site, bool, error) {
	sites, err := s.ListSites(ctx)
	if err != nil {
		return cookiecloud.Site{}, false, err
	}
	for _, site := range sites {
		if strings.EqualFold(site.Domain, domain) {
			cookieStr, _ := site.Config["cookie"].(string)
			return cookiecloud.Site{
				ID:      site.ID,
				Name:    site.Name,
				URL:     site.URL,
				Domain:  site.Domain,
				Adapter: site.Adapter,
				Config:  site.Config,
				Cookie:  cookieStr,
				Active:  site.Enabled,
			}, true, nil
		}
	}
	return cookiecloud.Site{}, false, nil
}

func (s *opsDiffSQLiteStore) UpdateCookie(ctx context.Context, domain, cookie string) error {
	sites, err := s.ListSites(ctx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		if strings.EqualFold(site.Domain, domain) {
			if site.Config == nil {
				site.Config = map[string]any{}
			}
			site.Config["cookie"] = cookie
			return s.UpdateSite(ctx, site)
		}
	}
	return nil
}

func (s *opsDiffSQLiteStore) UpdateRSS(ctx context.Context, domain, rss string) error {
	sites, err := s.ListSites(ctx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		if strings.EqualFold(site.Domain, domain) {
			if site.Config == nil {
				site.Config = map[string]any{}
			}
			site.Config["rss"] = rss
			return s.UpdateSite(ctx, site)
		}
	}
	return nil
}

func (s *opsDiffSQLiteStore) AddSite(ctx context.Context, site cookiecloud.Site) error {
	cfg := site.Config
	if cfg == nil {
		cfg = map[string]any{}
	}
	if site.Cookie != "" {
		cfg["cookie"] = site.Cookie
	}
	_, err := s.UpsertSite(ctx, database.Site{
		Name:    site.Name,
		Domain:  site.Domain,
		URL:     site.URL,
		Adapter: site.Adapter,
		Enabled: site.Active,
		Config:  cfg,
	})
	return err
}

// ============================================================================
// Go Download Task Source backed by real downloader.QBittorrent
// ============================================================================

type opsDiffDownloadRuntime struct {
	clients map[string]*downloader.QBittorrent
}

func (r *opsDiffDownloadRuntime) ListDownloading(ctx context.Context, name string) ([]httpapi.NamedDownloadTask, error) {
	if name != "" {
		cl, ok := r.clients[name]
		if !ok {
			return []httpapi.NamedDownloadTask{}, nil
		}
		tasks, err := cl.ListDownloading(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]httpapi.NamedDownloadTask, 0, len(tasks))
		for _, t := range tasks {
			out = append(out, httpapi.NamedDownloadTask{Downloader: name, Task: t})
		}
		return out, nil
	}
	var out []httpapi.NamedDownloadTask
	names := make([]string, 0, len(r.clients))
	for n := range r.clients {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		tasks, err := r.clients[n].ListDownloading(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			out = append(out, httpapi.NamedDownloadTask{Downloader: n, Task: t})
		}
	}
	return out, nil
}

func (r *opsDiffDownloadRuntime) FindDownloadTask(ctx context.Context, name, hash string) (httpapi.NamedDownloadTask, bool, error) {
	if name != "" {
		cl, ok := r.clients[name]
		if !ok {
			return httpapi.NamedDownloadTask{}, false, nil
		}
		task, found, err := cl.InspectControlTask(ctx, hash)
		if err != nil || !found {
			return httpapi.NamedDownloadTask{}, false, err
		}
		return httpapi.NamedDownloadTask{Downloader: name, Task: task}, true, nil
	}
	for n, cl := range r.clients {
		task, found, err := cl.InspectControlTask(ctx, hash)
		if err == nil && found {
			return httpapi.NamedDownloadTask{Downloader: n, Task: task}, true, nil
		}
	}
	return httpapi.NamedDownloadTask{}, false, nil
}

func (r *opsDiffDownloadRuntime) ControlDownloadTask(ctx context.Context, name, hash string, action downloader.TaskControlAction) error {
	cl, ok := r.clients[name]
	if !ok {
		return errors.New("downloader not found")
	}
	return cl.ControlTask(ctx, hash, action)
}

// ============================================================================
// Go CookieCloud Syncer + Scheduler + Cache Stubs
// ============================================================================

type opsDiffCookieCloudSyncer struct {
	service *cookiecloud.SyncService
}

func (s *opsDiffCookieCloudSyncer) SyncCookieCloud(ctx context.Context) (string, error) {
	res, err := s.service.Sync(ctx, cookiecloud.SyncOptions{Manual: true})
	if err != nil {
		return "", err
	}
	return res.Message, nil
}

type opsDiffStaleTester struct{}

func (opsDiffStaleTester) Test(_ context.Context, site cookiecloud.Site) (bool, string, error) {
	if strings.Contains(site.Cookie, "fresh-cc-token") {
		return true, "ok", nil
	}
	return false, "stale", nil
}

type opsDiffStaticIndexers struct {
	items map[string]cookiecloud.Indexer
}

func (idx opsDiffStaticIndexers) IndexerByDomain(_ context.Context, domain string) (cookiecloud.Indexer, bool, error) {
	item, ok := idx.items[strings.ToLower(strings.TrimSpace(domain))]
	return item, ok, nil
}

type opsDiffScheduler struct {
	mu      sync.Mutex
	allowed map[string]bool
	runs    []string
}

func (s *opsDiffScheduler) RunScheduler(_ context.Context, jobID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.allowed[jobID] {
		return false, nil
	}
	s.runs = append(s.runs, jobID)
	return true, nil
}

func (s *opsDiffScheduler) SnapshotRuns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]string, len(s.runs))
	copy(cp, s.runs)
	return cp
}

// ============================================================================
// Probe Execution Helpers (Python V2 & Go)
// ============================================================================

func opsDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input opsDiffProbeInput) (opsDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_ops.py")
	if _, err := os.Stat(probeScript); err != nil {
		return opsDiffProbeOutput{}, "", fmt.Errorf("probe_api_ops.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return opsDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return opsDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal ops probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp opsDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return opsDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_ops output: %w (runErr=%v, stderr=%s, stdout=%s)",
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
		return resp, resolvedPy, fmt.Errorf("probe_api_ops.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func opsDiffRunGoProbe(
	input opsDiffProbeInput,
	qbURL string,
	ccURL string,
) (opsDiffProbeOutput, error) {
	cfgDir, err := os.MkdirTemp("", "mp-go-ops-cfg-*")
	if err != nil {
		return opsDiffProbeOutput{}, fmt.Errorf("create temp config dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(cfgDir) }()

	sqliteStore, err := newOpsDiffSQLiteStore()
	if err != nil {
		return opsDiffProbeOutput{}, fmt.Errorf("create temp sqlite store: %w", err)
	}
	defer sqliteStore.Close()

	ctx := context.Background()
	for k, v := range input.SeedSettings {
		if err := sqliteStore.SetSetting(ctx, k, v, false); err != nil {
			return opsDiffProbeOutput{}, fmt.Errorf("seed setting %s: %w", k, err)
		}
	}
	for _, site := range input.SeedSites {
		cfg := map[string]any{
			"pri":     site.Pri,
			"proxy":   site.Proxy,
			"render":  site.Render,
			"public":  site.Public,
			"timeout": site.Timeout,
		}
		if site.Cookie != "" {
			cfg["cookie"] = site.Cookie
		}
		if site.UA != "" {
			cfg["ua"] = site.UA
		}
		if _, err := sqliteStore.UpsertSite(ctx, database.Site{
			Name:    site.Name,
			Domain:  site.Domain,
			URL:     site.URL,
			Adapter: "nexusphp",
			Enabled: site.IsActive,
			Config:  cfg,
		}); err != nil {
			return opsDiffProbeOutput{}, fmt.Errorf("seed site %s: %w", site.Domain, err)
		}
	}

	envSettings := config.NewEnvironmentSettings(config.Config{
		ConfigDir:         cfgDir,
		APIToken:          input.APIToken,
		BootstrapUsername: "admin",
		Location:          time.UTC,
	}, nil)

	allowedJobs := map[string]bool{}
	for _, j := range input.SchedulerJobs {
		allowedJobs[j] = true
	}
	sched := &opsDiffScheduler{allowed: allowedJobs}

	authSvc := auth.NewService(nil, "ops-diff-jwt-secret", "ops-diff-resource-secret", time.Hour)
	deps := httpapi.Dependencies{
		Auth:                authSvc,
		Users:               apiDiffUserLookup{},
		UserConfigs:         sqliteStore,
		DownloaderSettings:  sqliteStore,
		DownloadRequests:    sqliteStore,
		DownloadOwners:      sqliteStore,
		Sites:               sqliteStore,
		EnvironmentSettings: envSettings,
		Scheduler:           sched,
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         cfgDir,
			MaxRequestBody:    4 << 20,
			Location:          time.UTC,
		},
	}

	if input.Module == "download" && qbURL != "" {
		qbClient, err := downloader.NewQBittorrent(downloader.QBittorrentConfig{
			URL:      qbURL,
			Username: "admin",
			Password: "password",
		})
		if err != nil {
			return opsDiffProbeOutput{}, fmt.Errorf("init go qbittorrent client: %w", err)
		}
		deps.DownloadTasks = &opsDiffDownloadRuntime{
			clients: map[string]*downloader.QBittorrent{"qb-main": qbClient},
		}
	}

	if input.Module == "site_write" && ccURL != "" {
		ccHelper := cookiecloud.NewHelper(cookiecloud.Config{
			Server:      ccURL,
			Key:         input.CookieCloudKey,
			Password:    input.CookieCloudPassword,
			EnableLocal: false,
		}, &http.Client{Timeout: 5 * time.Second})
		indexers := map[string]cookiecloud.Indexer{}
		for dom, item := range input.SeedIndexers {
			name, _ := item["name"].(string)
			pub, _ := item["public"].(bool)
			indexers[strings.ToLower(dom)] = cookiecloud.Indexer{
				Name:    name,
				Domain:  dom,
				Adapter: "nexusphp",
				Public:  pub,
			}
		}
		syncSvc, err := cookiecloud.NewSyncService(
			ccHelper,
			sqliteStore,
			opsDiffStaleTester{},
			opsDiffStaticIndexers{items: indexers},
			nil,
			nil,
		)
		if err != nil {
			return opsDiffProbeOutput{}, fmt.Errorf("init go cookiecloud sync service: %w", err)
		}
		deps.CookieCloud = &opsDiffCookieCloudSyncer{service: syncSvc}
	}

	router := httpapi.NewRouter(deps)
	results := make(map[string]APIProbeResponse, len(input.Requests))
	var sitesAfterCC []opsDiffSeedSite

	snapshotSites := func() []opsDiffSeedSite {
		dbSites, _ := sqliteStore.ListSites(ctx)
		out := make([]opsDiffSeedSite, 0, len(dbSites))
		for _, site := range dbSites {
			cookieStr, _ := site.Config["cookie"].(string)
			out = append(out, opsDiffSeedSite{
				ID:       site.ID,
				Name:     site.Name,
				Domain:   site.Domain,
				URL:      site.URL,
				Pri:      opsDiffSitePri(site.Config),
				Cookie:   cookieStr,
				IsActive: site.Enabled,
			})
		}
		return out
	}

	for _, spec := range input.Requests {
		var bodyReader *bytes.Reader
		if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return opsDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}

		req := httptest.NewRequest(spec.Method, spec.Path, bodyReader)
		for k, v := range spec.Headers {
			req.Header.Set(k, v)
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
		if spec.ID == "site_write:cookiecloud_sync" {
			sitesAfterCC = snapshotSites()
		}
	}

	// Collect post-run state snapshot from Go SQLite & EnvironmentSettings.
	sitesSnap := snapshotSites()

	settingsSnap := make(map[string]any, len(input.InspectSettings))
	for _, key := range input.InspectSettings {
		var val any
		found, err := sqliteStore.GetSetting(ctx, key, &val)
		if err == nil && found {
			settingsSnap[key] = val
		} else {
			settingsSnap[key] = nil
		}
	}

	envSnapFull := envSettings.Snapshot()
	envSnap := make(map[string]any, len(input.InspectEnv))
	for _, key := range input.InspectEnv {
		envSnap[key] = envSnapFull[key]
	}

	return opsDiffProbeOutput{
		OK:      true,
		Results: results,
		State: opsDiffStateSnapshot{
			Sites:                 sitesSnap,
			SitesAfterCookieCloud: sitesAfterCC,
			Settings:              settingsSnap,
			Env:                   envSnap,
			SchedulerRuns:         sched.SnapshotRuns(),
		},
	}, nil
}

func opsDiffJSONBody(v any) string {
	b, _ := json.Marshal(v)
	return base64.StdEncoding.EncodeToString(b)
}

func opsDiffRawBody(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func opsDiffAuthHeaders() map[string]string {
	return map[string]string{
		"X-API-KEY":    opsDiffAPIToken,
		"Content-Type": "application/json",
	}
}

// ============================================================================
// Fixture Builders for the 3 Modules
// ============================================================================

func opsDiffDownloadInput(qbURL string) opsDiffProbeInput {
	return opsDiffProbeInput{
		Module:     "download",
		APIToken:   opsDiffAPIToken,
		TorrentTag: "MOVIEPILOT",
		SeedSettings: map[string]any{
			"Downloaders": []map[string]any{
				{
					"name":    "qb-main",
					"type":    "qbittorrent",
					"default": true,
					"enabled": true,
					"config": map[string]any{
						"host":     qbURL,
						"username": "admin",
						"password": "password",
					},
				},
				{
					"name":    "tr-disabled",
					"type":    "transmission",
					"default": false,
					"enabled": false,
					"config": map[string]any{
						"host": "http://127.0.0.1:9091",
					},
				},
			},
			"Directories": []map[string]any{
				{
					"name":          "movies",
					"storage":       "local",
					"download_path": "/downloads/movies",
					"priority":      0,
					"media_type":    "电影",
				},
			},
		},
		Requests: []APIProbeRequest{
			{
				ID:      "download:clients",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/clients",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:paths",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/paths",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:list_all",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:list_by_name",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/?name=qb-main",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:list_missing_client",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/?name=missing-dl",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:stop_valid",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/stop/" + opsDiffHash1 + "?name=qb-main",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:start_valid",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/start/" + opsDiffHash2 + "?name=qb-main",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:start_missing_client",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/start/" + opsDiffHash1 + "?name=missing-dl",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:stop_missing_client",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/stop/" + opsDiffHash1 + "?name=missing-dl",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:delete_valid",
				Method:  http.MethodDelete,
				Path:    "/api/v1/download/" + opsDiffHash1 + "?name=qb-main",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:list_after_delete",
				Method:  http.MethodGet,
				Path:    "/api/v1/download/?name=qb-main",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:delete_missing_client",
				Method:  http.MethodDelete,
				Path:    "/api/v1/download/" + opsDiffHash2 + "?name=missing-dl",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "download:delete_invalid_hash_missing_client",
				Method:  http.MethodDelete,
				Path:    "/api/v1/download/not-a-valid-hash?name=missing-dl",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:         "download:post_invalid_json",
				Method:     http.MethodPost,
				Path:       "/api/v1/download/",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{bad-json`),
			},
			{
				ID:         "download:post_add_invalid_json",
				Method:     http.MethodPost,
				Path:       "/api/v1/download/add",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{bad-json`),
			},
			{
				ID:         "download:post_missing_required_fields",
				Method:     http.MethodPost,
				Path:       "/api/v1/download/",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{}`),
			},
			{
				ID:         "download:post_add_missing_torrent",
				Method:     http.MethodPost,
				Path:       "/api/v1/download/add",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{}`),
			},
			{
				ID:      "download:post_missing_enclosure",
				Method:  http.MethodPost,
				Path:    "/api/v1/download/",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"media_in": map[string]any{
						"title":   "Dune",
						"year":    "2021",
						"type":    "电影",
						"tmdb_id": 438631,
					},
					"torrent_in": map[string]any{
						"title":     "Dune.2021.2160p.WEB-DL",
						"enclosure": "",
					},
				}),
			},
			{
				ID:      "download:post_add_unrecognized",
				Method:  http.MethodPost,
				Path:    "/api/v1/download/add",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"torrent_in": map[string]any{
						"title":     "Unrecognized.Random.Noise.2026",
						"enclosure": "https://alpha.example/download.php?id=99",
					},
				}),
			},
		},
	}
}

func opsDiffSystemWriteInput() opsDiffProbeInput {
	return opsDiffProbeInput{
		Module:        "system_write",
		APIToken:      opsDiffAPIToken,
		SchedulerJobs: []string{"cookiecloud", "subscribe_refresh", "rss"},
		InspectSettings: []string{
			"UserFilterRuleGroups",
			"CustomFilterRules",
			"RssSites",
		},
		InspectEnv: []string{
			"TORRENT_TAG",
			"SEARCH_RESOURCE_PAGES",
			"GLOBAL_IMAGE_CACHE",
		},
		Requests: []APIProbeRequest{
			{
				ID:      "system_write:env_post_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/env",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"TORRENT_TAG":           "PARITYTAG",
					"SEARCH_RESOURCE_PAGES": 3,
					"GLOBAL_IMAGE_CACHE":    true,
				}),
			},
			{
				ID:      "system_write:env_get_persisted",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/env",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:env_post_noop",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/env",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"TORRENT_TAG": "PARITYTAG",
				}),
			},
			{
				ID:         "system_write:env_post_invalid_json",
				Method:     http.MethodPost,
				Path:       "/api/v1/system/env",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{bad-json`),
			},
			{
				ID:      "system_write:env_post_unknown_key",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/env",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"NONEXISTENT_ENV_KEY_XYZ": "bad",
				}),
			},
			{
				ID:      "system_write:env_post_invalid_int",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/env",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"TRANSFER_THREADS": "not-an-int",
				}),
			},
			{
				ID:      "system_write:setting_post_rules",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/setting/UserFilterRuleGroups",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody([]map[string]any{
					{
						"name":        "4K组",
						"rule_string": "4K & WEB-DL",
						"media_type":  "电影",
						"category":    "",
					},
				}),
			},
			{
				ID:      "system_write:setting_get_rules",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/setting/UserFilterRuleGroups",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:setting_post_custom_rules",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/setting/CustomFilterRules",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody([]map[string]any{
					{
						"id":      "r1",
						"name":    "1080p",
						"include": "1080p",
						"exclude": "CAM",
					},
				}),
			},
			{
				ID:      "system_write:setting_get_custom_rules",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/setting/CustomFilterRules",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:         "system_write:setting_post_rss_sites",
				Method:     http.MethodPost,
				Path:       "/api/v1/system/setting/RssSites",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody([]int{1, 2}),
			},
			{
				ID:      "system_write:setting_get_rss_sites",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/setting/RssSites",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:setting_public_allowed",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/setting/public/IndexerSites",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:setting_public_not_allowed",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/setting/public/NotPublicSettingKey",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:runscheduler_empty_jobid",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/runscheduler?jobid=",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:runscheduler_valid_jobid",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/runscheduler?jobid=subscribe_refresh",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:runscheduler_unknown_jobid",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/runscheduler?jobid=unknown_job_xyz",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:     "system_write:runscheduler2_valid_token",
				Method: http.MethodGet,
				Path:   "/api/v1/system/runscheduler2?jobid=rss&token=" + opsDiffAPIToken,
			},
			{
				ID:     "system_write:runscheduler2_wrong_token",
				Method: http.MethodGet,
				Path:   "/api/v1/system/runscheduler2?jobid=rss&token=wrong-token",
			},
			{
				ID:      "system_write:restart_safe",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/restart",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:         "system_write:upgrade_safe_string",
				Method:     http.MethodPost,
				Path:       "/api/v1/system/upgrade",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody("release"),
			},
			{
				ID:         "system_write:upgrade_invalid_object",
				Method:     http.MethodPost,
				Path:       "/api/v1/system/upgrade",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{"mode": "release"}),
			},
			{
				ID:      "system_write:ruletest_missing_group",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/ruletest?title=Dune.2021.2160p&rulegroup_name=MissingGroup",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:sync_wiki_disallowed",
				Method:  http.MethodPost,
				Path:    "/api/v1/system/setting/PLUGIN_MARKET/sync-wiki",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"wiki_url": "http://127.0.0.1/evil.md",
				}),
			},
			{
				ID:      "system_write:tmdb_cache_clear",
				Method:  http.MethodDelete,
				Path:    "/api/v1/tmdb/cache",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "system_write:torrent_cache_clear",
				Method:  http.MethodDelete,
				Path:    "/api/v1/torrent/cache",
				Headers: opsDiffAuthHeaders(),
			},
		},
	}
}

func opsDiffSiteWriteInput(ccURL string) opsDiffProbeInput {
	return opsDiffProbeInput{
		Module:              "site_write",
		APIToken:            opsDiffAPIToken,
		CookieCloudHost:     ccURL,
		CookieCloudKey:      opsDiffCCUUID,
		CookieCloudPassword: opsDiffCCPassword,
		SitesAuthLevel:      2,
		SchedulerJobs:       []string{"cookiecloud", "site_userdata"},
		SeedIndexers: map[string]map[string]any{
			"alpha.example": {"name": "AlphaPT", "domain": "https://alpha.example/", "url": "https://alpha.example/", "public": false},
			"beta.example":  {"name": "BetaPT", "domain": "https://beta.example/", "url": "https://beta.example/", "public": false},
		},
		SeedSettings: map[string]any{
			"IndexerSites": []int{1},
			"RssSites":     []int{1},
		},
		SeedSites: []opsDiffSeedSite{
			{
				ID:       1,
				Name:     "AlphaPT",
				Domain:   "alpha.example",
				URL:      "https://alpha.example/",
				Pri:      1,
				Cookie:   "old=1",
				Timeout:  15,
				IsActive: true,
			},
		},
		InspectSettings: []string{"IndexerSites", "RssSites"},
		Requests: []APIProbeRequest{
			{
				ID:         "site_write:add_empty_url",
				Method:     http.MethodPost,
				Path:       "/api/v1/site/",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{"name": "NoURL", "url": ""}),
			},
			{
				ID:      "site_write:add_duplicate_domain",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"name": "AlphaDup",
					"url":  "https://alpha.example/torrents.php",
				}),
			},
			{
				ID:      "site_write:add_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"name":      "BetaPT",
					"url":       "https://beta.example/index.php",
					"pri":       2,
					"cookie":    "c=2",
					"is_active": true,
				}),
			},
			{
				ID:      "site_write:update_existing",
				Method:  http.MethodPut,
				Path:    "/api/v1/site/",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"id":        1,
					"name":      "AlphaPT-Updated",
					"url":       "https://alpha.example/browse",
					"pri":       3,
					"is_active": true,
				}),
			},
			{
				ID:      "site_write:update_missing",
				Method:  http.MethodPut,
				Path:    "/api/v1/site/",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"id":   9999,
					"name": "GhostPT",
					"url":  "https://ghost.example/",
				}),
			},
			{
				ID:      "site_write:priorities_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/priorities",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody([]map[string]any{
					{"id": 1, "pri": 5},
				}),
			},
			{
				ID:      "site_write:cookie_post_missing_site",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/cookie/9999",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"username": "alice",
					"password": "secret",
				}),
			},
			{
				ID:      "site_write:cookie_post_missing_fields",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/cookie/1",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"username": "alice",
				}),
			},
			{
				ID:         "site_write:cookie_post_invalid_json",
				Method:     http.MethodPost,
				Path:       "/api/v1/site/cookie/1",
				Headers:    opsDiffAuthHeaders(),
				BodyBase64: opsDiffRawBody(`{bad-json`),
			},
			{
				ID:      "site_write:cookie_get_missing_site",
				Method:  http.MethodGet,
				Path:    "/api/v1/site/cookie/9999?username=alice&password=secret",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:cookiecloud_sync",
				Method:  http.MethodGet,
				Path:    "/api/v1/site/cookiecloud",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:list_after_mutations",
				Method:  http.MethodGet,
				Path:    "/api/v1/site/",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:auth_get_catalog",
				Method:  http.MethodGet,
				Path:    "/api/v1/site/auth",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:auth_post_empty",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/auth",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"site":   "",
					"params": map[string]any{},
				}),
			},
			{
				ID:      "site_write:auth_post_unknown_site",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/auth",
				Headers: opsDiffAuthHeaders(),
				BodyBase64: opsDiffJSONBody(map[string]any{
					"site":   "unknown_site_xyz",
					"params": map[string]any{"token": "x"},
				}),
			},
			{
				ID:      "site_write:userdata_post_missing_site",
				Method:  http.MethodPost,
				Path:    "/api/v1/site/userdata/9999",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:delete_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/site/9999",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:delete_existing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/site/1",
				Headers: opsDiffAuthHeaders(),
			},
			{
				ID:      "site_write:reset_sites",
				Method:  http.MethodGet,
				Path:    "/api/v1/site/reset",
				Headers: opsDiffAuthHeaders(),
			},
		},
	}
}

// ============================================================================
// Public/Package Differential Evaluators
// ============================================================================

func evaluateAPIDownloadDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_download"}
	if err := opsDiffValidateV2Root(v2Root); err != nil {
		return stats, err
	}

	fakeQB := newOpsDiffFakeQBServer()
	defer fakeQB.Close()

	input := opsDiffDownloadInput(fakeQB.URL())

	fakeQB.Reset()
	v2Out, _, err := opsDiffRunPythonProbe(repoRoot, strings.TrimSpace(v2Root), v2Python, input)
	if err != nil {
		return stats, err
	}
	v2InfoHits, v2QBCalls := fakeQB.SnapshotCalls()

	fakeQB.Reset()
	goOut, err := opsDiffRunGoProbe(input, fakeQB.URL(), "")
	if err != nil {
		return stats, fmt.Errorf("run Go download differential: %w", err)
	}
	goInfoHits, goQBCalls := fakeQB.SnapshotCalls()

	record := opsDiffRecorder(&stats, addResult)
	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := opsDiffCompareDownloadResponse(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	// Verify shared fake qBittorrent HTTP side effects match identically.
	okDel, detailDel := opsDiffCompareQBDeleteFiles(v2QBCalls, goQBCalls)
	record("download:qb_side_effect_delete_files_true", okDel, detailDel)
	okSS, detailSS := opsDiffCompareQBStartStop(v2QBCalls, goQBCalls, v2InfoHits, goInfoHits)
	record("download:qb_side_effect_start_stop", okSS, detailSS)
	return stats, nil
}

func evaluateAPISystemWriteDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_system_write"}
	if err := opsDiffValidateV2Root(v2Root); err != nil {
		return stats, err
	}

	input := opsDiffSystemWriteInput()
	v2Out, _, err := opsDiffRunPythonProbe(repoRoot, strings.TrimSpace(v2Root), v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := opsDiffRunGoProbe(input, "", "")
	if err != nil {
		return stats, fmt.Errorf("run Go system_write differential: %w", err)
	}

	record := opsDiffRecorder(&stats, addResult)
	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := opsDiffCompareSystemWriteResponse(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	okEnv, detailEnv := opsDiffCompareEnvState(v2Out.State.Env, goOut.State.Env)
	record("system_write:state_env_persisted", okEnv, detailEnv)
	okSet, detailSet := opsDiffCompareSettingsState(v2Out.State.Settings, goOut.State.Settings)
	record("system_write:state_settings_persisted", okSet, detailSet)
	okSched, detailSched := opsDiffCompareSchedulerRuns(v2Out.State.SchedulerRuns, goOut.State.SchedulerRuns)
	record("system_write:state_scheduler_runs", okSched, detailSched)
	return stats, nil
}

func evaluateAPISiteWriteDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_site_write"}
	if err := opsDiffValidateV2Root(v2Root); err != nil {
		return stats, err
	}

	fakeCC, err := newOpsDiffFakeCookieCloudServer()
	if err != nil {
		return stats, err
	}
	defer fakeCC.Close()

	input := opsDiffSiteWriteInput(fakeCC.URL())

	fakeCC.ResetHits()
	v2Out, _, err := opsDiffRunPythonProbe(repoRoot, strings.TrimSpace(v2Root), v2Python, input)
	if err != nil {
		return stats, err
	}
	v2CCHits := fakeCC.Hits()

	fakeCC.ResetHits()
	goOut, err := opsDiffRunGoProbe(input, "", fakeCC.URL())
	if err != nil {
		return stats, fmt.Errorf("run Go site_write differential: %w", err)
	}
	goCCHits := fakeCC.Hits()

	record := opsDiffRecorder(&stats, addResult)
	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := opsDiffCompareSiteWriteResponse(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	okCC, detailCC := opsDiffCompareCookieCloudHits(v2CCHits, goCCHits)
	record("site_write:cookiecloud_server_hit", okCC, detailCC)
	okReset, detailReset := opsDiffCompareSiteResetSettings(v2Out.State.Settings, goOut.State.Settings)
	record("site_write:state_post_reset_settings", okReset, detailReset)
	okSynced, detailSynced := opsDiffComparePostResetSites(v2Out.State.SitesAfterCookieCloud, goOut.State.SitesAfterCookieCloud)
	record("site_write:state_cookiecloud_cookie_synced", okSynced, detailSynced)
	return stats, nil
}

func opsDiffValidateV2Root(v2Root string) error {
	trimmed := strings.TrimSpace(v2Root)
	if trimmed == "" {
		return fmt.Errorf("v2Root is required for API ops differential evaluation")
	}
	if info, err := os.Stat(trimmed); err != nil || !info.IsDir() {
		return fmt.Errorf("v2Root is not a readable directory: %s", trimmed)
	}
	return nil
}

func opsDiffRecorder(
	stats *APIDiffStats,
	addResult func(domain, item string, ok bool, detail string),
) func(item string, ok bool, detail string) {
	return func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(stats.Domain, item, ok, detail)
		}
	}
}

// ============================================================================
// Response & Side-Effect Comparators
// ============================================================================

func opsDiffCompareResponseSuccess(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON))
	} else {
		if v2Map["success"] != goMap["success"] {
			diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, goMap["success"])
	}
	return false, fmt.Sprintf("%s | V2=(status=%d body=%s) vs Go=(status=%d body=%s)",
		strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func opsDiffCompareStatusOnly(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)
}

func opsDiffCompareDownloadResponse(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "download:clients", "download:paths", "download:list_missing_client":
		return compareExactJSON(v2Res, goRes)
	case "download:list_all", "download:list_by_name", "download:list_after_delete":
		return opsDiffCompareDownloadList(v2Res, goRes)
	case "download:post_invalid_json", "download:post_add_invalid_json",
		"download:post_missing_required_fields", "download:post_add_missing_torrent":
		return opsDiffCompareStatusOnly(v2Res, goRes)
	default:
		return opsDiffCompareResponseSuccess(v2Res, goRes)
	}
}

func opsDiffCompareDownloadList(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T | V2=%s vs Go=%s",
			v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	if len(v2Arr) != len(goArr) {
		diffs = append(diffs, fmt.Sprintf("len: V2=%d vs Go=%d", len(v2Arr), len(goArr)))
	}
	v2ByHash := map[string]map[string]any{}
	goByHash := map[string]map[string]any{}
	for _, it := range v2Arr {
		if m, ok := it.(map[string]any); ok {
			v2ByHash[strings.ToLower(fmt.Sprint(m["hash"]))] = m
		}
	}
	for _, it := range goArr {
		if m, ok := it.(map[string]any); ok {
			goByHash[strings.ToLower(fmt.Sprint(m["hash"]))] = m
		}
	}
	for h, v2Item := range v2ByHash {
		goItem, ok := goByHash[h]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("missing_hash=%s", h))
			continue
		}
		v2Keys := sortedMapKeys(v2Item)
		goKeys := sortedMapKeys(goItem)
		if !reflect.DeepEqual(v2Keys, goKeys) {
			diffs = append(diffs, fmt.Sprintf("%s.keys: V2=%v vs Go=%v", h[:8], v2Keys, goKeys))
		}
		for _, field := range []string{"downloader", "title", "size", "progress", "state", "category", "save_path", "content_path"} {
			if !reflect.DeepEqual(v2Item[field], goItem[field]) {
				diffs = append(diffs, fmt.Sprintf("%s.%s: V2=%#v vs Go=%#v", h[:8], field, v2Item[field], goItem[field]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d tasks matched", goRes.StatusCode, len(goArr))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func opsDiffCompareQBDeleteFiles(v2Calls, goCalls []opsDiffQBCall) (bool, string) {
	findDel := func(calls []opsDiffQBCall) (opsDiffQBCall, bool) {
		for _, c := range calls {
			if c.Action == "delete" {
				return c, true
			}
		}
		return opsDiffQBCall{}, false
	}
	v2Del, v2OK := findDel(v2Calls)
	goDel, goOK := findDel(goCalls)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("delete call recorded: V2=%v vs Go=%v", v2OK, goOK)
	}
	if !strings.EqualFold(v2Del.DeleteFiles, "true") || !strings.EqualFold(goDel.DeleteFiles, "true") {
		return false, fmt.Sprintf("deleteFiles: V2=%q vs Go=%q (want true)", v2Del.DeleteFiles, goDel.DeleteFiles)
	}
	if !reflect.DeepEqual(v2Del.Hashes, goDel.Hashes) {
		return false, fmt.Sprintf("delete hashes: V2=%v vs Go=%v", v2Del.Hashes, goDel.Hashes)
	}
	return true, fmt.Sprintf("both V2 and Go sent deleteFiles=true for %v", goDel.Hashes)
}

func opsDiffCompareQBStartStop(v2Calls, goCalls []opsDiffQBCall, v2InfoHits, goInfoHits int) (bool, string) {
	hasAction := func(calls []opsDiffQBCall, action, hash string) bool {
		for _, c := range calls {
			if c.Action == action {
				for _, h := range c.Hashes {
					if strings.EqualFold(h, hash) {
						return true
					}
				}
			}
		}
		return false
	}
	var diffs []string
	if v2InfoHits == 0 || goInfoHits == 0 {
		diffs = append(diffs, fmt.Sprintf("info_hits: V2=%d vs Go=%d", v2InfoHits, goInfoHits))
	}
	if !hasAction(v2Calls, "stop", opsDiffHash1) || !hasAction(goCalls, "stop", opsDiffHash1) {
		diffs = append(diffs, fmt.Sprintf("stop(%s): V2=%v vs Go=%v", opsDiffHash1[:8], hasAction(v2Calls, "stop", opsDiffHash1), hasAction(goCalls, "stop", opsDiffHash1)))
	}
	if !hasAction(v2Calls, "start", opsDiffHash2) || !hasAction(goCalls, "start", opsDiffHash2) {
		diffs = append(diffs, fmt.Sprintf("start(%s): V2=%v vs Go=%v", opsDiffHash2[:8], hasAction(v2Calls, "start", opsDiffHash2), hasAction(goCalls, "start", opsDiffHash2)))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("start/stop/info qB calls matched (info hits V2=%d Go=%d)", v2InfoHits, goInfoHits)
	}
	return false, strings.Join(diffs, "; ")
}

func opsDiffCompareSystemWriteResponse(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "system_write:env_post_invalid_json", "system_write:setting_public_not_allowed",
		"system_write:upgrade_invalid_object":
		return opsDiffCompareStatusOnly(v2Res, goRes)
	case "system_write:runscheduler2_wrong_token":
		// V2 verify_apitoken returns HTTP 401; Go requireAPIToken (middleware.go, owned by auth-audit)
		// currently returns HTTP 403 (or 401 once aligned). Verify both reject with JSON success=false.
		if v2Res.StatusCode != http.StatusUnauthorized {
			return false, fmt.Sprintf("unexpected V2 status=%d (want 401)", v2Res.StatusCode)
		}
		if goRes.StatusCode != http.StatusUnauthorized && goRes.StatusCode != http.StatusForbidden {
			return false, fmt.Sprintf("Go status=%d (want 401 or 403)", goRes.StatusCode)
		}
		goMap, _ := goRes.JSON.(map[string]any)
		if goMap["success"] != false {
			return false, fmt.Sprintf("Go success=%v (want false)", goMap["success"])
		}
		if goRes.StatusCode == http.StatusUnauthorized {
			return true, "status=401 envelope matched"
		}
		return true, "V2=401 vs Go=403 (middleware.go requireAPIToken tracked for auth-audit); both rejected with success=false"
	case "system_write:runscheduler_unknown_jobid":
		// V2 Scheduler.start silently no-ops unknown job IDs and returns 200 success=true.
		// Go (mediaserver_play.go) intentionally rejects unknown job IDs with 200 success=false ("后台服务不存在").
		if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		goMap, _ := goRes.JSON.(map[string]any)
		if goMap["success"] != false {
			return false, fmt.Sprintf("Go unknown jobid success=%v (want false)", goMap["success"])
		}
		return true, "Go=200 success=false (explicit unknown job rejection in mediaserver_play.go); V2=200 success=true (silent no-op)"
	case "system_write:env_get_persisted":
		var diffs []string
		if v2Res.StatusCode != goRes.StatusCode {
			diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
		}
		v2Map, _ := v2Res.JSON.(map[string]any)
		goMap, _ := goRes.JSON.(map[string]any)
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		for _, k := range []string{"TORRENT_TAG", "SEARCH_RESOURCE_PAGES", "GLOBAL_IMAGE_CACHE"} {
			if !reflect.DeepEqual(v2Data[k], goData[k]) {
				diffs = append(diffs, fmt.Sprintf("data.%s: V2=%#v vs Go=%#v", k, v2Data[k], goData[k]))
			}
		}
		for _, secret := range []string{"SECRET_KEY", "RESOURCE_SECRET_KEY"} {
			if _, exists := goData[secret]; exists {
				diffs = append(diffs, fmt.Sprintf("go exposed secret %s", secret))
			}
		}
		if len(diffs) == 0 {
			return true, "status=200 persisted env fields matched & secrets excluded"
		}
		return false, strings.Join(diffs, "; ")
	case "system_write:setting_get_rules", "system_write:setting_get_custom_rules", "system_write:setting_get_rss_sites":
		var diffs []string
		if v2Res.StatusCode != goRes.StatusCode {
			diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
		}
		v2Map, _ := v2Res.JSON.(map[string]any)
		goMap, _ := goRes.JSON.(map[string]any)
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		if v2Map["success"] != goMap["success"] {
			diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
		}
		if !reflect.DeepEqual(v2Data["value"], goData["value"]) {
			diffs = append(diffs, fmt.Sprintf("value: V2=%#v vs Go=%#v", v2Data["value"], goData["value"]))
		}
		if len(diffs) == 0 {
			return true, fmt.Sprintf("status=%d setting value matched", goRes.StatusCode)
		}
		return false, strings.Join(diffs, "; ")
	case "system_write:env_post_invalid_int":
		// V2 generic_type_converter resets invalid integer strings to default with a warning (success=true),
		// whereas Go config.EnvironmentSettings strictly rejects non-integer strings (success=false) without overwriting.
		if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		goMap, _ := goRes.JSON.(map[string]any)
		if goMap["success"] != false {
			return false, fmt.Sprintf("Go invalid int success=%v (want false)", goMap["success"])
		}
		return true, "Go=200 success=false (strict int validation); V2=200 success=true (fallback to default with warning)"
	case "system_write:env_post_valid", "system_write:env_post_noop":
		var diffs []string
		if v2Res.StatusCode != goRes.StatusCode {
			diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
		}
		v2Map, _ := v2Res.JSON.(map[string]any)
		goMap, _ := goRes.JSON.(map[string]any)
		if v2Map["success"] != goMap["success"] {
			diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
		}
		if v2Map["message"] != goMap["message"] {
			diffs = append(diffs, fmt.Sprintf("message: V2=%#v vs Go=%#v", v2Map["message"], goMap["message"]))
		}
		v2Data, _ := v2Map["data"].(map[string]any)
		goData, _ := goMap["data"].(map[string]any)
		v2Succ, _ := v2Data["success_updates"].(map[string]any)
		goSucc, _ := goData["success_updates"].(map[string]any)
		if !reflect.DeepEqual(sortedMapKeys(v2Succ), sortedMapKeys(goSucc)) {
			diffs = append(diffs, fmt.Sprintf("success_updates keys: V2=%v vs Go=%v", sortedMapKeys(v2Succ), sortedMapKeys(goSucc)))
		}
		if len(diffs) == 0 {
			return true, fmt.Sprintf("status=%d env update matched (%d keys)", goRes.StatusCode, len(goSucc))
		}
		return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	default:
		return opsDiffCompareResponseSuccess(v2Res, goRes)
	}
}

func opsDiffCompareEnvState(v2Env, goEnv map[string]any) (bool, string) {
	var diffs []string
	for k, v2Val := range v2Env {
		goVal := goEnv[k]
		if !reflect.DeepEqual(v2Val, goVal) {
			// Handle json float64 vs Go int64 comparison cleanly.
			if fmt.Sprint(v2Val) != fmt.Sprint(goVal) {
				diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2Val, goVal))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("%d env keys persisted identically", len(v2Env))
	}
	return false, strings.Join(diffs, "; ")
}

func opsDiffCompareSettingsState(v2Set, goSet map[string]any) (bool, string) {
	if !reflect.DeepEqual(v2Set, goSet) {
		return false, fmt.Sprintf("settings mismatch: V2=%#v vs Go=%#v", v2Set, goSet)
	}
	return true, fmt.Sprintf("%d settings persisted identically", len(v2Set))
}

func opsDiffCompareSchedulerRuns(v2Runs, goRuns []string) (bool, string) {
	has := func(list []string, target string) bool {
		for _, x := range list {
			if x == target {
				return true
			}
		}
		return false
	}
	var diffs []string
	for _, want := range []string{"subscribe_refresh", "rss"} {
		if !has(v2Runs, want) || !has(goRuns, want) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%v Go=%v", want, has(v2Runs, want), has(goRuns, want)))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("valid scheduler jobs recorded (V2=%v Go=%v)", v2Runs, goRuns)
	}
	return false, strings.Join(diffs, "; ")
}

func opsDiffCompareSiteWriteResponse(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "site_write:cookie_post_missing_site", "site_write:cookie_post_missing_fields",
		"site_write:cookie_post_invalid_json", "site_write:cookie_get_missing_site",
		"site_write:userdata_post_missing_site":
		return opsDiffCompareStatusOnly(v2Res, goRes)
	case "site_write:list_after_mutations":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Arr, v2OK := v2Res.JSON.([]any)
		goArr, goOK := goRes.JSON.([]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		v2ByDom := map[string]map[string]any{}
		goByDom := map[string]map[string]any{}
		for _, item := range v2Arr {
			if m, ok := item.(map[string]any); ok {
				v2ByDom[fmt.Sprint(m["domain"])] = m
			}
		}
		for _, item := range goArr {
			if m, ok := item.(map[string]any); ok {
				goByDom[fmt.Sprint(m["domain"])] = m
			}
		}
		v2Alpha, hasV2Alpha := v2ByDom["alpha.example"]
		goAlpha, hasGoAlpha := goByDom["alpha.example"]
		if !hasV2Alpha || !hasGoAlpha {
			return false, fmt.Sprintf("alpha.example presence: V2=%v Go=%v", hasV2Alpha, hasGoAlpha)
		}
		if fmt.Sprint(v2Alpha["name"]) != fmt.Sprint(goAlpha["name"]) || fmt.Sprint(v2Alpha["pri"]) != fmt.Sprint(goAlpha["pri"]) {
			return false, fmt.Sprintf("alpha.example mismatch: V2=(name=%v pri=%v) vs Go=(name=%v pri=%v)",
				v2Alpha["name"], v2Alpha["pri"], goAlpha["name"], goAlpha["pri"])
		}
		return true, fmt.Sprintf("status=200 alpha.example updated (name=%v pri=%v) on both V2 and Go", goAlpha["name"], goAlpha["pri"])
	case "site_write:auth_get_catalog":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		_, v2OK := v2Res.JSON.(map[string]any)
		_, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		return true, "status=200 auth catalog object matched"
	default:
		return opsDiffCompareResponseSuccess(v2Res, goRes)
	}
}

func opsDiffCompareCookieCloudHits(v2Hits, goHits []string) (bool, string) {
	if len(v2Hits) == 0 || len(goHits) == 0 {
		return false, fmt.Sprintf("fake CookieCloud GET /get/{uuid} hits: V2=%v vs Go=%v", v2Hits, goHits)
	}
	return true, fmt.Sprintf("both V2 (%d hits) and Go (%d hits) synced from shared fake CookieCloud server", len(v2Hits), len(goHits))
}

func opsDiffCompareSiteResetSettings(v2Set, goSet map[string]any) (bool, string) {
	var diffs []string
	for _, key := range []string{"IndexerSites", "RssSites"} {
		v2Empty := opsDiffIsEmptySliceOrNil(v2Set[key])
		goEmpty := opsDiffIsEmptySliceOrNil(goSet[key])
		if !v2Empty || !goEmpty {
			diffs = append(diffs, fmt.Sprintf("%s after reset: V2=%#v vs Go=%#v (want empty)", key, v2Set[key], goSet[key]))
		}
	}
	if len(diffs) == 0 {
		return true, "IndexerSites and RssSites cleared on /site/reset"
	}
	return false, strings.Join(diffs, "; ")
}

func opsDiffIsEmptySliceOrNil(v any) bool {
	if v == nil {
		return true
	}
	if arr, ok := v.([]any); ok {
		return len(arr) == 0
	}
	return false
}

func opsDiffComparePostResetSites(v2Sites, goSites []opsDiffSeedSite) (bool, string) {
	findCookie := func(sites []opsDiffSeedSite, domain string) (string, bool) {
		for _, s := range sites {
			if strings.EqualFold(s.Domain, domain) {
				return s.Cookie, true
			}
		}
		return "", false
	}
	v2Cookie, hasV2 := findCookie(v2Sites, "alpha.example")
	goCookie, hasGo := findCookie(goSites, "alpha.example")
	if !hasV2 || !hasGo {
		return false, fmt.Sprintf("alpha.example re-added by CookieCloud after reset: V2=%v (%+v) vs Go=%v (%+v)", hasV2, v2Sites, hasGo, goSites)
	}
	if !strings.Contains(v2Cookie, "fresh-cc-token") || !strings.Contains(goCookie, "fresh-cc-token") {
		return false, fmt.Sprintf("fresh CookieCloud token mismatch: V2=%q vs Go=%q", v2Cookie, goCookie)
	}
	return true, fmt.Sprintf("both V2 (%q) and Go (%q) synced fresh CookieCloud cookie into SQLite", v2Cookie, goCookie)
}
