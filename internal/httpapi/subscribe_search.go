package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const manualSubscribeSearchTimeout = 5 * time.Minute

// subscribeSearchByID 对应 V2 `GET /subscribe/search/{subscribe_id}`：
// 生产环境异步触发订阅精准搜索与下载提交并返回 `{success: true}`（对齐 V2 `subscribe.py` 与前端按钮）；
// 未装配调度/订阅搜索器时降级为直接搜索候选资源以兼容最小单测。
func (d Dependencies) subscribeSearchByID(w http.ResponseWriter, r *http.Request) {
	if d.Store == nil {
		if d.SearchSubscriptionByID != nil || d.Scheduler != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "订阅不存在"})
			return
		}
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	claims, _ := claimsFromContext(r.Context())
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "subscribe_id")), 10, 64)
	if err != nil || id <= 0 {
		if d.SearchSubscriptionByID != nil || d.Scheduler != nil {
			writeJSON(w, http.StatusOK, Response{Success: false, Message: "订阅不存在"})
			return
		}
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, listErr := d.Store.ListSubscriptions(r.Context(), claims.Username, claims.SuperUser)
	if listErr != nil {
		writeError(w, http.StatusInternalServerError, "查询订阅失败")
		return
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if d.SearchSubscriptionByID != nil {
			owner := item.Username
			if owner == "" {
				owner = claims.Username
			}
			searchFn := d.SearchSubscriptionByID
			logger := d.Logger
			go func(username string, subID int64) {
				ctx, cancel := context.WithTimeout(context.Background(), manualSubscribeSearchTimeout)
				defer cancel()
				if runErr := searchFn(ctx, username, subID); runErr != nil && logger != nil {
					logger.Warn("手动触发订阅搜索执行失败", "subscription_id", subID, "error", runErr)
				}
			}(owner, item.ID)
			writeJSON(w, http.StatusOK, Response{Success: true, Message: "已提交订阅搜索任务"})
			return
		}
		if d.Scheduler != nil {
			if _, runErr := d.Scheduler.RunScheduler(r.Context(), "subscribe_search"); runErr != nil {
				writeJSON(w, http.StatusOK, Response{Success: false, Message: "提交订阅搜索失败：" + runErr.Error()})
				return
			}
			writeJSON(w, http.StatusOK, Response{Success: true, Message: "已提交订阅搜索任务"})
			return
		}
		if strings.TrimSpace(item.Name) == "" {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		d.searchJSON(w, r, item.Name)
		return
	}
	if d.SearchSubscriptionByID != nil || d.Scheduler != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "订阅不存在"})
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}
