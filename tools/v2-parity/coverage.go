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
	Domain     string           `json:"domain"`
	Status     CoverageStatus   `json:"status"`
	Kind       VerificationKind `json:"kind"`
	Total      int              `json:"total"`
	Passed     int              `json:"passed"`
	Failed     int              `json:"failed"`
	Conditions int              `json:"conditions"`
	Detail     string           `json:"detail,omitempty"`
}

// CoverageSummary aggregates domain-level parity governance counts.
type CoverageSummary struct {
	LiveDomainsTotal     int      `json:"live_domains_total"`
	LiveDomainsAligned   int      `json:"live_domains_aligned"`
	LiveDomainsDiverged  int      `json:"live_domains_diverged"`
	LiveDomainsSkipped   int      `json:"live_domains_skipped"`
	AlignedDomains       []string `json:"aligned_domains,omitempty"`
	DivergedDomains      []string `json:"diverged_domains,omitempty"`
	UnverifiedDomains    int      `json:"unverified_domains"`
	DocumentedConditions int      `json:"documented_conditions"`
}

// ParityConditionCategory constants classify every documented non-byte-identical
// differential comparison in tools/v2-parity.
const (
	ConditionCategoryUpstreamV2Bug        = "UPSTREAM_V2_BUG"
	ConditionCategoryClosedSourceV2Stub   = "CLOSED_SOURCE_V2_STUB"
	ConditionCategoryIntentionalCompat    = "INTENTIONAL_COMPAT_DIFF"
	ConditionCategoryHarnessNormalization = "HARNESS_NORMALIZATION"
)

// ParityCondition records a single audited conditional pass, confirmed upstream
// V2 bug, closed-source V2 stub, or semantic comparator normalization inside
// tools/v2-parity.
type ParityCondition struct {
	Domain     string `json:"domain"`
	Case       string `json:"case"`
	Category   string `json:"category"`
	CodeRef    string `json:"code_ref"`
	V2Behavior string `json:"v2_behavior"`
	GoBehavior string `json:"go_behavior"`
	Reason     string `json:"reason"`
}

var parityConditionCategoryOrder = []string{
	ConditionCategoryUpstreamV2Bug,
	ConditionCategoryClosedSourceV2Stub,
	ConditionCategoryIntentionalCompat,
	ConditionCategoryHarnessNormalization,
}

func isValidParityConditionCategory(cat string) bool {
	for _, valid := range parityConditionCategoryOrder {
		if cat == valid {
			return true
		}
	}
	return false
}

// documentedParityConditions returns the exhaustive, machine-checked registry of
// every non-strict/conditional parity comparison across all live V2-vs-Go suites.
func documentedParityConditions() []ParityCondition {
	return []ParityCondition{
		// ---- UPSTREAM_V2_BUG ----
		{
			Domain:     "api",
			Case:       "cookiecloud:get_missing_uuid",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "diff_api.go:610",
			V2Behavior: "app/api/servcookie.py:107 calls anyio.Path.exists() without await, raising FileNotFoundError (HTTP 500).",
			GoBehavior: "Returns HTTP 404 {\"success\":false,\"message\":\"Item not found\",\"data\":null} matching V2 line 108's intended error.",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 missing-await bug; Go implements the intended 404 contract.",
		},
		{
			Domain:     "api_storage",
			Case:       "storage:qrcode_local, storage:check_local",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "diff_api_files.go:1479",
			V2Behavior: "app/modules/filemanager/__init__.py:197,217 returns None instead of (None, errmsg), causing storage.py:34,66 unpack TypeError (HTTP 500).",
			GoBehavior: "Returns HTTP 200 {\"success\":false,\"message\":\"...\"} consistently with /storage/auth_url/local.",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 None-unpacking bug on unsupported local storage QR/check endpoints.",
		},
		{
			Domain:     "api_mediaserver",
			Case:       "mediaserver:exists_local_tv_season_hit",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "diff_api_msg_ms.go:2350",
			V2Behavior: "app/db/mediaserver_oper.py:126 checks int season against string-keyed JSON seasoninfo, erroneously returning success=false.",
			GoBehavior: "Normalizes season key lookup and returns success=true with data.item.id=\"emby-series-1\".",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 int-vs-str JSON key bug in local media server season lookup.",
		},
		{
			Domain:     "api_mediaserver",
			Case:       "plex:refresh_library_by_items_multi_folder",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:130",
			V2Behavior: "In v2.15.6, core code never invokes refresh_library_by_items directly (post-transfer refresh is driven by the MediaServerRefresh plugin). When invoked, app/modules/plex/plex.py:475-478, app/modules/emby/emby.py:620+, and app/modules/zspace/zspace.py:714+ all place `return` inside the refresh loop, so multi-folder/multi-library batches only refresh the first target and skip the rest.",
			GoBehavior: "Integrates post-transfer refresh into core runtime: Plex RefreshPaths deduplicates and refreshes every matched (sectionKey, parentDir); Emby/Jellyfin, Trimemedia, Ugreen, and Zspace RefreshPaths deduplicate and refresh every matched library without premature return (falling back to full-library refresh if any path is unmatched; Neo 0b75f40f).",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 premature-return bug in plugin-invoked Plex/Emby/Zspace refresh loops; Go fixes the loop and integrates per-library/per-folder refresh natively.",
		},
		{
			Domain:     "bg_subscribe_refresh_rss",
			Case:       "subscribe:rss_disjoint_site_fallback",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:140",
			V2Behavior: "app/chain/subscribe.py:1676-1694 get_sub_sites falls back to global RssSites when subscription sites are disjoint, but match() line 1826-1828 filters domains by raw subscribe.sites while line 1879 filters site IDs by get_sub_sites, creating mutually exclusive filters that never match.",
			GoBehavior: "internal/subscriptionflow/rss_sources.go effectiveRSSSiteIDs computes the effective site set once and applies it uniformly to both RSS fetching and candidate matching, logging a warning on fallback (Neo 71832d42).",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 mutually exclusive site filter bug when subscription sites and global RssSites have no intersection.",
		},
		{
			Domain:     "transfer",
			Case:       "meta:season_dir_with_year",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:150",
			V2Behavior: "v2.15.6 SEASON_FULL_RE rejects year suffixes on season directories (e.g. 'Season 5 (2026)', 'S05 (2026)'), misclassifying season folders as TV show root directories.",
			GoBehavior: "internal/media/parser.go & parse_path.go recognize 'Season N (YYYY)' / 'SNN (YYYY)' as pure season directories with empty title/year and inherit show name/year from parent folder (V3 e70211088).",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 recognition bug on season directories with year suffix.",
		},
		{
			Domain:     "search",
			Case:       "meta:subtitle_fin_range_and_jp_period",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:160",
			V2Behavior: "v2.15.6 treats Japanese anime '第N期' in subtitles as a single episode even when a Fin/bracket episode range ([01-12Fin]/[01-12]) is present or when it denotes a season alongside Japanese kana / parallel season alias.",
			GoBehavior: "internal/media/parser.go prioritizes Fin and bracket episode ranges over '第N期', treats Japanese anime '第N期'/'第弐期' as season rather than single episode, and keeps Chinese variety show '第N期' as episode (V3 cb9c7646b, Neo 48e7762c).",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 subtitle period vs Fin/bracket episode range misrecognition bug.",
		},
		{
			Domain:     "search",
			Case:       "meta:subtitle_negated_season_episode",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:170",
			V2Behavior: "v2.15.6 subtitle season/episode regex matches negated clauses like '不包含 第二季', '不含第2季', '不含第13集' as resource season/episode.",
			GoBehavior: "internal/media/parser.go ignores subtitle season/episode matches preceded by '不包含'/'不包括'/'不含' while keeping affirmed season/episode markers (V3 4df028d49).",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 negated subtitle season/episode bug.",
		},
		{
			Domain:     "search",
			Case:       "meta:hash_number_episode",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "coverage.go:180",
			V2Behavior: "v2.15.6 does not recognize standalone '#10' / '#09' episode notation in titles.",
			GoBehavior: "internal/media/parser.go normalizes standalone '#N' markers to 'EN' while ignoring embedded tokens like 'C#10' or '#10a'.",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 missing standalone '#N' episode recognition.",
		},

		// ---- CLOSED_SOURCE_V2_STUB ----
		{
			Domain:     "api_site_write",
			Case:       "site_write:* (CookieCloud sync & auth catalog)",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_ops.go:1565",
			V2Behavior: "Open-source moviepilot_v2 omits closed-source app.helper.sites.SitesHelper; probe_api_ops.py injects deterministic fixture indexers.",
			GoBehavior: "Runs real Go site handlers, SQLite store, and CookieCloud sync against the same fixture indexers and fake CookieCloud server.",
			Reason:     "Upstream V2 site indexer table is closed-source; stubbing only SitesHelper allows real open-source V2 site.py and CookieCloudChain execution.",
		},
		{
			Domain:     "api_search",
			Case:       "search:title_*, search:media_*",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_search_media.go:1412",
			V2Behavior: "probe_api_search_media.py injects deterministic SitesHelper fixture pointing to the shared local fake NexusPHP server.",
			GoBehavior: "Runs Go search endpoints via a local test adapter querying the exact same fake NexusPHP HTML server on 127.0.0.1.",
			Reason:     "Upstream V2 SitesHelper is closed-source and Go production indexer blocks private loopback IPs; both parse identical fake NexusPHP responses.",
		},
		{
			Domain:     "api_site_read",
			Case:       "site_read:auth_sites, supporting, category_supported, resource_*",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_dash_site.go:2355",
			V2Behavior: "probe_api_dash_site.py stubs closed-source SitesHelper (get_authsites/get_indexers/get_indexer) with shared fixture data while running real SiteChain/SiteSpider.",
			GoBehavior: "Runs Go built-in site catalog and NexusPHPAdapter; verifies every stubbed auth/supporting site matches exact V2 shape.",
			Reason:     "Upstream V2 closed-source SitesHelper is absent from OSS checkouts; deterministic fixture stubbing enables live SiteChain/SiteSpider comparison.",
		},
		{
			Domain:     "bg_subscribe_refresh_rss",
			Case:       "bg_subscribe_refresh_rss (V2 RSS site indexers)",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_bg_sub_rss.go:1931",
			V2Behavior: "probe_bg_pipelines.py stubs closed-source SitesHelper with shared fixture site indexers so real SubscribeChain.refresh polls the fake RSS server.",
			GoBehavior: "Runs real production subscriptionflow.NewRSSHandler + downloadflow.Handler against the exact same fake RSS and qBittorrent servers.",
			Reason:     "Closed-source SitesHelper stub provides only site metadata; all RSS parsing, matching, washing, and download assertions match V2 strictly.",
		},
		{
			Domain:     "bg_site_sync",
			Case:       "harness:live_nexusphp_traffic",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_bg_sync.go:1728",
			V2Behavior: "probe_bg_sync.py stubs closed-source SitesHelper with fixture metadata while running real SiteChain.test and NexusPhpSiteUserInfo parsers.",
			GoBehavior: "Runs real Go site_signin and NexusPHP userdata parser against the same local fake NexusPHP servers.",
			Reason:     "Closed-source SitesHelper is absent from OSS V2; stubbing site metadata enables live two-sided HTML parsing and notification parity checks.",
		},

		// ---- INTENTIONAL_COMPAT_DIFF (AI-exclusion scope boundary & v0.0.2 security hardening) ----
		{
			Domain:     "api",
			Case:       "workflow:event_types",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api.go:699",
			V2Behavior: "Includes AI agent events (agent.*, e.g. agent.tokens.usage) in /api/v1/workflow/event_types.",
			GoBehavior: "Omits AI agent.* events per Go's non-AI scope boundary; all non-AI events and titles match V2 exactly.",
			Reason:     "AI/LLM/Agent features are explicitly excluded by design in MoviePilot Go.",
		},
		{
			Domain:     "api_workflow",
			Case:       "wf:event_types",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_sub_wf.go:3711",
			V2Behavior: "Includes AI agent events (agent.*) in /api/v1/workflow/event_types.",
			GoBehavior: "Excludes AI agent.* events per Go's non-AI design boundary; all non-AI events match identically.",
			Reason:     "AI/LLM/Agent features are explicitly excluded by design in MoviePilot Go.",
		},
		{
			Domain:     "api_search",
			Case:       "search:recommend_disabled",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_search_media.go:2106",
			V2Behavior: "GET /api/v1/search/recommend is an AI-agent recommendation endpoint (disabled when AI_AGENT_ENABLE=false).",
			GoBehavior: "Returns HTTP 200 Response{success:false} because AI recommendation is excluded by design.",
			Reason:     "AI/LLM/Agent capabilities are outside Go's design scope; comparator verifies honest disabled envelope.",
		},
		{
			Domain:     "api_users_mfa",
			Case:       "login:brute_force_throttle",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_users.go:200",
			V2Behavior: "v2.15.6 has no login failure rate limiting and accepts unlimited consecutive wrong password attempts without HTTP 429 lockout.",
			GoBehavior: "Enforces in-memory LoginThrottle keyed by (direct remote IP, normalized username): 5 consecutive failures trigger a 30s lockout doubling up to 15m with HTTP 429 and Retry-After; MFA challenges after valid password do not count, and login success clears the record (V3 2165475dd).",
			Reason:     "Intentional v0.0.2 security hardening against password brute-force attacks.",
		},
		{
			Domain:     "api_auth",
			Case:       "security:tightened_permissions_and_redaction",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "coverage.go:270",
			V2Behavior: "v2.15.6 allows any authenticated user to invoke /media/scrape/{storage}, DELETE /history/download, DELETE /transfer/queue, DELETE /message/notification, DELETE /subscribe/share/{id}, /subscribe/follow, read raw Storages config on /system/setting/public/Storages, read site secrets on /site/rss and /site/domain/{url}, and pass unvalidated paths/separators in storage endpoints.",
			GoBehavior: "Requires manage permission on scrape/download-history-delete/transfer-queue-delete/subscribe-share-delete/subscribe-follow and superuser on notification-clear; confines non-superuser manage storage access to configured Directories and blocks path separators in mkdir/rename; strips Storages config and site cookie/apikey/token/rss for non-superusers (V3 914abf627, 873c4c708, 75d8b2e44, 3bdf09dc6).",
			Reason:     "Intentional v0.0.2 security hardening closing confirmed v2.15.6 privilege-escalation and credential-exposure gaps.",
		},

		// ---- HARNESS_NORMALIZATION ----
		{
			Domain:     "api_transfer",
			Case:       "transfer:episode_format_recommend_dir",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_files.go:1820",
			V2Behavior: "Recommends an episode_format template string containing {ep} placeholder.",
			GoBehavior: "Recommends an equivalent episode_format template containing {ep} and non-empty sample_file.",
			Reason:     "Multiple valid episode extraction templates match the same directory; comparator verifies valid {ep} template and sample_file.",
		},
		{
			Domain:     "api_search",
			Case:       "search:title_hit, search:media_tmdb_hit, search:last_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_search_media.go:1922",
			V2Behavior: "Returns full Context dicts (meta_info, torrent_info, media_info); /search/title and /search/media/{id} emit raw MetaBase.to_dict() including _-prefixed Python internal parser attrs.",
			GoBehavior: "Verifies exact 34-key MetaInfo equality on /search/last (and all 34 schemas.MetaInfo keys/values on /search/title & /search/media/{id} skipping Python _-prefixed internals), plus core torrent_info and 10 key media_info contract fields.",
			Reason:     "Structural contract check on search result Context items; full 58/68-key MediaInfo parity is enforced separately in api_media and api_recommend_discover.",
		},
	}
}

func parityConditionCountsByDomain(conditions []ParityCondition) map[string]int {
	counts := make(map[string]int, len(conditions))
	for _, c := range conditions {
		counts[normalizeLiveDomainName(c.Domain)]++
	}
	return counts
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
	allConditions := documentedParityConditions()
	condCounts := parityConditionCountsByDomain(allConditions)
	summary := CoverageSummary{
		DocumentedConditions: len(allConditions),
	}

	for _, st := range liveStats {
		summary.LiveDomainsTotal++
		domConds := condCounts[st.Domain]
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
				Domain:     st.Domain,
				Status:     CoverageUnverifiedInventory,
				Kind:       VerificationLiveDifferential,
				Total:      st.Total,
				Passed:     st.Passed,
				Failed:     st.Failed,
				Conditions: domConds,
				Detail:     "skipped: " + reason,
			})
			summary.LiveDomainsSkipped++
			summary.UnverifiedDomains++

		case st.Failed > 0:
			divergedEntries = append(divergedEntries, DomainCoverage{
				Domain:     st.Domain,
				Status:     CoverageDiverged,
				Kind:       VerificationLiveDifferential,
				Total:      st.Total,
				Passed:     st.Passed,
				Failed:     st.Failed,
				Conditions: domConds,
				Detail:     fmt.Sprintf("live V2 differential failed (%d/%d diverged)", st.Failed, st.Total),
			})
			summary.LiveDomainsDiverged++
			summary.DivergedDomains = append(summary.DivergedDomains, st.Domain)

		default:
			alignedEntries = append(alignedEntries, DomainCoverage{
				Domain:     st.Domain,
				Status:     CoverageAligned,
				Kind:       VerificationLiveDifferential,
				Total:      st.Total,
				Passed:     st.Passed,
				Failed:     st.Failed,
				Conditions: domConds,
				Detail:     "live Python V2 vs Go differential passed",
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
	fmt.Fprintf(&b, "  %-22s %-28s %-9s %-10s %s\n", "STATUS", "DOMAIN", "CASES", "CONDITIONS", "VERIFICATION")
	for _, entry := range report.Coverage {
		cases := fmt.Sprintf("%d/%d", entry.Passed, entry.Total)
		condCell := "-"
		if entry.Kind == VerificationLiveDifferential {
			condCell = fmt.Sprintf("%d", entry.Conditions)
		}
		verification := string(entry.Kind)
		if entry.Detail != "" {
			verification += " — " + entry.Detail
		}
		fmt.Fprintf(&b, "  %-22s %-28s %-9s %-10s %s\n", entry.Status, entry.Domain, cases, condCell, verification)
	}

	conditions := report.Conditions
	if len(conditions) == 0 {
		conditions = documentedParityConditions()
	}
	if len(conditions) > 0 {
		catCounts := make(map[string]int, len(parityConditionCategoryOrder))
		for _, c := range conditions {
			catCounts[c.Category]++
		}
		var catParts []string
		for _, cat := range parityConditionCategoryOrder {
			if n := catCounts[cat]; n > 0 {
				catParts = append(catParts, fmt.Sprintf("%d %s", n, cat))
			}
		}
		fmt.Fprintf(&b, "\nDocumented Parity Conditions / Relaxations (%d total: %s):\n",
			len(conditions), strings.Join(catParts, ", "))
		fmt.Fprintf(&b, "  %-25s %-26s %-30s %s\n", "CATEGORY", "DOMAIN", "CODE_REF", "CASE")
		for _, c := range conditions {
			fmt.Fprintf(&b, "  %-25s %-26s %-30s %s\n", c.Category, c.Domain, c.CodeRef, c.Case)
			fmt.Fprintf(&b, "    V2: %s | Go: %s\n", c.V2Behavior, c.GoBehavior)
			fmt.Fprintf(&b, "    Reason: %s\n", c.Reason)
		}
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
