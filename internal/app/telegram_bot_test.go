package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
	"github.com/moviepilot-go/moviepilot-go/internal/telegrambot"
)

type telegramFakeDriver struct {
	resources []sitesvc.Resource
	status    sitesvc.Status
	err       error
	mu        sync.Mutex
	lastKW    string
	lastPage  int
}

func (d *telegramFakeDriver) ResolverKind(sitesvc.MergedSite) string { return "telegram-fake" }

func (d *telegramFakeDriver) SearchPage(
	_ context.Context,
	_ *transport.Transport,
	ms sitesvc.MergedSite,
	keyword string,
	_ string,
	_ []string,
	page int,
) (sitesvc.SiteResult, error) {
	d.mu.Lock()
	d.lastKW = keyword
	d.lastPage = page
	d.mu.Unlock()
	if d.err != nil {
		return sitesvc.SiteResult{SiteID: ms.Def.ID, Site: ms.EffectiveName(), Status: sitesvc.StatusNetworkError, Message: d.err.Error()}, d.err
	}
	st := d.status
	if st == "" {
		st = sitesvc.StatusOK
	}
	out := make([]sitesvc.Resource, len(d.resources))
	copy(out, d.resources)
	for i := range out {
		out[i].Site = ms.EffectiveName()
	}
	return sitesvc.SiteResult{SiteID: ms.Def.ID, Site: ms.EffectiveName(), Status: st, Resources: out}, nil
}

func (d *telegramFakeDriver) FetchRSS(context.Context, *transport.Transport, sitesvc.MergedSite, sitesvc.RSSRequest) (sitesvc.RSSResult, error) {
	return sitesvc.RSSResult{}, sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) Download(context.Context, *transport.Transport, sitesvc.MergedSite, sitesvc.DownloadRef) (sitesvc.TorrentFile, error) {
	return sitesvc.TorrentFile{}, sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) UserData(context.Context, *transport.Transport, sitesvc.MergedSite) (sitesvc.UserDataResult, error) {
	return sitesvc.UserDataResult{}, sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) CheckIn(context.Context, *transport.Transport, sitesvc.MergedSite) (sitesvc.CheckInResult, error) {
	return sitesvc.CheckInResult{}, sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) RenewCookie(context.Context, *transport.Transport, sitesvc.MergedSite, sitesvc.Credentials) (string, error) {
	return "", sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) Test(context.Context, *transport.Transport, sitesvc.MergedSite) (sitesvc.TestResult, error) {
	return sitesvc.TestResult{Success: true, Status: sitesvc.StatusOK}, nil
}

func (d *telegramFakeDriver) VerifyCredential(context.Context, *transport.Transport, sitesvc.MergedSite, sitesvc.Credentials) (sitesvc.TestResult, error) {
	return sitesvc.TestResult{}, sitesvc.ErrNotSupported
}

func (d *telegramFakeDriver) getLastKeyword() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastKW
}

type telegramFakeDriverResolver struct {
	drv siteservice.Driver
}

func (r telegramFakeDriverResolver) Resolve(sitesvc.Definition) (siteservice.Driver, bool) {
	if r.drv == nil {
		return nil, false
	}
	return r.drv, true
}

type telegramFakeCatalog struct {
	defs map[int]sitesvc.Definition
}

func (c telegramFakeCatalog) All() []sitesvc.Definition {
	out := make([]sitesvc.Definition, 0, len(c.defs))
	for _, d := range c.defs {
		out = append(out, d)
	}
	return out
}
func (c telegramFakeCatalog) Available() []sitesvc.Definition { return c.All() }
func (c telegramFakeCatalog) ByID(id int) (sitesvc.Definition, bool) {
	d, ok := c.defs[id]
	return d, ok
}
func (c telegramFakeCatalog) ByKey(string) (sitesvc.Definition, bool) {
	return sitesvc.Definition{}, false
}
func (c telegramFakeCatalog) ByDomain(string) (sitesvc.Definition, bool) {
	return sitesvc.Definition{}, false
}
func (c telegramFakeCatalog) Invalid() []sitesvc.InvalidDefinition { return nil }

func newTelegramServicesTest(t *testing.T, drv *telegramFakeDriver) *telegramServices {
	t.Helper()
	var settings []sitesvc.UserSetting
	cat := telegramFakeCatalog{defs: map[int]sitesvc.Definition{}}
	if drv != nil {
		cat.defs[1] = sitesvc.Definition{ID: 1, Key: "fake-site", Name: "fake-site", Schema: "telegram-fake", URLs: []string{"https://fake.example"}}
		settings = []sitesvc.UserSetting{{SiteID: 1, Name: "fake-site", URL: "https://fake.example", Enabled: true, Searchable: true}}
	}
	svc := newTestAppSiteService(t, siteservice.Config{
		Catalog: cat,
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			return settings, nil
		},
		Drivers: telegramFakeDriverResolver{drv: drv},
	})
	if err := svc.Reload(context.Background()); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	return newTelegramServices(svc, nil, "")
}

func TestTelegramServicesSearchTitlesGuards(t *testing.T) {
	t.Parallel()

	var nilServices *telegramServices
	if _, err := nilServices.SearchTitles(t.Context(), "keyword", 10); err == nil || err.Error() != "搜索服务未就绪" {
		t.Fatalf("nil services error = %v", err)
	}
	if _, err := (&telegramServices{}).SearchTitles(t.Context(), "keyword", 10); err == nil || err.Error() != "搜索服务未就绪" {
		t.Fatalf("缺依赖 error = %v", err)
	}

	services := newTelegramServicesTest(t, nil)
	if _, err := services.SearchTitles(t.Context(), "keyword", 10); err == nil || err.Error() != "没有启用的站点" {
		t.Fatalf("空站点列表 error = %v", err)
	}
}

func TestTelegramServicesSearchTitlesMapsResults(t *testing.T) {
	t.Parallel()

	drv := &telegramFakeDriver{
		resources: []sitesvc.Resource{
			{Site: " A站 ", Title: " 片名 A ", SizeBytes: 100, Seeders: 10, DetailURL: " https://a/1 "},
			{Site: "B站", Title: "片名 B", SizeBytes: 200, Seeders: 5, DetailURL: "https://b/2"},
			{Site: "A站", Title: "   ", DetailURL: "https://a/blank"},
		},
	}
	services := newTelegramServicesTest(t, drv)

	results, err := services.SearchTitles(t.Context(), " 片名 ", 2)
	if err != nil {
		t.Fatalf("SearchTitles() error = %v", err)
	}
	if got := drv.getLastKeyword(); got != "片名" {
		t.Fatalf("关键词 = %q, want 片名", got)
	}
	if len(results) != 2 {
		t.Fatalf("结果 = %#v", results)
	}
	if results[0].Title != "片名 A" || results[0].Site != "fake-site" || results[0].Size != 100 || results[0].Seeders != 10 {
		t.Fatalf("结果[0] = %+v", results[0])
	}
	if results[0].DetailURL != "https://a/1" {
		t.Fatalf("详情链接未裁剪 = %q", results[0].DetailURL)
	}
	if results[1].Title != "片名 B" || results[1].Site != "fake-site" {
		t.Fatalf("结果[1] = %+v", results[1])
	}
}

func TestTelegramServicesSearchTitlesClampsLimit(t *testing.T) {
	t.Parallel()

	var resources []sitesvc.Resource
	for i := 0; i < telegramSearchLimit+5; i++ {
		resources = append(resources, sitesvc.Resource{Title: "片名", DetailURL: fmt.Sprintf("https://a/%d", i)})
	}
	drv := &telegramFakeDriver{resources: resources}
	services := newTelegramServicesTest(t, drv)
	for _, tt := range []struct{ requested, want int }{
		{requested: 0, want: telegramSearchLimit},
		{requested: -3, want: telegramSearchLimit},
		{requested: telegramSearchLimit + 100, want: telegramSearchLimit},
		{requested: 5, want: 5},
	} {
		got, err := services.SearchTitles(t.Context(), "k", tt.requested)
		if err != nil {
			t.Fatalf("requested=%d error = %v", tt.requested, err)
		}
		if len(got) != tt.want {
			t.Fatalf("requested=%d 返回条数 = %d, want %d", tt.requested, len(got), tt.want)
		}
	}
}

func TestTelegramServicesSearchTitlesSkipsBlankTitles(t *testing.T) {
	t.Parallel()

	drv := &telegramFakeDriver{resources: []sitesvc.Resource{
		{Title: " ", DetailURL: "https://a/blank"},
		{Title: "片名", DetailURL: "https://a/real"},
		{Title: "", DetailURL: "https://a/empty"},
	}}
	services := newTelegramServicesTest(t, drv)
	results, err := services.SearchTitles(t.Context(), "k", 10)
	if err != nil {
		t.Fatalf("SearchTitles() error = %v", err)
	}
	if len(results) != 1 || results[0].Title != "片名" {
		t.Fatalf("结果 = %#v", results)
	}
}

func TestTelegramServicesSearchTitlesBlankOnlyReturnsEmpty(t *testing.T) {
	t.Parallel()

	drv := &telegramFakeDriver{resources: []sitesvc.Resource{{Title: " "}}}
	services := newTelegramServicesTest(t, drv)
	results, err := services.SearchTitles(t.Context(), "k", 10)
	if err != nil {
		t.Fatalf("SearchTitles() error = %v", err)
	}
	if results == nil || len(results) != 0 {
		t.Fatalf("结果 = %#v", results)
	}
}

func TestTelegramServicesSearchTitlesReportsAllSitesFailed(t *testing.T) {
	t.Parallel()

	drv := &telegramFakeDriver{err: context.DeadlineExceeded}
	services := newTelegramServicesTest(t, drv)
	results, err := services.SearchTitles(t.Context(), "k", 10)
	if err == nil {
		t.Fatalf("expected error when all sites fail, got results=%#v", results)
	}
	if !errors.Is(err, siteservice.ErrAllSitesFailed) {
		t.Fatalf("expected ErrAllSitesFailed, got %v", err)
	}
	var userErr telegrambot.UserFacingError
	if !errors.As(err, &userErr) {
		t.Fatalf("expected telegrambot.UserFacingError, got %T (%v)", err, err)
	}
	msg := userErr.UserMessage()
	if !strings.Contains(msg, "所有站点搜索失败") || !strings.Contains(msg, "fake-site") || !strings.Contains(msg, "连接超时") {
		t.Fatalf("unexpected user message: %q", msg)
	}
}

func TestTelegramServicesReadOnlyGuards(t *testing.T) {
	t.Parallel()

	var nilServices *telegramServices
	if _, err := nilServices.Subscriptions(t.Context()); err == nil || err.Error() != "订阅查询未就绪" {
		t.Fatalf("nil services 订阅 error = %v", err)
	}
	if _, err := nilServices.Sites(t.Context()); err == nil || err.Error() != "站点查询未就绪" {
		t.Fatalf("nil services 站点 error = %v", err)
	}
	if _, err := (&telegramServices{}).Subscriptions(t.Context()); err == nil || err.Error() != "订阅查询未就绪" {
		t.Fatalf("缺存储 error = %v", err)
	}
	if _, err := (&telegramServices{username: "  "}).Subscriptions(t.Context()); err == nil || err.Error() != "订阅查询未就绪" {
		t.Fatalf("空账号 error = %v", err)
	}
	if _, err := (&telegramServices{}).Sites(t.Context()); err == nil || err.Error() != "站点查询未就绪" {
		t.Fatalf("缺存储站点 error = %v", err)
	}
}

func TestStartTelegramBotsRequiresDependencies(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime := &notificationRuntime{}
	if got := startTelegramBots(nil, logger, runtime, nil, nil); got != nil {
		t.Fatalf("nil ctx = %#v", got)
	}
	if got := startTelegramBots(t.Context(), nil, runtime, nil, nil); got != nil {
		t.Fatalf("nil logger = %#v", got)
	}
	if got := startTelegramBots(t.Context(), logger, nil, nil, nil); got != nil {
		t.Fatalf("nil runtime = %#v", got)
	}
}

func TestStartTelegramBotsReturnsManagerWithoutChannels(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := startTelegramBots(ctx, logger, &notificationRuntime{}, nil, nil)
	if manager == nil {
		t.Fatal("manager = nil")
	}
	cancel()
}
