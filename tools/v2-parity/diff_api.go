package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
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

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
)

// APIDiffStats summarizes live two-sided Python V2 vs Go HTTP API parity checks.
type APIDiffStats struct {
	Domain string `json:"domain"`
	Total  int    `json:"total"`
	Passed int    `json:"passed"`
	Failed int    `json:"failed"`
}

// APIProbeRequest describes one HTTP request replayed identically against both
// real Python V2 FastAPI (TestClient) and real Go httpapi.NewRouter (httptest).
type APIProbeRequest struct {
	ID                      string            `json:"id"`
	Method                  string            `json:"method"`
	Path                    string            `json:"path"`
	Headers                 map[string]string `json:"headers,omitempty"`
	BodyBase64              string            `json:"body_base64,omitempty"`
	CookieCloudLocalEnabled *bool             `json:"cookiecloud_local_enabled,omitempty"`
}

// APIProbeInput is the exact JSON payload fed to BOTH probe_api.py and Go httpapi.
type APIProbeInput struct {
	APIToken              string            `json:"api_token"`
	CookieCloudAuthHeader string            `json:"cookiecloud_auth_header"`
	CookieCloudUUID       string            `json:"cookiecloud_uuid"`
	CookieCloudPassword   string            `json:"cookiecloud_password"`
	CookieCloudEncrypted  string            `json:"cookiecloud_encrypted"`
	CookieCloudMissingID  string            `json:"cookiecloud_missing_uuid"`
	Requests              []APIProbeRequest `json:"requests"`
}

// APIProbeResponse captures the raw HTTP response produced by either V2 or Go.
type APIProbeResponse struct {
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type"`
	BodyText    string `json:"body_text"`
	IsJSON      bool   `json:"is_json"`
	JSON        any    `json:"json"`
}

// APIProbeOutput is emitted on stdout by tools/v2-parity/probe_api.py and mirrored by Go.
type APIProbeOutput struct {
	OK            bool                        `json:"ok"`
	Error         string                      `json:"error,omitempty"`
	Traceback     string                      `json:"traceback,omitempty"`
	V2Version     string                      `json:"v2_version,omitempty"`
	PythonVersion string                      `json:"python_version,omitempty"`
	RouterMode    string                      `json:"router_mode,omitempty"`
	Results       map[string]APIProbeResponse `json:"results"`
}

// apiDiffEnvSettings provides a concurrency-safe in-memory EnvironmentSettings
// implementation so Go httpapi.NewRouter toggles CookieCloud settings cleanly
// without mutating process-global environment variables.
type apiDiffEnvSettings struct {
	mu     sync.RWMutex
	values map[string]any
}

func newAPIDiffEnvSettings(initial map[string]any) *apiDiffEnvSettings {
	cp := make(map[string]any, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &apiDiffEnvSettings{values: cp}
}

func (e *apiDiffEnvSettings) Snapshot() map[string]any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	cp := make(map[string]any, len(e.values))
	for k, v := range e.values {
		cp[k] = v
	}
	return cp
}

func (e *apiDiffEnvSettings) Update(_ context.Context, updates map[string]any) (map[string]config.EnvironmentUpdateResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	res := make(map[string]config.EnvironmentUpdateResult, len(updates))
	for k, v := range updates {
		e.values[k] = v
		res[k] = config.EnvironmentUpdateResult{Changed: true}
	}
	return res, nil
}

func (e *apiDiffEnvSettings) Set(key string, val any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.values[key] = val
}

type apiDiffUserLookup struct{}

func (apiDiffUserLookup) UserByID(_ context.Context, id int64) (auth.User, error) {
	if id == 1 {
		return auth.User{
			ID:        1,
			Username:  "admin",
			SuperUser: true,
		}, nil
	}
	return auth.User{}, os.ErrNotExist
}

func defaultAPIProbeInput() (APIProbeInput, error) {
	const (
		apiToken   = "parity-api-token-2026"
		ccAuth     = "cc-parity-secret-header"
		ccUUID     = "UserKey12345"
		ccPass     = "p4ssw0rd"
		ccMissing  = "MissingKey999"
		rawCookies = `{"cookie_data":{"pt.example.com":[{"name":"uid","value":"42"}]}}`
	)

	encrypted, err := cookiecloud.Encrypt([]byte(rawCookies), cookiecloud.CryptKey(ccUUID, ccPass))
	if err != nil {
		return APIProbeInput{}, fmt.Errorf("encrypt cookiecloud fixture: %w", err)
	}
	updateJSON, err := json.Marshal(map[string]string{
		"uuid":      ccUUID,
		"encrypted": encrypted,
	})
	if err != nil {
		return APIProbeInput{}, fmt.Errorf("marshal cookiecloud update fixture: %w", err)
	}
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	if _, err := gzw.Write(updateJSON); err != nil {
		return APIProbeInput{}, fmt.Errorf("gzip cookiecloud fixture: %w", err)
	}
	if err := gzw.Close(); err != nil {
		return APIProbeInput{}, fmt.Errorf("close gzip cookiecloud fixture: %w", err)
	}
	gzB64 := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	pwdBodyB64 := base64.StdEncoding.EncodeToString([]byte(`{"password":"` + ccPass + `"}`))

	falseVal := false
	trueVal := true

	return APIProbeInput{
		APIToken:              apiToken,
		CookieCloudAuthHeader: ccAuth,
		CookieCloudUUID:       ccUUID,
		CookieCloudPassword:   ccPass,
		CookieCloudEncrypted:  encrypted,
		CookieCloudMissingID:  ccMissing,
		Requests: []APIProbeRequest{
			// 1. Auth & System
			{
				ID:     "auth:system_ping_no_auth",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ping",
			},
			{
				ID:     "auth:system_ping_bad_query_token",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ping?token=wrong-token",
			},
			{
				ID:      "auth:system_ping_bad_api_key",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/ping",
				Headers: map[string]string{"X-API-KEY": "wrong-api-key"},
			},
			{
				ID:     "auth:system_ping_valid_query_token",
				Method: http.MethodGet,
				Path:   "/api/v1/system/ping?token=" + apiToken,
			},
			{
				ID:      "auth:system_ping_valid_x_api_key",
				Method:  http.MethodGet,
				Path:    "/api/v1/system/ping",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},
			{
				ID:      "workflow:event_types",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/event_types",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},
			{
				ID:      "workflow:actions",
				Method:  http.MethodGet,
				Path:    "/api/v1/workflow/actions",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},

			// 2. CookieCloud Local Server (/cookiecloud/*)
			{
				ID:                      "cookiecloud:disabled_get_root",
				Method:                  http.MethodGet,
				Path:                    "/cookiecloud/",
				CookieCloudLocalEnabled: &falseVal,
			},
			{
				ID:                      "cookiecloud:enabled_get_root",
				Method:                  http.MethodGet,
				Path:                    "/cookiecloud/",
				CookieCloudLocalEnabled: &trueVal,
			},
			{
				ID:                      "cookiecloud:update_wrong_auth",
				Method:                  http.MethodPost,
				Path:                    "/cookiecloud/update",
				Headers:                 map[string]string{"Content-Encoding": "gzip", "Content-Type": "application/json", "X-CookieCloud-Auth": "wrong-secret"},
				BodyBase64:              gzB64,
				CookieCloudLocalEnabled: &trueVal,
			},
			{
				ID:                      "cookiecloud:update_valid_gzip",
				Method:                  http.MethodPost,
				Path:                    "/cookiecloud/update",
				Headers:                 map[string]string{"Content-Encoding": "gzip", "Content-Type": "application/json", "X-CookieCloud-Auth": ccAuth},
				BodyBase64:              gzB64,
				CookieCloudLocalEnabled: &trueVal,
			},
			{
				ID:                      "cookiecloud:get_encrypted",
				Method:                  http.MethodGet,
				Path:                    "/cookiecloud/get/" + ccUUID,
				CookieCloudLocalEnabled: &trueVal,
			},
			{
				ID:                      "cookiecloud:post_decrypt",
				Method:                  http.MethodPost,
				Path:                    "/cookiecloud/get/" + ccUUID,
				Headers:                 map[string]string{"Content-Type": "application/json"},
				BodyBase64:              pwdBodyB64,
				CookieCloudLocalEnabled: &trueVal,
			},
			{
				ID:                      "cookiecloud:get_missing_uuid",
				Method:                  http.MethodGet,
				Path:                    "/cookiecloud/get/" + ccMissing,
				CookieCloudLocalEnabled: &trueVal,
			},

			// 3. Radarr / Sonarr v3 API (/api/v3/*)
			{
				ID:     "servarr:missing_api_key",
				Method: http.MethodGet,
				Path:   "/api/v3/system/status",
			},
			{
				ID:      "servarr:wrong_api_key",
				Method:  http.MethodGet,
				Path:    "/api/v3/system/status",
				Headers: map[string]string{"X-Api-Key": "wrong-arr-key"},
			},
			{
				ID:      "servarr:system_status",
				Method:  http.MethodGet,
				Path:    "/api/v3/system/status",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:quality_profile",
				Method:  http.MethodGet,
				Path:    "/api/v3/qualityProfile",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:root_folder",
				Method:  http.MethodGet,
				Path:    "/api/v3/rootfolder",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:tag",
				Method:  http.MethodGet,
				Path:    "/api/v3/tag",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:language_profile",
				Method:  http.MethodGet,
				Path:    "/api/v3/languageprofile",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:movie_empty",
				Method:  http.MethodGet,
				Path:    "/api/v3/movie",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},
			{
				ID:      "servarr:series_empty",
				Method:  http.MethodGet,
				Path:    "/api/v3/series",
				Headers: map[string]string{"X-Api-Key": apiToken},
			},

			// 4. Media & Dashboard
			{
				ID:      "media:recognize_title",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize?title=Dune.2021.2160p.WEB-DL.mkv",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},
			{
				ID:      "media:recognize_file",
				Method:  http.MethodGet,
				Path:    "/api/v1/media/recognize_file?path=/downloads/Dune.2021.2160p.WEB-DL.mkv",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},
			{
				ID:      "dashboard:transfer_7d",
				Method:  http.MethodGet,
				Path:    "/api/v1/dashboard/transfer?days=7",
				Headers: map[string]string{"X-API-KEY": apiToken},
			},
		},
	}, nil
}

func runPythonAPIProbe(repoRoot, v2Root, pythonPath string, input APIProbeInput) (APIProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_api.py")
	if _, err := os.Stat(probeScript); err != nil {
		return APIProbeOutput{}, "", fmt.Errorf("probe_api.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return APIProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return APIProbeOutput{}, resolvedPy, fmt.Errorf("marshal API probe input: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp APIProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return APIProbeOutput{}, resolvedPy, fmt.Errorf(
				"decode probe_api output: %w (runErr=%v, stderr=%s, stdout=%s)",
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
		return resp, resolvedPy, fmt.Errorf("probe_api.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

func runGoAPIDifferential(input APIProbeInput) (APIProbeOutput, error) {
	cookieDir, err := os.MkdirTemp("", "mp-go-api-diff-cc-*")
	if err != nil {
		return APIProbeOutput{}, fmt.Errorf("create temp cookie dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(cookieDir) }()

	envSettings := newAPIDiffEnvSettings(map[string]any{
		"COOKIECLOUD_ENABLE_LOCAL": false,
		"COOKIECLOUD_AUTH_HEADER":  input.CookieCloudAuthHeader,
	})
	authSvc := auth.NewService(nil, "api-diff-jwt-secret", "api-diff-resource-secret", time.Hour)
	router := httpapi.NewRouter(httpapi.Dependencies{
		Auth:                authSvc,
		Users:               apiDiffUserLookup{},
		EnvironmentSettings: envSettings,
		Config: config.Config{
			APIToken:               input.APIToken,
			BootstrapUsername:      "admin",
			ConfigDir:              "/config",
			CookieCloudEnableLocal: false,
			CookieCloudCookiePath:  cookieDir,
			MaxRequestBody:         4 << 20,
			Location:               time.UTC,
		},
	})

	results := make(map[string]APIProbeResponse, len(input.Requests))
	for _, spec := range input.Requests {
		if spec.CookieCloudLocalEnabled != nil {
			envSettings.Set("COOKIECLOUD_ENABLE_LOCAL", *spec.CookieCloudLocalEnabled)
		}
		var bodyReader *bytes.Reader
		if spec.BodyBase64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(spec.BodyBase64)
			if decErr != nil {
				return APIProbeOutput{}, fmt.Errorf("decode body_base64 for %s: %w", spec.ID, decErr)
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

	return APIProbeOutput{
		OK:      true,
		Results: results,
	}, nil
}

// evaluateAPIDifferential runs real Python V2 FastAPI vs real Go httpapi.NewRouter
// on identical HTTP requests and reports every status/schema/semantic mismatch.
func evaluateAPIDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) (APIDiffStats, error) {
	stats := APIDiffStats{Domain: "diff_api"}

	trimmedV2 := strings.TrimSpace(v2Root)
	if trimmedV2 == "" {
		return stats, fmt.Errorf("v2Root is required for API differential evaluation")
	}
	if info, err := os.Stat(trimmedV2); err != nil || !info.IsDir() {
		return stats, fmt.Errorf("v2Root is not a readable directory: %s", trimmedV2)
	}

	input, err := defaultAPIProbeInput()
	if err != nil {
		return stats, err
	}

	v2Out, _, err := runPythonAPIProbe(repoRoot, trimmedV2, v2Python, input)
	if err != nil {
		return stats, err
	}
	goOut, err := runGoAPIDifferential(input)
	if err != nil {
		return stats, fmt.Errorf("run Go API differential: %w", err)
	}

	record := func(item string, ok bool, detail string) {
		stats.Total++
		if ok {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if addResult != nil {
			addResult("diff_api", item, ok, detail)
		}
	}

	for _, req := range input.Requests {
		v2Res, hasV2 := v2Out.Results[req.ID]
		goRes, hasGo := goOut.Results[req.ID]
		if !hasV2 || !hasGo {
			record(req.ID, false, fmt.Sprintf("missing response: hasV2=%v hasGo=%v", hasV2, hasGo))
			continue
		}
		ok, detail := compareAPIResponse(req.ID, v2Res, goRes)
		record(req.ID, ok, detail)
	}

	return stats, nil
}

func compareAPIResponse(id string, v2Res, goRes APIProbeResponse) (bool, string) {
	switch id {
	case "auth:system_ping_no_auth",
		"auth:system_ping_bad_query_token",
		"auth:system_ping_bad_api_key",
		"cookiecloud:disabled_get_root",
		"cookiecloud:update_wrong_auth",
		"servarr:missing_api_key",
		"servarr:wrong_api_key":
		return compareErrorEnvelope(v2Res, goRes)

	case "cookiecloud:get_missing_uuid":
		return compareCookieCloudMissingUUID(v2Res, goRes)

	case "auth:system_ping_valid_query_token",
		"auth:system_ping_valid_x_api_key":
		return compareSystemPingSuccess(v2Res, goRes)

	case "workflow:event_types":
		return compareWorkflowEventTypes(v2Res, goRes)

	case "workflow:actions":
		return compareWorkflowActions(v2Res, goRes)

	case "cookiecloud:enabled_get_root":
		return comparePlainText(v2Res, goRes)

	case "cookiecloud:update_valid_gzip",
		"cookiecloud:get_encrypted",
		"cookiecloud:post_decrypt",
		"servarr:quality_profile",
		"servarr:root_folder",
		"servarr:tag",
		"servarr:language_profile",
		"servarr:movie_empty",
		"servarr:series_empty":
		return compareExactJSON(v2Res, goRes)

	case "servarr:system_status":
		return compareServarrSystemStatus(v2Res, goRes)

	case "media:recognize_title":
		return compareMediaRecognizeTitle(v2Res, goRes)

	case "media:recognize_file":
		return compareMediaRecognizeFile(v2Res, goRes)

	case "dashboard:transfer_7d":
		return compareDashboardTransfer(v2Res, goRes)

	default:
		return compareExactJSON(v2Res, goRes)
	}
}

func compareErrorEnvelope(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if v2Res.IsJSON != goRes.IsJSON {
		diffs = append(diffs, fmt.Sprintf("is_json: V2=%v vs Go=%v", v2Res.IsJSON, goRes.IsJSON))
	}
	if v2Res.IsJSON && goRes.IsJSON {
		v2Map, v2OK := v2Res.JSON.(map[string]any)
		goMap, goOK := goRes.JSON.(map[string]any)
		if !v2OK || !goOK {
			diffs = append(diffs, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON))
		} else {
			if v2Map["success"] != goMap["success"] {
				diffs = append(diffs, fmt.Sprintf("success: V2=%v vs Go=%v", v2Map["success"], goMap["success"]))
			}
			v2Keys := sortedMapKeys(v2Map)
			goKeys := sortedMapKeys(goMap)
			if !reflect.DeepEqual(v2Keys, goKeys) {
				diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", v2Keys, goKeys))
			}
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d envelope matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=(status=%d body=%s) vs Go=(status=%d body=%s)",
		strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

// compareCookieCloudMissingUUID handles GET /cookiecloud/get/{missing_uuid}.
// Known upstream V2 v2.15.6 bug: app/api/servcookie.py:107 writes
// `if not file_path.exists():` without `await` on `anyio.Path.exists()`, so the
// coroutine object is truthy and `aiofiles.open` raises FileNotFoundError (HTTP 500)
// instead of reaching line 108's intended `HTTPException(status_code=404, detail="Item not found")`.
// Go intentionally implements the correct HTTP 404 ("Item not found") behavior while
// accepting V2's upstream 500 (or 404 if upstream fixes the missing await).
func compareCookieCloudMissingUUID(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if goRes.StatusCode != http.StatusNotFound {
		diffs = append(diffs, fmt.Sprintf("go_status: got=%d want=404", goRes.StatusCode))
	}
	if !goRes.IsJSON {
		diffs = append(diffs, "go_is_json: got=false want=true")
	} else if goMap, ok := goRes.JSON.(map[string]any); !ok {
		diffs = append(diffs, fmt.Sprintf("go_json_object: got=%T", goRes.JSON))
	} else {
		if goMap["success"] != false {
			diffs = append(diffs, fmt.Sprintf("go_success: got=%v want=false", goMap["success"]))
		}
		if msg, _ := goMap["message"].(string); msg != "Item not found" {
			diffs = append(diffs, fmt.Sprintf("go_message: got=%q want=%q", msg, "Item not found"))
		}
		if keys := sortedMapKeys(goMap); !reflect.DeepEqual(keys, []string{"data", "message", "success"}) {
			diffs = append(diffs, fmt.Sprintf("go_keys: got=%v want=[data message success]", keys))
		}
	}

	switch v2Res.StatusCode {
	case http.StatusInternalServerError:
		// Upstream V2 v2.15.6 missing-await bug in app/api/servcookie.py:107.
	case http.StatusNotFound:
		if ok, detail := compareErrorEnvelope(v2Res, goRes); !ok {
			diffs = append(diffs, detail)
		}
	default:
		diffs = append(diffs, fmt.Sprintf("v2_status: unexpected=%d (expected upstream bug 500 or fixed 404)", v2Res.StatusCode))
	}

	if len(diffs) == 0 {
		if v2Res.StatusCode == http.StatusInternalServerError {
			return true, "Go=404 (\"Item not found\") verified; V2=500 known upstream missing-await bug in servcookie.py:107"
		}
		return true, "status=404 envelope matched"
	}
	return false, fmt.Sprintf("%s | V2=(status=%d body=%s) vs Go=(status=%d body=%s)",
		strings.Join(diffs, "; "), v2Res.StatusCode, truncBody(v2Res.BodyText), goRes.StatusCode, truncBody(goRes.BodyText))
}

func compareSystemPingSuccess(v2Res, goRes APIProbeResponse) (bool, string) {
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
		if !reflect.DeepEqual(v2Map["data"], goMap["data"]) {
			diffs = append(diffs, fmt.Sprintf("data: V2=%#v vs Go=%#v", v2Map["data"], goMap["data"]))
		}
		v2Keys := sortedMapKeys(v2Map)
		goKeys := sortedMapKeys(goMap)
		if !reflect.DeepEqual(v2Keys, goKeys) {
			diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", v2Keys, goKeys))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d ping envelope matched", goRes.StatusCode)
	}
	return false, fmt.Sprintf("%s | V2=%s vs Go=%s", strings.Join(diffs, "; "), truncBody(v2Res.BodyText), truncBody(goRes.BodyText))
}

func compareWorkflowEventTypes(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}

	v2Map := make(map[string]string, len(v2List))
	goMap := make(map[string]string, len(goList))
	v2Excluded := 0
	for _, item := range v2List {
		if m, ok := item.(map[string]any); ok {
			val := fmt.Sprint(m["value"])
			// Filter AI-excluded events (e.g. `agent.tokens.usage`, marked `ai_excluded: true`
			// in tools/v2-parity/v2.15.6-parity-manifest.json) to match Go's non-AI parity contract.
			if strings.HasPrefix(val, "agent.") {
				v2Excluded++
				continue
			}
			v2Map[val] = fmt.Sprint(m["title"])
		}
	}
	for _, item := range goList {
		if m, ok := item.(map[string]any); ok {
			goMap[fmt.Sprint(m["value"])] = fmt.Sprint(m["title"])
		}
	}

	var missingInGo, extraInGo, titleDiffs []string
	for val, v2Title := range v2Map {
		goTitle, exists := goMap[val]
		if !exists {
			missingInGo = append(missingInGo, val)
			continue
		}
		if goTitle != v2Title {
			titleDiffs = append(titleDiffs, fmt.Sprintf("%s(V2=%q vs Go=%q)", val, v2Title, goTitle))
		}
	}
	for val := range goMap {
		if _, exists := v2Map[val]; !exists {
			extraInGo = append(extraInGo, val)
		}
	}
	sort.Strings(missingInGo)
	sort.Strings(extraInGo)
	sort.Strings(titleDiffs)

	if len(v2Map) != len(goMap) {
		diffs = append(diffs, fmt.Sprintf("count: V2=%d (ai_excluded=%d) vs Go=%d", len(v2Map), v2Excluded, len(goMap)))
	}
	if len(missingInGo) > 0 {
		diffs = append(diffs, fmt.Sprintf("missing_in_go=%v", missingInGo))
	}
	if len(extraInGo) > 0 {
		diffs = append(diffs, fmt.Sprintf("extra_in_go=%v", extraInGo))
	}
	if len(titleDiffs) > 0 {
		diffs = append(diffs, fmt.Sprintf("title_diffs=%v", titleDiffs))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d event types matched (%d ai_excluded filtered)", goRes.StatusCode, len(goMap), v2Excluded)
	}
	return false, strings.Join(diffs, "; ")
}

func compareWorkflowActions(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2List, v2OK := v2Res.JSON.([]any)
	goList, goOK := goRes.JSON.([]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("array_type: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}

	v2ByType := make(map[string]map[string]any, len(v2List))
	goByType := make(map[string]map[string]any, len(goList))
	for _, item := range v2List {
		if m, ok := item.(map[string]any); ok {
			v2ByType[fmt.Sprint(m["type"])] = m
		}
	}
	for _, item := range goList {
		if m, ok := item.(map[string]any); ok {
			goByType[fmt.Sprint(m["type"])] = m
		}
	}

	var missingTypes, extraTypes, keyDiffs []string
	for t, v2Act := range v2ByType {
		goAct, exists := goByType[t]
		if !exists {
			missingTypes = append(missingTypes, t)
			continue
		}
		v2Keys := sortedMapKeys(v2Act)
		goKeys := sortedMapKeys(goAct)
		if !reflect.DeepEqual(v2Keys, goKeys) {
			keyDiffs = append(keyDiffs, fmt.Sprintf("%s.keys(V2=%v vs Go=%v)", t, v2Keys, goKeys))
		}
		v2Contract, v2HasC := v2Act["contract"].(map[string]any)
		goContract, goHasC := goAct["contract"].(map[string]any)
		if v2HasC != goHasC {
			keyDiffs = append(keyDiffs, fmt.Sprintf("%s.contract(V2=%v vs Go=%v)", t, v2HasC, goHasC))
		} else if v2HasC && goHasC {
			v2CKeys := sortedMapKeys(v2Contract)
			goCKeys := sortedMapKeys(goContract)
			if !reflect.DeepEqual(v2CKeys, goCKeys) {
				keyDiffs = append(keyDiffs, fmt.Sprintf("%s.contract_keys(V2=%v vs Go=%v)", t, v2CKeys, goCKeys))
			}
		}
	}
	for t := range goByType {
		if _, exists := v2ByType[t]; !exists {
			extraTypes = append(extraTypes, t)
		}
	}
	sort.Strings(missingTypes)
	sort.Strings(extraTypes)
	sort.Strings(keyDiffs)

	if len(v2ByType) != len(goByType) {
		diffs = append(diffs, fmt.Sprintf("count: V2=%d vs Go=%d", len(v2ByType), len(goByType)))
	}
	if len(missingTypes) > 0 {
		diffs = append(diffs, fmt.Sprintf("missing_types=%v", missingTypes))
	}
	if len(extraTypes) > 0 {
		diffs = append(diffs, fmt.Sprintf("extra_types=%v", extraTypes))
	}
	if len(keyDiffs) > 0 {
		diffs = append(diffs, fmt.Sprintf("schema_diffs=%v", keyDiffs))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d workflow actions & schemas matched", goRes.StatusCode, len(goByType))
	}
	return false, strings.Join(diffs, "; ")
}

func comparePlainText(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	if !strings.HasPrefix(strings.ToLower(v2Res.ContentType), "text/plain") ||
		!strings.HasPrefix(strings.ToLower(goRes.ContentType), "text/plain") {
		diffs = append(diffs, fmt.Sprintf("content_type: V2=%q vs Go=%q", v2Res.ContentType, goRes.ContentType))
	}
	if v2Res.BodyText != goRes.BodyText {
		diffs = append(diffs, fmt.Sprintf("body: V2=%q vs Go=%q", v2Res.BodyText, goRes.BodyText))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d plain text body matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func compareExactJSON(v2Res, goRes APIProbeResponse) (bool, string) {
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
		return true, fmt.Sprintf("status=%d JSON matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func compareServarrSystemStatus(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}

	// Verify exact key set matches V2 Radarr/Sonarr v3 contract.
	v2Keys := sortedMapKeys(v2Map)
	goKeys := sortedMapKeys(goMap)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("keys: V2=%v vs Go=%v", v2Keys, goKeys))
	}

	// Verify core non-runtime-specific fields match identically.
	coreFields := []string{
		"appName",
		"instanceName",
		"isDebug",
		"isProduction",
		"isAdmin",
		"isUserInteractive",
		"startupPath",
		"appData",
		"isNetCore",
		"isDocker",
		"mode",
		"branch",
		"authentication",
		"migrationVersion",
		"urlBase",
		"packageAuthor",
		"packageUpdateMechanism",
		"packageUpdateMechanismMessage",
		"databaseVersion",
		"runtimeVersion",
	}
	for _, field := range coreFields {
		if !reflect.DeepEqual(v2Map[field], goMap[field]) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", field, v2Map[field], goMap[field]))
		}
	}

	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d %d keys & core fields matched", goRes.StatusCode, len(goKeys))
	}
	return false, strings.Join(diffs, "; ")
}

func compareMediaRecognizeTitle(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}

	v2Keys := sortedMapKeys(v2Map)
	goKeys := sortedMapKeys(goMap)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("top_keys: V2=%v vs Go=%v", v2Keys, goKeys))
	}
	if (v2Map["meta_info"] == nil) != (goMap["meta_info"] == nil) {
		diffs = append(diffs, fmt.Sprintf("meta_info_nil: V2=%v vs Go=%v", v2Map["meta_info"] == nil, goMap["meta_info"] == nil))
	}
	for _, field := range []string{"media_info", "torrent_info", "resource_source", "match_source", "candidate_recognized", "media_info_is_target", "confirmed_full_coverage"} {
		if !reflect.DeepEqual(v2Map[field], goMap[field]) {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%#v vs Go=%#v", field, v2Map[field], goMap[field]))
		}
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d offline recognize context matched", goRes.StatusCode)
	}
	return false, strings.Join(diffs, "; ")
}

func compareMediaRecognizeFile(v2Res, goRes APIProbeResponse) (bool, string) {
	var diffs []string
	if v2Res.StatusCode != goRes.StatusCode {
		diffs = append(diffs, fmt.Sprintf("status: V2=%d vs Go=%d", v2Res.StatusCode, goRes.StatusCode))
	}
	v2Map, v2OK := v2Res.JSON.(map[string]any)
	goMap, goOK := goRes.JSON.(map[string]any)
	if !v2OK || !goOK {
		return false, fmt.Sprintf("json_object: V2=%T vs Go=%T", v2Res.JSON, goRes.JSON)
	}

	v2TopKeys := sortedMapKeys(v2Map)
	goTopKeys := sortedMapKeys(goMap)
	if !reflect.DeepEqual(v2TopKeys, goTopKeys) {
		diffs = append(diffs, fmt.Sprintf("top_keys: V2=%v vs Go=%v", v2TopKeys, goTopKeys))
	}

	v2Meta, v2MetaOK := v2Map["meta_info"].(map[string]any)
	goMeta, goMetaOK := goMap["meta_info"].(map[string]any)
	if !v2MetaOK || !goMetaOK {
		diffs = append(diffs, fmt.Sprintf("meta_info_object: V2=%T vs Go=%T", v2Map["meta_info"], goMap["meta_info"]))
	} else {
		diffs = append(diffs, compareMetaInfoMaps(v2Meta, goMeta)...)
	}

	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d recognize_file context & full meta_info (%d keys) matched", goRes.StatusCode, len(goMeta))
	}
	return false, strings.Join(diffs, "; ")
}

func compareMetaInfoMaps(v2Meta, goMeta map[string]any) []string {
	var diffs []string
	v2Keys := sortedMapKeys(v2Meta)
	goKeys := sortedMapKeys(goMeta)
	if !reflect.DeepEqual(v2Keys, goKeys) {
		diffs = append(diffs, fmt.Sprintf("meta_info keys mismatch (V2=%d Go=%d): missing_in_go=%v extra_in_go=%v",
			len(v2Keys), len(goKeys), searchMediaDiffKeyDiff(v2Keys, goKeys), searchMediaDiffKeyDiff(goKeys, v2Keys)))
	}
	for _, k := range v2Keys {
		if _, ok := goMeta[k]; !ok {
			continue
		}
		if !reflect.DeepEqual(v2Meta[k], goMeta[k]) {
			diffs = append(diffs, fmt.Sprintf("meta_info.%s: V2=%#v vs Go=%#v", k, v2Meta[k], goMeta[k]))
		}
	}
	return diffs
}

func compareDashboardTransfer(v2Res, goRes APIProbeResponse) (bool, string) {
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
		diffs = append(diffs, fmt.Sprintf("len: V2=%d (%v) vs Go=%d (%v)", len(v2Arr), v2Arr, len(goArr), goArr))
	} else if !reflect.DeepEqual(v2Arr, goArr) {
		diffs = append(diffs, fmt.Sprintf("values: V2=%v vs Go=%v", v2Arr, goArr))
	}
	if len(diffs) == 0 {
		return true, fmt.Sprintf("status=%d len=%d matched", goRes.StatusCode, len(goArr))
	}
	return false, strings.Join(diffs, "; ")
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func truncBody(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 220 {
		return s[:220] + "..."
	}
	return s
}
