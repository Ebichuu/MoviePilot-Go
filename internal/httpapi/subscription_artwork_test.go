package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

type stubArtworkProvider struct {
	source  string
	details map[string]metadata.Media
	matches []metadata.Media
}

func (p stubArtworkProvider) Name() string { return p.source }

func (p stubArtworkProvider) Search(_ context.Context, _ string) ([]metadata.Media, error) {
	return p.matches, nil
}

func (p stubArtworkProvider) Detail(_ context.Context, id string) (metadata.Media, error) {
	if item, ok := p.details[id]; ok {
		return item, nil
	}
	return metadata.Media{}, errors.New("not found")
}

func TestSubscriptionArtworkEnrichmentOnCreateAndLegacyBackfill(t *testing.T) {
	globalSubscriptionArtworkMemo = &subscriptionArtworkMemo{
		entries: make(map[string]resolvedSubscriptionArtwork),
	}

	tmdbProvider := stubArtworkProvider{
		source: "themoviedb",
		details: map[string]metadata.Media{
			"movie:1156594": {
				Source:      "themoviedb",
				ID:          "1156594",
				TMDBID:      "1156594",
				Type:        "movie",
				Title:       "饥饿游戏：收获日出",
				Year:        2026,
				PosterURL:   "https://image.tmdb.org/t/p/w500/hunger_poster.jpg",
				BackdropURL: "https://image.tmdb.org/t/p/w1280/hunger_backdrop.jpg",
				Overview:    "第50届饥饿游戏前传故事。",
				VoteAverage: 8.1,
			},
		},
		matches: []metadata.Media{
			{
				Source:      "themoviedb",
				ID:          "1299001",
				TMDBID:      "1299001",
				Type:        "movie",
				Title:       "西游记之真假美猴王",
				Year:        2026,
				PosterURL:   "https://image.tmdb.org/t/p/w500/monkey_poster.jpg",
				BackdropURL: "https://image.tmdb.org/t/p/w1280/monkey_backdrop.jpg",
			},
		},
	}
	doubanProvider := stubArtworkProvider{
		source: "douban",
		details: map[string]metadata.Media{
			"36912345": {
				Source:    "douban",
				ID:        "36912345",
				Type:      "movie",
				Title:     "西游记之真假美猴王",
				Year:      2026,
				PosterURL: "https://img1.doubanio.com/view/photo/s_ratio_poster/public/p999.jpg",
			},
		},
	}

	coord, err := metadata.NewCoordinator([]metadata.Provider{tmdbProvider, doubanProvider}, metadata.Options{
		Cache:          metadata.NewMemoryCache(64),
		CacheTTL:       time.Minute,
		RequestTimeout: 3 * time.Second,
		MaxResults:     20,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}

	deps := Dependencies{
		Config: config.Config{
			TMDBImageDomain: "tmdb-img.mirror.test",
		},
		Metadata: coord,
	}

	// 1. 前端新建订阅未传 poster/backdrop 时，自动富化并替换自定义 TMDB_IMAGE_DOMAIN
	newCfg := map[string]any{"best_version": 0}
	deps.enrichNewSubscriptionConfig(
		context.Background(),
		"themoviedb", "1156594", "电影", "饥饿游戏：收获日出", "2026", nil, newCfg,
	)
	if newCfg["poster"] != "https://tmdb-img.mirror.test/t/p/w500/hunger_poster.jpg" {
		t.Fatalf("enriched poster = %v", newCfg["poster"])
	}
	if newCfg["backdrop"] != "https://tmdb-img.mirror.test/t/p/w1280/hunger_backdrop.jpg" {
		t.Fatalf("enriched backdrop = %v", newCfg["backdrop"])
	}
	if newCfg["tmdbid"] != int64(1156594) {
		t.Fatalf("expected tmdbid alias, got %#v", newCfg)
	}
	if _, hasMediaID := newCfg["mediaid"]; hasMediaID {
		t.Fatalf("V2 leaves mediaid unset for TMDB subscriptions, got %#v", newCfg["mediaid"])
	}

	// 2. 数据库里历史存量无图订阅（TMDB 与豆瓣）在读取列表时即时并发回填海报与横幅背景图
	legacyItems := []database.Subscription{
		{
			ID:          101,
			Username:    "admin",
			Name:        "饥饿游戏：收获日出",
			MediaType:   "电影",
			Year:        "2026",
			MediaSource: "themoviedb",
			MediaID:     "1156594",
			V2State:     "R",
			Config:      map[string]any{},
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		},
		{
			ID:          102,
			Username:    "admin",
			Name:        "西游记之真假美猴王",
			MediaType:   "电影",
			Year:        "2026",
			MediaSource: "douban",
			MediaID:     "36912345",
			V2State:     "R",
			Config:      map[string]any{},
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		},
	}

	views := deps.projectSubscriptionsV2(context.Background(), legacyItems, false)
	if len(views) != 2 {
		t.Fatalf("views count = %d", len(views))
	}
	if views[0]["poster"] != "https://tmdb-img.mirror.test/t/p/w500/hunger_poster.jpg" ||
		views[0]["backdrop"] != "https://tmdb-img.mirror.test/t/p/w1280/hunger_backdrop.jpg" {
		t.Fatalf("legacy TMDB item not backfilled: %#v", views[0])
	}
	if views[1]["poster"] != "https://img1.doubanio.com/view/photo/s_ratio_poster/public/p999.jpg" {
		t.Fatalf("legacy Douban poster not backfilled: %#v", views[1])
	}
	if views[1]["backdrop"] != "https://tmdb-img.mirror.test/t/p/w1280/monkey_backdrop.jpg" {
		t.Fatalf("expected Douban subscription to supplement TMDB backdrop, got %#v", views[1])
	}
}

func TestEnrichNewSubscriptionConfigInitializesTVLackEpisode(t *testing.T) {
	globalSubscriptionArtworkMemo = &subscriptionArtworkMemo{
		entries: make(map[string]resolvedSubscriptionArtwork),
	}
	tmdbProvider := stubArtworkProvider{
		source: "themoviedb",
		details: map[string]metadata.Media{
			"tv:1396": {
				Source:      "themoviedb",
				ID:          "1396",
				TMDBID:      "1396",
				Type:        "tv",
				Title:       "绝命毒师",
				Year:        2008,
				PosterURL:   "https://image.tmdb.org/t/p/w500/bb.jpg",
				BackdropURL: "https://image.tmdb.org/t/p/original/bb-bg.jpg",
				SeasonInfo: []metadata.SeasonInfo{
					{SeasonNumber: 1, EpisodeCount: 7},
					{SeasonNumber: 2, EpisodeCount: 13},
				},
			},
		},
	}
	coord, err := metadata.NewCoordinator([]metadata.Provider{tmdbProvider}, metadata.Options{
		Cache:          metadata.NewMemoryCache(32),
		CacheTTL:       time.Minute,
		RequestTimeout: 3 * time.Second,
		MaxResults:     10,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	deps := Dependencies{Metadata: coord}

	season2 := 2
	cfg := map[string]any{}
	deps.enrichNewSubscriptionConfig(context.Background(), "themoviedb", "1396", "电视剧", "绝命毒师", "2008", &season2, cfg)
	if cfg["total_episode"] != 13 {
		t.Fatalf("total_episode = %#v, want 13", cfg["total_episode"])
	}
	if cfg["lack_episode"] != 13 {
		t.Fatalf("lack_episode = %#v, want 13", cfg["lack_episode"])
	}

	// Explicit lack_episode must not be overwritten.
	cfgExplicit := map[string]any{"lack_episode": 4}
	deps.enrichNewSubscriptionConfig(context.Background(), "themoviedb", "1396", "电视剧", "绝命毒师", "2008", &season2, cfgExplicit)
	if cfgExplicit["lack_episode"] != 4 {
		t.Fatalf("explicit lack_episode overwritten: %#v", cfgExplicit["lack_episode"])
	}
}

func TestSystemCacheImageRoutesTMDBThroughProxyHost(t *testing.T) {
	var proxyHits int
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits++
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxySrv.Close)

	kv := &memorySettingsKV{}
	_ = kv.SetSetting(context.Background(), "PROXY_HOST", proxySrv.URL, false)
	deps := Dependencies{UserConfigs: kv}

	rec := httptest.NewRecorder()
	deps.systemCacheImage(rec, httptest.NewRequest(
		http.MethodGet,
		"/api/v1/system/cache/image?url="+urlEscape("https://image.tmdb.org/t/p/w500/test.jpg"),
		nil,
	))
	if proxyHits == 0 {
		t.Fatalf("expected /system/cache/image for image.tmdb.org to route via PROXY_HOST, got 0 proxy hits (status=%d body=%s)", rec.Code, rec.Body.String())
	}
}
