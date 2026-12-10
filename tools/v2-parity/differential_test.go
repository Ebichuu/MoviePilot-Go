package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fixtures := defaultDiffFixtures()
	got, err := runGoDifferential(fixtures)
	if err != nil {
		t.Fatalf("runGoDifferential failed: %v", err)
	}
	if !got.OK {
		t.Fatalf("expected Go differential output OK=true")
	}

	if len(got.MediaPathResults) != len(fixtures.MediaPathCases) {
		t.Errorf("media_path results=%d, want %d", len(got.MediaPathResults), len(fixtures.MediaPathCases))
	}
	if len(got.RenameResults) != len(fixtures.RenameCases) {
		t.Errorf("rename results=%d, want %d", len(got.RenameResults), len(fixtures.RenameCases))
	}
	if len(got.WashResults) != len(fixtures.WashCases) {
		t.Errorf("wash results=%d, want %d", len(got.WashResults), len(fixtures.WashCases))
	}
	if len(got.BluRayResults) != len(fixtures.BluRayCases) {
		t.Errorf("bluray results=%d, want %d", len(got.BluRayResults), len(fixtures.BluRayCases))
	}
	if len(got.CompanionResults) != len(fixtures.CompanionCases) {
		t.Errorf("companion results=%d, want %d", len(got.CompanionResults), len(fixtures.CompanionCases))
	}
	if len(got.TorrentFilterResults) != len(fixtures.TorrentFilterCases) {
		t.Errorf("torrent_filter results=%d, want %d", len(got.TorrentFilterResults), len(fixtures.TorrentFilterCases))
	}
	if len(got.ConditionResults) != len(fixtures.ConditionCases) {
		t.Errorf("condition results=%d, want %d", len(got.ConditionResults), len(fixtures.ConditionCases))
	}
	if len(got.DAGResults) != len(fixtures.DAGCases) {
		t.Errorf("dag results=%d, want %d", len(got.DAGResults), len(fixtures.DAGCases))
	}

	// Verify key Go invariants directly on the shared fixtures.
	if got.ConditionResults["unknown_variable_error"].IsError != true {
		t.Errorf("expected unknown_variable_error to return error")
	}
	if got.ConditionResults["syntax_error"].IsError != true {
		t.Errorf("expected syntax_error to return error")
	}
	if !got.BluRayResults["bdmv_and_certificate"].IsBluRay {
		t.Errorf("expected bdmv_and_certificate to be detected as Blu-ray")
	}
	if got.BluRayResults["regular_movie_dir"].IsBluRay {
		t.Errorf("expected regular_movie_dir not to be detected as Blu-ray")
	}
}

func TestDifferentialRequireV2FlagEnforcement(t *testing.T) {
	t.Parallel()

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repoRoot, "tools", "v2-parity", "v2.15.6-parity-manifest.json")
	manifest, err := loadManifest(manifestPath)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	// 1. Missing v2-root with RequireV2=false skips cleanly (CI default).
	repSkip, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    "",
		RequireV2: false,
	})
	if err != nil {
		t.Fatalf("expected skip without error when RequireV2=false, got: %v", err)
	}
	if repSkip.Differential.Ran {
		t.Fatalf("expected Differential.Ran=false when V2Root is empty")
	}

	// 2. Missing v2-root with RequireV2=true must fail.
	if _, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    "",
		RequireV2: true,
	}); err == nil {
		t.Fatalf("expected error when RequireV2=true and V2Root is empty")
	}

	// 3. Invalid v2-root with RequireV2=true must fail.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist-v2")
	if _, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    missingDir,
		RequireV2: true,
	}); err == nil {
		t.Fatalf("expected error when RequireV2=true and V2Root does not exist")
	}

	// 4. Invalid v2-root with RequireV2=false skips cleanly.
	repMissingSkip, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    missingDir,
		RequireV2: false,
	})
	if err != nil {
		t.Fatalf("expected skip without error for invalid V2Root when RequireV2=false, got: %v", err)
	}
	if repMissingSkip.Differential.Ran {
		t.Fatalf("expected Differential.Ran=false for invalid V2Root")
	}
}

func TestDifferentialParityAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 differential tests)")
	}

	manifestPath := filepath.Join(repoRoot, "tools", "v2-parity", "v2.15.6-parity-manifest.json")
	manifest, err := loadManifest(manifestPath)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	report, err := EvaluateWithOptions(repoRoot, manifest, EvaluateOptions{
		V2Root:    v2Root,
		RequireV2: true,
	})
	if err != nil {
		t.Fatalf("live V2 differential probe failed: %v", err)
	}
	if !report.Differential.Ran {
		t.Fatalf("expected live differential suite to run against %s", v2Root)
	}
	t.Logf("Live V2-vs-Go Differential (%s, Python %s): %d/%d passed (%d failed) [diff_transfer: %d/%d, diff_workflow: %d/%d]",
		report.Differential.V2Version,
		report.Differential.PythonVersion,
		report.Differential.PassedCases,
		report.Differential.TotalCases,
		report.Differential.FailedCases,
		report.Differential.TransferPass,
		report.Differential.TransferTotal,
		report.Differential.WorkflowPass,
		report.Differential.WorkflowTotal,
	)

	for _, gap := range report.Gaps {
		if strings.HasPrefix(gap.Domain, "diff_") {
			t.Errorf("[%s] %s: %s", gap.Domain, gap.Item, gap.Detail)
		}
	}
}
