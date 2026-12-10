package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAPISearchMediaDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	servers := newSearchMediaDiffFakeServers()
	defer servers.Close()

	searchInput, err := searchMediaDiffSearchInput(servers)
	if err != nil {
		t.Fatalf("searchMediaDiffSearchInput failed: %v", err)
	}
	searchOut, err := searchMediaDiffRunGoProbe(searchInput)
	if err != nil {
		t.Fatalf("searchMediaDiffRunGoProbe(search) failed: %v", err)
	}
	if !searchOut.OK || len(searchOut.Results) != len(searchInput.Requests) {
		t.Fatalf("search results mismatch: ok=%v got=%d want=%d", searchOut.OK, len(searchOut.Results), len(searchInput.Requests))
	}

	tmpDir := t.TempDir()
	scrapeFile := filepath.Join(tmpDir, "Dune.2021.2160p.WEB-DL.mkv")
	if err := os.WriteFile(scrapeFile, []byte("fake-video"), 0o644); err != nil {
		t.Fatalf("write fake video: %v", err)
	}
	mediaInput, err := searchMediaDiffMediaInput(servers, scrapeFile)
	if err != nil {
		t.Fatalf("searchMediaDiffMediaInput failed: %v", err)
	}
	mediaOut, err := searchMediaDiffRunGoProbe(mediaInput)
	if err != nil {
		t.Fatalf("searchMediaDiffRunGoProbe(media) failed: %v", err)
	}
	if !mediaOut.OK || len(mediaOut.Results) != len(mediaInput.Requests) {
		t.Fatalf("media results mismatch: ok=%v got=%d want=%d", mediaOut.OK, len(mediaOut.Results), len(mediaInput.Requests))
	}
}

func TestAPISearchMediaDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 search/media differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "search", fn: evaluateAPISearchDifferential},
		{name: "media", fn: evaluateAPIMediaDifferential},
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
			t.Logf("Live V2-vs-Go Search/Media Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
