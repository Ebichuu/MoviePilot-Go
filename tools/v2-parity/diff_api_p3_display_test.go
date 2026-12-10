package main

import (
	"path/filepath"
	"testing"
)

func TestAPIP3DisplayDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	servers := newP3DisplayDiffFakeServers()
	defer servers.Close()

	recInput, err := p3DisplayDiffRecommendDiscoverInput(servers)
	if err != nil {
		t.Fatalf("p3DisplayDiffRecommendDiscoverInput failed: %v", err)
	}
	recOut, err := p3DisplayDiffRunGoProbe(recInput)
	if err != nil {
		t.Fatalf("p3DisplayDiffRunGoProbe(recommend_discover) failed: %v", err)
	}
	if !recOut.OK || len(recOut.Results) != len(recInput.Requests) {
		t.Fatalf("recommend_discover results mismatch: ok=%v got=%d want=%d", recOut.OK, len(recOut.Results), len(recInput.Requests))
	}

	tcInput, _, err := p3DisplayDiffTorrentCacheInput(servers)
	if err != nil {
		t.Fatalf("p3DisplayDiffTorrentCacheInput failed: %v", err)
	}
	tcOut, err := p3DisplayDiffRunGoProbe(tcInput)
	if err != nil {
		t.Fatalf("p3DisplayDiffRunGoProbe(torrent_cache) failed: %v", err)
	}
	if !tcOut.OK || len(tcOut.Results) != len(tcInput.Requests) {
		t.Fatalf("torrent_cache results mismatch: ok=%v got=%d want=%d", tcOut.OK, len(tcOut.Results), len(tcInput.Requests))
	}

	plugInput, err := p3DisplayDiffPluginInput()
	if err != nil {
		t.Fatalf("p3DisplayDiffPluginInput failed: %v", err)
	}
	plugOut, err := p3DisplayDiffRunGoProbe(plugInput)
	if err != nil {
		t.Fatalf("p3DisplayDiffRunGoProbe(plugin) failed: %v", err)
	}
	if !plugOut.OK || len(plugOut.Results) != len(plugInput.Requests) {
		t.Fatalf("plugin results mismatch: ok=%v got=%d want=%d", plugOut.OK, len(plugOut.Results), len(plugInput.Requests))
	}
}

func TestAPIP3DisplayDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 P3 display differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "recommend_discover", fn: evaluateAPIRecommendDiscoverDifferential},
		{name: "torrent_cache", fn: evaluateAPITorrentCacheDifferential},
		{name: "plugin", fn: evaluateAPIPluginDifferential},
	}

	for _, suite := range suites {
		t.Run(suite.name, func(t *testing.T) {
			type mismatch struct {
				domain string
				item   string
				detail string
			}
			var mismatches []mismatch
			stats, err := suite.fn(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
				if ok {
					t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
					return
				}
				mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
			})
			if err != nil {
				t.Fatalf("evaluate %s failed: %v", suite.name, err)
			}
			t.Logf("Live V2-vs-Go P3 Display Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
