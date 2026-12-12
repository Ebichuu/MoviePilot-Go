package custom

import (
	"context"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

// MTeamDriver 继承 mTorrent 模板，覆写 M-Team (23) 专属 resolver_kind 与 API 域名。
type MTeamDriver struct {
	schemas.MTorrentDriver
}

func (d *MTeamDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "mtorrent")
}

// ColaDriver 继承 mTorrent 模板，覆写 ColaPT (138) 专属 resolver_kind。
type ColaDriver struct {
	schemas.MTorrentDriver
}

func (d *ColaDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "mtorrent")
}

// HDWinGDriver 继承 NexusPHP 模板，覆写 HDWinG/瓷器 (27) 专属 resolver_kind 与下载路径处理。
type HDWinGDriver struct {
	schemas.NexusPHPDriver
}

func (d *HDWinGDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "nexusphp")
}

// HaiDanDriver 继承 NexusPHP 模板，覆写海胆 (55) 的 /signin.php 签到路径与分组列表支持。
type HaiDanDriver struct {
	schemas.NexusPHPDriver
}

func (d *HaiDanDriver) ResolverKind(ms site.MergedSite) string {
	return schemas.CustomResolverKind(ms, "nexusphp")
}

func (d *HaiDanDriver) CheckIn(ctx context.Context, tr *transport.Transport, ms site.MergedSite) (site.CheckInResult, error) {
	if ms.Def.CheckIn == nil || strings.TrimSpace(ms.Def.CheckIn.Path) == "" {
		cp := ms
		cp.Def.CheckIn = &site.CheckInRule{Path: "/signin.php"}
		return d.NexusPHPDriver.CheckIn(ctx, tr, cp)
	}
	return d.NexusPHPDriver.CheckIn(ctx, tr, ms)
}
