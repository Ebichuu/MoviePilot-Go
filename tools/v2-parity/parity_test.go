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

	// 1. When live V2 differential is skipped, ZERO domains may be marked ALIGNED
	//    and all 5 registered live domains appear as UNVERIFIED_INVENTORY in order.
	skippedCov, skippedSum := buildDomainCoverage(staticCounts, DifferentialSummary{
		Ran:           false,
		SkippedReason: "v2-root not provided",
	})
	if skippedSum.LiveDomainsAligned != 0 {
		t.Fatalf("expected 0 ALIGNED domains when live V2 is skipped, got %d", skippedSum.LiveDomainsAligned)
	}
	if skippedSum.LiveDomainsTotal != 5 || skippedSum.LiveDomainsSkipped != 5 {
		t.Fatalf("expected 5/5 skipped live domains, got total=%d skipped=%d", skippedSum.LiveDomainsTotal, skippedSum.LiveDomainsSkipped)
	}
	expectedLiveOrder := []string{"transfer", "workflow", "subscription", "search", "api"}
	var gotSkippedLive []string
	for _, entry := range skippedCov {
		if entry.Status == CoverageAligned {
			t.Errorf("domain %q was marked ALIGNED despite live V2 differential being skipped", entry.Domain)
		}
		if entry.Status != CoverageUnverifiedInventory {
			t.Errorf("domain %q expected UNVERIFIED_INVENTORY when skipped, got %s", entry.Domain, entry.Status)
		}
		if entry.Kind == VerificationLiveDifferential {
			gotSkippedLive = append(gotSkippedLive, entry.Domain)
		}
	}
	if strings.Join(gotSkippedLive, ",") != strings.Join(expectedLiveOrder, ",") {
		t.Errorf("skipped live domain order = %v, want %v", gotSkippedLive, expectedLiveOrder)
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
	if !strings.Contains(skippedOut, "Live V2-vs-Go Aligned Domains: 0/5") {
		t.Errorf("stdout missing 'Live V2-vs-Go Aligned Domains: 0/5':\n%s", skippedOut)
	}
	if !strings.Contains(skippedOut, "Unverified Inventory-Only Domains:") {
		t.Errorf("stdout missing 'Unverified Inventory-Only Domains:':\n%s", skippedOut)
	}

	// 2. Live V2 passing for transfer + subscription + search, diverging for workflow,
	//    skipped for api: only passing live domains earn ALIGNED; static/behavioral
	//    domains stay UNVERIFIED_INVENTORY and diff_* check domains never leak.
	liveCounts := make(map[string]domainCounter, len(staticCounts)+5)
	for k, v := range staticCounts {
		liveCounts[k] = v
	}
	liveCounts["diff_transfer"] = domainCounter{Total: 39, Passed: 39}
	liveCounts["diff_workflow"] = domainCounter{Total: 29, Passed: 28, Failed: 1}
	liveCounts["diff_subscription"] = domainCounter{Total: 12, Passed: 12}
	liveCounts["diff_search"] = domainCounter{Total: 8, Passed: 8}
	liveCounts["diff_api"] = domainCounter{Total: 26, Passed: 15, Failed: 11}

	liveDiff := DifferentialSummary{
		Ran:               true,
		V2Version:         "v2.15.6",
		PythonVersion:     "3.12.15",
		TotalCases:        88,
		PassedCases:       87,
		FailedCases:       1,
		TransferTotal:     39,
		TransferPass:      39,
		WorkflowTotal:     29,
		WorkflowPass:      28,
		WorkflowFail:      1,
		SubscriptionTotal: 12,
		SubscriptionPass:  12,
		SearchTotal:       8,
		SearchPass:        8,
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
	for _, leaked := range []string{"diff_transfer", "diff_workflow", "diff_subscription", "diff_search", "diff_api"} {
		if _, exists := statusByDomain[leaked]; exists {
			t.Errorf("live diff check domain %q leaked into coverage table", leaked)
		}
	}
	for staticDom := range staticCounts {
		if statusByDomain[staticDom] != CoverageUnverifiedInventory {
			t.Errorf("non-differential domain %q must stay UNVERIFIED_INVENTORY, got %s", staticDom, statusByDomain[staticDom])
		}
	}

	liveOut := formatParityReport(Report{
		TotalChecks:     235,
		Passed:          234,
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

	// 3. All 5 registered domains populated directly via DifferentialSummary without extraLive.
	allFiveDiff := DifferentialSummary{
		Ran:               true,
		V2Version:         "v2.15.6",
		PythonVersion:     "3.12.15",
		TotalCases:        172,
		PassedCases:       150,
		FailedCases:       22,
		TransferTotal:     39,
		TransferPass:      39,
		WorkflowTotal:     29,
		WorkflowPass:      29,
		SubscriptionTotal: 56,
		SubscriptionPass:  45,
		SubscriptionFail:  11,
		SearchTotal:       22,
		SearchPass:        22,
		APITotal:          26,
		APIPass:           15,
		APIFail:           11,
	}
	allFiveCov, allFiveSum := buildDomainCoverage(liveCounts, allFiveDiff)
	if allFiveSum.LiveDomainsTotal != 5 || allFiveSum.LiveDomainsAligned != 3 || allFiveSum.LiveDomainsDiverged != 2 || allFiveSum.LiveDomainsSkipped != 0 {
		t.Fatalf("unexpected 5-domain summary: %+v", allFiveSum)
	}
	if strings.Join(allFiveSum.AlignedDomains, ",") != "transfer,workflow,search" {
		t.Errorf("aligned domains = %v, want [transfer workflow search]", allFiveSum.AlignedDomains)
	}
	if strings.Join(allFiveSum.DivergedDomains, ",") != "subscription,api" {
		t.Errorf("diverged domains = %v, want [subscription api]", allFiveSum.DivergedDomains)
	}
	if len(allFiveCov) == 0 {
		t.Fatalf("expected non-empty coverage table")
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

	// Missing V2 root without RequireV2 must report 0/5 aligned and all 5 live domains as UNVERIFIED_INVENTORY.
	t.Setenv("V2_PARITY_REQUIRE", "0")
	missingRep, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    filepath.Join(t.TempDir(), "missing-v2-root"),
		RequireV2: false,
	})
	if err != nil {
		t.Fatalf("expected EvaluateWithOptions without RequireV2 to succeed when V2 root is missing: %v", err)
	}
	if missingRep.CoverageSummary.LiveDomainsTotal != 5 ||
		missingRep.CoverageSummary.LiveDomainsAligned != 0 ||
		missingRep.CoverageSummary.LiveDomainsSkipped != 5 {
		t.Fatalf("unexpected missing-V2 coverage summary: %+v", missingRep.CoverageSummary)
	}
	missingOut := formatParityReport(missingRep)
	if !strings.Contains(missingOut, "Live V2-vs-Go Aligned Domains: 0/5") {
		t.Errorf("missing expected 0/5 aligned header:\n%s", missingOut)
	}
	for _, dom := range []string{"transfer", "workflow", "subscription", "search", "api"} {
		found := false
		for _, entry := range missingRep.Coverage {
			if entry.Domain == dom {
				found = true
				if entry.Status != CoverageUnverifiedInventory {
					t.Errorf("domain %q expected UNVERIFIED_INVENTORY when V2 root missing, got %s", dom, entry.Status)
				}
			}
		}
		if !found {
			t.Errorf("expected live domain %q in Coverage Matrix when V2 root missing", dom)
		}
	}
}
