package app

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

const (
	siteIconFetchTimeout = 10 * time.Second
	siteIconMissTTL      = 1 * time.Minute
)

type siteIconFetcher interface {
	Icon(ctx context.Context, siteID int) (sitesvc.Icon, error)
}

type siteIconService struct {
	store   *database.Store
	siteSvc siteIconFetcher

	mu       sync.Mutex
	misses   map[string]time.Time
	inFlight map[string]chan struct{}
}

func newSiteIconService(store *database.Store, siteSvc siteIconFetcher) *siteIconService {
	return &siteIconService{
		store:    store,
		siteSvc:  siteSvc,
		misses:   make(map[string]time.Time),
		inFlight: make(map[string]chan struct{}),
	}
}

func (s *siteIconService) SiteIconByDomain(ctx context.Context, domain string) (string, string, bool, error) {
	if s == nil || s.store == nil {
		return "", "", false, nil
	}
	return s.store.SiteIconByDomain(ctx, domain)
}

func (s *siteIconService) InvalidateSiteIconMiss(domain string) {
	if s == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(domain))
	if key == "" {
		return
	}
	s.mu.Lock()
	delete(s.misses, key)
	s.mu.Unlock()
}

func (s *siteIconService) DiscoverAndCacheSiteIcon(ctx context.Context, record database.Site) (string, string, bool) {
	if s == nil || s.store == nil || s.siteSvc == nil {
		return "", "", false
	}
	domain := strings.ToLower(strings.TrimSpace(record.Domain))
	if domain == "" || record.ID <= 0 {
		return "", "", false
	}

	s.mu.Lock()
	if until, ok := s.misses[domain]; ok && time.Now().Before(until) {
		s.mu.Unlock()
		return "", "", false
	}
	if ch, busy := s.inFlight[domain]; busy {
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return "", "", false
		}
		b64, u, found, err := s.store.SiteIconByDomain(ctx, domain)
		if err != nil || !found {
			return "", "", false
		}
		return b64, u, true
	}
	done := make(chan struct{})
	s.inFlight[domain] = done
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inFlight, domain)
		close(done)
		s.mu.Unlock()
	}()

	if b64, u, found, err := s.store.SiteIconByDomain(ctx, domain); err == nil && found {
		return b64, u, true
	}

	iconCtx, cancel := context.WithTimeout(ctx, siteIconFetchTimeout)
	icon, err := s.siteSvc.Icon(iconCtx, record.ID)
	cancel()

	if err != nil || (strings.TrimSpace(icon.URL) == "" && strings.TrimSpace(icon.Base64) == "") {
		s.mu.Lock()
		s.misses[domain] = time.Now().Add(siteIconMissTTL)
		s.mu.Unlock()
		return "", "", false
	}

	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer saveCancel()
	_ = s.store.UpdateSiteIcon(saveCtx, domain, icon.URL, icon.Base64)
	s.mu.Lock()
	delete(s.misses, domain)
	s.mu.Unlock()
	return icon.Base64, icon.URL, true
}
