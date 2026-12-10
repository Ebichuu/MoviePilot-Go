package httpapi

import (
	"bufio"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

type contextKey string

const (
	claimsContextKey    contextKey = "claims"
	requestIDContextKey contextKey = "request_id"
)

type metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inflight prometheus.Gauge
}

type UserLookup interface {
	UserByID(context.Context, int64) (auth.User, error)
}

func newMetrics(registerer prometheus.Registerer) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "moviepilot_http_requests_total", Help: "HTTP 请求总数。"}, []string{"method", "route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "moviepilot_http_request_duration_seconds", Help: "HTTP 请求耗时。"}, []string{"method", "route"}),
		inflight: prometheus.NewGauge(prometheus.GaugeOpts{Name: "moviepilot_http_inflight_requests", Help: "当前处理中的 HTTP 请求数。"}),
	}
	registerer.MustRegister(m.requests, m.duration, m.inflight)
	return m
}

func requestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" || len(requestID) > 128 {
			requestID = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", requestID)
		ctx := context.WithValue(r.Context(), requestIDContextKey, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func recoverer(logger *slog.Logger, publishEvent func(eventType, username string, payload map[string]any)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if recovered := recover(); recovered != nil {
					reqID := requestID(r.Context())
					if logger != nil {
						logger.Error("HTTP 处理发生 panic", "request_id", reqID, "error", fmt.Sprint(recovered))
					}
					if publishEvent != nil {
						publishEvent("system.error", "", map[string]any{
							"type":       "http_panic",
							"request_id": reqID,
							"path":       r.URL.Path,
							"method":     r.Method,
							"error":      fmt.Sprint(recovered),
						})
					}
					writeError(w, http.StatusInternalServerError, "服务器内部错误")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

func limitBody(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
				r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			}
			next.ServeHTTP(w, r)
		})
	}
}

func observe(m *metrics) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			m.inflight.Inc()
			defer m.inflight.Dec()
			writer := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(writer, r)
			route := chi.RouteContext(r.Context()).RoutePattern()
			if route == "" {
				route = "unmatched"
			}
			m.requests.WithLabelValues(r.Method, route, strconv.Itoa(writer.status)).Inc()
			m.duration.WithLabelValues(r.Method, route).Observe(time.Since(started).Seconds())
		})
	}
}

// effectiveAPIToken 优先读取系统环境设置中的实时 API_TOKEN（支持 /system/env 热更新与清空），
// 未装配 EnvironmentSettings 或快照未包含该键时回退到启动期 Config.APIToken。
func (d Dependencies) effectiveAPIToken() string {
	if d.EnvironmentSettings != nil {
		snap := d.EnvironmentSettings.Snapshot()
		if raw, exists := snap["API_TOKEN"]; exists {
			if raw == nil {
				return ""
			}
			if s, ok := raw.(string); ok {
				return strings.TrimSpace(s)
			}
			return strings.TrimSpace(fmt.Sprint(raw))
		}
	}
	return strings.TrimSpace(d.Config.APIToken)
}

// extractRequestAPIToken 按 V2 外部集成惯例提取请求中的 API_TOKEN：
// 支持 `?token=`、`?apikey=`、`?api_key=`、`X-API-KEY` 请求头以及 `Authorization: [Bearer ]<token>`。
func extractRequestAPIToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if r.URL != nil {
		q := r.URL.Query()
		for _, key := range []string{"token", "apikey", "api_key"} {
			if val := strings.TrimSpace(q.Get(key)); val != "" {
				return val
			}
		}
	}
	if headerKey := strings.TrimSpace(r.Header.Get("X-API-KEY")); headerKey != "" {
		return headerKey
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHeader != "" {
		parts := strings.Fields(authHeader)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
		return authHeader
	}
	return ""
}

// extractExplicitAPIKey 仅提取显式 API Key（`X-API-KEY` 请求头或 `?apikey=` / `?api_key=` 查询参数），
// 供常规 `/api/v1/*` 与 `/api/v2/*` 鉴权路由按 V2 `verify_apikey` 语义校验（失败返回 401）。
func extractExplicitAPIKey(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	if raw := r.Header.Get("X-API-KEY"); raw != "" || len(r.Header.Values("X-API-KEY")) > 0 {
		return strings.TrimSpace(raw), true
	}
	if r.URL != nil {
		q := r.URL.Query()
		if q.Has("apikey") {
			return strings.TrimSpace(q.Get("apikey")), true
		}
		if q.Has("api_key") {
			return strings.TrimSpace(q.Get("api_key")), true
		}
	}
	return "", false
}

func (d Dependencies) matchesAPIToken(provided string) bool {
	expected := d.effectiveAPIToken()
	provided = strings.TrimSpace(provided)
	return expected != "" && provided != "" &&
		subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (d Dependencies) resolveAPITokenClaims(ctx context.Context) auth.Claims {
	superuser := strings.TrimSpace(d.Config.BootstrapUsername)
	if d.EnvironmentSettings != nil {
		if raw, ok := d.EnvironmentSettings.Snapshot()["SUPERUSER"].(string); ok && strings.TrimSpace(raw) != "" {
			superuser = strings.TrimSpace(raw)
		}
	}
	if superuser == "" {
		superuser = "admin"
	}
	if d.Store != nil {
		if u, err := d.Store.UserByName(ctx, superuser); err == nil && u.ID > 0 {
			return auth.Claims{
				Username:         u.Username,
				SuperUser:        true,
				RegisteredClaims: jwt.RegisteredClaims{Subject: strconv.FormatInt(u.ID, 10)},
			}
		}
		if users, err := d.Store.ListUsers(ctx); err == nil {
			for _, u := range users {
				if u.SuperUser && u.ID > 0 {
					return auth.Claims{
						Username:         u.Username,
						SuperUser:        true,
						RegisteredClaims: jwt.RegisteredClaims{Subject: strconv.FormatInt(u.ID, 10)},
					}
				}
			}
		}
	}
	if d.Users != nil {
		if u, err := d.Users.UserByID(ctx, 1); err == nil && u.ID > 0 {
			return auth.Claims{
				Username:         u.Username,
				SuperUser:        true,
				RegisteredClaims: jwt.RegisteredClaims{Subject: strconv.FormatInt(u.ID, 10)},
			}
		}
	}
	return auth.Claims{
		Username:         superuser,
		SuperUser:        true,
		RegisteredClaims: jwt.RegisteredClaims{Subject: "1"},
	}
}

func (d Dependencies) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		parts := strings.Fields(header)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if d.matchesAPIToken(parts[1]) {
				claims := d.resolveAPITokenClaims(r.Context())
				ctx := context.WithValue(r.Context(), claimsContextKey, claims)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if d.Auth == nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			claims, err := d.Auth.VerifyAccessToken(parts[1])
			if err != nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			// 对齐 V2 `verify_token`（app/core/security.py:254-281）：
			// 仅校验 JWT 签名/用途并刷新资源 Cookie，不查用户表；
			// 用户存在性与激活态检查按 V2 依赖层级下沉到 requireActiveUser / requireManage / requireAdmin。
			refreshResourceCookie(d.Auth, w, r, claims)
			ctx := context.WithValue(r.Context(), claimsContextKey, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if apiKey, hasAPIKey := extractExplicitAPIKey(r); hasAPIKey {
			if d.matchesAPIToken(apiKey) {
				claims := d.resolveAPITokenClaims(r.Context())
				ctx := context.WithValue(r.Context(), claimsContextKey, claims)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			writeError(w, http.StatusUnauthorized, "apikey 校验不通过")
			return
		}
		if r.URL != nil && r.URL.Query().Has("token") {
			queryToken := strings.TrimSpace(r.URL.Query().Get("token"))
			if d.matchesAPIToken(queryToken) {
				claims := d.resolveAPITokenClaims(r.Context())
				ctx := context.WithValue(r.Context(), claimsContextKey, claims)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			writeError(w, http.StatusUnauthorized, "token 校验不通过")
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "Not authenticated")
	})
}

// resourceCookieName 是资源令牌 Cookie 名，V2 取 `settings.PROJECT_NAME`（默认 MoviePilot）。
const resourceCookieName = "MoviePilot"

// resourceTokenLifetime 对齐 V2 `RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS = 60 * 30`。
const resourceTokenLifetime = 30 * time.Minute

// refreshResourceCookie 复刻 V2 `set_or_refresh_resource_token_cookie`：
// 每个带 Bearer 的鉴权请求都检查一次 Cookie，缺失 / 剩余不足 1/3 / 身份不符就重签。
//
// 为什么必须刷新：`<img src>`、`<video src>` 这类请求只会带 Cookie、不会带 Authorization，
// 海报、演员头像、流媒体都走它们。只在登录时发一次 30 分钟令牌的话，用户在页面上逛半小时后
// 图片会整片 403（豆瓣图片必须过 `/system/img`，没有直连兜底）。
func refreshResourceCookie(service *auth.Service, w http.ResponseWriter, r *http.Request, claims auth.Claims) {
	if cookie, err := r.Cookie(resourceCookieName); err == nil && cookie.Value != "" {
		existing, verifyErr := service.VerifyResourceToken(cookie.Value)
		if verifyErr == nil &&
			existing.Subject == claims.Subject && existing.Username == claims.Username &&
			existing.ExpiresAt != nil && time.Until(existing.ExpiresAt.Time) > resourceTokenLifetime/3 {
			return
		}
	}
	token, issueErr := service.ResourceTokenFromClaims(claims, resourceTokenLifetime)
	if issueErr != nil {
		// Cookie 只服务于图片/流媒体鉴权，签发失败不该让主请求失败。
		return
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: resourceCookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

// authenticateResource 对齐 V2 `verify_resource_token`：
// 优先校验浏览器 `<img src>` / `<a href>` / `EventSource` 自动携带的 `MoviePilot` 资源 Cookie，
// 同时兼容 `Authorization: Bearer <jwt>`、`?token=<resource_or_access_jwt>` 以及合法 `API_TOKEN`。
func (d Dependencies) authenticateResource(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(resourceCookieName); err == nil && cookie.Value != "" {
			if d.Auth == nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			claims, verifyErr := d.Auth.VerifyResourceToken(cookie.Value)
			if verifyErr != nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			ctx := context.WithValue(r.Context(), claimsContextKey, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if d.matchesAPIToken(extractRequestAPIToken(r)) {
			claims := d.resolveAPITokenClaims(r.Context())
			ctx := context.WithValue(r.Context(), claimsContextKey, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		parts := strings.Fields(header)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if d.Auth == nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			claims, verifyErr := d.Auth.VerifyAccessToken(parts[1])
			if verifyErr != nil {
				claims, verifyErr = d.Auth.VerifyResourceToken(parts[1])
			}
			if verifyErr != nil {
				writeError(w, http.StatusForbidden, "token校验不通过")
				return
			}
			ctx := context.WithValue(r.Context(), claimsContextKey, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if queryToken := strings.TrimSpace(r.URL.Query().Get("token")); queryToken != "" {
			if d.Auth != nil {
				claims, verifyErr := d.Auth.VerifyResourceToken(queryToken)
				if verifyErr != nil {
					claims, verifyErr = d.Auth.VerifyAccessToken(queryToken)
				}
				if verifyErr == nil {
					ctx := context.WithValue(r.Context(), claimsContextKey, claims)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}
			writeError(w, http.StatusForbidden, "token校验不通过")
			return
		}
		if _, hasAPIKey := extractExplicitAPIKey(r); hasAPIKey {
			writeError(w, http.StatusForbidden, "API_TOKEN 校验失败")
			return
		}
		writeError(w, http.StatusForbidden, "resource token not found")
	})
}

// authenticateLoggingSuperuser 对齐 V2 `_verify_log_resource_superuser`：
// 同时支持 Authorization Bearer（axios 纯文本模式）与资源 Cookie / ?token=（浏览器 EventSource），
// 且强制校验超级管理员身份。
func (d Dependencies) authenticateLoggingSuperuser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.Auth == nil {
			writeError(w, http.StatusForbidden, "resource token not found")
			return
		}
		var (
			claims auth.Claims
			err    error
		)
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		parts := strings.Fields(header)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			claims, err = d.Auth.VerifyAccessToken(parts[1])
		} else if cookie, cookieErr := r.Cookie(resourceCookieName); cookieErr == nil && cookie.Value != "" {
			claims, err = d.Auth.VerifyResourceToken(cookie.Value)
		} else if queryToken := strings.TrimSpace(r.URL.Query().Get("token")); queryToken != "" {
			claims, err = d.Auth.VerifyResourceToken(queryToken)
			if err != nil {
				claims, err = d.Auth.VerifyAccessToken(queryToken)
			}
		} else {
			writeError(w, http.StatusForbidden, "resource token not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusForbidden, "token校验不通过")
			return
		}
		rWithClaims := r.WithContext(context.WithValue(r.Context(), claimsContextKey, claims))
		if d.Users != nil {
			user, ok := d.authorizedUser(rWithClaims)
			if !ok || !user.SuperUser {
				writeError(w, http.StatusForbidden, "用户权限不足")
				return
			}
		} else if !claims.SuperUser {
			writeError(w, http.StatusForbidden, "用户权限不足")
			return
		}
		next.ServeHTTP(w, rWithClaims)
	})
}

// requireAPIToken 复刻 V2 `verify_apitoken`：支持 `?token=`、`?apikey=`、`X-API-KEY` 请求头与 `Authorization` 头。
// 没有配置 API_TOKEN 时一律拒绝——V2 用空串比较同样匹配不到任何令牌，失败返回 401 "token 校验不通过"。
func (d Dependencies) requireAPIToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.matchesAPIToken(extractRequestAPIToken(r)) {
			writeError(w, http.StatusUnauthorized, "token 校验不通过")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireSeerrAPIToken 对齐 V2 `POST /api/v1/subscribe/seerr`：
// 仅接受合法 API_TOKEN（支持 Authorization / X-API-KEY / ?token= / ?apikey=），
// 拒绝未认证调用及普通/管理用户 Bearer JWT，失败时按 V2 返回 HTTP 400 "授权失败"。
func (d Dependencies) requireSeerrAPIToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.matchesAPIToken(extractRequestAPIToken(r)) {
			writeError(w, http.StatusBadRequest, "授权失败")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authenticatePluginStaticFile 对齐 V2 `_verify_plugin_static_file_access`：
// 插件静态资源需通过资源令牌校验（Cookie / Bearer / API_TOKEN），避免匿名读取插件文件。
func (d Dependencies) authenticatePluginStaticFile(next http.Handler) http.Handler {
	return d.authenticateResource(next)
}

// requireAPITokenOrBearer 同时接受外部媒体服务器常用的 `?token=` / `?apikey=` / `X-API-KEY`
// 与已登录用户的 `Authorization: Bearer <jwt>`。
func (d Dependencies) requireAPITokenOrBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.matchesAPIToken(extractRequestAPIToken(r)) {
			next.ServeHTTP(w, r)
			return
		}
		if d.Auth != nil {
			header := strings.TrimSpace(r.Header.Get("Authorization"))
			parts := strings.Fields(header)
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
				if claims, err := d.Auth.VerifyAccessToken(parts[1]); err == nil {
					ctx := context.WithValue(r.Context(), claimsContextKey, claims)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}
		}
		writeError(w, http.StatusForbidden, "API_TOKEN 校验失败")
	})
}

// isUserNotFoundError 严格区分「用户确实不存在」与「数据库临时故障」，
// 避免数据库查询报错被误判为 403 用户不存在而把正常用户踢回登录页。
func isUserNotFoundError(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, os.ErrNotExist)
}

// resolveCurrentUser 对齐 V2 `get_current_user`（checkActive=false）与 `get_current_active_user`（checkActive=true）：
//   - 用户不存在 -> HTTP 403 "用户不存在"
//   - 数据库/存储查询异常 -> HTTP 500（不踢出登录）
//   - checkActive=true 且 is_active=false -> HTTP 403 "用户未激活"
func (d Dependencies) resolveCurrentUser(w http.ResponseWriter, r *http.Request, checkActive bool) (auth.User, bool) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "Not authenticated")
		return auth.User{}, false
	}
	lookup := d.userLookup()
	if lookup == nil {
		id, _ := strconv.ParseInt(claims.Subject, 10, 64)
		return auth.User{
			ID:        id,
			Username:  claims.Username,
			SuperUser: claims.SuperUser,
		}, true
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusForbidden, "用户不存在")
		return auth.User{}, false
	}
	user, err := lookup.UserByID(r.Context(), id)
	if err != nil {
		if isUserNotFoundError(err) {
			writeError(w, http.StatusForbidden, "用户不存在")
			return auth.User{}, false
		}
		if d.Logger != nil {
			d.Logger.Error("查询当前用户失败", "user_id", id, "error", err)
		}
		writeError(w, http.StatusInternalServerError, "查询当前用户失败")
		return auth.User{}, false
	}
	if checkActive {
		meta, metaErr := d.loadUserProfileMetaChecked(r.Context(), user.ID)
		if metaErr != nil {
			if d.Logger != nil {
				d.Logger.Error("读取用户激活状态失败", "user_id", user.ID, "error", metaErr)
			}
			writeError(w, http.StatusInternalServerError, "读取用户状态失败")
			return auth.User{}, false
		}
		if meta.IsActive != nil && !*meta.IsActive {
			writeError(w, http.StatusForbidden, "用户未激活")
			return auth.User{}, false
		}
	}
	return user, true
}

// requireActiveUser 对齐 V2 `get_current_active_user`（app/db/user_oper.py:39-58）。
func (d Dependencies) requireActiveUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := d.resolveCurrentUser(w, r, true); !ok {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdmin 对齐 V2 `get_current_active_superuser`（app/db/user_oper.py:91-115）：
// 依赖 get_current_user（不存在 -> 403；数据库故障 -> 500），再校验 is_superuser（非超管 -> 400 "用户权限不足"）。
func (d Dependencies) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := d.resolveCurrentUser(w, r, false)
		if !ok {
			return
		}
		if !user.SuperUser {
			writeError(w, http.StatusBadRequest, "用户权限不足")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireManage 对齐 V2 `get_current_active_manage_user`（app/db/user_oper.py:73-89）：
// 依赖 get_current_active_user（不存在/未激活 -> 403；数据库故障 -> 500），再校验超管或 manage 权限（不足 -> 400）。
func (d Dependencies) requireManage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := d.resolveCurrentUser(w, r, true)
		if !ok {
			return
		}
		if user.SuperUser {
			next.ServeHTTP(w, r)
			return
		}
		manage, _ := user.Permissions["manage"].(bool)
		if !manage {
			writeError(w, http.StatusBadRequest, "用户权限不足")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) userLookup() UserLookup {
	if d.Users != nil {
		return d.Users
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

func (d Dependencies) authorizedUser(r *http.Request) (auth.User, bool) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		return auth.User{}, false
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return auth.User{}, false
	}
	lookup := d.userLookup()
	if lookup == nil {
		return auth.User{}, false
	}
	user, err := lookup.UserByID(r.Context(), id)
	if err != nil {
		return auth.User{}, false
	}
	return user, true
}

func claimsFromContext(ctx context.Context) (auth.Claims, bool) {
	claims, ok := ctx.Value(claimsContextKey).(auth.Claims)
	return claims, ok
}

func requestID(ctx context.Context) string {
	value, _ := ctx.Value(requestIDContextKey).(string)
	return value
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errorsUnsupported("hijacking")
	}
	return hijacker.Hijack()
}

func errorsUnsupported(feature string) error {
	return fmt.Errorf("response writer 不支持 %s", feature)
}
