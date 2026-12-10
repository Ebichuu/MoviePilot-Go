package subscription

import (
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
)

func TestV2BuiltinFilterRulesStrictParity(t *testing.T) {
	zero := 0.0
	half := 0.5
	two := 2.0
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

	// V2 v2.15.6 BUILTIN_RULE_SET rules work as expected.
	v2Groups := []V2FilterRuleGroup{
		{Name: "v2", RuleString: "FREE & 4K & H265 > WEBDL & DOLBY & HDR"},
	}
	cFree4K := Candidate{
		Key: "free4k",
		Resource: indexer.Resource{
			Title:                "Dune.2021.2160p.HEVC.BluRay",
			DownloadVolumeFactor: &zero,
			UploadVolumeFactor:   &two,
		},
	}
	cWebDVHDR := Candidate{
		Key: "webdvhdr",
		Resource: indexer.Resource{
			Title: "Dune.2021.2160p.WEB-DL.DV.HDR10+",
		},
	}
	got, err := FilterV2Candidates([]Candidate{cFree4K, cWebDVHDR}, []string{"v2"}, v2Groups, nil, V2FilterMedia{}, now)
	if err != nil {
		t.Fatalf("FilterV2Candidates(v2): %v", err)
	}
	if len(got) != 2 || got[0].Key != "free4k" || got[0].Resource.PriOrder != 100 ||
		got[1].Key != "webdvhdr" || got[1].Resource.PriOrder != 99 {
		t.Fatalf("unexpected V2 builtin priorities: %+v", got)
	}

	// Non-V2 Go-only IDs (2XFREE, H50, H30, HR, AV1, DV, HDR10P, WEB, IMAX) are unknown rules in V2 and evaluate to false.
	nonV2Groups := []V2FilterRuleGroup{
		{Name: "ext", RuleString: "2XFREE | H50 | H30 | HR | AV1 | DV | HDR10P | WEB | IMAX"},
	}
	cAllTokens := Candidate{
		Key: "all",
		Resource: indexer.Resource{
			Title:                "Dune.2021.2160p.AV1.IMAX.WEB-DL.DV.HDR10+",
			DownloadVolumeFactor: &half,
			UploadVolumeFactor:   &two,
			HitAndRun:            true,
		},
	}
	nonV2Got, err := FilterV2Candidates([]Candidate{cAllTokens}, []string{"ext"}, nonV2Groups, nil, V2FilterMedia{}, now)
	if err != nil {
		t.Fatalf("FilterV2Candidates(non-v2): %v", err)
	}
	if len(nonV2Got) != 0 {
		t.Fatalf("expected 0 matched for non-V2 builtin IDs, got %+v", nonV2Got)
	}

	// DefaultBestVersionRuleString must not reference non-V2 builtin AV1.
	av1Only := Candidate{Key: "av1", Resource: indexer.Resource{Title: "Dune.2021.AV1.mkv"}}
	evalAV1, err := EvaluateBestVersionUpgrade(av1Only, nil, nil, nil, nil, V2FilterMedia{}, now)
	if err != nil {
		t.Fatalf("EvaluateBestVersionUpgrade(av1): %v", err)
	}
	if evalAV1.Matched || evalAV1.PriOrder != 0 {
		t.Fatalf("expected AV1-only title unmatched under V2 builtins, got %+v", evalAV1)
	}
}

func TestDefaultBestVersionRuleProgressionAndCompletion(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

	webdl1080 := Candidate{Key: "web1080", Resource: indexer.Resource{Title: "Dune.2021.1080p.WEB-DL.H265.中字"}}
	remux4k := Candidate{Key: "remux4k", Resource: indexer.Resource{Title: "Dune.2021.2160p.UHD.BluRay.REMUX.HEVC.简繁中字"}}
	bdmv4k := Candidate{Key: "bdmv4k", Resource: indexer.Resource{Title: "Dune.2021.2160p.UHD.Blu-Ray.HEVC.BD100.中字"}}

	scored := ScoreDefaultBestVersionCandidates([]Candidate{webdl1080, remux4k, bdmv4k}, V2FilterMedia{}, now)
	if len(scored) != 3 {
		t.Fatalf("scored len = %d", len(scored))
	}
	if !(scored[2].Resource.PriOrder == 100 && scored[1].Resource.PriOrder == 99 && scored[0].Resource.PriOrder < scored[1].Resource.PriOrder) {
		t.Fatalf("unexpected best-version tier ordering: web1080=%d remux4k=%d bdmv4k=%d",
			scored[0].Resource.PriOrder, scored[1].Resource.PriOrder, scored[2].Resource.PriOrder)
	}

	// Simulate wash progression: start at 1080p WEB-DL -> upgrade to 4K REMUX (not terminal) -> upgrade to 4K BDMV (terminal 100)
	cur := scored[0].Resource.PriOrder
	evalRemux, err := EvaluateBestVersionUpgrade(remux4k, &cur, nil, nil, nil, V2FilterMedia{}, now)
	if err != nil || !evalRemux.Matched || !evalRemux.UpgradeAllowed || evalRemux.WillComplete || evalRemux.Rank != 2 {
		t.Fatalf("unexpected remux eval: %+v err=%v", evalRemux, err)
	}

	// Same or lower tier must be rejected
	cur = evalRemux.PriOrder
	evalDowngrade, err := EvaluateBestVersionUpgrade(webdl1080, &cur, nil, nil, nil, V2FilterMedia{}, now)
	if err != nil || evalDowngrade.UpgradeAllowed {
		t.Fatalf("expected downgrade blocked: %+v err=%v", evalDowngrade, err)
	}

	// Top tier (100) upgrades and completes wash
	evalTop, err := EvaluateBestVersionUpgrade(bdmv4k, &cur, nil, nil, nil, V2FilterMedia{}, now)
	if err != nil || !evalTop.Matched || !evalTop.UpgradeAllowed || !evalTop.WillComplete || evalTop.Rank != 1 {
		t.Fatalf("unexpected top eval: %+v err=%v", evalTop, err)
	}
}
