package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

type deletedUserLookupStub struct {
	users map[int64]auth.User
	err   error
}

func (s *deletedUserLookupStub) UserByID(_ context.Context, id int64) (auth.User, error) {
	if s.err != nil {
		return auth.User{}, s.err
	}
	u, ok := s.users[id]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

func (s *deletedUserLookupStub) UserByName(_ context.Context, username string) (auth.User, error) {
	if s.err != nil {
		return auth.User{}, s.err
	}
	for _, u := range s.users {
		if u.Username == username {
			return u, nil
		}
	}
	return auth.User{}, os.ErrNotExist
}

type failingUserConfigStoreStub struct {
	inactiveIDs map[int64]bool
	getErr      error
}

func (s *failingUserConfigStoreStub) GetSetting(_ context.Context, key string, dest any) (bool, error) {
	if s.getErr != nil {
		return false, s.getErr
	}
	for id, inactive := range s.inactiveIDs {
		if inactive && key == userProfileMetaKeyPrefix+strings.TrimSpace(string(rune('0'+id))) {
			if meta, ok := dest.(*userProfileMeta); ok {
				f := false
				meta.IsActive = &f
				return true, nil
			}
		}
	}
	return false, nil
}

func (s *failingUserConfigStoreStub) SetSetting(_ context.Context, _ string, _ any, _ bool) error {
	return nil
}

func TestAuthMiddlewareV2ParityDeletedInactiveAndDBError(t *testing.T) {
	t.Parallel()

	alice := auth.User{ID: 7, Username: "alice", SuperUser: false}
	disabled := auth.User{ID: 8, Username: "disabled", SuperUser: false}
	lookup := &deletedUserLookupStub{
		users: map[int64]auth.User{
			7: alice,
			8: disabled,
		},
	}
	cfgStore := &failingUserConfigStoreStub{
		inactiveIDs: map[int64]bool{8: true},
	}
	svc := auth.NewService(lookup, "test-jwt-secret", "test-res-secret", time.Hour)
	aliceToken, err := svc.AccessToken(alice)
	if err != nil {
		t.Fatalf("AccessToken(alice) err = %v", err)
	}
	disabledToken, err := svc.AccessToken(disabled)
	if err != nil {
		t.Fatalf("AccessToken(disabled) err = %v", err)
	}
	deps := Dependencies{Auth: svc, Users: lookup, UserConfigs: cfgStore}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	verifyTokenHandler := deps.authenticate(okHandler)
	activeUserHandler := deps.authenticate(deps.requireActiveUser(okHandler))
	manageHandler := deps.authenticate(deps.requireManage(okHandler))
	adminHandler := deps.authenticate(deps.requireAdmin(okHandler))

	call := func(h http.Handler, path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Existing ordinary active user calling admin/manage route -> 400 "用户权限不足"
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"manage", manageHandler},
		{"admin", adminHandler},
	} {
		rec := call(tc.h, "/api/v1/user/", aliceToken)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "用户权限不足") {
			t.Fatalf("active ordinary user on %s = (%d, %s), want 400 用户权限不足", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 2. Disabled user JWT:
	// - verify_token route: ALLOWED (200, matching V2 app/core/security.py:254-281)
	// - get_current_active_user / get_current_active_manage_user: 403 "用户未激活"
	// - get_current_active_superuser: 400 "用户权限不足" (matching V2 app/db/user_oper.py:91-115)
	if rec := call(verifyTokenHandler, "/api/v1/download/", disabledToken); rec.Code != http.StatusOK {
		t.Fatalf("disabled user on verify_token = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"active_user", activeUserHandler},
		{"manage", manageHandler},
	} {
		rec := call(tc.h, "/api/v1/user/current", disabledToken)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "用户未激活") {
			t.Fatalf("disabled user on %s = (%d, %s), want 403 用户未激活", tc.name, rec.Code, rec.Body.String())
		}
	}
	if rec := call(adminHandler, "/api/v1/user/", disabledToken); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "用户权限不足") {
		t.Fatalf("disabled non-superuser on admin = (%d, %s), want 400 用户权限不足", rec.Code, rec.Body.String())
	}

	// 3. Delete alice:
	// - verify_token route: ALLOWED (200, matching V2 app/core/security.py:254-281)
	// - get_current_active_user / manage / admin: 403 "用户不存在"
	delete(lookup.users, 7)
	if rec := call(verifyTokenHandler, "/api/v1/download/", aliceToken); rec.Code != http.StatusOK {
		t.Fatalf("deleted user on verify_token = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"active_user", activeUserHandler},
		{"manage", manageHandler},
		{"admin", adminHandler},
	} {
		rec := call(tc.h, "/api/v1/user/current", aliceToken)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "用户不存在") {
			t.Fatalf("deleted user on %s = (%d, %s), want 403 用户不存在", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 4. Database transient error during UserByID -> HTTP 500 (MUST NOT return 403 and log user out!)
	lookup.users[7] = alice
	lookup.err = errors.New("dial tcp 127.0.0.1:5432: connection refused")
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"active_user", activeUserHandler},
		{"manage", manageHandler},
		{"admin", adminHandler},
	} {
		rec := call(tc.h, "/api/v1/user/current", aliceToken)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("DB error on %s = (%d, %s), want 500", tc.name, rec.Code, rec.Body.String())
		}
	}
	lookup.err = nil

	// 5. Database transient error during UserConfigs GetSetting (is_active lookup) -> HTTP 500
	cfgStore.getErr = errors.New("postgres read timeout")
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"active_user", activeUserHandler},
		{"manage", manageHandler},
	} {
		rec := call(tc.h, "/api/v1/user/current", aliceToken)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("profile meta DB error on %s = (%d, %s), want 500", tc.name, rec.Code, rec.Body.String())
		}
	}
}
