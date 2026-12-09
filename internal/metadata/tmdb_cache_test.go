package metadata

import (
	"context"
	"testing"
	"time"
)

func TestCoordinatorTMDBCacheTrackingAndEviction(t *testing.T) {
	provider := &stubProvider{
		name: "themoviedb",
		items: []Media{
			{
				Source:    "themoviedb",
				ID:        "693134",
				TMDBID:    "693134",
				Type:      "movie",
				Title:     "沙丘2",
				Year:      2024,
				PosterURL: "/dune2.jpg",
			},
		},
		detail: Media{
			Source:    "themoviedb",
			ID:        "tv:1396",
			TMDBID:    "1396",
			Type:      "tv",
			Title:     "绝命毒师",
			Year:      2008,
			PosterURL: "/bb.jpg",
		},
	}

	memCache := NewMemoryCache(16)
	coord := newTestCoordinator(t, []Provider{provider}, Options{
		Cache:          memCache,
		CacheTTL:       time.Hour,
		RequestTimeout: time.Second,
		MaxResults:     10,
	})

	ctx := context.Background()
	if _, _, err := coord.Recognize(ctx, Query{Keyword: "沙丘2", Type: "movie", Year: 2024}); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.Detail(ctx, "themoviedb", "tv:1396"); err != nil {
		t.Fatal(err)
	}

	// 模拟一条未识别搜索记录（结果为空）。
	provider.items = nil
	if _, err := coord.Search(ctx, Query{Keyword: "不存在的神秘测试片名", Type: "movie"}); err != nil {
		t.Fatal(err)
	}

	snap := coord.ListTMDBCache()
	if snap.Count != 3 || snap.Recognized != 2 || snap.Unrecognized != 1 {
		t.Fatalf("unexpected snapshot stats: %+v", snap)
	}

	// 确认缓存已命中（恢复 items 后搜索同一关键词不会触发第二次调用）。
	callsBefore := provider.searchCalls.Load()
	provider.items = []Media{{Source: "themoviedb", ID: "693134", TMDBID: "693134", Type: "movie", Title: "沙丘2（新）", Year: 2024}}
	if _, err := coord.Search(ctx, Query{Keyword: "沙丘2", Type: "movie", Year: 2024}); err != nil {
		t.Fatal(err)
	}
	if provider.searchCalls.Load() != callsBefore {
		t.Fatalf("expected underlying cache hit before DeleteTMDBCache")
	}

	// 删除单条缓存后，底层 MemoryCache 同步失效，再次搜索会重新命中上游 Provider。
	removed, err := coord.DeleteTMDBCache(ctx, "[电影] 沙丘2 (2024)")
	if err != nil || !removed {
		t.Fatalf("DeleteTMDBCache = (%v, %v)", removed, err)
	}
	res, err := coord.Search(ctx, Query{Keyword: "沙丘2", Type: "movie", Year: 2024})
	if err != nil {
		t.Fatal(err)
	}
	if provider.searchCalls.Load() != callsBefore+1 || len(res.Matches) != 1 || res.Matches[0].Media.Title != "沙丘2（新）" {
		t.Fatalf("expected fresh provider call after DeleteTMDBCache, calls=%d matches=%#v", provider.searchCalls.Load(), res.Matches)
	}

	// 清空全部缓存。
	cleared, err := coord.ClearTMDBCache(ctx)
	if err != nil || cleared != 3 {
		t.Fatalf("ClearTMDBCache = (%d, %v), want 3", cleared, err)
	}
	if after := coord.ListTMDBCache(); after.Count != 0 || len(after.Data) != 0 {
		t.Fatalf("expected empty snapshot after clear, got %+v", after)
	}
}
