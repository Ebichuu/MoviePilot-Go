// Command v2-parity compares MoviePilot Go against the V2.15.6 parity manifest
// (and optionally cross-checks the manifest directly against a local V2 source tree).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Manifest struct {
	SchemaVersion  int                  `json:"schema_version"`
	V2Version      string               `json:"v2_version"`
	WorkflowEvents []WorkflowEventSpec  `json:"workflow_events"`
	WorkflowAction []WorkflowActionSpec `json:"workflow_actions"`
	ScheduledTasks []ScheduledTaskSpec  `json:"scheduled_tasks"`
	SystemSettings []SystemSettingSpec  `json:"system_settings"`
	SiteSchemas    []string             `json:"site_schemas"`
}

type WorkflowEventSpec struct {
	Name       string `json:"name"`
	Value      string `json:"value"`
	Title      string `json:"title"`
	AIExcluded bool   `json:"ai_excluded"`
}

type WorkflowActionSpec struct {
	Type   string   `json:"type"`
	Params []string `json:"params"`
}

type ScheduledTaskSpec struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SystemSettingSpec struct {
	Key       string   `json:"key"`
	Kind      string   `json:"kind"`
	Consumers []string `json:"consumers"`
}

type Gap struct {
	Domain string `json:"domain"`
	Item   string `json:"item"`
	Detail string `json:"detail"`
}

type Report struct {
	TotalChecks     int                 `json:"total_checks"`
	Passed          int                 `json:"passed"`
	Failed          int                 `json:"failed"`
	ByDomain        map[string]int      `json:"gaps_by_domain"`
	Gaps            []Gap               `json:"gaps"`
	Differential    DifferentialSummary `json:"differential"`
	Coverage        []DomainCoverage    `json:"coverage"`
	CoverageSummary CoverageSummary     `json:"coverage_summary"`
	Conditions      []ParityCondition   `json:"conditions"`
}

type EvaluateOptions struct {
	V2Root    string
	V2Python  string
	RequireV2 bool
}

func main() {
	repoRoot := flag.String("repo", ".", "Go repository root")
	manifestPath := flag.String("manifest", "tools/v2-parity/v2.15.6-parity-manifest.json", "Parity manifest JSON")
	v2Root := flag.String("v2-root", "", "Optional local moviepilot_v2 checkout for manifest drift check and live V2-vs-Go differential testing")
	v2Python := flag.String("v2-python", "", "Optional Python 3 interpreter path for tools/v2-parity/v2_probe.py")
	requireV2 := flag.Bool("require-v2", v2ParityRequired(), "Fail if the live Python V2 differential probe cannot execute (also honored via V2_PARITY_REQUIRE=1)")
	reportOut := flag.String("report", "", "Optional output JSON report path")
	flag.Parse()

	manifest, err := loadManifest(*manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load manifest: %v\n", err)
		os.Exit(2)
	}
	resolvedV2Root := detectV2Root(*repoRoot, *v2Root)
	report, err := EvaluateWithOptions(*repoRoot, manifest, EvaluateOptions{
		V2Root:    resolvedV2Root,
		V2Python:  *v2Python,
		RequireV2: *requireV2,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "evaluate parity: %v\n", err)
		os.Exit(2)
	}
	if *reportOut != "" {
		raw, _ := json.MarshalIndent(report, "", "  ")
		_ = os.WriteFile(*reportOut, raw, 0o644)
	}

	fmt.Print(formatParityReport(report))
	if report.Failed > 0 {
		os.Exit(1)
	}
}

func loadManifest(path string) (Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func Evaluate(repoRoot string, manifest Manifest, v2Root string) (Report, error) {
	return EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{V2Root: v2Root})
}

func EvaluateWithOptions(repoRoot string, manifest Manifest, opts EvaluateOptions) (Report, error) {
	v2Root := opts.V2Root
	rep := Report{
		ByDomain:   make(map[string]int),
		Conditions: documentedParityConditions(),
	}
	domainCounts := make(map[string]domainCounter)
	addResult := func(domain, item string, ok bool, detail string) {
		rep.TotalChecks++
		c := domainCounts[domain]
		c.Total++
		if ok {
			rep.Passed++
			c.Passed++
			domainCounts[domain] = c
			return
		}
		rep.Failed++
		c.Failed++
		domainCounts[domain] = c
		rep.ByDomain[domain]++
		rep.Gaps = append(rep.Gaps, Gap{Domain: domain, Item: item, Detail: detail})
	}

	allProdSrc, err := readProductionGoFiles(filepath.Join(repoRoot, "internal"))
	if err != nil {
		return rep, err
	}
	pkgSrc := func(relDir string) string {
		prefix := filepath.ToSlash(relDir) + "/"
		var b strings.Builder
		for rel, content := range allProdSrc {
			if strings.HasPrefix(rel, prefix) {
				b.WriteString(content)
				b.WriteByte('\n')
			}
		}
		return b.String()
	}

	// Optional V2 source drift verification
	if strings.TrimSpace(v2Root) != "" {
		if typesBytes, err := os.ReadFile(filepath.Join(v2Root, "app/schemas/types.py")); err == nil {
			typesText := string(typesBytes)
			for _, ev := range manifest.WorkflowEvents {
				found := strings.Contains(typesText, `"`+ev.Value+`"`)
				addResult("v2_manifest_drift", "event:"+ev.Value, found, "event value not found in V2 types.py")
			}
		}
	}

	// 1. Workflow Events: exposed in /workflow/event_types AND emitted in production code
	httpWorkflowSrc := allProdSrc["internal/httpapi/workflow.go"]
	eventsPkgSrc := pkgSrc("internal/events")
	nonEventsProdSrc := strings.Builder{}
	for rel, content := range allProdSrc {
		if strings.HasPrefix(rel, "internal/events/") || rel == "internal/httpapi/workflow.go" {
			continue
		}
		nonEventsProdSrc.WriteString(content)
		nonEventsProdSrc.WriteByte('\n')
	}
	emitCorpus := nonEventsProdSrc.String()
	for _, ev := range manifest.WorkflowEvents {
		if ev.AIExcluded {
			continue
		}
		exposed := strings.Contains(httpWorkflowSrc, `"`+ev.Value+`"`)
		addResult("workflow_events_exposed", ev.Value, exposed, "missing from defaultWorkflowEventTypes in internal/httpapi/workflow.go")

		constName := "Type" + ev.Name
		hasConst := strings.Contains(eventsPkgSrc, `"`+ev.Value+`"`)
		emitted := strings.Contains(emitCorpus, `"`+ev.Value+`"`) || (hasConst && strings.Contains(emitCorpus, "events."+constName))
		// Allow canonical aliases documented in workflowEventAliases
		if !emitted && ev.Value == "transfer.complete" {
			emitted = strings.Contains(emitCorpus, "events.TypeOrganizationCompleted") || strings.Contains(emitCorpus, `"organization.completed"`)
		}
		if !emitted && ev.Value == "subscribe.complete" {
			emitted = strings.Contains(emitCorpus, "events.TypeSubscribeCompleted") || strings.Contains(emitCorpus, `"subscribe.completed"`)
		}
		addResult("workflow_events_emitted", ev.Value, emitted, "event is never emitted in Go production code")
	}

	// 2. Workflow Actions & Parameters
	wfSrc := pkgSrc("internal/workflow") + "\n" + allProdSrc["internal/app/workflow_runtime.go"] + "\n" + allProdSrc["internal/app/workflow_actions_extra.go"]
	for _, act := range manifest.WorkflowAction {
		addResult("workflow_actions", act.Type, strings.Contains(wfSrc, `"`+act.Type+`"`), "action type not registered")
		for _, param := range act.Params {
			// Check that the parameter is actually read via Param* or Action.Data["<param>"] (not just declared in default data map)
			readPat := regexp.MustCompile(`(?:ParamString|ParamFloat|ParamInt|ParamBool|ParamStringSlice|ParamIntSlice|Action\.Data\[)\s*\(\s*"` + regexp.QuoteMeta(param) + `"` + `|Action\.Data\["` + regexp.QuoteMeta(param) + `"\]`)
			wired := readPat.MatchString(wfSrc)
			// Special runtime wiring check for FilterTorrentsAction.rule_groups: FilterTorrentRuleGroups must also be set in workflow_runtime.go
			if act.Type == "FilterTorrentsAction" && param == "rule_groups" {
				wired = wired && strings.Contains(allProdSrc["internal/app/workflow_runtime.go"]+"\n"+allProdSrc["internal/app/workflow_actions_extra.go"], "FilterTorrentRuleGroups:")
			}
			addResult("workflow_action_params", act.Type+"."+param, wired, "action parameter is not read/wired in workflow execution")
		}
	}

	// 3. Scheduled Tasks
	schedSrc := allProdSrc["internal/app/scheduler_runtime.go"] + "\n" + allProdSrc["internal/app/app.go"]
	for _, task := range manifest.ScheduledTasks {
		present := strings.Contains(schedSrc, `"`+task.ID+`"`)
		addResult("scheduled_tasks", task.ID, present, "scheduled task "+task.Name+" not registered in scheduler_runtime.go")
	}

	// 4. System Settings: defined in config/env.go AND consumed by target packages (excluding system_env.go schema declarations)
	envSrc := pkgSrc("internal/config")
	httpConsumerSrc := strings.Builder{}
	for rel, content := range allProdSrc {
		if strings.HasPrefix(rel, "internal/httpapi/") && rel != "internal/httpapi/system_env.go" {
			httpConsumerSrc.WriteString(content)
			httpConsumerSrc.WriteByte('\n')
		}
	}
	httpConsumerText := httpConsumerSrc.String()
	pkgConsumerSrc := func(dir string) string {
		if dir == "internal/httpapi" {
			return httpConsumerText
		}
		return pkgSrc(dir)
	}
	for _, setting := range manifest.SystemSettings {
		defined := strings.Contains(envSrc, `"`+setting.Key+`"`)
		addResult("system_settings_schema", setting.Key, defined, "setting key missing from internal/config")

		consumed := false
		for _, dir := range setting.Consumers {
			if strings.Contains(pkgConsumerSrc(dir), setting.Key) {
				consumed = true
				break
			}
		}
		addResult("system_settings_consumed", setting.Key, consumed, "setting key not consumed in runtime packages "+strings.Join(setting.Consumers, ","))
	}

	// 5. Organizer, Scraping, Site Sign-In, Built-in Site Catalog & 20 Site Schemas
	orgAndAppSrc := pkgSrc("internal/organization") + "\n" + pkgSrc("internal/organizationflow") + "\n" + pkgSrc("internal/app") + "\n" + pkgSrc("internal/httpapi")
	addResult("organizer_and_scrape", "parent_dir_media_recognition", strings.Contains(pkgSrc("internal/media"), "ParsePath("), "media.ParsePath parent-directory recognition missing")
	addResult("organizer_and_scrape", "bluray_disc_recognition", strings.Contains(orgAndAppSrc, "BDMV"), "BluRay BDMV disc detection/organization missing")
	addResult("organizer_and_scrape", "companion_subtitle_audio_transfer", strings.Contains(orgAndAppSrc, "Companion") || strings.Contains(orgAndAppSrc, "SubtitleTransferComplete"), "companion subtitle/audio transfer missing")
	addResult("organizer_and_scrape", "best_version_delete_old_file", strings.Contains(orgAndAppSrc, "DeleteReplacedFiles") || strings.Contains(orgAndAppSrc, "removePreviousVersion"), "best-version upgrade old file deletion missing")
	addResult("organizer_and_scrape", "cloud_storage_scraping", strings.Contains(allProdSrc["internal/app/workflow_actions_extra.go"]+allProdSrc["internal/app/directory_monitor.go"], "ScrapeRemote") || strings.Contains(pkgSrc("internal/scraper"), "StorageWriter"), "cloud/remote storage scraping missing in workflow/monitor/scrapeflow")

	signinSrc := allProdSrc["internal/app/site_signin.go"] + "\n" + pkgSrc("internal/indexer")
	addResult("site_signin", "real_pt_attendance_signin", strings.Contains(signinSrc, "attendance.php") && strings.Contains(allProdSrc["internal/app/site_signin.go"], "SignInSite"), "site sign-in only refreshes cookies and lacks real PT attendance/sign-in")

	indexerSrc := pkgSrc("internal/indexer")
	addResult("site_definitions", "builtin_site_catalog", strings.Contains(indexerSrc, "BuiltinSiteCatalog"), "built-in V2 site catalog missing from internal/indexer")
	for _, schema := range manifest.SiteSchemas {
		lower := strings.ToLower(schema)
		matched := strings.Contains(strings.ToLower(indexerSrc), `"`+lower+`"`) || strings.Contains(indexerSrc, "Schema"+schema)
		addResult("site_schemas", schema, matched, "site schema parser "+schema+" missing from internal/indexer")
	}

	// 6. Behavioral Parity Verification (executes real Go transfer, workflow, auth, CookieCloud, Servarr, and Telegram proxy flows)
	evaluateBehavioralParity(allProdSrc, addResult)

	// 7. Two-Sided Differential Parity Verification (runs identical fixtures against real Python V2 and Go)
	diffSummary, diffErr := evaluateDifferentialParity(repoRoot, v2Root, opts.V2Python, opts.RequireV2, addResult)
	if diffErr != nil {
		rep.Differential = diffSummary
		rep.Coverage, rep.CoverageSummary = buildDomainCoverage(domainCounts, diffSummary)
		return rep, diffErr
	}

	liveStats := []LiveDiffDomainStat{
		{
			Domain:        "transfer",
			CheckDomain:   "diff_transfer",
			Ran:           diffSummary.Ran,
			SkippedReason: diffSummary.SkippedReason,
			Total:         diffSummary.TransferTotal,
			Passed:        diffSummary.TransferPass,
			Failed:        diffSummary.TransferFail,
		},
		{
			Domain:        "workflow",
			CheckDomain:   "diff_workflow",
			Ran:           diffSummary.Ran,
			SkippedReason: diffSummary.SkippedReason,
			Total:         diffSummary.WorkflowTotal,
			Passed:        diffSummary.WorkflowPass,
			Failed:        diffSummary.WorkflowFail,
		},
	}

	trimmedV2 := strings.TrimSpace(v2Root)
	v2DirReady := false
	if trimmedV2 != "" {
		if info, statErr := os.Stat(trimmedV2); statErr == nil && info.IsDir() {
			v2DirReady = true
		}
	}

	if v2DirReady {
		subSearchStats, subSearchErr := evaluateSubSearchDifferential(repoRoot, trimmedV2, opts.V2Python, addResult)
		if subSearchErr != nil {
			liveStats = append(liveStats,
				LiveDiffDomainStat{
					Domain:        "subscription",
					CheckDomain:   "diff_subscription",
					Ran:           false,
					SkippedReason: subSearchErr.Error(),
				},
				LiveDiffDomainStat{
					Domain:        "search",
					CheckDomain:   "diff_search",
					Ran:           false,
					SkippedReason: subSearchErr.Error(),
				},
			)
			if opts.RequireV2 {
				rep.Differential = diffSummary
				rep.Coverage, rep.CoverageSummary = buildDomainCoverage(domainCounts, diffSummary, liveStats...)
				return rep, fmt.Errorf("sub/search live V2 differential failed: %w", subSearchErr)
			}
		} else {
			diffSummary.Ran = true
			for _, st := range subSearchStats {
				norm := normalizeLiveDomainName(st.Domain)
				diffSummary.TotalCases += st.Total
				diffSummary.PassedCases += st.Passed
				diffSummary.FailedCases += st.Failed
				switch norm {
				case "subscription":
					diffSummary.SubscriptionTotal = st.Total
					diffSummary.SubscriptionPass = st.Passed
					diffSummary.SubscriptionFail = st.Failed
				case "search":
					diffSummary.SearchTotal = st.Total
					diffSummary.SearchPass = st.Passed
					diffSummary.SearchFail = st.Failed
				}
				liveStats = append(liveStats, LiveDiffDomainStat{
					Domain:      norm,
					CheckDomain: st.Domain,
					Ran:         true,
					Total:       st.Total,
					Passed:      st.Passed,
					Failed:      st.Failed,
				})
			}
		}

		apiSuites := []struct {
			domain      string
			checkDomain string
			eval        func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
			assign      func(st APIDiffStats)
		}{
			{
				domain:      "api",
				checkDomain: "diff_api",
				eval:        evaluateAPIDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APITotal = st.Total
					diffSummary.APIPass = st.Passed
					diffSummary.APIFail = st.Failed
				},
			},
			{
				domain:      "api_auth",
				checkDomain: "diff_api_auth",
				eval:        evaluateAPIAuthDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIAuthTotal = st.Total
					diffSummary.APIAuthPass = st.Passed
					diffSummary.APIAuthFail = st.Failed
				},
			},
			{
				domain:      "api_history",
				checkDomain: "diff_api_history",
				eval:        evaluateAPIHistoryDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIHistoryTotal = st.Total
					diffSummary.APIHistoryPass = st.Passed
					diffSummary.APIHistoryFail = st.Failed
				},
			},
			{
				domain:      "api_storage",
				checkDomain: "diff_api_storage",
				eval:        evaluateAPIStorageDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIStorageTotal = st.Total
					diffSummary.APIStoragePass = st.Passed
					diffSummary.APIStorageFail = st.Failed
				},
			},
			{
				domain:      "api_transfer",
				checkDomain: "diff_api_transfer",
				eval:        evaluateAPITransferDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APITransferTotal = st.Total
					diffSummary.APITransferPass = st.Passed
					diffSummary.APITransferFail = st.Failed
				},
			},
			{
				domain:      "api_download",
				checkDomain: "diff_api_download",
				eval:        evaluateAPIDownloadDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIDownloadTotal = st.Total
					diffSummary.APIDownloadPass = st.Passed
					diffSummary.APIDownloadFail = st.Failed
				},
			},
			{
				domain:      "api_system_write",
				checkDomain: "diff_api_system_write",
				eval:        evaluateAPISystemWriteDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISystemWriteTotal = st.Total
					diffSummary.APISystemWritePass = st.Passed
					diffSummary.APISystemWriteFail = st.Failed
				},
			},
			{
				domain:      "api_site_write",
				checkDomain: "diff_api_site_write",
				eval:        evaluateAPISiteWriteDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISiteWriteTotal = st.Total
					diffSummary.APISiteWritePass = st.Passed
					diffSummary.APISiteWriteFail = st.Failed
				},
			},
			{
				domain:      "api_users_mfa",
				checkDomain: "diff_api_users_mfa",
				eval:        evaluateAPIUsersMFADifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIUsersMFATotal = st.Total
					diffSummary.APIUsersMFAPass = st.Passed
					diffSummary.APIUsersMFAFail = st.Failed
				},
			},
			{
				domain:      "api_subscribe",
				checkDomain: "diff_api_subscribe",
				eval:        evaluateAPISubscribeDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISubscribeTotal = st.Total
					diffSummary.APISubscribePass = st.Passed
					diffSummary.APISubscribeFail = st.Failed
				},
			},
			{
				domain:      "api_workflow",
				checkDomain: "diff_api_workflow",
				eval:        evaluateAPIWorkflowDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIWorkflowTotal = st.Total
					diffSummary.APIWorkflowPass = st.Passed
					diffSummary.APIWorkflowFail = st.Failed
				},
			},
			{
				domain:      "api_search",
				checkDomain: "diff_api_search",
				eval:        evaluateAPISearchDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISearchTotal = st.Total
					diffSummary.APISearchPass = st.Passed
					diffSummary.APISearchFail = st.Failed
				},
			},
			{
				domain:      "api_media",
				checkDomain: "diff_api_media",
				eval:        evaluateAPIMediaDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIMediaTotal = st.Total
					diffSummary.APIMediaPass = st.Passed
					diffSummary.APIMediaFail = st.Failed
				},
			},
			{
				domain:      "api_message_webhook",
				checkDomain: "diff_api_message_webhook",
				eval:        evaluateAPIMessageWebhookDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIMessageWebhookTotal = st.Total
					diffSummary.APIMessageWebhookPass = st.Passed
					diffSummary.APIMessageWebhookFail = st.Failed
				},
			},
			{
				domain:      "api_mediaserver",
				checkDomain: "diff_api_mediaserver",
				eval:        evaluateAPIMediaServerDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIMediaServerTotal = st.Total
					diffSummary.APIMediaServerPass = st.Passed
					diffSummary.APIMediaServerFail = st.Failed
				},
			},
			{
				domain:      "api_dashboard",
				checkDomain: "diff_api_dashboard",
				eval:        evaluateAPIDashboardDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIDashboardTotal = st.Total
					diffSummary.APIDashboardPass = st.Passed
					diffSummary.APIDashboardFail = st.Failed
				},
			},
			{
				domain:      "api_site_read",
				checkDomain: "diff_api_site_read",
				eval:        evaluateAPISiteReadDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISiteReadTotal = st.Total
					diffSummary.APISiteReadPass = st.Passed
					diffSummary.APISiteReadFail = st.Failed
				},
			},
			{
				domain:      "api_recommend_discover",
				checkDomain: "diff_api_recommend_discover",
				eval:        evaluateAPIRecommendDiscoverDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIRecommendDiscoverTotal = st.Total
					diffSummary.APIRecommendDiscoverPass = st.Passed
					diffSummary.APIRecommendDiscoverFail = st.Failed
				},
			},
			{
				domain:      "api_torrent_cache",
				checkDomain: "diff_api_torrent_cache",
				eval:        evaluateAPITorrentCacheDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APITorrentCacheTotal = st.Total
					diffSummary.APITorrentCachePass = st.Passed
					diffSummary.APITorrentCacheFail = st.Failed
				},
			},
			{
				domain:      "api_plugin",
				checkDomain: "diff_api_plugin",
				eval:        evaluateAPIPluginDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APIPluginTotal = st.Total
					diffSummary.APIPluginPass = st.Passed
					diffSummary.APIPluginFail = st.Failed
				},
			},
			{
				domain:      "api_system_read",
				checkDomain: "diff_api_system_read",
				eval:        evaluateAPISystemReadDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.APISystemReadTotal = st.Total
					diffSummary.APISystemReadPass = st.Passed
					diffSummary.APISystemReadFail = st.Failed
				},
			},
			{
				domain:      "bg_download_transfer",
				checkDomain: "diff_bg_download_transfer",
				eval:        evaluateBGDownloadTransferDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.BGDownloadTransferTotal = st.Total
					diffSummary.BGDownloadTransferPass = st.Passed
					diffSummary.BGDownloadTransferFail = st.Failed
				},
			},
			{
				domain:      "bg_subscribe_refresh_rss",
				checkDomain: "diff_bg_subscribe_refresh_rss",
				eval:        evaluateBGSubscribeRefreshRSSDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.BGSubscribeRefreshRSSTotal = st.Total
					diffSummary.BGSubscribeRefreshRSSPass = st.Passed
					diffSummary.BGSubscribeRefreshRSSFail = st.Failed
				},
			},
			{
				domain:      "bg_delete_linkage",
				checkDomain: "diff_bg_delete_linkage",
				eval:        evaluateBGDeleteLinkageDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.BGDeleteLinkageTotal = st.Total
					diffSummary.BGDeleteLinkagePass = st.Passed
					diffSummary.BGDeleteLinkageFail = st.Failed
				},
			},
			{
				domain:      "bg_site_sync",
				checkDomain: "diff_bg_site_sync",
				eval:        evaluateBGSiteSyncDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.BGSiteSyncTotal = st.Total
					diffSummary.BGSiteSyncPass = st.Passed
					diffSummary.BGSiteSyncFail = st.Failed
				},
			},
			{
				domain:      "bg_mediaserver_sync",
				checkDomain: "diff_bg_mediaserver_sync",
				eval:        evaluateBGMediaServerSyncDifferential,
				assign: func(st APIDiffStats) {
					diffSummary.BGMediaServerSyncTotal = st.Total
					diffSummary.BGMediaServerSyncPass = st.Passed
					diffSummary.BGMediaServerSyncFail = st.Failed
				},
			},
		}

		for _, suite := range apiSuites {
			st, suiteErr := suite.eval(repoRoot, trimmedV2, opts.V2Python, addResult)
			if suiteErr != nil {
				liveStats = append(liveStats, LiveDiffDomainStat{
					Domain:        suite.domain,
					CheckDomain:   suite.checkDomain,
					Ran:           false,
					SkippedReason: suiteErr.Error(),
				})
				if opts.RequireV2 {
					rep.Differential = diffSummary
					rep.Coverage, rep.CoverageSummary = buildDomainCoverage(domainCounts, diffSummary, liveStats...)
					return rep, fmt.Errorf("%s live V2 differential failed: %w", suite.domain, suiteErr)
				}
				continue
			}
			diffSummary.Ran = true
			diffSummary.TotalCases += st.Total
			diffSummary.PassedCases += st.Passed
			diffSummary.FailedCases += st.Failed
			suite.assign(st)
			checkDomain := strings.TrimSpace(st.Domain)
			if checkDomain == "" {
				checkDomain = suite.checkDomain
			}
			liveStats = append(liveStats, LiveDiffDomainStat{
				Domain:      suite.domain,
				CheckDomain: checkDomain,
				Ran:         true,
				Total:       st.Total,
				Passed:      st.Passed,
				Failed:      st.Failed,
			})
		}
	}

	rep.Differential = diffSummary
	rep.Coverage, rep.CoverageSummary = buildDomainCoverage(domainCounts, diffSummary, liveStats...)
	return rep, nil
}

func readProductionGoFiles(root string) (map[string]string, error) {
	files := make(map[string]string)
	parent := filepath.Dir(root)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(parent, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	return files, err
}
