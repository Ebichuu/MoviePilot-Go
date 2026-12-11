package metadata

import (
	"context"
	"sync"
	"testing"
	"time"
)

type recordingTTLCache struct {
	mu   sync.Mutex
	ttls map[string]time.Duration
	data map[string]any
}

func (c *recordingTTLCache) GetJSON(_ context.Context, _ string, _ any) (bool, error) {
	return false, nil
}

func (c *recordingTTLCache) SetJSON(_ context.Context, key string, value any, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ttls == nil {
		c.ttls = make(map[string]time.Duration)
		c.data = make(map[string]any)
	}
	c.ttls[key] = ttl
	c.data[key] = value
	return nil
}

type stubSearchProvider struct {
	name  string
	items []Media
}

func (p stubSearchProvider) Name() string { return p.name }
func (p stubSearchProvider) Search(_ context.Context, _ string) ([]Media, error) {
	return p.items, nil
}
func (p stubSearchProvider) Detail(_ context.Context, _ string) (Media, error) {
	return Media{}, nil
}

func TestTMDBEmptySearchResultUsesShortTTL(t *testing.T) {
	t.Parallel()

	cache := &recordingTTLCache{}
	emptyCoord, err := NewCoordinator([]Provider{stubSearchProvider{name: "tmdb", items: nil}}, Options{
		Cache:          cache,
		CacheTTL:       24 * time.Hour,
		RequestTimeout: 5 * time.Second,
		MaxResults:     10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := emptyCoord.Search(context.Background(), Query{Keyword: "TransientOutageTitle", Source: "tmdb"}); err != nil {
		t.Fatal(err)
	}
	searchKey := metadataCacheKey("search", "themoviedb", normalizeText("TransientOutageTitle"))
	if got := cache.ttls[searchKey]; got != 30*time.Minute {
		t.Fatalf("empty search TTL = %v, want %v", got, 30*time.Minute)
	}

	// Non-empty search results still use the full CacheTTL.
	hitCoord, err := NewCoordinator([]Provider{stubSearchProvider{
		name:  "tmdb",
		items: []Media{{Source: "tmdb", ID: "438631", Type: "movie", Title: "Dune", Year: 2021}},
	}}, Options{
		Cache:          cache,
		CacheTTL:       24 * time.Hour,
		RequestTimeout: 5 * time.Second,
		MaxResults:     10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hitCoord.Search(context.Background(), Query{Keyword: "Dune", Source: "tmdb"}); err != nil {
		t.Fatal(err)
	}
	hitKey := metadataCacheKey("search", "themoviedb", normalizeText("Dune"))
	if got := cache.ttls[hitKey]; got != 24*time.Hour {
		t.Fatalf("positive search TTL = %v, want %v", got, 24*time.Hour)
	}
}
