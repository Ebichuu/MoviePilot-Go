package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/siteflow"
)

// siteSigninStore 是签到需要的只读站点清单。
type siteSigninStore interface {
	ListSites(context.Context) ([]database.Site, error)
}

// SiteCheckInService 是签到使用的最小站点服务契约（由 site.Service 实现）。
type SiteCheckInService interface {
	CheckIn(ctx context.Context, siteID int) (sitesvc.CheckInResult, error)
}

type siteSigninSweep struct {
	store   siteSigninStore
	updater *siteflow.CookieUpdater
	siteSvc SiteCheckInService
	reload  func(context.Context) error
	logger  *slog.Logger
}

// SiteSigninStore 是签到需要的只读站点清单契约。
type SiteSigninStore = siteSigninStore

// SiteSigninRunner 对外暴露后台站点签到执行器，供集成与差异测试复用真实逻辑。
type SiteSigninRunner = siteSigninSweep

// NewSiteSigninRunner 构造后台站点签到执行器。
func NewSiteSigninRunner(
	store SiteSigninStore,
	updater *siteflow.CookieUpdater,
	siteSvc SiteCheckInService,
	logger *slog.Logger,
) *SiteSigninRunner {
	if store == nil || (updater == nil && siteSvc == nil) {
		return nil
	}
	return &siteSigninSweep{
		store:   store,
		updater: updater,
		siteSvc: siteSvc,
		logger:  logger,
	}
}

func (s *siteSigninSweep) SetReloader(fn func(context.Context) error) {
	if s != nil {
		s.reload = fn
	}
}

// SigninEnabledSites 逐站点执行签到并汇总结果。
func (s *siteSigninSweep) SigninEnabledSites(ctx context.Context) (jobs.SiteSigninReport, error) {
	sites, err := s.store.ListSites(ctx)
	if err != nil {
		return jobs.SiteSigninReport{}, err
	}
	report := jobs.SiteSigninReport{Items: make([]jobs.SiteSigninResult, 0, len(sites))}
	total := len(sites)
	for idx, record := range sites {
		if total > 0 {
			pct := 15.0 + 80.0*float64(idx)/float64(total)
			jobs.ReportProgress(ctx, pct, fmt.Sprintf("正在签到站点 (%d/%d): %s", idx+1, total, record.Name))
		}
		result := s.signinSite(ctx, record)
		switch result.Status {
		case "signed":
			report.Signed++
		case "failed":
			report.Failed++
		default:
			report.Skipped++
		}
		report.Items = append(report.Items, result)
	}
	return report, nil
}

func (s *siteSigninSweep) signinSite(ctx context.Context, record database.Site) jobs.SiteSigninResult {
	result := jobs.SiteSigninResult{SiteID: record.ID, Site: record.Name}
	if !record.Enabled {
		result.Status = "skipped"
		result.Reason = "站点未启用"
		return result
	}
	username, password := siteCredentials(record)
	cookie := stringConfigValue(record.Config, "cookie")
	apiKey := stringConfigValue(record.Config, "apikey")
	token := stringConfigValue(record.Config, "token")

	if s.siteSvc != nil && strings.TrimSpace(record.URL) != "" && (cookie != "" || apiKey != "" || token != "") {
		outcome, err := s.siteSvc.CheckIn(ctx, record.ID)
		if err == nil && outcome.Signed {
			result.Status = "signed"
			result.Reason = outcome.Message
			return result
		}
		// 若 Cookie 已失效且配置了用户名密码，先刷新 Cookie 并重载再重试一次签到。
		if outcome.Status == sitesvc.StatusNeedLogin && username != "" && password != "" && s.updater != nil {
			if ok, _, uErr := s.updater.UpdateSiteCookie(ctx, record.ID, username, password, ""); uErr == nil && ok {
				if s.reload != nil {
					_ = s.reload(ctx)
				}
				if retryOut, retryErr := s.siteSvc.CheckIn(ctx, record.ID); retryErr == nil && retryOut.Signed {
					result.Status = "signed"
					result.Reason = retryOut.Message
					return result
				}
			}
		}
		if err != nil || outcome.Status.IsFailure() {
			result.Status = "failed"
			if outcome.Message != "" {
				result.Reason = outcome.Message
			} else if err != nil {
				result.Reason = err.Error()
			}
			return result
		}
	}

	if username == "" || password == "" || s.updater == nil {
		result.Status = "skipped"
		result.Reason = "未配置登录凭据"
		return result
	}
	ok, message, err := s.updater.UpdateSiteCookie(ctx, record.ID, username, password, "")
	switch {
	case err != nil:
		result.Status = "failed"
		result.Reason = err.Error()
	case ok:
		if s.reload != nil {
			_ = s.reload(ctx)
		}
		result.Status = "signed"
	default:
		result.Status = "skipped"
		result.Reason = message
	}
	return result
}

func siteCredentials(record database.Site) (string, string) {
	if record.Config == nil {
		return "", ""
	}
	username, _ := record.Config["username"].(string)
	password, _ := record.Config["password"].(string)
	return strings.TrimSpace(username), strings.TrimSpace(password)
}
