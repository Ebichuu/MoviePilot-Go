package main

import (
	"os"
	"path/filepath"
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

	v2Root := ""
	candidateV2 := filepath.Join(filepath.Dir(repoRoot), "moviepilot_v2")
	if info, statErr := os.Stat(filepath.Join(candidateV2, "app", "schemas", "types.py")); statErr == nil && !info.IsDir() {
		v2Root = candidateV2
	}

	report, err := Evaluate(repoRoot, manifest, v2Root)
	if err != nil {
		t.Fatalf("evaluate parity: %v", err)
	}
	t.Logf("V2.15.6 parity: %d/%d passed (%d gaps)", report.Passed, report.TotalChecks, report.Failed)
	if report.Failed > 0 {
		for _, gap := range report.Gaps {
			t.Errorf("[%s] %s: %s", gap.Domain, gap.Item, gap.Detail)
		}
	}
}
