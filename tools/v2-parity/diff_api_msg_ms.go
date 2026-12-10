package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/emby"
	"github.com/moviepilot-go/moviepilot-go/internal/notification"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationhistory"
)

const (
	msgMsDiffAPIToken       = "parity-msg-ms-api-token-2026"
	msgMsDiffEmbyAPIKey     = "parity-emby-api-key-2026"
	msgMsDiffEmbyServerName = "HomeEmby"
	msgMsDiffEmbyServerID   = "emby-srv-01"
	msgMsDiffEmbyUserID     = "emby-user-admin"
	msgMsDiffTGSource       = "HomeTG"
	msgMsDiffVAPIDSubject   = "mailto:parity@moviepilot.local"
)

type msgMsDiffSeedMessage struct {
	Channel string         `json:"channel"`
	Source  *string        `json:"source"`
	MType   *string        `json:"mtype"`
	Title   *string        `json:"title"`
	Text    *string        `json:"text"`
	Image   *string        `json:"image"`
	Link    *string        `json:"link"`
	UserID  *string        `json:"userid"`
	RegTime string         `json:"reg_time"`
	Action  int            `json:"action"`
	Note    map[string]any `json:"note"`
}

type msgMsDiffSeedMSItem struct {
	Server        string        `json:"server"`
	Library       string        `json:"library"`
	ItemID        string        `json:"item_id"`
	ItemType      string        `json:"item_type"`
	Title         string        `json:"title"`
	OriginalTitle string        `json:"original_title"`
	Year          string        `json:"year"`
	TMDBID        int64         `json:"tmdbid"`
	Path          string        `json:"path"`
	SeasonInfo    map[int][]int `json:"seasoninfo"`
}

type msgMsDiffProbeInput struct {
	Module                 string                 `json:"module"`
	APIToken               string                 `json:"api_token"`
	EmbyHost               string                 `json:"emby_host,omitempty"`
	JellyfinHost           string                 `json:"jellyfin_host,omitempty"`
	PlexHost               string                 `json:"plex_host,omitempty"`
	TelegramSource         string                 `json:"telegram_source,omitempty"`
	WebPushVAPIDPrivateKey string                 `json:"webpush_vapid_private_key,omitempty"`
	WebPushVAPIDSubject    string                 `json:"webpush_vapid_subject,omitempty"`
	SeedSettings           map[string]any         `json:"seed_settings,omitempty"`
	SeedMessages           []msgMsDiffSeedMessage `json:"seed_messages,omitempty"`
	SeedMediaServerItems   []msgMsDiffSeedMSItem  `json:"seed_mediaserver_items,omitempty"`
	InspectSettings        []string               `json:"inspect_settings,omitempty"`
	Requests               []APIProbeRequest      `json:"requests"`
}

type msgMsDiffWebhookEventSnap struct {
	Channel    string `json:"channel"`
	Event      string `json:"event"`
	ItemName   string `json:"item_name"`
	ItemType   string `json:"item_type"`
	UserName   string `json:"user_name"`
	ServerName string `json:"server_name"`
}

type msgMsDiffIncomingMsgSnap struct {
	Channel  string `json:"channel"`
	Source   string `json:"source"`
	UserID   string `json:"userid"`
	Username string `json:"username"`
	Text     string `json:"text"`
}

type msgMsDiffStateSnapshot struct {
	Settings         map[string]any              `json:"settings"`
	WebPushEndpoints []string                    `json:"webpush_endpoints"`
	Messages         []map[string]any            `json:"messages"`
	WebhookEvents    []msgMsDiffWebhookEventSnap `json:"webhook_events"`
	IncomingMessages []msgMsDiffIncomingMsgSnap  `json:"incoming_messages"`
}

type msgMsDiffProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
	State         msgMsDiffStateSnapshot      `json:"state"`
}

// ============================================================================
// Shared Local Fake Emby / Jellyfin HTTP Server
// ============================================================================

type msgMsDiffFakeEmbyServer struct {
	server *httptest.Server
	mu     sync.Mutex
	hits   int
}

func newMsgMsDiffFakeEmbyServer() *msgMsDiffFakeEmbyServer {
	f := &msgMsDiffFakeEmbyServer{}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *msgMsDiffFakeEmbyServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *msgMsDiffFakeEmbyServer) URL() string {
	return f.server.URL
}

func (f *msgMsDiffFakeEmbyServer) ResetHits() {
	f.mu.Lock()
	f.hits = 0
	f.mu.Unlock()
}

func (f *msgMsDiffFakeEmbyServer) Hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

func (f *msgMsDiffFakeEmbyServer) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits++
	f.mu.Unlock()

	p := strings.TrimPrefix(r.URL.Path, "/emby")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json")

	switch {
	case p == "/System/Info":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":                     msgMsDiffEmbyServerID,
			"ServerName":             msgMsDiffEmbyServerName,
			"Version":                "4.8.10",
			"ProductName":            "Emby Server",
			"StartupWizardCompleted": true,
		})
		return

	case p == "/Users":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Id":     msgMsDiffEmbyUserID,
				"Name":   "admin",
				"Policy": map[string]any{"IsAdministrator": true},
			},
		})
		return

	case p == "/Library/SelectableMediaFolders":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"Id": "lib-movies", "Name": "Movies", "SubFolders": []map[string]any{{"Path": "/media/movies"}}},
			{"Id": "lib-tv", "Name": "TV Shows", "SubFolders": []map[string]any{{"Path": "/media/tv"}}},
			{"Id": "lib-hidden", "Name": "Private", "SubFolders": []map[string]any{{"Path": "/media/private"}}},
		})
		return

	case p == "/Library/VirtualFolders":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"Name": "Movies", "CollectionType": "movies", "Locations": []string{"/media/movies"}, "ItemId": "lib-movies"},
			{"Name": "TV Shows", "CollectionType": "tvshows", "Locations": []string{"/media/tv"}, "ItemId": "lib-tv"},
			{"Name": "Private", "CollectionType": "movies", "Locations": []string{"/media/private"}, "ItemId": "lib-hidden"},
		})
		return

	case p == "/Library/VirtualFolders/Query":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{"ItemId": "lib-movies", "Name": "Movies", "LibraryOptions": map[string]any{"PathInfos": []map[string]any{{"Path": "/media/movies"}}}},
				{"ItemId": "lib-tv", "Name": "TV Shows", "LibraryOptions": map[string]any{"PathInfos": []map[string]any{{"Path": "/media/tv"}}}},
				{"ItemId": "lib-hidden", "Name": "Private", "LibraryOptions": map[string]any{"PathInfos": []map[string]any{{"Path": "/media/private"}}}},
			},
		})
		return

	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Views"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{"Id": "lib-movies", "Name": "Movies", "CollectionType": "movies", "Path": "/media/movies", "ServerId": msgMsDiffEmbyServerID},
				{"Id": "lib-tv", "Name": "TV Shows", "CollectionType": "tvshows", "Path": "/media/tv", "ServerId": msgMsDiffEmbyServerID},
				{"Id": "lib-hidden", "Name": "Private", "CollectionType": "movies", "Path": "/media/private", "ServerId": msgMsDiffEmbyServerID},
			},
		})
		return

	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Items/Latest"):
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Id":                "emby-movie-1",
				"Name":              "Dune",
				"Type":              "Movie",
				"Path":              "/media/movies/Dune (2021)/Dune.mkv",
				"ServerId":          msgMsDiffEmbyServerID,
				"ProductionYear":    2021,
				"BackdropImageTags": []string{"bd-dune"},
			},
			{
				"Id":                "emby-series-1",
				"Name":              "Andor",
				"Type":              "Series",
				"Path":              "/media/tv/Andor (2022)",
				"ServerId":          msgMsDiffEmbyServerID,
				"ProductionYear":    2022,
				"BackdropImageTags": []string{"bd-andor"},
			},
			{
				"Id":                "emby-hidden-1",
				"Name":              "Hidden Film",
				"Type":              "Movie",
				"Path":              "/media/private/Hidden.mkv",
				"ServerId":          msgMsDiffEmbyServerID,
				"ProductionYear":    2020,
				"BackdropImageTags": []string{},
			},
		})
		return

	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Items/Resume"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{
					"Id":                "emby-movie-1",
					"Name":              "Dune",
					"Type":              "Movie",
					"Path":              "/media/movies/Dune (2021)/Dune.mkv",
					"ServerId":          msgMsDiffEmbyServerID,
					"ProductionYear":    2021,
					"BackdropImageTags": []string{"bd-dune"},
					"UserData":          map[string]any{"PlayedPercentage": 42.5, "Played": false},
				},
				{
					"Id":                    "emby-ep-101",
					"Name":                  "Kassa",
					"Type":                  "Episode",
					"Path":                  "/media/tv/Andor (2022)/Season 1/S01E01.mkv",
					"ServerId":              msgMsDiffEmbyServerID,
					"SeriesId":              "emby-series-1",
					"SeriesName":            "Andor",
					"SeriesPrimaryImageTag": "tag-andor",
					"ParentIndexNumber":     1,
					"IndexNumber":           1,
					"UserData":              map[string]any{"PlayedPercentage": 65.0, "Played": false},
				},
			},
		})
		return

	case strings.HasPrefix(p, "/Users/") && strings.HasSuffix(p, "/Items"):
		parentID := q.Get("ParentId")
		counts := map[string]int{"lib-movies": 2, "lib-tv": 1, "lib-hidden": 1}
		total := counts[parentID]
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            []any{},
			"TotalRecordCount": total,
			"StartIndex":       0,
		})
		return

	case strings.HasPrefix(p, "/Users/") && strings.Contains(p, "/Items/"):
		idx := strings.Index(p, "/Items/")
		itemID := strings.TrimPrefix(p[idx:], "/Items/")
		switch itemID {
		case "emby-movie-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":             "emby-movie-1",
				"Name":           "Dune",
				"OriginalTitle":  "Dune",
				"Type":           "Movie",
				"ServerId":       msgMsDiffEmbyServerID,
				"ProductionYear": 2021,
				"Path":           "/media/movies/Dune (2021)/Dune.mkv",
				"ProviderIds":    map[string]string{"Tmdb": "438631"},
			})
			return
		case "emby-series-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":             "emby-series-1",
				"Name":           "Andor",
				"OriginalTitle":  "Andor",
				"Type":           "Series",
				"ServerId":       msgMsDiffEmbyServerID,
				"ProductionYear": 2022,
				"Path":           "/media/tv/Andor (2022)",
				"ProviderIds":    map[string]string{"Tmdb": "83867"},
			})
			return
		case "nested/item-99", "nested%2Fitem-99":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":             "nested/item-99",
				"Name":           "Nested Clip",
				"Type":           "Movie",
				"ServerId":       msgMsDiffEmbyServerID,
				"ProductionYear": 2024,
				"Path":           "/media/movies/Nested/Clip.mkv",
				"ProviderIds":    map[string]string{"Tmdb": "999999"},
			})
			return
		default:
			http.NotFound(w, r)
			return
		}

	case p == "/Items":
		includeTypes := q.Get("IncludeItemTypes")
		searchTerm := strings.TrimSpace(q.Get("SearchTerm"))
		var items []map[string]any
		if strings.Contains(includeTypes, "Movie") && strings.EqualFold(searchTerm, "Dune") {
			items = append(items, map[string]any{
				"Id":             "emby-movie-1",
				"Name":           "Dune",
				"OriginalTitle":  "Dune",
				"Type":           "Movie",
				"ServerId":       msgMsDiffEmbyServerID,
				"ProductionYear": 2021,
				"Path":           "/media/movies/Dune (2021)/Dune.mkv",
				"ProviderIds":    map[string]string{"Tmdb": "438631"},
			})
		}
		if strings.Contains(includeTypes, "Series") && strings.EqualFold(searchTerm, "Andor") {
			items = append(items, map[string]any{
				"Id":             "emby-series-1",
				"Name":           "Andor",
				"OriginalTitle":  "Andor",
				"Type":           "Series",
				"ServerId":       msgMsDiffEmbyServerID,
				"ProductionYear": 2022,
				"Path":           "/media/tv/Andor (2022)",
				"ProviderIds":    map[string]string{"Tmdb": "83867"},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            items,
			"TotalRecordCount": len(items),
			"StartIndex":       0,
		})
		return

	case strings.HasPrefix(p, "/Shows/") && strings.HasSuffix(p, "/Episodes"):
		seriesID := strings.TrimSuffix(strings.TrimPrefix(p, "/Shows/"), "/Episodes")
		var items []map[string]any
		if seriesID == "emby-series-1" {
			allEps := []map[string]any{
				{"Id": "emby-ep-101", "Name": "Kassa", "Type": "Episode", "SeriesId": "emby-series-1", "ParentIndexNumber": 1, "IndexNumber": 1},
				{"Id": "emby-ep-102", "Name": "That Would Be Me", "Type": "Episode", "SeriesId": "emby-series-1", "ParentIndexNumber": 1, "IndexNumber": 2},
				{"Id": "emby-ep-201", "Name": "One Year Later", "Type": "Episode", "SeriesId": "emby-series-1", "ParentIndexNumber": 2, "IndexNumber": 1},
			}
			seasonFilter := strings.TrimSpace(q.Get("Season"))
			for _, ep := range allEps {
				if seasonFilter != "" && strconv.Itoa(ep["ParentIndexNumber"].(int)) != seasonFilter {
					continue
				}
				items = append(items, ep)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            items,
			"TotalRecordCount": len(items),
			"StartIndex":       0,
		})
		return

	case strings.HasPrefix(p, "/Items/") && strings.HasSuffix(p, "/RemoteImages"):
		_ = json.NewEncoder(w).Encode(map[string]any{"Images": []any{}})
		return

	case strings.HasPrefix(p, "/Items/") && strings.Contains(p, "/Images/"):
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0x89, 0x50, 0x4e, 0x47})
		return

	default:
		http.NotFound(w, r)
	}
}

// ============================================================================
// Shared Local Fake WebPush Push-Service HTTP Server
// ============================================================================

type msgMsDiffFakeWebPushServer struct {
	server     *httptest.Server
	mu         sync.Mutex
	activeHits int
	goneHits   int
}

func newMsgMsDiffFakeWebPushServer() *msgMsDiffFakeWebPushServer {
	f := &msgMsDiffFakeWebPushServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		switch r.URL.Path {
		case "/push/active":
			f.activeHits++
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			return
		case "/push/gone":
			f.goneHits++
			f.mu.Unlock()
			w.WriteHeader(http.StatusGone)
			return
		default:
			f.mu.Unlock()
			http.NotFound(w, r)
		}
	}))
	return f
}

func (f *msgMsDiffFakeWebPushServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *msgMsDiffFakeWebPushServer) URL() string {
	return f.server.URL
}

func (f *msgMsDiffFakeWebPushServer) Reset() {
	f.mu.Lock()
	f.activeHits = 0
	f.goneHits = 0
	f.mu.Unlock()
}

func (f *msgMsDiffFakeWebPushServer) Hits() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeHits, f.goneHits
}

type msgMsDiffWebPushCryptoFixture struct {
	VAPIDPrivateB64 string
	VAPIDPublicB64  string
	ClientP256dhB64 string
	ClientAuthB64   string
}

func msgMsDiffGenerateWebPushCrypto() (msgMsDiffWebPushCryptoFixture, error) {
	vapidKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return msgMsDiffWebPushCryptoFixture{}, err
	}
	vapidPrivBytes := make([]byte, 32)
	vapidKey.D.FillBytes(vapidPrivBytes)
	vapidPubECDH, err := vapidKey.ECDH()
	if err != nil {
		return msgMsDiffWebPushCryptoFixture{}, err
	}

	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return msgMsDiffWebPushCryptoFixture{}, err
	}
	clientPubECDH, err := clientKey.ECDH()
	if err != nil {
		return msgMsDiffWebPushCryptoFixture{}, err
	}
	authSecret := make([]byte, 16)
	if _, err := rand.Read(authSecret); err != nil {
		return msgMsDiffWebPushCryptoFixture{}, err
	}

	return msgMsDiffWebPushCryptoFixture{
		VAPIDPrivateB64: base64.RawURLEncoding.EncodeToString(vapidPrivBytes),
		VAPIDPublicB64:  base64.RawURLEncoding.EncodeToString(vapidPubECDH.PublicKey().Bytes()),
		ClientP256dhB64: base64.RawURLEncoding.EncodeToString(clientPubECDH.PublicKey().Bytes()),
		ClientAuthB64:   base64.RawURLEncoding.EncodeToString(authSecret),
	}, nil
}

// ============================================================================
// Go Isolated SQLite Store for Message / Notification / WebPush / MediaServer
// ============================================================================

type msgMsDiffSQLiteStore struct {
	db     *sql.DB
	mu     sync.Mutex
	tmpDir string
}

func newMsgMsDiffSQLiteStore() (*msgMsDiffSQLiteStore, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-msg-ms-sqlite-*")
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(tmpDir, "msg_ms.db")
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
	CREATE TABLE IF NOT EXISTS messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		channel TEXT NOT NULL DEFAULT '',
		source TEXT,
		mtype TEXT,
		title TEXT,
		text TEXT,
		image TEXT,
		link TEXT,
		userid TEXT,
		reg_time TEXT NOT NULL,
		action INTEGER NOT NULL DEFAULT 1,
		note TEXT NOT NULL DEFAULT '{}'
	);
	CREATE TABLE IF NOT EXISTS webpush_subscriptions (
		endpoint TEXT PRIMARY KEY,
		username TEXT NOT NULL DEFAULT '',
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		user_agent TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE IF NOT EXISTS mediaserver_items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		server TEXT NOT NULL,
		library TEXT,
		item_id TEXT NOT NULL,
		item_type TEXT,
		title TEXT,
		original_title TEXT,
		year TEXT,
		tmdbid INTEGER,
		path TEXT,
		seasoninfo TEXT NOT NULL DEFAULT '{}'
	);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	return &msgMsDiffSQLiteStore{db: db, tmpDir: tmpDir}, nil
}

func (s *msgMsDiffSQLiteStore) Close() {
	if s.db != nil {
		_ = s.db.Close()
	}
	if s.tmpDir != "" {
		_ = os.RemoveAll(s.tmpDir)
	}
}

func (s *msgMsDiffSQLiteStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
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

func (s *msgMsDiffSQLiteStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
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

func (s *msgMsDiffSQLiteStore) LoadNotificationSettings(ctx context.Context) (json.RawMessage, bool, error) {
	var raw json.RawMessage
	found, err := s.GetSetting(ctx, "Notifications", &raw)
	return raw, found, err
}

func (s *msgMsDiffSQLiteStore) SaveNotificationSettings(ctx context.Context, raw json.RawMessage) error {
	var val any
	if err := json.Unmarshal(raw, &val); err != nil {
		return err
	}
	return s.SetSetting(ctx, "Notifications", val, false)
}

func (s *msgMsDiffSQLiteStore) SeedMessages(items []msgMsDiffSeedMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range items {
		noteBytes, _ := json.Marshal(m.Note)
		if len(noteBytes) == 0 || string(noteBytes) == "null" {
			noteBytes = []byte("{}")
		}
		_, err := s.db.Exec(
			`INSERT INTO messages(channel, source, mtype, title, text, image, link, userid, reg_time, action, note)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.Channel, m.Source, m.MType, m.Title, m.Text, m.Image, m.Link, m.UserID, m.RegTime, m.Action, string(noteBytes),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *msgMsDiffSQLiteStore) SeedMediaServerItems(items []msgMsDiffSeedMSItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range items {
		siBytes, _ := json.Marshal(it.SeasonInfo)
		if len(siBytes) == 0 || string(siBytes) == "null" {
			siBytes = []byte("{}")
		}
		_, err := s.db.Exec(
			`INSERT INTO mediaserver_items(server, library, item_id, item_type, title, original_title, year, tmdbid, path, seasoninfo)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			it.Server, it.Library, it.ItemID, it.ItemType, it.Title, it.OriginalTitle, it.Year, it.TMDBID, it.Path, string(siBytes),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *msgMsDiffSQLiteStore) loadClearBeforeLocked() notificationhistory.ClearBefore {
	var raw string
	if err := s.db.QueryRow(`SELECT value FROM systemconfig WHERE key = 'NotificationClearBefore'`).Scan(&raw); err != nil {
		return notificationhistory.ClearBefore{}
	}
	var cb notificationhistory.ClearBefore
	_ = json.Unmarshal([]byte(raw), &cb)
	return cb
}

func msgMsDiffFormatClearTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	sec := ms / 1000
	if ms <= 10_000_000_000 {
		sec = ms
	}
	return time.Unix(sec, 0).In(time.Local).Format("2006-01-02 15:04:05")
}

func (s *msgMsDiffSQLiteStore) ListNotificationHistory(_ context.Context, page, count int) ([]notificationhistory.Event, error) {
	if err := notificationhistory.ValidatePage(page, count); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cb := s.loadClearBeforeLocked()
	allBefore := msgMsDiffFormatClearTime(cb.All)
	sysBefore := msgMsDiffFormatClearTime(cb.System)
	medBefore := msgMsDiffFormatClearTime(cb.Media)

	where := []string{"action = 1"}
	args := []any{}
	if allBefore != "" {
		where = append(where, "reg_time > ?")
		args = append(args, allBefore)
	}
	if sysBefore != "" {
		where = append(where, "((image IS NOT NULL AND image != '') OR reg_time > ?)")
		args = append(args, sysBefore)
	}
	if medBefore != "" {
		where = append(where, "(image IS NULL OR image = '' OR reg_time > ?)")
		args = append(args, medBefore)
	}
	offset := (page - 1) * count
	args = append(args, count, offset)

	query := `SELECT id, channel, source, mtype, title, text, image, link, userid, reg_time, note
		FROM messages WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY reg_time DESC, id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []notificationhistory.Event
	for rows.Next() {
		var (
			id      int64
			channel string
			source  sql.NullString
			mtype   sql.NullString
			title   sql.NullString
			text    sql.NullString
			image   sql.NullString
			link    sql.NullString
			userid  sql.NullString
			regTime string
			note    string
		)
		if err := rows.Scan(&id, &channel, &source, &mtype, &title, &text, &image, &link, &userid, &regTime, &note); err != nil {
			return nil, err
		}
		pub, parseErr := time.ParseInLocation("2006-01-02 15:04:05", regTime, time.Local)
		if parseErr != nil {
			pub = time.Now()
		}
		events = append(events, notificationhistory.Event{
			ID:          id,
			EventKey:    fmt.Sprintf("msg-%d", id),
			Channel:     channel,
			Source:      msgMsDiffNullStr(source),
			MType:       msgMsDiffNullStr(mtype),
			Title:       msgMsDiffNullStr(title),
			Text:        msgMsDiffNullStr(text),
			Image:       msgMsDiffNullStr(image),
			Link:        msgMsDiffNullStr(link),
			UserID:      msgMsDiffNullStr(userid),
			Note:        json.RawMessage(note),
			PublishedAt: &pub,
			CreatedAt:   pub,
		})
	}
	return events, nil
}

func (s *msgMsDiffSQLiteStore) UpdateNotificationClearBefore(
	_ context.Context,
	scope notificationhistory.Scope,
	beforeMillis int64,
) (notificationhistory.ClearBefore, error) {
	if !scope.Valid() {
		return notificationhistory.ClearBefore{}, notificationhistory.ErrInvalidScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cb := s.loadClearBeforeLocked()
	switch scope {
	case notificationhistory.ScopeAll:
		cb.All = beforeMillis
	case notificationhistory.ScopeSystem:
		cb.System = beforeMillis
	case notificationhistory.ScopeMedia:
		cb.Media = beforeMillis
	}
	raw, _ := json.Marshal(cb)
	_, err := s.db.Exec(
		`INSERT INTO systemconfig(key, value) VALUES('NotificationClearBefore', ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		string(raw),
	)
	return cb, err
}

func (s *msgMsDiffSQLiteStore) ListWebMessages(_ context.Context, page, count int) ([]httpapi.WebMessageItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	offset := (page - 1) * count
	rows, err := s.db.Query(
		`SELECT id, channel, source, mtype, title, text, image, link, userid, reg_time, action, note
		 FROM messages ORDER BY reg_time DESC, id DESC LIMIT ? OFFSET ?`,
		count, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]httpapi.WebMessageItem, 0)
	for rows.Next() {
		var (
			id      int64
			channel string
			source  sql.NullString
			mtype   sql.NullString
			title   sql.NullString
			text    sql.NullString
			image   sql.NullString
			link    sql.NullString
			userid  sql.NullString
			regTime string
			action  int
			note    string
		)
		if err := rows.Scan(&id, &channel, &source, &mtype, &title, &text, &image, &link, &userid, &regTime, &action, &note); err != nil {
			return nil, err
		}
		if strings.TrimSpace(note) == "" {
			note = "{}"
		}
		out = append(out, httpapi.WebMessageItem{
			ID:      id,
			Channel: channel,
			Source:  msgMsDiffNullStr(source),
			MType:   msgMsDiffNullStr(mtype),
			Title:   msgMsDiffNullStr(title),
			Text:    msgMsDiffNullStr(text),
			Image:   msgMsDiffNullStr(image),
			Link:    msgMsDiffNullStr(link),
			UserID:  msgMsDiffNullStr(userid),
			RegTime: regTime,
			Action:  action,
			Note:    json.RawMessage(note),
		})
	}
	return out, nil
}

func (s *msgMsDiffSQLiteStore) RecordIncomingMessage(_ context.Context, msg httpapi.IncomingMessageRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	regTime := time.Now().In(time.Local).Format("2006-01-02 15:04:05")
	userID := msg.Username
	if userID == "" {
		userID = msg.UserID
	}
	_, err := s.db.Exec(
		`INSERT INTO messages(channel, source, mtype, title, text, image, link, userid, reg_time, action, note)
		 VALUES(?, ?, '', NULL, ?, NULL, NULL, ?, ?, ?, '{}')`,
		msg.Channel, msg.Source, msg.Text, userID, regTime, msg.Action,
	)
	return err
}

func (s *msgMsDiffSQLiteStore) UpsertWebPushSubscription(_ context.Context, sub database.WebPushSubscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO webpush_subscriptions(endpoint, username, p256dh, auth, user_agent)
		 VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(endpoint) DO UPDATE SET username=excluded.username, p256dh=excluded.p256dh, auth=excluded.auth, user_agent=excluded.user_agent`,
		sub.Endpoint, sub.Username, sub.P256dh, sub.Auth, sub.UserAgent,
	)
	return err
}

func (s *msgMsDiffSQLiteStore) List(_ context.Context) ([]notification.WebPushSubscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT endpoint, username, p256dh, auth FROM webpush_subscriptions ORDER BY rowid ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []notification.WebPushSubscription
	for rows.Next() {
		var sub notification.WebPushSubscription
		if err := rows.Scan(&sub.Endpoint, &sub.Username, &sub.P256dh, &sub.Auth); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, nil
}

func (s *msgMsDiffSQLiteStore) Remove(_ context.Context, endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM webpush_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

func (s *msgMsDiffSQLiteStore) FindLocalMediaServerItem(_ context.Context, query httpapi.LocalMediaExistsQuery) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var (
		rows *sql.Rows
		err  error
	)
	if query.TMDBID > 0 {
		if strings.TrimSpace(query.Type) != "" {
			rows, err = s.db.Query(`SELECT item_id, seasoninfo FROM mediaserver_items WHERE tmdbid = ? AND item_type = ?`, query.TMDBID, query.Type)
		} else {
			rows, err = s.db.Query(`SELECT item_id, seasoninfo FROM mediaserver_items WHERE tmdbid = ?`, query.TMDBID)
		}
	} else if strings.TrimSpace(query.Title) != "" {
		where := []string{"(title = ? OR original_title = ?)"}
		args := []any{query.Title, query.Title}
		if strings.TrimSpace(query.Type) != "" {
			where = append(where, "item_type = ?")
			args = append(args, query.Type)
		}
		if strings.TrimSpace(query.Year) != "" {
			where = append(where, "year = ?")
			args = append(args, query.Year)
		}
		rows, err = s.db.Query(`SELECT item_id, seasoninfo FROM mediaserver_items WHERE `+strings.Join(where, " AND "), args...)
	} else {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer rows.Close()

	for rows.Next() {
		var itemID, seasonRaw string
		if err := rows.Scan(&itemID, &seasonRaw); err != nil {
			return "", false, err
		}
		if query.Season != nil {
			var seasonMap map[string][]int
			if err := json.Unmarshal([]byte(seasonRaw), &seasonMap); err != nil || len(seasonMap) == 0 {
				continue
			}
			if _, ok := seasonMap[strconv.Itoa(*query.Season)]; !ok {
				continue
			}
		}
		return itemID, true, nil
	}
	return "", false, nil
}

func msgMsDiffNullStr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

// ============================================================================
// Go WebPush Dispatcher combining real notification.WebPushSender + SQLite store
// ============================================================================

type msgMsDiffWebPushRuntime struct {
	store  *msgMsDiffSQLiteStore
	sender *notification.WebPushSender
}

func (w *msgMsDiffWebPushRuntime) UpsertWebPushSubscription(ctx context.Context, sub database.WebPushSubscription) error {
	return w.store.UpsertWebPushSubscription(ctx, sub)
}

func (w *msgMsDiffWebPushRuntime) SendWebPush(ctx context.Context, title, body, link string) error {
	return w.sender.Send(ctx, notification.Message{
		Channel:     notification.ChannelWebPush,
		Type:        notification.TypeManual,
		ContentType: notification.ContentManualProcessing,
		Title:       title,
		Text:        body,
		Link:        link,
	})
}

// ============================================================================
// Go MediaServer Runtime backed by REAL emby.Client -> shared fake Emby server
// ============================================================================

type msgMsDiffMediaServerRuntime struct {
	serverName    string
	serverType    string
	syncLibraries []string
	client        *emby.Client
}

func newMsgMsDiffMediaServerRuntime(embyHost string, syncLibs []string) (*msgMsDiffMediaServerRuntime, error) {
	cl, err := emby.NewClient(emby.Config{
		ServerType:    "emby",
		BaseURL:       embyHost,
		PlayHost:      embyHost,
		Token:         msgMsDiffEmbyAPIKey,
		Authorization: `Emby Client="MoviePilot-Go", Device="Parity", DeviceId="parity-1", Version="0.1"`,
		Timeout:       5 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return &msgMsDiffMediaServerRuntime{
		serverName:    msgMsDiffEmbyServerName,
		serverType:    "emby",
		syncLibraries: syncLibs,
		client:        cl,
	}, nil
}

func (r *msgMsDiffMediaServerRuntime) ListMediaServerClients(_ context.Context) []httpapi.MediaServerClient {
	return []httpapi.MediaServerClient{{Name: r.serverName, Type: r.serverType}}
}

func (r *msgMsDiffMediaServerRuntime) resolveUserAndServer(ctx context.Context) (string, string, error) {
	users, err := r.client.ListUsers(ctx)
	if err != nil {
		return "", "", err
	}
	userID := emby.ResolveUserID(users, "admin", "admin")
	if userID == "" {
		return "", "", errors.New("no emby user")
	}
	info, err := r.client.SystemInfo(ctx)
	if err != nil {
		return "", "", err
	}
	return userID, info.ID, nil
}

func (r *msgMsDiffMediaServerRuntime) PlayMediaServerItem(ctx context.Context, itemID string) (httpapi.MediaServerPlayback, bool, error) {
	userID, serverID, err := r.resolveUserAndServer(ctx)
	if err != nil {
		return httpapi.MediaServerPlayback{}, false, err
	}
	item, found, err := r.client.GetItemInfo(ctx, userID, itemID)
	if err != nil || !found {
		return httpapi.MediaServerPlayback{}, false, err
	}
	sid := strings.TrimSpace(item.ServerID)
	if sid == "" {
		sid = serverID
	}
	playURL, err := r.client.PlayURLWithServer(itemID, sid)
	if err != nil {
		return httpapi.MediaServerPlayback{}, false, err
	}
	outID := strings.TrimSpace(item.ID)
	if outID == "" {
		outID = itemID
	}
	return httpapi.MediaServerPlayback{
		URL:        playURL,
		ItemID:     outID,
		ServerID:   sid,
		ServerType: r.serverType,
	}, true, nil
}

func (r *msgMsDiffMediaServerRuntime) ListMediaServerLibraries(ctx context.Context, server string, hidden bool) ([]httpapi.MediaServerLibrary, error) {
	if !strings.EqualFold(strings.TrimSpace(server), r.serverName) {
		return nil, errors.New("media server not found")
	}
	userID, serverID, err := r.resolveUserAndServer(ctx)
	if err != nil {
		return nil, err
	}
	views, err := r.client.ListUserViews(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]httpapi.MediaServerLibrary, 0, len(views))
	for _, v := range views {
		if hidden && len(r.syncLibraries) > 0 && !slices.Contains(r.syncLibraries, "all") && !slices.Contains(r.syncLibraries, v.ID) {
			continue
		}
		libType := "未知"
		switch v.CollectionType {
		case "movies":
			libType = "电影"
		case "tvshows":
			libType = "电视剧"
		}
		sid := strings.TrimSpace(v.ServerID)
		if sid == "" {
			sid = serverID
		}
		var itemCountPtr *int
		if page, cntErr := r.client.ListUserItems(ctx, emby.UserItemsOptions{UserID: userID, ParentID: v.ID, Limit: 1}); cntErr == nil {
			cnt := page.TotalRecordCount
			itemCountPtr = &cnt
		}
		out = append(out, httpapi.MediaServerLibrary{
			ID:         v.ID,
			ItemID:     v.ID,
			ServerID:   sid,
			Server:     r.serverType,
			Name:       v.Name,
			Type:       libType,
			ServerType: r.serverType,
			ItemCount:  itemCountPtr,
			Image:      r.client.PrimaryImageURL(v.ID),
			Link:       r.client.LibraryURL(v.ID, sid),
		})
	}
	return out, nil
}

func (r *msgMsDiffMediaServerRuntime) allowedFolders(ctx context.Context) []string {
	if len(r.syncLibraries) == 0 || slices.Contains(r.syncLibraries, "all") {
		return nil
	}
	libs, err := r.client.ListLibraries(ctx)
	if err != nil {
		return nil
	}
	var folders []string
	for _, lib := range libs {
		if slices.Contains(r.syncLibraries, lib.ItemID) {
			folders = append(folders, lib.Locations...)
		}
	}
	return folders
}

func msgMsDiffPathAllowed(itemPath string, folders []string) bool {
	if len(folders) == 0 || strings.TrimSpace(itemPath) == "" {
		return true
	}
	for _, f := range folders {
		if strings.HasPrefix(itemPath, f) {
			return true
		}
	}
	return false
}

func (r *msgMsDiffMediaServerRuntime) ListMediaServerLatest(ctx context.Context, server string, count int) ([]httpapi.MediaServerPlayItem, error) {
	if !strings.EqualFold(strings.TrimSpace(server), r.serverName) {
		return nil, errors.New("media server not found")
	}
	userID, serverID, err := r.resolveUserAndServer(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := r.client.ListLatestItems(ctx, userID, 100)
	if err != nil {
		return nil, err
	}
	folders := r.allowedFolders(ctx)
	out := make([]httpapi.MediaServerPlayItem, 0, count)
	for _, item := range raw {
		if len(out) >= count {
			break
		}
		if item.Type != "Movie" && item.Type != "Series" {
			continue
		}
		if !msgMsDiffPathAllowed(item.Path, folders) {
			continue
		}
		mtype := "电影"
		if item.Type == "Series" {
			mtype = "电视剧"
		}
		sid := strings.TrimSpace(item.ServerID)
		if sid == "" {
			sid = serverID
		}
		link, _ := r.client.PlayURLWithServer(item.ID, sid)
		subtitle := ""
		if item.ProductionYear > 0 {
			subtitle = strconv.Itoa(item.ProductionYear)
		}
		out = append(out, httpapi.MediaServerPlayItem{
			ID:                item.ID,
			ItemID:            item.ID,
			ServerID:          sid,
			Title:             item.Name,
			Subtitle:          subtitle,
			Type:              mtype,
			Image:             r.client.PrimaryImageURL(item.ID),
			Link:              link,
			BackdropImageTags: append([]string(nil), item.BackdropImageTags...),
			ServerType:        r.serverType,
		})
	}
	return out, nil
}

func (r *msgMsDiffMediaServerRuntime) ListMediaServerPlaying(ctx context.Context, server string, count int) ([]httpapi.MediaServerPlayItem, error) {
	if !strings.EqualFold(strings.TrimSpace(server), r.serverName) {
		return nil, errors.New("media server not found")
	}
	userID, serverID, err := r.resolveUserAndServer(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := r.client.ListResumeItems(ctx, userID, 100)
	if err != nil {
		return nil, err
	}
	folders := r.allowedFolders(ctx)
	out := make([]httpapi.MediaServerPlayItem, 0, count)
	for _, item := range raw {
		if len(out) >= count {
			break
		}
		if item.Type != "Movie" && item.Type != "Episode" {
			continue
		}
		if !msgMsDiffPathAllowed(item.Path, folders) {
			continue
		}
		sid := strings.TrimSpace(item.ServerID)
		if sid == "" {
			sid = serverID
		}
		link, _ := r.client.PlayURLWithServer(item.ID, sid)
		var mtype, title, subtitle, image string
		if item.Type == "Movie" {
			mtype = "电影"
			title = item.Name
			if item.ProductionYear > 0 {
				subtitle = strconv.Itoa(item.ProductionYear)
			}
			if len(item.BackdropImageTags) > 0 {
				image = r.client.BackdropImageURL(item.ID, item.BackdropImageTags[0])
			} else {
				image = r.client.PrimaryImageURL(item.ID)
			}
		} else {
			mtype = "电视剧"
			title = item.SeriesName
			if item.ParentIndexNumber != nil && item.IndexNumber != nil {
				subtitle = fmt.Sprintf("S%d:%d - %s", *item.ParentIndexNumber, *item.IndexNumber, item.Name)
			} else {
				subtitle = item.Name
			}
			if item.SeriesID != "" && item.SeriesPrimaryImageTag != "" {
				image = r.client.BackdropImageURL(item.SeriesID, item.SeriesPrimaryImageTag)
			}
			if image == "" {
				image = r.client.PrimaryImageURL(item.SeriesID)
			}
		}
		var pct *float64
		if item.UserData.PlayedPercentage != nil {
			v := *item.UserData.PlayedPercentage
			pct = &v
		}
		out = append(out, httpapi.MediaServerPlayItem{
			ID:         item.ID,
			ItemID:     item.ID,
			ServerID:   sid,
			Title:      title,
			Subtitle:   subtitle,
			Type:       mtype,
			Image:      image,
			Link:       link,
			Percent:    pct,
			ServerType: r.serverType,
		})
	}
	return out, nil
}

func (r *msgMsDiffMediaServerRuntime) ExistingEpisodes(ctx context.Context, input httpapi.RemoteMediaInfo) (map[int][]int, error) {
	if strings.TrimSpace(input.Title) == "" {
		return map[int][]int{}, nil
	}
	seriesResp, err := r.client.SearchSeries(ctx, emby.SearchSeriesOptions{SearchTerm: input.Title, Limit: 10})
	if err != nil {
		return nil, err
	}
	var seriesID string
	for _, item := range seriesResp.Items {
		if item.Name == input.Title && (input.Year == "" || strconv.Itoa(item.ProductionYear) == input.Year) {
			if input.TMDBID > 0 {
				if tmdbStr := item.ProviderIDs["Tmdb"]; tmdbStr != "" && tmdbStr != strconv.FormatInt(input.TMDBID, 10) {
					continue
				}
			}
			seriesID = item.ID
			break
		}
	}
	if seriesID == "" {
		return map[int][]int{}, nil
	}
	epResp, err := r.client.ListEpisodes(ctx, emby.ListEpisodesOptions{SeriesID: seriesID, Limit: 200})
	if err != nil {
		return nil, err
	}
	found := make(map[int][]int)
	for _, ep := range epResp.Items {
		if ep.ParentIndexNumber == nil || ep.IndexNumber == nil {
			continue
		}
		s := *ep.ParentIndexNumber
		e := *ep.IndexNumber
		if !slices.Contains(found[s], e) {
			found[s] = append(found[s], e)
		}
	}
	for s := range found {
		slices.Sort(found[s])
	}
	return found, nil
}

func (r *msgMsDiffMediaServerRuntime) MissingEpisodes(ctx context.Context, input httpapi.RemoteMediaInfo) ([]map[string]any, error) {
	if input.Type == "电影" || strings.EqualFold(input.Type, "movie") {
		moviesResp, err := r.client.SearchMovies(ctx, emby.SearchMoviesOptions{SearchTerm: input.Title, Limit: 10})
		if err != nil {
			return nil, err
		}
		for _, item := range moviesResp.Items {
			if item.Name == input.Title && (input.Year == "" || strconv.Itoa(item.ProductionYear) == input.Year) {
				if input.TMDBID == 0 || item.ProviderIDs["Tmdb"] == strconv.FormatInt(input.TMDBID, 10) {
					return []map[string]any{}, nil
				}
			}
		}
		return []map[string]any{
			{
				"season":                    nil,
				"episodes":                  []int{},
				"total_episode":             0,
				"start_episode":             0,
				"require_complete_coverage": false,
			},
		}, nil
	}

	if len(input.Seasons) == 0 {
		return []map[string]any{}, nil
	}
	existing, err := r.ExistingEpisodes(ctx, input)
	if err != nil {
		return nil, err
	}
	seasonKeys := make([]int, 0, len(input.Seasons))
	for s := range input.Seasons {
		if input.Season != nil && *input.Season != s {
			continue
		}
		seasonKeys = append(seasonKeys, s)
	}
	sort.Ints(seasonKeys)
	out := make([]map[string]any, 0)
	for _, s := range seasonKeys {
		wantEps := input.Seasons[s]
		if len(wantEps) == 0 {
			continue
		}
		have := existing[s]
		var missing []int
		for _, ep := range wantEps {
			if !slices.Contains(have, ep) {
				missing = append(missing, ep)
			}
		}
		if len(missing) == 0 {
			continue
		}
		startEp := slices.Min(missing)
		if len(have) == 0 {
			startEp = slices.Min(wantEps)
			missing = []int{}
		}
		out = append(out, map[string]any{
			"season":                    s,
			"episodes":                  missing,
			"total_episode":             len(wantEps),
			"start_episode":             startEp,
			"require_complete_coverage": false,
		})
	}
	return out, nil
}

// ============================================================================
// Probe Input Builders
// ============================================================================

func msgMsDiffB64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func msgMsDiffStrPtr(s string) *string {
	return &s
}

func msgMsDiffMediaServerInput(embyHost string) msgMsDiffProbeInput {
	authHeaders := map[string]string{"X-API-KEY": msgMsDiffAPIToken}
	jsonHeaders := map[string]string{"X-API-KEY": msgMsDiffAPIToken, "Content-Type": "application/json"}

	return msgMsDiffProbeInput{
		Module:   "mediaserver",
		APIToken: msgMsDiffAPIToken,
		EmbyHost: embyHost,
		SeedSettings: map[string]any{
			"MediaServers": []map[string]any{
				{
					"name":           msgMsDiffEmbyServerName,
					"type":           "emby",
					"enabled":        true,
					"sync_libraries": []string{"lib-movies", "lib-tv"},
					"config": map[string]any{
						"host":      embyHost,
						"play_host": embyHost,
						"apikey":    msgMsDiffEmbyAPIKey,
						"username":  "admin",
					},
				},
				{
					"name":           "DisabledEmby",
					"type":           "emby",
					"enabled":        false,
					"sync_libraries": []string{"all"},
					"config": map[string]any{
						"host":   embyHost,
						"apikey": msgMsDiffEmbyAPIKey,
					},
				},
			},
		},
		SeedMediaServerItems: []msgMsDiffSeedMSItem{
			{
				Server:        "emby",
				Library:       "lib-movies",
				ItemID:        "emby-movie-1",
				ItemType:      "电影",
				Title:         "Dune",
				OriginalTitle: "Dune",
				Year:          "2021",
				TMDBID:        438631,
				Path:          "/media/movies/Dune (2021)/Dune.mkv",
				SeasonInfo:    map[int][]int{},
			},
			{
				Server:        "emby",
				Library:       "lib-tv",
				ItemID:        "emby-series-1",
				ItemType:      "电视剧",
				Title:         "Andor",
				OriginalTitle: "Andor",
				Year:          "2022",
				TMDBID:        83867,
				Path:          "/media/tv/Andor (2022)",
				SeasonInfo:    map[int][]int{1: {1, 2}, 2: {1}},
			},
		},
		Requests: []APIProbeRequest{
			{ID: "mediaserver:clients", Method: http.MethodGet, Path: "/api/v1/mediaserver/clients", Headers: authHeaders},
			{ID: "mediaserver:exists_local_title_hit", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?title=Dune&year=2021&mtype=%E7%94%B5%E5%BD%B1", Headers: authHeaders},
			{ID: "mediaserver:play_found", Method: http.MethodGet, Path: "/api/v1/mediaserver/play/emby-movie-1", Headers: authHeaders},
			{ID: "mediaserver:play_nested_path", Method: http.MethodGet, Path: "/api/v1/mediaserver/play/nested/item-99", Headers: authHeaders},
			{ID: "mediaserver:play_missing", Method: http.MethodGet, Path: "/api/v1/mediaserver/play/nonexistent-item", Headers: authHeaders},
			{ID: "mediaserver:library_all", Method: http.MethodGet, Path: "/api/v1/mediaserver/library?server=HomeEmby&hidden=false", Headers: authHeaders},
			{ID: "mediaserver:library_hidden", Method: http.MethodGet, Path: "/api/v1/mediaserver/library?server=HomeEmby&hidden=true", Headers: authHeaders},
			{ID: "mediaserver:library_missing_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/library", Headers: authHeaders},
			{ID: "mediaserver:library_unknown_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/library?server=NoSuchServer", Headers: authHeaders},
			{ID: "mediaserver:latest_default", Method: http.MethodGet, Path: "/api/v1/mediaserver/latest?server=HomeEmby", Headers: authHeaders},
			{ID: "mediaserver:latest_count_1", Method: http.MethodGet, Path: "/api/v1/mediaserver/latest?server=HomeEmby&count=1", Headers: authHeaders},
			{ID: "mediaserver:latest_missing_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/latest", Headers: authHeaders},
			{ID: "mediaserver:latest_unknown_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/latest?server=NoSuchServer", Headers: authHeaders},
			{ID: "mediaserver:playing_default", Method: http.MethodGet, Path: "/api/v1/mediaserver/playing?server=HomeEmby", Headers: authHeaders},
			{ID: "mediaserver:playing_missing_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/playing", Headers: authHeaders},
			{ID: "mediaserver:playing_unknown_server", Method: http.MethodGet, Path: "/api/v1/mediaserver/playing?server=NoSuchServer", Headers: authHeaders},
			{ID: "mediaserver:exists_local_tmdbid_hit", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?tmdbid=438631&mtype=%E7%94%B5%E5%BD%B1", Headers: authHeaders},
			{ID: "mediaserver:exists_local_title_miss", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?title=UnknownMovie&year=2099&mtype=%E7%94%B5%E5%BD%B1", Headers: authHeaders},
			{ID: "mediaserver:exists_local_tv_season_hit", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?tmdbid=83867&mtype=%E7%94%B5%E8%A7%86%E5%89%A7&season=1", Headers: authHeaders},
			{ID: "mediaserver:exists_local_tv_season_miss", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?tmdbid=83867&mtype=%E7%94%B5%E8%A7%86%E5%89%A7&season=9", Headers: authHeaders},
			{ID: "mediaserver:exists_local_invalid_tmdbid", Method: http.MethodGet, Path: "/api/v1/mediaserver/exists?tmdbid=notanint", Headers: authHeaders},
			{
				ID:         "mediaserver:exists_remote_tv_all_seasons",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/exists_remote",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"Andor","type":"电视剧","year":"2022","tmdb_id":83867}`),
			},
			{
				ID:         "mediaserver:exists_remote_tv_single_season",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/exists_remote",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"Andor","type":"电视剧","year":"2022","tmdb_id":83867,"season":1}`),
			},
			{
				ID:         "mediaserver:exists_remote_missing_show",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/exists_remote",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"NoSuchShow","type":"电视剧","year":"2099","tmdb_id":999999}`),
			},
			{
				ID:         "mediaserver:notexists_movie_exists",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/notexists",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"Dune","type":"电影","year":"2021","tmdb_id":438631}`),
			},
			{
				ID:         "mediaserver:notexists_movie_missing",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/notexists",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"Avatar 9","type":"电影","year":"2099","tmdb_id":777777}`),
			},
			{
				ID:         "mediaserver:notexists_tv_partial_missing",
				Method:     http.MethodPost,
				Path:       "/api/v1/mediaserver/notexists",
				Headers:    jsonHeaders,
				BodyBase64: msgMsDiffB64(`{"title":"Andor","type":"电视剧","year":"2022","tmdb_id":83867,"season":1,"seasons":{"1":[1,2,3,4]}}`),
			},
		},
	}
}

func msgMsDiffMessageWebhookInput(
	embyHost, webPushHost string,
	cryptoFix msgMsDiffWebPushCryptoFixture,
) (msgMsDiffProbeInput, error) {
	authHeaders := map[string]string{"X-API-KEY": msgMsDiffAPIToken}
	jsonHeaders := map[string]string{"X-API-KEY": msgMsDiffAPIToken, "Content-Type": "application/json"}

	// Build Emby form-urlencoded webhook payload (`data=<JSON>`).
	embyWebhookJSON := `{"Event":"playback.start","Server":{"Name":"HomeEmby"},"User":{"Name":"alice"},"Session":{"Client":"Emby Web","DeviceName":"Chrome"},"Item":{"Id":"emby-ep-101","SeriesId":"emby-series-1","Type":"Episode","SeriesName":"Andor","Name":"Kassa","ParentIndexNumber":1,"IndexNumber":1,"ProviderIds":{"Tmdb":"83867"}}}`
	embyForm := url.Values{"data": {embyWebhookJSON}}.Encode()

	// Build Jellyfin JSON webhook payload.
	jfWebhookJSON := `{"NotificationType":"PlaybackStart","ServerName":"HomeJF","Name":"Dune","ItemType":"Movie","NotificationUsername":"bob","ClientName":"Jellyfin Web","DeviceName":"Firefox","ItemId":"emby-movie-1","Year":2021}`

	// Build Plex multipart/form-data webhook payload (`payload=<JSON>`).
	var plexBuf bytes.Buffer
	plexMW := multipart.NewWriter(&plexBuf)
	if err := plexMW.WriteField("payload", `{"event":"media.play","Account":{"title":"carol"},"Server":{"title":"HomePlex"},"Player":{"title":"Apple TV","publicAddress":"127.0.0.1"},"Metadata":{"type":"movie","title":"Oppenheimer","year":2023,"ratingKey":"40294","summary":"Biographical thriller"}}`); err != nil {
		return msgMsDiffProbeInput{}, err
	}
	if err := plexMW.Close(); err != nil {
		return msgMsDiffProbeInput{}, err
	}
	plexContentType := plexMW.FormDataContentType()

	// Build WebPush subscription payloads targeting the shared fake WebPush server.
	subActiveBody, _ := json.Marshal(map[string]any{
		"endpoint": webPushHost + "/push/active",
		"keys": map[string]string{
			"p256dh": cryptoFix.ClientP256dhB64,
			"auth":   cryptoFix.ClientAuthB64,
		},
	})
	subGoneBody, _ := json.Marshal(map[string]any{
		"endpoint": webPushHost + "/push/gone",
		"keys": map[string]string{
			"p256dh": cryptoFix.ClientP256dhB64,
			"auth":   cryptoFix.ClientAuthB64,
		},
	})

	// Seeded NotificationSettings (Telegram + WebPush).
	initialNotifs := []map[string]any{
		{
			"name":    msgMsDiffTGSource,
			"type":    "telegram",
			"enabled": true,
			"switchs": []string{"资源下载", "整理入库", "媒体服务器"},
			"config": map[string]any{
				"TELEGRAM_TOKEN":   "123456:PARITY-TG-TOKEN",
				"TELEGRAM_CHAT_ID": "987654321",
			},
		},
	}
	updatedNotifs := []map[string]any{
		{
			"name":    msgMsDiffTGSource,
			"type":    "telegram",
			"enabled": true,
			"switchs": []string{"资源下载", "整理入库", "订阅"},
			"config": map[string]any{
				"TELEGRAM_TOKEN":   "123456:PARITY-TG-TOKEN",
				"TELEGRAM_CHAT_ID": "987654321",
			},
		},
		{
			"name":    "BrowserPush",
			"type":    "webpush",
			"enabled": true,
			"switchs": []string{"媒体服务器"},
			"config": map[string]any{
				"WEBPUSH_USERNAME": "admin",
			},
		},
	}
	updatedNotifsBytes, _ := json.Marshal(updatedNotifs)

	// Build Telegram webhook payloads (ordinary text + inline callback_query).
	tgUpdateJSON := `{"update_id":1001,"message":{"message_id":42,"from":{"id":987654321,"is_bot":false,"first_name":"Admin","username":"tgadmin"},"chat":{"id":987654321,"type":"private","username":"tgadmin"},"date":1700000000,"text":"/status"}}`
	tgCallbackJSON := `{"update_id":1002,"callback_query":{"id":"cb-1","from":{"id":987654321,"is_bot":false,"username":"tgadmin"},"message":{"message_id":42,"chat":{"id":987654321,"type":"private"}},"data":"subscribe_123"}}`

	return msgMsDiffProbeInput{
		Module:                 "message_webhook",
		APIToken:               msgMsDiffAPIToken,
		EmbyHost:               embyHost,
		JellyfinHost:           embyHost,
		PlexHost:               embyHost,
		TelegramSource:         msgMsDiffTGSource,
		WebPushVAPIDPrivateKey: cryptoFix.VAPIDPrivateB64,
		WebPushVAPIDSubject:    msgMsDiffVAPIDSubject,
		SeedSettings: map[string]any{
			"Notifications": initialNotifs,
			"MediaServers": []map[string]any{
				{
					"name":           msgMsDiffEmbyServerName,
					"type":           "emby",
					"enabled":        true,
					"sync_libraries": []string{"all"},
					"config": map[string]any{
						"host":      embyHost,
						"play_host": embyHost,
						"apikey":    msgMsDiffEmbyAPIKey,
						"username":  "admin",
					},
				},
				{
					"name":           "HomeJF",
					"type":           "jellyfin",
					"enabled":        true,
					"sync_libraries": []string{"all"},
					"config": map[string]any{
						"host":      embyHost,
						"play_host": embyHost,
						"apikey":    msgMsDiffEmbyAPIKey,
						"username":  "admin",
					},
				},
			},
		},
		SeedMessages: []msgMsDiffSeedMessage{
			{
				Channel: "Telegram",
				Source:  msgMsDiffStrPtr(msgMsDiffTGSource),
				MType:   msgMsDiffStrPtr("整理入库"),
				Title:   msgMsDiffStrPtr("Dune 入库成功"),
				Text:    msgMsDiffStrPtr("已整理到 /media/movies/Dune (2021)"),
				Image:   msgMsDiffStrPtr("http://127.0.0.1/poster/dune.jpg"),
				Link:    msgMsDiffStrPtr("http://127.0.0.1/item/emby-movie-1"),
				UserID:  msgMsDiffStrPtr("admin"),
				RegTime: "2026-01-10 10:00:00",
				Action:  1,
				Note:    map[string]any{"tmdb_id": 438631},
			},
			{
				Channel: "Telegram",
				Source:  msgMsDiffStrPtr(msgMsDiffTGSource),
				MType:   msgMsDiffStrPtr("系统"),
				Title:   msgMsDiffStrPtr("系统通知"),
				Text:    msgMsDiffStrPtr("定时任务执行完毕"),
				Image:   nil,
				Link:    nil,
				UserID:  msgMsDiffStrPtr("admin"),
				RegTime: "2026-01-10 09:00:00",
				Action:  1,
				Note:    map[string]any{},
			},
			{
				Channel: "Web",
				Source:  msgMsDiffStrPtr("admin"),
				MType:   msgMsDiffStrPtr(""),
				Title:   nil,
				Text:    msgMsDiffStrPtr("seeded web user message"),
				Image:   nil,
				Link:    nil,
				UserID:  msgMsDiffStrPtr("admin"),
				RegTime: "2026-01-10 08:00:00",
				Action:  0,
				Note:    map[string]any{},
			},
		},
		InspectSettings: []string{"Notifications", "NotificationClearBefore"},
		Requests: []APIProbeRequest{
			// 1. Notification settings
			{ID: "msg_webhook:notif_settings_get_initial", Method: http.MethodGet, Path: "/api/v1/system/setting/Notifications", Headers: authHeaders},
			{ID: "msg_webhook:notif_settings_post_update", Method: http.MethodPost, Path: "/api/v1/system/setting/Notifications", Headers: jsonHeaders, BodyBase64: base64.StdEncoding.EncodeToString(updatedNotifsBytes)},
			{ID: "msg_webhook:notif_settings_get_after_update", Method: http.MethodGet, Path: "/api/v1/system/setting/Notifications", Headers: authHeaders},

			// 2. Notification history list & scoped clear
			{ID: "msg_webhook:notif_history_list_initial", Method: http.MethodGet, Path: "/api/v1/message/notification?page=1&count=20", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_list_paginated", Method: http.MethodGet, Path: "/api/v1/message/notification?page=1&count=1", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_invalid_page", Method: http.MethodGet, Path: "/api/v1/message/notification?page=abc", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_clear_invalid_scope", Method: http.MethodDelete, Path: "/api/v1/message/notification?scope=invalid", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_clear_system", Method: http.MethodDelete, Path: "/api/v1/message/notification?scope=system", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_list_after_clear_system", Method: http.MethodGet, Path: "/api/v1/message/notification?page=1&count=20", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_clear_all", Method: http.MethodDelete, Path: "/api/v1/message/notification?scope=all", Headers: authHeaders},
			{ID: "msg_webhook:notif_history_list_after_clear_all", Method: http.MethodGet, Path: "/api/v1/message/notification?page=1&count=20", Headers: authHeaders},

			// 3. Web messages
			{ID: "msg_webhook:web_list_initial", Method: http.MethodGet, Path: "/api/v1/message/web?page=1&count=20", Headers: authHeaders},
			{ID: "msg_webhook:web_post_json", Method: http.MethodPost, Path: "/api/v1/message/web", Headers: jsonHeaders, BodyBase64: msgMsDiffB64(`{"text":"hello parity web"}`)},
			{ID: "msg_webhook:web_post_query", Method: http.MethodPost, Path: "/api/v1/message/web?text=hello+query", Headers: authHeaders},
			{ID: "msg_webhook:web_list_after_post", Method: http.MethodGet, Path: "/api/v1/message/web?page=1&count=20", Headers: authHeaders},
			{ID: "msg_webhook:web_invalid_page", Method: http.MethodGet, Path: "/api/v1/message/web?page=bad", Headers: authHeaders},

			// 4. WebPush subscribe & send (with 201 active + 410 gone pruning against shared fake HTTP server)
			{ID: "msg_webhook:webpush_subscribe_active", Method: http.MethodPost, Path: "/api/v1/message/webpush/subscribe", Headers: jsonHeaders, BodyBase64: base64.StdEncoding.EncodeToString(subActiveBody)},
			{ID: "msg_webhook:webpush_subscribe_gone", Method: http.MethodPost, Path: "/api/v1/message/webpush/subscribe", Headers: jsonHeaders, BodyBase64: base64.StdEncoding.EncodeToString(subGoneBody)},
			{ID: "msg_webhook:webpush_send", Method: http.MethodPost, Path: "/api/v1/message/webpush/send", Headers: jsonHeaders, BodyBase64: msgMsDiffB64(`{"title":"Parity Push","body":"Test body","url":"/dashboard"}`)},

			// 5. Inbound message callback (/message/) — verify + Telegram webhook
			{ID: "msg_webhook:message_get_verify", Method: http.MethodGet, Path: "/api/v1/message/?token=" + msgMsDiffAPIToken},
			{ID: "msg_webhook:message_get_bad_token", Method: http.MethodGet, Path: "/api/v1/message/?token=wrong-token"},
			{ID: "msg_webhook:message_post_telegram_update", Method: http.MethodPost, Path: "/api/v1/message/?token=" + msgMsDiffAPIToken + "&source=" + msgMsDiffTGSource, Headers: map[string]string{"Content-Type": "application/json"}, BodyBase64: msgMsDiffB64(tgUpdateJSON)},
			{ID: "msg_webhook:message_post_telegram_callback", Method: http.MethodPost, Path: "/api/v1/message/?token=" + msgMsDiffAPIToken + "&source=" + msgMsDiffTGSource, Headers: map[string]string{"Content-Type": "application/json"}, BodyBase64: msgMsDiffB64(tgCallbackJSON)},

			// 6. MediaServer Webhooks (/webhook/) — GET probe, bad token, Emby form data, Jellyfin JSON, Plex multipart, empty body
			{ID: "msg_webhook:webhook_get_probe", Method: http.MethodGet, Path: "/api/v1/webhook/?token=" + msgMsDiffAPIToken},
			{ID: "msg_webhook:webhook_post_bad_token", Method: http.MethodPost, Path: "/api/v1/webhook/?token=wrong-token", Headers: map[string]string{"Content-Type": "application/json"}, BodyBase64: msgMsDiffB64(`{}`)},
			{ID: "msg_webhook:webhook_post_emby_form_data", Method: http.MethodPost, Path: "/api/v1/webhook/?token=" + msgMsDiffAPIToken + "&source=" + msgMsDiffEmbyServerName, Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, BodyBase64: msgMsDiffB64(embyForm)},
			{ID: "msg_webhook:webhook_post_jellyfin_json", Method: http.MethodPost, Path: "/api/v1/webhook/?token=" + msgMsDiffAPIToken + "&source=HomeJF", Headers: map[string]string{"Content-Type": "application/json"}, BodyBase64: msgMsDiffB64(jfWebhookJSON)},
			{ID: "msg_webhook:webhook_post_plex_multipart", Method: http.MethodPost, Path: "/api/v1/webhook/?token=" + msgMsDiffAPIToken + "&source=HomePlex", Headers: map[string]string{"Content-Type": plexContentType}, BodyBase64: base64.StdEncoding.EncodeToString(plexBuf.Bytes())},
			{ID: "msg_webhook:webhook_post_empty_body", Method: http.MethodPost, Path: "/api/v1/webhook/?token=" + msgMsDiffAPIToken},
		},
	}, nil
}

// ============================================================================
// Runners: Python V2 Probe & Go Harness
// ============================================================================

func msgMsDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input msgMsDiffProbeInput) (msgMsDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_msg_ms.py")
	if _, err := os.Stat(probeScript); err != nil {
		return msgMsDiffProbeOutput{}, "", fmt.Errorf("probe_api_msg_ms.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return msgMsDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return msgMsDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal msg/ms probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp msgMsDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return msgMsDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_msg_ms output: %w (runErr=%v, stderr=%s, stdout=%s)",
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
		return resp, resolvedPy, fmt.Errorf("probe_api_msg_ms.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func msgMsDiffRunGoProbe(
	input msgMsDiffProbeInput,
	cryptoFix msgMsDiffWebPushCryptoFixture,
) (msgMsDiffProbeOutput, error) {
	store, err := newMsgMsDiffSQLiteStore()
	if err != nil {
		return msgMsDiffProbeOutput{}, fmt.Errorf("create sqlite store: %w", err)
	}
	defer store.Close()

	ctx := context.Background()
	for k, v := range input.SeedSettings {
		if err := store.SetSetting(ctx, k, v, false); err != nil {
			return msgMsDiffProbeOutput{}, fmt.Errorf("seed setting %s: %w", k, err)
		}
	}
	if len(input.SeedMessages) > 0 {
		if err := store.SeedMessages(input.SeedMessages); err != nil {
			return msgMsDiffProbeOutput{}, fmt.Errorf("seed messages: %w", err)
		}
	}
	if len(input.SeedMediaServerItems) > 0 {
		if err := store.SeedMediaServerItems(input.SeedMediaServerItems); err != nil {
			return msgMsDiffProbeOutput{}, fmt.Errorf("seed mediaserver items: %w", err)
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := auth.NewService(nil, "msg-ms-diff-jwt-secret", "msg-ms-diff-resource-secret", time.Hour)

	var (
		eventsMu         sync.Mutex
		webhookEvents    []msgMsDiffWebhookEventSnap
		incomingMessages []msgMsDiffIncomingMsgSnap
	)

	deps := httpapi.Dependencies{
		Auth:                 authSvc,
		Users:                apiDiffUserLookup{},
		Logger:               logger,
		NotificationSettings: store,
		NotificationHistory:  store,
		LocalMediaIndex:      store,
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         store.tmpDir,
			MaxRequestBody:    4 << 20,
			Location:          time.Local,
		},
		PublishEvent: func(eventType, _ string, payload map[string]any) {
			eventsMu.Lock()
			defer eventsMu.Unlock()
			switch eventType {
			case "webhook.message":
				webhookEvents = append(webhookEvents, msgMsDiffWebhookEventSnap{
					Channel:    fmt.Sprint(payload["source"]),
					Event:      fmt.Sprint(payload["event"]),
					ItemName:   fmt.Sprint(payload["item_name"]),
					ItemType:   fmt.Sprint(payload["item_type"]),
					UserName:   fmt.Sprint(payload["username"]),
					ServerName: fmt.Sprint(payload["server_name"]),
				})
			case "message.action":
				incomingMessages = append(incomingMessages, msgMsDiffIncomingMsgSnap{
					Channel:  fmt.Sprint(payload["channel"]),
					Source:   fmt.Sprint(payload["source"]),
					UserID:   fmt.Sprint(payload["userid"]),
					Username: fmt.Sprint(payload["username"]),
					Text:     fmt.Sprint(payload["text"]),
				})
			}
		},
	}

	if input.Module == "mediaserver" && input.EmbyHost != "" {
		msRuntime, err := newMsgMsDiffMediaServerRuntime(input.EmbyHost, []string{"lib-movies", "lib-tv"})
		if err != nil {
			return msgMsDiffProbeOutput{}, fmt.Errorf("create mediaserver runtime: %w", err)
		}
		deps.MediaServerClients = msRuntime
		deps.MediaServerPlayback = msRuntime
		deps.MediaServerLibraries = msRuntime
		deps.MediaServerRemote = msRuntime
	}

	if input.Module == "message_webhook" && cryptoFix.VAPIDPrivateB64 != "" {
		wpSender := notification.NewWebPushSender(logger, notification.WebPushConfig{
			VAPIDPrivateKey: cryptoFix.VAPIDPrivateB64,
			VAPIDPublicKey:  cryptoFix.VAPIDPublicB64,
			VAPIDSubject:    msgMsDiffVAPIDSubject,
		}, store)
		deps.WebPush = &msgMsDiffWebPushRuntime{
			store:  store,
			sender: wpSender,
		}
	}

	router := httpapi.NewRouter(deps)
	results := make(map[string]APIProbeResponse, len(input.Requests))

	for _, spec := range input.Requests {
		var bodyReader *bytes.Reader
		if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return msgMsDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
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
	}

	settingsSnap := make(map[string]any, len(input.InspectSettings))
	for _, key := range input.InspectSettings {
		var val any
		found, _ := store.GetSetting(ctx, key, &val)
		if found {
			settingsSnap[key] = val
		} else {
			settingsSnap[key] = nil
		}
	}

	subs, _ := store.List(ctx)
	wpEndpoints := make([]string, 0, len(subs))
	for _, sub := range subs {
		wpEndpoints = append(wpEndpoints, sub.Endpoint)
	}

	webMsgs, _ := store.ListWebMessages(ctx, 1, 100)
	msgsOut := make([]map[string]any, 0, len(webMsgs))
	for _, m := range webMsgs {
		raw, _ := json.Marshal(m)
		var entry map[string]any
		_ = json.Unmarshal(raw, &entry)
		msgsOut = append(msgsOut, entry)
	}

	eventsMu.Lock()
	weCopy := append([]msgMsDiffWebhookEventSnap(nil), webhookEvents...)
	imCopy := append([]msgMsDiffIncomingMsgSnap(nil), incomingMessages...)
	eventsMu.Unlock()

	return msgMsDiffProbeOutput{
		OK:      true,
		Results: results,
		State: msgMsDiffStateSnapshot{
			Settings:         settingsSnap,
			WebPushEndpoints: wpEndpoints,
			Messages:         msgsOut,
			WebhookEvents:    weCopy,
			IncomingMessages: imCopy,
		},
	}, nil
}

// ============================================================================
// Public Domain Evaluators
// ============================================================================

// evaluateAPIMediaServerDifferential runs live Python V2 vs Go differential parity
// checks across all 8 V2 mediaserver endpoints against a shared local fake Emby server.
func evaluateAPIMediaServerDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	const domain = "diff_api_mediaserver"
	stats := APIDiffStats{Domain: domain}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for mediaserver API differential evaluation")
	}

	fakeEmby := newMsgMsDiffFakeEmbyServer()
	defer fakeEmby.Close()

	input := msgMsDiffMediaServerInput(fakeEmby.URL())

	fakeEmby.ResetHits()
	v2Out, _, err := msgMsDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	v2EmbyHits := fakeEmby.Hits()

	fakeEmby.ResetHits()
	goOut, err := msgMsDiffRunGoProbe(input, msgMsDiffWebPushCryptoFixture{})
	if err != nil {
		return stats, fmt.Errorf("run Go mediaserver differential: %w", err)
	}
	goEmbyHits := fakeEmby.Hits()

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := msgMsDiffCompareMediaServer(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	// Verify both V2 and Go actually talked to the shared local fake Emby HTTP server.
	bothHit := v2EmbyHits > 0 && goEmbyHits > 0
	record("mediaserver:shared_fake_emby_exercised", bothHit,
		fmt.Sprintf("fake Emby HTTP hits: V2=%d Go=%d", v2EmbyHits, goEmbyHits))

	return stats, nil
}

// evaluateAPIMessageWebhookDifferential runs live Python V2 vs Go differential parity
// checks across scoped Message / Notification / Webhook endpoints (Telegram, WebPush,
// web messages, notification settings/history, and Emby/Jellyfin/Plex webhooks).
func evaluateAPIMessageWebhookDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	const domain = "diff_api_message_webhook"
	stats := APIDiffStats{Domain: domain}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for message/webhook API differential evaluation")
	}

	fakeEmby := newMsgMsDiffFakeEmbyServer()
	defer fakeEmby.Close()

	fakeWebPush := newMsgMsDiffFakeWebPushServer()
	defer fakeWebPush.Close()

	cryptoFix, err := msgMsDiffGenerateWebPushCrypto()
	if err != nil {
		return stats, fmt.Errorf("generate webpush crypto fixture: %w", err)
	}

	input, err := msgMsDiffMessageWebhookInput(fakeEmby.URL(), fakeWebPush.URL(), cryptoFix)
	if err != nil {
		return stats, fmt.Errorf("build message/webhook input: %w", err)
	}

	fakeWebPush.Reset()
	v2Out, _, err := msgMsDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	v2ActiveHits, v2GoneHits := fakeWebPush.Hits()

	fakeWebPush.Reset()
	goOut, err := msgMsDiffRunGoProbe(input, cryptoFix)
	if err != nil {
		return stats, fmt.Errorf("run Go message/webhook differential: %w", err)
	}
	goActiveHits, goGoneHits := fakeWebPush.Hits()

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult(domain, item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := msgMsDiffCompareMessageWebhook(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	// Post-run side-effect parity checks:
	// 1. WebPush delivery to shared local fake push-service + 410-gone subscription pruning.
	{
		wantActive := fakeWebPush.URL() + "/push/active"
		wpOK := v2ActiveHits == 1 && goActiveHits == 1 &&
			v2GoneHits == 1 && goGoneHits == 1 &&
			reflect.DeepEqual(v2Out.State.WebPushEndpoints, []string{wantActive}) &&
			reflect.DeepEqual(goOut.State.WebPushEndpoints, []string{wantActive})
		record("msg_webhook:state_webpush_delivery_and_gone_pruning", wpOK,
			fmt.Sprintf("hits(active/gone): V2=(%d/%d) Go=(%d/%d); remaining: V2=%v Go=%v",
				v2ActiveHits, v2GoneHits, goActiveHits, goGoneHits,
				v2Out.State.WebPushEndpoints, goOut.State.WebPushEndpoints))
	}

	// 2. Webhook events emitted for all 3 media server formats (Emby form data, Jellyfin JSON, Plex multipart).
	{
		ok, detail := msgMsDiffCompareWebhookEvents(v2Out.State.WebhookEvents, goOut.State.WebhookEvents)
		record("msg_webhook:state_webhook_events", ok, detail)
	}

	// 3. Incoming messages parsed for Web + Telegram (text + callback).
	{
		ok, detail := msgMsDiffCompareIncomingMessages(v2Out.State.IncomingMessages, goOut.State.IncomingMessages)
		record("msg_webhook:state_incoming_messages", ok, detail)
	}

	return stats, nil
}

// ============================================================================
// Response & State Comparators
// ============================================================================

func msgMsDiffCompareMediaServer(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "mediaserver:clients",
		"mediaserver:exists_remote_tv_all_seasons",
		"mediaserver:exists_remote_tv_single_season",
		"mediaserver:exists_remote_missing_show",
		"mediaserver:notexists_movie_exists",
		"mediaserver:notexists_movie_missing",
		"mediaserver:notexists_tv_partial_missing":
		return compareExactJSON(v2Res, goRes)

	case "mediaserver:play_found",
		"mediaserver:play_nested_path":
		return msgMsDiffComparePlaySuccess(v2Res, goRes)

	case "mediaserver:play_missing":
		return msgMsDiffCompareResponseSuccessMessage(v2Res, goRes)

	case "mediaserver:library_all",
		"mediaserver:library_hidden":
		return msgMsDiffCompareLibraries(v2Res, goRes)

	case "mediaserver:latest_default",
		"mediaserver:latest_count_1",
		"mediaserver:playing_default":
		return msgMsDiffComparePlayItems(v2Res, goRes)

	case "mediaserver:exists_local_tmdbid_hit",
		"mediaserver:exists_local_title_hit",
		"mediaserver:exists_local_title_miss",
		"mediaserver:exists_local_tv_season_miss":
		return msgMsDiffCompareResponseSuccessData(v2Res, goRes)

	case "mediaserver:exists_local_tv_season_hit":
		return msgMsDiffCompareExistsLocalTVSeasonHit(v2Res, goRes)

	case "mediaserver:library_missing_server",
		"mediaserver:latest_missing_server",
		"mediaserver:playing_missing_server",
		"mediaserver:exists_local_invalid_tmdbid",
		"mediaserver:library_unknown_server",
		"mediaserver:latest_unknown_server",
		"mediaserver:playing_unknown_server":
		return msgMsDiffCompareStatusOnly(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func msgMsDiffCompareMessageWebhook(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "msg_webhook:notif_settings_get_initial",
		"msg_webhook:notif_settings_get_after_update":
		return msgMsDiffCompareResponseSuccessData(v2Res, goRes)

	case "msg_webhook:notif_settings_post_update",
		"msg_webhook:web_post_json",
		"msg_webhook:web_post_query",
		"msg_webhook:webpush_subscribe_active",
		"msg_webhook:webpush_subscribe_gone",
		"msg_webhook:webpush_send",
		"msg_webhook:message_post_telegram_update",
		"msg_webhook:message_post_telegram_callback",
		"msg_webhook:webhook_get_probe",
		"msg_webhook:webhook_post_emby_form_data",
		"msg_webhook:webhook_post_jellyfin_json",
		"msg_webhook:webhook_post_plex_multipart",
		"msg_webhook:webhook_post_empty_body":
		return msgMsDiffCompareResponseSuccessFlag(v2Res, goRes)

	case "msg_webhook:message_get_verify":
		return compareExactJSON(v2Res, goRes)

	case "msg_webhook:notif_history_list_initial",
		"msg_webhook:notif_history_list_paginated",
		"msg_webhook:notif_history_list_after_clear_system",
		"msg_webhook:notif_history_list_after_clear_all",
		"msg_webhook:web_list_initial",
		"msg_webhook:web_list_after_post":
		return msgMsDiffCompareMessageLists(v2Res, goRes)

	case "msg_webhook:notif_history_clear_system",
		"msg_webhook:notif_history_clear_all":
		return msgMsDiffCompareClearBefore(v2Res, goRes)

	case "msg_webhook:notif_history_invalid_page",
		"msg_webhook:notif_history_clear_invalid_scope",
		"msg_webhook:web_invalid_page",
		"msg_webhook:message_get_bad_token",
		"msg_webhook:webhook_post_bad_token":
		return msgMsDiffCompareStatusOnly(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func msgMsDiffCompareStatusOnly(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)
}

func msgMsDiffCompareResponseSuccessFlag(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, goMap["success"])
}

func msgMsDiffCompareResponseSuccessMessage(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] || v2Map["message"] != goMap["message"] {
		return false, fmt.Sprintf("envelope mismatch: V2=(success=%v msg=%v) vs Go=(success=%v msg=%v)",
			v2Map["success"], v2Map["message"], goMap["success"], goMap["message"])
	}
	return true, fmt.Sprintf("status=%d success=%v message=%v matched", goRes.StatusCode, goMap["success"], goMap["message"])
}

func msgMsDiffCompareResponseSuccessData(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	if !reflect.DeepEqual(v2Map["data"], goMap["data"]) {
		return false, fmt.Sprintf("data mismatch: V2=%#v vs Go=%#v", v2Map["data"], goMap["data"])
	}
	return true, fmt.Sprintf("status=%d success=%v data matched", goRes.StatusCode, goMap["success"])
}

func msgMsDiffComparePlaySuccess(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	for _, field := range []string{"item_id", "server_id", "server_type"} {
		if fmt.Sprint(v2Data[field]) != fmt.Sprint(goData[field]) {
			return false, fmt.Sprintf("data.%s: V2=%v vs Go=%v", field, v2Data[field], goData[field])
		}
	}
	v2URL, _ := v2Data["url"].(string)
	goURL, _ := goData["url"].(string)
	if msgMsDiffNormalizePlayURL(v2URL) != msgMsDiffNormalizePlayURL(goURL) {
		return false, fmt.Sprintf("data.url: V2=%q vs Go=%q", v2URL, goURL)
	}
	return true, fmt.Sprintf("status=%d play payload matched (%s)", goRes.StatusCode, goData["item_id"])
}

func msgMsDiffNormalizePlayURL(raw string) string {
	// Normalize URL-escaped slash in item id (`nested/item-99` vs `nested%2Fitem-99`) while
	// keeping host, path, fragment route, and all query params strictly checked.
	unesc, err := url.QueryUnescape(raw)
	if err != nil {
		return raw
	}
	return unesc
}

func msgMsDiffStripImageSig(raw string) string {
	// V2 MediaServerChain._sign_image_url appends `#mp_sig=...&mp_purpose=image_proxy`
	// to local image URLs; strip only the fragment signature and normalize query param
	// ordering for cross-runtime comparison.
	if idx := strings.Index(raw, "#mp_sig="); idx >= 0 {
		raw = raw[:idx]
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if parsed.RawQuery != "" {
		parsed.RawQuery = parsed.Query().Encode()
	}
	return parsed.String()
}

// msgMsDiffCompareExistsLocalTVSeasonHit handles GET /mediaserver/exists?tmdbid=83867&season=1.
// Known upstream V2 v2.15.6 bug: app/db/mediaserver_oper.py:126 checks
// `if kwargs.get("season") not in seasoninfo.keys():` with int `season` against JSON
// column `seasoninfo` whose keys are always deserialized as strings (`"1"`), so V2
// returns `success: false, data: {"item": {}}`. Go intentionally implements the correct
// season lookup (`success: true, data: {"item": {"id": "emby-series-1"}}`) while
// accepting V2's upstream bug (or a fixed V2 returning `emby-series-1`).
func msgMsDiffCompareExistsLocalTVSeasonHit(v2Res, goRes APIProbeResponse) (bool, string) {
	if goRes.StatusCode != http.StatusOK || v2Res.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	goMap, _ := goRes.JSON.(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	goItem, _ := goData["item"].(map[string]any)
	if goMap["success"] != true || fmt.Sprint(goItem["id"]) != "emby-series-1" {
		return false, fmt.Sprintf("Go want success=true item.id=emby-series-1, got=%s", truncBody(goRes.BodyText))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	if v2Map["success"] == true {
		return msgMsDiffCompareResponseSuccessData(v2Res, goRes)
	}
	if v2Map["success"] == false {
		return true, "Go=true(emby-series-1) verified; V2=false known upstream int-vs-str JSON key bug in mediaserver_oper.py:126"
	}
	return false, fmt.Sprintf("unexpected V2 response: %s", truncBody(v2Res.BodyText))
}

func msgMsDiffCompareLibraries(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2List), len(goList))
	}
	for i := range v2List {
		v2Item, _ := v2List[i].(map[string]any)
		goItem, _ := goList[i].(map[string]any)
		for _, field := range []string{"id", "item_id", "server_id", "server", "name", "type", "item_count", "link", "server_type"} {
			if !reflect.DeepEqual(v2Item[field], goItem[field]) {
				return false, fmt.Sprintf("library[%d].%s: V2=%#v vs Go=%#v", i, field, v2Item[field], goItem[field])
			}
		}
		v2Img := msgMsDiffStripImageSig(fmt.Sprint(v2Item["image"]))
		goImg := msgMsDiffStripImageSig(fmt.Sprint(goItem["image"]))
		if v2Img != goImg {
			return false, fmt.Sprintf("library[%d].image: V2=%q vs Go=%q", i, v2Img, goImg)
		}
	}
	return true, fmt.Sprintf("status=%d %d libraries matched", goRes.StatusCode, len(goList))
}

func msgMsDiffComparePlayItems(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2List), len(goList))
	}
	for i := range v2List {
		v2Item, _ := v2List[i].(map[string]any)
		goItem, _ := goList[i].(map[string]any)
		for _, field := range []string{"id", "item_id", "server_id", "title", "subtitle", "type", "link", "percent", "server_type"} {
			if !reflect.DeepEqual(v2Item[field], goItem[field]) {
				return false, fmt.Sprintf("item[%d].%s: V2=%#v vs Go=%#v", i, field, v2Item[field], goItem[field])
			}
		}
		v2Img := msgMsDiffStripImageSig(fmt.Sprint(v2Item["image"]))
		goImg := msgMsDiffStripImageSig(fmt.Sprint(goItem["image"]))
		if v2Img != goImg {
			return false, fmt.Sprintf("item[%d].image: V2=%q vs Go=%q", i, v2Img, goImg)
		}
	}
	return true, fmt.Sprintf("status=%d %d play items matched", goRes.StatusCode, len(goList))
}

func msgMsDiffCompareMessageLists(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2List) != len(goList) {
		return false, fmt.Sprintf("count: V2=%d vs Go=%d | V2=%s vs Go=%s",
			len(v2List), len(goList), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	wantKeys := []string{"action", "channel", "id", "image", "link", "mtype", "note", "reg_time", "source", "text", "title", "userid"}
	for i := range v2List {
		v2Item, _ := v2List[i].(map[string]any)
		goItem, _ := goList[i].(map[string]any)
		v2Keys := sortedMapKeys(v2Item)
		goKeys := sortedMapKeys(goItem)
		if !reflect.DeepEqual(v2Keys, wantKeys) || !reflect.DeepEqual(goKeys, wantKeys) {
			return false, fmt.Sprintf("item[%d].keys: V2=%v Go=%v want=%v", i, v2Keys, goKeys, wantKeys)
		}
		// Compare every deterministic field (skip wall-clock reg_time for newly posted messages).
		for _, field := range []string{"channel", "source", "mtype", "title", "text", "image", "link", "userid", "action", "note"} {
			if !reflect.DeepEqual(v2Item[field], goItem[field]) {
				return false, fmt.Sprintf("item[%d].%s: V2=%#v vs Go=%#v", i, field, v2Item[field], goItem[field])
			}
		}
	}
	return true, fmt.Sprintf("status=%d %d messages matched (12-field V2 schema)", goRes.StatusCode, len(goList))
}

func msgMsDiffCompareClearBefore(v2Res, goRes APIProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	v2CB, _ := msgMsDiffNestedMap(v2Map, "data", "clear_before")
	goCB, _ := msgMsDiffNestedMap(goMap, "data", "clear_before")
	if v2CB == nil || goCB == nil {
		return false, fmt.Sprintf("missing data.clear_before: V2=%v Go=%v", v2Map["data"], goMap["data"])
	}
	for _, k := range []string{"all", "system", "media"} {
		v2Pos := msgMsDiffAsFloat(v2CB[k]) > 0
		goPos := msgMsDiffAsFloat(goCB[k]) > 0
		if v2Pos != goPos {
			return false, fmt.Sprintf("clear_before.%s nonzero mismatch: V2=%v vs Go=%v", k, v2CB[k], goCB[k])
		}
	}
	return true, fmt.Sprintf("status=%d clear_before structure & scope timestamps matched", goRes.StatusCode)
}

func msgMsDiffCompareWebhookEvents(v2Events, goEvents []msgMsDiffWebhookEventSnap) (bool, string) {
	if len(v2Events) != len(goEvents) || len(v2Events) != 3 {
		return false, fmt.Sprintf("count: V2=%d Go=%d (want 3) | V2=%+v Go=%+v", len(v2Events), len(goEvents), v2Events, goEvents)
	}
	for i := range v2Events {
		v2E := v2Events[i]
		goE := goEvents[i]
		if !strings.EqualFold(v2E.Channel, goE.Channel) ||
			!strings.EqualFold(v2E.Event, goE.Event) ||
			v2E.UserName != goE.UserName ||
			v2E.ServerName != goE.ServerName {
			return false, fmt.Sprintf("event[%d] mismatch: V2=%+v vs Go=%+v", i, v2E, goE)
		}
	}
	return true, fmt.Sprintf("all %d media server webhook events matched (emby, jellyfin, plex)", len(goEvents))
}

func msgMsDiffCompareIncomingMessages(v2Msgs, goMsgs []msgMsDiffIncomingMsgSnap) (bool, string) {
	if len(v2Msgs) != len(goMsgs) || len(v2Msgs) != 4 {
		return false, fmt.Sprintf("count: V2=%d Go=%d (want 4) | V2=%+v Go=%+v", len(v2Msgs), len(goMsgs), v2Msgs, goMsgs)
	}
	for i := range v2Msgs {
		v2M := v2Msgs[i]
		goM := goMsgs[i]
		if v2M.Channel != goM.Channel || v2M.Source != goM.Source || v2M.UserID != goM.UserID ||
			v2M.Username != goM.Username || v2M.Text != goM.Text {
			return false, fmt.Sprintf("incoming[%d] mismatch: V2=%+v vs Go=%+v", i, v2M, goM)
		}
	}
	return true, fmt.Sprintf("all %d incoming messages matched (2 Web + 2 Telegram)", len(goMsgs))
}

func msgMsDiffNestedMap(root map[string]any, keys ...string) (map[string]any, bool) {
	cur := root
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func msgMsDiffAsFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	default:
		return 0
	}
}
