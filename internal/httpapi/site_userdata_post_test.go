package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

type fakeSiteUserDataPostStore struct {
	*fakeSiteUserDataAPIStore
	saveCalls   int
	savedDomain string
	savedName   string
	savedData   database.SiteUserData
	saveErr     error
	operations  *[]string
}

func (s *fakeSiteUserDataPostStore) SaveSiteUserData(
	_ context.Context,
	domain string,
	name string,
	payload database.SiteUserData,
) error {
	if s.operations != nil {
		*s.operations = append(*s.operations, "save")
	}
	s.saveCalls++
	s.savedDomain = domain
	s.savedName = name
	s.savedData = payload
	return s.saveErr
}

type fakeSiteUserDataEffects struct {
	calls      int
	siteID     int
	siteName   string
	siteURL    string
	data       sitesvc.UserDataResult
	err        error
	operations *[]string
}

func (f *fakeSiteUserDataEffects) AfterSiteUserDataRefresh(
	_ context.Context,
	siteID int,
	siteName string,
	siteURL string,
	data sitesvc.UserDataResult,
) error {
	if f.operations != nil {
		*f.operations = append(*f.operations, "effects")
	}
	f.calls++
	f.siteID, f.siteName, f.siteURL, f.data = siteID, siteName, siteURL, data
	return f.err
}

func TestRefreshSiteUserDataMatchesV2156PostContract(t *testing.T) {
	site := database.Site{
		ID: 7, Domain: "tracker.example", Name: "Tracker", URL: "https://tracker.example", Enabled: true,
	}
	completeData := completeSiteUserDataPostFixture()
	completePersistedData := databaseSiteUserData(completeData)

	tests := []struct {
		name           string
		path           string
		sites          map[int]database.Site
		userData       sitesvc.UserDataResult
		userDataErr    error
		saveErr        error
		wantStatus     int
		wantSuccess    bool
		wantMessage    string
		wantEmptyData  bool
		wantData       *sitesvc.UserDataResult
		wantParseCalls int
		wantSaveCalls  int
	}{
		{
			name: "v1 non integer is 422", path: "/api/v1/site/userdata/not-an-int",
			sites: map[int]database.Site{}, wantStatus: http.StatusUnprocessableEntity,
			wantMessage: "站点 ID 无效",
		},
		{
			name: "v2 zero is missing", path: "/api/v2/site/userdata/0",
			sites: map[int]database.Site{}, wantStatus: http.StatusNotFound,
			wantMessage: "站点 0 不存在",
		},
		{
			name: "v1 negative is missing", path: "/api/v1/site/userdata/-1",
			sites: map[int]database.Site{}, wantStatus: http.StatusNotFound,
			wantMessage: "站点 -1 不存在",
		},
		{
			name: "v2 unknown site is missing", path: "/api/v2/site/userdata/99",
			sites: map[int]database.Site{}, wantStatus: http.StatusNotFound,
			wantMessage: "站点 99 不存在",
		},
		{
			name: "v2 parser success persists once and returns all data", path: "/api/v2/site/userdata/7",
			sites:    map[int]database.Site{site.ID: site},
			userData: completeData, wantStatus: http.StatusOK, wantSuccess: true,
			wantData: &completeData, wantParseCalls: 1, wantSaveCalls: 1,
		},
		{
			name: "v1 parser error returns empty success without persistence", path: "/api/v1/site/userdata/7",
			sites:       map[int]database.Site{site.ID: site},
			userDataErr: errors.New("parser credentials expired"), wantStatus: http.StatusOK, wantSuccess: true,
			wantEmptyData: true, wantParseCalls: 1,
		},
		{
			name: "v2 persistence failure remains 500", path: "/api/v2/site/userdata/7",
			sites:    map[int]database.Site{site.ID: site},
			userData: completeData, saveErr: errors.New("postgres unavailable"),
			wantStatus: http.StatusInternalServerError, wantParseCalls: 1, wantSaveCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeSiteUserDataPostStore{
				fakeSiteUserDataAPIStore: &fakeSiteUserDataAPIStore{
					fakeSiteStore: &fakeSiteStore{sites: tt.sites},
				},
				saveErr: tt.saveErr,
			}
			parseCalls := 0
			siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
				ID: site.ID, Key: "tracker", Name: site.Name, URL: site.URL,
				Driver: &httpapiFakeDriver{
					userDataFn: func(context.Context, sitesvc.MergedSite) (sitesvc.UserDataResult, error) {
						parseCalls++
						return tt.userData, tt.userDataErr
					},
				},
			})
			router := siteUserDataPostRouter(t, store, siteSvc)
			response := performSiteUserDataPostRequest(router, tt.path)

			if response.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", response.Code, tt.wantStatus, response.Body.String())
			}
			if parseCalls != tt.wantParseCalls {
				t.Errorf("UserData calls = %d, want %d", parseCalls, tt.wantParseCalls)
			}
			if store.saveCalls != tt.wantSaveCalls {
				t.Errorf("SaveSiteUserData calls = %d, want %d", store.saveCalls, tt.wantSaveCalls)
			}
			if tt.wantSaveCalls == 1 {
				if store.savedDomain != site.Domain || store.savedName != site.Name ||
					!reflect.DeepEqual(store.savedData, completePersistedData) {
					t.Errorf(
						"saved = domain %q name %q data %#v, want %q %q %#v",
						store.savedDomain, store.savedName, store.savedData, site.Domain, site.Name, completePersistedData,
					)
				}
			}
			if tt.wantStatus == http.StatusInternalServerError {
				return
			}

			var result struct {
				Success bool            `json:"success"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatalf("decode response: %v; body=%s", err, response.Body.String())
			}
			if result.Success != tt.wantSuccess || result.Message != tt.wantMessage {
				t.Errorf(
					"response = success %v message %q, want %v %q; body=%s",
					result.Success, result.Message, tt.wantSuccess, tt.wantMessage, response.Body.String(),
				)
			}
			if tt.wantEmptyData && strings.TrimSpace(string(result.Data)) != "{}" {
				t.Errorf("data = %s, want {}", result.Data)
			}
			if tt.wantData != nil {
				assertCompleteSiteUserDataPostResponse(t, result.Data, *tt.wantData)
			}
		})
	}
}

func TestRefreshSiteUserDataRunsV2EffectsOnlyAfterSuccessfulSave(t *testing.T) {
	site := database.Site{
		ID: 7, Domain: "tracker.example", Name: "Tracker", URL: "https://tracker.example", Enabled: true,
	}
	sentinel := errors.New("side effect failed")
	tests := []struct {
		name           string
		parserErr      error
		saveErr        error
		effectsErr     error
		wantStatus     int
		wantOperations []string
		wantEffects    int
	}{
		{name: "success", wantStatus: http.StatusOK, wantOperations: []string{"save", "effects"}, wantEffects: 1},
		{name: "parser failure", parserErr: sentinel, wantStatus: http.StatusOK, wantOperations: []string{}},
		{name: "save failure", saveErr: sentinel, wantStatus: http.StatusInternalServerError, wantOperations: []string{"save"}},
		{name: "effect failure", effectsErr: sentinel, wantStatus: http.StatusInternalServerError,
			wantOperations: []string{"save", "effects"}, wantEffects: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			operations := make([]string, 0, 2)
			data := completeSiteUserDataPostFixture()
			store := &fakeSiteUserDataPostStore{
				fakeSiteUserDataAPIStore: &fakeSiteUserDataAPIStore{
					fakeSiteStore: &fakeSiteStore{sites: map[int]database.Site{site.ID: site}},
				},
				saveErr: tt.saveErr, operations: &operations,
			}
			effects := &fakeSiteUserDataEffects{err: tt.effectsErr, operations: &operations}
			siteSvc := newTestHTTPAPISiteService(t, testSiteSpec{
				ID: site.ID, Key: "tracker", Name: site.Name, URL: site.URL,
				Driver: &httpapiFakeDriver{
					userDataFn: func(context.Context, sitesvc.MergedSite) (sitesvc.UserDataResult, error) {
						return data, tt.parserErr
					},
				},
			})
			router := siteUserDataPostRouter(t, store, siteSvc, effects)

			response := performSiteUserDataPostRequest(router, "/api/v1/site/userdata/7")
			if response.Code != tt.wantStatus || !reflect.DeepEqual(operations, tt.wantOperations) ||
				effects.calls != tt.wantEffects {
				t.Fatalf(
					"status=%d operations=%#v effects=%d, want %d/%#v/%d; body=%s",
					response.Code, operations, effects.calls,
					tt.wantStatus, tt.wantOperations, tt.wantEffects, response.Body.String(),
				)
			}
			if effects.calls == 1 && (effects.siteID != site.ID || effects.siteName != site.Name ||
				effects.siteURL != site.URL || !reflect.DeepEqual(effects.data, data)) {
				t.Fatalf("effects args = %#v", effects)
			}
		})
	}
}

func siteUserDataPostRouter(
	t *testing.T,
	store *fakeSiteUserDataPostStore,
	siteSvc *siteservice.DefaultService,
	effects ...SiteUserDataEffects,
) http.Handler {
	t.Helper()
	deps := Dependencies{
		Sites:       store,
		Users:       fakeUserLookup{user: auth.User{ID: 1, SuperUser: true}},
		SiteService: siteSvc,
	}
	if len(effects) > 0 {
		deps.SiteUserDataEffects = effects[0]
	}
	router := chi.NewRouter()
	router.Route("/api/v1", deps.registerSiteCompatibility)
	router.Route("/api/v2", deps.registerSiteCompatibility)
	return router
}

func performSiteUserDataPostRequest(handler http.Handler, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
	request = request.WithContext(context.WithValue(request.Context(), claimsContextKey, auth.Claims{
		SuperUser:        true,
		RegisteredClaims: jwt.RegisteredClaims{Subject: "1"},
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func assertCompleteSiteUserDataPostResponse(t *testing.T, raw json.RawMessage, want sitesvc.UserDataResult) {
	t.Helper()
	var got sitesvc.UserDataResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode user data: %v; data=%s", err, raw)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("user data = %#v, want %#v", got, want)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode user data fields: %v; data=%s", err, raw)
	}
	if _, exists := fields["id"]; exists {
		t.Errorf("POST user data leaked database id: %s", raw)
	}
	if _, exists := fields["name"]; exists {
		t.Errorf("POST user data leaked database name: %s", raw)
	}
}

func completeSiteUserDataPostFixture() sitesvc.UserDataResult {
	username := "alice"
	userID := "42"
	userLevel := "VIP"
	joinAt := "2020-01-02"
	errMessage := ""
	updatedTime := "12:34:56"
	return sitesvc.UserDataResult{
		SiteID: 7, Domain: "parser.example", Username: &username, UserID: userID, UserLevel: &userLevel, JoinAt: &joinAt,
		Bonus: 12.5, Upload: 4096, Download: 1024, Ratio: 4,
		Seeding: 12, Leeching: 3, SeedingSize: 8192, LeechingSize: 256,
		SeedingInfo: [][]int64{{7, 8192}}, MessageUnread: 2,
		MessageUnreadContents: [][]any{{"title", "2026-08-16", "body", "source-1"}},
		ErrMsg:                &errMessage, UpdatedDay: "2026-08-16", UpdatedTime: &updatedTime,
	}
}

var _ SiteUserDataStore = (*fakeSiteUserDataPostStore)(nil)
var _ SiteUserDataEffects = (*fakeSiteUserDataEffects)(nil)
