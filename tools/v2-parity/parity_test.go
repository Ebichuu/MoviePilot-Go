package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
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
		if report.CoverageSummary.LiveDomainsTotal != 30 {
			t.Fatalf("V2_PARITY_REQUIRE is set, expected 30 registered live differential domains, got %d", report.CoverageSummary.LiveDomainsTotal)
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
	//    and all 30 registered live domains appear as UNVERIFIED_INVENTORY in order.
	skippedCov, skippedSum := buildDomainCoverage(staticCounts, DifferentialSummary{
		Ran:           false,
		SkippedReason: "v2-root not provided",
	})
	if skippedSum.LiveDomainsAligned != 0 {
		t.Fatalf("expected 0 ALIGNED domains when live V2 is skipped, got %d", skippedSum.LiveDomainsAligned)
	}
	if skippedSum.LiveDomainsTotal != 30 || skippedSum.LiveDomainsSkipped != 30 {
		t.Fatalf("expected 30/30 skipped live domains, got total=%d skipped=%d", skippedSum.LiveDomainsTotal, skippedSum.LiveDomainsSkipped)
	}
	expectedLiveOrder := []string{
		"transfer", "workflow", "subscription", "search", "api",
		"api_auth", "api_history", "api_storage", "api_transfer",
		"api_download", "api_system_write", "api_site_write", "api_users_mfa",
		"api_subscribe", "api_workflow", "api_search", "api_media",
		"api_message_webhook", "api_mediaserver", "api_dashboard", "api_site_read",
		"api_recommend_discover", "api_torrent_cache", "api_plugin", "api_system_read",
		"bg_download_transfer", "bg_subscribe_refresh_rss", "bg_delete_linkage",
		"bg_site_sync", "bg_mediaserver_sync",
	}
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
	if !strings.Contains(skippedOut, "Live V2-vs-Go Aligned Domains: 0/30") {
		t.Errorf("stdout missing 'Live V2-vs-Go Aligned Domains: 0/30':\n%s", skippedOut)
	}
	if !strings.Contains(skippedOut, "Unverified Inventory-Only Domains:") {
		t.Errorf("stdout missing 'Unverified Inventory-Only Domains:':\n%s", skippedOut)
	}

	// 2. Live V2 passing for transfer + subscription + search, diverging for workflow,
	//    skipped for api and the remaining 25 registered suites: only passing live domains
	//    earn ALIGNED; static/behavioral domains stay UNVERIFIED_INVENTORY and diff_*
	//    check domains never leak.
	liveCounts := make(map[string]domainCounter, len(staticCounts)+30)
	for k, v := range staticCounts {
		liveCounts[k] = v
	}
	liveCounts["diff_transfer"] = domainCounter{Total: 39, Passed: 39}
	liveCounts["diff_workflow"] = domainCounter{Total: 29, Passed: 28, Failed: 1}
	liveCounts["diff_subscription"] = domainCounter{Total: 12, Passed: 12}
	liveCounts["diff_search"] = domainCounter{Total: 8, Passed: 8}
	liveCounts["diff_api"] = domainCounter{Total: 26, Passed: 15, Failed: 11}
	liveCounts["diff_api_auth"] = domainCounter{Total: 312, Passed: 312}
	liveCounts["diff_api_history"] = domainCounter{Total: 20, Passed: 20}
	liveCounts["diff_api_storage"] = domainCounter{Total: 30, Passed: 30}
	liveCounts["diff_api_transfer"] = domainCounter{Total: 32, Passed: 32}
	liveCounts["diff_api_download"] = domainCounter{Total: 20, Passed: 20}
	liveCounts["diff_api_system_write"] = domainCounter{Total: 25, Passed: 25}
	liveCounts["diff_api_site_write"] = domainCounter{Total: 27, Passed: 27}
	liveCounts["diff_api_users_mfa"] = domainCounter{Total: 79, Passed: 79}
	liveCounts["diff_api_subscribe"] = domainCounter{Total: 68, Passed: 68}
	liveCounts["diff_api_workflow"] = domainCounter{Total: 42, Passed: 42}
	liveCounts["diff_api_search"] = domainCounter{Total: 18, Passed: 18}
	liveCounts["diff_api_media"] = domainCounter{Total: 52, Passed: 52}
	liveCounts["diff_api_message_webhook"] = domainCounter{Total: 32, Passed: 32}
	liveCounts["diff_api_mediaserver"] = domainCounter{Total: 28, Passed: 28}
	liveCounts["diff_api_dashboard"] = domainCounter{Total: 24, Passed: 24}
	liveCounts["diff_api_site_read"] = domainCounter{Total: 31, Passed: 31}
	liveCounts["diff_api_recommend_discover"] = domainCounter{Total: 40, Passed: 40}
	liveCounts["diff_api_torrent_cache"] = domainCounter{Total: 12, Passed: 12}
	liveCounts["diff_api_plugin"] = domainCounter{Total: 38, Passed: 38}
	liveCounts["diff_api_system_read"] = domainCounter{Total: 70, Passed: 70}
	liveCounts["diff_bg_download_transfer"] = domainCounter{Total: 14, Passed: 14}
	liveCounts["diff_bg_subscribe_refresh_rss"] = domainCounter{Total: 11, Passed: 11}
	liveCounts["diff_bg_delete_linkage"] = domainCounter{Total: 9, Passed: 9}
	liveCounts["diff_bg_site_sync"] = domainCounter{Total: 13, Passed: 13}
	liveCounts["diff_bg_mediaserver_sync"] = domainCounter{Total: 38, Passed: 38}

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
	if liveSum.LiveDomainsTotal != 30 || liveSum.LiveDomainsAligned != 3 || liveSum.LiveDomainsDiverged != 1 || liveSum.LiveDomainsSkipped != 26 {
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
	for _, leaked := range []string{
		"diff_transfer", "diff_workflow", "diff_subscription", "diff_search", "diff_api",
		"diff_api_auth", "diff_api_history", "diff_api_storage", "diff_api_transfer",
		"diff_api_download", "diff_api_system_write", "diff_api_site_write", "diff_api_users_mfa",
		"diff_api_subscribe", "diff_api_workflow", "diff_api_search", "diff_api_media",
		"diff_api_message_webhook", "diff_api_mediaserver", "diff_api_dashboard", "diff_api_site_read",
		"diff_api_recommend_discover", "diff_api_torrent_cache", "diff_api_plugin", "diff_api_system_read",
		"diff_bg_download_transfer", "diff_bg_subscribe_refresh_rss", "diff_bg_delete_linkage",
		"diff_bg_site_sync", "diff_bg_mediaserver_sync",
	} {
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
	if !strings.Contains(liveOut, "Live V2-vs-Go Aligned Domains: 3/30 (transfer: 39/39, subscription: 12/12, search: 8/8)") {
		t.Errorf("unexpected aligned line in live report:\n%s", liveOut)
	}
	if !strings.Contains(liveOut, "Live V2-vs-Go Diverged Domains: 1/30 (workflow: 28/29 passed, 1 failed)") {
		t.Errorf("unexpected diverged line in live report:\n%s", liveOut)
	}

	// 3. All 30 registered domains populated directly via DifferentialSummary without extraLive.
	allThirtyDiff := DifferentialSummary{
		Ran:                        true,
		V2Version:                  "v2.15.6",
		PythonVersion:              "3.12.15",
		TotalCases:                 1257,
		PassedCases:                1235,
		FailedCases:                22,
		TransferTotal:              39,
		TransferPass:               39,
		WorkflowTotal:              29,
		WorkflowPass:               29,
		SubscriptionTotal:          56,
		SubscriptionPass:           45,
		SubscriptionFail:           11,
		SearchTotal:                22,
		SearchPass:                 22,
		APITotal:                   26,
		APIPass:                    15,
		APIFail:                    11,
		APIAuthTotal:               312,
		APIAuthPass:                312,
		APIHistoryTotal:            20,
		APIHistoryPass:             20,
		APIStorageTotal:            30,
		APIStoragePass:             30,
		APITransferTotal:           32,
		APITransferPass:            32,
		APIDownloadTotal:           20,
		APIDownloadPass:            20,
		APISystemWriteTotal:        25,
		APISystemWritePass:         25,
		APISiteWriteTotal:          27,
		APISiteWritePass:           27,
		APIUsersMFATotal:           79,
		APIUsersMFAPass:            79,
		APISubscribeTotal:          68,
		APISubscribePass:           68,
		APIWorkflowTotal:           42,
		APIWorkflowPass:            42,
		APISearchTotal:             18,
		APISearchPass:              18,
		APIMediaTotal:              52,
		APIMediaPass:               52,
		APIMessageWebhookTotal:     32,
		APIMessageWebhookPass:      32,
		APIMediaServerTotal:        28,
		APIMediaServerPass:         28,
		APIDashboardTotal:          24,
		APIDashboardPass:           24,
		APISiteReadTotal:           31,
		APISiteReadPass:            31,
		APIRecommendDiscoverTotal:  40,
		APIRecommendDiscoverPass:   40,
		APITorrentCacheTotal:       12,
		APITorrentCachePass:        12,
		APIPluginTotal:             38,
		APIPluginPass:              38,
		APISystemReadTotal:         70,
		APISystemReadPass:          70,
		BGDownloadTransferTotal:    14,
		BGDownloadTransferPass:     14,
		BGSubscribeRefreshRSSTotal: 11,
		BGSubscribeRefreshRSSPass:  11,
		BGDeleteLinkageTotal:       9,
		BGDeleteLinkagePass:        9,
		BGSiteSyncTotal:            13,
		BGSiteSyncPass:             13,
		BGMediaServerSyncTotal:     38,
		BGMediaServerSyncPass:      38,
	}
	allThirtyCov, allThirtySum := buildDomainCoverage(liveCounts, allThirtyDiff)
	if allThirtySum.LiveDomainsTotal != 30 || allThirtySum.LiveDomainsAligned != 28 || allThirtySum.LiveDomainsDiverged != 2 || allThirtySum.LiveDomainsSkipped != 0 {
		t.Fatalf("unexpected 30-domain summary: %+v", allThirtySum)
	}
	wantAligned := "transfer,workflow,search,api_auth,api_history,api_storage,api_transfer,api_download,api_system_write,api_site_write,api_users_mfa,api_subscribe,api_workflow,api_search,api_media,api_message_webhook,api_mediaserver,api_dashboard,api_site_read,api_recommend_discover,api_torrent_cache,api_plugin,api_system_read,bg_download_transfer,bg_subscribe_refresh_rss,bg_delete_linkage,bg_site_sync,bg_mediaserver_sync"
	if strings.Join(allThirtySum.AlignedDomains, ",") != wantAligned {
		t.Errorf("aligned domains = %v, want [%s]", allThirtySum.AlignedDomains, wantAligned)
	}
	if strings.Join(allThirtySum.DivergedDomains, ",") != "subscription,api" {
		t.Errorf("diverged domains = %v, want [subscription api]", allThirtySum.DivergedDomains)
	}
	if len(allThirtyCov) == 0 {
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

	// Missing V2 root without RequireV2 must report 0/30 aligned and all 30 live domains as UNVERIFIED_INVENTORY.
	t.Setenv("V2_PARITY_REQUIRE", "0")
	missingRep, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    filepath.Join(t.TempDir(), "missing-v2-root"),
		RequireV2: false,
	})
	if err != nil {
		t.Fatalf("expected EvaluateWithOptions without RequireV2 to succeed when V2 root is missing: %v", err)
	}
	if missingRep.CoverageSummary.LiveDomainsTotal != 30 ||
		missingRep.CoverageSummary.LiveDomainsAligned != 0 ||
		missingRep.CoverageSummary.LiveDomainsSkipped != 30 {
		t.Fatalf("unexpected missing-V2 coverage summary: %+v", missingRep.CoverageSummary)
	}
	missingOut := formatParityReport(missingRep)
	if !strings.Contains(missingOut, "Live V2-vs-Go Aligned Domains: 0/30") {
		t.Errorf("missing expected 0/30 aligned header:\n%s", missingOut)
	}
	for _, dom := range []string{
		"transfer", "workflow", "subscription", "search", "api",
		"api_auth", "api_history", "api_storage", "api_transfer",
		"api_download", "api_system_write", "api_site_write", "api_users_mfa",
		"api_subscribe", "api_workflow", "api_search", "api_media",
		"api_message_webhook", "api_mediaserver", "api_dashboard", "api_site_read",
		"api_recommend_discover", "api_torrent_cache", "api_plugin", "api_system_read",
		"bg_download_transfer", "bg_subscribe_refresh_rss", "bg_delete_linkage",
		"bg_site_sync", "bg_mediaserver_sync",
	} {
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

func TestDocumentedParityConditions(t *testing.T) {
	t.Parallel()

	conds := documentedParityConditions()
	if len(conds) == 0 {
		t.Fatalf("documentedParityConditions() returned empty slice")
	}

	registeredLive := make(map[string]struct{}, len(registeredLiveDiffDomains))
	for _, spec := range registeredLiveDiffDomains {
		registeredLive[spec.Domain] = struct{}{}
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	parityDir := filepath.Join(repoRoot, "tools", "v2-parity")
	lineCountCache := make(map[string]int)
	seen := make(map[string]struct{}, len(conds))

	for i, c := range conds {
		if _, ok := registeredLive[c.Domain]; !ok {
			t.Errorf("condition[%d] domain %q is not a registered live differential domain", i, c.Domain)
		}
		if !isValidParityConditionCategory(c.Category) {
			t.Errorf("condition[%d] (%s / %s) has invalid category %q", i, c.Domain, c.Case, c.Category)
		}
		if strings.TrimSpace(c.Case) == "" {
			t.Errorf("condition[%d] (%s) has empty Case", i, c.Domain)
		}
		if strings.TrimSpace(c.V2Behavior) == "" {
			t.Errorf("condition[%d] (%s / %s) has empty V2Behavior", i, c.Domain, c.Case)
		}
		if strings.TrimSpace(c.GoBehavior) == "" {
			t.Errorf("condition[%d] (%s / %s) has empty GoBehavior", i, c.Domain, c.Case)
		}
		if strings.TrimSpace(c.Reason) == "" {
			t.Errorf("condition[%d] (%s / %s) has empty Reason", i, c.Domain, c.Case)
		}

		// Verify CodeRef points to an existing file in tools/v2-parity/ with a valid line number.
		filePart, linePart, hasColon := strings.Cut(strings.TrimSpace(c.CodeRef), ":")
		if filePart == "" || strings.Contains(filePart, "/") || strings.Contains(filePart, "\\") {
			t.Errorf("condition[%d] (%s / %s) CodeRef %q must be a filename[:line] in tools/v2-parity/", i, c.Domain, c.Case, c.CodeRef)
			continue
		}
		fullPath := filepath.Join(parityDir, filePart)
		totalLines, cached := lineCountCache[filePart]
		if !cached {
			raw, readErr := os.ReadFile(fullPath)
			if readErr != nil {
				t.Errorf("condition[%d] (%s / %s) CodeRef %q does not exist in tools/v2-parity/: %v", i, c.Domain, c.Case, c.CodeRef, readErr)
				continue
			}
			totalLines = bytes.Count(raw, []byte{'\n'}) + 1
			lineCountCache[filePart] = totalLines
		}
		if hasColon {
			lineNum, convErr := strconv.Atoi(linePart)
			if convErr != nil || lineNum < 1 || lineNum > totalLines {
				t.Errorf("condition[%d] (%s / %s) CodeRef %q line %q out of range 1..%d", i, c.Domain, c.Case, c.CodeRef, linePart, totalLines)
			}
		}

		key := c.Domain + "|" + c.Case + "|" + c.CodeRef
		if _, dup := seen[key]; dup {
			t.Errorf("duplicate documented parity condition %q", key)
		}
		seen[key] = struct{}{}
	}

	// Verify buildDomainCoverage attaches exact per-domain condition counts and summary total.
	expectedCounts := parityConditionCountsByDomain(conds)
	cov, sum := buildDomainCoverage(map[string]domainCounter{}, DifferentialSummary{Ran: false})
	if sum.DocumentedConditions != len(conds) {
		t.Fatalf("CoverageSummary.DocumentedConditions = %d, want %d", sum.DocumentedConditions, len(conds))
	}
	for _, entry := range cov {
		if entry.Kind == VerificationLiveDifferential {
			if want := expectedCounts[entry.Domain]; entry.Conditions != want {
				t.Errorf("domain %q Conditions = %d, want %d", entry.Domain, entry.Conditions, want)
			}
		} else if entry.Conditions != 0 {
			t.Errorf("non-live domain %q expected 0 Conditions, got %d", entry.Domain, entry.Conditions)
		}
	}

	// Verify formatParityReport prints CONDITIONS column and Documented Parity Conditions table.
	rendered := formatParityReport(Report{
		Coverage:        cov,
		CoverageSummary: sum,
		Conditions:      conds,
	})
	if !strings.Contains(rendered, "CONDITIONS") {
		t.Errorf("formatParityReport missing CONDITIONS column header:\n%s", rendered)
	}
	wantSection := "Documented Parity Conditions / Relaxations (" + strconv.Itoa(len(conds)) + " total"
	if !strings.Contains(rendered, wantSection) {
		t.Errorf("formatParityReport missing section header %q:\n%s", wantSection, rendered)
	}
	for _, c := range conds {
		if !strings.Contains(rendered, c.CodeRef) {
			t.Errorf("formatParityReport missing CodeRef %q for (%s / %s)", c.CodeRef, c.Domain, c.Case)
		}
		if !strings.Contains(rendered, c.Category) {
			t.Errorf("formatParityReport missing Category %q", c.Category)
		}
	}
}
