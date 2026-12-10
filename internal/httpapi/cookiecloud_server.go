package httpapi

import (
	"compress/gzip"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/cookiecloud"
)

var cookieCloudUUIDPattern = regexp.MustCompile(`^[a-zA-Z0-9]{5,}$`)

const maxCookieCloudPayloadBytes = 16 << 20

// cookieCloudRouter 实现 V2 `app/api/servcookie.py` 本地 CookieCloud 服务端，挂载在 `/cookiecloud`。
func (d Dependencies) cookieCloudRouter() http.Handler {
	router := chi.NewRouter()
	router.Use(d.requireCookieCloudLocalEnabled)
	router.Get("/", d.cookieCloudRoot)
	router.Post("/", d.cookieCloudRoot)
	router.With(d.requireCookieCloudUpdateAuth).Post("/update", d.cookieCloudUpdate)
	router.Get("/get/{uuid}", d.cookieCloudGet)
	router.Post("/get/{uuid}", d.cookieCloudPostGet)
	return router
}

func (d Dependencies) isCookieCloudLocalEnabled() bool {
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["COOKIECLOUD_ENABLE_LOCAL"]; ok {
			switch v := raw.(type) {
			case bool:
				return v
			case string:
				return strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
			}
		}
	}
	return d.Config.CookieCloudEnableLocal
}

func (d Dependencies) cookieCloudAuthHeader() string {
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["COOKIECLOUD_AUTH_HEADER"].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	return strings.TrimSpace(os.Getenv("COOKIECLOUD_AUTH_HEADER"))
}

func (d Dependencies) cookieCloudStorageDir() string {
	if p := strings.TrimSpace(d.Config.CookieCloudCookiePath); p != "" {
		return filepath.Clean(p)
	}
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["COOKIECLOUD_COOKIE_PATH"].(string); ok && strings.TrimSpace(raw) != "" {
			return filepath.Clean(strings.TrimSpace(raw))
		}
	}
	cfgDir := strings.TrimSpace(d.Config.ConfigDir)
	if cfgDir == "" {
		cfgDir = "config"
	}
	return filepath.Join(cfgDir, "cookies")
}

func (d Dependencies) requireCookieCloudLocalEnabled(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.isCookieCloudLocalEnabled() {
			writeError(w, http.StatusBadRequest, "本地CookieCloud服务器未启用")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) requireCookieCloudUpdateAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := d.cookieCloudAuthHeader()
		if expected == "" {
			next.ServeHTTP(w, r)
			return
		}
		provided := strings.TrimSpace(r.Header.Get("X-CookieCloud-Auth"))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeError(w, http.StatusForbidden, "CookieCloud认证失败")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) cookieCloudRoot(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("Hello MoviePilot! COOKIECLOUD API ROOT = /cookiecloud"))
}

func readCookieCloudRequestBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	var reader io.Reader = r.Body
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, err
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	}
	return io.ReadAll(io.LimitReader(reader, maxCookieCloudPayloadBytes))
}

func (d Dependencies) cookieCloudUpdate(w http.ResponseWriter, r *http.Request) {
	rawBody, err := readCookieCloudRequestBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求体读取失败")
		return
	}
	var req struct {
		UUID      string `json:"uuid"`
		Encrypted string `json:"encrypted"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	req.UUID = strings.TrimSpace(req.UUID)
	if !cookieCloudUUIDPattern.MatchString(req.UUID) {
		writeError(w, http.StatusUnprocessableEntity, "无效的 CookieCloud UUID")
		return
	}
	dir := d.cookieCloudStorageDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"action": "error"})
		return
	}
	filePath := filepath.Join(dir, req.UUID+".json")
	payload, err := json.Marshal(map[string]string{"encrypted": req.Encrypted})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"action": "error"})
		return
	}
	if err := os.WriteFile(filePath, payload, 0o600); err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"action": "error"})
		return
	}
	verify, err := os.ReadFile(filePath)
	if err != nil || string(verify) != string(payload) {
		writeJSON(w, http.StatusOK, map[string]string{"action": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"action": "done"})
}

func (d Dependencies) loadCookieCloudEncrypted(uuid string) (map[string]any, error) {
	if !cookieCloudUUIDPattern.MatchString(uuid) {
		return nil, os.ErrInvalid
	}
	filePath := filepath.Join(d.cookieCloudStorageDir(), uuid+".json")
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func (d Dependencies) cookieCloudGet(w http.ResponseWriter, r *http.Request) {
	uuid := strings.TrimSpace(chi.URLParam(r, "uuid"))
	if !cookieCloudUUIDPattern.MatchString(uuid) {
		writeError(w, http.StatusUnprocessableEntity, "无效的 CookieCloud UUID")
		return
	}
	data, err := d.loadCookieCloudEncrypted(uuid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "Item not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "读取 Cookie 数据失败")
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (d Dependencies) cookieCloudPostGet(w http.ResponseWriter, r *http.Request) {
	uuid := strings.TrimSpace(chi.URLParam(r, "uuid"))
	if !cookieCloudUUIDPattern.MatchString(uuid) {
		writeError(w, http.StatusUnprocessableEntity, "无效的 CookieCloud UUID")
		return
	}
	data, err := d.loadCookieCloudEncrypted(uuid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "Item not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "读取 Cookie 数据失败")
		return
	}
	rawBody, err := readCookieCloudRequestBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求体读取失败")
		return
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed == "" || trimmed == "null" {
		writeJSON(w, http.StatusOK, data)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	encrypted, _ := data["encrypted"].(string)
	if strings.TrimSpace(encrypted) == "" {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	plain, decErr := cookiecloud.Decrypt(encrypted, cookiecloud.CryptKey(uuid, req.Password))
	if decErr != nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	var decrypted map[string]any
	if err := json.Unmarshal(plain, &decrypted); err != nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	if _, ok := decrypted["cookie_data"]; !ok {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	writeJSON(w, http.StatusOK, decrypted)
}
