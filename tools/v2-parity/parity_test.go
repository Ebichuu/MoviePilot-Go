package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV2ParityManifestAgainstGoCodebase(t *testing.T) {
	t.Parallel()

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repoRoot, "tools", "v2-parity", "v2.15.6-parity-manifest.json")
	manifest, err := loadManifest(manifestPath)
	if err != nil {
		t.Fatalf("load parity manifest: %v", err)
	}

	requireV2 := v2ParityRequired()
	v2Root := detectV2Root(repoRoot, "")
	v2Python := strings.TrimSpace(os.Getenv("V2_PARITY_PYTHON"))

	report, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    v2Root,
		V2Python:  v2Python,
		RequireV2: requireV2,
	})
	if err != nil {
		t.Fatalf("evaluate parity: %v", err)
	}

	if requireV2 {
		if !report.Differential.Ran {
			t.Fatalf("V2_PARITY_REQUIRE is set, but live V2 differential did not run (reason: %s)", report.Differential.SkippedReason)
		}
		if report.CoverageSummary.LiveDomainsTotal == 0 {
			t.Fatalf("V2_PARITY_REQUIRE is set, but 0 live differential domains were registered")
		}
		if report.CoverageSummary.LiveDomainsAligned != report.CoverageSummary.LiveDomainsTotal {
			t.Errorf("expected all %d live differential domains ALIGNED, got %d aligned / %d diverged / %d skipped",
				report.CoverageSummary.LiveDomainsTotal,
				report.CoverageSummary.LiveDomainsAligned,
				report.CoverageSummary.LiveDomainsDiverged,
				report.CoverageSummary.LiveDomainsSkipped,
			)
		}
	}

	t.Logf("\n%s", formatParityReport(report))
	if report.Failed > 0 {
		for _, gap := range report.Gaps {
			t.Errorf("[%s] %s: %s", gap.Domain, gap.Item, gap.Detail)
		}
	}
}

func TestCoverageGovernanceStrictSeparation(t *testing.T) {
	t.Parallel()

	staticCounts := map[string]domainCounter{
		"workflow_events_exposed":  {Total: 26, Passed: 26},
		"workflow_events_emitted":  {Total: 26, Passed: 26},
		"workflow_actions":         {Total: 20, Passed: 20},
		"scheduled_tasks":          {Total: 13, Passed: 13},
		"system_settings_schema":   {Total: 14, Passed: 14},
		"system_settings_consumed": {Total: 14, Passed: 14},
		"site_signin":              {Total: 1, Passed: 1},
		"site_definitions":         {Total: 1, Passed: 1},
		"site_schemas":             {Total: 20, Passed: 20},
		"organizer_and_scrape":     {Total: 5, Passed: 5},
		"behavior_transfer":        {Total: 7, Passed: 7},
	}

	// 1. When live V2 differential is skipped, ZERO domains may be marked ALIGNED.
	skippedCov, skippedSum := buildDomainCoverage(staticCounts, DifferentialSummary{
		Ran:           false,
		SkippedReason: "v2-root not provided",
	})
	if skippedSum.LiveDomainsAligned != 0 {
		t.Fatalf("expected 0 ALIGNED domains when live V2 is skipped, got %d", skippedSum.LiveDomainsAligned)
	}
	if skippedSum.LiveDomainsSkipped != 2 {
		t.Fatalf("expected 2 skipped live domains, got %d", skippedSum.LiveDomainsSkipped)
	}
	for _, entry := range skippedCov {
		if entry.Status == CoverageAligned {
			t.Errorf("domain %q was marked ALIGNED despite live V2 differential being skipped", entry.Domain)
		}
		if entry.Status != CoverageUnverifiedInventory {
			t.Errorf("domain %q expected UNVERIFIED_INVENTORY when skipped, got %s", entry.Domain, entry.Status)
		}
	}

	skippedOut := formatParityReport(Report{
		TotalChecks:     147,
		Passed:          147,
		Differential:    DifferentialSummary{Ran: false, SkippedReason: "v2-root not provided"},
		Coverage:        skippedCov,
		CoverageSummary: skippedSum,
	})
	if strings.Contains(skippedOut, "passed (0 gaps)") {
		t.Errorf("stdout must never print misleading 'passed (0 gaps)' summary:\n%s", skippedOut)
	}
	if !strings.Contains(skippedOut, "Live V2-vs-Go Aligned Domains: 0/2") {
		t.Errorf("stdout missing 'Live V2-vs-Go Aligned Domains: 0/2':\n%s", skippedOut)
	}
	if !strings.Contains(skippedOut, "Unverified Inventory-Only Domains:") {
		t.Errorf("stdout missing 'Unverified Inventory-Only Domains:':\n%s", skippedOut)
	}

	// 2. Live V2 passing for transfer + extra pluggable domains, diverging for workflow:
	//    only passing live domains earn ALIGNED; static/behavioral domains stay UNVERIFIED_INVENTORY.
	liveCounts := make(map[string]domainCounter, len(staticCounts)+2)
	for k, v := range staticCounts {
		liveCounts[k] = v
	}
	liveCounts["diff_transfer"] = domainCounter{Total: 39, Passed: 39}
	liveCounts["diff_workflow"] = domainCounter{Total: 29, Passed: 28, Failed: 1}

	liveDiff := DifferentialSummary{
		Ran:           true,
		V2Version:     "v2.15.6",
		PythonVersion: "3.12.15",
		TotalCases:    68,
		PassedCases:   67,
		FailedCases:   1,
		TransferTotal: 39,
		TransferPass:  39,
		WorkflowTotal: 29,
		WorkflowPass:  28,
		WorkflowFail:  1,
	}
	extra := []LiveDiffDomainStat{
		{Domain: "diff_subscription", Ran: true, Total: 12, Passed: 12, Failed: 0},
		{Domain: "search", Ran: true, Total: 8, Passed: 8, Failed: 0},
		{Domain: "api", Ran: false, SkippedReason: "not yet enabled"},
	}

	liveCov, liveSum := buildDomainCoverage(liveCounts, liveDiff, extra...)
	if liveSum.LiveDomainsTotal != 5 || liveSum.LiveDomainsAligned != 3 || liveSum.LiveDomainsDiverged != 1 || liveSum.LiveDomainsSkipped != 1 {
		t.Fatalf("unexpected live summary: %+v", liveSum)
	}

	statusByDomain := make(map[string]CoverageStatus, len(liveCov))
	for _, entry := range liveCov {
		statusByDomain[entry.Domain] = entry.Status
	}
	if statusByDomain["transfer"] != CoverageAligned {
		t.Errorf("transfer expected ALIGNED, got %s", statusByDomain["transfer"])
	}
	if statusByDomain["subscription"] != CoverageAligned {
		t.Errorf("subscription expected ALIGNED, got %s", statusByDomain["subscription"])
	}
	if statusByDomain["search"] != CoverageAligned {
		t.Errorf("search expected ALIGNED, got %s", statusByDomain["search"])
	}
	if statusByDomain["workflow"] != CoverageDiverged {
		t.Errorf("workflow expected DIVERGED, got %s", statusByDomain["workflow"])
	}
	if statusByDomain["api"] != CoverageUnverifiedInventory {
		t.Errorf("api (skipped) expected UNVERIFIED_INVENTORY, got %s", statusByDomain["api"])
	}
	for staticDom := range staticCounts {
		if statusByDomain[staticDom] != CoverageUnverifiedInventory {
			t.Errorf("non-differential domain %q must stay UNVERIFIED_INVENTORY, got %s", staticDom, statusByDomain[staticDom])
		}
	}

	liveOut := formatParityReport(Report{
		TotalChecks:     215,
		Passed:          214,
		Failed:          1,
		Differential:    liveDiff,
		Coverage:        liveCov,
		CoverageSummary: liveSum,
	})
	if !strings.Contains(liveOut, "Live V2-vs-Go Aligned Domains: 3/5 (transfer: 39/39, subscription: 12/12, search: 8/8)") {
		t.Errorf("unexpected aligned line in live report:\n%s", liveOut)
	}
	if !strings.Contains(liveOut, "Live V2-vs-Go Diverged Domains: 1/5 (workflow: 28/29 passed, 1 failed)") {
		t.Errorf("unexpected diverged line in live report:\n%s", liveOut)
	}
}

func TestV2ParityRequireEnvEnforcement(t *testing.T) {
	t.Setenv("V2_PARITY_REQUIRE", "")
	if v2ParityRequired() {
		t.Fatalf("expected v2ParityRequired()=false when env is empty")
	}
	t.Setenv("V2_PARITY_REQUIRE", "0")
	if v2ParityRequired() {
		t.Fatalf("expected v2ParityRequired()=false when env is 0")
	}
	for _, truthy := range []string{"1", "true", "TRUE", "yes"} {
		t.Setenv("V2_PARITY_REQUIRE", truthy)
		if !v2ParityRequired() {
			t.Fatalf("expected v2ParityRequired()=true for %q", truthy)
		}
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := loadManifest(filepath.Join(repoRoot, "tools", "v2-parity", "v2.15.6-parity-manifest.json"))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	t.Setenv("V2_PARITY_REQUIRE", "1")
	if _, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    filepath.Join(t.TempDir(), "missing-v2-root"),
		RequireV2: v2ParityRequired(),
	}); err == nil {
		t.Fatalf("expected EvaluateWithOptions to fail when V2_PARITY_REQUIRE=1 and V2 root is missing")
	}
}
