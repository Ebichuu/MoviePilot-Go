package httpapi

import "testing"

// TestMetadataMatchSource 覆盖元数据来源到匹配键的映射。
func TestMetadataMatchSource(t *testing.T) {
	cases := map[string]string{
		"themoviedb": "tmdbid",
		"tmdb":       "tmdbid",
		"douban":     "doubanid",
		"bangumi":    "bangumiid",
		"anilist":    "anilistid",
		"":           "unknown",
		"TMDB":       "unknown",
	}
	for source, want := range cases {
		if got := metadataMatchSource(source); got != want {
			t.Fatalf("metadataMatchSource(%q) = %q, want %q", source, got, want)
		}
	}
}
