package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"runtime"
	rtmetrics "runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
)

type metricsSample struct {
	Time       string  `json:"time"`
	CPUPercent float64 `json:"cpu_percent"`
	MemMB      float64 `json:"mem_mb"`
	MemPercent float64 `json:"mem_percent"`
	DownBps    int64   `json:"down_bps"`
	UpBps      int64   `json:"up_bps"`
}

var (
	metricsHistMu  sync.Mutex
	metricsHistory = make([]metricsSample, 0, 30)

	cpuSampleMu      sync.Mutex
	prevProcTotal    uint64
	prevProcIdle     uint64
	hasPrevProcCPU   bool
	prevGoCPUSeconds float64
	prevGoCPUTime    time.Time
	hasPrevGoCPU     bool

	pluginStateMu    sync.RWMutex
	pluginDisabled   = map[string]bool{}
	pluginLogEntries = map[string][]string{}

	workflowRunsMu   sync.RWMutex
	workflowRunCache = map[int64][]map[string]any{}
)

func readLinuxProcStatCPU() (total, idle uint64, ok bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	firstLine, _, _ := strings.Cut(string(raw), "\n")
	fields := strings.Fields(firstLine)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var sum uint64
	var idleVal uint64
	for i := 1; i < len(fields); i++ {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			continue
		}
		sum += v
		if i == 4 || i == 5 { // idle + iowait
			idleVal += v
		}
	}
	if sum == 0 {
		return 0, 0, false
	}
	return sum, idleVal, true
}

func readGoRuntimeCPUSeconds() (float64, bool) {
	samples := []rtmetrics.Sample{{Name: "/cpu/classes/total:cpu-seconds"}}
	rtmetrics.Read(samples)
	if samples[0].Value.Kind() == rtmetrics.KindFloat64 {
		return samples[0].Value.Float64(), true
	}
	return 0, false
}

// sampleRealCPUPercent 优先通过 Linux `/proc/stat` 差分计算真实系统 CPU 利用率；
// 在非 Linux 或无 `/proc/stat` 环境回退至 Go `runtime/metrics` 进程 CPU 时间差分。
func sampleRealCPUPercent() float64 {
	cpuSampleMu.Lock()
	defer cpuSampleMu.Unlock()

	if runtime.GOOS == "linux" {
		if total, idle, ok := readLinuxProcStatCPU(); ok {
			if !hasPrevProcCPU {
				prevProcTotal = total
				prevProcIdle = idle
				hasPrevProcCPU = true
				time.Sleep(100 * time.Millisecond)
				if total2, idle2, ok2 := readLinuxProcStatCPU(); ok2 && total2 > total {
					dt := float64(total2 - total)
					di := float64(idle2 - idle)
					prevProcTotal = total2
					prevProcIdle = idle2
					pct := (dt - di) / dt * 100.0
					return clampCPUPercent(pct)
				}
				return 0
			}
			if total > prevProcTotal {
				dt := float64(total - prevProcTotal)
				di := float64(0)
				if idle >= prevProcIdle {
					di = float64(idle - prevProcIdle)
				}
				prevProcTotal = total
				prevProcIdle = idle
				return clampCPUPercent((dt - di) / dt * 100.0)
			}
		}
	}

	if curSec, ok := readGoRuntimeCPUSeconds(); ok {
		now := time.Now()
		if !hasPrevGoCPU {
			prevGoCPUSeconds = curSec
			prevGoCPUTime = now
			hasPrevGoCPU = true
			return 0
		}
		wall := now.Sub(prevGoCPUTime).Seconds()
		deltaCPU := curSec - prevGoCPUSeconds
		prevGoCPUSeconds = curSec
		prevGoCPUTime = now
		if wall > 0 && deltaCPU >= 0 {
			cores := float64(max(1, runtime.NumCPU()))
			return clampCPUPercent((deltaCPU / (wall * cores)) * 100.0)
		}
	}
	return 0
}

func clampCPUPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

// dashboardMetricsHistory 对应 `GET /api/v1/dashboard/metrics/history`：
// 返回最近 30 个真实资源采样点、CPU 核心数、协程数与运行时长，供系统页原生 SVG 折线图渲染。
func (d Dependencies) dashboardMetricsHistory(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	memMB := float64(ms.Alloc) / (1024 * 1024)
	memPct := 0.0
	if ms.Sys > 0 {
		memPct = float64(ms.Alloc) * 100.0 / float64(ms.Sys)
	}
	var downBps, upBps int64
	if d.DownloadTasks != nil {
		if tasks, err := d.DownloadTasks.ListDownloading(r.Context(), ""); err == nil {
			for _, t := range tasks {
				downBps += t.Task.DownSpeedBytes
				upBps += t.Task.UpSpeedBytes
			}
		}
	}

	sample := metricsSample{
		Time:       time.Now().Format("15:04:05"),
		CPUPercent: sampleRealCPUPercent(),
		MemMB:      float64(int(memMB*10)) / 10,
		MemPercent: float64(int(memPct*10)) / 10,
		DownBps:    downBps,
		UpBps:      upBps,
	}

	metricsHistMu.Lock()
	metricsHistory = append(metricsHistory, sample)
	if len(metricsHistory) > 30 {
		metricsHistory = metricsHistory[len(metricsHistory)-30:]
	}
	points := append([]metricsSample(nil), metricsHistory...)
	metricsHistMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"cpu_cores":      runtime.NumCPU(),
		"goroutines":     runtime.NumGoroutine(),
		"uptime_seconds": int64(time.Since(processStartedAt).Seconds()),
		"points":         points,
	})
}

// setPluginState 对应 `POST /api/v1/plugin/{plugin_id}/state`：仅启用或停用内置插件，不卸载配置。
func (d Dependencies) setPluginState(w http.ResponseWriter, r *http.Request) {
	pluginID := strings.TrimSpace(chi.URLParam(r, "plugin_id"))
	if pluginID == "" {
		writeError(w, http.StatusBadRequest, "缺少插件 ID")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}

	if d.Plugins != nil {
		resolved := resolvedPluginID(d.Plugins, r)
		var stateErr error
		if req.Enabled {
			stateErr = d.Plugins.Enable(r.Context(), resolved)
		} else {
			stateErr = d.Plugins.Disable(r.Context(), resolved)
		}
		if stateErr != nil {
			pluginFailure(w, stateErr)
			return
		}
	}

	pluginStateMu.Lock()
	pluginDisabled[pluginID] = !req.Enabled
	actionText := "启用"
	if !req.Enabled {
		actionText = "停用"
	}
	pluginLogEntries[pluginID] = append(pluginLogEntries[pluginID], fmt.Sprintf("%s [INFO] 插件状态已切换为：%s", time.Now().Format("2006-01-02 15:04:05"), actionText))
	if len(pluginLogEntries[pluginID]) > 100 {
		pluginLogEntries[pluginID] = pluginLogEntries[pluginID][len(pluginLogEntries[pluginID])-100:]
	}
	pluginStateMu.Unlock()

	if d.Store != nil {
		_ = d.Store.SetSetting(r.Context(), "PluginState:"+pluginID, map[string]any{
			"enabled":    req.Enabled,
			"updated_at": time.Now().Format(time.RFC3339),
		}, false)
	}

	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: fmt.Sprintf("插件已%s", actionText),
		Data: map[string]any{
			"id":      pluginID,
			"enabled": req.Enabled,
		},
	})
}

// listPluginLogs 对应 `GET /api/v1/plugin/{plugin_id}/logs`：返回单个内置插件的运行日志与操作记录。
func (d Dependencies) listPluginLogs(w http.ResponseWriter, r *http.Request) {
	pluginID := strings.TrimSpace(chi.URLParam(r, "plugin_id"))
	if pluginID == "" {
		writeError(w, http.StatusBadRequest, "缺少插件 ID")
		return
	}
	lines := make([]string, 0)
	pluginStateMu.RLock()
	lines = append(lines, pluginLogEntries[pluginID]...)
	pluginStateMu.RUnlock()

	if d.LogBuffer != nil {
		lowerID := strings.ToLower(pluginID)
		for _, l := range d.LogBuffer.Tail(300) {
			if strings.Contains(strings.ToLower(l), lowerID) {
				lines = append(lines, l)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id": pluginID,
		"logs":      lines,
	})
}

// listWorkflowRuns 对应 `GET /api/v1/workflow/{workflow_id}/runs`：
// 查询工作流历次运行的步骤明细、耗时与结果（包含「已完成 · 通知未送达」非致命提示态）。
func (d Dependencies) listWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	wfID, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "workflow_id")), 10, 64)
	if err != nil || wfID <= 0 {
		writeError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}

	runs := make([]map[string]any, 0)
	if d.DB != nil && d.DB.Pool != nil {
		rows, qErr := d.DB.Pool.Query(r.Context(), `
			SELECT id, trigger_source, status, status_label, started_at, duration_ms, error_message, steps
			FROM workflow_runs
			WHERE workflow_id = $1
			ORDER BY started_at DESC, id DESC
			LIMIT 50`, wfID)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var id, dur int64
				var trig, st, label, errMsg string
				var startedAt time.Time
				var rawSteps []byte
				if scanErr := rows.Scan(&id, &trig, &st, &label, &startedAt, &dur, &errMsg, &rawSteps); scanErr != nil {
					continue
				}
				var steps []map[string]any
				_ = json.Unmarshal(rawSteps, &steps)
				if steps == nil {
					steps = []map[string]any{}
				}
				runs = append(runs, map[string]any{
					"id":           id,
					"trigger":      trig,
					"status":       st,
					"status_label": label,
					"started_at":   startedAt.Format("2006-01-02 15:04:05"),
					"duration_ms":  dur,
					"error":        errMsg,
					"steps":        steps,
				})
			}
		}
	}

	if len(runs) == 0 {
		workflowRunsMu.RLock()
		runs = append(runs, workflowRunCache[wfID]...)
		workflowRunsMu.RUnlock()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"workflow_id": wfID,
		"runs":        runs,
	})
}

// recordWorkflowRun 在工作流执行完成后持久化运行历史（通知失败记为「已完成 · 通知未送达」而非失败）。
func (d Dependencies) recordWorkflowRun(ctx context.Context, wfID int64, trigger string, success bool, errMsg string, startedAt time.Time, durationMS int64) {
	status := "success"
	label := "已完成"
	if !success {
		lower := strings.ToLower(errMsg)
		if strings.Contains(lower, "telegram") || strings.Contains(errMsg, "通知") {
			status = "warn"
			label = "已完成 · 通知未送达"
		} else {
			status = "failed"
			label = "执行失败"
		}
	}
	steps := []map[string]any{
		{
			"id":          "run",
			"name":        "执行工作流动作",
			"status":      status,
			"duration_ms": durationMS,
			"error":       strings.TrimSpace(errMsg),
		},
	}
	stepsJSON, _ := json.Marshal(steps)
	if d.DB != nil && d.DB.Pool != nil {
		_, _ = d.DB.Pool.Exec(ctx, `
			INSERT INTO workflow_runs (workflow_id, trigger_source, status, status_label, started_at, duration_ms, error_message, steps)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)`,
			wfID, trigger, status, label, startedAt, durationMS, strings.TrimSpace(errMsg), stepsJSON)
	}
	workflowRunsMu.Lock()
	entry := map[string]any{
		"id":           startedAt.UnixNano(),
		"trigger":      trigger,
		"status":       status,
		"status_label": label,
		"started_at":   startedAt.Format("2006-01-02 15:04:05"),
		"duration_ms":  durationMS,
		"error":        strings.TrimSpace(errMsg),
		"steps":        steps,
	}
	list := append([]map[string]any{entry}, workflowRunCache[wfID]...)
	if len(list) > 50 {
		list = list[:50]
	}
	workflowRunCache[wfID] = list
	workflowRunsMu.Unlock()
}

// updateCurrentUserProfile 对应 `PUT /api/v1/user/me`：允许任意已激活用户修改自己的昵称与邮箱。
func (d Dependencies) updateCurrentUserProfile(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok || strings.TrimSpace(claims.Username) == "" {
		writeError(w, http.StatusUnauthorized, "未登录")
		return
	}
	var req struct {
		Nickname string `json:"nickname"`
		Email    string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	nickname := strings.TrimSpace(req.Nickname)
	email := strings.TrimSpace(req.Email)
	if len(nickname) > 64 {
		writeError(w, http.StatusBadRequest, "昵称长度不能超过 64 个字符")
		return
	}

	if userID, err := strconv.ParseInt(strings.TrimSpace(claims.Subject), 10, 64); err == nil && userID > 0 {
		meta := d.loadUserProfileMeta(r.Context(), userID)
		meta.Nickname = nickname
		meta.Email = email
		if meta.Settings == nil {
			meta.Settings = map[string]any{}
		}
		meta.Settings["nickname"] = nickname
		d.saveUserProfileMeta(r.Context(), userID, meta)
	} else {
		profileKey := "user_profile:" + strings.ToLower(claims.Username)
		profileVal := map[string]any{
			"nickname": nickname,
			"email":    email,
		}
		if d.UserConfigs != nil {
			_ = d.UserConfigs.SetSetting(r.Context(), profileKey, profileVal, false)
		} else if d.Store != nil {
			_ = d.Store.SetSetting(r.Context(), profileKey, profileVal, false)
		}
	}

	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "个人资料已更新",
		Data: map[string]any{
			"username": claims.Username,
			"nickname": nickname,
			"email":    email,
		},
	})
}

// changeCurrentUserPassword 对应 `POST /api/v1/user/me/password`：
// 普通用户和管理员均可验证当前密码后自助修改自己的登录密码。
func (d Dependencies) changeCurrentUserPassword(w http.ResponseWriter, r *http.Request) {
	claims, ok := claimsFromContext(r.Context())
	if !ok || strings.TrimSpace(claims.Username) == "" {
		writeError(w, http.StatusUnauthorized, "未登录")
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	if !validUserPassword(req.NewPassword) {
		writeError(w, http.StatusBadRequest, "新密码长度至少为 6 个字符且不能包含空白")
		return
	}
	if d.Auth == nil || d.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "用户认证服务未就绪")
		return
	}
	user, err := d.Auth.Authenticate(r.Context(), claims.Username, req.CurrentPassword)
	if err != nil {
		writeError(w, http.StatusBadRequest, "当前密码不正确")
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := d.Store.UpdateUser(r.Context(), user.ID, user.Username, hash, user.SuperUser, user.Permissions); err != nil {
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "密码修改成功",
	})
}
