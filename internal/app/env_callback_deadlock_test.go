package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
)

type envCallbackTestUserStore struct {
	admin auth.User
}

func (s envCallbackTestUserStore) UserByID(_ context.Context, id int64) (auth.User, error) {
	if id == s.admin.ID {
		return s.admin, nil
	}
	return auth.User{}, os.ErrNotExist
}

func (s envCallbackTestUserStore) UserByName(_ context.Context, username string) (auth.User, error) {
	if username == s.admin.Username {
		return s.admin, nil
	}
	return auth.User{}, os.ErrNotExist
}

type envCallbackTestConfigStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (s *envCallbackTestConfigStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *envCallbackTestConfigStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.data == nil {
		s.data = make(map[string][]byte)
	}
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

// TestPostSystemEnvAllCallbacksNoDeadlock verifies that updating every env key
// that triggers a callback (all 14 V2 CONFIG_WATCH keys + Go runtime sync /
// metadata reload / RSS interval callbacks) via POST /api/v1/system/env never
// deadlocks — even when callbacks re-enter EnvironmentSettings readers and
// concurrent requests hit other endpoints simultaneously.
func TestPostSystemEnvAllCallbacksNoDeadlock(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	cfg := config.Config{
		ConfigDir:            t.TempDir(),
		Location:             loc,
		SubscribeRSSInterval: 30 * time.Minute,
		BootstrapUsername:    "admin",
		TMDBImageDomain:      "image.tmdb.org",
	}

	var envRef atomic.Pointer[config.EnvironmentSettings]
	var rssCallbackCalls atomic.Int64
	var onChangeCalls atomic.Int64
	var metadataReloadCalls atomic.Int64
	var eventCalls atomic.Int64

	envSettings := config.NewEnvironmentSettings(cfg, func(_ context.Context, interval time.Duration) error {
		rssCallbackCalls.Add(1)
		// Deliberately re-enter EnvironmentSettings readers inside onRSSIntervalChange
		// to prove EnvironmentSettings.Update never holds s.mu during callbacks.
		if current := envRef.Load(); current != nil {
			_ = current.GetString("SUBSCRIBE_MODE", jobs.SubscribeModeSpider)
			_ = current.Snapshot()
		}
		if interval < 5*time.Minute {
			return errors.New("interval too short")
		}
		return nil
	})
	envRef.Store(envSettings)

	var watchMu sync.Mutex
	lastFP := schedulerConfigWatchFingerprint(envSettings.Snapshot())
	var scheduleRebuildCalls atomic.Int64
	envSettings.SetOnChange(func(ctx context.Context, snap map[string]any) {
		onChangeCalls.Add(1)
		syncAllRuntimeEnvSettings(ctx, envSettings, nil, nil, nil, nil)
		nextFP := schedulerConfigWatchFingerprint(snap)
		watchMu.Lock()
		changed := nextFP != lastFP
		if changed {
			lastFP = nextFP
		}
		watchMu.Unlock()
		if changed {
			scheduleRebuildCalls.Add(1)
			_ = envSettings.GetString("SUBSCRIBE_MODE", jobs.SubscribeModeSpider)
			_ = envSettings.GetInt("SUBSCRIBE_RSS_INTERVAL", 30)
		}
		_ = envSettings.GetString("PROXY_HOST", "")
	})

	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	users := envCallbackTestUserStore{admin: admin}
	authSvc := auth.NewService(users, "test-jwt-secret", "test-res-secret", time.Hour)
	token, err := authSvc.AccessToken(admin)
	if err != nil {
		t.Fatalf("AccessToken() err = %v", err)
	}

	cfgStore := &envCallbackTestConfigStore{}
	t.Cleanup(func() {
		syncAllRuntimeEnvSettings(context.Background(), config.NewEnvironmentSettings(cfg, nil), nil, nil, nil, nil)
	})
	router := httpapi.NewRouter(httpapi.Dependencies{
		Config:              config.Config{MaxRequestBody: 1 << 20},
		Auth:                authSvc,
		Users:               users,
		UserConfigs:         cfgStore,
		EnvironmentSettings: envSettings,
		ReloadMetadata: func(_ context.Context) error {
			metadataReloadCalls.Add(1)
			_ = envSettings.GetString("TMDB_API_KEY", "")
			_ = envSettings.GetString("PROXY_HOST", "")
			return nil
		},
		PublishEvent: func(_ string, _ string, _ map[string]any) {
			eventCalls.Add(1)
			_ = envSettings.GetString("SUBSCRIBE_MODE", jobs.SubscribeModeSpider)
		},
	})

	srv := httptest.NewServer(router)
	defer srv.Close()

	// Concurrent background readers to exercise RWMutex contention under -race.
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			client := &http.Client{Timeout: 5 * time.Second}
			for {
				select {
				case <-stopReaders:
					return
				default:
					req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/system/env", nil)
					req.Header.Set("Authorization", "Bearer "+token)
					resp, err := client.Do(req)
					if err == nil {
						_ = resp.Body.Close()
					}
					_ = envSettings.GetString("SUBSCRIBE_MODE", jobs.SubscribeModeSpider)
					_ = envSettings.GetBool("BIG_MEMORY_MODE", false)
				}
			}
		}()
	}
	defer func() {
		close(stopReaders)
		readerWG.Wait()
	}()

	// All 14 V2 CONFIG_WATCH keys + Go runtime sync / metadata reload / env callback keys.
	updates := []struct {
		key   string
		value any
	}{
		// 14 V2 CONFIG_WATCH keys
		{"DEV", true},
		{"COOKIECLOUD_INTERVAL", 720},
		{"MEDIASERVER_SYNC_INTERVAL", 12},
		{"SUBSCRIBE_SEARCH", true},
		{"SUBSCRIBE_SEARCH_INTERVAL", 12},
		{"SUBSCRIBE_MODE", "rss"},
		{"SUBSCRIBE_RSS_INTERVAL", 10},
		{"SITEDATA_REFRESH_INTERVAL", 8},
		{"DATA_CLEANUP_ENABLE", true},
		{"DATA_CLEANUP_MESSAGE_DAYS", 60},
		{"DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS", 60},
		{"DATA_CLEANUP_SITE_USERDATA_DAYS", 120},
		{"DATA_CLEANUP_TRANSFER_HISTORY_DAYS", 180},
		{"USAGE_STATISTIC_SHARE", false},
		// Combined mode + interval switch back to spider
		{"SUBSCRIBE_MODE", "spider"},
		{"SUBSCRIBE_RSS_INTERVAL", 30},
		// Go runtime sync & metadata reload callback keys
		{"PROXY_HOST", "http://127.0.0.1:7890"},
		{"TMDB_API_KEY", "test-tmdb-key"},
		{"TMDB_API_DOMAIN", "api.themoviedb.org"},
		{"TMDB_LOCALE", "zh-CN"},
		{"BIG_MEMORY_MODE", true},
		{"META_CACHE_EXPIRE", 48},
		{"RECOGNIZE_SOURCE", "themoviedb"},
		{"FLARESOLVERR_URL", "http://127.0.0.1:8191"},
		{"NO_CACHE_SITE_KEY", "m-team,zmpt"},
		{"SCRAP_SOURCE", "themoviedb"},
		{"SCRAP_FOLLOW_TMDB", false},
		{"TMDB_SCRAP_ORIGINAL_IMAGE", true},
		{"FANART_ENABLE", false},
		{"FANART_LANG", "en,zh"},
		{"LOCAL_EXISTS_SEARCH", false},
		{"SEARCH_MULTIPLE_NAME", true},
		{"MAX_SEARCH_NAME_LIMIT", 5},
		{"TRANSFER_THREADS", 2},
		{"DOWNLOAD_SUBTITLE", false},
		{"GLOBAL_IMAGE_CACHE", true},
		{"GLOBAL_IMAGE_CACHE_DAYS", 14},
		{"RMT_MEDIAEXT", ".mp4,.mkv"},
		{"RMT_SUBEXT", ".srt,.ass"},
		{"RMT_AUDIOEXT", ".mka"},
		{"DOWNLOAD_TMPEXT", ".!qB,.part"},
		{"DEFAULT_SUB", "zh-cn"},
		{"API_TOKEN", "regression-test-api-token"},
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range updates {
		payload, err := json.Marshal(map[string]any{tc.key: tc.value})
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.key, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/system/env", bytes.NewReader(payload))
		if err != nil {
			cancel()
			t.Fatalf("new POST %s: %v", tc.key, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		cancel()
		if err != nil {
			t.Fatalf("POST /api/v1/system/env (%s=%v) failed or timed out (possible deadlock): %v", tc.key, tc.value, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/v1/system/env (%s=%v) status = %d, want 200", tc.key, tc.value, resp.StatusCode)
		}

		// Immediately probe other endpoints within 5s to ensure no lock remains held.
		for _, probePath := range []string{"/api/v1/system/env", "/api/v1/system/global/user", "/api/v1/system/setting/API_TOKEN"} {
			pCtx, pCancel := context.WithTimeout(context.Background(), 5*time.Second)
			pReq, _ := http.NewRequestWithContext(pCtx, http.MethodGet, srv.URL+probePath, nil)
			pReq.Header.Set("Authorization", "Bearer "+token)
			pResp, pErr := client.Do(pReq)
			pCancel()
			if pErr != nil {
				t.Fatalf("GET %s after updating %s timed out or failed: %v", probePath, tc.key, pErr)
			}
			_ = pResp.Body.Close()
			if pResp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s after updating %s status = %d, want 200", probePath, tc.key, pResp.StatusCode)
			}
		}
	}

	if rssCallbackCalls.Load() < 2 {
		t.Fatalf("expected >= 2 RSS interval callback calls, got %d", rssCallbackCalls.Load())
	}
	if scheduleRebuildCalls.Load() < 10 {
		t.Fatalf("expected CONFIG_WATCH rebuilds >= 10, got %d", scheduleRebuildCalls.Load())
	}
	if onChangeCalls.Load() < 20 {
		t.Fatalf("expected onChange calls >= 20, got %d", onChangeCalls.Load())
	}
	if metadataReloadCalls.Load() < 1 {
		t.Fatalf("expected ReloadMetadata calls >= 1, got %d", metadataReloadCalls.Load())
	}
	if eventCalls.Load() < 20 {
		t.Fatalf("expected config.updated event calls >= 20, got %d", eventCalls.Load())
	}
}
