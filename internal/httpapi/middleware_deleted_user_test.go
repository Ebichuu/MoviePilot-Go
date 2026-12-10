package httpapi

import (
	"context"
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
}

func (s deletedUserLookupStub) UserByID(_ context.Context, id int64) (auth.User, error) {
	u, ok := s.users[id]
	if !ok {
		return auth.User{}, os.ErrNotExist
	}
	return u, nil
}

func (s deletedUserLookupStub) UserByName(_ context.Context, username string) (auth.User, error) {
	for _, u := range s.users {
		if u.Username == username {
			return u, nil
		}
	}
	return auth.User{}, os.ErrNotExist
}

func TestDeletedUserJWTReturns403MatchingV2(t *testing.T) {
	t.Parallel()

	alice := auth.User{ID: 7, Username: "alice", SuperUser: false}
	lookup := deletedUserLookupStub{users: map[int64]auth.User{7: alice}}
	svc := auth.NewService(lookup, "test-jwt-secret", "test-res-secret", time.Hour)
	token, err := svc.AccessToken(alice)
	if err != nil {
		t.Fatalf("AccessToken() err = %v", err)
	}
	deps := Dependencies{Auth: svc, Users: lookup}

	adminHandler := deps.authenticate(deps.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	userHandler := deps.authenticate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Existing ordinary user calling admin route -> 400 "用户权限不足" (must NOT log out user in V2 frontend).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/user/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	adminHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "用户权限不足") {
		t.Fatalf("existing ordinary user on admin route = (%d, %s), want 400 用户权限不足", rec.Code, rec.Body.String())
	}

	// 2. Delete user -> both normal route and admin route must return 403 "用户不存在" (matching V2 get_current_user).
	delete(lookup.users, 7)

	for _, tc := range []struct {
		name    string
		handler http.Handler
		path    string
	}{
		{name: "normal route", handler: userHandler, path: "/api/v1/user/current"},
		{name: "admin route", handler: adminHandler, path: "/api/v1/user/"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "用户不存在") {
			t.Fatalf("deleted user on %s = (%d, %s), want 403 用户不存在", tc.name, rec.Code, rec.Body.String())
		}
	}
}
