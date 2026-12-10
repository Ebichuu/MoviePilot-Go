package main

import (
	"path/filepath"
	"testing"
)

func TestAPIDashSiteDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeQB := newDashSiteDiffFakeQBServer()
	defer fakeQB.Close()
	fakeJF := newDashSiteDiffFakeJellyfinServer()
	defer fakeJF.Close()

	dashInput := dashSiteDiffDashboardInput(fakeQB.URL(), fakeJF.URL())
	dashOut, err := dashSiteDiffRunGoProbe(dashInput, fakeQB.URL())
	if err != nil {
		t.Fatalf("dashSiteDiffRunGoProbe(dashboard) failed: %v", err)
	}
	if !dashOut.OK || len(dashOut.Results) != len(dashInput.Requests) {
		t.Fatalf("dashboard results mismatch: ok=%v got=%d want=%d", dashOut.OK, len(dashOut.Results), len(dashInput.Requests))
	}

	fakeSite := newDashSiteDiffFakeNexusPHPServer()
	defer fakeSite.Close()

	siteInput := dashSiteDiffSiteReadInput(fakeSite.URL())
	siteOut, err := dashSiteDiffRunGoProbe(siteInput, "")
	if err != nil {
		t.Fatalf("dashSiteDiffRunGoProbe(site_read) failed: %v", err)
	}
	if !siteOut.OK || len(siteOut.Results) != len(siteInput.Requests) {
		t.Fatalf("site_read results mismatch: ok=%v got=%d want=%d", siteOut.OK, len(siteOut.Results), len(siteInput.Requests))
	}
}

func TestAPIDashSiteDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 dashboard/site_read differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "dashboard", fn: evaluateAPIDashboardDifferential},
		{name: "site_read", fn: evaluateAPISiteReadDifferential},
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
			t.Logf("Live V2-vs-Go Dash/Site Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
