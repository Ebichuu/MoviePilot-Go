package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// CoverageStatus classifies how strongly a parity domain has been verified.
// Only live two-sided Python V2 vs Go differential suites can ever earn ALIGNED.
type CoverageStatus string

const (
	// CoverageAligned indicates a live two-sided Python V2 vs Go differential
	// suite executed with Total > 0 and Failed == 0.
	CoverageAligned CoverageStatus = "ALIGNED"
	// CoverageDiverged indicates a live two-sided Python V2 vs Go differential
	// suite executed and found at least one mismatch (Failed > 0).
	CoverageDiverged CoverageStatus = "DIVERGED"
	// CoverageUnverifiedInventory indicates static manifest/source-grep checks,
	// Go-only behavioral checks, or a live differential suite that was skipped
	// (e.g. -v2-root was not provided). None of these prove live V2 parity.
	CoverageUnverifiedInventory CoverageStatus = "UNVERIFIED_INVENTORY"
)

// VerificationKind describes the mechanism used to check a domain.
type VerificationKind string

const (
	VerificationLiveDifferential VerificationKind = "live_v2_differential"
	VerificationGoBehavioral     VerificationKind = "go_behavioral_only"
	VerificationStaticInventory  VerificationKind = "static_inventory"
)

// DomainCoverage records the governance status and case counts for one domain.
type DomainCoverage struct {
	Domain string           `json:"domain"`
	Status CoverageStatus   `json:"status"`
	Kind   VerificationKind `json:"kind"`
	Total  int              `json:"total"`
	Passed int              `json:"passed"`
	Failed int              `json:"failed"`
	Detail string           `json:"detail,omitempty"`
}

// CoverageSummary aggregates domain-level parity governance counts.
type CoverageSummary struct {
	LiveDomainsTotal    int      `json:"live_domains_total"`
	LiveDomainsAligned  int      `json:"live_domains_aligned"`
	LiveDomainsDiverged int      `json:"live_domains_diverged"`
	LiveDomainsSkipped  int      `json:"live_domains_skipped"`
	AlignedDomains      []string `json:"aligned_domains,omitempty"`
	DivergedDomains     []string `json:"diverged_domains,omitempty"`
	UnverifiedDomains   int      `json:"unverified_domains"`
}

// LiveDiffDomainStat carries execution stats for a single live two-sided
// Python V2 vs Go differential domain (e.g. transfer, workflow, subscription,
// search, api).
type LiveDiffDomainStat struct {
	Domain        string `json:"domain"`
	CheckDomain   string `json:"check_domain,omitempty"`
	Ran           bool   `json:"ran"`
	SkippedReason string `json:"skipped_reason,omitempty"`
	Total         int    `json:"total"`
	Passed        int    `json:"passed"`
	Failed        int    `json:"failed"`
}

// LiveDiffDomainSpec registers a built-in live differential suite in the
// coverage governance registry. New suites (subscription, search, api) can be
// appended here or passed directly as extra LiveDiffDomainStat values.
type LiveDiffDomainSpec struct {
	Domain      string
	CheckDomain string
	Stats       func(diff DifferentialSummary) LiveDiffDomainStat
}

var registeredLiveDiffDomains = []LiveDiffDomainSpec{
	{
		Domain:      "transfer",
		CheckDomain: "diff_transfer",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "transfer",
				CheckDomain:   "diff_transfer",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.TransferTotal,
				Passed:        diff.TransferPass,
				Failed:        diff.TransferFail,
			}
		},
	},
	{
		Domain:      "workflow",
		CheckDomain: "diff_workflow",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "workflow",
				CheckDomain:   "diff_workflow",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.WorkflowTotal,
				Passed:        diff.WorkflowPass,
				Failed:        diff.WorkflowFail,
			}
		},
	},
	{
		Domain:      "subscription",
		CheckDomain: "diff_subscription",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "subscription",
				CheckDomain:   "diff_subscription",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.SubscriptionTotal,
				Passed:        diff.SubscriptionPass,
				Failed:        diff.SubscriptionFail,
			}
		},
	},
	{
		Domain:      "search",
		CheckDomain: "diff_search",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "search",
				CheckDomain:   "diff_search",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.SearchTotal,
				Passed:        diff.SearchPass,
				Failed:        diff.SearchFail,
			}
		},
	},
	{
		Domain:      "api",
		CheckDomain: "diff_api",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api",
				CheckDomain:   "diff_api",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APITotal,
				Passed:        diff.APIPass,
				Failed:        diff.APIFail,
			}
		},
	},
	{
		Domain:      "api_auth",
		CheckDomain: "diff_api_auth",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_auth",
				CheckDomain:   "diff_api_auth",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIAuthTotal,
				Passed:        diff.APIAuthPass,
				Failed:        diff.APIAuthFail,
			}
		},
	},
	{
		Domain:      "api_history",
		CheckDomain: "diff_api_history",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_history",
				CheckDomain:   "diff_api_history",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIHistoryTotal,
				Passed:        diff.APIHistoryPass,
				Failed:        diff.APIHistoryFail,
			}
		},
	},
	{
		Domain:      "api_storage",
		CheckDomain: "diff_api_storage",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_storage",
				CheckDomain:   "diff_api_storage",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIStorageTotal,
				Passed:        diff.APIStoragePass,
				Failed:        diff.APIStorageFail,
			}
		},
	},
	{
		Domain:      "api_transfer",
		CheckDomain: "diff_api_transfer",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_transfer",
				CheckDomain:   "diff_api_transfer",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APITransferTotal,
				Passed:        diff.APITransferPass,
				Failed:        diff.APITransferFail,
			}
		},
	},
	{
		Domain:      "api_download",
		CheckDomain: "diff_api_download",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_download",
				CheckDomain:   "diff_api_download",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIDownloadTotal,
				Passed:        diff.APIDownloadPass,
				Failed:        diff.APIDownloadFail,
			}
		},
	},
	{
		Domain:      "api_system_write",
		CheckDomain: "diff_api_system_write",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_system_write",
				CheckDomain:   "diff_api_system_write",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISystemWriteTotal,
				Passed:        diff.APISystemWritePass,
				Failed:        diff.APISystemWriteFail,
			}
		},
	},
	{
		Domain:      "api_site_write",
		CheckDomain: "diff_api_site_write",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_site_write",
				CheckDomain:   "diff_api_site_write",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISiteWriteTotal,
				Passed:        diff.APISiteWritePass,
				Failed:        diff.APISiteWriteFail,
			}
		},
	},
	{
		Domain:      "api_users_mfa",
		CheckDomain: "diff_api_users_mfa",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_users_mfa",
				CheckDomain:   "diff_api_users_mfa",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIUsersMFATotal,
				Passed:        diff.APIUsersMFAPass,
				Failed:        diff.APIUsersMFAFail,
			}
		},
	},
	{
		Domain:      "api_subscribe",
		CheckDomain: "diff_api_subscribe",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_subscribe",
				CheckDomain:   "diff_api_subscribe",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISubscribeTotal,
				Passed:        diff.APISubscribePass,
				Failed:        diff.APISubscribeFail,
			}
		},
	},
	{
		Domain:      "api_workflow",
		CheckDomain: "diff_api_workflow",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_workflow",
				CheckDomain:   "diff_api_workflow",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIWorkflowTotal,
				Passed:        diff.APIWorkflowPass,
				Failed:        diff.APIWorkflowFail,
			}
		},
	},
	{
		Domain:      "api_search",
		CheckDomain: "diff_api_search",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_search",
				CheckDomain:   "diff_api_search",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISearchTotal,
				Passed:        diff.APISearchPass,
				Failed:        diff.APISearchFail,
			}
		},
	},
	{
		Domain:      "api_media",
		CheckDomain: "diff_api_media",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_media",
				CheckDomain:   "diff_api_media",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIMediaTotal,
				Passed:        diff.APIMediaPass,
				Failed:        diff.APIMediaFail,
			}
		},
	},
	{
		Domain:      "api_message_webhook",
		CheckDomain: "diff_api_message_webhook",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_message_webhook",
				CheckDomain:   "diff_api_message_webhook",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIMessageWebhookTotal,
				Passed:        diff.APIMessageWebhookPass,
				Failed:        diff.APIMessageWebhookFail,
			}
		},
	},
	{
		Domain:      "api_mediaserver",
		CheckDomain: "diff_api_mediaserver",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_mediaserver",
				CheckDomain:   "diff_api_mediaserver",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIMediaServerTotal,
				Passed:        diff.APIMediaServerPass,
				Failed:        diff.APIMediaServerFail,
			}
		},
	},
	{
		Domain:      "api_dashboard",
		CheckDomain: "diff_api_dashboard",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_dashboard",
				CheckDomain:   "diff_api_dashboard",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIDashboardTotal,
				Passed:        diff.APIDashboardPass,
				Failed:        diff.APIDashboardFail,
			}
		},
	},
	{
		Domain:      "api_site_read",
		CheckDomain: "diff_api_site_read",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_site_read",
				CheckDomain:   "diff_api_site_read",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISiteReadTotal,
				Passed:        diff.APISiteReadPass,
				Failed:        diff.APISiteReadFail,
			}
		},
	},
	{
		Domain:      "api_recommend_discover",
		CheckDomain: "diff_api_recommend_discover",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_recommend_discover",
				CheckDomain:   "diff_api_recommend_discover",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIRecommendDiscoverTotal,
				Passed:        diff.APIRecommendDiscoverPass,
				Failed:        diff.APIRecommendDiscoverFail,
			}
		},
	},
	{
		Domain:      "api_torrent_cache",
		CheckDomain: "diff_api_torrent_cache",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_torrent_cache",
				CheckDomain:   "diff_api_torrent_cache",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APITorrentCacheTotal,
				Passed:        diff.APITorrentCachePass,
				Failed:        diff.APITorrentCacheFail,
			}
		},
	},
	{
		Domain:      "api_plugin",
		CheckDomain: "diff_api_plugin",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_plugin",
				CheckDomain:   "diff_api_plugin",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APIPluginTotal,
				Passed:        diff.APIPluginPass,
				Failed:        diff.APIPluginFail,
			}
		},
	},
	{
		Domain:      "api_system_read",
		CheckDomain: "diff_api_system_read",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "api_system_read",
				CheckDomain:   "diff_api_system_read",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.APISystemReadTotal,
				Passed:        diff.APISystemReadPass,
				Failed:        diff.APISystemReadFail,
			}
		},
	},
	{
		Domain:      "bg_download_transfer",
		CheckDomain: "diff_bg_download_transfer",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "bg_download_transfer",
				CheckDomain:   "diff_bg_download_transfer",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.BGDownloadTransferTotal,
				Passed:        diff.BGDownloadTransferPass,
				Failed:        diff.BGDownloadTransferFail,
			}
		},
	},
	{
		Domain:      "bg_subscribe_refresh_rss",
		CheckDomain: "diff_bg_subscribe_refresh_rss",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "bg_subscribe_refresh_rss",
				CheckDomain:   "diff_bg_subscribe_refresh_rss",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.BGSubscribeRefreshRSSTotal,
				Passed:        diff.BGSubscribeRefreshRSSPass,
				Failed:        diff.BGSubscribeRefreshRSSFail,
			}
		},
	},
	{
		Domain:      "bg_delete_linkage",
		CheckDomain: "diff_bg_delete_linkage",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "bg_delete_linkage",
				CheckDomain:   "diff_bg_delete_linkage",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.BGDeleteLinkageTotal,
				Passed:        diff.BGDeleteLinkagePass,
				Failed:        diff.BGDeleteLinkageFail,
			}
		},
	},
	{
		Domain:      "bg_site_sync",
		CheckDomain: "diff_bg_site_sync",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "bg_site_sync",
				CheckDomain:   "diff_bg_site_sync",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.BGSiteSyncTotal,
				Passed:        diff.BGSiteSyncPass,
				Failed:        diff.BGSiteSyncFail,
			}
		},
	},
	{
		Domain:      "bg_mediaserver_sync",
		CheckDomain: "diff_bg_mediaserver_sync",
		Stats: func(diff DifferentialSummary) LiveDiffDomainStat {
			return LiveDiffDomainStat{
				Domain:        "bg_mediaserver_sync",
				CheckDomain:   "diff_bg_mediaserver_sync",
				Ran:           diff.Ran,
				SkippedReason: diff.SkippedReason,
				Total:         diff.BGMediaServerSyncTotal,
				Passed:        diff.BGMediaServerSyncPass,
				Failed:        diff.BGMediaServerSyncFail,
			}
		},
	},
}

type domainCounter struct {
	Total  int
	Passed int
	Failed int
}

// buildDomainCoverage constructs the strict governance Coverage table and
// CoverageSummary. Static inventory and single-sided Go behavioral checks are
// always classified as UNVERIFIED_INVENTORY; only live two-sided Python V2 vs
// Go differential domains with Total > 0 && Failed == 0 become ALIGNED.
func buildDomainCoverage(
	counts map[string]domainCounter,
	diff DifferentialSummary,
	extraLive ...LiveDiffDomainStat,
) ([]DomainCoverage, CoverageSummary) {
	liveStats := make([]LiveDiffDomainStat, 0, len(registeredLiveDiffDomains)+len(extraLive))
	seenLive := make(map[string]struct{}, len(registeredLiveDiffDomains)+len(extraLive))
	liveCheckDomains := make(map[string]struct{}, len(registeredLiveDiffDomains)+len(extraLive))

	addLive := func(st LiveDiffDomainStat) {
		norm := normalizeLiveDomainName(st.Domain)
		if norm == "" {
			return
		}
		if _, dup := seenLive[norm]; dup {
			return
		}
		seenLive[norm] = struct{}{}
		checkDom := strings.TrimSpace(st.CheckDomain)
		if checkDom == "" {
			checkDom = "diff_" + norm
		}
		liveCheckDomains[checkDom] = struct{}{}
		liveCheckDomains[norm] = struct{}{}
		st.Domain = norm
		st.CheckDomain = checkDom
		liveStats = append(liveStats, st)
	}

	extraByDomain := make(map[string]LiveDiffDomainStat, len(extraLive))
	extraOrder := make([]string, 0, len(extraLive))
	for _, st := range extraLive {
		norm := normalizeLiveDomainName(st.Domain)
		if norm == "" {
			continue
		}
		if _, exists := extraByDomain[norm]; !exists {
			extraOrder = append(extraOrder, norm)
		}
		extraByDomain[norm] = st
	}

	for _, spec := range registeredLiveDiffDomains {
		if override, ok := extraByDomain[spec.Domain]; ok {
			if strings.TrimSpace(override.CheckDomain) == "" {
				override.CheckDomain = spec.CheckDomain
			}
			addLive(override)
			continue
		}
		addLive(spec.Stats(diff))
	}
	for _, norm := range extraOrder {
		addLive(extraByDomain[norm])
	}

	var alignedEntries []DomainCoverage
	var divergedEntries []DomainCoverage
	var skippedLiveEntries []DomainCoverage
	var summary CoverageSummary

	for _, st := range liveStats {
		summary.LiveDomainsTotal++
		switch {
		case !st.Ran || st.Total <= 0:
			reason := strings.TrimSpace(st.SkippedReason)
			if reason == "" {
				if !st.Ran {
					reason = "live V2 differential skipped"
				} else {
					reason = "0 differential cases executed"
				}
			}
			skippedLiveEntries = append(skippedLiveEntries, DomainCoverage{
				Domain: st.Domain,
				Status: CoverageUnverifiedInventory,
				Kind:   VerificationLiveDifferential,
				Total:  st.Total,
				Passed: st.Passed,
				Failed: st.Failed,
				Detail: "skipped: " + reason,
			})
			summary.LiveDomainsSkipped++
			summary.UnverifiedDomains++

		case st.Failed > 0:
			divergedEntries = append(divergedEntries, DomainCoverage{
				Domain: st.Domain,
				Status: CoverageDiverged,
				Kind:   VerificationLiveDifferential,
				Total:  st.Total,
				Passed: st.Passed,
				Failed: st.Failed,
				Detail: fmt.Sprintf("live V2 differential failed (%d/%d diverged)", st.Failed, st.Total),
			})
			summary.LiveDomainsDiverged++
			summary.DivergedDomains = append(summary.DivergedDomains, st.Domain)

		default:
			alignedEntries = append(alignedEntries, DomainCoverage{
				Domain: st.Domain,
				Status: CoverageAligned,
				Kind:   VerificationLiveDifferential,
				Total:  st.Total,
				Passed: st.Passed,
				Failed: st.Failed,
				Detail: "live Python V2 vs Go differential passed",
			})
			summary.LiveDomainsAligned++
			summary.AlignedDomains = append(summary.AlignedDomains, st.Domain)
		}
	}

	nonLiveNames := make([]string, 0, len(counts))
	for name := range counts {
		if _, isLive := liveCheckDomains[name]; isLive {
			continue
		}
		if strings.HasPrefix(name, "diff_") {
			continue
		}
		nonLiveNames = append(nonLiveNames, name)
	}
	sort.Strings(nonLiveNames)

	var behavioralEntries []DomainCoverage
	var staticEntries []DomainCoverage
	for _, name := range nonLiveNames {
		c := counts[name]
		if strings.HasPrefix(name, "behavior_") {
			detail := "Go-only behavioral check (not two-sided V2 differential)"
			if c.Failed > 0 {
				detail = fmt.Sprintf("Go-only behavioral check (%d failed; not two-sided V2 differential)", c.Failed)
			}
			behavioralEntries = append(behavioralEntries, DomainCoverage{
				Domain: name,
				Status: CoverageUnverifiedInventory,
				Kind:   VerificationGoBehavioral,
				Total:  c.Total,
				Passed: c.Passed,
				Failed: c.Failed,
				Detail: detail,
			})
		} else {
			detail := "static presence/manifest check only"
			if c.Failed > 0 {
				detail = fmt.Sprintf("static presence/manifest check only (%d failed)", c.Failed)
			}
			staticEntries = append(staticEntries, DomainCoverage{
				Domain: name,
				Status: CoverageUnverifiedInventory,
				Kind:   VerificationStaticInventory,
				Total:  c.Total,
				Passed: c.Passed,
				Failed: c.Failed,
				Detail: detail,
			})
		}
		summary.UnverifiedDomains++
	}

	coverage := make([]DomainCoverage, 0, len(alignedEntries)+len(divergedEntries)+len(skippedLiveEntries)+len(behavioralEntries)+len(staticEntries))
	coverage = append(coverage, alignedEntries...)
	coverage = append(coverage, divergedEntries...)
	coverage = append(coverage, skippedLiveEntries...)
	coverage = append(coverage, behavioralEntries...)
	coverage = append(coverage, staticEntries...)
	return coverage, summary
}

func normalizeLiveDomainName(domain string) string {
	d := strings.TrimSpace(domain)
	d = strings.TrimPrefix(d, "diff_")
	return d
}

// formatParityReport renders the CLI coverage report with strict separation
// between live V2-vs-Go proven domains and unverified static/inventory checks.
func formatParityReport(report Report) string {
	var b strings.Builder

	if report.Differential.Ran {
		fmt.Fprintf(&b, "V2.15.6 Parity Coverage Report (Live V2: %s, Python %s)\n",
			report.Differential.V2Version,
			report.Differential.PythonVersion,
		)
	} else {
		reason := strings.TrimSpace(report.Differential.SkippedReason)
		if reason == "" {
			reason = "v2-root not provided"
		}
		fmt.Fprintf(&b, "V2.15.6 Parity Coverage Report (Live V2 differential SKIPPED: %s)\n", reason)
	}

	var alignedParts []string
	var divergedParts []string
	for _, entry := range report.Coverage {
		switch entry.Status {
		case CoverageAligned:
			alignedParts = append(alignedParts, fmt.Sprintf("%s: %d/%d", entry.Domain, entry.Passed, entry.Total))
		case CoverageDiverged:
			divergedParts = append(divergedParts, fmt.Sprintf("%s: %d/%d passed, %d failed", entry.Domain, entry.Passed, entry.Total, entry.Failed))
		}
	}

	alignedSummary := "none"
	if len(alignedParts) > 0 {
		alignedSummary = strings.Join(alignedParts, ", ")
	} else if !report.Differential.Ran {
		alignedSummary = "none — live V2 differential skipped"
	}
	fmt.Fprintf(&b, "Live V2-vs-Go Aligned Domains: %d/%d (%s)\n",
		report.CoverageSummary.LiveDomainsAligned,
		report.CoverageSummary.LiveDomainsTotal,
		alignedSummary,
	)
	if len(divergedParts) > 0 {
		fmt.Fprintf(&b, "Live V2-vs-Go Diverged Domains: %d/%d (%s)\n",
			report.CoverageSummary.LiveDomainsDiverged,
			report.CoverageSummary.LiveDomainsTotal,
			strings.Join(divergedParts, ", "),
		)
	}
	fmt.Fprintf(&b, "Unverified Inventory-Only Domains: %d (static checks only — not yet proven by live V2 differential)\n",
		report.CoverageSummary.UnverifiedDomains,
	)
	if report.Differential.Ran {
		fmt.Fprintf(&b, "Live Differential Cases: %d/%d matched (%d diverged); Inventory/Behavioral Checks: %d/%d ok (%d failed)\n",
			report.Differential.PassedCases,
			report.Differential.TotalCases,
			report.Differential.FailedCases,
			report.Passed-report.Differential.PassedCases,
			report.TotalChecks-report.Differential.TotalCases,
			report.Failed-report.Differential.FailedCases,
		)
	} else {
		fmt.Fprintf(&b, "Live Differential Cases: skipped; Inventory/Behavioral Checks: %d/%d ok (%d failed)\n",
			report.Passed,
			report.TotalChecks,
			report.Failed,
		)
	}

	b.WriteString("\nCoverage Matrix:\n")
	fmt.Fprintf(&b, "  %-22s %-28s %-9s %s\n", "STATUS", "DOMAIN", "CASES", "VERIFICATION")
	for _, entry := range report.Coverage {
		cases := fmt.Sprintf("%d/%d", entry.Passed, entry.Total)
		verification := string(entry.Kind)
		if entry.Detail != "" {
			verification += " — " + entry.Detail
		}
		fmt.Fprintf(&b, "  %-22s %-28s %-9s %s\n", entry.Status, entry.Domain, cases, verification)
	}

	if len(report.ByDomain) > 0 {
		b.WriteString("\nFailures by Domain:\n")
		domains := make([]string, 0, len(report.ByDomain))
		for d := range report.ByDomain {
			domains = append(domains, d)
		}
		sort.Strings(domains)
		for _, d := range domains {
			fmt.Fprintf(&b, "  %-28s %d failed\n", d, report.ByDomain[d])
		}
	}
	for _, g := range report.Gaps {
		fmt.Fprintf(&b, "  [GAP] [%s] %s: %s\n", g.Domain, g.Item, g.Detail)
	}
	return b.String()
}

// v2ParityRequired reports whether V2_PARITY_REQUIRE demands live V2 execution.
func v2ParityRequired() bool {
	switch strings.TrimSpace(strings.ToLower(os.Getenv("V2_PARITY_REQUIRE"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
