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
	ConditionCategorySecurityHardening    = "SECURITY_HARDENING"
	ConditionCategoryUpstreamV2Bug        = "UPSTREAM_V2_BUG"
	ConditionCategoryClosedSourceV2Stub   = "CLOSED_SOURCE_V2_STUB"
	ConditionCategoryIntentionalCompat    = "INTENTIONAL_COMPAT_DIFF"
	ConditionCategoryHarnessNormalization = "HARNESS_NORMALIZATION"
)

// ParityCondition records a single audited conditional pass, security hardening,
// confirmed upstream V2 bug, closed-source V2 stub, or semantic comparator
// normalization inside tools/v2-parity.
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
	ConditionCategorySecurityHardening,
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
		// ---- SECURITY_HARDENING ----
		{
			Domain:     "api_auth",
			Case:       "GET /api/v1/mfa/status/{username}",
			Category:   ConditionCategorySecurityHardening,
			CodeRef:    "diff_api_auth.go:893",
			V2Behavior: "Public unauthenticated endpoint exposing any user's MFA enrollment status.",
			GoBehavior: "Requires authenticated self or superuser; rejects anonymous and cross-user requests.",
			Reason:     "Intentional security hardening preventing unauthenticated username and MFA status enumeration.",
		},
		{
			Domain:     "api_storage",
			Case:       "storage:security_* (5 traversal & root-delete cases)",
			Category:   ConditionCategorySecurityHardening,
			CodeRef:    "diff_api_files.go:1738",
			V2Behavior: "LocalStorage is unjailed and allows ../ traversal or host filesystem access outside storage root.",
			GoBehavior: "Jails local storage to configured root and rejects ../ escape or '.' root delete with HTTP 400 success=false.",
			Reason:     "Intentional path-traversal sandbox hardening; verifies outside sentinel files remain untouched and unleaked.",
		},
		{
			Domain:     "api_site_read",
			Case:       "site_read:list_sites, rss_sites_filtered, get_site_*",
			Category:   ConditionCategorySecurityHardening,
			CodeRef:    "diff_api_dash_site.go:2173",
			V2Behavior: "Returns plaintext cookie, apikey, and token credentials in site read JSON responses.",
			GoBehavior: "Redacts cookie, apikey, and token to null while preserving all 21 V2 schemas.Site keys and non-secret values.",
			Reason:     "Intentional credential-protection hardening so encrypted site secrets are never leaked back over read APIs.",
		},
		{
			Domain:     "api_system_read",
			Case:       "img:disallowed_*/invalid_*/non_image_*/svg_*, cache_img:disallowed_host_ssrf",
			Category:   ConditionCategorySecurityHardening,
			CodeRef:    "diff_api_sys_read.go:1451",
			V2Behavior: "Returns HTTP 200 with JSON null when image proxy SSRF, scheme, or content-type validation fails.",
			GoBehavior: "Rejects disallowed hosts, schemes, non-images, and SVG with explicit HTTP 4xx/502 error (and sets X-Content-Type-Options: nosniff on valid images).",
			Reason:     "Intentional SSRF/XSS hardening with explicit HTTP error signaling; comparator verifies neither side serves image bytes.",
		},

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
			CodeRef:    "diff_api_files.go:1464",
			V2Behavior: "app/modules/filemanager/__init__.py:197,217 returns None instead of (None, errmsg), causing storage.py:34,66 unpack TypeError (HTTP 500).",
			GoBehavior: "Returns HTTP 200 {\"success\":false,\"message\":\"...\"} consistently with /storage/auth_url/local.",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 None-unpacking bug on unsupported local storage QR/check endpoints.",
		},
		{
			Domain:     "api_mediaserver",
			Case:       "mediaserver:exists_local_tv_season_hit",
			Category:   ConditionCategoryUpstreamV2Bug,
			CodeRef:    "diff_api_msg_ms.go:2373",
			V2Behavior: "app/db/mediaserver_oper.py:126 checks int season against string-keyed JSON seasoninfo, erroneously returning success=false.",
			GoBehavior: "Normalizes season key lookup and returns success=true with data.item.id=\"emby-series-1\".",
			Reason:     "Confirmed upstream MoviePilot v2.15.6 int-vs-str JSON key bug in local media server season lookup.",
		},

		// ---- CLOSED_SOURCE_V2_STUB ----
		{
			Domain:     "api_site_write",
			Case:       "site_write:* (CookieCloud sync & auth catalog)",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_ops.go:1564",
			V2Behavior: "Open-source moviepilot_v2 omits closed-source app.helper.sites.SitesHelper; probe_api_ops.py injects deterministic fixture indexers.",
			GoBehavior: "Runs real Go site handlers, SQLite store, and CookieCloud sync against the same fixture indexers and fake CookieCloud server.",
			Reason:     "Upstream V2 site indexer table is closed-source; stubbing only SitesHelper allows real open-source V2 site.py and CookieCloudChain execution.",
		},
		{
			Domain:     "api_search",
			Case:       "search:title_*, search:media_*",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_search_media.go:1409",
			V2Behavior: "probe_api_search_media.py injects deterministic SitesHelper fixture pointing to the shared local fake NexusPHP server.",
			GoBehavior: "Runs Go search endpoints via a local test adapter querying the exact same fake NexusPHP HTML server on 127.0.0.1.",
			Reason:     "Upstream V2 SitesHelper is closed-source and Go production indexer blocks private loopback IPs; both parse identical fake NexusPHP responses.",
		},
		{
			Domain:     "api_site_read",
			Case:       "site_read:auth_sites, supporting, category_supported, resource_*",
			Category:   ConditionCategoryClosedSourceV2Stub,
			CodeRef:    "diff_api_dash_site.go:2360",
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

		// ---- INTENTIONAL_COMPAT_DIFF ----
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
			Domain:     "api_auth",
			Case:       "superuser/manage insufficient-privilege rejection status",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_auth.go:638",
			V2Behavior: "get_current_active_superuser / get_current_active_manage_user raise HTTP 400 (\"用户权限不足\").",
			GoBehavior: "Returns standard HTTP 403 Forbidden (\"用户权限不足\") for insufficient-privilege rejections.",
			Reason:     "Deliberate HTTP semantics alignment (403 Forbidden vs V2's 400 Bad Request); auth-tier enforcement matrix matches 100%.",
		},
		{
			Domain:     "api_system_write",
			Case:       "system_write:runscheduler_unknown_jobid",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_ops.go:2085",
			V2Behavior: "Scheduler.start silently no-ops unknown job IDs and returns HTTP 200 success=true.",
			GoBehavior: "Explicitly rejects unknown job IDs with HTTP 200 success=false (\"后台服务不存在\").",
			Reason:     "Deliberate fail-loud improvement so callers receive an error instead of a silent success on invalid job IDs.",
		},
		{
			Domain:     "api_system_write",
			Case:       "system_write:env_post_invalid_int",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_ops.go:2138",
			V2Behavior: "generic_type_converter resets invalid integer strings to default with a warning (HTTP 200 success=true).",
			GoBehavior: "Strictly rejects non-integer strings with HTTP 200 success=false without overwriting persisted configuration.",
			Reason:     "Deliberate strict config validation preventing silent data loss when invalid integers are submitted to /system/env.",
		},
		{
			Domain:     "api_users_mfa",
			Case:       "login:inactive_user, login:otp_required_wrong_code",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_users.go:1715",
			V2Behavior: "Returns HTTP 401 with generic message \"用户名或密码错误\" for inactive accounts and invalid OTP codes.",
			GoBehavior: "Returns HTTP 401 with identical JSON envelope but specific messages (\"用户未激活\" / \"用户名、密码或验证码错误\").",
			Reason:     "Known error-wording delta on POST /login/access-token; HTTP 401 status and error envelope keys match identically.",
		},
		{
			Domain:     "api_users_mfa",
			Case:       "user:*_non_superuser* (6 privilege cases)",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_users.go:1719",
			V2Behavior: "Raises HTTP 400 (\"用户权限不足\") for non-superuser user management operations.",
			GoBehavior: "Returns HTTP 403 (\"用户权限不足\") with identical error envelope and message.",
			Reason:     "Deliberate HTTP 403 Forbidden usage for authorization failures across Go user/admin middleware.",
		},
		{
			Domain:     "api_users_mfa",
			Case:       "user:list_admin, user:current_*, user:get_*",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_users.go:2005",
			V2Behavior: "schemas.User emits 9 keys (id, name, email, is_active, is_superuser, avatar, is_otp, permissions, settings).",
			GoBehavior: "projectUserV2 emits all 9 V2 keys plus an additive nickname key (and settings.nickname).",
			Reason:     "Additive nickname field for UI display; all 9 V2 User keys and core fields match V2.",
		},
		{
			Domain:     "api_workflow",
			Case:       "wf:list_*, wf:get_dag_*",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_sub_wf.go:3266",
			V2Behavior: "Serializes unset optional workflow string fields (timer, description) as JSON null.",
			GoBehavior: "Serializes unset Workflow.Timer and Description as empty string \"\".",
			Reason:     "Go struct uses string zero-value \"\" instead of nullable *string; frontend treats null and \"\" equivalently.",
		},
		{
			Domain:     "api_workflow",
			Case:       "wf:event_types",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_sub_wf.go:3670",
			V2Behavior: "Includes AI agent events (agent.*) in /api/v1/workflow/event_types.",
			GoBehavior: "Excludes AI agent.* events per Go's non-AI design boundary; all non-AI events match identically.",
			Reason:     "AI/LLM/Agent features are explicitly excluded by design in MoviePilot Go.",
		},
		{
			Domain:     "api_search",
			Case:       "search:recommend_disabled",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_search_media.go:2079",
			V2Behavior: "GET /api/v1/search/recommend is an AI-agent recommendation endpoint (disabled when AI_AGENT_ENABLE=false).",
			GoBehavior: "Returns HTTP 200 Response{success:false} because AI recommendation is excluded by design.",
			Reason:     "AI/LLM/Agent capabilities are outside Go's design scope; comparator verifies honest disabled envelope.",
		},
		{
			Domain:     "api_plugin",
			Case:       "plugin:remotes_bad_token",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_p3_display.go:2025",
			V2Behavior: "Rejects invalid static token on GET /api/v1/plugin/remotes with HTTP 403 Forbidden.",
			GoBehavior: "requireFrontendOrBearerToken rejects invalid token with HTTP 401 Unauthorized.",
			Reason:     "Go authentication middleware uses standard HTTP 401 for missing/invalid credentials; both sides reject access.",
		},
		{
			Domain:     "api_system_read",
			Case:       "global:wrong_token_rejected, global:missing_token_rejected",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_sys_read.go:1311",
			V2Behavior: "Returns HTTP 403 (wrong token) or HTTP 422 (missing required query param) on GET /api/v1/system/global.",
			GoBehavior: "Returns HTTP 401 Unauthorized for both missing and wrong token.",
			Reason:     "Go static-token auth middleware standardizes missing/invalid token rejections on HTTP 401.",
		},
		{
			Domain:     "api_system_read",
			Case:       "progress:sse_idle_batchrename",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_api_sys_read.go:1915",
			V2Behavior: "Emits SSE frame `data: null` on GET /api/v1/system/progress/{type} when progress key never started.",
			GoBehavior: "Emits structured idle object `data: {\"enable\":false,\"value\":0,\"text\":\"\",\"data\":{}}`.",
			Reason:     "Deliberate typed idle payload preventing null-dereference issues in SSE clients while signaling enable=false.",
		},
		{
			Domain:     "bg_site_sync",
			Case:       "userdata:expired_cookie_rejected",
			Category:   ConditionCategoryIntentionalCompat,
			CodeRef:    "diff_bg_sync.go:1817",
			V2Behavior: "Persists a SiteUserData row with non-empty err_msg and empty username when cookie authentication fails.",
			GoBehavior: "Returns refresh error and skips persisting an empty/failed site_userdata row.",
			Reason:     "Go avoids polluting historical site_userdata tables with empty failed rows; neither side records valid userdata.",
		},

		// ---- HARNESS_NORMALIZATION ----
		{
			Domain:     "api",
			Case:       "media:recognize_file",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api.go:942",
			V2Behavior: "Returns full MetaBase dictionary inside meta_info.",
			GoBehavior: "Exact top-level keys match; meta_info is compared on 9 core recognition fields (isfile, title, name, en_name, year, type, resource_pix, resource_type, edition).",
			Reason:     "Core recognition fields are verified strictly while ignoring non-essential internal MetaBase helper fields.",
		},
		{
			Domain:     "api_history",
			Case:       "history:transfer_list_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_files.go:1524",
			V2Behavior: "Failed transfer history rows may serialize empty dest as null or \"\".",
			GoBehavior: "Normalizes empty dest (\"\" vs null) while strictly verifying id, src, dest, mode, type, title, year, status, and side effects.",
			Reason:     "Nullable string serialization difference between SQLAlchemy Optional[str] and Go string on failed records without destination.",
		},
		{
			Domain:     "api_storage",
			Case:       "storage:list_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_files.go:1638",
			V2Behavior: "Returns host-absolute paths ({{ROOT}}/work/...) and null extension for directories.",
			GoBehavior: "Returns sandbox-relative paths (/work/...) and \"\" extension for directories.",
			Reason:     "Result of Go's jailed local storage root; comparator strips {{ROOT}} from V2 paths and equates \"\"/null for directory extension.",
		},
		{
			Domain:     "api_transfer",
			Case:       "transfer:episode_format_recommend_dir",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_files.go:1843",
			V2Behavior: "Recommends an episode_format template string containing {ep} placeholder.",
			GoBehavior: "Recommends an equivalent episode_format template containing {ep} and non-empty sample_file.",
			Reason:     "Multiple valid episode extraction templates match the same directory; comparator verifies valid {ep} template and sample_file.",
		},
		{
			Domain:     "api_subscribe",
			Case:       "sub:list_*, sub:get_*, sub:media_*, sub:history_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_sub_wf.go:3087",
			V2Behavior: "Returns full Pydantic schemas.Subscribe / SubscribeHistory objects.",
			GoBehavior: "Comparator verifies core subscribe fields (name, type, year, username, media_source, media_id, season, tmdbid, total_episode, lack_episode) plus DB and scheduler side effects.",
			Reason:     "Focused semantic field comparison across seeded/created subscriptions; excludes auto-generated timestamps and IDs.",
		},
		{
			Domain:     "api_search",
			Case:       "search:title_hit, search:media_tmdb_hit, search:last_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_search_media.go:1922",
			V2Behavior: "Returns full Context dicts (meta_info, torrent_info, media_info).",
			GoBehavior: "Comparator verifies core context/torrent_info/meta_info keys and values plus 10 key media_info fields rather than full key-set equality on nested torrent_info/meta_info.",
			Reason:     "Structural contract check on search result Context items; full 58/68-key MediaInfo parity is enforced separately in api_media.",
		},
		{
			Domain:     "api_media",
			Case:       "media:search_person, tmdb/douban/bangumi credits & person",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_search_media.go:2364",
			V2Behavior: "Returns full ~30-key Pydantic schemas.MediaPerson objects.",
			GoBehavior: "Comparator checks core person fields (source, id, name, character, biography, profile_path/avatar/images) rather than full MediaPerson key-set equality.",
			Reason:     "MediaPerson objects omit unused cross-provider optional fields in Go; core UI-consumed person fields are verified against V2.",
		},
		{
			Domain:     "api_mediaserver",
			Case:       "mediaserver:play_nested_path, library_*, latest_*, playing_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_msg_ms.go:2339",
			V2Behavior: "Emits unescaped slash in nested item play URLs and appends #mp_sig=...&mp_purpose=image_proxy fragment to local image URLs.",
			GoBehavior: "URL-escapes nested item slashes (%2F) and omits V2's #mp_sig fragment; comparator normalizes escaping and strips #mp_sig.",
			Reason:     "Runtime-specific URL encoding and HMAC fragment signature normalization; host, path, query params, and metadata match strictly.",
		},
		{
			Domain:     "api_recommend_discover",
			Case:       "recommend:*, discover:*, anilist:detail_*",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_p3_display.go:1694",
			V2Behavior: "Returns full 58-key schemas.MediaInfo objects.",
			GoBehavior: "Comparator currently checks 16 core MediaInfo keys/values rather than full 58-key set equality (unlike diff_api_search_media.go).",
			Reason:     "Historical core-key comparator in diff_api_p3_display.go; candidate for future tightening to full 58-key parity.",
		},
		{
			Domain:     "api_recommend_discover",
			Case:       "anilist:credits, anilist:person",
			Category:   ConditionCategoryHarnessNormalization,
			CodeRef:    "diff_api_p3_display.go:1790",
			V2Behavior: "Returns full ~30-key Pydantic schemas.MediaPerson objects.",
			GoBehavior: "Go emits sparse AniList MediaPerson maps (~9-15 keys); comparator verifies non-empty core person fields.",
			Reason:     "Go AniList person handlers omit unused TMDB/Douban-specific MediaPerson fields; core AniList person fields match V2.",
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
