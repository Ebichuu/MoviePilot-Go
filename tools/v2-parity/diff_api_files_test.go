package main

import (
	"path/filepath"
	"testing"
)

func TestAPIFilesDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	suites := []struct {
		name      string
		scenarios []filesDiffScenario
	}{
		{name: "history", scenarios: filesDiffHistoryScenarios()},
		{name: "storage", scenarios: filesDiffStorageScenarios()},
		{name: "transfer", scenarios: filesDiffTransferScenarios()},
	}
	for _, suite := range suites {
		suite := suite
		t.Run(suite.name, func(t *testing.T) {
			t.Parallel()
			input := filesDiffProbeInput{
				APIToken:  filesDiffAPIToken,
				Scenarios: suite.scenarios,
			}
			got, err := runGoFilesDifferential(input)
			if err != nil {
				t.Fatalf("runGoFilesDifferential(%s) failed: %v", suite.name, err)
			}
			if !got.OK {
				t.Fatalf("expected OK=true for %s", suite.name)
			}
			wantCount := 0
			for _, sc := range suite.scenarios {
				wantCount += len(sc.Requests)
			}
			if len(got.Results) != wantCount {
				t.Fatalf("%s: got %d responses, want %d", suite.name, len(got.Results), wantCount)
			}
		})
	}
}

func TestAPIFilesHistoryDifferentialAgainstLiveV2(t *testing.T) {
	runFilesLiveV2Test(t, evaluateAPIHistoryDifferential)
}

func TestAPIFilesStorageDifferentialAgainstLiveV2(t *testing.T) {
	runFilesLiveV2Test(t, evaluateAPIStorageDifferential)
}

func TestAPIFilesTransferDifferentialAgainstLiveV2(t *testing.T) {
	runFilesLiveV2Test(t, evaluateAPITransferDifferential)
}

func runFilesLiveV2Test(
	t *testing.T,
	eval func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error),
) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 file-mutating API differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch

	stats, err := eval(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("live V2 differential failed: %v", err)
	}

	t.Logf("Live V2-vs-Go File-Mutating API Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}
