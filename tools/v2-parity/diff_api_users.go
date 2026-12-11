package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/jackc/pgx/v5/pgproto3"
	_ "modernc.org/sqlite"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
)

// usersDiffSeedUser describes one seeded account inserted identically into both
// Python V2's SQLite DB and Go's SQLite-backed database.Store.
type usersDiffSeedUser struct {
	Name        string         `json:"name"`
	Password    string         `json:"password"`
	Email       string         `json:"email,omitempty"`
	IsActive    bool           `json:"is_active"`
	IsSuperUser bool           `json:"is_superuser"`
	IsOTP       bool           `json:"is_otp,omitempty"`
	OTPSecret   string         `json:"otp_secret,omitempty"`
	Permissions map[string]any `json:"permissions,omitempty"`
	Settings    map[string]any `json:"settings,omitempty"`
}

type usersDiffMultipartFile struct {
	Field         string `json:"field"`
	Filename      string `json:"filename"`
	ContentType   string `json:"content_type"`
	ContentBase64 string `json:"content_base64"`
}

type usersDiffRequest struct {
	ID                    string                  `json:"id"`
	Method                string                  `json:"method"`
	Path                  string                  `json:"path"`
	Headers               map[string]string       `json:"headers,omitempty"`
	Body                  *string                 `json:"body,omitempty"`
	BodyBase64            string                  `json:"body_base64,omitempty"`
	MultipartFile         *usersDiffMultipartFile `json:"multipart_file,omitempty"`
	Capture               map[string]string       `json:"capture,omitempty"`
	WallpaperMode         *string                 `json:"wallpaper_mode,omitempty"`
	CustomizeWallpaperURL *string                 `json:"customize_wallpaper_url,omitempty"`
	IssueTicketForUser    string                  `json:"issue_ticket_for_user,omitempty"`
	TicketVar             string                  `json:"ticket_var,omitempty"`
	PasskeyBuild          string                  `json:"passkey_build,omitempty"`
}

type usersDiffProbeInput struct {
	APIToken  string              `json:"api_token"`
	AppDomain string              `json:"app_domain"`
	SeedUsers []usersDiffSeedUser `json:"seed_users"`
	Requests  []usersDiffRequest  `json:"requests"`
}

type usersDiffResponseHeaders struct {
	XMFARequired      string `json:"x-mfa-required"`
	HasResourceCookie bool   `json:"has_resource_cookie"`
}

type usersDiffResponse struct {
	StatusCode  int                      `json:"status_code"`
	ContentType string                   `json:"content_type"`
	BodyText    string                   `json:"body_text"`
	IsJSON      bool                     `json:"is_json"`
	JSON        any                      `json:"json"`
	Headers     usersDiffResponseHeaders `json:"headers"`
}

type usersDiffDBUser struct {
	Name        string         `json:"name"`
	IsActive    bool           `json:"is_active"`
	IsSuperUser bool           `json:"is_superuser"`
	IsOTP       bool           `json:"is_otp"`
	HasAvatar   bool           `json:"has_avatar"`
	Permissions map[string]any `json:"permissions"`
}

type usersDiffDBSnapshot struct {
	Users         []usersDiffDBUser         `json:"users"`
	PasskeyCounts map[string]int            `json:"passkey_counts"`
	UserConfigs   map[string]map[string]any `json:"user_configs"`
}

type usersDiffProbeOutput struct {
	OK            bool                         `json:"ok"`
	Error         string                       `json:"error,omitempty"`
	Traceback     string                       `json:"traceback,omitempty"`
	V2Version     string                       `json:"v2_version,omitempty"`
	PythonVersion string                       `json:"python_version,omitempty"`
	Results       map[string]usersDiffResponse `json:"results"`
	DBSnapshot    usersDiffDBSnapshot          `json:"db_snapshot"`
}

func usersDiffStrPtr(s string) *string { return &s }

func usersDiffDefaultInput(customizeWallpaperURL string) usersDiffProbeInput {
	avatarB64 := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nparity-avatar"))
	emptyStr := ""
	customizeMode := "customize"

	return usersDiffProbeInput{
		APIToken:  "parity-users-api-token-2026",
		AppDomain: "http://localhost",
		SeedUsers: []usersDiffSeedUser{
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
				Name:        "disabled_user",
				Password:    "Disabled123!",
				Email:       "disabled@moviepilot.local",
				IsActive:    false,
				IsSuperUser: false,
				Permissions: map[string]any{},
			},
			{
				Name:        "otp_user",
				Password:    "OtpUser123!",
				Email:       "otp@moviepilot.local",
				IsActive:    true,
				IsSuperUser: false,
				IsOTP:       true,
				OTPSecret:   "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
				Permissions: map[string]any{},
			},
		},
		Requests: []usersDiffRequest{
			// ==================== A. Login (3 endpoints) ====================
			{
				ID:      "login:admin_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=admin&password=AdminPass123!"),
				Capture: map[string]string{"admin_token": "access_token"},
			},
			{
				ID:      "login:alice_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=AlicePass123!"),
				Capture: map[string]string{"alice_token": "access_token"},
			},
			{
				ID:      "login:wrong_password",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			// Consecutive wrong-password parity (V2 has no login throttling / 429 lockout)
			{
				ID:      "login:wrong_password_repeat_1",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:wrong_password_repeat_2",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:wrong_password_repeat_3",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:wrong_password_repeat_4",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:wrong_password_repeat_5",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:wrong_password_repeat_6",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=WrongPassword999!"),
			},
			{
				ID:      "login:alice_valid_after_6_failures",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=AlicePass123!"),
			},
			{
				ID:      "login:nonexistent_user",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=no_such_user&password=SomePassword123!"),
			},
			{
				ID:      "login:inactive_user",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=disabled_user&password=Disabled123!"),
			},
			{
				ID:            "login:wallpaper_disabled",
				Method:        http.MethodGet,
				Path:          "/api/v1/login/wallpaper",
				WallpaperMode: &emptyStr,
			},
			{
				ID:            "login:wallpapers_disabled",
				Method:        http.MethodGet,
				Path:          "/api/v1/login/wallpapers",
				WallpaperMode: &emptyStr,
			},
			{
				ID:                    "login:wallpapers_customize",
				Method:                http.MethodGet,
				Path:                  "/api/v1/login/wallpapers",
				WallpaperMode:         &customizeMode,
				CustomizeWallpaperURL: &customizeWallpaperURL,
			},
			{
				ID:                    "login:wallpaper_customize",
				Method:                http.MethodGet,
				Path:                  "/api/v1/login/wallpaper",
				WallpaperMode:         &customizeMode,
				CustomizeWallpaperURL: &customizeWallpaperURL,
			},

			// ==================== B. Auth (2 endpoints) ====================
			{
				ID:     "auth:providers_no_passkey",
				Method: http.MethodGet,
				Path:   "/api/v1/auth/providers",
			},
			{
				ID:      "auth:exchange_empty_ticket",
				Method:  http.MethodPost,
				Path:    "/api/v1/auth/exchange",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"ticket":""}`),
			},
			{
				ID:      "auth:exchange_invalid_ticket",
				Method:  http.MethodPost,
				Path:    "/api/v1/auth/exchange",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"ticket":"invalid-ticket-xyz"}`),
			},
			{
				ID:                 "auth:exchange_valid_ticket",
				Method:             http.MethodPost,
				Path:               "/api/v1/auth/exchange",
				Headers:            map[string]string{"Content-Type": "application/json"},
				Body:               usersDiffStrPtr(`{"ticket":"{{alice_ticket}}"}`),
				IssueTicketForUser: "alice",
				TicketVar:          "alice_ticket",
			},
			{
				ID:      "auth:exchange_replay_ticket",
				Method:  http.MethodPost,
				Path:    "/api/v1/auth/exchange",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"ticket":"{{alice_ticket}}"}`),
			},
			{
				ID:                 "auth:exchange_inactive_user",
				Method:             http.MethodPost,
				Path:               "/api/v1/auth/exchange",
				Headers:            map[string]string{"Content-Type": "application/json"},
				Body:               usersDiffStrPtr(`{"ticket":"{{disabled_ticket}}"}`),
				IssueTicketForUser: "disabled_user",
				TicketVar:          "disabled_ticket",
			},

			// ==================== C. User (10 endpoints) ====================
			{
				ID:      "user:list_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:list_non_superuser",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:current_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/current",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:current_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/current",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:get_self",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/alice",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:get_admin_reads_alice",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/alice",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:get_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/ghost_user",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:get_non_superuser_other",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/admin",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:create_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"bob","email":"bob@moviepilot.local","password":"BobPass123!","is_active":true,"is_superuser":false,"permissions":{"discovery":true}}`),
			},
			{
				ID:      "user:create_duplicate",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"bob","email":"bob2@moviepilot.local","password":"BobPass123!","is_active":true,"is_superuser":false}`),
			},
			{
				ID:      "user:create_non_superuser",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"unauth_u","password":"UnauthPass123!"}`),
			},
			{
				ID:      "user:login_created_bob",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=bob&password=BobPass123!"),
			},
			{
				ID:      "user:update_valid_password",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":{{id_bob}},"name":"bob","email":"bob-new@moviepilot.local","password":"BobNewPass456!","is_active":true,"is_superuser":false,"permissions":{"discovery":true,"search":true}}`),
			},
			{
				ID:      "user:login_bob_old_password_fails",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=bob&password=BobPass123!"),
			},
			{
				ID:      "user:login_bob_new_password_ok",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=bob&password=BobNewPass456!"),
			},
			{
				ID:      "user:update_weak_password",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":{{id_bob}},"name":"bob","password":"123456","is_active":true,"is_superuser":false}`),
			},
			{
				ID:      "user:update_duplicate_name",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":{{id_bob}},"name":"alice","is_active":true,"is_superuser":false}`),
			},
			{
				ID:      "user:update_missing_user",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":99999,"name":"nobody_here","is_active":true,"is_superuser":false}`),
			},
			{
				ID:      "user:update_non_superuser_other",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":{{id_admin}},"name":"admin","is_active":true,"is_superuser":true}`),
			},
			{
				ID:      "user:config_get_missing",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/config/DashboardLayout",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:config_set_object",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/config/DashboardLayout",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"compact":true,"cols":[1,2]}`),
			},
			{
				ID:      "user:config_get_saved",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/config/DashboardLayout",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:config_user_isolation",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/config/DashboardLayout",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:avatar_upload_self",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/avatar/{{id_alice}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
				MultipartFile: &usersDiffMultipartFile{
					Field:         "file",
					Filename:      "avatar.png",
					ContentType:   "image/png",
					ContentBase64: avatarB64,
				},
			},
			{
				ID:      "user:avatar_upload_non_superuser_other",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/avatar/{{id_admin}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
				MultipartFile: &usersDiffMultipartFile{
					Field:         "file",
					Filename:      "evil.png",
					ContentType:   "image/png",
					ContentBase64: avatarB64,
				},
			},
			{
				ID:      "user:avatar_upload_missing_user",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/avatar/99999",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
				MultipartFile: &usersDiffMultipartFile{
					Field:         "file",
					Filename:      "missing.png",
					ContentType:   "image/png",
					ContentBase64: avatarB64,
				},
			},
			{
				ID:      "user:delete_by_id_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/user/id/99999",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:delete_by_name_missing",
				Method:  http.MethodDelete,
				Path:    "/api/v1/user/name/ghost_user",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:delete_by_id_non_superuser",
				Method:  http.MethodDelete,
				Path:    "/api/v1/user/id/{{id_bob}}",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "user:delete_by_id_valid",
				Method:  http.MethodDelete,
				Path:    "/api/v1/user/id/{{id_bob}}",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:create_charlie_for_name_delete",
				Method:  http.MethodPost,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"charlie","email":"charlie@moviepilot.local","password":"CharliePass123!","is_active":true,"is_superuser":false}`),
			},
			{
				ID:      "user:login_charlie_for_token",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=charlie&password=CharliePass123!"),
				Capture: map[string]string{
					"charlie_token": "access_token",
				},
			},
			{
				ID:      "user:disable_charlie",
				Method:  http.MethodPut,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"id":{{id_charlie}},"name":"charlie","email":"charlie@moviepilot.local","is_active":false,"is_superuser":false}`),
			},
			{
				ID:      "user:disabled_jwt_current",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/current",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:disabled_jwt_get_self",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/charlie",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:disabled_jwt_list_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:disabled_jwt_verify_token",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/nettest/targets",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:delete_by_name_valid",
				Method:  http.MethodDelete,
				Path:    "/api/v1/user/name/charlie",
				Headers: map[string]string{"Authorization": "Bearer {{admin_token}}"},
			},
			{
				ID:      "user:deleted_jwt_current",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/current",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:deleted_jwt_list_admin",
				Method:  http.MethodGet,
				Path:    "/api/v1/user/",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},
			{
				ID:      "user:deleted_jwt_verify_token",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/nettest/targets",
				Headers: map[string]string{"Authorization": "Bearer {{charlie_token}}"},
			},

			// ==================== D. MFA OTP (4 endpoints + Login 2FA) ====================
			{
				ID:      "mfa:status_before_enable",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/status/alice",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "mfa:otp_generate",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/generate",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
				Capture: map[string]string{
					"otp_secret": "data.secret",
					"otp_uri":    "data.uri",
				},
			},
			{
				ID:      "mfa:otp_verify_invalid",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			// Consecutive wrong OTP verify parity (V2 never locks out with 429)
			{
				ID:      "mfa:otp_verify_invalid_repeat_1",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_invalid_repeat_2",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_invalid_repeat_3",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_invalid_repeat_4",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_invalid_repeat_5",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_invalid_repeat_6",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"000000"}`),
			},
			{
				ID:      "mfa:otp_verify_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/verify",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"uri":"{{otp_uri}}","otpPassword":"{{totp_now}}"}`),
			},
			{
				ID:      "mfa:status_after_enable",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/status/alice",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "login:otp_required_no_code",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=AlicePass123!"),
			},
			{
				ID:      "login:otp_required_wrong_code",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=AlicePass123!&otp_password=000000"),
			},
			// Consecutive wrong 2FA OTP login parity (6 failures then 7th valid code succeeds)
			{
				ID:      "login:otp_wrong_code_repeat_1",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_wrong_code_repeat_2",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_wrong_code_repeat_3",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_wrong_code_repeat_4",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_wrong_code_repeat_5",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_wrong_code_repeat_6",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password=000000"),
			},
			{
				ID:      "login:otp_required_valid_code",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=otp_user&password=OtpUser123!&otp_password={{otp_user_totp_now}}"),
			},
			{
				ID:      "mfa:otp_disable_wrong_password",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/disable",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"password":"WrongPassword!"}`),
			},
			{
				ID:      "mfa:otp_disable_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/otp/disable",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"password":"AlicePass123!"}`),
			},
			{
				ID:      "mfa:status_after_disable",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/status/alice",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "login:after_otp_disable",
				Method:  http.MethodPost,
				Path:    "/api/v1/login/access-token",
				Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
				Body:    usersDiffStrPtr("username=alice&password=AlicePass123!"),
			},

			// ==================== E. MFA PassKey / WebAuthn (6 endpoints) ====================
			{
				ID:      "mfa:passkey_list_empty",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/passkey/list",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
			{
				ID:      "mfa:passkey_auth_start_unknown_user",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/start",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"username":"ghost_user"}`),
			},
			{
				ID:      "mfa:passkey_auth_start_no_keys",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/start",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"username":"alice"}`),
			},
			{
				ID:      "mfa:passkey_auth_start_discoverable",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/start",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{}`),
				Capture: map[string]string{"pk_bad_auth_tx": "data.transaction_token"},
			},
			{
				ID:      "mfa:passkey_auth_finish_invalid_token",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/finish",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"credential":{},"transaction_token":"expired-or-bogus-tx"}`),
			},
			{
				ID:      "mfa:passkey_auth_finish_invalid_cred",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/finish",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"credential":{},"transaction_token":"{{pk_bad_auth_tx}}"}`),
			},
			{
				ID:      "mfa:passkey_register_start",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/register/start",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"ParityKey"}`),
				Capture: map[string]string{"pk_bad_reg_tx": "data.transaction_token"},
			},
			{
				ID:      "mfa:passkey_register_finish_invalid_token",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/register/finish",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"credential":{},"transaction_token":"bogus-reg-tx","name":"ParityKey"}`),
			},
			{
				ID:      "mfa:passkey_register_finish_invalid_cred",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/register/finish",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"credential":{},"transaction_token":"{{pk_bad_reg_tx}}","name":"ParityKey"}`),
			},
			{
				ID:      "mfa:passkey_register_start_live",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/register/start",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"name":"ParityKey"}`),
				Capture: map[string]string{
					"pk_reg_tx":      "data.transaction_token",
					"pk_reg_options": "data.options",
				},
			},
			{
				ID:           "mfa:passkey_register_finish_live",
				Method:       http.MethodPost,
				Path:         "/api/v1/mfa/passkey/register/finish",
				Headers:      map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:         usersDiffStrPtr(`{"credential":{{pk_reg_credential_json}},"transaction_token":"{{pk_reg_tx}}","name":"ParityKey"}`),
				PasskeyBuild: "register",
			},
			{
				ID:      "mfa:passkey_list_after_register",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/passkey/list",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
				Capture: map[string]string{"pk_first_id": "data.0.id"},
			},
			{
				ID:     "auth:providers_with_passkey",
				Method: http.MethodGet,
				Path:   "/api/v1/auth/providers",
			},
			{
				ID:      "mfa:passkey_auth_start_live",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/authenticate/start",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"username":"alice"}`),
				Capture: map[string]string{
					"pk_auth_tx":      "data.transaction_token",
					"pk_auth_options": "data.options",
				},
			},
			{
				ID:           "mfa:passkey_auth_finish_live",
				Method:       http.MethodPost,
				Path:         "/api/v1/mfa/passkey/authenticate/finish",
				Headers:      map[string]string{"Content-Type": "application/json"},
				Body:         usersDiffStrPtr(`{"credential":{{pk_auth_credential_json}},"transaction_token":"{{pk_auth_tx}}"}`),
				PasskeyBuild: "authenticate",
			},
			{
				ID:      "mfa:passkey_delete_wrong_password",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/delete",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"passkey_id":{{pk_first_id}},"password":"WrongPassword!"}`),
			},
			{
				ID:      "mfa:passkey_delete_missing_id",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/delete",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"passkey_id":99999,"password":"AlicePass123!"}`),
			},
			{
				ID:      "mfa:passkey_delete_valid",
				Method:  http.MethodPost,
				Path:    "/api/v1/mfa/passkey/delete",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}", "Content-Type": "application/json"},
				Body:    usersDiffStrPtr(`{"passkey_id":{{pk_first_id}},"password":"AlicePass123!"}`),
			},
			{
				ID:      "mfa:passkey_list_after_delete",
				Method:  http.MethodGet,
				Path:    "/api/v1/mfa/passkey/list",
				Headers: map[string]string{"Authorization": "Bearer {{alice_token}}"},
			},
		},
	}
}

// ==================== In-process SQLite-backed PostgreSQL v3 wire bridge ====================
// Allows Go's real database.Open + database.NewStore + httpapi.NewRouter to run
// unmodified against an isolated SQLite DB on Windows and Ubuntu CI without an
// external PostgreSQL server.

type usersDiffSQLitePGServer struct {
	sqlDB    *sql.DB
	listener net.Listener
	wg       sync.WaitGroup
	mu       sync.Mutex
	closed   bool
}

func usersDiffStartSQLitePGServer(sqlitePath string) (*usersDiffSQLitePGServer, string, error) {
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
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	encrypted BOOLEAN NOT NULL DEFAULT 0,
	updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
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
	srv := &usersDiffSQLitePGServer{
		sqlDB:    sqldb,
		listener: ln,
	}
	srv.wg.Add(1)
	go srv.acceptLoop()

	dsn := fmt.Sprintf("postgres://parity:parity@%s/parity?sslmode=disable&default_query_exec_mode=simple_protocol", ln.Addr().String())
	return srv, dsn, nil
}

func (s *usersDiffSQLitePGServer) Close() {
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

func (s *usersDiffSQLitePGServer) acceptLoop() {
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

func usersDiffEncodePG(dst []byte, msg pgproto3.BackendMessage) []byte {
	out, _ := msg.Encode(dst)
	return out
}

func (s *usersDiffSQLitePGServer) serveConn(conn net.Conn) {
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
	buf = usersDiffEncodePG(buf, &pgproto3.AuthenticationOk{})
	buf = usersDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "server_version", Value: "16.0"})
	buf = usersDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	buf = usersDiffEncodePG(buf, &pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	buf = usersDiffEncodePG(buf, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	if _, err := conn.Write(buf); err != nil {
		return
	}

	for {
		msg, err := backend.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Query:
			resp := s.handleSimpleQuery(m.String)
			if _, err := conn.Write(resp); err != nil {
				return
			}
		default:
			var out []byte
			out = usersDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "0A000", Message: fmt.Sprintf("unsupported message %T", m)})
			out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			if _, err := conn.Write(out); err != nil {
				return
			}
		}
	}
}

var (
	usersDiffByteaHexRe = regexp.MustCompile(`(?:[eE])?'\\+x([0-9a-fA-F]*)'`)
	usersDiffPGCastRe   = regexp.MustCompile(`::(?:jsonb|json|text|bytea)`)
)

func usersDiffTranslatePGToSQLite(query string) string {
	translated := usersDiffPGCastRe.ReplaceAllString(query, "")
	translated = strings.ReplaceAll(translated, "now()", "CURRENT_TIMESTAMP")
	translated = usersDiffByteaHexRe.ReplaceAllStringFunc(translated, func(match string) string {
		sub := usersDiffByteaHexRe.FindStringSubmatch(match)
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
	return strings.TrimSpace(translated)
}

func usersDiffColumnOID(colName string) uint32 {
	switch strings.ToLower(strings.TrimSpace(colName)) {
	case "id", "count(*)":
		return 20 // int8
	case "is_superuser", "encrypted", "exists":
		return 16 // bool
	case "permissions", "value":
		return 3802 // jsonb
	default:
		return 25 // text
	}
}

func (s *usersDiffSQLitePGServer) handleSimpleQuery(rawSQL string) []byte {
	var out []byte
	trimmed := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rawSQL), ";"))
	if trimmed == "" {
		out = usersDiffEncodePG(out, &pgproto3.EmptyQueryResponse{})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}

	sqliteSQL := usersDiffTranslatePGToSQLite(trimmed)
	upper := strings.ToUpper(sqliteSQL)
	if strings.HasPrefix(upper, "--") || sqliteSQL == "" {
		out = usersDiffEncodePG(out, &pgproto3.EmptyQueryResponse{})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}
	if strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "RESET ") || strings.HasPrefix(upper, "DEALLOCATE ") {
		out = usersDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte("SET")})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}
	returnsRows := strings.HasPrefix(upper, "SELECT") || strings.Contains(upper, " RETURNING ")

	s.mu.Lock()
	defer s.mu.Unlock()

	if !returnsRows {
		res, err := s.sqlDB.Exec(sqliteSQL)
		if err != nil {
			out = usersDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
			out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			return out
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
		out = usersDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte(tag)})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}

	rows, err := s.sqlDB.Query(sqliteSQL)
	if err != nil {
		out = usersDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		out = usersDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
		out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
		return out
	}

	fields := make([]pgproto3.FieldDescription, len(cols))
	oids := make([]uint32, len(cols))
	for i, c := range cols {
		oid := usersDiffColumnOID(c)
		if strings.HasPrefix(strings.ToUpper(c), "EXISTS(") {
			oid = 16
		}
		oids[i] = oid
		fields[i] = pgproto3.FieldDescription{
			Name:         []byte(c),
			DataTypeOID:  oid,
			DataTypeSize: -1,
			TypeModifier: -1,
			Format:       0, // text format for simple_protocol
		}
	}
	out = usersDiffEncodePG(out, &pgproto3.RowDescription{Fields: fields})

	rowCount := 0
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			out = usersDiffEncodePG(out, &pgproto3.ErrorResponse{Severity: "ERROR", Code: "42000", Message: err.Error()})
			out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			return out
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
		out = usersDiffEncodePG(out, &pgproto3.DataRow{Values: encoded})
		rowCount++
	}
	out = usersDiffEncodePG(out, &pgproto3.CommandComplete{CommandTag: []byte(fmt.Sprintf("SELECT %d", rowCount))})
	out = usersDiffEncodePG(out, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	return out
}

// ==================== Synthetic WebAuthn Authenticator & Template Helpers ====================

type usersDiffSyntheticAuth struct {
	key    *ecdsa.PrivateKey
	credID []byte
	rpID   string
	origin string
	count  uint32
}

func usersDiffNewSyntheticAuth(rpID, origin string) (*usersDiffSyntheticAuth, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	credID := make([]byte, 16)
	if _, err := rand.Read(credID); err != nil {
		return nil, err
	}
	return &usersDiffSyntheticAuth{key: priv, credID: credID, rpID: rpID, origin: origin}, nil
}

func usersDiffPad32(b []byte) []byte {
	if len(b) >= 32 {
		return b[len(b)-32:]
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func (a *usersDiffSyntheticAuth) buildRegistrationCredential(challenge string) (map[string]any, error) {
	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": challenge,
		"origin":    a.origin,
	})
	if err != nil {
		return nil, err
	}
	coseBytes, err := cbor.Marshal(map[int]any{
		1:  2,
		3:  -7,
		-1: 1,
		-2: usersDiffPad32(a.key.PublicKey.X.Bytes()),
		-3: usersDiffPad32(a.key.PublicKey.Y.Bytes()),
	})
	if err != nil {
		return nil, err
	}
	rpHash := sha256.Sum256([]byte(a.rpID))
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	authData.WriteByte(0x45)
	_ = binary.Write(&authData, binary.BigEndian, a.count)
	authData.Write(make([]byte, 16))
	_ = binary.Write(&authData, binary.BigEndian, uint16(len(a.credID)))
	authData.Write(a.credID)
	authData.Write(coseBytes)

	attObj, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData.Bytes(),
	})
	if err != nil {
		return nil, err
	}
	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	return map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			"transports":        []string{"internal"},
		},
	}, nil
}

func (a *usersDiffSyntheticAuth) buildAssertionCredential(challenge string, userHandle []byte) (map[string]any, error) {
	a.count++
	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": challenge,
		"origin":    a.origin,
	})
	if err != nil {
		return nil, err
	}
	clientDataHash := sha256.Sum256(clientData)
	rpHash := sha256.Sum256([]byte(a.rpID))
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	authData.WriteByte(0x05)
	_ = binary.Write(&authData, binary.BigEndian, a.count)

	signed := append(append([]byte{}, authData.Bytes()...), clientDataHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		return nil, err
	}
	credIDB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	return map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"authenticatorData": base64.RawURLEncoding.EncodeToString(authData.Bytes()),
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"signature":         base64.RawURLEncoding.EncodeToString(sig),
			"userHandle":        base64.RawURLEncoding.EncodeToString(userHandle),
		},
	}, nil
}

func usersDiffTOTPAt(secret string, counter int64) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(key) == 0 {
		return ""
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	val := (uint32(sum[offset]&0x7f) << 24) | (uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) | uint32(sum[offset+3])
	return fmt.Sprintf("%06d", val%1000000)
}

var usersDiffVarRe = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)

func usersDiffSafeTOTPSlot() int64 {
	// Avoid straddling a 30s TOTP boundary during request execution.
	now := time.Now()
	remNs := int64(30*time.Second) - (now.UnixNano() % int64(30*time.Second))
	if remNs <= int64(3*time.Second) {
		time.Sleep(time.Duration(remNs) + 150*time.Millisecond)
		now = time.Now()
	}
	return now.Unix() / 30
}

func usersDiffResolveTemplate(text string, vars map[string]any) string {
	return usersDiffVarRe.ReplaceAllStringFunc(text, func(m string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(m, "{{"), "}}")
		switch name {
		case "totp_prev":
			sec, _ := vars["otp_secret"].(string)
			return usersDiffTOTPAt(sec, usersDiffSafeTOTPSlot()-1)
		case "totp_now":
			sec, _ := vars["otp_secret"].(string)
			return usersDiffTOTPAt(sec, usersDiffSafeTOTPSlot())
		case "otp_user_totp_now":
			sec, _ := vars["seed_otp_secret"].(string)
			return usersDiffTOTPAt(sec, usersDiffSafeTOTPSlot())
		}
		v, ok := vars[name]
		if !ok || v == nil {
			return ""
		}
		switch tv := v.(type) {
		case float64:
			if tv == float64(int64(tv)) {
				return strconv.FormatInt(int64(tv), 10)
			}
			return strconv.FormatFloat(tv, 'f', -1, 64)
		default:
			return fmt.Sprint(tv)
		}
	})
}

func usersDiffLookupJSONPath(obj any, path string) any {
	cur := obj
	for _, part := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			cur = node[part]
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
	}
	return cur
}

// ==================== Probe Runners (Python V2 & Go) ====================

func usersDiffRunPythonProbe(repoRoot, v2Root, pythonPath string, input usersDiffProbeInput) (usersDiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api_users.py")
	if _, err := os.Stat(probeScript); err != nil {
		return usersDiffProbeOutput{}, "", fmt.Errorf("probe_api_users.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return usersDiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return usersDiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal users probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp usersDiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return usersDiffProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api_users output: %w (runErr=%v, stderr=%s, stdout=%s)",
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
		return resp, resolvedPy, fmt.Errorf("probe_api_users.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func usersDiffRunGoProbe(input usersDiffProbeInput) (usersDiffProbeOutput, error) {
	tmpDir, err := os.MkdirTemp("", "mp-go-users-diff-*")
	if err != nil {
		return usersDiffProbeOutput{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	sqlitePath := filepath.Join(tmpDir, "go_users.db")
	pgSrv, dsn, err := usersDiffStartSQLitePGServer(sqlitePath)
	if err != nil {
		return usersDiffProbeOutput{}, err
	}
	defer pgSrv.Close()

	ctx := context.Background()
	db, err := database.Open(ctx, config.Config{
		DatabaseURL:      dsn,
		PostgresMaxConns: 2,
	})
	if err != nil {
		return usersDiffProbeOutput{}, fmt.Errorf("open database via sqlite bridge: %w", err)
	}
	defer db.Close()

	box, err := auth.NewSecretBox("users-diff-secret-box-key-32-bytes")
	if err != nil {
		return usersDiffProbeOutput{}, fmt.Errorf("create secret box: %w", err)
	}
	store := database.NewStore(db, box)

	// Seed identical users into Go's SQLite-backed database.Store
	for _, seed := range input.SeedUsers {
		hash, err := auth.HashPassword(seed.Password)
		if err != nil {
			return usersDiffProbeOutput{}, fmt.Errorf("hash seed password for %s: %w", seed.Name, err)
		}
		created, err := store.CreateUser(ctx, seed.Name, hash, seed.IsSuperUser, seed.Permissions)
		if err != nil {
			return usersDiffProbeOutput{}, fmt.Errorf("seed user %s: %w", seed.Name, err)
		}
		active := seed.IsActive
		meta := map[string]any{
			"email":     seed.Email,
			"is_active": active,
			"settings":  seed.Settings,
		}
		if err := store.SetSetting(ctx, "user-profile:v1:"+strconv.FormatInt(created.ID, 10), meta, false); err != nil {
			return usersDiffProbeOutput{}, fmt.Errorf("seed user profile meta for %s: %w", seed.Name, err)
		}
		if seed.IsOTP && strings.TrimSpace(seed.OTPSecret) != "" {
			mfaSeed := map[string]any{
				"secret":  strings.TrimSpace(seed.OTPSecret),
				"enabled": true,
			}
			if err := store.SetSetting(ctx, "UserMFA:"+seed.Name, mfaSeed, true); err != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("seed user MFA for %s: %w", seed.Name, err)
			}
		}
	}

	envSettings := newAPIDiffEnvSettings(map[string]any{
		"WALLPAPER":                   "",
		"CUSTOMIZE_WALLPAPER_API_URL": "",
	})
	authSvc := auth.NewService(store, "users-diff-jwt-secret-key-32bytes!", "users-diff-res-secret-key-32bytes!", time.Hour)
	ssoSvc := httpapi.NewSSOService()
	wpCache := httpapi.NewWallpaperCache()
	loginThrottle := httpapi.NewLoginThrottle()

	router := httpapi.NewRouter(httpapi.Dependencies{
		Store:               store,
		Users:               store,
		Auth:                authSvc,
		UserConfigs:         store,
		EnvironmentSettings: envSettings,
		SSO:                 ssoSvc,
		Wallpapers:          wpCache,
		PasskeyChallenges:   httpapi.NewPasskeyChallengeStore(),
		LoginThrottle:       loginThrottle,
		Config: config.Config{
			APIToken:              input.APIToken,
			AppDomain:             input.AppDomain,
			BootstrapUsername:     "admin",
			ConfigDir:             tmpDir,
			AllowPrivateSiteHosts: true,
			MaxRequestBody:        4 << 20,
			Location:              time.UTC,
		},
	})

	vars := make(map[string]any)
	for _, seed := range input.SeedUsers {
		if seed.IsOTP && strings.TrimSpace(seed.OTPSecret) != "" {
			vars["seed_otp_secret"] = strings.TrimSpace(seed.OTPSecret)
		}
	}
	refreshUserIDs := func() {
		if users, err := store.ListUsers(ctx); err == nil {
			for _, u := range users {
				vars["id_"+u.Username] = u.ID
			}
		}
	}
	refreshUserIDs()

	synthAuth, err := usersDiffNewSyntheticAuth("localhost", "http://localhost")
	if err != nil {
		return usersDiffProbeOutput{}, fmt.Errorf("init synthetic authenticator: %w", err)
	}

	results := make(map[string]usersDiffResponse, len(input.Requests))
	for _, spec := range input.Requests {
		if spec.WallpaperMode != nil {
			envSettings.Set("WALLPAPER", *spec.WallpaperMode)
			if spec.CustomizeWallpaperURL != nil {
				envSettings.Set("CUSTOMIZE_WALLPAPER_API_URL", *spec.CustomizeWallpaperURL)
			}
		}

		if spec.IssueTicketForUser != "" {
			if u, uErr := store.UserByName(ctx, spec.IssueTicketForUser); uErr == nil {
				if ticket, tErr := ssoSvc.IssueTicket(u.ID, u.Username); tErr == nil {
					varName := spec.TicketVar
					if varName == "" {
						varName = "issued_ticket"
					}
					vars[varName] = ticket
				}
			}
		}

		if spec.PasskeyBuild == "register" {
			rawOpts, _ := vars["pk_reg_options"].(string)
			var optMap map[string]any
			_ = json.Unmarshal([]byte(rawOpts), &optMap)
			challenge, _ := optMap["challenge"].(string)
			cred, cErr := synthAuth.buildRegistrationCredential(challenge)
			if cErr != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("build go passkey registration cred: %w", cErr)
			}
			rawCred, _ := json.Marshal(cred)
			vars["pk_reg_credential_json"] = string(rawCred)
		} else if spec.PasskeyBuild == "authenticate" {
			rawOpts, _ := vars["pk_auth_options"].(string)
			var optMap map[string]any
			_ = json.Unmarshal([]byte(rawOpts), &optMap)
			challenge, _ := optMap["challenge"].(string)
			uidStr := fmt.Sprint(vars["id_alice"])
			cred, cErr := synthAuth.buildAssertionCredential(challenge, []byte(uidStr))
			if cErr != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("build go passkey assertion cred: %w", cErr)
			}
			rawCred, _ := json.Marshal(cred)
			vars["pk_auth_credential_json"] = string(rawCred)
		}

		resolvedPath := usersDiffResolveTemplate(spec.Path, vars)
		var bodyReader io.Reader
		extraContentType := ""

		if spec.MultipartFile != nil {
			contentBytes, decErr := base64.StdEncoding.DecodeString(spec.MultipartFile.ContentBase64)
			if decErr != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("decode multipart file for %s: %w", spec.ID, decErr)
			}
			var mpBuf bytes.Buffer
			mw := multipart.NewWriter(&mpBuf)
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, spec.MultipartFile.Field, spec.MultipartFile.Filename))
			h.Set("Content-Type", spec.MultipartFile.ContentType)
			part, pErr := mw.CreatePart(h)
			if pErr != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("create multipart part for %s: %w", spec.ID, pErr)
			}
			_, _ = part.Write(contentBytes)
			_ = mw.Close()
			bodyReader = &mpBuf
			extraContentType = mw.FormDataContentType()
		} else if spec.Body != nil {
			bodyReader = strings.NewReader(usersDiffResolveTemplate(*spec.Body, vars))
		} else if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return usersDiffProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
			}
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}

		req := httptest.NewRequest(spec.Method, resolvedPath, bodyReader)
		// v0.0.2 启用登录防爆破（V3 2165475dd）：前置 6 次输错密码/OTP 用例会锁定 alice/otp_user，
		// 进入独立 OTP 挑战与成功登录测试阶段前清除限流记录，避免跨阶段互相干扰。
		if spec.ID == "login:otp_required_no_code" {
			loginThrottle.RecordSuccess(httpapi.BuildLoginThrottleKey("192.0.2.1", "alice"))
		}
		if spec.ID == "login:otp_required_valid_code" {
			loginThrottle.RecordSuccess(httpapi.BuildLoginThrottleKey("192.0.2.1", "otp_user"))
		}
		for k, v := range spec.Headers {
			req.Header.Set(k, usersDiffResolveTemplate(v, vars))
		}
		if extraContentType != "" {
			req.Header.Set("Content-Type", extraContentType)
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

		if isJSON && len(spec.Capture) > 0 {
			for varName, jsonPath := range spec.Capture {
				if val := usersDiffLookupJSONPath(parsed, jsonPath); val != nil {
					vars[varName] = val
				}
			}
		}

		if strings.HasPrefix(resolvedPath, "/api/v1/user") &&
			(spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodDelete) {
			refreshUserIDs()
		}

		hasResCookie := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == "MoviePilot" && c.Value != "" {
				hasResCookie = true
				break
			}
		}

		results[spec.ID] = usersDiffResponse{
			StatusCode:  rec.Code,
			ContentType: rec.Header().Get("Content-Type"),
			BodyText:    bodyText,
			IsJSON:      isJSON,
			JSON:        parsed,
			Headers: usersDiffResponseHeaders{
				XMFARequired:      rec.Header().Get("X-MFA-Required"),
				HasResourceCookie: hasResCookie,
			},
		}
	}

	snapshot, err := usersDiffSnapshotGoDB(ctx, store)
	if err != nil {
		return usersDiffProbeOutput{}, fmt.Errorf("snapshot Go SQLite DB: %w", err)
	}
	return usersDiffProbeOutput{
		OK:         true,
		Results:    results,
		DBSnapshot: snapshot,
	}, nil
}

func usersDiffSnapshotGoDB(ctx context.Context, store *database.Store) (usersDiffDBSnapshot, error) {
	users, err := store.ListUsers(ctx)
	if err != nil {
		return usersDiffDBSnapshot{}, err
	}
	out := usersDiffDBSnapshot{
		Users:         make([]usersDiffDBUser, 0, len(users)),
		PasskeyCounts: make(map[string]int),
		UserConfigs:   make(map[string]map[string]any),
	}
	for _, u := range users {
		var meta struct {
			IsActive *bool `json:"is_active"`
		}
		_, _ = store.GetSetting(ctx, "user-profile:v1:"+strconv.FormatInt(u.ID, 10), &meta)
		isActive := true
		if meta.IsActive != nil {
			isActive = *meta.IsActive
		}
		var mfaRec struct {
			Enabled bool `json:"enabled"`
		}
		_, _ = store.GetSetting(ctx, "UserMFA:"+u.Username, &mfaRec)

		var pkRec struct {
			Keys []any `json:"keys"`
		}
		_, _ = store.GetSetting(ctx, "UserPasskeys:"+u.Username, &pkRec)
		if len(pkRec.Keys) > 0 {
			out.PasskeyCounts[u.Username] = len(pkRec.Keys)
		}

		perms := u.Permissions
		if perms == nil {
			perms = map[string]any{}
		}
		out.Users = append(out.Users, usersDiffDBUser{
			Name:        u.Username,
			IsActive:    isActive,
			IsSuperUser: u.SuperUser,
			IsOTP:       mfaRec.Enabled,
			HasAvatar:   u.Avatar != nil && strings.TrimSpace(*u.Avatar) != "",
			Permissions: perms,
		})

		// Check known user config keys persisted during the probe (base64url-encoded per compatibility.go)
		encodedKey := base64.RawURLEncoding.EncodeToString([]byte("DashboardLayout"))
		var cfgVal any
		if found, _ := store.GetSetting(ctx, fmt.Sprintf("user-config:v1:%d:%s", u.ID, encodedKey), &cfgVal); found {
			if out.UserConfigs[u.Username] == nil {
				out.UserConfigs[u.Username] = make(map[string]any)
			}
			out.UserConfigs[u.Username]["DashboardLayout"] = cfgVal
		}
	}
	return out, nil
}

// ==================== Main Differential Entrypoint ====================

// evaluateAPIUsersMFADifferential runs real Python V2 FastAPI vs real Go
// httpapi.NewRouter + SQLite-backed database.Store across all 25 Identity &
// Auth endpoints (Login 3, Auth 2, User 10, MFA 10) plus DB mutation parity.
func evaluateAPIUsersMFADifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api_users_mfa"}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, errors.New("v2Root is required for Users/MFA API differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	// Shared local fake wallpaper server so BOTH V2 and Go fetch identical custom wallpapers offline.
	fakeWallpaperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"urls":["https://cdn.example.com/wall1.jpg","https://cdn.example.com/wall2.jpg"]}`))
	}))
	defer fakeWallpaperSrv.Close()

	input := usersDiffDefaultInput(fakeWallpaperSrv.URL)

	v2Out, _, err := usersDiffRunPythonProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := usersDiffRunGoProbe(input)
	if err != nil {
		return stats, fmt.Errorf("run Go Users/MFA differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api_users_mfa", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := usersDiffCompareResponse(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	// Final SQLite DB state mutation parity check
	dbOK, dbDetail := usersDiffCompareDBSnapshots(v2Out.DBSnapshot, goOut.DBSnapshot)
	record("db:final_state_mutations", dbOK, dbDetail)

	return stats, nil
}

// ==================== Comparators ====================

func usersDiffCompareResponse(id string, v2Res, goRes usersDiffResponse) (bool, string) {
	switch id {
	// Token issuance responses
	case "login:admin_valid",
		"login:alice_valid",
		"login:otp_required_valid_code",
		"login:after_otp_disable",
		"user:login_created_bob",
		"user:login_bob_new_password_ok",
		"user:login_charlie_for_token",
		"mfa:passkey_auth_finish_live":
		return usersDiffCompareTokenResponse(v2Res, goRes, true)

	// Intentional v0.0.2 security hardening (V3 2165475dd, documented as login:brute_force_throttle):
	// after 5 consecutive failures for (IP, username), Go enforces HTTP 429 lockout while V2 allows unlimited retries.
	case "login:wrong_password_repeat_5",
		"login:wrong_password_repeat_6",
		"login:otp_wrong_code_repeat_6":
		return usersDiffCompareLoginThrottle429(v2Res, goRes, http.StatusUnauthorized)

	case "login:alice_valid_after_6_failures":
		return usersDiffCompareLoginThrottle429(v2Res, goRes, http.StatusOK)

	case "auth:exchange_valid_ticket":
		return usersDiffCompareTokenResponse(v2Res, goRes, false)

	// MFA challenge response on password login
	case "login:otp_required_no_code":
		return usersDiffCompareMFARequired(v2Res, goRes)

	// Auth / error envelopes with exact status & message parity
	case "login:wrong_password",
		"login:wrong_password_repeat_1",
		"login:wrong_password_repeat_2",
		"login:wrong_password_repeat_3",
		"login:wrong_password_repeat_4",
		"login:nonexistent_user",
		"login:inactive_user",
		"login:otp_required_wrong_code",
		"login:otp_wrong_code_repeat_1",
		"login:otp_wrong_code_repeat_2",
		"login:otp_wrong_code_repeat_3",
		"login:otp_wrong_code_repeat_4",
		"login:otp_wrong_code_repeat_5",
		"user:login_bob_old_password_fails",
		"user:disabled_jwt_current",
		"user:disabled_jwt_get_self",
		"user:deleted_jwt_current",
		"user:deleted_jwt_list_admin",
		"user:get_missing",
		"auth:exchange_empty_ticket",
		"auth:exchange_invalid_ticket",
		"auth:exchange_replay_ticket",
		"auth:exchange_inactive_user",
		"mfa:passkey_auth_finish_invalid_token",
		"mfa:passkey_auth_finish_invalid_cred":
		return usersDiffCompareErrorEnvelope(v2Res, goRes, true)

	// Insufficient-privilege rejections: V2 and Go must both return exact HTTP 400 ("用户权限不足")
	// so MoviePilot-Frontend v2.15.6 shows a permission toast instead of logging out on 403.
	case "user:list_non_superuser",
		"user:get_non_superuser_other",
		"user:create_non_superuser",
		"user:update_non_superuser_other",
		"user:delete_by_id_non_superuser",
		"user:avatar_upload_non_superuser_other",
		"user:disabled_jwt_list_admin":
		return usersDiffCompareInsufficientPermission400(v2Res, goRes)

	// Wallpapers
	case "login:wallpapers_disabled",
		"login:wallpapers_customize",
		"auth:providers_no_passkey",
		"auth:providers_with_passkey":
		return usersDiffCompareExactJSON(v2Res, goRes)

	case "user:disabled_jwt_verify_token",
		"user:deleted_jwt_verify_token":
		return usersDiffCompareResponseDataExact(v2Res, goRes, true)

	case "login:wallpaper_disabled":
		return usersDiffCompareResponseSuccess(v2Res, goRes, false, false)

	case "login:wallpaper_customize":
		return usersDiffCompareResponseDataExact(v2Res, goRes, true)

	// User list & single user projections
	case "user:list_admin":
		return usersDiffCompareUserList(v2Res, goRes)

	case "user:current_admin",
		"user:current_alice",
		"user:get_self",
		"user:get_admin_reads_alice":
		return usersDiffCompareUserObject(v2Res, goRes)

	// User config endpoints
	case "user:config_get_missing",
		"user:config_get_saved",
		"user:config_user_isolation":
		return usersDiffCompareResponseDataExact(v2Res, goRes, true)

	case "user:config_set_object",
		"user:create_valid",
		"user:update_valid_password",
		"user:delete_by_id_valid",
		"user:create_charlie_for_name_delete",
		"user:disable_charlie",
		"user:delete_by_name_valid",
		"mfa:otp_verify_valid",
		"mfa:otp_disable_valid":
		return usersDiffCompareResponseSuccess(v2Res, goRes, true, false)

	// Standard V2 HTTP 200 Response(success=False, message=...) checks
	case "user:create_duplicate",
		"user:update_missing_user",
		"user:avatar_upload_missing_user",
		"user:delete_by_id_missing",
		"user:delete_by_name_missing",
		"mfa:otp_verify_invalid",
		"mfa:otp_verify_invalid_repeat_1",
		"mfa:otp_verify_invalid_repeat_2",
		"mfa:otp_verify_invalid_repeat_3",
		"mfa:otp_verify_invalid_repeat_4",
		"mfa:otp_verify_invalid_repeat_5",
		"mfa:otp_verify_invalid_repeat_6",
		"mfa:otp_disable_wrong_password",
		"mfa:passkey_auth_start_unknown_user",
		"mfa:passkey_auth_start_no_keys",
		"mfa:passkey_register_finish_invalid_token",
		"mfa:passkey_register_finish_invalid_cred",
		"mfa:passkey_delete_wrong_password",
		"mfa:passkey_delete_missing_id":
		return usersDiffCompareResponseSuccess(v2Res, goRes, false, true)

	case "user:update_weak_password",
		"user:update_duplicate_name":
		// Both must return HTTP 200 success=false with a non-empty message
		return usersDiffCompareResponseSuccess(v2Res, goRes, false, false)

	case "user:avatar_upload_self":
		return usersDiffCompareResponseDataExact(v2Res, goRes, true)

	// MFA status & OTP generate
	case "mfa:status_before_enable",
		"mfa:status_after_disable":
		return usersDiffCompareResponseSuccess(v2Res, goRes, false, false)

	case "mfa:status_after_enable":
		return usersDiffCompareResponseSuccess(v2Res, goRes, true, false)

	case "mfa:otp_generate":
		return usersDiffCompareOTPGenerate(v2Res, goRes)

	// PassKey dynamic options / list / register / delete
	case "mfa:passkey_list_empty",
		"mfa:passkey_list_after_delete":
		return usersDiffCompareResponseDataExact(v2Res, goRes, true)

	case "mfa:passkey_list_after_register":
		return usersDiffComparePasskeyList(v2Res, goRes)

	case "mfa:passkey_register_start",
		"mfa:passkey_register_start_live",
		"mfa:passkey_auth_start_discoverable",
		"mfa:passkey_auth_start_live":
		return usersDiffComparePasskeyStart(v2Res, goRes)

	case "mfa:passkey_register_finish_live",
		"mfa:passkey_delete_valid":
		return usersDiffCompareResponseSuccess(v2Res, goRes, true, true)

	default:
		return usersDiffCompareExactJSON(v2Res, goRes)
	}
}

func usersDiffCompareLoginThrottle429(v2Res, goRes usersDiffResponse, expectedV2Status int) (bool, string) {
	if v2Res.StatusCode != expectedV2Status {
		return false, fmt.Sprintf("V2 status=%d want=%d (body=%s)", v2Res.StatusCode, expectedV2Status, v2Res.BodyText)
	}
	if goRes.StatusCode != http.StatusTooManyRequests {
		return false, fmt.Sprintf("Go login throttle status=%d want=429 (body=%s)", goRes.StatusCode, goRes.BodyText)
	}
	return true, fmt.Sprintf("intentional v0.0.2 login throttle verified (V2=%d, Go=429)", v2Res.StatusCode)
}

func usersDiffCompareTokenResponse(v2Res, goRes usersDiffResponse, requireCookie bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T | V2=%s vs Go=%s", v2Res.JSON, goRes.JSON, truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
	}
	v2Keys := sortedMapKeys(v2Map)
	goKeys := sortedMapKeys(goMap)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", v2Keys, goKeys))
	}
	if s, _ := v2Map["access_token"].(string); s == "" {
		diffs = append(diffs, "v2 missing access_token")
	}
	if s, _ := goMap["access_token"].(string); s == "" {
		diffs = append(diffs, "go missing access_token")
	}
	for _, field := range []string{"token_type", "super_user", "user_name", "permissions", "wizard"} {
		if !reflect.DeepEqual(v2Map[field], goMap[field]) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", field, v2Map[field], goMap[field]))
		}
	}
	if requireCookie && v2Res.Headers.HasResourceCookie != goRes.Headers.HasResourceCookie {
		diffs = append(diffs, fmt.Sprintf("resource_cookie: V2=%v vs Go=%v", v2Res.Headers.HasResourceCookie, goRes.Headers.HasResourceCookie))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 token schema (%d keys) & cookie matched", len(goKeys))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func usersDiffCompareMFARequired(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusUnauthorized || goRes.StatusCode != http.StatusUnauthorized {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if v2Res.Headers.XMFARequired != "true" || goRes.Headers.XMFARequired != "true" {
		diffs = append(diffs, fmt.Sprintf("X-MFA-Required: V2=%q vs Go=%q", v2Res.Headers.XMFARequired, goRes.Headers.XMFARequired))
	}
	if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
		diffs = append(diffs, fmt.Sprintf("body: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	}
	if len(diffs) == 0 {
		return true, "status=401 X-MFA-Required=true mfa_methods=[\"otp\"] matched"
	}
	return false, strings.Join(diffs, "; ")
}

func usersDiffCompareErrorEnvelope(v2Res, goRes usersDiffResponse, checkMessage bool) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON))
	} else {
		if v2Map["success"] != false || goMap["success"] != false {
			diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
		}
		v2Keys := sortedMapKeys(v2Map)
		goKeys := sortedMapKeys(goMap)
		if !reflect.DeepEqual(v2Keys, goKeys) {
			diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", v2Keys, goKeys))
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
		return true, fmt.Sprintf("status=%d error envelope matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=(%d %s) vs Go=(%d %s)", strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func usersDiffCompareInsufficientPermission400(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusBadRequest {
		diffs = append(diffs, fmt.Sprintf("v2_status: got=%d want=400", v2Res.StatusCode))
	}
	if goRes.StatusCode != http.StatusBadRequest {
		diffs = append(diffs, fmt.Sprintf("go_status: got=%d want=400", goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		diffs = append(diffs, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON))
	} else {
		if v2Map["success"] != false || goMap["success"] != false {
			diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
		}
		if v2Map["message"] != goMap["message"] {
			diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Map["message"], goMap["message"]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=400 insufficient-permission rejection matched (message=%q)", goMap["message"])
	}
	return false, fmt.Sprintf("%s | V2=(%d %s) vs Go=(%d %s)", strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func usersDiffCompareExactJSON(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !v2Res.IsJSON || !goRes.IsJSON {
		diffs = append(diffs, fmt.Sprintf("is_json: V2=%v vs Go=%v", v2Res.IsJSON, goRes.IsJSON))
	} else if !reflect.DeepEqual(v2Res.JSON, goRes.JSON) {
		diffs = append(diffs, fmt.Sprintf("json_mismatch: V2=%s vs Go=%s", truncBody(v2Res.BodyText), truncBody(goRes.BodyText)))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d exact JSON matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func usersDiffCompareResponseSuccess(v2Res, goRes usersDiffResponse, wantSuccess bool, checkExactMessage bool) (bool, string) {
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
	if checkExactMessage {
		v2Msg, _ := v2Map["message"].(string)
		goMsg, _ := goMap["message"].(string)
		if v2Msg != goMsg {
			diffs = append(diffs, fmt.Sprintf("message: V2=%q vs Go=%q", v2Msg, goMsg))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v matched", goRes.StatusCode, wantSuccess)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func usersDiffCompareResponseDataExact(v2Res, goRes usersDiffResponse, wantSuccess bool) (bool, string) {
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
	if !reflect.DeepEqual(v2Map["data"], goMap["data"]) {
		diffs = append(diffs, fmt.Sprintf("data: V2=%#v vs Go=%#v", v2Map["data"], goMap["data"]))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d success=%v data matched", goRes.StatusCode, wantSuccess)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func usersDiffCompareUserMap(prefix string, v2Map, goMap map[string]any) []string {
	var diffs []string
	v2Keys := sortedMapKeys(v2Map)
	goKeys := sortedMapKeys(goMap)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("%s keys: V2=%v vs Go=%v", prefix, v2Keys, goKeys))
	}
	for _, field := range []string{"name", "email", "is_active", "is_superuser", "is_otp", "permissions"} {
		if !reflect.DeepEqual(v2Map[field], goMap[field]) {
			diffs = append(diffs, fmt.Sprintf("%s.%s: V2=%#v vs Go=%#v", prefix, field, v2Map[field], goMap[field]))
		}
	}
	return diffs
}

func usersDiffCompareUserObject(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	diffs = append(diffs, usersDiffCompareUserMap("user", v2Map, goMap)...)
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d user object matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func usersDiffCompareUserList(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Arr, v2OK := v2Res.JSON.([]any)
	goArr, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}
	if len(v2Arr) != len(goArr) {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d", len(v2Arr), len(goArr))
	}
	for i := range v2Arr {
		v2M, _ := v2Arr[i].(map[string]any)
		goM, _ := goArr[i].(map[string]any)
		diffs = append(diffs, usersDiffCompareUserMap(fmt.Sprintf("user[%d]", i), v2M, goM)...)
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d users matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func usersDiffCompareOTPGenerate(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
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
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	for _, k := range []string{"secret", "uri"} {
		v2S, _ := v2Data[k].(string)
		goS, _ := goData[k].(string)
		if v2S == "" || goS == "" {
			diffs = append(diffs, fmt.Sprintf("data.%s empty: V2=%q Go=%q", k, v2S, goS))
		}
	}
	if uri, _ := goData["uri"].(string); !strings.HasPrefix(uri, "otpauth://totp/") {
		diffs = append(diffs, fmt.Sprintf("go uri invalid prefix: %q", uri))
	}
	if len(diffs) == 0 {
		return true, "status=200 OTP secret & otpauth URI generated"
	}
	return false, strings.Join(diffs, "; ")
}

func usersDiffComparePasskeyStart(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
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
	v2Data, _ := v2Map["data"].(map[string]any)
	goData, _ := goMap["data"].(map[string]any)
	if !reflect.DeepEqual(sortedMapKeys(v2Data), sortedMapKeys(goData)) {
		diffs = append(diffs, fmt.Sprintf("data_keys: V2=%v vs Go=%v", sortedMapKeys(v2Data), sortedMapKeys(goData)))
	}
	for _, side := range []struct {
		name string
		data map[string]any
	}{{"V2", v2Data}, {"Go", goData}} {
		tx, _ := side.data["transaction_token"].(string)
		optsStr, _ := side.data["options"].(string)
		if tx == "" {
			diffs = append(diffs, side.name+" missing transaction_token")
		}
		var opts map[string]any
		if err := json.Unmarshal([]byte(optsStr), &opts); err != nil || opts["challenge"] == nil {
			diffs = append(diffs, fmt.Sprintf("%s invalid options JSON: %q", side.name, truncBody(optsStr)))
		}
	}
	if len(diffs) == 0 {
		return true, "status=200 passkey options JSON & transaction_token matched"
	}
	return false, strings.Join(diffs, "; ")
}

func usersDiffComparePasskeyList(v2Res, goRes usersDiffResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != http.StatusOK || goRes.StatusCode != http.StatusOK {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, _ := v2Res.JSON.(map[string]any)
	goMap, _ := goRes.JSON.(map[string]any)
	if v2Map["success"] != true || goMap["success"] != true {
		return false, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"])
	}
	v2List, _ := v2Map["data"].([]any)
	goList, _ := goMap["data"].([]any)
	if len(v2List) != len(goList) || len(goList) == 0 {
		return false, fmt.Sprintf("len: V2=%d vs Go=%d", len(v2List), len(goList))
	}
	v2Item, _ := v2List[0].(map[string]any)
	goItem, _ := goList[0].(map[string]any)
	if !reflect.DeepEqual(sortedMapKeys(v2Item), sortedMapKeys(goItem)) {
		diffs = append(diffs, fmt.Sprintf("item_keys: V2=%v vs Go=%v", sortedMapKeys(v2Item), sortedMapKeys(goItem)))
	}
	for _, field := range []string{"name", "transports"} {
		if !reflect.DeepEqual(v2Item[field], goItem[field]) {
			diffs = append(diffs, fmt.Sprintf("item.%s: V2=%#v vs Go=%#v", field, v2Item[field], goItem[field]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=200 %d passkey item keys & fields matched", len(goList))
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func usersDiffCompareDBSnapshots(v2Snap, goSnap usersDiffDBSnapshot) (bool, string) {
	var diffs []string
	if !reflect.DeepEqual(v2Snap.Users, goSnap.Users) {
		v2J, _ := json.Marshal(v2Snap.Users)
		goJ, _ := json.Marshal(goSnap.Users)
		diffs = append(diffs, fmt.Sprintf("users: V2=%s vs Go=%s", string(v2J), string(goJ)))
	}
	if !reflect.DeepEqual(v2Snap.PasskeyCounts, goSnap.PasskeyCounts) {
		diffs = append(diffs, fmt.Sprintf("passkey_counts: V2=%#v vs Go=%#v", v2Snap.PasskeyCounts, goSnap.PasskeyCounts))
	}
	if !reflect.DeepEqual(v2Snap.UserConfigs, goSnap.UserConfigs) {
		diffs = append(diffs, fmt.Sprintf("user_configs: V2=%#v vs Go=%#v", v2Snap.UserConfigs, goSnap.UserConfigs))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("SQLite DB mutations matched (%d users, %d passkey holders, %d user configs)", len(goSnap.Users), len(goSnap.PasskeyCounts), len(goSnap.UserConfigs))
	}
	return false, strings.Join(diffs, "; ")
}
