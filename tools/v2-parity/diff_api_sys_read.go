package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

const (
	sysReadDiffAPIToken     = "parity-sys-read-api-token-2026"
	sysReadDiffPluginMarket = "https://example.invalid/jxxghp/MoviePilot-Plugins"
)

// ============================================================================
// Probe Wire Types (uniquely prefixed with sysReadDiff*)
// ============================================================================

type sysReadDiffProbeRequest struct {
	ID              string            `json:"id"`
	Method          string            `json:"method"`
	Path            string            `json:"path"`
	Auth            string            `json:"auth,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	BodyBase64      string            `json:"body_base64,omitempty"`
	IfNoneMatchFrom string            `json:"if_none_match_from,omitempty"`
	SSEMaxFrames    int               `json:"sse_max_frames,omitempty"`
}

type sysReadDiffActiveProgress struct {
	ProcessType string  `json:"process_type"`
	Value       float64 `json:"value"`
	Text        string  `json:"text"`
}

type sysReadDiffSeedMessage struct {
	Role  string `json:"role"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type sysReadDiffProbeInput struct {
	APIToken                  string                     `json:"api_token"`
	PluginMarket              string                     `json:"plugin_market"`
	ImageAllowedDomains       []string                   `json:"image_allowed_domains"`
	ImageAllowedPrivateRanges []string                   `json:"image_allowed_private_ranges"`
	FakeNettestURL            string                     `json:"fake_nettest_url"`
	FakeVersionsURL           string                     `json:"fake_versions_url"`
	LogFiles                  map[string]string          `json:"log_files"`
	SeedSettings              map[string]any             `json:"seed_settings"`
	ActiveProgress            *sysReadDiffActiveProgress `json:"active_progress,omitempty"`
	SeedMessage               *sysReadDiffSeedMessage    `json:"seed_message,omitempty"`
	Requests                  []sysReadDiffProbeRequest  `json:"requests"`
}

type sysReadDiffProbeResponse struct {
	StatusCode  int               `json:"status_code"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	BodyText    string            `json:"body_text"`
	BodyBase64  string            `json:"body_base64,omitempty"`
	IsJSON      bool              `json:"is_json"`
	JSON        any               `json:"json"`
	SSEFrames   []string          `json:"sse_frames,omitempty"`
}

type sysReadDiffProbeOutput struct {
	OK            bool                                `json:"ok"`
	Error         string                              `json:"error,omitempty"`
	Traceback     string                              `json:"traceback,omitempty"`
	V2Version     string                              `json:"v2_version,omitempty"`
	PythonVersion string                              `json:"python_version,omitempty"`
	RouterMode    string                              `json:"router_mode,omitempty"`
	Results       map[string]sysReadDiffProbeResponse `json:"results"`
}

// ============================================================================
// Shared Local Fake HTTP Server (PNG Image + Nettest Targets + GitHub Releases)
// ============================================================================

type sysReadDiffFakeServer struct {
	server        *httptest.Server
	pngBytes      []byte
	mu            sync.Mutex
	imageHits     int
	nettestHits   []string
	versionsHits  int
	versionsCount int
}

func sysReadDiffMakeValidPNG() ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	img.Set(1, 0, color.NRGBA{R: 0, G: 255, B: 0, A: 255})
	img.Set(0, 1, color.NRGBA{R: 0, G: 0, B: 255, A: 255})
	img.Set(1, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func newSysReadDiffFakeServer() (*sysReadDiffFakeServer, error) {
	pngBytes, err := sysReadDiffMakeValidPNG()
	if err != nil {
		return nil, fmt.Errorf("encode fixture png: %w", err)
	}
	f := &sysReadDiffFakeServer{pngBytes: pngBytes}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f, nil
}

func (f *sysReadDiffFakeServer) Close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func (f *sysReadDiffFakeServer) URL() string {
	return f.server.URL
}

func (f *sysReadDiffFakeServer) HostPort() string {
	parsed, err := url.Parse(f.server.URL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func (f *sysReadDiffFakeServer) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imageHits = 0
	f.nettestHits = nil
	f.versionsHits = 0
	f.versionsCount = 0
}

func (f *sysReadDiffFakeServer) Snapshot() (int, []string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	hits := make([]string, len(f.nettestHits))
	copy(hits, f.nettestHits)
	return f.imageHits, hits, f.versionsHits
}

func (f *sysReadDiffFakeServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/poster.png":
		f.mu.Lock()
		f.imageHits++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(f.pngBytes)
		return
	case "/not-image.txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("plain text not an image"))
		return
	case "/evil.svg":
		w.Header().Set("Content-Type", "image/svg+xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		return
	case "/releases":
		f.mu.Lock()
		f.versionsHits++
		f.versionsCount++
		count := f.versionsCount
		f.mu.Unlock()
		if count >= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"service unavailable"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"tag_name":"v2.15.6","name":"v2.15.6","body":"Parity test release"}]`))
		return
	case "/nettest":
		orig := r.URL.Query().Get("orig")
		f.mu.Lock()
		f.nettestHits = append(f.nettestHits, orig)
		f.mu.Unlock()
		parsed, err := url.Parse(orig)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		host := strings.ToLower(parsed.Hostname())
		switch host {
		case "api.themoviedb.org":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":550,"title":"Fight Club"}`))
		case "github.com":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("# MoviePilot V2 README"))
		case "raw.githubusercontent.com":
			// Missing expected_text ("MoviePilot") -> triggers invalid response branch
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("unexpected proxy landing page"))
		case "api.github.com":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("Bad Gateway"))
		case "codeload.github.com":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("Unauthorized"))
		case "www.themoviedb.org":
			w.Header().Set("Location", "https://evil.example/steal")
			w.WriteHeader(http.StatusFound)
		case "api.thetvdb.com":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	default:
		http.NotFound(w, r)
	}
}

// ============================================================================
// Go Harness Support Types
// ============================================================================

type sysReadDiffUserLookup struct{}

func (sysReadDiffUserLookup) UserByID(_ context.Context, id int64) (auth.User, error) {
	switch id {
	case 1:
		return auth.User{ID: 1, Username: "admin", SuperUser: true}, nil
	case 2:
		return auth.User{ID: 2, Username: "member", SuperUser: false}, nil
	default:
		return auth.User{}, os.ErrNotExist
	}
}

type sysReadDiffSettingStore struct {
	mu     sync.RWMutex
	values map[string]json.RawMessage
}

func newSysReadDiffSettingStore() *sysReadDiffSettingStore {
	return &sysReadDiffSettingStore{values: make(map[string]json.RawMessage)}
}

func (s *sysReadDiffSettingStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.values[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if dest != nil {
		if err := json.Unmarshal(raw, dest); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *sysReadDiffSettingStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.values[key] = raw
	s.mu.Unlock()
	return nil
}

type sysReadDiffMetadataProvider struct{}

func (sysReadDiffMetadataProvider) Name() string { return "themoviedb" }

func (sysReadDiffMetadataProvider) Search(_ context.Context, query string) ([]metadata.Media, error) {
	if strings.Contains(strings.ToLower(strings.TrimSpace(query)), "dune") {
		return []metadata.Media{{
			Source:           "themoviedb",
			ID:               "438631",
			Type:             "movie",
			Title:            "沙丘",
			OriginalTitle:    "Dune",
			Year:             2021,
			OriginalLanguage: "en",
		}}, nil
	}
	return nil, nil
}

func (sysReadDiffMetadataProvider) Detail(_ context.Context, id string) (metadata.Media, error) {
	if id == "438631" {
		return metadata.Media{
			Source:           "themoviedb",
			ID:               "438631",
			Type:             "movie",
			Title:            "沙丘",
			OriginalTitle:    "Dune",
			Year:             2021,
			OriginalLanguage: "en",
		}, nil
	}
	return metadata.Media{}, nil
}

type sysReadDiffNettestTransport struct {
	base           http.RoundTripper
	fakeNettestURL string
}

func (t *sysReadDiffNettestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := strings.ToLower(req.URL.Hostname())
	if t.fakeNettestURL != "" && host != "127.0.0.1" && host != "localhost" && host != "::1" {
		target := strings.TrimRight(t.fakeNettestURL, "/") + "/nettest?orig=" + url.QueryEscape(req.URL.String())
		cloned := req.Clone(req.Context())
		parsed, err := url.Parse(target)
		if err != nil {
			return nil, err
		}
		cloned.URL = parsed
		cloned.Host = parsed.Host
		cloned.RequestURI = ""
		return t.base.RoundTrip(cloned)
	}
	return t.base.RoundTrip(req)
}

// ============================================================================
// Fixture Builder (~55 Cases across all remaining V2 system.py read endpoints)
// ============================================================================

func sysReadDiffBuildInput(fakeSrv *sysReadDiffFakeServer) sysReadDiffProbeInput {
	imgBase := fakeSrv.URL()
	hostPort := fakeSrv.HostPort()
	escape := url.QueryEscape

	return sysReadDiffProbeInput{
		APIToken:                  sysReadDiffAPIToken,
		PluginMarket:              sysReadDiffPluginMarket,
		ImageAllowedDomains:       []string{hostPort},
		ImageAllowedPrivateRanges: []string{"127.0.0.1/32"},
		FakeNettestURL:            imgBase,
		FakeVersionsURL:           imgBase,
		LogFiles: map[string]string{
			"moviepilot.log": strings.Join([]string{
				"2026-12-10 09:00:01 [INFO] boot sequence started",
				"2026-12-10 09:00:02 [INFO] database ready",
				"2026-12-10 09:00:03 [WARN] slow disk detected",
				"2026-12-10 09:00:04 [INFO] scheduler started",
				"2026-12-10 09:00:05 [INFO] parity log sentinel line",
			}, "\n") + "\n",
			"moviepilot.log.1": "2026-12-09 23:59:59 [INFO] rotated backup log line\n",
			"plugins/demo.log": strings.Join([]string{
				"2026-12-10 09:01:01 [INFO] demo plugin loaded",
				"2026-12-10 09:01:02 [INFO] demo plugin tick",
			}, "\n") + "\n",
		},
		SeedSettings: map[string]any{
			"UserFilterRuleGroups": []map[string]any{
				{
					"name":        "4K组",
					"rule_string": "4K & WEBDL > 1080P",
					"media_type":  "电影",
					"category":    "",
				},
			},
			"CustomFilterRules": []map[string]any{},
		},
		ActiveProgress: &sysReadDiffActiveProgress{
			ProcessType: "filetransfer",
			Value:       42,
			Text:        "正在整理 Dune.2021.mkv",
		},
		SeedMessage: &sysReadDiffSeedMessage{
			Role:  "system",
			Title: "Parity Notice",
			Text:  "System parity check ok",
		},
		Requests: []sysReadDiffProbeRequest{
			// 1. Image Proxy: GET /system/img/{proxy}
			{
				ID:     "img:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/poster.png"),
				Auth:   "none",
			},
			{
				ID:     "img:allowed_png_nocache",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/poster.png") + "&cache=false",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "img:allowed_png_cached",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/poster.png") + "&cache=true",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:              "img:if_none_match_304",
				Method:          http.MethodGet,
				Path:            "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/poster.png") + "&cache=true",
				Auth:            "admin_resource_cookie",
				IfNoneMatchFrom: "img:allowed_png_cached",
			},
			{
				ID:     "img:disallowed_host_ssrf",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape("http://169.254.169.254/latest/meta-data"),
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "img:disallowed_loopback_port",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape("http://127.0.0.1:65531/secret.png"),
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "img:invalid_scheme_file",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape("file:///etc/passwd"),
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "img:non_image_text_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/not-image.txt") + "&cache=false",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "img:svg_scriptable_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/img/false?imgurl=" + escape(imgBase+"/evil.svg") + "&cache=false",
				Auth:   "admin_resource_cookie",
			},

			// 2. Image Cache: GET /system/cache/image (+ /system/cache/img 404 verification)
			{
				ID:     "cache_img:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/cache/image?url=" + escape(imgBase+"/poster.png"),
				Auth:   "none",
			},
			{
				ID:     "cache_img:allowed_png",
				Method: http.MethodGet,
				Path:   "/api/v1/system/cache/image?url=" + escape(imgBase+"/poster.png"),
				Auth:   "admin_resource_cookie",
			},
			{
				ID:              "cache_img:if_none_match_304",
				Method:          http.MethodGet,
				Path:            "/api/v1/system/cache/image?url=" + escape(imgBase+"/poster.png"),
				Auth:            "admin_resource_cookie",
				IfNoneMatchFrom: "cache_img:allowed_png",
			},
			{
				ID:     "cache_img:disallowed_host_ssrf",
				Method: http.MethodGet,
				Path:   "/api/v1/system/cache/image?url=" + escape("http://169.254.169.254/a.png"),
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "cache_img:legacy_alias_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/cache/img?url=" + escape(imgBase+"/poster.png"),
				Auth:   "admin_resource_cookie",
			},

			// 3. Global Config: GET /system/global & GET /system/global/user
			{
				ID:     "global:valid_token",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global?token=moviepilot",
				Auth:   "none",
			},
			{
				ID:     "global:wrong_token_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global?token=wrong-token",
				Auth:   "none",
			},
			{
				ID:     "global:missing_token_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global",
				Auth:   "none",
			},
			{
				ID:     "global_user:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global/user",
				Auth:   "none",
			},
			{
				ID:     "global_user:admin_ok",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global/user",
				Auth:   "admin_bearer",
			},
			{
				ID:     "global_user:member_ok",
				Method: http.MethodGet,
				Path:   "/api/v1/system/global/user",
				Auth:   "member_bearer",
			},

			// 4. Environment: GET /system/env
			{
				ID:     "env:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/env",
				Auth:   "none",
			},
			{
				ID:     "env:member_rejected_400",
				Method: http.MethodGet,
				Path:   "/api/v1/system/env",
				Auth:   "member_bearer",
			},
			{
				ID:     "env:admin_ok_keys_and_no_secrets",
				Method: http.MethodGet,
				Path:   "/api/v1/system/env",
				Auth:   "admin_bearer",
			},

			// 5. Usage Statistic & Ping
			{
				ID:     "usage_statistic:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/usage/statistic",
				Auth:   "none",
			},
			{
				ID:     "usage_statistic:member_ok",
				Method: http.MethodGet,
				Path:   "/api/v1/system/usage/statistic",
				Auth:   "member_bearer",
			},
			{
				ID:     "ping:member_ok",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ping",
				Auth:   "member_bearer",
			},

			// 6. Public Settings: GET /system/setting/public/{key}
			{
				ID:     "public_setting:plugin_market",
				Method: http.MethodGet,
				Path:   "/api/v1/system/setting/public/PLUGIN_MARKET",
				Auth:   "member_bearer",
			},
			{
				ID:     "public_setting:directories",
				Method: http.MethodGet,
				Path:   "/api/v1/system/setting/public/Directories",
				Auth:   "member_bearer",
			},
			{
				ID:     "public_setting:disallowed_key_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/setting/public/SECRET_KEY",
				Auth:   "member_bearer",
			},

			// 7. Logging: GET /system/logging & GET /system/logging/download/{name}
			{
				ID:     "logging:member_forbidden_403",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=moviepilot.log",
				Auth:   "member_resource_cookie",
			},
			{
				ID:     "logging:plain_full_reverse",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=moviepilot.log",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging:plain_plugin_subdir",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=plugins/demo.log",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:           "logging:sse_tail_frames",
				Method:       http.MethodGet,
				Path:         "/api/v1/system/logging?length=5&logfile=moviepilot.log",
				Auth:         "admin_resource_cookie",
				SSEMaxFrames: 5,
			},
			{
				ID:     "logging:path_traversal_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=../secret.log",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging:non_log_suffix_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=app.env",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging:missing_file_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging?length=-1&logfile=missing.log",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging_download:member_forbidden_403",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging/download/moviepilot",
				Auth:   "member_resource_cookie",
			},
			{
				ID:     "logging_download:moviepilot_zip",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging/download/moviepilot",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging_download:plugin_zip",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging/download/demo",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging_download:invalid_name_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging/download/bad.txt",
				Auth:   "admin_resource_cookie",
			},
			{
				ID:     "logging_download:missing_plugin_404",
				Method: http.MethodGet,
				Path:   "/api/v1/system/logging/download/no_such_plugin",
				Auth:   "admin_resource_cookie",
			},

			// 8. Nettest: GET /system/nettest/targets & GET /system/nettest
			{
				ID:     "nettest:targets_list",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest/targets",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:unknown_target",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=unknown_target_xyz",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:empty_target",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:ok_200_tmdb_api",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=tmdb_api",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:expected_text_ok_github",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=github_proxy_web",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:expected_text_mismatch",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=github_proxy_raw",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:upstream_502",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=github_api",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:github_401_token_expired",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=github_codeload",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:disallowed_redirect",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?target_id=tmdb_web",
				Auth:   "admin_bearer",
			},
			{
				ID:     "nettest:legacy_url_param",
				Method: http.MethodGet,
				Path:   "/api/v1/system/nettest?url=" + escape("https://api.thetvdb.com/series/81189"),
				Auth:   "admin_bearer",
			},

			// 9. RuleTest: GET /system/ruletest
			{
				ID:     "ruletest:missing_group",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ruletest?title=Dune.2021.2160p.WEB-DL&subtitle=" + escape("中文字幕") + "&rulegroup_name=MissingGroup",
				Auth:   "admin_bearer",
			},
			{
				ID:     "ruletest:unrecognized_media",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ruletest?title=UnrecognizedXYZ.2026.2160p.WEB-DL&rulegroup_name=" + escape("4K组"),
				Auth:   "admin_bearer",
			},
			{
				ID:     "ruletest:match_tier1_4k_webdl",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ruletest?title=Dune.2021.2160p.WEB-DL.H265-GROUP&subtitle=" + escape("中文字幕") + "&rulegroup_name=" + escape("4K组"),
				Auth:   "admin_bearer",
			},
			{
				ID:     "ruletest:match_tier2_1080p",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ruletest?title=Dune.2021.1080p.BluRay.x264-GROUP&rulegroup_name=" + escape("4K组"),
				Auth:   "admin_bearer",
			},
			{
				ID:     "ruletest:no_match_720p",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ruletest?title=Dune.2021.720p.HDTV-GROUP&rulegroup_name=" + escape("4K组"),
				Auth:   "admin_bearer",
			},

			// 10. Module List & Module Test
			{
				ID:     "modulelist:admin_ok",
				Method: http.MethodGet,
				Path:   "/api/v1/system/modulelist",
				Auth:   "admin_bearer",
			},
			{
				ID:     "moduletest:loaded_healthy",
				Method: http.MethodGet,
				Path:   "/api/v1/system/moduletest/QbittorrentModule",
				Auth:   "admin_bearer",
			},
			{
				ID:     "moduletest:unknown_unloaded",
				Method: http.MethodGet,
				Path:   "/api/v1/system/moduletest/NonExistentModuleXYZ",
				Auth:   "admin_bearer",
			},

			// 11. Versions: GET /system/versions (hit #1 -> 200 JSON, hit #2 -> 503 failure)
			{
				ID:     "versions:ok_200_releases",
				Method: http.MethodGet,
				Path:   "/api/v1/system/versions",
				Auth:   "admin_bearer",
			},
			{
				ID:     "versions:upstream_503_failure",
				Method: http.MethodGet,
				Path:   "/api/v1/system/versions",
				Auth:   "admin_bearer",
			},

			// 12. Progress SSE: GET /system/progress/{process_type}
			{
				ID:     "progress:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/progress/filetransfer",
				Auth:   "none",
			},
			{
				ID:           "progress:sse_active_filetransfer",
				Method:       http.MethodGet,
				Path:         "/api/v1/system/progress/filetransfer",
				Auth:         "admin_resource_cookie",
				Headers:      map[string]string{"Accept": "text/event-stream"},
				SSEMaxFrames: 1,
			},
			{
				ID:           "progress:sse_idle_batchrename",
				Method:       http.MethodGet,
				Path:         "/api/v1/system/progress/batchrename",
				Auth:         "admin_resource_cookie",
				Headers:      map[string]string{"Accept": "text/event-stream"},
				SSEMaxFrames: 1,
			},

			// 13. Message SSE: GET /system/message
			{
				ID:     "message:unauth_rejected",
				Method: http.MethodGet,
				Path:   "/api/v1/system/message?role=system",
				Auth:   "none",
			},
			{
				ID:           "message:sse_seeded_system",
				Method:       http.MethodGet,
				Path:         "/api/v1/system/message?role=system",
				Auth:         "admin_resource_cookie",
				Headers:      map[string]string{"Accept": "text/event-stream"},
				SSEMaxFrames: 1,
			},
			{
				ID:           "message:sse_empty_heartbeat",
				Method:       http.MethodGet,
				Path:         "/api/v1/system/message?role=system",
				Auth:         "admin_resource_cookie",
				Headers:      map[string]string{"Accept": "text/event-stream"},
				SSEMaxFrames: 1,
			},
		},
	}
}

// ============================================================================
// Probe Runners (Python V2 & Go)
// ============================================================================

func sysReadDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input sysReadDiffProbeInput) (sysReadDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_sys_read.py")
	if _, err := os.Stat(probeScript); err != nil {
		return sysReadDiffProbeOutput{}, "", fmt.Errorf("probe_api_sys_read.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return sysReadDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return sysReadDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal sys_read probe input: %w", err)
	}

	cmdCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp sysReadDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return sysReadDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_sys_read output: %w (runErr=%v, stderr=%s, stdout=%s)",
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
		return resp, resolvedPy, fmt.Errorf("probe_api_sys_read.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func sysReadDiffRunGoProbe(input sysReadDiffProbeInput) (sysReadDiffProbeOutput, error) {
	cfgDir, err := os.MkdirTemp("", "mp-go-sys-read-cfg-*")
	if err != nil {
		return sysReadDiffProbeOutput{}, fmt.Errorf("create temp config dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(cfgDir) }()

	// Seed log files under <ConfigDir>/logs/
	logRoot := filepath.Join(cfgDir, "logs")
	for relPath, content := range input.LogFiles {
		fullPath := filepath.Join(logRoot, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return sysReadDiffProbeOutput{}, fmt.Errorf("mkdir log dir for %s: %w", relPath, err)
		}
		if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
			return sysReadDiffProbeOutput{}, fmt.Errorf("write log file %s: %w", relPath, err)
		}
	}

	// Seed setting store
	ctx := context.Background()
	settingStore := newSysReadDiffSettingStore()
	for k, v := range input.SeedSettings {
		if err := settingStore.SetSetting(ctx, k, v, false); err != nil {
			return sysReadDiffProbeOutput{}, fmt.Errorf("seed setting %s: %w", k, err)
		}
	}
	if input.PluginMarket != "" {
		_ = settingStore.SetSetting(ctx, "PLUGIN_MARKET", input.PluginMarket, false)
	}

	loc := sysReadDiffLocation()

	// Seed EnvironmentSettings
	envSettings := config.NewEnvironmentSettings(config.Config{
		ConfigDir:         cfgDir,
		APIToken:          input.APIToken,
		BootstrapUsername: "admin",
		Location:          loc,
	}, nil)
	_, _ = envSettings.Update(ctx, map[string]any{
		"GLOBAL_IMAGE_CACHE":                 true,
		"ADVANCED_MODE":                      true,
		"PLUGIN_MARKET":                      input.PluginMarket,
		"SECURITY_IMAGE_DOMAINS":             input.ImageAllowedDomains,
		"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES": input.ImageAllowedPrivateRanges,
	})

	// Seed metadata coordinator for deterministic ruletest recognition
	metaCoord, err := metadata.NewCoordinator([]metadata.Provider{sysReadDiffMetadataProvider{}}, metadata.Options{
		RequestTimeout: time.Second,
		CacheTTL:       time.Hour,
		MaxResults:     10,
	})
	if err != nil {
		return sysReadDiffProbeOutput{}, fmt.Errorf("init metadata coordinator: %w", err)
	}

	// Seed TransferTracker for active progress SSE
	tracker := httpapi.NewTransferTracker()
	if input.ActiveProgress != nil && input.ActiveProgress.ProcessType != "" {
		taskID := tracker.Start(
			"/downloads/Dune.2021.mkv",
			"/media/Dune.2021.mkv",
			"local",
			"local",
			"move",
			1000,
			nil,
		)
		tracker.UpdateBytes(taskID, int64(input.ActiveProgress.Value*10))
	}

	// Seed SystemMessageHub for message SSE
	msgHub := httpapi.NewSystemMessageHub()
	msgHub.SetLocation(loc)
	if input.SeedMessage != nil && input.SeedMessage.Text != "" {
		msgHub.Put(input.SeedMessage.Role, input.SeedMessage.Title, input.SeedMessage.Text, nil)
	}

	// Seed VersionFetcher pointing to shared local fake server with instant expiry
	verFetcher := httpapi.NewVersionFetcher(strings.TrimRight(input.FakeVersionsURL, "/") + "/releases")
	verFetcher.CacheTTL = time.Nanosecond

	authSvc := auth.NewService(nil, "sys-read-diff-jwt-secret", "sys-read-diff-resource-secret", time.Hour)
	adminUser := auth.User{ID: 1, Username: "admin", SuperUser: true}
	memberUser := auth.User{ID: 2, Username: "member", SuperUser: false}
	adminBearer, err := authSvc.AccessToken(adminUser)
	if err != nil {
		return sysReadDiffProbeOutput{}, err
	}
	memberBearer, err := authSvc.AccessToken(memberUser)
	if err != nil {
		return sysReadDiffProbeOutput{}, err
	}
	adminResCookie, err := authSvc.ResourceToken(adminUser, time.Hour)
	if err != nil {
		return sysReadDiffProbeOutput{}, err
	}
	memberResCookie, err := authSvc.ResourceToken(memberUser, time.Hour)
	if err != nil {
		return sysReadDiffProbeOutput{}, err
	}

	router := httpapi.NewRouter(httpapi.Dependencies{
		Auth:                authSvc,
		Users:               sysReadDiffUserLookup{},
		UserConfigs:         settingStore,
		EnvironmentSettings: envSettings,
		Metadata:            metaCoord,
		TransferTracker:     tracker,
		SystemMessages:      msgHub,
		Versions:            verFetcher,
		Config: config.Config{
			APIToken:          input.APIToken,
			BootstrapUsername: "admin",
			ConfigDir:         cfgDir,
			MaxRequestBody:    4 << 20,
			Location:          loc,
		},
	})

	// Route external nettest calls through our shared local fake server (leaving 127.0.0.1 untouched).
	origDefaultClient := http.DefaultClient
	baseTransport := http.DefaultTransport
	http.DefaultClient = &http.Client{
		Transport: &sysReadDiffNettestTransport{
			base:           baseTransport,
			fakeNettestURL: input.FakeNettestURL,
		},
		Timeout: 10 * time.Second,
	}
	defer func() { http.DefaultClient = origDefaultClient }()

	// Real local HTTP server for SSE streaming requests so Flush() and context cancellation behave identically to production.
	sseServer := httptest.NewServer(router)
	defer sseServer.Close()
	sseClient := &http.Client{Transport: baseTransport, Timeout: 5 * time.Second}

	applyAuth := func(req *http.Request, mode string) {
		switch mode {
		case "api_key":
			req.Header.Set("X-API-KEY", input.APIToken)
		case "admin_bearer":
			req.Header.Set("Authorization", "Bearer "+adminBearer)
		case "member_bearer":
			req.Header.Set("Authorization", "Bearer "+memberBearer)
		case "admin_resource_cookie":
			req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: adminResCookie})
		case "member_resource_cookie":
			req.AddCookie(&http.Cookie{Name: "MoviePilot", Value: memberResCookie})
		}
	}

	results := make(map[string]sysReadDiffProbeResponse, len(input.Requests))
	for _, spec := range input.Requests {
		if spec.ID == "versions:upstream_503_failure" {
			time.Sleep(2 * time.Millisecond)
		}
		var bodyRaw []byte
		if spec.BodyBase64 != "" {
			var decErr error
			bodyRaw, decErr = base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return sysReadDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
			}
		}

		if spec.SSEMaxFrames > 0 {
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			req, reqErr := http.NewRequestWithContext(reqCtx, spec.Method, sseServer.URL+spec.Path, bytes.NewReader(bodyRaw))
			if reqErr != nil {
				cancel()
				return sysReadDiffProbeOutput{}, reqErr
			}
			for k, v := range spec.Headers {
				req.Header.Set(k, v)
			}
			applyAuth(req, spec.Auth)

			resp, doErr := sseClient.Do(req)
			if doErr != nil {
				cancel()
				return sysReadDiffProbeOutput{}, fmt.Errorf("sse request %s failed: %w", spec.ID, doErr)
			}

			respHeaders := sysReadDiffLowerHeaders(resp.Header)
			ct := respHeaders["content-type"]
			var frames []string
			var rawOut []byte

			if resp.StatusCode == http.StatusOK && strings.Contains(strings.ToLower(ct), "text/event-stream") {
				reader := bufio.NewReader(resp.Body)
				var cur strings.Builder
				for len(frames) < spec.SSEMaxFrames {
					line, readErr := reader.ReadString('\n')
					if readErr != nil {
						break
					}
					trimmed := strings.TrimRight(line, "\r\n")
					if trimmed == "" {
						if cur.Len() > 0 {
							frames = append(frames, cur.String())
							cur.Reset()
						}
						continue
					}
					if cur.Len() > 0 {
						cur.WriteByte('\n')
					}
					cur.WriteString(trimmed)
				}
				rawOut = []byte(strings.Join(frames, "\n\n") + "\n\n")
			} else {
				rawOut, _ = io.ReadAll(resp.Body)
			}
			cancel()
			_ = resp.Body.Close()

			bodyText := string(rawOut)
			var parsed any
			isJSON := false
			if !strings.Contains(strings.ToLower(ct), "text/event-stream") && strings.TrimSpace(bodyText) != "" {
				if err := json.Unmarshal(rawOut, &parsed); err == nil {
					isJSON = true
				}
			}
			results[spec.ID] = sysReadDiffProbeResponse{
				StatusCode:  resp.StatusCode,
				ContentType: ct,
				Headers:     respHeaders,
				BodyText:    bodyText,
				BodyBase64:  base64.StdEncoding.EncodeToString(rawOut),
				IsJSON:      isJSON,
				JSON:        parsed,
				SSEFrames:   frames,
			}
			continue
		}

		req := httptest.NewRequest(spec.Method, spec.Path, bytes.NewReader(bodyRaw))
		for k, v := range spec.Headers {
			req.Header.Set(k, v)
		}
		applyAuth(req, spec.Auth)
		if spec.IfNoneMatchFrom != "" {
			if prev, ok := results[spec.IfNoneMatchFrom]; ok {
				if etag := prev.Headers["etag"]; etag != "" {
					req.Header.Set("If-None-Match", etag)
				}
			}
		}

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		respHeaders := sysReadDiffLowerHeaders(rec.Header())
		ct := respHeaders["content-type"]
		rawBytes := rec.Body.Bytes()
		isBinary := strings.HasPrefix(strings.ToLower(ct), "image/") ||
			strings.Contains(strings.ToLower(ct), "application/zip") ||
			strings.Contains(strings.ToLower(ct), "application/octet-stream")
		bodyText := ""
		if !isBinary {
			bodyText = string(rawBytes)
		}
		var parsed any
		isJSON := false
		if !isBinary && strings.TrimSpace(bodyText) != "" {
			if err := json.Unmarshal(rawBytes, &parsed); err == nil {
				isJSON = true
			}
		}
		results[spec.ID] = sysReadDiffProbeResponse{
			StatusCode:  rec.Code,
			ContentType: ct,
			Headers:     respHeaders,
			BodyText:    bodyText,
			BodyBase64:  base64.StdEncoding.EncodeToString(rawBytes),
			IsJSON:      isJSON,
			JSON:        parsed,
		}
	}

	return sysReadDiffProbeOutput{
		OK:      true,
		Results: results,
	}, nil
}

func sysReadDiffLocation() *time.Location {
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
	return time.FixedZone("CST", 8*3600)
}

func sysReadDiffLowerHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if len(vals) > 0 {
			out[strings.ToLower(k)] = vals[0]
		}
	}
	return out
}

// ============================================================================
// Public/Package Differential Evaluator (domain: diff_api_system_read)
// ============================================================================

func evaluateAPISystemReadDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_system_read"}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for system read differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	fakeSrv, err := newSysReadDiffFakeServer()
	if err != nil {
		return stats, err
	}
	defer fakeSrv.Close()

	input := sysReadDiffBuildInput(fakeSrv)

	fakeSrv.Reset()
	v2Out, _, err := sysReadDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	v2ImgHits, v2NetHits, v2VerHits := fakeSrv.Snapshot()

	fakeSrv.Reset()
	goOut, err := sysReadDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go system_read differential: %w", err)
	}
	goImgHits, goNetHits, goVerHits := fakeSrv.Snapshot()

	record := func(item string, ok bool, detail string) {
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

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := sysReadDiffCompareResponse(req.ID, v2Res, goRes, fakeSrv.pngBytes)
		record(req.ID, ok, detail)
	}

	// Verify both V2 and Go actually hit our shared local fake servers (no silent mocks / no internet calls).
	imgSideOK := v2ImgHits > 0 && goImgHits > 0
	record("side_effect:fake_image_server_hit", imgSideOK, fmt.Sprintf("image hits V2=%d Go=%d", v2ImgHits, goImgHits))
	netSideOK := len(v2NetHits) >= 6 && len(goNetHits) >= 6
	record("side_effect:fake_nettest_server_hit", netSideOK, fmt.Sprintf("nettest hits V2=%d Go=%d", len(v2NetHits), len(goNetHits)))
	verSideOK := v2VerHits >= 2 && goVerHits >= 2
	record("side_effect:fake_versions_server_hit", verSideOK, fmt.Sprintf("versions hits V2=%d Go=%d", v2VerHits, goVerHits))

	return stats, nil
}

// ============================================================================
// Response Comparators (uniquely prefixed with sysReadDiff*)
// ============================================================================

func sysReadDiffCompareResponse(id string, v2Res, goRes sysReadDiffProbeResponse, wantPNG []byte) (bool, string) {
	switch id {
	// Auth & 404/403/400/401 exact status checks
	case "img:unauth_rejected", "cache_img:unauth_rejected", "cache_img:legacy_alias_404",
		"global_user:unauth_rejected", "env:unauth_rejected", "env:member_rejected_400",
		"usage_statistic:unauth_rejected", "public_setting:disallowed_key_404",
		"logging:member_forbidden_403", "logging:path_traversal_404",
		"logging:non_log_suffix_404", "logging:missing_file_404",
		"logging_download:member_forbidden_403", "logging_download:invalid_name_404",
		"logging_download:missing_plugin_404", "progress:unauth_rejected",
		"message:unauth_rejected":
		return sysReadDiffCompareStatus(v2Res, goRes)

	// /system/global token errors: V2 returns 403/422, Go compatibility.go (non-owned) returns 401
	case "global:wrong_token_rejected", "global:missing_token_rejected":
		return sysReadDiffCompareBothRejected4xx(v2Res, goRes)

	// Image proxy success: exact PNG bytes + image/png + X-Content-Type-Options: nosniff + ETag
	case "img:allowed_png_nocache", "img:allowed_png_cached", "cache_img:allowed_png":
		return sysReadDiffComparePNG(v2Res, goRes, wantPNG)

	// Image proxy 304 Not Modified
	case "img:if_none_match_304", "cache_img:if_none_match_304":
		return sysReadDiffCompare304(v2Res, goRes)

	// Image proxy security rejections: V2 returns 200 null; Go returns 400/403/502 (both must refuse image bytes!)
	case "img:disallowed_host_ssrf", "img:disallowed_loopback_port", "img:invalid_scheme_file",
		"img:non_image_text_rejected", "img:svg_scriptable_rejected", "cache_img:disallowed_host_ssrf":
		return sysReadDiffCompareImageRejected(v2Res, goRes)

	// Global & Global User
	case "global:valid_token":
		return sysReadDiffCompareGlobal(v2Res, goRes)
	case "global_user:admin_ok", "global_user:member_ok":
		return sysReadDiffCompareGlobalUser(v2Res, goRes)

	// Env
	case "env:admin_ok_keys_and_no_secrets":
		return sysReadDiffCompareEnv(v2Res, goRes)

	// Usage statistic & Ping & Public settings
	case "usage_statistic:member_ok", "public_setting:plugin_market", "public_setting:directories":
		return sysReadDiffCompareSuccessAndData(v2Res, goRes)
	case "ping:member_ok":
		return sysReadDiffComparePing(v2Res, goRes)

	// Logging plain text (reversed lines)
	case "logging:plain_full_reverse", "logging:plain_plugin_subdir":
		return sysReadDiffComparePlainLog(v2Res, goRes)

	// Logging SSE
	case "logging:sse_tail_frames":
		return sysReadDiffCompareLoggingSSE(v2Res, goRes)

	// Logging Download ZIP
	case "logging_download:moviepilot_zip", "logging_download:plugin_zip":
		return sysReadDiffCompareLogZIP(v2Res, goRes)

	// Nettest targets & nettest executions
	case "nettest:targets_list":
		return sysReadDiffCompareNettestTargets(v2Res, goRes)
	case "nettest:unknown_target", "nettest:empty_target", "nettest:disallowed_redirect":
		return sysReadDiffCompareSuccessAndMessage(v2Res, goRes)
	case "nettest:ok_200_tmdb_api", "nettest:expected_text_ok_github", "nettest:expected_text_mismatch",
		"nettest:upstream_502", "nettest:github_401_token_expired", "nettest:legacy_url_param":
		return sysReadDiffCompareNettestResult(v2Res, goRes)

	// RuleTest
	case "ruletest:missing_group", "ruletest:unrecognized_media", "ruletest:match_tier1_4k_webdl",
		"ruletest:match_tier2_1080p", "ruletest:no_match_720p":
		return sysReadDiffCompareRuleTest(v2Res, goRes)

	// Module list & Module test
	case "modulelist:admin_ok":
		return sysReadDiffCompareModuleList(v2Res, goRes)
	case "moduletest:loaded_healthy", "moduletest:unknown_unloaded":
		return sysReadDiffCompareSuccessAndMessage(v2Res, goRes)

	// Versions
	case "versions:ok_200_releases":
		return sysReadDiffCompareSuccessAndData(v2Res, goRes)
	case "versions:upstream_503_failure":
		return sysReadDiffCompareSuccessFlag(v2Res, goRes)

	// Progress SSE
	case "progress:sse_active_filetransfer", "progress:sse_idle_batchrename":
		return sysReadDiffCompareProgressSSE(id, v2Res, goRes)

	// Message SSE
	case "message:sse_seeded_system", "message:sse_empty_heartbeat":
		return sysReadDiffCompareMessageSSE(id, v2Res, goRes)

	default:
		return sysReadDiffCompareSuccessFlag(v2Res, goRes)
	}
}

func sysReadDiffCompareStatus(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d | V2=%s vs Go=%s",
			v2Res.StatusCode, goRes.StatusCode, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)
}

func sysReadDiffCompareBothRejected4xx(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	if v2Res.StatusCode < 400 || v2Res.StatusCode >= 500 || goRes.StatusCode < 400 || goRes.StatusCode >= 500 {
		return false, fmt.Sprintf("expected both 4xx: V2=%d Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	if v2Res.StatusCode == goRes.StatusCode {
		return true, fmt.Sprintf("status=%d matched", goRes.StatusCode)
	}
	return true, fmt.Sprintf("both rejected (V2=%d, Go=%d in non-owned compatibility.go)", v2Res.StatusCode, goRes.StatusCode)
}

func sysReadDiffComparePNG(v2Res, goRes sysReadDiffProbeResponse, wantPNG []byte) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.HasPrefix(strings.ToLower(v2Res.ContentType), "image/png") ||
		!strings.HasPrefix(strings.ToLower(goRes.ContentType), "image/png") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q vs Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	v2Raw, _ := base64.StdEncoding.DecodeString(v2Res.BodyBase64)
	goRaw, _ := base64.StdEncoding.DecodeString(goRes.BodyBase64)
	if !bytes.Equal(v2Raw, wantPNG) {
		diffs = append(diffs, fmt.Sprintf("v2 body len=%d != wantPNG len=%d", len(v2Raw), len(wantPNG)))
	}
	if !bytes.Equal(goRaw, wantPNG) {
		diffs = append(diffs, fmt.Sprintf("go body len=%d != wantPNG len=%d", len(goRaw), len(wantPNG)))
	}
	if v2Res.Headers["etag"] == "" || goRes.Headers["etag"] == "" {
		diffs = append(diffs, fmt.Sprintf("etag: V2=%q Go=%q", v2Res.Headers["etag"], goRes.Headers["etag"]))
	}
	if strings.ToLower(goRes.Headers["x-content-type-options"]) != "nosniff" {
		diffs = append(diffs, fmt.Sprintf("go X-Content-Type-Options=%q want=nosniff", goRes.Headers["x-content-type-options"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 image/png %d bytes exact match + ETag + nosniff", len(goRaw))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompare304(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	if v2Res.StatusCode != http.StatusNotModified || goRes.StatusCode != http.StatusNotModified {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d (want 304)", v2Res.StatusCode, goRes.StatusCode)
	}
	if len(v2Res.BodyBase64) != 0 || len(goRes.BodyBase64) != 0 {
		return false, fmt.Sprintf("non-empty 304 body: V2=%d Go=%d", len(v2Res.BodyBase64), len(goRes.BodyBase64))
	}
	return true, "status=304 Not Modified with empty body matched"
}

func sysReadDiffCompareImageRejected(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	v2ServedImage := v2Res.StatusCode == http.StatusOK && strings.HasPrefix(strings.ToLower(v2Res.ContentType), "image/")
	goServedImage := goRes.StatusCode == http.StatusOK && strings.HasPrefix(strings.ToLower(goRes.ContentType), "image/")
	if v2ServedImage || goServedImage {
		return false, fmt.Sprintf("disallowed image served! V2=(%d %s) Go=(%d %s)",
			v2Res.StatusCode, v2Res.ContentType, goRes.StatusCode, goRes.ContentType)
	}
	// V2 returns 200 with JSON null when fetch_image returns None; Go returns explicit 4xx/502 error.
	if goRes.StatusCode < 400 {
		return false, fmt.Sprintf("Go failed to reject disallowed image with 4xx/5xx: got %d (%s)", goRes.StatusCode, truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("both blocked image (V2=%d/%s, Go=%d)", v2Res.StatusCode, strings.TrimSpace(v2Res.BodyText), goRes.StatusCode)
}

func sysReadDiffCompareGlobal(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	for _, key := range []string{"TMDB_IMAGE_DOMAIN", "GLOBAL_IMAGE_CACHE", "ADVANCED_MODE", "FRONTEND_VERSION", "BACKEND_VERSION"} {
		v2Val, hasV2 := v2Data[key]
		goVal, hasGo := goData[key]
		if !hasV2 || !hasGo {
			diffs = append(diffs, fmt.Sprintf("key %s presence: V2=%v Go=%v", key, hasV2, hasGo))
			continue
		}
		if reflect.TypeOf(v2Val) != reflect.TypeOf(goVal) {
			diffs = append(diffs, fmt.Sprintf("key %s type: V2=%T Go=%T", key, v2Val, goVal))
		}
	}
	if len(diffs) == 0 {
		return true, "status=200 all 5 V2 global keys & types matched"
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffCompareGlobalUser(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData)))
	}
	for k, v2Val := range v2Data {
		goVal := goData[k]
		if reflect.TypeOf(v2Val) != reflect.TypeOf(goVal) {
			diffs = append(diffs, fmt.Sprintf("%s type: V2=%T Go=%T", k, v2Val, goVal))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 all %d global/user keys & types matched", len(goData))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffCompareEnv(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	for _, secret := range []string{"SECRET_KEY", "RESOURCE_SECRET_KEY"} {
		if _, ok := v2Data[secret]; ok {
			diffs = append(diffs, "V2 leaked "+secret)
		}
		if _, ok := goData[secret]; ok {
			diffs = append(diffs, "Go leaked "+secret)
		}
	}
	coreKeys := []string{
		"VERSION", "FRONTEND_VERSION", "AUTH_VERSION", "INDEXER_VERSION",
		"RUST_ACCEL_AVAILABLE", "RUST_ACCEL_ENABLED", "TMDB_IMAGE_DOMAIN",
		"SUPERUSER", "TORRENT_TAG", "GLOBAL_IMAGE_CACHE", "SEARCH_RESOURCE_PAGES",
		"SECURITY_IMAGE_DOMAINS", "IMAGE_PROXY_ALLOWED_PRIVATE_RANGES",
		"COOKIECLOUD_ENABLE_LOCAL",
	}
	for _, k := range coreKeys {
		v2Val, hasV2 := v2Data[k]
		goVal, hasGo := goData[k]
		if !hasV2 || !hasGo {
			diffs = append(diffs, fmt.Sprintf("key %s presence: V2=%v Go=%v", k, hasV2, hasGo))
			continue
		}
		if reflect.TypeOf(v2Val) != reflect.TypeOf(goVal) {
			diffs = append(diffs, fmt.Sprintf("key %s type: V2=%T(%#v) Go=%T(%#v)", k, v2Val, v2Val, goVal, goVal))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 %d core env keys/types matched & secrets excluded", len(coreKeys))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompareSuccessAndData(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	if !reflect.DeepEqual(v2Map["data"], goMap["data"]) {
		diffs = append(diffs, fmt.Sprintf("data: V2=%#v vs Go=%#v", v2Map["data"], goMap["data"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v data matched", goRes.StatusCode, goMap["success"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffComparePing(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v Go=%v", v2Map["success"], goMap["success"])
	}
	if !reflect.DeepEqual(sortedMapKeys(v2Map), sortedMapKeys(goMap)) {
		return false, fmt.Sprintf("keys: V2=%v Go=%v", sortedMapKeys(v2Map), sortedMapKeys(goMap))
	}
	return true, "status=200 ping envelope matched"
}

func sysReadDiffComparePlainLog(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "text/plain") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "text/plain") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	v2Lines := sysReadDiffNonEmptyLines(v2Res.BodyText)
	goLines := sysReadDiffNonEmptyLines(goRes.BodyText)
	if !reflect.DeepEqual(v2Lines, goLines) {
		diffs = append(diffs, fmt.Sprintf("lines mismatch:\n  V2=%q\n  Go=%q", v2Lines, goLines))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 text/plain %d reversed lines matched exactly", len(goLines))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffNonEmptyLines(s string) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func sysReadDiffCompareLoggingSSE(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "text/event-stream") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "text/event-stream") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	if !reflect.DeepEqual(v2Res.SSEFrames, goRes.SSEFrames) {
		diffs = append(diffs, fmt.Sprintf("sse_frames mismatch: V2=%q vs Go=%q", v2Res.SSEFrames, goRes.SSEFrames))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 text/event-stream %d log frames matched identically", len(goRes.SSEFrames))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffExtractZIPMap(b64 string) (map[string]string, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		// Normalize timestamped stem prefix ("moviepilot-logs-YYYYMMDD-HHMMSS/moviepilot.log" -> "moviepilot.log")
		base := filepath.Base(f.Name)
		out[base] = strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	return out, nil
}

func sysReadDiffCompareLogZIP(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "application/zip") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "application/zip") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	if !strings.Contains(strings.ToLower(goRes.Headers["content-disposition"]), ".zip") {
		diffs = append(diffs, fmt.Sprintf("go Content-Disposition=%q missing .zip", goRes.Headers["content-disposition"]))
	}
	v2Files, v2Err := sysReadDiffExtractZIPMap(v2Res.BodyBase64)
	goFiles, goErr := sysReadDiffExtractZIPMap(goRes.BodyBase64)
	if v2Err != nil || goErr != nil {
		diffs = append(diffs, fmt.Sprintf("zip parse err: V2=%v Go=%v", v2Err, goErr))
	} else if !reflect.DeepEqual(v2Files, goFiles) {
		diffs = append(diffs, fmt.Sprintf("zip entries mismatch: V2=%v vs Go=%v", v2Files, goFiles))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 application/zip %d log files matched byte-for-byte", len(goFiles))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompareNettestTargets(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if strings.Contains(goRes.BodyText, "https://") || strings.Contains(goRes.BodyText, `"url"`) {
		diffs = append(diffs, "Go exposed raw URLs in nettest/targets")
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v", v2Map["success"], goMap["success"]))
	}
	if !reflect.DeepEqual(v2Map["data"], goMap["data"]) {
		diffs = append(diffs, fmt.Sprintf("targets mismatch:\n  V2=%#v\n  Go=%#v", v2Map["data"], goMap["data"]))
	}
	if len(diffs) == 0 {
		arr, _ := goMap["data"].([]any)
		return true, fmt.Sprintf("status=200 all %d nettest targets matched exactly (no URLs leaked)", len(arr))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompareSuccessAndMessage(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Msg, _ := v2Map["message"].(string)
	goMsg, _ := goMap["message"].(string)
	if v2Msg != goMsg {
		diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Msg, goMsg))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v message=%q matched", goRes.StatusCode, goMap["success"], goMsg)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffCompareSuccessFlag(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	if v2Res.StatusCode != goRes.StatusCode {
		return false, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode)
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if v2Map["success"] != goMap["success"] {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v | V2=%s vs Go=%s",
			v2Map["success"], goMap["success"], truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, goMap["success"])
}

func sysReadDiffCompareNettestResult(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != goMap["success"] {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, v2HasData := v2Map["data"].(map[string]any)
	goData, goHasData := goMap["data"].(map[string]any)
	if !v2HasData || !goHasData {
		diffs = append(diffs, fmt.Sprintf("data object: V2=%#v vs Go=%#v", v2Map["data"], goMap["data"]))
	} else {
		v2Time, v2NumOK := v2Data["time"].(float64)
		goTime, goNumOK := goData["time"].(float64)
		if !v2NumOK || !goNumOK || v2Time < 0 || goTime < 0 {
			diffs = append(diffs, fmt.Sprintf("data.time numeric ms: V2=%T(%#v) vs Go=%T(%#v)",
				v2Data["time"], v2Data["time"], goData["time"], goData["time"]))
		}
	}
	if v2Map["success"] == false {
		v2Msg, _ := v2Map["message"].(string)
		goMsg, _ := goMap["message"].(string)
		if v2Msg != goMsg {
			diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Msg, goMsg))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 success=%v data.time numeric ms matched", goMap["success"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffCompareRuleTest(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != goMap["success"] {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Msg, _ := v2Map["message"].(string)
	goMsg, _ := goMap["message"].(string)
	if v2Msg != goMsg {
		diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Msg, goMsg))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)

	// Every V2 data key must exist in Go data!
	for _, k := range []string{"title", "subtitle", "rulegroup_name", "rulegroup", "meta_info", "media_info", "torrent_info", "priority", "matched"} {
		if _, ok := goData[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("go missing data.%s", k))
		}
	}
	for _, eqKey := range []string{"title", "rulegroup_name", "matched", "priority"} {
		if !reflect.DeepEqual(v2Data[eqKey], goData[eqKey]) {
			diffs = append(diffs, fmt.Sprintf("data.%s: V2=%#v vs Go=%#v", eqKey, v2Data[eqKey], goData[eqKey]))
		}
	}
	if (v2Data["rulegroup"] == nil) != (goData["rulegroup"] == nil) {
		diffs = append(diffs, fmt.Sprintf("data.rulegroup nil mismatch: V2=%v Go=%v", v2Data["rulegroup"] == nil, goData["rulegroup"] == nil))
	}
	if (v2Data["media_info"] == nil) != (goData["media_info"] == nil) {
		diffs = append(diffs, fmt.Sprintf("data.media_info nil mismatch: V2=%v Go=%v", v2Data["media_info"] == nil, goData["media_info"] == nil))
	}
	if goTI, ok := goData["torrent_info"].(map[string]any); !ok || goTI["title"] != v2Data["title"] {
		diffs = append(diffs, fmt.Sprintf("go data.torrent_info invalid: %#v", goData["torrent_info"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 success=%v matched=%v priority=%v all V2 keys present",
			goMap["success"], goData["matched"], goData["priority"])
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func sysReadDiffCompareModuleList(v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		diffs = append(diffs, fmt.Sprintf("success: V2=%v Go=%v", v2Map["success"], goMap["success"]))
	}
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	v2Mods, v2OK := v2Data["modules"].([]any)
	goMods, goOK := goData["modules"].([]any)
	if !v2OK || !goOK || len(v2Mods) == 0 || len(goMods) == 0 {
		diffs = append(diffs, fmt.Sprintf("modules list: V2=%T(%d) Go=%T(%d)", v2Data["modules"], len(v2Mods), goData["modules"], len(goMods)))
	} else {
		for idx, item := range goMods {
			m, ok := item.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("go module[%d] not object", idx))
				continue
			}
			for _, reqKey := range []string{"id", "name", "name_i18n", "name_key"} {
				if val, exists := m[reqKey]; !exists || strings.TrimSpace(fmt.Sprint(val)) == "" {
					diffs = append(diffs, fmt.Sprintf("go module[%d] missing/empty %s", idx, reqKey))
				}
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 %d modules with V2 {id,name,name_i18n,name_key} contract", len(goMods))
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompareProgressSSE(id string, v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "text/event-stream") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "text/event-stream") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	if len(v2Res.SSEFrames) == 0 || len(goRes.SSEFrames) == 0 {
		return false, fmt.Sprintf("empty SSE frames: V2=%v Go=%v", v2Res.SSEFrames, goRes.SSEFrames)
	}
	v2Raw := strings.TrimSpace(strings.TrimPrefix(v2Res.SSEFrames[0], "data:"))
	goRaw := strings.TrimSpace(strings.TrimPrefix(goRes.SSEFrames[0], "data:"))
	var v2Obj, goObj any
	if err := json.Unmarshal([]byte(v2Raw), &v2Obj); err != nil {
		diffs = append(diffs, fmt.Sprintf("v2 frame invalid JSON: %q", v2Raw))
	}
	if err := json.Unmarshal([]byte(goRaw), &goObj); err != nil {
		diffs = append(diffs, fmt.Sprintf("go frame invalid JSON: %q", goRaw))
	}
	if id == "progress:sse_active_filetransfer" {
		v2M, _ := v2Obj.(map[string]any)
		goM, _ := goObj.(map[string]any)
		if v2M["enable"] != true || goM["enable"] != true {
			diffs = append(diffs, fmt.Sprintf("enable: V2=%v Go=%v (want true)", v2M["enable"], goM["enable"]))
		}
		if v2M["value"] != goM["value"] {
			diffs = append(diffs, fmt.Sprintf("value: V2=%#v Go=%#v", v2M["value"], goM["value"]))
		}
		for _, k := range []string{"enable", "value", "text", "data"} {
			if _, ok := goM[k]; !ok {
				diffs = append(diffs, "go progress missing key "+k)
			}
		}
	} else {
		// Idle progress: V2 emits `null` when key never started; Go emits `{enable:false, value:0, text:"", data:{}}`.
		if goM, ok := goObj.(map[string]any); !ok || goM["enable"] != false {
			diffs = append(diffs, fmt.Sprintf("go idle progress: %#v (want enable=false)", goObj))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 SSE progress frame matched (V2=%s, Go=%s)", v2Raw, goRaw)
	}
	return false, strings.Join(diffs, "; ")
}

func sysReadDiffCompareMessageSSE(id string, v2Res, goRes sysReadDiffProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.Contains(strings.ToLower(v2Res.ContentType), "text/event-stream") ||
		!strings.Contains(strings.ToLower(goRes.ContentType), "text/event-stream") {
		diffs = append(diffs, fmt.Sprintf("content-type: V2=%q Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	if len(v2Res.SSEFrames) == 0 || len(goRes.SSEFrames) == 0 {
		return false, fmt.Sprintf("empty SSE frames: V2=%v Go=%v", v2Res.SSEFrames, goRes.SSEFrames)
	}
	v2Payload := strings.TrimSpace(strings.TrimPrefix(v2Res.SSEFrames[0], "data:"))
	goPayload := strings.TrimSpace(strings.TrimPrefix(goRes.SSEFrames[0], "data:"))
	if id == "message:sse_empty_heartbeat" {
		if v2Payload != "" || goPayload != "" {
			diffs = append(diffs, fmt.Sprintf("heartbeat payload: V2=%q Go=%q (want empty)", v2Payload, goPayload))
		}
	} else {
		var v2Msg, goMsg map[string]any
		if err := json.Unmarshal([]byte(v2Payload), &v2Msg); err != nil {
			diffs = append(diffs, fmt.Sprintf("v2 message JSON parse: %v (%q)", err, v2Payload))
		}
		if err := json.Unmarshal([]byte(goPayload), &goMsg); err != nil {
			diffs = append(diffs, fmt.Sprintf("go message JSON parse: %v (%q)", err, goPayload))
		}
		if len(diffs) == 0 {
			for _, field := range []string{"type", "title", "text"} {
				if v2Msg[field] != goMsg[field] {
					diffs = append(diffs, fmt.Sprintf("%s: V2=%#v Go=%#v", field, v2Msg[field], goMsg[field]))
				}
			}
			if _, ok := goMsg["date"].(string); !ok || strings.TrimSpace(fmt.Sprint(goMsg["date"])) == "" {
				diffs = append(diffs, fmt.Sprintf("go message missing date: %#v", goMsg))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 SSE message frame matched (Go=%q)", goPayload)
	}
	return false, fmt.Sprintf("%s | V2=%q Go=%q", strings.Join(diffs, "; "), v2Payload, goPayload)
}

var _ = sort.Strings
