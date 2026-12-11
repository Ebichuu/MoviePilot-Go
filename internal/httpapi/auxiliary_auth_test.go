package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
)

type auxTestUserStore struct {
	mu     sync.Mutex
	nextID int64
	byName map[string]auth.User
	byID   map[int64]auth.User
}

func newAuxTestUserStore() *auxTestUserStore {
	return &auxTestUserStore{
		nextID: 1,
		byName: make(map[string]auth.User),
		byID:   make(map[int64]auth.User),
	}
}

func (s *auxTestUserStore) UserByName(_ context.Context, username string) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byName[username]
	if !ok {
		return auth.User{}, pgx.ErrNoRows
	}
	return u, nil
}

func (s *auxTestUserStore) UserByID(_ context.Context, id int64) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return auth.User{}, pgx.ErrNoRows
	}
	return u, nil
}

func (s *auxTestUserStore) CreateUser(_ context.Context, username, passwordHash string, superUser bool, permissions map[string]any) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byName[username]; exists {
		return auth.User{}, pgx.ErrNoRows
	}
	id := s.nextID
	s.nextID++
	u := auth.User{
		ID:          id,
		Username:    username,
		Password:    passwordHash,
		SuperUser:   superUser,
		Permissions: permissions,
	}
	s.byName[username] = u
	s.byID[id] = u
	return u, nil
}

type fakeAuxiliaryAuthenticator struct {
	mu      sync.Mutex
	calls   int
	handler func(username, password string) (AuxiliaryAuthResult, bool)
}

func (f *fakeAuxiliaryAuthenticator) AuthenticateAuxiliary(_ context.Context, username, password string) (AuxiliaryAuthResult, bool) {
	f.mu.Lock()
	f.calls++
	fn := f.handler
	f.mu.Unlock()
	if fn == nil {
		return AuxiliaryAuthResult{}, false
	}
	return fn(username, password)
}

type auxTestEnvSettings struct {
	mu   sync.RWMutex
	vals map[string]any
}

func (e *auxTestEnvSettings) Snapshot() map[string]any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make(map[string]any, len(e.vals))
	for k, v := range e.vals {
		out[k] = v
	}
	return out
}

func (e *auxTestEnvSettings) Update(_ context.Context, updates map[string]any) (map[string]config.EnvironmentUpdateResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	results := make(map[string]config.EnvironmentUpdateResult, len(updates))
	for k, v := range updates {
		e.vals[k] = v
		results[k] = config.EnvironmentUpdateResult{Changed: true}
	}
	return results, nil
}

type auxTestConfigStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newAuxTestConfigStore() *auxTestConfigStore {
	return &auxTestConfigStore{data: make(map[string][]byte)}
}

func (s *auxTestConfigStore) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.data[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	if dest == nil {
		return true, nil
	}
	return true, json.Unmarshal(raw, dest)
}

func (s *auxTestConfigStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

func TestLoginAuxiliaryAuthLifecycle(t *testing.T) {
	t.Parallel()

	userStore := newAuxTestUserStore()
	cfgStore := newAuxTestConfigStore()
	adminHash, err := auth.HashPassword("AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := userStore.CreateUser(context.Background(), "admin", adminHash, true, map[string]any{}); err != nil {
		t.Fatal(err)
	}

	disabledHash, _ := auth.HashPassword("DisabledPass123!")
	disabledUser, err := userStore.CreateUser(context.Background(), "disabled_member", disabledHash, false, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	inactive := false
	_ = cfgStore.SetSetting(context.Background(), userProfileMetaKeyPrefix+"2", userProfileMeta{IsActive: &inactive}, false)
	_ = disabledUser

	mfaHash, _ := auth.HashPassword("LocalPassDifferent!")
	mfaUser, err := userStore.CreateUser(context.Background(), "mfa_emby", mfaHash, false, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	active := true
	_ = cfgStore.SetSetting(context.Background(), userProfileMetaKeyPrefix+"3", userProfileMeta{IsActive: &active}, false)
	otpSecret := "JBSWY3DPEHPK3PXP"
	_ = cfgStore.SetSetting(context.Background(), "UserMFA:"+mfaUser.Username, mfaRecord{Secret: otpSecret, Enabled: true}, true)

	auxAuth := &fakeAuxiliaryAuthenticator{
		handler: func(username, password string) (AuxiliaryAuthResult, bool) {
			switch {
			case username == "family@plex.test" && password == "PlexPass!":
				return AuxiliaryAuthResult{Username: "plex_family", Channel: "Plex", Service: "HomePlex", Token: "plex-tok"}, true
			case username == "disabled@plex.test" && password == "PlexPass!":
				return AuxiliaryAuthResult{Username: "disabled_member", Channel: "Plex", Service: "HomePlex", Token: "plex-tok"}, true
			case username == "disabled_member" && password == "EmbyPass!":
				return AuxiliaryAuthResult{Username: "disabled_member", Channel: "Emby", Service: "HomeEmby", Token: "emby-tok"}, true
			case username == "mfa_emby" && password == "EmbyPass!":
				return AuxiliaryAuthResult{Username: "mfa_emby", Channel: "Emby", Service: "HomeEmby", Token: "emby-tok"}, true
			default:
				return AuxiliaryAuthResult{}, false
			}
		},
	}

	envSettings := &auxTestEnvSettings{vals: map[string]any{"AUXILIARY_AUTH_ENABLE": false}}
	authSvc := auth.NewService(userStore, "aux-jwt-secret-key-32-bytes-long!", "aux-res-secret-key-32-bytes-long!", time.Hour)
	router := NewRouter(Dependencies{
		Config:                 config.Config{MaxRequestBody: 1 << 20},
		Users:                  userStore,
		Auth:                   authSvc,
		UserConfigs:            cfgStore,
		EnvironmentSettings:    envSettings,
		AuxiliaryAuthenticator: auxAuth,
	})

	doLogin := func(username, password, otp string) *httptest.ResponseRecorder {
		form := url.Values{"username": {username}, "password": {password}}
		if otp != "" {
			form.Set("otp_password", otp)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("disabled AUXILIARY_AUTH_ENABLE never calls media server", func(t *testing.T) {
		rec := doLogin("family@plex.test", "PlexPass!", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
		if auxAuth.calls != 0 {
			t.Fatalf("auxAuth.calls = %d, want 0 when disabled", auxAuth.calls)
		}
	})

	// Enable AUXILIARY_AUTH_ENABLE dynamically without restart.
	_, _ = envSettings.Update(context.Background(), map[string]any{"AUXILIARY_AUTH_ENABLE": true})

	t.Run("Plex email login auto-creates local active non-superuser account", func(t *testing.T) {
		rec := doLogin("family@plex.test", "PlexPass!", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode login response: %v", err)
		}
		if resp["user_name"] != "plex_family" || resp["super_user"] != false || resp["access_token"] == "" {
			t.Fatalf("unexpected login response: %+v", resp)
		}
		created, err := userStore.UserByName(context.Background(), "plex_family")
		if err != nil {
			t.Fatalf("auto-created user not persisted: %v", err)
		}
		if created.SuperUser || created.Password == "" {
			t.Fatalf("unexpected auto-created user: %+v", created)
		}
		// Local login with the Plex password must NOT work because a random password hash was stored (V2 parity).
		if _, err := authSvc.Authenticate(context.Background(), "plex_family", "PlexPass!"); err == nil {
			t.Fatal("auto-created user should store a random password hash, not the media server password")
		}
		// Subsequent login reuses the same user ID without creating a duplicate.
		rec2 := doLogin("family@plex.test", "PlexPass!", "")
		if rec2.Code != http.StatusOK {
			t.Fatalf("second login status = %d, want 200", rec2.Code)
		}
		var resp2 map[string]any
		_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
		if int64(resp2["user_id"].(float64)) != created.ID {
			t.Fatalf("second login user_id = %v, want %d", resp2["user_id"], created.ID)
		}
	})

	t.Run("disabled local user is rejected before calling external media server", func(t *testing.T) {
		beforeCalls := auxAuth.calls
		rec := doLogin("disabled_member", "EmbyPass!", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
		if auxAuth.calls != beforeCalls {
			t.Fatalf("auxAuth was called for disabled local user (before=%d after=%d)", beforeCalls, auxAuth.calls)
		}
	})

	t.Run("Plex email resolving to disabled local user is rejected", func(t *testing.T) {
		rec := doLogin("disabled@plex.test", "PlexPass!", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("auxiliary auth still enforces MFA OTP for existing user", func(t *testing.T) {
		rec := doLogin("mfa_emby", "EmbyPass!", "")
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("X-MFA-Required") != "true" {
			t.Fatalf("expected 401 + X-MFA-Required=true, got %d header=%q body=%s",
				rec.Code, rec.Header().Get("X-MFA-Required"), rec.Body.String())
		}
		code := mfaCodeAt(otpSecret, time.Now().Unix()/30)
		recOK := doLogin("mfa_emby", "EmbyPass!", code)
		if recOK.Code != http.StatusOK {
			t.Fatalf("expected 200 with valid OTP after auxiliary auth, got %d body=%s", recOK.Code, recOK.Body.String())
		}
	})
}
