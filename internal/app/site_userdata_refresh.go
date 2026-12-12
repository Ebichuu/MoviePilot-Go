package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/siteflow"
)

type siteUserDataService interface {
	UserData(ctx context.Context, siteID int) (sitesvc.UserDataResult, error)
}

// SiteUserDataRefreshStore 是站点用户数据批量刷新依赖的持久化契约。
type SiteUserDataRefreshStore interface {
	ListSites(context.Context) ([]database.Site, error)
	RuntimeSiteByID(context.Context, int) (database.Site, error)
	SaveSiteUserData(context.Context, string, string, database.SiteUserData) error
}

// SiteUserDataRefresher 对外暴露后台站点用户数据刷新器。
type SiteUserDataRefresher = siteUserDataRefresher

// NewSiteUserDataRefresher 构造后台站点用户数据刷新器。
func NewSiteUserDataRefresher(
	store SiteUserDataRefreshStore,
	siteSvc siteUserDataService,
	effects *siteflow.Service,
	bus *events.Bus,
	fetchMessages bool,
	logger *slog.Logger,
) *SiteUserDataRefresher {
	return &siteUserDataRefresher{
		store:         store,
		siteSvc:       siteSvc,
		effects:       effects,
		bus:           bus,
		fetchMessages: fetchMessages,
		logger:        logger,
	}
}

type siteUserDataRefresher struct {
	store         SiteUserDataRefreshStore
	siteSvc       siteUserDataService
	effects       *siteflow.Service
	bus           *events.Bus
	fetchMessages bool
	logger        *slog.Logger
	refreshTotal  atomic.Int64
	refreshDone   atomic.Int64
}

func (r *siteUserDataRefresher) ListSitesForRefresh(ctx context.Context) ([]siteflow.BatchSite, error) {
	sites, err := r.store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]siteflow.BatchSite, 0, len(sites))
	var activeCount int64
	for _, record := range sites {
		if record.Enabled {
			activeCount++
		}
		result = append(result, siteflow.BatchSite{ID: record.ID, Name: record.Name, Active: record.Enabled})
	}
	r.refreshTotal.Store(activeCount)
	r.refreshDone.Store(0)
	return result, nil
}

func (r *siteUserDataRefresher) RefreshSiteUserData(
	ctx context.Context,
	target siteflow.BatchSite,
) (sitesvc.UserDataResult, bool, error) {
	if r == nil || r.store == nil {
		return sitesvc.UserDataResult{}, false, fmt.Errorf("站点用户数据刷新未配置")
	}
	done := r.refreshDone.Add(1)
	if total := r.refreshTotal.Load(); total > 0 {
		pct := 10.0 + 85.0*float64(done-1)/float64(total)
		jobs.ReportProgress(ctx, pct, fmt.Sprintf("正在刷新站点数据 (%d/%d): %s", done, total, target.Name))
	}
	runtimeSite, err := r.store.RuntimeSiteByID(ctx, target.ID)
	if err != nil {
		return sitesvc.UserDataResult{}, false, err
	}
	if r.siteSvc == nil {
		return sitesvc.UserDataResult{}, false, nil
	}
	fetchCtx := sitesvc.WithFetchMessages(ctx, r.fetchMessages)
	userData, err := r.siteSvc.UserData(fetchCtx, runtimeSite.ID)
	if err != nil {
		if r.logger != nil {
			r.logger.Warn("刷新站点用户数据失败", "site_id", runtimeSite.ID, "domain", runtimeSite.Domain, "error", err)
		}
		if ctx.Err() == nil && (userData.Status == sitesvc.StatusNeedLogin || isSiteCookieExpiredError(err)) {
			errMsg := "未检测到已登陆，请检查cookies是否过期"
			now := time.Now()
			updatedTime := now.Format("15:04:05")
			failedData := sitesvc.UserDataResult{
				Domain:                runtimeSite.Domain,
				SeedingInfo:           [][]int64{},
				MessageUnreadContents: [][]any{},
				ErrMsg:                &errMsg,
				UpdatedDay:            now.Format("2006-01-02"),
				UpdatedTime:           &updatedTime,
			}
			if saveErr := r.store.SaveSiteUserData(ctx, runtimeSite.Domain, runtimeSite.Name, databaseSiteUserData(failedData)); saveErr != nil && r.logger != nil {
				r.logger.Warn("保存站点用户数据错误记录失败", "site_id", runtimeSite.ID, "domain", runtimeSite.Domain, "error", saveErr)
			}
		}
		return sitesvc.UserDataResult{}, false, err
	}
	if err := r.store.SaveSiteUserData(ctx, runtimeSite.Domain, runtimeSite.Name, databaseSiteUserData(userData)); err != nil {
		return sitesvc.UserDataResult{}, false, err
	}
	if r.effects != nil {
		if err := r.effects.AfterSiteUserDataRefresh(
			ctx, runtimeSite.ID, runtimeSite.Name, runtimeSite.URL, userData,
		); err != nil {
			return sitesvc.UserDataResult{}, false, err
		}
	}
	if r.bus != nil {
		r.bus.Publish(events.Event{
			Type: events.TypeSiteRefreshed,
			Payload: map[string]any{
				"site_id": runtimeSite.ID,
				"name":    runtimeSite.Name,
				"domain":  runtimeSite.Domain,
			},
		})
	}
	return userData, true, nil
}

// HandleSiteUserDataRefresh 执行一次 V2 批量刷新。
func (r *siteUserDataRefresher) HandleSiteUserDataRefresh(ctx context.Context) error {
	batch, err := siteflow.NewBatchRefresher(r, r, nil)
	if err != nil {
		return err
	}
	_, err = batch.RefreshAll(ctx, nil)
	return err
}

func siteConfigEnabled(config map[string]any, key string) bool {
	if config == nil {
		return false
	}
	for k, v := range config {
		if !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		switch typed := v.(type) {
		case bool:
			return typed
		case int:
			return typed != 0
		case int64:
			return typed != 0
		case float64:
			return typed != 0
		case json.Number:
			n, err := typed.Int64()
			return err == nil && n != 0
		case string:
			trimmed := strings.TrimSpace(strings.ToLower(typed))
			return trimmed == "1" || trimmed == "true" || trimmed == "yes"
		}
	}
	return false
}

func isSiteCookieExpiredError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "cookie") || strings.Contains(lower, "登录") || strings.Contains(lower, "401") || strings.Contains(lower, "403")
}

func databaseSiteUserData(data sitesvc.UserDataResult) database.SiteUserData {
	bonus, upload, download, ratio := data.Bonus, float64(data.Upload), float64(data.Download), data.Ratio
	var ratioPtr *float64
	if !data.RatioNull {
		ratioPtr = &ratio
	}
	seeding, leeching := float64(data.Seeding), float64(data.Leeching)
	seedingSize, leechingSize := float64(data.SeedingSize), float64(data.LeechingSize)
	msgUnread := data.MessageUnread
	var uidPtr *string
	if data.UserID != nil {
		s := strings.TrimSpace(fmt.Sprint(data.UserID))
		if s != "" {
			uidPtr = &s
		}
	}
	seedingInfo, _ := json.Marshal(data.SeedingInfo)
	if len(seedingInfo) == 0 {
		seedingInfo = []byte("[]")
	}
	msgContents, _ := json.Marshal(data.MessageUnreadContents)
	if len(msgContents) == 0 {
		msgContents = []byte("[]")
	}
	updatedTime := ""
	if data.UpdatedTime != nil {
		updatedTime = *data.UpdatedTime
	}
	return database.SiteUserData{
		Domain:                data.Domain,
		Username:              data.Username,
		UserID:                uidPtr,
		UserLevel:             data.UserLevel,
		JoinAt:                data.JoinAt,
		Bonus:                 &bonus,
		Upload:                &upload,
		Download:              &download,
		Ratio:                 ratioPtr,
		Seeding:               &seeding,
		Leeching:              &leeching,
		SeedingSize:           &seedingSize,
		LeechingSize:          &leechingSize,
		SeedingInfo:           seedingInfo,
		MessageUnread:         &msgUnread,
		MessageUnreadContents: msgContents,
		ErrMsg:                data.ErrMsg,
		UpdatedDay:            data.UpdatedDay,
		UpdatedTime:           updatedTime,
	}
}
