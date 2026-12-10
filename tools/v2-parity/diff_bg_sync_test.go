package main

import (
	"path/filepath"
	"testing"
)

func TestBGSyncDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	// Flow 4 Go-only self-consistency check.
	fs := newBGSyncDiffNexusFixtureSet()
	defer fs.Close()

	siteInput := bgSyncDiffSiteInput(fs)
	siteOut, err := bgSyncDiffRunGoSiteSync(siteInput)
	if err != nil {
		t.Fatalf("bgSyncDiffRunGoSiteSync failed: %v", err)
	}
	if !siteOut.OK || len(siteOut.SigninResults) != len(siteInput.SigninCases) {
		t.Fatalf("site sync results mismatch: ok=%v got=%d want=%d", siteOut.OK, len(siteOut.SigninResults), len(siteInput.SigninCases))
	}
	if len(siteOut.DBUserData) < 3 {
		t.Fatalf("expected >= 3 persisted SiteUserData rows, got %d", len(siteOut.DBUserData))
	}

	// Flow 5 Go-only self-consistency check.
	embySrv := newBGSyncDiffFakeMediaServer("emby", "emby-self-01", "emby-self-admin")
	defer embySrv.Close()
	jfSrv := newBGSyncDiffFakeMediaServer("jellyfin", "jf-self-01", "jf-self-admin")
	defer jfSrv.Close()

	msOut, err := bgSyncDiffRunGoMediaServerSync(embySrv, jfSrv)
	if err != nil {
		t.Fatalf("bgSyncDiffRunGoMediaServerSync failed: %v", err)
	}
	if !msOut.OK || len(msOut.Phase1Items) == 0 || len(msOut.Phase2Items) == 0 || len(msOut.Phase3Items) == 0 {
		t.Fatalf("mediaserver sync results unexpected: ok=%v p1=%d p2=%d p3=%d",
			msOut.OK, len(msOut.Phase1Items), len(msOut.Phase2Items), len(msOut.Phase3Items))
	}
}

func TestBGSyncDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 background sync differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "site_sync", fn: evaluateBGSiteSyncDifferential},
		{name: "mediaserver_sync", fn: evaluateBGMediaServerSyncDifferential},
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
			t.Logf("Live V2-vs-Go Background Sync Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
