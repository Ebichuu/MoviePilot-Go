package siteflow

import (
	"context"
	"errors"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

// SiteCookieUpdateStore 是站点 Cookie 更新所需的最小持久化能力。
type SiteCookieUpdateStore interface {
	RuntimeSiteByID(ctx context.Context, id int) (database.Site, error)
	UpdateSite(ctx context.Context, site database.Site) error
}

// SiteCookieRenewer 由统一站点服务 site.Service 实现，用账密换取新 Cookie。
type SiteCookieRenewer interface {
	RenewCookie(ctx context.Context, siteID int, cred site.Credentials) (string, error)
}

// CookieUpdater 实现 V2 `SiteChain.update_cookie`：通过统一站点服务登录站点并写回新 Cookie。
type CookieUpdater struct {
	store   SiteCookieUpdateStore
	renewer SiteCookieRenewer
}

// NewCookieUpdater 构造站点 Cookie 更新器；任一依赖缺失时返回 nil，端点会如实拒绝。
func NewCookieUpdater(store SiteCookieUpdateStore, renewer SiteCookieRenewer) *CookieUpdater {
	if store == nil || renewer == nil {
		return nil
	}
	return &CookieUpdater{store: store, renewer: renewer}
}

// UpdateSiteCookie 登录站点并持久化新的 Cookie。
func (u *CookieUpdater) UpdateSiteCookie(
	ctx context.Context,
	siteID int,
	username, password, code string,
) (bool, string, error) {
	if u == nil || u.store == nil || u.renewer == nil {
		return false, "站点 Cookie 更新能力尚未接入", nil
	}
	record, err := u.store.RuntimeSiteByID(ctx, siteID)
	if err != nil {
		return false, "", err
	}
	cookie, err := u.renewer.RenewCookie(ctx, siteID, site.Credentials{
		Username: username,
		Password: password,
		TwoFA:    code,
	})
	if err != nil {
		return false, siteSignInMessage(err), nil
	}
	if record.Config == nil {
		record.Config = make(map[string]any)
	}
	record.Config["cookie"] = cookie
	if err := u.store.UpdateSite(ctx, record); err != nil {
		return false, "", err
	}
	return true, "站点 Cookie 更新成功", nil
}

func siteSignInMessage(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "站点登录已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "站点登录超时"
	case errors.Is(err, site.ErrNotSupported):
		return "该站点不支持自动登录，请手动更新 Cookie"
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "401") || strings.Contains(lower, "unauthorized") {
		return "站点登录被拒绝：用户名或密码错误"
	}
	return err.Error()
}
