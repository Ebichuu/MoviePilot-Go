package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
	"github.com/moviepilot-go/moviepilot-go/internal/site/transport"
)

func newTestAppSiteService(t *testing.T, cfg siteservice.Config) *siteservice.DefaultService {
	t.Helper()
	if cfg.Transport == nil {
		tr, err := transport.New(2, 5*time.Second, 1<<20)
		if err != nil {
			t.Fatalf("transport.New() error = %v", err)
		}
		tr.SetAllowPrivateHosts(true)
		t.Cleanup(tr.CloseIdleConnections)
		cfg.Transport = tr
	}
	svc, err := siteservice.New(cfg)
	if err != nil {
		t.Fatalf("siteservice.New() error = %v", err)
	}
	return svc
}

func TestSiteReloaderSerializesReloads(t *testing.T) {
	var activeLoads atomic.Int32
	var maxActiveLoads atomic.Int32
	loadEntered := make(chan struct{}, 2)
	releaseLoad := make(chan struct{})

	svc := newTestAppSiteService(t, siteservice.Config{
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			active := activeLoads.Add(1)
			for {
				maximum := maxActiveLoads.Load()
				if active <= maximum || maxActiveLoads.CompareAndSwap(maximum, active) {
					break
				}
			}
			loadEntered <- struct{}{}
			<-releaseLoad
			activeLoads.Add(-1)
			return nil, nil
		},
	})
	reloader := newSiteReloader(svc)

	start := make(chan struct{})
	var ready sync.WaitGroup
	var reloads sync.WaitGroup
	ready.Add(2)
	for range 2 {
		reloads.Add(1)
		go func() {
			defer reloads.Done()
			ready.Done()
			<-start
			if err := reloader.Reload(context.Background()); err != nil {
				t.Errorf("Reload() error = %v", err)
			}
		}()
	}
	ready.Wait()
	close(start)

	select {
	case <-loadEntered:
	case <-time.After(time.Second):
		t.Fatal("first load did not start")
	}
	select {
	case <-loadEntered:
		close(releaseLoad)
		reloads.Wait()
		t.Fatal("concurrent Reload calls entered load together")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseLoad)
	reloads.Wait()
	if got := maxActiveLoads.Load(); got != 1 {
		t.Fatalf("maximum concurrent loads = %d, want 1", got)
	}
}

func TestSiteReloaderKeepsSettingsOnLoadFailure(t *testing.T) {
	loadErr := errors.New("load sites")
	first := true
	svc := newTestAppSiteService(t, siteservice.Config{
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			if first {
				first = false
				return []sitesvc.UserSetting{{SiteID: 23, Name: "old", Enabled: true}}, nil
			}
			return []sitesvc.UserSetting{{SiteID: 23, Name: "new", Enabled: true}}, loadErr
		},
	})
	reloader := newSiteReloader(svc)
	if err := reloader.Reload(context.Background()); err != nil {
		t.Fatalf("initial Reload() error = %v", err)
	}
	if err := reloader.Reload(context.Background()); !errors.Is(err, loadErr) {
		t.Fatalf("Reload() error = %v, want %v", err, loadErr)
	}
	got := svc.EnabledSiteSettings()
	if len(got) != 1 || got[0].Name != "old" {
		t.Fatalf("settings after failed reload = %#v, want old", got)
	}
}

func TestSiteReloaderReplacesSettingsOnSuccess(t *testing.T) {
	name := "old"
	svc := newTestAppSiteService(t, siteservice.Config{
		SettingsLoader: func(context.Context) ([]sitesvc.UserSetting, error) {
			return []sitesvc.UserSetting{{SiteID: 23, Name: name, Enabled: true}}, nil
		},
	})
	reloader := newSiteReloader(svc)
	if err := reloader.Reload(context.Background()); err != nil {
		t.Fatalf("initial Reload() error = %v", err)
	}
	name = "new"
	if err := reloader.Reload(context.Background()); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	got := svc.EnabledSiteSettings()
	if len(got) != 1 || got[0].Name != "new" {
		t.Fatalf("settings after reload = %#v, want new", got)
	}
}
