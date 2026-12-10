package main

import (
	"path/filepath"
	"testing"
)

func TestAPISystemReadDifferentialGoFixturesSelfConsistent(t *testing.T) {
	fakeSrv, err := newSysReadDiffFakeServer()
	if err != nil {
		t.Fatalf("newSysReadDiffFakeServer failed: %v", err)
	}
	defer fakeSrv.Close()

	input := sysReadDiffBuildInput(fakeSrv)
	out, err := sysReadDiffRunGoProbe(input)
	if err != nil {
		t.Fatalf("sysReadDiffRunGoProbe failed: %v", err)
	}
	if !out.OK || len(out.Results) != len(input.Requests) {
		t.Fatalf("system_read results mismatch: ok=%v got=%d want=%d", out.OK, len(out.Results), len(input.Requests))
	}
}

func TestAPISystemReadDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 system_read differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch
	stats, err := evaluateAPISystemReadDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("evaluateAPISystemReadDifferential failed: %v", err)
	}
	t.Logf("Live V2-vs-Go System Read Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}
