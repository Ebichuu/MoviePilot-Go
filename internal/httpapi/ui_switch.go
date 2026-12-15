package httpapi

import (
	"bytes"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/web"
)

const uiSwitchCookieName = "mp_ui"

func normalizeUIMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "legacy", "v2", "classic":
		return "legacy"
	case "next", "new", "modern":
		return "next"
	default:
		return ""
	}
}

func defaultUIMode(configured string) string {
	if m := normalizeUIMode(configured); m != "" {
		return m
	}
	return "next"
}

func sanitizeRelativeRedirect(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") {
		return "/"
	}
	if strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") {
		return "/"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	return s
}

func dirHasIndex(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "index.html"))
	return err == nil && !info.IsDir()
}

func nextUIAvailable(nextDir string) bool {
	if dirHasIndex(nextDir) {
		return true
	}
	if efs := web.EmbeddedFS(); efs != nil {
		if f, err := efs.Open("index.html"); err == nil {
			_ = f.Close()
			return true
		}
	}
	return false
}

func legacyUIAvailable(legacyDir string) bool {
	return dirHasIndex(legacyDir)
}

func resolveEffectiveUIMode(r *http.Request, defaultMode string, nextAvail, legacyAvail bool) string {
	desired := defaultUIMode(defaultMode)
	if r != nil {
		if c, err := r.Cookie(uiSwitchCookieName); err == nil {
			if m := normalizeUIMode(c.Value); m != "" {
				desired = m
			}
		}
	}
	if desired == "legacy" && !legacyAvail && nextAvail {
		return "next"
	}
	if desired == "next" && !nextAvail && legacyAvail {
		return "legacy"
	}
	return desired
}

func (d Dependencies) handleUISwitch(w http.ResponseWriter, r *http.Request) {
	mode := normalizeUIMode(r.URL.Query().Get("mode"))
	if mode == "" {
		mode = defaultUIMode(d.Config.UIDefault)
	}
	redirect := sanitizeRelativeRedirect(r.URL.Query().Get("redirect"))
	http.SetCookie(w, &http.Cookie{
		Name:     uiSwitchCookieName,
		Value:    mode,
		Path:     "/",
		MaxAge:   31536000,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")
	http.Redirect(w, r, redirect, http.StatusFound)
}

func (d Dependencies) handleSystemUI(w http.ResponseWriter, r *http.Request) {
	nextAvail := nextUIAvailable(d.Config.FrontendDir)
	legacyAvail := legacyUIAvailable(d.Config.LegacyFrontendDir)
	defMode := defaultUIMode(d.Config.UIDefault)
	curMode := resolveEffectiveUIMode(r, defMode, nextAvail, legacyAvail)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Add("Vary", "Cookie")
	writeJSON(w, http.StatusOK, map[string]any{
		"current":          curMode,
		"default":          defMode,
		"next_available":   nextAvail,
		"legacy_available": legacyAvail,
		"version":          backendVersion(),
	})
}

func setVaryCookie(w http.ResponseWriter) {
	for _, v := range w.Header().Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Cookie") {
				return
			}
		}
	}
	w.Header().Add("Vary", "Cookie")
}

const legacySwitchBanner = `<a id="mpgo-next-ui-pill" href="/ui/switch?mode=next&redirect=/" style="position:fixed;right:18px;bottom:18px;z-index:2147483647;display:inline-flex;align-items:center;gap:6px;padding:8px 14px;border-radius:999px;background:#F5C46B;color:#111215;font:600 13px/1.2 -apple-system,BlinkMacSystemFont,'PingFang SC','Microsoft YaHei',sans-serif;text-decoration:none;box-shadow:0 8px 24px rgba(0,0,0,.38);border:1px solid rgba(255,255,255,.18)">切换到新界面 →</a>`

func injectLegacySwitchBanner(raw []byte) []byte {
	if bytes.Contains(raw, []byte("mpgo-next-ui-pill")) {
		return raw
	}
	lower := bytes.ToLower(raw)
	idx := bytes.LastIndex(lower, []byte("</body>"))
	if idx < 0 {
		return append(append([]byte{}, raw...), []byte(legacySwitchBanner)...)
	}
	out := make([]byte, 0, len(raw)+len(legacySwitchBanner))
	out = append(out, raw[:idx]...)
	out = append(out, legacySwitchBanner...)
	out = append(out, raw[idx:]...)
	return out
}

func serveDirStatic(w http.ResponseWriter, r *http.Request, frontendDir string, applyLegacyRewrite bool, injectNextSwitch bool) {
	root, err := filepath.Abs(frontendDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	clean := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
	candidate := filepath.Join(root, clean)
	relative, err := filepath.Rel(root, candidate)
	if err != nil || strings.HasPrefix(relative, "..") {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		candidate = filepath.Join(root, "index.html")
		info, err = os.Stat(candidate)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	if extension := filepath.Ext(candidate); extension != "" {
		if contentType := mime.TypeByExtension(extension); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
	}
	base := filepath.Base(candidate)
	if injectNextSwitch && strings.EqualFold(base, "index.html") {
		if raw, readErr := os.ReadFile(candidate); readErr == nil {
			patched := injectLegacySwitchBanner(raw)
			w.Header().Set("Cache-Control", "no-cache")
			setVaryCookie(w)
			http.ServeContent(w, r, base, info.ModTime(), bytes.NewReader(patched))
			return
		}
	}
	if applyLegacyRewrite && strings.EqualFold(filepath.Ext(candidate), ".js") {
		if raw, readErr := os.ReadFile(candidate); readErr == nil {
			if patched, changed := rewriteFrontendWordmarkBadge(raw); changed {
				w.Header().Set("Cache-Control", "no-cache")
				http.ServeContent(w, r, base, info.ModTime(), bytes.NewReader(patched))
				return
			}
		}
	}
	if strings.Contains(base, ".") && base != "index.html" && base != "service-worker.js" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
		setVaryCookie(w)
	}
	http.ServeFile(w, r, candidate)
}

func serveEmbeddedStatic(w http.ResponseWriter, r *http.Request, efs fs.FS) {
	cleaned := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if cleaned == "" || cleaned == "." {
		cleaned = "index.html"
	}
	if strings.Contains(cleaned, "..") {
		http.NotFound(w, r)
		return
	}
	f, err := efs.Open(cleaned)
	if err == nil {
		if st, statErr := f.Stat(); statErr != nil || st.IsDir() {
			_ = f.Close()
			cleaned = "index.html"
			f, err = efs.Open(cleaned)
		}
	} else {
		cleaned = "index.html"
		f, err = efs.Open(cleaned)
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ext := path.Ext(cleaned); ext != "" {
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	base := path.Base(cleaned)
	if strings.Contains(base, ".") && base != "index.html" && base != "service-worker.js" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
		setVaryCookie(w)
	}
	_, _ = w.Write(data)
}

func dualStaticHandler(nextDir, legacyDir, defaultMode string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		nextAvail := nextUIAvailable(nextDir)
		legacyAvail := legacyUIAvailable(legacyDir)
		mode := resolveEffectiveUIMode(r, defaultMode, nextAvail, legacyAvail)
		setVaryCookie(w)
		if mode == "legacy" && legacyAvail {
			serveDirStatic(w, r, legacyDir, true, nextAvail)
			return
		}
		if dirHasIndex(nextDir) {
			serveDirStatic(w, r, nextDir, false, false)
			return
		}
		if efs := web.EmbeddedFS(); efs != nil {
			serveEmbeddedStatic(w, r, efs)
			return
		}
		if legacyAvail {
			serveDirStatic(w, r, legacyDir, true, nextAvail)
			return
		}
		if strings.TrimSpace(nextDir) != "" {
			serveDirStatic(w, r, nextDir, true, false)
			return
		}
		http.NotFound(w, r)
	})
}

func dualNotFoundHandler(nextDir, legacyDir, defaultMode string) http.Handler {
	static := dualStaticHandler(nextDir, legacyDir, defaultMode)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			writeError(w, http.StatusNotFound, "接口不存在")
			return
		}
		static.ServeHTTP(w, r)
	})
}
