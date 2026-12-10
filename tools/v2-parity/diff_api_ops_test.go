package main

import (
	"path/filepath"
	"testing"
)

func TestAPIOpsDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeQB := newOpsDiffFakeQBServer()
	defer fakeQB.Close()
	dlInput := opsDiffDownloadInput(fakeQB.URL())
	dlOut, err := opsDiffRunGoProbe(dlInput, fakeQB.URL(), "")
	if err != nil {
		t.Fatalf("opsDiffRunGoProbe(download) failed: %v", err)
	}
	if !dlOut.OK || len(dlOut.Results) != len(dlInput.Requests) {
		t.Fatalf("download results mismatch: ok=%v got=%d want=%d", dlOut.OK, len(dlOut.Results), len(dlInput.Requests))
	}

	sysInput := opsDiffSystemWriteInput()
	sysOut, err := opsDiffRunGoProbe(sysInput, "", "")
	if err != nil {
		t.Fatalf("opsDiffRunGoProbe(system_write) failed: %v", err)
	}
	if !sysOut.OK || len(sysOut.Results) != len(sysInput.Requests) {
		t.Fatalf("system_write results mismatch: ok=%v got=%d want=%d", sysOut.OK, len(sysOut.Results), len(sysInput.Requests))
	}

	fakeCC, err := newOpsDiffFakeCookieCloudServer()
	if err != nil {
		t.Fatalf("newOpsDiffFakeCookieCloudServer failed: %v", err)
	}
	defer fakeCC.Close()
	siteInput := opsDiffSiteWriteInput(fakeCC.URL())
	siteOut, err := opsDiffRunGoProbe(siteInput, "", fakeCC.URL())
	if err != nil {
		t.Fatalf("opsDiffRunGoProbe(site_write) failed: %v", err)
	}
	if !siteOut.OK || len(siteOut.Results) != len(siteInput.Requests) {
		t.Fatalf("site_write results mismatch: ok=%v got=%d want=%d", siteOut.OK, len(siteOut.Results), len(siteInput.Requests))
	}
}

func TestAPIOpsDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 ops differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "download", fn: evaluateAPIDownloadDifferential},
		{name: "system_write", fn: evaluateAPISystemWriteDifferential},
		{name: "site_write", fn: evaluateAPISiteWriteDifferential},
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
			t.Logf("Live V2-vs-Go Ops Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
