package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubSearchDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fixtures := defaultSubSearchDiffFixtures()
	got, err := runGoSubSearchDifferential(fixtures)
	if err != nil {
		t.Fatalf("runGoSubSearchDifferential failed: %v", err)
	}
	if !got.OK {
		t.Fatalf("expected Go sub/search differential output OK=true")
	}
	if len(got.SeasonEpisodeResults) != len(fixtures.SeasonEpisodeCases) {
		t.Errorf("season_episode results=%d, want %d", len(got.SeasonEpisodeResults), len(fixtures.SeasonEpisodeCases))
	}
	if len(got.MatchTorrentResults) != len(fixtures.MatchTorrentCases) {
		t.Errorf("match_torrent results=%d, want %d", len(got.MatchTorrentResults), len(fixtures.MatchTorrentCases))
	}
	if len(got.FilterGroupResults) != len(fixtures.FilterGroupCases) {
		t.Errorf("filter_group results=%d, want %d", len(got.FilterGroupResults), len(fixtures.FilterGroupCases))
	}
	if len(got.BestVersionResults) != len(fixtures.BestVersionCases) {
		t.Errorf("best_version results=%d, want %d", len(got.BestVersionResults), len(fixtures.BestVersionCases))
	}
	if len(got.TVBestVersionResults) != len(fixtures.TVBestVersionCases) {
		t.Errorf("tv_best_version results=%d, want %d", len(got.TVBestVersionResults), len(fixtures.TVBestVersionCases))
	}
	if len(got.PromoResults) != len(fixtures.PromoCases) {
		t.Errorf("promo results=%d, want %d", len(got.PromoResults), len(fixtures.PromoCases))
	}
	if len(got.SortResults) != len(fixtures.SortCases) {
		t.Errorf("sort results=%d, want %d", len(got.SortResults), len(fixtures.SortCases))
	}
}

func TestSubSearchDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	requireV2 := strings.TrimSpace(os.Getenv("V2_PARITY_REQUIRE")) != "" &&
		strings.TrimSpace(os.Getenv("V2_PARITY_REQUIRE")) != "0" &&
		!strings.EqualFold(strings.TrimSpace(os.Getenv("V2_PARITY_REQUIRE")), "false")

	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if requireV2 {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 differential tests)")
	}

	type diffGap struct {
		domain string
		item   string
		detail string
	}
	var gaps []diffGap
	stats, err := evaluateSubSearchDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if !ok {
			gaps = append(gaps, diffGap{domain: domain, item: item, detail: detail})
		}
	})
	if err != nil {
		t.Fatalf("evaluateSubSearchDifferential failed: %v", err)
	}

	for _, st := range stats {
		t.Logf("[%s] %d/%d passed (%d failed)", st.Domain, st.Passed, st.Total, st.Failed)
	}
	for _, g := range gaps {
		t.Errorf("[%s] %s: %s", g.domain, g.item, g.detail)
	}
}
