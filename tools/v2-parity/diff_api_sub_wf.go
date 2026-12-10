package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

const (
	subWfDiffAPIToken = "parity-sub-wf-api-token-2026"
)

// ============================================================================
// Probe Input / Output Schemas (shared between Go and probe_api_sub_wf.py)
// ============================================================================

type subWfDiffSeedUser struct {
	Name        string         `json:"name"`
	Password    string         `json:"password"`
	Email       string         `json:"email,omitempty"`
	IsActive    bool           `json:"is_active"`
	IsSuperUser bool           `json:"is_superuser"`
	Permissions map[string]any `json:"permissions,omitempty"`
}

type subWfDiffSeedSubscribe struct {
	Username     string   `json:"username"`
	Name         string   `json:"name"`
	Year         string   `json:"year,omitempty"`
	Type         string   `json:"type"`
	TMDBID       *int     `json:"tmdbid,omitempty"`
	DoubanID     string   `json:"doubanid,omitempty"`
	MediaSource  string   `json:"media_source,omitempty"`
	MediaID      string   `json:"media_id,omitempty"`
	Season       *int     `json:"season,omitempty"`
	Poster       string   `json:"poster,omitempty"`
	Backdrop     string   `json:"backdrop,omitempty"`
	Vote         float64  `json:"vote,omitempty"`
	Description  string   `json:"description,omitempty"`
	TotalEpisode int      `json:"total_episode,omitempty"`
	StartEpisode int      `json:"start_episode,omitempty"`
	LackEpisode  int      `json:"lack_episode,omitempty"`
	Note         []int    `json:"note,omitempty"`
	State        string   `json:"state,omitempty"`
	Sites        []int    `json:"sites,omitempty"`
	FilterGroups []string `json:"filter_groups,omitempty"`
}

type subWfDiffSeedHistory struct {
	Username     string `json:"username"`
	Name         string `json:"name"`
	Year         string `json:"year,omitempty"`
	Type         string `json:"type"`
	TMDBID       *int   `json:"tmdbid,omitempty"`
	MediaSource  string `json:"media_source,omitempty"`
	MediaID      string `json:"media_id,omitempty"`
	Season       *int   `json:"season,omitempty"`
	TotalEpisode int    `json:"total_episode,omitempty"`
	StartEpisode int    `json:"start_episode,omitempty"`
	Date         string `json:"date,omitempty"`
}

type subWfDiffSeedMedia struct {
	Title        string        `json:"title"`
	Year         string        `json:"year,omitempty"`
	Type         string        `json:"type"`
	TMDBID       *int          `json:"tmdb_id,omitempty"`
	DoubanID     string        `json:"douban_id,omitempty"`
	Source       string        `json:"source,omitempty"`
	MediaID      string        `json:"media_id,omitempty"`
	PosterPath   string        `json:"poster_path,omitempty"`
	BackdropPath string        `json:"backdrop_path,omitempty"`
	VoteAverage  float64       `json:"vote_average,omitempty"`
	Overview     string        `json:"overview,omitempty"`
	Seasons      map[int][]int `json:"seasons,omitempty"`
}

type subWfDiffRequest struct {
	ID         string            `json:"id"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       *string           `json:"body,omitempty"`
	BodyBase64 string            `json:"body_base64,omitempty"`
	Capture    map[string]string `json:"capture,omitempty"`
}

type subWfDiffProbeInput struct {
	Module           string                   `json:"module"`
	APIToken         string                   `json:"api_token"`
	MPServerHost     string                   `json:"mp_server_host"`
	SeedUsers        []subWfDiffSeedUser      `json:"seed_users"`
	SeedSubscribes   []subWfDiffSeedSubscribe `json:"seed_subscribes,omitempty"`
	SeedHistories    []subWfDiffSeedHistory   `json:"seed_histories,omitempty"`
	SeedMediaCatalog []subWfDiffSeedMedia     `json:"seed_media_catalog,omitempty"`
	Requests         []subWfDiffRequest       `json:"requests"`
}

type subWfDiffDBSubscribe struct {
	ID                 int64  `json:"id"`
	Username           string `json:"username"`
	Name               string `json:"name"`
	Type               string `json:"type"`
	Year               string `json:"year"`
	Season             *int   `json:"season"`
	MediaSource        string `json:"media_source"`
	MediaID            string `json:"media_id"`
	State              string `json:"state"`
	TotalEpisode       int    `json:"total_episode"`
	LackEpisode        int    `json:"lack_episode"`
	ManualTotalEpisode int    `json:"manual_total_episode"`
	Note               []int  `json:"note"`
}

type subWfDiffDBHistory struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Year        string `json:"year"`
	Season      *int   `json:"season"`
	MediaSource string `json:"media_source"`
	MediaID     string `json:"media_id"`
}

type subWfDiffDBWorkflow struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Timer         string `json:"timer"`
	TriggerType   string `json:"trigger_type"`
	EventType     string `json:"event_type"`
	State         string `json:"state"`
	RunCount      int    `json:"run_count"`
	CurrentAction string `json:"current_action"`
	Result        string `json:"result"`
}

type subWfDiffSchedulerRun struct {
	JobID  string         `json:"job_id"`
	Kwargs map[string]any `json:"kwargs,omitempty"`
}

type subWfDiffStateSnapshot struct {
	Subscribes        []subWfDiffDBSubscribe  `json:"subscribes"`
	Histories         []subWfDiffDBHistory    `json:"histories"`
	FollowSubscribers []string                `json:"follow_subscribers"`
	Workflows         []subWfDiffDBWorkflow   `json:"workflows"`
	SchedulerRuns     []subWfDiffSchedulerRun `json:"scheduler_runs"`
}

type subWfDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
	State         subWfDiffStateSnapshot      `json:"state"`
}

func subWfDiffStrPtr(s string) *string { return &s }
func subWfDiffIntPtr(n int) *int       { return &n }

// ============================================================================
// Shared Local Fake MoviePilot Community Server (subscribe & workflow share/popular)
// ============================================================================

type subWfDiffFakeMPServer struct {
	server *httptest.Server
	mu     sync.Mutex
	hits   []string
}

func newSubWfDiffFakeMPServer() *subWfDiffFakeMPServer {
	f := &subWfDiffFakeMPServer{}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *subWfDiffFakeMPServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *subWfDiffFakeMPServer) URL() string {
	return f.server.URL
}

func (f *subWfDiffFakeMPServer) ResetHits() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits = nil
}

func (f *subWfDiffFakeMPServer) Hits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]string, len(f.hits))
	copy(cp, f.hits)
	return cp
}

func (f *subWfDiffFakeMPServer) record(entry string) {
	f.mu.Lock()
	f.hits = append(f.hits, entry)
	f.mu.Unlock()
}

func (f *subWfDiffFakeMPServer) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/subscribe/statistic":
		stype := r.URL.Query().Get("stype")
		f.record("GET /subscribe/statistic?stype=" + stype)
		if stype == "电视剧" {
			_, _ = w.Write([]byte(`[
				{"name":"权力的游戏","year":"2011","type":"电视剧","media_source":"themoviedb","media_id":"1399","tmdbid":1399,"season":2,"poster":"/got.jpg","backdrop":"/got-bg.jpg","vote":8.4,"description":"Winter is coming","count":120},
				{"name":"低热度剧集","year":"2020","type":"电视剧","media_source":"themoviedb","media_id":"9999","tmdbid":9999,"season":1,"poster":"/low.jpg","backdrop":"/low-bg.jpg","vote":6.5,"description":"Low pop","count":10}
			]`))
			return
		}
		_, _ = w.Write([]byte(`[
			{"name":"沙丘","year":"2021","type":"电影","media_source":"themoviedb","media_id":"438631","tmdbid":438631,"poster":"/dune.jpg","backdrop":"/dune-bg.jpg","vote":7.8,"description":"Arrakis","count":250}
		]`))
		return

	case r.Method == http.MethodPost && r.URL.Path == "/subscribe/share":
		f.record("POST /subscribe/share")
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/subscribe/share/"):
		idStr := strings.TrimPrefix(r.URL.Path, "/subscribe/share/")
		f.record("DELETE /subscribe/share/" + idStr)
		if idStr == "9999" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"success":false,"message":"分享不存在"}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	case r.Method == http.MethodGet && r.URL.Path == "/subscribe/shares":
		name := r.URL.Query().Get("name")
		f.record("GET /subscribe/shares?name=" + name)
		all := []map[string]any{
			{
				"id":            101,
				"share_title":   "沙丘4K分享",
				"share_comment": "高质量洗版",
				"share_user":    "alice",
				"share_uid":     "uid-alice-001",
				"name":          "沙丘",
				"year":          "2021",
				"type":          "电影",
				"tmdbid":        438631,
				"media_source":  "themoviedb",
				"media_id":      "438631",
				"vote":          7.8,
				"count":         15,
			},
			{
				"id":            102,
				"share_title":   "权游第一季分享",
				"share_comment": "蓝光原盘",
				"share_user":    "bob",
				"share_uid":     "uid-bob-002",
				"name":          "权力的游戏",
				"year":          "2011",
				"type":          "电视剧",
				"tmdbid":        1399,
				"season":        1,
				"media_source":  "themoviedb",
				"media_id":      "1399",
				"vote":          8.4,
				"total_episode": 10,
				"count":         8,
			},
		}
		if strings.TrimSpace(name) != "" {
			var filtered []map[string]any
			for _, item := range all {
				if strings.Contains(fmt.Sprint(item["name"]), name) || strings.Contains(fmt.Sprint(item["share_title"]), name) {
					filtered = append(filtered, item)
				}
			}
			_ = json.NewEncoder(w).Encode(filtered)
			return
		}
		_ = json.NewEncoder(w).Encode(all)
		return

	case r.Method == http.MethodGet && r.URL.Path == "/subscribe/share/statistics":
		f.record("GET /subscribe/share/statistics")
		_, _ = w.Write([]byte(`[
			{"share_user":"alice","share_count":3,"total_reuse_count":42},
			{"share_user":"bob","share_count":1,"total_reuse_count":8}
		]`))
		return

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/subscribe/fork/"):
		idStr := strings.TrimPrefix(r.URL.Path, "/subscribe/fork/")
		f.record("GET /subscribe/fork/" + idStr)
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	case r.Method == http.MethodPost && r.URL.Path == "/workflow/share":
		f.record("POST /workflow/share")
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/workflow/share/"):
		idStr := strings.TrimPrefix(r.URL.Path, "/workflow/share/")
		f.record("DELETE /workflow/share/" + idStr)
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	case r.Method == http.MethodGet && r.URL.Path == "/workflow/shares":
		name := r.URL.Query().Get("name")
		f.record("GET /workflow/shares?name=" + name)
		all := []map[string]any{
			{
				"id":               201,
				"share_title":      "自动备注流",
				"share_comment":    "测试工作流分享",
				"share_user":       "admin",
				"share_uid":        "uid-admin-001",
				"name":             "共享工作流A",
				"description":      "来自社区",
				"timer":            "0 */6 * * *",
				"trigger_type":     "timer",
				"event_type":       "",
				"event_conditions": "{}",
				"actions":          `[{"id":"n1","type":"NoteAction","name":"备注1","description":"","position":{"x":0,"y":0},"data":{}},{"id":"n2","type":"NoteAction","name":"备注2","description":"","position":{"x":200,"y":0},"data":{}}]`,
				"flows":            `[{"id":"e1","source":"n1","target":"n2","animated":true}]`,
				"context":          "{}",
				"date":             "2026-01-01 00:00:00",
				"count":            7,
			},
		}
		if strings.TrimSpace(name) != "" {
			var filtered []map[string]any
			for _, item := range all {
				if strings.Contains(fmt.Sprint(item["name"]), name) || strings.Contains(fmt.Sprint(item["share_title"]), name) {
					filtered = append(filtered, item)
				}
			}
			_ = json.NewEncoder(w).Encode(filtered)
			return
		}
		_ = json.NewEncoder(w).Encode(all)
		return

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/workflow/fork/"):
		idStr := strings.TrimPrefix(r.URL.Path, "/workflow/fork/")
		f.record("GET /workflow/fork/" + idStr)
		_, _ = w.Write([]byte(`{"success":true,"message":""}`))
		return

	default:
		http.NotFound(w, r)
	}
}

// ============================================================================
// In-process SQLite-backed PostgreSQL v3 Wire Bridge for *database.Store
// ============================================================================

var subWfDiffSQLiteFuncsOnce sync.Once

func subWfDiffRegisterSQLiteFuncs() {
	subWfDiffSQLiteFuncsOnce.Do(func() {
		// PG `jsonb || jsonb` top-level object merge preserving null keys.
		_ = sqlite.RegisterDeterministicScalarFunction("subwf_jsonb_merge", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			left := map[string]any{}
			if args[0] != nil {
				switch v := args[0].(type) {
				case string:
					_ = json.Unmarshal([]byte(v), &left)
				case []byte:
					_ = json.Unmarshal(v, &left)
				}
			}
			right := map[string]any{}
			if args[1] != nil {
				switch v := args[1].(type) {
				case string:
					_ = json.Unmarshal([]byte(v), &right)
				case []byte:
					_ = json.Unmarshal(v, &right)
				}
			}
			for k, val := range right {
				left[k] = val
			}
			out, err := json.Marshal(left)
			if err != nil {
				return nil, err
			}
			return string(out), nil
		})
		// Timestamp equality tolerant of RFC3339 / PG space-separated UTC formats.
		_ = sqlite.RegisterDeterministicScalarFunction("subwf_ts_eq", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			if args[0] == nil || args[1] == nil {
				return int64(0), nil
			}
			t1, ok1 := subWfDiffParseTS(fmt.Sprint(args[0]))
			t2, ok2 := subWfDiffParseTS(fmt.Sprint(args[1]))
			if !ok1 || !ok2 {
				if strings.TrimSpace(fmt.Sprint(args[0])) == strings.TrimSpace(fmt.Sprint(args[1])) {
					return int64(1), nil
				}
				return int64(0), nil
			}
			if t1.UTC().Truncate(time.Microsecond).Equal(t2.UTC().Truncate(time.Microsecond)) {
				return int64(1), nil
			}
			return int64(0), nil
		})
	})
}

func subWfDiffParseTS(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02 15:04:05.999999999Z",
		"2006-01-02 15:04:05.999999-07:00",
		"2006-01-02 15:04:05.999999-07",
		"2006-01-02 15:04:05.999999Z",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05-07",
		"2006-01-02 15:04:05Z",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

type subWfDiffSQLitePGServer struct {
	sqlDB    *sql.DB
	listener net.Listener
	wg       sync.WaitGroup
	mu       sync.Mutex
	closed   bool
	tsSeq    atomic.Int64
}

func subWfDiffStartSQLitePGServer(sqlitePath string) (*subWfDiffSQLitePGServer, string, error) {
	subWfDiffRegisterSQLiteFuncs()
	sqldb, err := sql.Open("sqlite", sqlitePath)
	if err != nil {
		return nil, "", fmt.Errorf("open sqlite %s: %w", sqlitePath, err)
	}
	sqldb.SetMaxOpenConns(1)
	schema := `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	is_superuser BOOLEAN NOT NULL DEFAULT 0,
	avatar TEXT,
	permissions TEXT NOT NULL DEFAULT '{}',
	created_at TEXT DEFAULT '2026-01-01 00:00:00+00',
	updated_at TEXT DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT '{}',
	encrypted BOOLEAN NOT NULL DEFAULT 0,
	updated_at TEXT DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS sites (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	domain TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	adapter TEXT NOT NULL DEFAULT 'nexusphp',
	enabled BOOLEAN NOT NULL DEFAULT 1,
	config TEXT NOT NULL DEFAULT '{}',
	created_at TEXT DEFAULT '2026-01-01 00:00:00+00',
	updated_at TEXT DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS subscriptions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL,
	media_type TEXT,
	title TEXT NOT NULL,
	media_source TEXT,
	media_id TEXT,
	year TEXT,
	season INTEGER,
	internal_state TEXT NOT NULL DEFAULT 'pending_identification',
	v2_state TEXT NOT NULL DEFAULT 'P',
	config TEXT NOT NULL DEFAULT '{}',
	current_download_intent_id TEXT,
	completed_at TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	updated_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE UNIQUE INDEX IF NOT EXISTS subscriptions_active_identity_idx
	ON subscriptions (username, media_type, COALESCE(media_source, ''), COALESCE(media_id, ''), COALESCE(season, -1))
	WHERE completed_at IS NULL;
CREATE TABLE IF NOT EXISTS subscription_episodes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	subscription_id INTEGER NOT NULL,
	season INTEGER NOT NULL,
	episode INTEGER NOT NULL,
	state TEXT NOT NULL DEFAULT 'missing',
	download_intent_id TEXT,
	updated_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	UNIQUE (subscription_id, season, episode)
);
CREATE TABLE IF NOT EXISTS business_notification_outbox (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event_key TEXT NOT NULL,
	content_type TEXT NOT NULL,
	username TEXT NOT NULL,
	context TEXT NOT NULL DEFAULT '{}',
	image TEXT NOT NULL DEFAULT '',
	route TEXT NOT NULL DEFAULT '',
	userid TEXT NOT NULL DEFAULT '',
	event_id INTEGER,
	published_at TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	UNIQUE (content_type, event_key)
);
CREATE TABLE IF NOT EXISTS subscribe_shares (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	share_key TEXT NOT NULL UNIQUE,
	username TEXT NOT NULL,
	title TEXT NOT NULL,
	media_type TEXT NOT NULL DEFAULT '',
	"year" TEXT NOT NULL DEFAULT '',
	season INTEGER,
	media_source TEXT NOT NULL DEFAULT '',
	media_id TEXT NOT NULL DEFAULT '',
	sites TEXT NOT NULL DEFAULT '[]',
	"filter" TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	poster TEXT NOT NULL DEFAULT '',
	follow_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS subscribe_follows (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL,
	share_id INTEGER NOT NULL,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	UNIQUE (username, share_id)
);
CREATE TABLE IF NOT EXISTS download_intents (
	id TEXT PRIMARY KEY,
	username TEXT NOT NULL,
	subscription_id INTEGER,
	candidate_key TEXT NOT NULL,
	torrent_hash TEXT,
	downloader TEXT NOT NULL DEFAULT 'qbittorrent',
	label TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'planned',
	payload TEXT NOT NULL DEFAULT '{}',
	last_error TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	updated_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS download_files (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	intent_id TEXT NOT NULL,
	path TEXT NOT NULL,
	size_bytes INTEGER DEFAULT 0,
	selected BOOLEAN NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS download_intent_plans (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	intent_id TEXT NOT NULL,
	site_id INTEGER
);
CREATE TABLE IF NOT EXISTS organization_batches (
	id TEXT PRIMARY KEY,
	intent_id TEXT,
	state TEXT NOT NULL DEFAULT 'planned',
	source_root TEXT NOT NULL DEFAULT '',
	target_root TEXT NOT NULL DEFAULT '',
	plan TEXT NOT NULL DEFAULT '[]',
	last_error TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00',
	updated_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS organization_files (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	batch_id TEXT NOT NULL,
	source_path TEXT NOT NULL DEFAULT '',
	target_path TEXT NOT NULL DEFAULT '',
	expected_size INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'planned',
	updated_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS organization_success_snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	batch_id TEXT NOT NULL,
	media_source TEXT,
	media_id TEXT,
	poster_url TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-01-01 00:00:00+00'
);
CREATE TABLE IF NOT EXISTS media_server_items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	server TEXT NOT NULL DEFAULT '',
	item_id TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	tmdbid TEXT NOT NULL DEFAULT '',
	library TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS workflow (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	timer TEXT NOT NULL DEFAULT '',
	trigger_type TEXT NOT NULL DEFAULT 'timer',
	event_type TEXT NOT NULL DEFAULT '',
	event_conditions TEXT NOT NULL DEFAULT '{}',
	state TEXT NOT NULL DEFAULT 'W',
	current_action TEXT NOT NULL DEFAULT '',
	result TEXT NOT NULL DEFAULT '',
	run_count INTEGER NOT NULL DEFAULT 0,
	actions TEXT NOT NULL DEFAULT '[]',
	flows TEXT NOT NULL DEFAULT '[]',
	context TEXT NOT NULL DEFAULT '{}',
	execution_config TEXT NOT NULL DEFAULT '{}',
	execution_state TEXT NOT NULL DEFAULT '{}',
	add_time TEXT NOT NULL DEFAULT '',
	last_time TEXT NOT NULL DEFAULT ''
);
`
	if _, err := sqldb.Exec(schema); err != nil {
		_ = sqldb.Close()
		return nil, "", fmt.Errorf("init sqlite schema: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = sqldb.Close()
		return nil, "", fmt.Errorf("listen sqlite pg bridge: %w", err)
	}
	srv := &subWfDiffSQLitePGServer{
		sqlDB:    sqldb,
		listener: ln,
	}
	srv.wg.Add(1)
	go srv.acceptLoop()

	dsn := fmt.Sprintf("postgres://parity:parity@%s/parity?sslmode=disable&default_query_exec_mode=exec", ln.Addr().String())
	return srv, dsn, nil
}

func (s *subWfDiffSQLitePGServer) nextTimestampLiteral() string {
	seq := s.tsSeq.Add(1)
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Millisecond)
	return ts.Format("2006-01-02 15:04:05.000000+00")
}

func (s *subWfDiffSQLitePGServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
	s.wg.Wait()
	_ = s.sqlDB.Close()
}

func (s *subWfDiffSQLitePGServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() { _ = c.Close() }()
			s.serveConn(c)
		}(conn)
	}
}

func subWfDiffEncodePG(dst []byte, msg pgproto3.BackendMessage) []byte {
	out, _ := msg.Encode(dst)
	return out
}

func (s *subWfDiffSQLitePGServer) serveConn(conn net.Conn) {
	backend := pgproto3.NewBackend(conn, conn)
	startupMsg, err := backend.ReceiveStartupMessage()
	if err != nil {
		return
	}
	if _, isSSL := startupMsg.(*pgproto3.SSLRequest); isSSL {
		_, _ = conn.Write([]byte{'N'})
		if _, err := backend.ReceiveStartupMessage(); err != nil {
			return
		}
	}

	var buf []byte
	buf = subWfDiffEncodePG(buf, &pgproto3.AuthenticationOk{})
	buf = subWfDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "server_version", Value: "16.0"})
	buf = subWfDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	buf = subWfDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	buf = subWfDiffEncodePG(buf, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	if _, err := conn.Write(buf); err != nil {
		return
	}

	inTx := false
	var (
		extQuery     string
		extParamOIDs []uint32
		extFields    []pgproto3.FieldDescription
		extRows      [][][]byte
		extTag       string
		extErr       error
		extHasRows   bool
		extBuf       []byte
	)
	for {
		msg, err := backend.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Query:
			resp, nextInTx := s.handleSimpleQuery(m.String, inTx)
			inTx = nextInTx
			if _, err := conn.Write(resp); err != nil {
				return
			}
		case *pgproto3.Parse:
			extQuery = m.Query
			extParamOIDs = append([]uint32(nil), m.ParameterOIDs...)
			extFields, extRows, extTag, extErr, extHasRows = nil, nil, "", nil, false
			extBuf = subWfDiffEncodePG(extBuf, &pgproto3.ParseComplete{})
		case *pgproto3.Bind:
			extFields, extRows, extTag, extHasRows, extErr = s.execExtendedQuery(extQuery, extParamOIDs, m.Parameters, m.ParameterFormatCodes)
			if extErr != nil {
				extBuf = subWfDiffEncodePG(extBuf, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: extErr.Error()})
			} else {
				extBuf = subWfDiffEncodePG(extBuf, &pgproto3.BindComplete{})
			}
		case *pgproto3.Describe:
			if extErr == nil {
				if extHasRows {
					extBuf = subWfDiffEncodePG(extBuf, &pgproto3.RowDescription{Fields: extFields})
				} else {
					extBuf = subWfDiffEncodePG(extBuf, &pgproto3.NoData{})
				}
			}
		case *pgproto3.Execute:
			if extErr == nil {
				for _, r := range extRows {
					extBuf = subWfDiffEncodePG(extBuf, &pgproto3.DataRow{Values: r})
				}
				extBuf = subWfDiffEncodePG(extBuf, &pgproto3.CommandComplete{CommandTag: []byte(extTag)})
			}
		case *pgproto3.Sync:
			extBuf = subWfDiffEncodePG(extBuf, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
			if _, err := conn.Write(extBuf); err != nil {
				return
			}
			extBuf = extBuf[:0]
		default:
			var out []byte
			out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "0A000", Message: fmt.Sprintf("unsupported message %T", m)})
			out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
			if _, err := conn.Write(out); err != nil {
				return
			}
		}
	}
}

var (
	subWfDiffByteaHexRe    = regexp.MustCompile(`(?:[eE])?'\\+x([0-9a-fA-F]*)'`)
	subWfDiffPGCastRe      = regexp.MustCompile(`::(?:jsonb|json|text|bytea|integer|int4|int8|bigint|timestamptz|boolean)(?:\[\])?`)
	subWfDiffForUpdateRe   = regexp.MustCompile(`(?i)\bFOR\s+UPDATE(?:\s+OF\s+[a-zA-Z0-9_,\s]+)?`)
	subWfDiffConfigMergeRe = regexp.MustCompile(`(?i)\bconfig\s*=\s*config\s*\|\|\s*('(?:''|[^'])*'|\$\d+)`)
	subWfDiffUpdatedAtEqRe = regexp.MustCompile(`(?i)\b(AND|WHERE)\s+updated_at\s*=\s*('(?:''|[^'])*'|\$\d+)`)
	subWfDiffPositionRe    = regexp.MustCompile(`(?i)\bposition\(\s*('(?:''|[^'])*'|\$\d+)\s+in\s+([a-zA-Z0-9_.]+)\s*\)`)
	subWfDiffReturningRe   = regexp.MustCompile(`(?i)\bRETURNING\b`)
)

func (s *subWfDiffSQLitePGServer) translatePGToSQLite(query string) string {
	translated := subWfDiffPGCastRe.ReplaceAllString(query, "")
	translated = subWfDiffByteaHexRe.ReplaceAllStringFunc(translated, func(match string) string {
		sub := subWfDiffByteaHexRe.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		raw, err := hex.DecodeString(sub[1])
		if err != nil {
			return match
		}
		escaped := strings.ReplaceAll(string(raw), "'", "''")
		return "'" + escaped + "'"
	})
	nowLit := "'" + s.nextTimestampLiteral() + "'"
	translated = strings.ReplaceAll(translated, "clock_timestamp()", nowLit)
	translated = strings.ReplaceAll(translated, "now()", nowLit)
	translated = strings.ReplaceAll(translated, "btrim(", "trim(")
	translated = strings.ReplaceAll(translated, "BTRIM(", "trim(")
	translated = strings.ReplaceAll(translated, "jsonb_typeof(config)='object'", "1=1")
	translated = strings.ReplaceAll(translated, "jsonb_typeof(config) = 'object'", "1=1")
	translated = subWfDiffForUpdateRe.ReplaceAllString(translated, "")
	translated = subWfDiffConfigMergeRe.ReplaceAllString(translated, "config=subwf_jsonb_merge(config, $1)")
	translated = subWfDiffUpdatedAtEqRe.ReplaceAllString(translated, "$1 subwf_ts_eq(updated_at, $2)=1")
	translated = subWfDiffPositionRe.ReplaceAllString(translated, "instr($2, $1)")
	return strings.TrimSpace(translated)
}

func subWfDiffColumnOID(colName string) uint32 {
	switch strings.ToLower(strings.TrimSpace(colName)) {
	case "id", "season", "run_count", "follow_count", "size_bytes", "count(*)", "inserted", "removed":
		return 20 // int8
	case "is_superuser", "encrypted", "selected", "exists", "allowed", "config_object":
		return 16 // bool
	case "completed_at", "created_at", "updated_at":
		return 1184 // timestamptz
	case "permissions", "value", "config", "sites", "event_conditions", "actions", "flows", "context", "execution_config", "execution_state":
		return 3802 // jsonb
	default:
		return 25 // text
	}
}

func subWfDiffReadyByte(inTx bool) byte {
	if inTx {
		return 'T'
	}
	return 'I'
}

func (s *subWfDiffSQLitePGServer) handleSimpleQuery(rawSQL string, inTx bool) ([]byte, bool) {
	var out []byte
	trimmed := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rawSQL), ";"))
	if trimmed == "" {
		out = subWfDiffEncodePG(out, &pgproto3.EmptyQueryResponse{})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}

	upperRaw := strings.ToUpper(trimmed)
	if strings.HasPrefix(upperRaw, "BEGIN") {
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'T'})
		return out, true
	}
	if strings.HasPrefix(upperRaw, "COMMIT") {
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("COMMIT")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out, false
	}
	if strings.HasPrefix(upperRaw, "ROLLBACK") {
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("ROLLBACK")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out, false
	}

	// Intercept PG-specific CTE reconcileSubscriptionTargetSQL (uses unnest + jsonb ||).
	if strings.Contains(trimmed, "retained_coordinates") && strings.Contains(trimmed, "subscription_episodes") {
		return s.handleReconcileSubscriptionTarget(trimmed, inTx), inTx
	}

	sqliteSQL := s.translatePGToSQLite(trimmed)
	upper := strings.ToUpper(sqliteSQL)
	if strings.HasPrefix(upper, "--") || sqliteSQL == "" {
		out = subWfDiffEncodePG(out, &pgproto3.EmptyQueryResponse{})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}
	if strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "RESET ") || strings.HasPrefix(upper, "DEALLOCATE ") {
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("SET")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}
	returnsRows := strings.HasPrefix(upper, "SELECT") || subWfDiffReturningRe.MatchString(upper)

	s.mu.Lock()
	defer s.mu.Unlock()

	if !returnsRows {
		res, err := s.sqlDB.Exec(sqliteSQL)
		if err != nil {
			out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
			out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
			return out, inTx
		}
		var n int64
		if res != nil {
			n, _ = res.RowsAffected()
		}
		tag := fmt.Sprintf("OK %d", n)
		if strings.HasPrefix(upper, "INSERT") {
			tag = fmt.Sprintf("INSERT 0 %d", n)
		} else if strings.HasPrefix(upper, "UPDATE") {
			tag = fmt.Sprintf("UPDATE %d", n)
		} else if strings.HasPrefix(upper, "DELETE") {
			tag = fmt.Sprintf("DELETE %d", n)
		}
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte(tag)})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}

	rows, err := s.sqlDB.Query(sqliteSQL)
	if err != nil {
		out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out, inTx
	}

	fields := make([]pgproto3.FieldDescription, len(cols))
	oids := make([]uint32, len(cols))
	for i, c := range cols {
		oid := subWfDiffColumnOID(c)
		if strings.HasPrefix(strings.ToUpper(c), "EXISTS(") {
			oid = 16
		}
		oids[i] = oid
		fields[i] = pgproto3.FieldDescription{
			Name:         []byte(c),
			DataTypeOID:  oid,
			DataTypeSize: -1,
			TypeModifier: -1,
			Format:       0,
		}
	}
	out = subWfDiffEncodePG(out, &pgproto3.RowDescription{Fields: fields})

	rowCount := 0
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
			out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
			return out, inTx
		}
		encoded := make([][]byte, len(cols))
		for i, v := range vals {
			if v == nil {
				encoded[i] = nil
				continue
			}
			switch oids[i] {
			case 16: // bool
				var truthy bool
				switch tv := v.(type) {
				case bool:
					truthy = tv
				case int64:
					truthy = tv != 0
				case string:
					truthy = tv == "1" || strings.EqualFold(tv, "true") || strings.EqualFold(tv, "t")
				}
				if truthy {
					encoded[i] = []byte("t")
				} else {
					encoded[i] = []byte("f")
				}
			default:
				switch tv := v.(type) {
				case []byte:
					cp := make([]byte, len(tv))
					copy(cp, tv)
					encoded[i] = cp
				case string:
					encoded[i] = []byte(tv)
				default:
					encoded[i] = []byte(fmt.Sprint(tv))
				}
			}
		}
		out = subWfDiffEncodePG(out, &pgproto3.DataRow{Values: encoded})
		rowCount++
	}
	out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte(fmt.Sprintf("SELECT %d", rowCount))})
	out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
	return out, inTx
}

var (
	subWfDiffReconcileTargetRe = regexp.MustCompile(`(?s)WHERE\s+id=(\d+)\s+AND\s+username='((?:''|[^'])*)'\s+AND\s+completed_at\s+IS\s+NULL\s+AND\s+updated_at='((?:''|[^'])*)'`)
	subWfDiffReconcilePatchRe  = regexp.MustCompile(`(?s)SET\s+season=(\d+),\s*config=s\.config\s*\|\|\s*((?:[eE])?'(?:''|[^'])*')(?:::jsonb)?`)
)

func (s *subWfDiffSQLitePGServer) handleReconcileSubscriptionTarget(rawSQL string, inTx bool) []byte {
	var out []byte
	mTarget := subWfDiffReconcileTargetRe.FindStringSubmatch(rawSQL)
	mPatch := subWfDiffReconcilePatchRe.FindStringSubmatch(rawSQL)
	if len(mTarget) != 4 || len(mPatch) != 3 {
		out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: "unparseable reconcile target query"})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out
	}
	subID, _ := strconv.ParseInt(mTarget[1], 10, 64)
	username := strings.ReplaceAll(mTarget[2], "''", "'")
	expectedUpdatedAt := strings.ReplaceAll(mTarget[3], "''", "'")
	seasonVal, _ := strconv.Atoi(mPatch[1])
	patchExpr := mPatch[2]
	patchSQL := s.translatePGToSQLite(patchExpr)
	patchJSON := strings.TrimSuffix(strings.TrimPrefix(patchSQL, "'"), "'")
	patchJSON = strings.ReplaceAll(patchJSON, "''", "'")

	s.mu.Lock()
	defer s.mu.Unlock()

	var curUpdatedAt, curConfig string
	err := s.sqlDB.QueryRow(
		`SELECT updated_at, config FROM subscriptions WHERE id=? AND username=? AND completed_at IS NULL`,
		subID, username,
	).Scan(&curUpdatedAt, &curConfig)
	if errors.Is(err, sql.ErrNoRows) {
		out = subWfDiffEncodePG(out, &pgproto3.RowDescription{Fields: subWfDiffReconcileFields()})
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out
	}
	if err != nil {
		out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out
	}

	tCur, ok1 := subWfDiffParseTS(curUpdatedAt)
	tExp, ok2 := subWfDiffParseTS(expectedUpdatedAt)
	if ok1 && ok2 && !tCur.UTC().Truncate(time.Microsecond).Equal(tExp.UTC().Truncate(time.Microsecond)) {
		out = subWfDiffEncodePG(out, &pgproto3.RowDescription{Fields: subWfDiffReconcileFields()})
		out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out
	}

	nextTS := s.nextTimestampLiteral()
	if _, err := s.sqlDB.Exec(
		`UPDATE subscriptions SET season=?, config=subwf_jsonb_merge(config, ?), updated_at=? WHERE id=?`,
		seasonVal, patchJSON, nextTS, subID,
	); err != nil {
		out = subWfDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
		return out
	}

	out = subWfDiffEncodePG(out, &pgproto3.RowDescription{Fields: subWfDiffReconcileFields()})
	out = subWfDiffEncodePG(out, &pgproto3.DataRow{Values: [][]byte{
		[]byte(nextTS),
		[]byte("t"),
		[]byte("t"),
		[]byte("0"),
		[]byte("0"),
	}})
	out = subWfDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
	out = subWfDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: subWfDiffReadyByte(inTx)})
	return out
}

func subWfDiffDecodeParam(raw []byte, format int16, oid uint32) any {
	if raw == nil {
		return nil
	}
	if format == 1 {
		switch oid {
		case 16: // bool
			if len(raw) == 1 && raw[0] != 0 {
				return int64(1)
			}
			return int64(0)
		case 20: // int8
			if len(raw) == 8 {
				return int64(binary.BigEndian.Uint64(raw))
			}
		case 23: // int4
			if len(raw) == 4 {
				return int64(int32(binary.BigEndian.Uint32(raw)))
			}
		case 21: // int2
			if len(raw) == 2 {
				return int64(int16(binary.BigEndian.Uint16(raw)))
			}
		case 1184, 1114: // timestamptz / timestamp (microseconds since 2000-01-01 UTC)
			if len(raw) == 8 {
				usec := int64(binary.BigEndian.Uint64(raw))
				pgEpoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
				return pgEpoch.Add(time.Duration(usec) * time.Microsecond).Format("2006-01-02 15:04:05.000000+00")
			}
		}
		return string(raw)
	}
	text := string(raw)
	if strings.HasPrefix(text, `\x`) {
		if decoded, err := hex.DecodeString(text[2:]); err == nil {
			return string(decoded)
		}
	}
	switch oid {
	case 16: // bool
		if text == "t" || strings.EqualFold(text, "true") || text == "1" {
			return int64(1)
		}
		return int64(0)
	case 20, 21, 23: // int
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n
		}
	}
	return text
}

func (s *subWfDiffSQLitePGServer) execExtendedQuery(
	rawSQL string,
	paramOIDs []uint32,
	params [][]byte,
	paramFormats []int16,
) ([]pgproto3.FieldDescription, [][][]byte, string, bool, error) {
	trimmed := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rawSQL), ";"))
	if trimmed == "" {
		return nil, nil, "OK 0", false, nil
	}

	args := make([]any, len(params))
	for i, p := range params {
		var fmtCode int16
		if len(paramFormats) == 1 {
			fmtCode = paramFormats[0]
		} else if i < len(paramFormats) {
			fmtCode = paramFormats[i]
		}
		var oid uint32
		if i < len(paramOIDs) {
			oid = paramOIDs[i]
		}
		args[i] = subWfDiffDecodeParam(p, fmtCode, oid)
	}

	// Handle PG-specific CTE reconcileSubscriptionTargetSQL with exact bound params:
	// $1=id, $2=username, $3=expectedUpdatedAt, $4=seasons[], $5=episodes[], $6=season, $7=patchJSON, $8=maxCap
	if strings.Contains(trimmed, "retained_coordinates") && strings.Contains(trimmed, "subscription_episodes") && len(args) >= 7 {
		return s.execReconcileSubscriptionTargetParams(args)
	}

	sqliteSQL := s.translatePGToSQLite(trimmed)
	upper := strings.ToUpper(sqliteSQL)
	if strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "RESET ") || strings.HasPrefix(upper, "DEALLOCATE ") {
		return nil, nil, "SET", false, nil
	}
	returnsRows := strings.HasPrefix(upper, "SELECT") || subWfDiffReturningRe.MatchString(upper)

	s.mu.Lock()
	defer s.mu.Unlock()

	if !returnsRows {
		res, err := s.sqlDB.Exec(sqliteSQL, args...)
		if err != nil {
			return nil, nil, "", false, err
		}
		var n int64
		if res != nil {
			n, _ = res.RowsAffected()
		}
		tag := fmt.Sprintf("OK %d", n)
		if strings.HasPrefix(upper, "INSERT") {
			tag = fmt.Sprintf("INSERT 0 %d", n)
		} else if strings.HasPrefix(upper, "UPDATE") {
			tag = fmt.Sprintf("UPDATE %d", n)
		} else if strings.HasPrefix(upper, "DELETE") {
			tag = fmt.Sprintf("DELETE %d", n)
		}
		return nil, nil, tag, false, nil
	}

	rows, err := s.sqlDB.Query(sqliteSQL, args...)
	if err != nil {
		return nil, nil, "", false, err
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, "", false, err
	}
	fields := make([]pgproto3.FieldDescription, len(cols))
	oids := make([]uint32, len(cols))
	for i, c := range cols {
		oid := subWfDiffColumnOID(c)
		if strings.HasPrefix(strings.ToUpper(c), "EXISTS(") {
			oid = 16
		}
		oids[i] = oid
		fields[i] = pgproto3.FieldDescription{
			Name:         []byte(c),
			DataTypeOID:  oid,
			DataTypeSize: -1,
			TypeModifier: -1,
			Format:       0,
		}
	}

	var outRows [][][]byte
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, "", false, err
		}
		encoded := make([][]byte, len(cols))
		for i, v := range vals {
			if v == nil {
				encoded[i] = nil
				continue
			}
			switch oids[i] {
			case 16:
				var truthy bool
				switch tv := v.(type) {
				case bool:
					truthy = tv
				case int64:
					truthy = tv != 0
				case string:
					truthy = tv == "1" || strings.EqualFold(tv, "true") || strings.EqualFold(tv, "t")
				}
				if truthy {
					encoded[i] = []byte("t")
				} else {
					encoded[i] = []byte("f")
				}
			default:
				switch tv := v.(type) {
				case []byte:
					cp := make([]byte, len(tv))
					copy(cp, tv)
					encoded[i] = cp
				case string:
					encoded[i] = []byte(tv)
				default:
					encoded[i] = []byte(fmt.Sprint(tv))
				}
			}
		}
		outRows = append(outRows, encoded)
	}
	return fields, outRows, fmt.Sprintf("SELECT %d", len(outRows)), true, nil
}

func (s *subWfDiffSQLitePGServer) execReconcileSubscriptionTargetParams(args []any) ([]pgproto3.FieldDescription, [][][]byte, string, bool, error) {
	subID := int64(subWfDiffAnyToInt(args[0]))
	username := fmt.Sprint(args[1])
	expectedUpdatedAt := fmt.Sprint(args[2])
	seasonVal := subWfDiffAnyToInt(args[5])
	patchJSON := fmt.Sprint(args[6])

	s.mu.Lock()
	defer s.mu.Unlock()

	var curUpdatedAt string
	err := s.sqlDB.QueryRow(
		`SELECT updated_at FROM subscriptions WHERE id=? AND username=? AND completed_at IS NULL`,
		subID, username,
	).Scan(&curUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return subWfDiffReconcileFields(), nil, "SELECT 0", true, nil
	}
	if err != nil {
		return nil, nil, "", false, err
	}
	tCur, ok1 := subWfDiffParseTS(curUpdatedAt)
	tExp, ok2 := subWfDiffParseTS(expectedUpdatedAt)
	if ok1 && ok2 && !tCur.UTC().Truncate(time.Microsecond).Equal(tExp.UTC().Truncate(time.Microsecond)) {
		return subWfDiffReconcileFields(), nil, "SELECT 0", true, nil
	}

	nextTS := s.nextTimestampLiteral()
	if _, err := s.sqlDB.Exec(
		`UPDATE subscriptions SET season=?, config=subwf_jsonb_merge(config, ?), updated_at=? WHERE id=?`,
		seasonVal, patchJSON, nextTS, subID,
	); err != nil {
		return nil, nil, "", false, err
	}
	rows := [][][]byte{{
		[]byte(nextTS),
		[]byte("t"),
		[]byte("t"),
		[]byte("0"),
		[]byte("0"),
	}}
	return subWfDiffReconcileFields(), rows, "SELECT 1", true, nil
}

func subWfDiffReconcileFields() []pgproto3.FieldDescription {
	return []pgproto3.FieldDescription{
		{Name: []byte("updated_at"), DataTypeOID: 1184, DataTypeSize: -1, TypeModifier: -1, Format: 0},
		{Name: []byte("allowed"), DataTypeOID: 16, DataTypeSize: -1, TypeModifier: -1, Format: 0},
		{Name: []byte("config_object"), DataTypeOID: 16, DataTypeSize: -1, TypeModifier: -1, Format: 0},
		{Name: []byte("inserted"), DataTypeOID: 20, DataTypeSize: -1, TypeModifier: -1, Format: 0},
		{Name: []byte("removed"), DataTypeOID: 20, DataTypeSize: -1, TypeModifier: -1, Format: 0},
	}
}

// ============================================================================
// Go WorkflowService + Scheduler Stubs backed by REAL *database.Store & workflow engine
// ============================================================================

type subWfDiffScheduler struct {
	mu   sync.Mutex
	runs []subWfDiffSchedulerRun
}

func (s *subWfDiffScheduler) RunScheduler(_ context.Context, jobID string) (bool, error) {
	s.mu.Lock()
	s.runs = append(s.runs, subWfDiffSchedulerRun{JobID: jobID})
	s.mu.Unlock()
	return true, nil
}

func (s *subWfDiffScheduler) Snapshot() []subWfDiffSchedulerRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]subWfDiffSchedulerRun, len(s.runs))
	copy(cp, s.runs)
	return cp
}

type subWfDiffWorkflowService struct {
	store     *database.Store
	registry  *workflow.Registry
	mpBaseURL string
	client    *http.Client
}

func newSubWfDiffWorkflowService(store *database.Store, mpBaseURL string) *subWfDiffWorkflowService {
	return &subWfDiffWorkflowService{
		store:     store,
		registry:  workflow.NewRegistry(nil),
		mpBaseURL: strings.TrimRight(mpBaseURL, "/"),
		client:    &http.Client{Timeout: 5 * time.Second},
	}
}

func (w *subWfDiffWorkflowService) ListWorkflows(ctx context.Context) ([]workflow.Workflow, error) {
	return w.store.ListWorkflows(ctx)
}

func (w *subWfDiffWorkflowService) GetWorkflow(ctx context.Context, id int) (workflow.Workflow, bool, error) {
	return w.store.GetWorkflow(ctx, id)
}

func (w *subWfDiffWorkflowService) GetWorkflowByName(ctx context.Context, name string) (workflow.Workflow, bool, error) {
	return w.store.GetWorkflowByName(ctx, name)
}

func (w *subWfDiffWorkflowService) CreateWorkflow(ctx context.Context, wf workflow.Workflow) (int, error) {
	return w.store.CreateWorkflow(ctx, wf)
}

func (w *subWfDiffWorkflowService) UpdateWorkflow(ctx context.Context, wf workflow.Workflow) (bool, error) {
	return w.store.UpdateWorkflow(ctx, wf)
}

func (w *subWfDiffWorkflowService) DeleteWorkflow(ctx context.Context, id int) (bool, error) {
	return w.store.DeleteWorkflow(ctx, id)
}

func (w *subWfDiffWorkflowService) StartWorkflow(ctx context.Context, id int) (bool, string) {
	wf, found, err := w.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	trigger := strings.TrimSpace(wf.TriggerType)
	if trigger == "" {
		trigger = workflow.TriggerTimer
	}
	switch trigger {
	case workflow.TriggerTimer:
		if strings.TrimSpace(wf.Timer) == "" {
			return false, "定时工作流缺少定时器配置"
		}
	case workflow.TriggerEvent, workflow.TriggerManual:
	default:
		return false, "工作流触发类型不支持"
	}
	if err := w.store.SetWorkflowState(ctx, id, workflow.StateWaiting); err != nil {
		return false, err.Error()
	}
	return true, ""
}

func (w *subWfDiffWorkflowService) PauseWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := w.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	if err := w.store.SetWorkflowState(ctx, id, workflow.StatePaused); err != nil {
		return false, err.Error()
	}
	return true, ""
}

func (w *subWfDiffWorkflowService) ResetWorkflow(ctx context.Context, id int) (bool, string) {
	if _, found, err := w.store.GetWorkflow(ctx, id); err != nil {
		return false, err.Error()
	} else if !found {
		return false, "工作流不存在"
	}
	if err := w.store.ResetWorkflow(ctx, id, true); err != nil {
		return false, err.Error()
	}
	_ = w.store.DeleteWorkflowCache(ctx, id)
	return true, ""
}

func (w *subWfDiffWorkflowService) RunWorkflow(ctx context.Context, id int, fromBegin bool) (bool, string) {
	if fromBegin {
		_ = w.store.ResetWorkflow(ctx, id, false)
	}
	wf, found, err := w.store.GetWorkflow(ctx, id)
	if err != nil {
		return false, err.Error()
	}
	if !found {
		return false, "工作流不存在"
	}
	if len(wf.Actions) == 0 {
		return false, "工作流无动作"
	}
	if len(wf.Flows) == 0 {
		return false, "工作流无流程"
	}
	if err := w.store.StartWorkflow(ctx, id); err != nil {
		return false, err.Error()
	}
	exec := workflow.NewWorkflowExecutor(&wf, w.registry)
	exec.SetStepCallback(func(action workflow.Action, actx *workflow.ActionContext, state *workflow.ExecutionState, completed bool) {
		actionID := ""
		if completed {
			actionID = action.ID
		}
		ctxBytes, _ := json.Marshal(actx)
		stBytes, _ := json.Marshal(state)
		var ctxMap, stMap map[string]any
		_ = json.Unmarshal(ctxBytes, &ctxMap)
		_ = json.Unmarshal(stBytes, &stMap)
		_ = w.store.StepWorkflow(ctx, id, actionID, ctxMap, stMap)
	})
	result := exec.Execute(ctx)
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	if !result.Success || result.HasFailure {
		_ = w.store.FailWorkflow(ctx, id, result.Message, nowStr)
		return false, result.Message
	}
	_ = w.store.SucceedWorkflow(ctx, id, "", nowStr)
	return true, ""
}

func (w *subWfDiffWorkflowService) ListActions() []workflow.ActionDescriptor {
	return w.registry.ListActions()
}

func (w *subWfDiffWorkflowService) ListPluginActions(_ string) []map[string]any {
	return []map[string]any{}
}

func (w *subWfDiffWorkflowService) ListShares(ctx context.Context, name string, page, count int) ([]workflow.WorkflowShare, error) {
	params := url.Values{}
	params.Set("page", strconv.Itoa(page))
	params.Set("count", strconv.Itoa(count))
	if name != "" {
		params.Set("name", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.mpBaseURL+"/workflow/shares?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var shares []workflow.WorkflowShare
	if err := json.Unmarshal(raw, &shares); err != nil {
		return []workflow.WorkflowShare{}, err
	}
	return shares, nil
}

func (w *subWfDiffWorkflowService) ShareWorkflow(ctx context.Context, share workflow.WorkflowShare) (bool, string) {
	wf, found, err := w.store.GetWorkflow(ctx, share.ID)
	if err != nil || !found {
		return false, "工作流不存在"
	}
	if len(wf.Actions) == 0 || len(wf.Flows) == 0 {
		return false, "请分享有动作和流程的工作流"
	}
	actionsRaw, _ := json.Marshal(wf.Actions)
	flowsRaw, _ := json.Marshal(wf.Flows)
	body, _ := json.Marshal(map[string]any{
		"share_title":   share.ShareTitle,
		"share_comment": share.ShareComment,
		"share_user":    share.ShareUser,
		"share_uid":     "parity-user-uid-001",
		"name":          wf.Name,
		"description":   wf.Description,
		"timer":         wf.Timer,
		"trigger_type":  wf.TriggerType,
		"actions":       string(actionsRaw),
		"flows":         string(flowsRaw),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.mpBaseURL+"/workflow/share", bytes.NewReader(body))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		return true, ""
	}
	return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

func (w *subWfDiffWorkflowService) DeleteShare(ctx context.Context, shareID int) (bool, string) {
	endpoint := fmt.Sprintf("%s/workflow/share/%d?share_uid=%s", w.mpBaseURL, shareID, url.QueryEscape("parity-user-uid-001"))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		return true, ""
	}
	return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

func (w *subWfDiffWorkflowService) ForkWorkflowNotify(ctx context.Context, shareID int) {
	if shareID <= 0 {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/workflow/fork/%d", w.mpBaseURL, shareID), nil)
	if err != nil {
		return
	}
	resp, err := w.client.Do(req)
	if err == nil && resp != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

var _ httpapi.WorkflowService = (*subWfDiffWorkflowService)(nil)

// ============================================================================
// Template Substitution & Request Runner (Go side)
// ============================================================================

var subWfDiffVarRe = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)

func subWfDiffResolveTemplate(text string, vars map[string]any) string {
	return subWfDiffVarRe.ReplaceAllStringFunc(text, func(m string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(m, "{{"), "}}")
		if v, ok := vars[name]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return m
	})
}

func subWfDiffExtractPath(obj any, dotPath string) any {
	cur := obj
	for _, part := range strings.Split(dotPath, ".") {
		switch typed := cur.(type) {
		case map[string]any:
			v, ok := typed[part]
			if !ok {
				return nil
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(typed) {
				return nil
			}
			cur = typed[idx]
		default:
			return nil
		}
	}
	return cur
}

type subWfDiffMetadataProvider struct {
	catalog []subWfDiffSeedMedia
}

func (p subWfDiffMetadataProvider) Name() string { return "themoviedb" }

func (p subWfDiffMetadataProvider) toMedia(m subWfDiffSeedMedia) metadata.Media {
	yearInt, _ := strconv.Atoi(m.Year)
	mtype := "movie"
	if m.Type == "电视剧" {
		mtype = "tv"
	}
	var seasonInfo []metadata.SeasonInfo
	totalEps := 0
	for sn, eps := range m.Seasons {
		seasonInfo = append(seasonInfo, metadata.SeasonInfo{
			SeasonNumber: sn,
			EpisodeCount: len(eps),
		})
		totalEps += len(eps)
	}
	sort.Slice(seasonInfo, func(i, j int) bool { return seasonInfo[i].SeasonNumber < seasonInfo[j].SeasonNumber })
	return metadata.Media{
		Source:           "themoviedb",
		ID:               m.MediaID,
		Title:            m.Title,
		Year:             yearInt,
		Type:             mtype,
		Overview:         m.Overview,
		PosterURL:        m.PosterPath,
		BackdropURL:      m.BackdropPath,
		VoteAverage:      m.VoteAverage,
		NumberOfSeasons:  len(seasonInfo),
		NumberOfEpisodes: totalEps,
		SeasonInfo:       seasonInfo,
	}
}

func (p subWfDiffMetadataProvider) Search(_ context.Context, keyword string) ([]metadata.Media, error) {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var out []metadata.Media
	for _, m := range p.catalog {
		if kw == "" || strings.Contains(strings.ToLower(m.Title), kw) {
			out = append(out, p.toMedia(m))
		}
	}
	return out, nil
}

func (p subWfDiffMetadataProvider) Detail(_ context.Context, id string) (metadata.Media, error) {
	cleanID := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(id), "movie:"), "tv:")
	for _, m := range p.catalog {
		if m.MediaID == cleanID {
			return p.toMedia(m), nil
		}
	}
	return metadata.Media{}, os.ErrNotExist
}

func subWfDiffRunGoProbe(input subWfDiffProbeInput) (subWfDiffProbeOutput, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-sub-wf-diff-*")
	if err != nil {
		return subWfDiffProbeOutput{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	sqlitePath := filepath.Join(tmpDir, "go_sub_wf.db")
	pgSrv, dsn, err := subWfDiffStartSQLitePGServer(sqlitePath)
	if err != nil {
		return subWfDiffProbeOutput{}, err
	}
	defer pgSrv.Close()

	ctx := context.Background()
	dbConn, err := database.Open(ctx, config.Config{
		DatabaseURL:      dsn,
		PostgresMaxConns: 2,
	})
	if err != nil {
		return subWfDiffProbeOutput{}, fmt.Errorf("database.Open: %w", err)
	}
	defer dbConn.Close()

	store := database.NewStore(dbConn, nil)
	store.SetLocation(time.UTC)

	authSvc := auth.NewService(store, "sub-wf-diff-jwt-secret", "sub-wf-diff-res-secret", 2*time.Hour)
	vars := map[string]any{}

	// Seed users identically into Go SQLite DB and mint JWT tokens.
	for _, u := range input.SeedUsers {
		permJSON, _ := json.Marshal(u.Permissions)
		if len(permJSON) == 0 || string(permJSON) == "null" {
			permJSON = []byte("{}")
		}
		su := 0
		if u.IsSuperUser {
			su = 1
		}
		res, execErr := pgSrv.sqlDB.Exec(
			`INSERT INTO users(username, password_hash, is_superuser, permissions) VALUES(?, ?, ?, ?)`,
			u.Name, "unused-hash", su, string(permJSON),
		)
		if execErr != nil {
			return subWfDiffProbeOutput{}, fmt.Errorf("seed user %s: %w", u.Name, execErr)
		}
		uid, _ := res.LastInsertId()
		tok, tokErr := authSvc.AccessToken(auth.User{
			ID:        uid,
			Username:  u.Name,
			SuperUser: u.IsSuperUser,
		})
		if tokErr != nil {
			return subWfDiffProbeOutput{}, fmt.Errorf("issue token %s: %w", u.Name, tokErr)
		}
		vars[u.Name+"_token"] = tok
	}

	// Seed active subscriptions identically.
	for _, sub := range input.SeedSubscribes {
		cfg := map[string]any{
			"total_episode": sub.TotalEpisode,
			"start_episode": sub.StartEpisode,
			"lack_episode":  sub.LackEpisode,
			"sites":         sub.Sites,
			"filter_groups": sub.FilterGroups,
			"note":          sub.Note,
		}
		if sub.Sites == nil {
			cfg["sites"] = []int{}
		}
		if sub.FilterGroups == nil {
			cfg["filter_groups"] = []string{}
		}
		if sub.Note == nil {
			cfg["note"] = []int{}
		}
		if sub.TMDBID != nil {
			cfg["tmdbid"] = *sub.TMDBID
		}
		if sub.DoubanID != "" {
			cfg["doubanid"] = sub.DoubanID
		}
		if sub.Poster != "" {
			cfg["poster"] = sub.Poster
		}
		if sub.Backdrop != "" {
			cfg["backdrop"] = sub.Backdrop
		}
		if sub.Vote > 0 {
			cfg["vote"] = sub.Vote
		}
		if sub.Description != "" {
			cfg["description"] = sub.Description
		}
		v2State := sub.State
		if v2State == "" {
			v2State = "R"
		}
		internalState := subscription.Active
		if v2State == "N" {
			internalState = subscription.PendingSearch
		} else if v2State == "S" {
			internalState = subscription.Paused
		}
		cfgJSON, _ := json.Marshal(cfg)
		nowTS := pgSrv.nextTimestampLiteral()
		_, execErr := pgSrv.sqlDB.Exec(
			`INSERT INTO subscriptions(username, media_type, title, media_source, media_id, year, season, internal_state, v2_state, config, created_at, updated_at)
			 VALUES(?, ?, ?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''), ?, ?, ?, ?, ?, ?)`,
			sub.Username, sub.Type, sub.Name, sub.MediaSource, sub.MediaID, sub.Year, sub.Season,
			string(internalState), v2State, string(cfgJSON), nowTS, nowTS,
		)
		if execErr != nil {
			return subWfDiffProbeOutput{}, fmt.Errorf("seed subscribe %s: %w", sub.Name, execErr)
		}
	}

	// Seed completed subscription histories identically.
	for _, h := range input.SeedHistories {
		cfg := map[string]any{
			"total_episode": h.TotalEpisode,
			"start_episode": h.StartEpisode,
			"lack_episode":  0,
			"sites":         []int{},
			"filter_groups": []string{},
			"note":          []int{},
		}
		if h.TMDBID != nil {
			cfg["tmdbid"] = *h.TMDBID
		}
		cfgJSON, _ := json.Marshal(cfg)
		completedTS := "2026-01-02 12:00:00+00"
		if h.Date != "" {
			completedTS = h.Date + "+00"
		}
		_, execErr := pgSrv.sqlDB.Exec(
			`INSERT INTO subscriptions(username, media_type, title, media_source, media_id, year, season, internal_state, v2_state, config, completed_at, created_at, updated_at)
			 VALUES(?, ?, ?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''), ?, ?, ?, ?, ?, ?, ?)`,
			h.Username, h.Type, h.Name, h.MediaSource, h.MediaID, h.Year, h.Season,
			string(subscription.Completed), "C", string(cfgJSON), completedTS, completedTS, completedTS,
		)
		if execErr != nil {
			return subWfDiffProbeOutput{}, fmt.Errorf("seed history %s: %w", h.Name, execErr)
		}
	}

	envSettings := newAPIDiffEnvSettings(map[string]any{
		"MP_SERVER_HOST": input.MPServerHost,
	})
	sched := &subWfDiffScheduler{}
	wfSvc := newSubWfDiffWorkflowService(store, input.MPServerHost)

	var metaCoord *metadata.Coordinator
	if len(input.SeedMediaCatalog) > 0 {
		coord, coordErr := metadata.NewCoordinator(
			[]metadata.Provider{subWfDiffMetadataProvider{catalog: input.SeedMediaCatalog}},
			metadata.Options{
				RequestTimeout: 2 * time.Second,
				CacheTTL:       time.Minute,
				MaxResults:     20,
			},
		)
		if coordErr != nil {
			return subWfDiffProbeOutput{}, fmt.Errorf("init metadata coordinator: %w", coordErr)
		}
		metaCoord = coord
	}

	router := httpapi.NewRouter(httpapi.Dependencies{
		Store:               store,
		Auth:                authSvc,
		Users:               store,
		Metadata:            metaCoord,
		Scheduler:           sched,
		Workflows:           wfSvc,
		EnvironmentSettings: envSettings,
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         tmpDir,
			MaxRequestBody:    4 << 20,
			Location:          time.UTC,
		},
	})

	results := make(map[string]APIProbeResponse, len(input.Requests))
	for _, spec := range input.Requests {
		resolvedPath := subWfDiffResolveTemplate(spec.Path, vars)
		var bodyBytes []byte
		if spec.Body != nil {
			bodyBytes = []byte(subWfDiffResolveTemplate(*spec.Body, vars))
		} else if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return subWfDiffProbeOutput{}, fmt.Errorf("decode body_base64 %s: %w", spec.ID, decErr)
			}
			bodyBytes = raw
		}

		req := httptest.NewRequest(spec.Method, resolvedPath, bytes.NewReader(bodyBytes))
		for k, v := range spec.Headers {
			req.Header.Set(k, subWfDiffResolveTemplate(v, vars))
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
		if isJSON && len(spec.Capture) > 0 {
			for varName, dotPath := range spec.Capture {
				if val := subWfDiffExtractPath(parsed, dotPath); val != nil {
					vars[varName] = val
				}
			}
		}
	}

	// Collect post-run DB state snapshot from Go SQLite.
	state, err := subWfDiffSnapshotGoState(ctx, store, pgSrv.sqlDB, sched)
	if err != nil {
		return subWfDiffProbeOutput{}, fmt.Errorf("snapshot Go state: %w", err)
	}
	return subWfDiffProbeOutput{
		OK:      true,
		Results: results,
		State:   state,
	}, nil
}

func subWfDiffSnapshotGoState(
	ctx context.Context,
	store *database.Store,
	sqlDB *sql.DB,
	sched *subWfDiffScheduler,
) (subWfDiffStateSnapshot, error) {
	out := subWfDiffStateSnapshot{
		Subscribes:        []subWfDiffDBSubscribe{},
		Histories:         []subWfDiffDBHistory{},
		FollowSubscribers: []string{},
		Workflows:         []subWfDiffDBWorkflow{},
		SchedulerRuns:     sched.Snapshot(),
	}

	// Active subscriptions ordered by ID.
	rows, err := sqlDB.Query(`SELECT id, username, title, COALESCE(media_type,''), COALESCE(year,''), season, COALESCE(media_source,''), COALESCE(media_id,''), v2_state, config FROM subscriptions WHERE completed_at IS NULL ORDER BY id ASC`)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s subWfDiffDBSubscribe
		var season sql.NullInt64
		var cfgRaw string
		if err := rows.Scan(&s.ID, &s.Username, &s.Name, &s.Type, &s.Year, &season, &s.MediaSource, &s.MediaID, &s.State, &cfgRaw); err != nil {
			return out, err
		}
		if season.Valid {
			v := int(season.Int64)
			s.Season = &v
		}
		cfg := map[string]any{}
		_ = json.Unmarshal([]byte(cfgRaw), &cfg)
		s.TotalEpisode = subWfDiffAnyToInt(cfg["total_episode"])
		s.LackEpisode = subWfDiffAnyToInt(cfg["lack_episode"])
		if b, ok := cfg["manual_total_episode"].(bool); ok && b {
			s.ManualTotalEpisode = 1
		} else {
			s.ManualTotalEpisode = subWfDiffAnyToInt(cfg["manual_total_episode"])
		}
		s.Note = []int{}
		if rawNote, ok := cfg["note"].([]any); ok {
			for _, item := range rawNote {
				s.Note = append(s.Note, subWfDiffAnyToInt(item))
			}
		}
		out.Subscribes = append(out.Subscribes, s)
	}

	// Completed histories ordered by ID.
	hRows, err := sqlDB.Query(`SELECT id, username, title, COALESCE(media_type,''), COALESCE(year,''), season, COALESCE(media_source,''), COALESCE(media_id,'') FROM subscriptions WHERE completed_at IS NOT NULL ORDER BY id ASC`)
	if err != nil {
		return out, err
	}
	defer func() { _ = hRows.Close() }()
	for hRows.Next() {
		var h subWfDiffDBHistory
		var season sql.NullInt64
		if err := hRows.Scan(&h.ID, &h.Username, &h.Name, &h.Type, &h.Year, &season, &h.MediaSource, &h.MediaID); err != nil {
			return out, err
		}
		if season.Valid {
			v := int(season.Int64)
			h.Season = &v
		}
		out.Histories = append(out.Histories, h)
	}

	// FollowSubscribers setting.
	var follows []string
	if found, err := store.GetSetting(ctx, "FollowSubscribers", &follows); err == nil && found && follows != nil {
		out.FollowSubscribers = follows
	}

	// Workflows ordered by ID.
	wfs, err := store.ListWorkflows(ctx)
	if err != nil {
		return out, err
	}
	for _, wf := range wfs {
		out.Workflows = append(out.Workflows, subWfDiffDBWorkflow{
			ID:            wf.ID,
			Name:          wf.Name,
			Description:   wf.Description,
			Timer:         wf.Timer,
			TriggerType:   wf.TriggerType,
			EventType:     wf.EventType,
			State:         wf.State,
			RunCount:      wf.RunCount,
			CurrentAction: wf.CurrentAction,
			Result:        wf.Result,
		})
	}
	return out, nil
}

func subWfDiffAnyToInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

// ============================================================================
// Python V2 Probe Runner
// ============================================================================

func subWfDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input subWfDiffProbeInput) (subWfDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_sub_wf.py")
	if _, err := os.Stat(probeScript); err != nil {
		return subWfDiffProbeOutput{}, "", fmt.Errorf("probe_api_sub_wf.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return subWfDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return subWfDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp subWfDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return subWfDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_sub_wf output: %w (runErr=%v, stderr=%s, stdout=%s)",
				unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()),
			)
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if resp.Traceback != "" {
			detail += "\n" + resp.Traceback
		}
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resp, resolvedPy, fmt.Errorf("probe_api_sub_wf.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

// ============================================================================
// Default Seed & Request Suites
// ============================================================================

func subWfDiffSeedUsers() []subWfDiffSeedUser {
	return []subWfDiffSeedUser{
		{
			Name:        "admin",
			Password:    "AdminPass123!",
			Email:       "admin@moviepilot.local",
			IsActive:    true,
			IsSuperUser: true,
			Permissions: map[string]any{},
		},
		{
			Name:        "alice",
			Password:    "AlicePass123!",
			Email:       "alice@moviepilot.local",
			IsActive:    true,
			IsSuperUser: false,
			Permissions: map[string]any{},
		},
		{
			Name:        "manager",
			Password:    "ManagerPass123!",
			Email:       "manager@moviepilot.local",
			IsActive:    true,
			IsSuperUser: false,
			Permissions: map[string]any{"manage": true},
		},
	}
}

func subWfDiffSubscribeInput(mpServerURL string) subWfDiffProbeInput {
	return subWfDiffProbeInput{
		Module:       "subscribe",
		APIToken:     subWfDiffAPIToken,
		MPServerHost: mpServerURL,
		SeedUsers:    subWfDiffSeedUsers(),
		SeedMediaCatalog: []subWfDiffSeedMedia{
			{
				Title:        "搏击俱乐部",
				Year:         "1999",
				Type:         "电影",
				TMDBID:       subWfDiffIntPtr(550),
				Source:       "themoviedb",
				MediaID:      "550",
				PosterPath:   "https://image.tmdb.org/t/p/w500/fightclub.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/fightclub-bg.jpg",
				VoteAverage:  8.4,
				Overview:     "First rule of Fight Club",
			},
			{
				Title:        "权力的游戏",
				Year:         "2011",
				Type:         "电视剧",
				TMDBID:       subWfDiffIntPtr(1399),
				Source:       "themoviedb",
				MediaID:      "1399",
				PosterPath:   "https://image.tmdb.org/t/p/w500/got.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/got-bg.jpg",
				VoteAverage:  8.4,
				Overview:     "Winter is coming",
				Seasons:      map[int][]int{1: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 2: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
			},
			{
				Title:        "沙丘",
				Year:         "2021",
				Type:         "电影",
				TMDBID:       subWfDiffIntPtr(438631),
				Source:       "themoviedb",
				MediaID:      "438631",
				PosterPath:   "https://image.tmdb.org/t/p/w500/dune.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/dune-bg.jpg",
				VoteAverage:  7.8,
				Overview:     "Arrakis",
			},
			{
				Title:        "盗梦空间",
				Year:         "2010",
				Type:         "电影",
				TMDBID:       subWfDiffIntPtr(27205),
				Source:       "themoviedb",
				MediaID:      "27205",
				PosterPath:   "https://image.tmdb.org/t/p/w500/inception.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/inception-bg.jpg",
				VoteAverage:  8.4,
				Overview:     "Dream within a dream",
			},
			{
				Title:        "绝命毒师",
				Year:         "2008",
				Type:         "电视剧",
				TMDBID:       subWfDiffIntPtr(1396),
				Source:       "themoviedb",
				MediaID:      "1396",
				PosterPath:   "https://image.tmdb.org/t/p/w500/bb.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/bb-bg.jpg",
				VoteAverage:  8.9,
				Overview:     "Say my name",
				Seasons:      map[int][]int{1: {1, 2, 3, 4, 5, 6, 7}, 2: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}},
			},
			{
				Title:        "管理员电影",
				Year:         "2022",
				Type:         "电影",
				TMDBID:       subWfDiffIntPtr(9001),
				Source:       "themoviedb",
				MediaID:      "9001",
				PosterPath:   "https://image.tmdb.org/t/p/w500/admin-movie.jpg",
				BackdropPath: "https://image.tmdb.org/t/p/original/admin-movie-bg.jpg",
				VoteAverage:  7.5,
				Overview:     "Seeded admin movie",
			},
		},
		SeedSubscribes: []subWfDiffSeedSubscribe{
			{
				Username:    "admin",
				Name:        "管理员电影",
				Year:        "2022",
				Type:        "电影",
				TMDBID:      subWfDiffIntPtr(9001),
				MediaSource: "themoviedb",
				MediaID:     "9001",
				Poster:      "https://image.tmdb.org/t/p/w500/admin-movie.jpg",
				Backdrop:    "https://image.tmdb.org/t/p/original/admin-movie-bg.jpg",
				State:       "R",
			},
		},
		SeedHistories: []subWfDiffSeedHistory{
			{
				Username:    "alice",
				Name:        "已完成电影",
				Year:        "2020",
				Type:        "电影",
				TMDBID:      subWfDiffIntPtr(7001),
				MediaSource: "themoviedb",
				MediaID:     "7001",
				Date:        "2026-01-03 10:00:00",
			},
			{
				Username:     "alice",
				Name:         "已完成剧集",
				Year:         "2021",
				Type:         "电视剧",
				TMDBID:       subWfDiffIntPtr(7002),
				MediaSource:  "themoviedb",
				MediaID:      "7002",
				Season:       subWfDiffIntPtr(1),
				TotalEpisode: 12,
				StartEpisode: 1,
				Date:         "2026-01-04 10:00:00",
			},
			{
				Username:    "admin",
				Name:        "管理员完成电影",
				Year:        "2019",
				Type:        "电影",
				TMDBID:      subWfDiffIntPtr(7003),
				MediaSource: "themoviedb",
				MediaID:     "7003",
				Date:        "2026-01-05 10:00:00",
			},
		},
		Requests: []subWfDiffRequest{
			// 1-2. POST /subscribe/ (create movie & TV for alice)
			{
				ID:      "sub:create_movie_alice",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"搏击俱乐部","year":"1999","type":"电影","tmdbid":550,"media_source":"themoviedb","media_id":"550"}`),
				Capture: map[string]string{"alice_movie_id": "data.id"},
			},
			{
				ID:      "sub:create_tv_alice",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"权力的游戏","year":"2011","type":"电视剧","tmdbid":1399,"media_source":"themoviedb","media_id":"1399","season":1,"total_episode":10,"start_episode":1}`),
				Capture: map[string]string{"alice_tv_id": "data.id"},
			},

			// 3. GET /subscribe/ (admin sees all, alice sees only own)
			{
				ID:      "sub:list_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "sub:list_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 4. GET /subscribe/list (API_TOKEN auth)
			{
				ID:     "sub:list_token_missing",
				Method: http.MethodGet,
				Path:   "/api/v1/subscribe/list",
			},
			{
				ID:     "sub:list_token_valid",
				Method: http.MethodGet,
				Path:   "/api/v1/subscribe/list?token=" + subWfDiffAPIToken,
			},

			// 5. GET /subscribe/{id}
			{
				ID:      "sub:get_own_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/{{alice_movie_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:get_admin_reads_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/{{alice_tv_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "sub:get_alice_reads_admin_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/1",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:get_missing_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/99999",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 6. GET /subscribe/media/{mediaid}
			{
				ID:      "sub:media_hit_movie",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/media/themoviedb:550",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:media_hit_tv_season1",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/media/themoviedb:1399?season=1",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:media_miss_tv_season2",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/media/themoviedb:1399?season=2",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:media_miss_unknown",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/media/themoviedb:999999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 7. GET /subscribe/user/{username}
			{
				ID:      "sub:user_alice_self",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/user/alice",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:user_alice_reads_admin_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/user/admin",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:user_admin_reads_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/user/alice",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 8. PUT /subscribe/
			{
				ID:      "sub:update_tv_expand_episodes",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":{{alice_tv_id}},"name":"权力的游戏","year":"2011","type":"电视剧","tmdbid":1399,"media_source":"themoviedb","media_id":"1399","season":1,"total_episode":12,"start_episode":1,"quality":"WEB-DL"}`),
			},
			{
				ID:      "sub:update_missing",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":99999,"name":"不存在"}`),
			},
			{
				ID:      "sub:update_forbidden_other_user",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":1,"name":"篡改管理员"}`),
			},

			// 9. PUT /subscribe/status/{subid}
			{
				ID:      "sub:status_pause",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/status/{{alice_tv_id}}?state=S",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:status_resume",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/status/{{alice_tv_id}}?state=R",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:status_invalid",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/status/{{alice_tv_id}}?state=X",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:status_missing",
				Method:  http.MethodPut,
				Path:    "/api/v1/subscribe/status/99999?state=S",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 10. GET /subscribe/reset/{subid}
			{
				ID:      "sub:reset_tv_own",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/reset/{{alice_tv_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:reset_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/reset/99999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 11. GET /subscribe/refresh
			{
				ID:      "sub:refresh_non_superuser",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/refresh",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:refresh_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/refresh",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 12. GET /subscribe/check
			{
				ID:      "sub:check_non_superuser",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/check",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:check_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/check",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 13. GET /subscribe/search
			{
				ID:      "sub:search_all_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/search",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 14. GET /subscribe/search/{subscribe_id}
			{
				ID:      "sub:search_by_id_own",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/search/{{alice_tv_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:search_by_id_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/search/99999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 15. GET /subscribe/files/{subscribe_id}
			{
				ID:      "sub:files_movie_own",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/files/{{alice_movie_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:files_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/files/99999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 16. POST /subscribe/seerr
			{
				ID:      "sub:seerr_bad_auth",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/seerr",
				Headers: map[string]string{"Authorization": "wrong-token", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"notification_type":"MEDIA_APPROVED"}`),
			},
			{
				ID:      "sub:seerr_unsupported_type",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/seerr",
				Headers: map[string]string{"Authorization": subWfDiffAPIToken, "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"notification_type":"MEDIA_PENDING","subject":"盗梦空间 (2010)","media":{"media_type":"movie","tmdbId":"27205"}}`),
			},
			{
				ID:      "sub:seerr_missing_params",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/seerr",
				Headers: map[string]string{"Authorization": subWfDiffAPIToken, "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"notification_type":"MEDIA_APPROVED","subject":"","media":{"media_type":"movie"}}`),
			},
			{
				ID:      "sub:seerr_approved_movie",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/seerr",
				Headers: map[string]string{"Authorization": subWfDiffAPIToken, "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"notification_type":"MEDIA_APPROVED","subject":"盗梦空间","media":{"media_type":"movie","tmdbId":"27205"},"request":{"requestedBy_username":"alice"}}`),
			},
			{
				ID:      "sub:seerr_approved_tv_seasons",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/seerr",
				Headers: map[string]string{"Authorization": subWfDiffAPIToken, "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"notification_type":"MEDIA_AUTO_APPROVED","subject":"绝命毒师","media":{"media_type":"tv","tmdbId":"1396"},"request":{"requestedBy_username":"alice"},"extra":[{"name":"Requested Seasons","value":"1, 2"}]}`),
			},

			// 17. GET /subscribe/history/{mtype}
			{
				ID:      "sub:history_movie_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/history/%E7%94%B5%E5%BD%B1?page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
				Capture: map[string]string{"alice_hist_movie_id": "0.id"},
			},
			{
				ID:      "sub:history_movie_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/history/%E7%94%B5%E5%BD%B1?page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "sub:history_tv_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/history/%E7%94%B5%E8%A7%86%E5%89%A7?page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 18. DELETE /subscribe/history/{history_id}
			{
				ID:      "sub:history_delete_own",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/history/{{alice_hist_movie_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:history_delete_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/history/99999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 19. GET /subscribe/popular
			{
				ID:      "sub:popular_movies",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/popular?stype=%E7%94%B5%E5%BD%B1&page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:popular_tv_min_sub",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/popular?stype=%E7%94%B5%E8%A7%86%E5%89%A7&page=1&count=30&min_sub=50",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 20-24. Share / Shares / Share Statistics / Fork / Delete Share
			{
				ID:      "sub:share_create_own",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/share",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"subscribe_id":{{alice_movie_id}},"share_title":"搏击俱乐部精选","share_comment":"推荐","share_user":"alice"}`),
			},
			{
				ID:      "sub:share_create_missing",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/share",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"subscribe_id":99999,"share_title":"不存在","share_comment":"","share_user":"alice"}`),
			},
			{
				ID:      "sub:shares_list_all",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/shares?page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:shares_list_filtered",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/shares?name=%E6%B2%99%E4%B8%98&page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:share_statistics",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/share/statistics",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:fork_shared_movie",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/fork",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":101,"name":"沙丘","year":"2021","type":"电影","tmdbid":438631,"media_source":"themoviedb","media_id":"438631","share_title":"沙丘4K分享","share_user":"alice"}`),
				Capture: map[string]string{"forked_sub_id": "data.id"},
			},
			{
				ID:      "sub:share_delete_ok",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/share/101",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 25-27. Follow / Unfollow / Get Follows
			{
				ID:      "sub:follow_list_initial",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/follow",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:follow_add",
				Method:  http.MethodPost,
				Path:    "/api/v1/subscribe/follow?share_uid=uid-alice-001",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:follow_list_after_add",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/follow",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:follow_delete",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/follow?share_uid=uid-alice-001",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:follow_list_after_delete",
				Method:  http.MethodGet,
				Path:    "/api/v1/subscribe/follow",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},

			// 28. DELETE /subscribe/media/{mediaid} & DELETE /subscribe/{id}
			{
				ID:      "sub:delete_by_media_hit",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/media/themoviedb:550",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:delete_by_media_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/media/themoviedb:999999",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:delete_by_id_other_user_noop",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/1",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "sub:delete_by_id_own",
				Method:  http.MethodDelete,
				Path:    "/api/v1/subscribe/{{forked_sub_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
		},
	}
}

func subWfDiffWorkflowInput(mpServerURL string) subWfDiffProbeInput {
	return subWfDiffProbeInput{
		Module:       "workflow",
		APIToken:     subWfDiffAPIToken,
		MPServerHost: mpServerURL,
		SeedUsers:    subWfDiffSeedUsers(),
		Requests: []subWfDiffRequest{
			// 1. Auth & permission boundary (non-manage alice -> 400; manager -> 200; admin -> 200)
			{
				ID:      "wf:list_denied_non_manage",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "wf:list_initial_manager",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{manager_token}}"},
			},

			// 2-4. Metadata endpoints
			{
				ID:      "wf:event_types",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/event_types",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:actions",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/actions",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:plugin_actions_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/plugin/actions",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:plugin_actions_filtered",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/plugin/actions?plugin_id=DemoPlugin",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 5. POST /workflow/ (create timer with DAG, duplicate name, timer without cron, event, manual, empty-flows)
			{
				ID:      "wf:create_dag_timer",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"定时备注流","description":"双节点备注测试","timer":"0 */6 * * *","trigger_type":"timer","actions":[{"id":"n1","type":"NoteAction","name":"节点1","description":"start","position":{"x":0,"y":0},"data":{}},{"id":"n2","type":"NoteAction","name":"节点2","description":"end","position":{"x":200,"y":0},"data":{}}],"flows":[{"id":"e1","source":"n1","target":"n2","animated":true}]}`),
			},
			{
				ID:      "wf:create_duplicate_name",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"定时备注流","description":"重复名","timer":"0 */6 * * *","trigger_type":"timer"}`),
			},
			{
				ID:      "wf:create_timer_no_cron",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"缺定时配置流","description":"无timer","trigger_type":"timer"}`),
			},
			{
				ID:      "wf:create_event_wf",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"事件流","description":"整理完成触发","trigger_type":"event","event_type":"transfer.complete","event_conditions":{"type":"电影"},"actions":[{"id":"a1","type":"NoteAction","name":"单节点","description":"","position":{"x":0,"y":0},"data":{}}]}`),
			},
			{
				ID:      "wf:create_manual_wf",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"name":"手动流","trigger_type":"manual"}`),
			},

			// List to capture IDs reliably across both V2 and Go
			{
				ID:      "wf:list_after_creates",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
				Capture: map[string]string{
					"wf_dag_id":    "0.id",
					"wf_nocron_id": "1.id",
					"wf_event_id":  "2.id",
					"wf_manual_id": "3.id",
				},
			},

			// 6. GET /workflow/{id}
			{
				ID:      "wf:get_dag_by_id",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/{{wf_dag_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 7. PUT /workflow/{id}
			{
				ID:      "wf:update_dag_valid",
				Method:  http.MethodPut,
				Path:    "/api/v1/workflow/{{wf_dag_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":{{wf_dag_id}},"name":"定时备注流","description":"已更新描述","timer":"0 */4 * * *","trigger_type":"timer","state":"P","actions":[{"id":"n1","type":"NoteAction","name":"节点1","description":"start","position":{"x":0,"y":0},"data":{}},{"id":"n2","type":"NoteAction","name":"节点2","description":"end","position":{"x":200,"y":0},"data":{}}],"flows":[{"id":"e1","source":"n1","target":"n2","animated":true}]}`),
			},
			{
				ID:      "wf:update_missing_id",
				Method:  http.MethodPut,
				Path:    "/api/v1/workflow/99999",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":99999,"name":"不存在"}`),
			},

			// 8. POST /workflow/{id}/start
			{
				ID:      "wf:start_dag_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_dag_id}}/start",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:start_nocron_fail",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_nocron_id}}/start",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:start_event_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_event_id}}/start",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:start_manual_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_manual_id}}/start",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:start_missing",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/99999/start",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 9. POST /workflow/{id}/pause
			{
				ID:      "wf:pause_event_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_event_id}}/pause",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:pause_missing",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/99999/pause",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 10. POST /workflow/{id}/run
			{
				ID:      "wf:run_missing",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/99999/run",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:run_no_actions",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_manual_id}}/run",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:run_no_flows",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_event_id}}/run",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:run_dag_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_dag_id}}/run?from_begin=true",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:get_dag_after_run",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/{{wf_dag_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 11. POST /workflow/{id}/reset
			{
				ID:      "wf:reset_dag_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/{{wf_dag_id}}/reset",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:reset_missing",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/99999/reset",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 12-15. Workflow sharing: share, shares, fork, delete share
			{
				ID:      "wf:share_missing_fields",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/share",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":{{wf_dag_id}},"share_title":""}`),
			},
			{
				ID:      "wf:share_no_actions_flows",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/share",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":{{wf_manual_id}},"share_title":"空流分享","share_comment":"test","share_user":"admin"}`),
			},
			{
				ID:      "wf:share_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/share",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":{{wf_dag_id}},"share_title":"备注流分享","share_comment":"好用","share_user":"admin"}`),
			},
			{
				ID:      "wf:shares_list",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/shares?page=1&count=30",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:fork_empty_name",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/fork",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":201,"name":""}`),
			},
			{
				ID:      "wf:fork_bad_actions_json",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/fork",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":201,"name":"坏JSON流","actions":"{bad"}`),
			},
			{
				ID:      "wf:fork_duplicate_name",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/fork",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":201,"name":"定时备注流","actions":"[]","flows":"[]","context":"{}"}`),
			},
			{
				ID:      "wf:fork_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/workflow/fork",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    subWfDiffStrPtr(`{"id":201,"name":"复用社区流","description":"来自社区","timer":"0 */6 * * *","trigger_type":"timer","actions":"[{\"id\":\"n1\",\"type\":\"NoteAction\",\"name\":\"备注1\"}]","flows":"[]","context":"{}","event_conditions":"{}"}`),
			},
			{
				ID:      "wf:share_delete_ok",
				Method:  http.MethodDelete,
				Path:    "/api/v1/workflow/share/201",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},

			// 16. DELETE /workflow/{id}
			{
				ID:      "wf:delete_nocron_ok",
				Method:  http.MethodDelete,
				Path:    "/api/v1/workflow/{{wf_nocron_id}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "wf:delete_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/workflow/99999",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
		},
	}
}

// ============================================================================
// Comparison Helpers
// ============================================================================

func subWfDiffCompareResponseEnvelope(v2Res, goRes APIProbeResponse, checkMessage bool) (bool, string) {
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
		if checkMessage {
			v2Msg, _ := v2Map["message"].(string)
			goMsg, _ := goMap["message"].(string)
			if v2Msg != goMsg {
				diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Msg, goMsg))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, goMap["success"])
	}
	return false, fmt.Sprintf("%s | V2=(%d %s) vs Go=(%d %s)",
		strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func subWfDiffCompareCreateEnvelope(v2Res, goRes APIProbeResponse) (bool, string) {
	ok, detail := subWfDiffCompareResponseEnvelope(v2Res, goRes, false)
	if !ok {
		return false, detail
	}
	v2Map := v2Res.JSON.(map[string]any)
	goMap := goRes.JSON.(map[string]any)
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	v2ID := subWfDiffAnyToInt(v2Data["id"])
	goID := subWfDiffAnyToInt(goData["id"])
	if (v2ID > 0) != (goID > 0) {
		return false, fmt.Sprintf("data.id presence mismatch: V2=%v vs Go=%v", v2Data["id"], goData["id"])
	}
	return true, fmt.Sprintf("status=%d success=%v id=%d matched", goRes.StatusCode, goMap["success"], goID)
}

func subWfDiffCompareFullObject(v2Obj, goObj map[string]any, skipKeys map[string]bool) []string {
	var diffs []string
	keySet := make(map[string]struct{}, len(v2Obj)+len(goObj))
	for k := range v2Obj {
		keySet[k] = struct{}{}
	}
	for k := range goObj {
		keySet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v2Val, v2Has := v2Obj[k]
		goVal, goHas := goObj[k]
		if !v2Has {
			diffs = append(diffs, fmt.Sprintf("%s: extra in Go=%#v", k, goVal))
			continue
		}
		if !goHas {
			diffs = append(diffs, fmt.Sprintf("%s: missing in Go (V2=%#v)", k, v2Val))
			continue
		}
		if skipKeys[k] {
			continue
		}
		if !reflect.DeepEqual(v2Val, goVal) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2Val, goVal))
		}
	}
	return diffs
}

func subWfDiffCompareSubscribeObj(v2Obj, goObj map[string]any, isEmpty bool) []string {
	if isEmpty {
		return subWfDiffCompareFullObject(v2Obj, goObj, nil)
	}
	return subWfDiffCompareFullObject(v2Obj, goObj, map[string]bool{
		"id":          true,
		"date":        true,
		"last_update": true,
	})
}

func subWfDiffCompareSubscribeList(v2Res, goRes APIProbeResponse, isHistory bool) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d | V2=%s vs Go=%s", len(v2Arr), len(goArr), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	indexByKey := func(arr []any) map[string]map[string]any {
		m := make(map[string]map[string]any, len(arr))
		for _, item := range arr {
			if obj, ok := item.(map[string]any); ok {
				key := fmt.Sprintf("%s|%s|%s|%d", obj["username"], obj["name"], obj["type"], subWfDiffAnyToInt(obj["season"]))
				m[key] = obj
			}
		}
		return m
	}
	v2Map := indexByKey(v2Arr)
	goMap := indexByKey(goArr)
	var diffs []string
	for k, v2Obj := range v2Map {
		goObj, exists := goMap[k]
		if !exists {
			diffs = append(diffs, fmt.Sprintf("missing in Go: %s", k))
			continue
		}
		for _, d := range subWfDiffCompareSubscribeObj(v2Obj, goObj, false) {
			diffs = append(diffs, k+"."+d)
		}
		if isHistory && fmt.Sprint(v2Obj["type"]) == "电视剧" {
			if subWfDiffAnyToInt(v2Obj["lack_episode"]) != subWfDiffAnyToInt(goObj["lack_episode"]) {
				diffs = append(diffs, fmt.Sprintf("%s.lack_episode: V2=%v vs Go=%v", k, v2Obj["lack_episode"], goObj["lack_episode"]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d items matched", goRes.StatusCode, len(goArr))
	}
	sort.Strings(diffs)
	return false, strings.Join(diffs, "; ")
}

func subWfDiffCompareSubscribeFiles(v2Res, goRes APIProbeResponse, expectPresent bool) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("object_type: V2=%T vs Go=%T | V2=%s vs Go=%s",
			v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	var diffs []string
	for _, key := range []string{"subscribe", "episodes"} {
		if _, ok := v2Map[key]; !ok {
			diffs = append(diffs, "V2 missing key "+key)
		}
		if _, ok := goMap[key]; !ok {
			diffs = append(diffs, "Go missing key "+key)
		}
	}
	if !expectPresent {
		if v2Map["subscribe"] != nil || goMap["subscribe"] != nil {
			diffs = append(diffs, fmt.Sprintf("missing subscribe field: V2=%v vs Go=%v", v2Map["subscribe"], goMap["subscribe"]))
		}
	} else {
		v2Sub, v2Has := v2Map["subscribe"].(map[string]any)
		goSub, goHas := goMap["subscribe"].(map[string]any)
		if !v2Has || !goHas {
			diffs = append(diffs, fmt.Sprintf("subscribe object: V2=%T vs Go=%T", v2Map["subscribe"], goMap["subscribe"]))
		} else {
			diffs = append(diffs, subWfDiffCompareSubscribeObj(v2Sub, goSub, false)...)
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d subscribe_files shape matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func subWfDiffComparePopular(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2Arr), len(goArr))
	}
	var diffs []string
	for i := range v2Arr {
		v2Obj, _ := v2Arr[i].(map[string]any)
		goObj, _ := goArr[i].(map[string]any)
		for _, field := range []string{"type", "title", "year", "source", "media_id", "overview", "poster_path", "backdrop_path"} {
			if fmt.Sprint(v2Obj[field]) != fmt.Sprint(goObj[field]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%q vs Go=%q", i, field, fmt.Sprint(v2Obj[field]), fmt.Sprint(goObj[field])))
			}
		}
		for _, field := range []string{"tmdb_id", "season", "popularity"} {
			if subWfDiffAnyToInt(v2Obj[field]) != subWfDiffAnyToInt(goObj[field]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%v vs Go=%v", i, field, v2Obj[field], goObj[field]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d popular medias matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func subWfDiffCompareShareList(v2Res, goRes APIProbeResponse, fields []string) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2Arr), len(goArr))
	}
	var diffs []string
	for i := range v2Arr {
		v2Obj, _ := v2Arr[i].(map[string]any)
		goObj, _ := goArr[i].(map[string]any)
		for _, f := range fields {
			if fmt.Sprint(v2Obj[f]) != fmt.Sprint(goObj[f]) {
				diffs = append(diffs, fmt.Sprintf("[%d].%s: V2=%v vs Go=%v", i, f, v2Obj[f], goObj[f]))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d share items matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func subWfDiffCompareWorkflowObj(v2Obj, goObj map[string]any) []string {
	skip := map[string]bool{
		"id":        true,
		"add_time":  true,
		"last_time": true,
	}
	// After a successful run (state=="S"), Go's SucceedWorkflow clears current_action and
	// execution_state for multi-run re-entrancy while V2 retains the last run's timestamped
	// execution_state snapshot until reset(); still assert key presence & types on both sides.
	completedRun := v2Obj["state"] == "S" && goObj["state"] == "S"
	var diffs []string
	keySet := make(map[string]struct{}, len(v2Obj)+len(goObj))
	for k := range v2Obj {
		keySet[k] = struct{}{}
	}
	for k := range goObj {
		keySet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v2Val, v2Has := v2Obj[k]
		goVal, goHas := goObj[k]
		if !v2Has {
			diffs = append(diffs, fmt.Sprintf("%s: extra in Go=%#v", k, goVal))
			continue
		}
		if !goHas {
			diffs = append(diffs, fmt.Sprintf("%s: missing in Go (V2=%#v)", k, v2Val))
			continue
		}
		if skip[k] {
			if k == "last_time" && (v2Val == nil) != (goVal == nil) {
				diffs = append(diffs, fmt.Sprintf("%s(presence): V2=%#v vs Go=%#v", k, v2Val, goVal))
			}
			continue
		}
		if completedRun && (k == "current_action" || k == "execution_state") {
			if k == "execution_state" {
				if _, ok := v2Val.(map[string]any); !ok {
					diffs = append(diffs, fmt.Sprintf("%s: V2 not object (%T)", k, v2Val))
				}
				if _, ok := goVal.(map[string]any); !ok {
					diffs = append(diffs, fmt.Sprintf("%s: Go not object (%T)", k, goVal))
				}
			}
			continue
		}
		if !reflect.DeepEqual(v2Val, goVal) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", k, v2Val, goVal))
		}
	}
	return diffs
}

func subWfDiffCompareWorkflowList(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2Arr), len(goArr))
	}
	var diffs []string
	for i := range v2Arr {
		v2Obj, _ := v2Arr[i].(map[string]any)
		goObj, _ := goArr[i].(map[string]any)
		for _, d := range subWfDiffCompareWorkflowObj(v2Obj, goObj) {
			diffs = append(diffs, fmt.Sprintf("[%d].%s", i, d))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d workflows matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

// ============================================================================
// Public Domain Evaluators
// ============================================================================

func evaluateAPISubscribeDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_subscribe"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for Subscribe API differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	fakeMP := newSubWfDiffFakeMPServer()
	defer fakeMP.Close()

	input := subWfDiffSubscribeInput(fakeMP.URL())

	fakeMP.ResetHits()
	v2Out, _, err := subWfDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	v2MPHits := fakeMP.Hits()

	fakeMP.ResetHits()
	goOut, err := subWfDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go Subscribe API differential: %w", err)
	}
	// Wait briefly for any async fork notification goroutine.
	time.Sleep(50 * time.Millisecond)
	goMPHits := fakeMP.Hits()

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_subscribe", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := subWfDiffCompareSubscribeCase(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	// Post-run DB & side-effect mutation checks
	okActive, detActive := subWfDiffCompareActiveSubscribesDB(v2Out.State.Subscribes, goOut.State.Subscribes)
	record("db:active_subscribes_state", okActive, detActive)
	okHist, detHist := subWfDiffCompareHistoriesDB(v2Out.State.Histories, goOut.State.Histories)
	record("db:histories_state", okHist, detHist)
	okFollow, detFollow := subWfDiffCompareStringSlices("follow_subscribers", v2Out.State.FollowSubscribers, goOut.State.FollowSubscribers)
	record("db:follow_subscribers_state", okFollow, detFollow)
	okSched, detSched := subWfDiffCompareSubscribeScheduler(v2Out.State.SchedulerRuns, goOut.State.SchedulerRuns)
	record("side_effect:scheduler_jobs", okSched, detSched)
	okMP, detMP := subWfDiffCompareMPHits(v2MPHits, goMPHits)
	record("side_effect:mp_server_hits", okMP, detMP)

	return stats, nil
}

func subWfDiffCompareSubscribeCase(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "sub:create_movie_alice", "sub:create_tv_alice", "sub:fork_shared_movie":
		return subWfDiffCompareCreateEnvelope(v2Res, goRes)

	case "sub:list_admin", "sub:list_alice", "sub:list_token_valid",
		"sub:user_alice_self", "sub:user_alice_reads_admin_empty", "sub:user_admin_reads_alice":
		return subWfDiffCompareSubscribeList(v2Res, goRes, false)

	case "sub:history_movie_alice", "sub:history_movie_admin", "sub:history_tv_alice":
		return subWfDiffCompareSubscribeList(v2Res, goRes, true)

	case "sub:list_token_missing":
		return compareErrorEnvelope(v2Res, goRes)

	case "sub:seerr_bad_auth":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)

	case "sub:get_own_movie", "sub:get_admin_reads_alice",
		"sub:media_hit_movie", "sub:media_hit_tv_season1":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Obj, v2OK := v2Res.JSON.(map[string]any)
		goObj, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("object_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if diffs := subWfDiffCompareSubscribeObj(v2Obj, goObj, false); len(diffs) > 0 {
			return false, strings.Join(diffs, "; ")
		}
		return true, fmt.Sprintf("status=%d subscribe object matched", goRes.StatusCode)

	case "sub:get_alice_reads_admin_empty", "sub:get_missing_empty",
		"sub:media_miss_tv_season2", "sub:media_miss_unknown":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Obj, v2OK := v2Res.JSON.(map[string]any)
		goObj, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("object_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if diffs := subWfDiffCompareSubscribeObj(v2Obj, goObj, true); len(diffs) > 0 {
			return false, strings.Join(diffs, "; ")
		}
		return true, fmt.Sprintf("status=%d empty subscribe object matched", goRes.StatusCode)

	case "sub:files_movie_own":
		return subWfDiffCompareSubscribeFiles(v2Res, goRes, true)

	case "sub:files_missing":
		return subWfDiffCompareSubscribeFiles(v2Res, goRes, false)

	case "sub:popular_movies", "sub:popular_tv_min_sub":
		return subWfDiffComparePopular(v2Res, goRes)

	case "sub:shares_list_all", "sub:shares_list_filtered":
		return subWfDiffCompareShareList(v2Res, goRes, []string{"id", "share_title", "share_user", "name", "type", "year", "tmdbid"})

	case "sub:share_statistics":
		return subWfDiffCompareShareList(v2Res, goRes, []string{"share_user", "share_count", "total_reuse_count"})

	case "sub:follow_list_initial", "sub:follow_list_after_add", "sub:follow_list_after_delete":
		return compareExactJSON(v2Res, goRes)

	case "sub:update_missing", "sub:update_forbidden_other_user",
		"sub:status_invalid", "sub:status_missing",
		"sub:reset_missing", "sub:refresh_non_superuser", "sub:check_non_superuser",
		"sub:search_by_id_missing", "sub:share_create_missing",
		"sub:seerr_unsupported_type", "sub:seerr_missing_params":
		return subWfDiffCompareResponseEnvelope(v2Res, goRes, true)

	default:
		return subWfDiffCompareResponseEnvelope(v2Res, goRes, false)
	}
}

func subWfDiffCompareActiveSubscribesDB(v2Subs, goSubs []subWfDiffDBSubscribe) (bool, string) {
	if len(v2Subs) != len(goSubs) {
		return false, fmt.Sprintf("active subscribe count: V2=%d vs Go=%d | V2=%+v vs Go=%+v", len(v2Subs), len(goSubs), v2Subs, goSubs)
	}
	keyOf := func(s subWfDiffDBSubscribe) string {
		sn := 0
		if s.Season != nil {
			sn = *s.Season
		}
		return fmt.Sprintf("%s|%s|%s|%d", s.Username, s.Name, s.Type, sn)
	}
	v2Map := map[string]subWfDiffDBSubscribe{}
	for _, s := range v2Subs {
		v2Map[keyOf(s)] = s
	}
	goMap := map[string]subWfDiffDBSubscribe{}
	for _, s := range goSubs {
		goMap[keyOf(s)] = s
	}
	var diffs []string
	for k, vs := range v2Map {
		gs, ok := goMap[k]
		if !ok {
			diffs = append(diffs, "missing in Go: "+k)
			continue
		}
		if vs.MediaSource != gs.MediaSource || vs.MediaID != gs.MediaID {
			diffs = append(diffs, fmt.Sprintf("%s identity: V2=(%s:%s) vs Go=(%s:%s)", k, vs.MediaSource, vs.MediaID, gs.MediaSource, gs.MediaID))
		}
		if vs.TotalEpisode != gs.TotalEpisode {
			diffs = append(diffs, fmt.Sprintf("%s total_episode: V2=%d vs Go=%d", k, vs.TotalEpisode, gs.TotalEpisode))
		}
		if vs.LackEpisode != gs.LackEpisode {
			diffs = append(diffs, fmt.Sprintf("%s lack_episode: V2=%d vs Go=%d", k, vs.LackEpisode, gs.LackEpisode))
		}
		if vs.ManualTotalEpisode != gs.ManualTotalEpisode {
			diffs = append(diffs, fmt.Sprintf("%s manual_total_episode: V2=%d vs Go=%d", k, vs.ManualTotalEpisode, gs.ManualTotalEpisode))
		}
		// Reset sets state="R" on both; newly created Seerr/create may be N in V2/Go.
		if vs.Name == "权力的游戏" && vs.State != gs.State {
			diffs = append(diffs, fmt.Sprintf("%s state: V2=%q vs Go=%q", k, vs.State, gs.State))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("%d active subscribes matched in DB", len(goSubs))
	}
	sort.Strings(diffs)
	return false, strings.Join(diffs, "; ")
}

func subWfDiffCompareHistoriesDB(v2Hist, goHist []subWfDiffDBHistory) (bool, string) {
	if len(v2Hist) != len(goHist) {
		return false, fmt.Sprintf("history count: V2=%d vs Go=%d", len(v2Hist), len(goHist))
	}
	toSet := func(list []subWfDiffDBHistory) []string {
		out := make([]string, 0, len(list))
		for _, h := range list {
			out = append(out, fmt.Sprintf("%s|%s|%s", h.Username, h.Name, h.Type))
		}
		sort.Strings(out)
		return out
	}
	v2Set := toSet(v2Hist)
	goSet := toSet(goHist)
	if !reflect.DeepEqual(v2Set, goSet) {
		return false, fmt.Sprintf("histories mismatch: V2=%v vs Go=%v", v2Set, goSet)
	}
	return true, fmt.Sprintf("%d histories matched in DB", len(goHist))
}

func subWfDiffCompareStringSlices(label string, v2List, goList []string) (bool, string) {
	if v2List == nil {
		v2List = []string{}
	}
	if goList == nil {
		goList = []string{}
	}
	if !reflect.DeepEqual(v2List, goList) {
		return false, fmt.Sprintf("%s: V2=%v vs Go=%v", label, v2List, goList)
	}
	return true, fmt.Sprintf("%s=%v matched", label, goList)
}

func subWfDiffCompareSubscribeScheduler(v2Runs, goRuns []subWfDiffSchedulerRun) (bool, string) {
	hasJob := func(runs []subWfDiffSchedulerRun, id string) bool {
		for _, r := range runs {
			if r.JobID == id {
				return true
			}
		}
		return false
	}
	var diffs []string
	for _, jobID := range []string{"subscribe_refresh", "subscribe_tmdb", "subscribe_search"} {
		v2Has := hasJob(v2Runs, jobID)
		goHas := hasJob(goRuns, jobID)
		if v2Has != goHas {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%v vs Go=%v", jobID, v2Has, goHas))
		}
	}
	if len(diffs) == 0 {
		return true, "scheduler jobs [subscribe_refresh, subscribe_tmdb, subscribe_search] matched"
	}
	return false, fmt.Sprintf("%s | V2=%+v vs Go=%+v", strings.Join(diffs, "; "), v2Runs, goRuns)
}

func subWfDiffCompareMPHits(v2Hits, goHits []string) (bool, string) {
	v2Sorted := append([]string(nil), v2Hits...)
	goSorted := append([]string(nil), goHits...)
	sort.Strings(v2Sorted)
	sort.Strings(goSorted)
	if !reflect.DeepEqual(v2Sorted, goSorted) {
		return false, fmt.Sprintf("MP server hits mismatch: V2=%v vs Go=%v", v2Sorted, goSorted)
	}
	return true, fmt.Sprintf("%d MP server calls matched", len(goSorted))
}

func evaluateAPIWorkflowDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_workflow"}
	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for Workflow API differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	fakeMP := newSubWfDiffFakeMPServer()
	defer fakeMP.Close()

	input := subWfDiffWorkflowInput(fakeMP.URL())

	fakeMP.ResetHits()
	v2Out, _, err := subWfDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	v2MPHits := fakeMP.Hits()

	fakeMP.ResetHits()
	goOut, err := subWfDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go Workflow API differential: %w", err)
	}
	goMPHits := fakeMP.Hits()

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_workflow", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := subWfDiffCompareWorkflowCase(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	okWfDB, detWfDB := subWfDiffCompareWorkflowsDB(v2Out.State.Workflows, goOut.State.Workflows)
	record("db:workflows_state", okWfDB, detWfDB)
	okWfMP, detWfMP := subWfDiffCompareMPHits(v2MPHits, goMPHits)
	record("side_effect:mp_server_hits", okWfMP, detWfMP)

	return stats, nil
}

func subWfDiffCompareWorkflowCase(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "wf:list_denied_non_manage":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		return true, fmt.Sprintf("status=%d permission denied matched", goRes.StatusCode)

	case "wf:list_initial_manager", "wf:list_after_creates":
		return subWfDiffCompareWorkflowList(v2Res, goRes)

	case "wf:event_types":
		return compareWorkflowEventTypes(v2Res, goRes)

	case "wf:actions":
		return compareWorkflowActions(v2Res, goRes)

	case "wf:plugin_actions_empty", "wf:plugin_actions_filtered":
		return compareExactJSON(v2Res, goRes)

	case "wf:get_dag_by_id", "wf:get_dag_after_run":
		if v2Res.StatusCode != goRes.StatusCode {
			return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
		}
		v2Obj, v2OK := v2Res.JSON.(map[string]any)
		goObj, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			return false, fmt.Sprintf("object_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
		}
		if diffs := subWfDiffCompareWorkflowObj(v2Obj, goObj); len(diffs) > 0 {
			return false, strings.Join(diffs, "; ")
		}
		return true, fmt.Sprintf("status=%d workflow detail matched (state=%v run_count=%v)", goRes.StatusCode, goObj["state"], goObj["run_count"])

	case "wf:shares_list":
		return subWfDiffCompareShareList(v2Res, goRes, []string{"id", "share_title", "share_user", "name", "trigger_type", "timer"})

	default:
		return subWfDiffCompareResponseEnvelope(v2Res, goRes, true)
	}
}

func subWfDiffCompareWorkflowsDB(v2Wfs, goWfs []subWfDiffDBWorkflow) (bool, string) {
	if len(v2Wfs) != len(goWfs) {
		return false, fmt.Sprintf("workflow count: V2=%d vs Go=%d | V2=%+v vs Go=%+v", len(v2Wfs), len(goWfs), v2Wfs, goWfs)
	}
	v2Map := map[string]subWfDiffDBWorkflow{}
	for _, w := range v2Wfs {
		v2Map[w.Name] = w
	}
	goMap := map[string]subWfDiffDBWorkflow{}
	for _, w := range goWfs {
		goMap[w.Name] = w
	}
	var diffs []string
	for name, vw := range v2Map {
		gw, ok := goMap[name]
		if !ok {
			diffs = append(diffs, "missing in Go: "+name)
			continue
		}
		if vw.Description != gw.Description {
			diffs = append(diffs, fmt.Sprintf("%s.description: V2=%q vs Go=%q", name, vw.Description, gw.Description))
		}
		if vw.Timer != gw.Timer {
			diffs = append(diffs, fmt.Sprintf("%s.timer: V2=%q vs Go=%q", name, vw.Timer, gw.Timer))
		}
		if vw.TriggerType != gw.TriggerType {
			diffs = append(diffs, fmt.Sprintf("%s.trigger_type: V2=%q vs Go=%q", name, vw.TriggerType, gw.TriggerType))
		}
		if vw.State != gw.State {
			diffs = append(diffs, fmt.Sprintf("%s.state: V2=%q vs Go=%q", name, vw.State, gw.State))
		}
		if vw.RunCount != gw.RunCount {
			diffs = append(diffs, fmt.Sprintf("%s.run_count: V2=%d vs Go=%d", name, vw.RunCount, gw.RunCount))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("%d workflows matched in DB", len(goWfs))
	}
	sort.Strings(diffs)
	return false, strings.Join(diffs, "; ")
}
