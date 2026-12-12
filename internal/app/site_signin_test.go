package app

import (
	"context"
	"errors"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/siteflow"
)

type siteSigninListStoreFake struct {
	sites []database.Site
	err   error
}

func (s *siteSigninListStoreFake) ListSites(context.Context) ([]database.Site, error) {
	return s.sites, s.err
}

type siteSigninCookieStoreFake struct {
	sites      map[int]database.Site
	runtimeErr map[int]error
	updateErr  map[int]error
	updated    []database.Site
}

func (s *siteSigninCookieStoreFake) RuntimeSiteByID(_ context.Context, id int) (database.Site, error) {
	if err := s.runtimeErr[id]; err != nil {
		return database.Site{}, err
	}
	rec, ok := s.sites[id]
	if !ok {
		return database.Site{}, errors.New("站点不存在")
	}
	return rec, nil
}

func (s *siteSigninCookieStoreFake) UpdateSite(_ context.Context, rec database.Site) error {
	if err := s.updateErr[rec.ID]; err != nil {
		return err
	}
	s.updated = append(s.updated, rec)
	return nil
}

type siteSigninRenewerFake struct {
	calls  map[int]int
	creds  map[int][2]string
	cookie map[int]string
	err    map[int]error
}

func (f *siteSigninRenewerFake) RenewCookie(_ context.Context, siteID int, cred sitesvc.Credentials) (string, error) {
	if f.calls == nil {
		f.calls = make(map[int]int)
	}
	if f.creds == nil {
		f.creds = make(map[int][2]string)
	}
	f.calls[siteID]++
	f.creds[siteID] = [2]string{cred.Username, cred.Password}
	if err := f.err[siteID]; err != nil {
		return "", err
	}
	return f.cookie[siteID], nil
}

func TestNewSiteSigninRunnerRequiresDependencies(t *testing.T) {
	t.Parallel()

	store := &siteSigninListStoreFake{}
	updater := siteflow.NewCookieUpdater(&siteSigninCookieStoreFake{}, &siteSigninRenewerFake{})
	if updater == nil {
		t.Fatal("测试前置：CookieUpdater 构造失败")
	}
	if got := NewSiteSigninRunner(nil, updater, nil, nil); got != nil {
		t.Fatalf("缺存储时 = %#v", got)
	}
	if got := NewSiteSigninRunner(store, nil, nil, nil); got != nil {
		t.Fatalf("缺更新器与站点服务时 = %#v", got)
	}
	if got := NewSiteSigninRunner(store, updater, nil, nil); got == nil {
		t.Fatal("依赖齐全时应返回可用实例")
	}
}

func TestSiteSigninSweepClassifiesEverySite(t *testing.T) {
	t.Parallel()

	sites := []database.Site{
		{ID: 10, Name: "签名站", Enabled: true, Adapter: "signed", Config: map[string]any{
			"username": " alice ", "password": " pass ",
		}},
		{ID: 11, Name: "缺密码", Enabled: true, Adapter: "signed", Config: map[string]any{"username": "bob"}},
		{ID: 12, Name: "已禁用", Enabled: false, Adapter: "signed", Config: map[string]any{
			"username": "carol", "password": "pass",
		}},
		{ID: 13, Name: "不支持登录", Enabled: true, Adapter: "plain", Config: map[string]any{
			"username": "dave", "password": "pass",
		}},
		{ID: 14, Name: "密码错误", Enabled: true, Adapter: "denied", Config: map[string]any{
			"username": "erin", "password": "wrong",
		}},
		{ID: 15, Name: "读取失败", Enabled: true, Adapter: "signed", Config: map[string]any{
			"username": "frank", "password": "pass",
		}},
		{ID: 16, Name: "写回失败", Enabled: true, Adapter: "signed", Config: map[string]any{
			"username": "grace", "password": "pass",
		}},
	}
	cookieStore := &siteSigninCookieStoreFake{
		sites: map[int]database.Site{
			10: {ID: 10, Name: "签名站", Adapter: "signed", Config: map[string]any{}},
			13: {ID: 13, Name: "不支持登录", Adapter: "plain"},
			14: {ID: 14, Name: "密码错误", Adapter: "denied"},
			15: {ID: 15, Name: "读取失败", Adapter: "signed"},
			16: {ID: 16, Name: "写回失败", Adapter: "signed", Config: map[string]any{}},
		},
		runtimeErr: map[int]error{15: errors.New("读取站点失败")},
		updateErr:  map[int]error{16: errors.New("更新站点失败")},
	}
	renewer := &siteSigninRenewerFake{
		cookie: map[int]string{
			10: "uid=alice; pass=token",
			16: "uid=grace; pass=token",
		},
		err: map[int]error{
			13: sitesvc.ErrNotSupported,
			14: errors.New("401 unauthorized"),
		},
	}
	updater := siteflow.NewCookieUpdater(cookieStore, renewer)
	sweep := NewSiteSigninRunner(&siteSigninListStoreFake{sites: sites}, updater, nil, nil)
	if sweep == nil {
		t.Fatal("测试前置：sweep 构造失败")
	}

	report, err := sweep.SigninEnabledSites(t.Context())
	if err != nil {
		t.Fatalf("SigninEnabledSites() error = %v", err)
	}

	want := []struct {
		id     int
		status string
		reason string
	}{
		{10, "signed", ""},
		{11, "skipped", "未配置登录凭据"},
		{12, "skipped", "站点未启用"},
		{13, "skipped", "该站点不支持自动登录，请手动更新 Cookie"},
		{14, "skipped", "站点登录被拒绝：用户名或密码错误"},
		{15, "failed", "读取站点失败"},
		{16, "failed", "更新站点失败"},
	}
	if len(report.Items) != len(want) {
		t.Fatalf("结果条数 = %d, want %d", len(report.Items), len(want))
	}
	for index, expected := range want {
		item := report.Items[index]
		if item.SiteID != expected.id || item.Status != expected.status || item.Reason != expected.reason {
			t.Fatalf("结果[%d] = %+v, want %+v", index, item, expected)
		}
		if item.Site != sites[index].Name {
			t.Fatalf("结果[%d] 站点名 = %q", index, item.Site)
		}
	}
	if report.Signed != 1 || report.Skipped != 4 || report.Failed != 2 {
		t.Fatalf("汇总 = signed %d skipped %d failed %d", report.Signed, report.Skipped, report.Failed)
	}
	if renewer.calls[11] != 0 || renewer.calls[12] != 0 || renewer.calls[15] != 0 {
		t.Fatalf("不该触发登录的站点被调用 = %#v", renewer.calls)
	}
	if renewer.creds[10] != [2]string{"alice", "pass"} {
		t.Fatalf("登录凭据 = %#v", renewer.creds[10])
	}
	if len(cookieStore.updated) != 1 || cookieStore.updated[0].Config["cookie"] != "uid=alice; pass=token" {
		t.Fatalf("写回结果 = %#v", cookieStore.updated)
	}
}

func TestSiteSigninSweepPropagatesListFailure(t *testing.T) {
	t.Parallel()

	updater := siteflow.NewCookieUpdater(&siteSigninCookieStoreFake{}, &siteSigninRenewerFake{})
	sweep := NewSiteSigninRunner(&siteSigninListStoreFake{err: context.Canceled}, updater, nil, nil)
	report, err := sweep.SigninEnabledSites(t.Context())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SigninEnabledSites() error = %v", err)
	}
	if report.Signed != 0 || report.Skipped != 0 || report.Failed != 0 || report.Items != nil {
		t.Fatalf("失败时报告 = %+v", report)
	}
}

func TestSiteCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		config       map[string]any
		wantUsername string
		wantPassword string
	}{
		{name: "nil 配置", config: nil},
		{name: "缺少键", config: map[string]any{"cookie": "x"}},
		{name: "非字符串值", config: map[string]any{"username": 123, "password": []string{"p"}}},
		{name: "两端空白被裁剪", config: map[string]any{"username": "  alice\t", "password": " pass\n"},
			wantUsername: "alice", wantPassword: "pass"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			username, password := siteCredentials(database.Site{Config: tt.config})
			if username != tt.wantUsername || password != tt.wantPassword {
				t.Fatalf("凭据 = (%q, %q)", username, password)
			}
		})
	}
}

var _ jobs.SiteSigninHandler = (*siteSigninSweep)(nil)
