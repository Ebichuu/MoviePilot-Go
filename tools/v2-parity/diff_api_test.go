package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isV2ParityRequired() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("V2_PARITY_REQUIRE")))
	return v == "1" || v == "true" || v == "yes"
}

func TestAPIDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	input, err := defaultAPIProbeInput()
	if err != nil {
		t.Fatalf("defaultAPIProbeInput failed: %v", err)
	}
	got, err := runGoAPIDifferential(input)
	if err != nil {
		t.Fatalf("runGoAPIDifferential failed: %v", err)
	}
	if !got.OK {
		t.Fatalf("expected Go API differential output OK=true")
	}
	if len(got.Results) != len(input.Requests) {
		t.Fatalf("got %d responses, want %d", len(got.Results), len(input.Requests))
	}

	// Sanity checks on Go router fixture execution.
	if got.Results["cookiecloud:disabled_get_root"].StatusCode != 400 {
		t.Errorf("cookiecloud:disabled_get_root status = %d, want 400", got.Results["cookiecloud:disabled_get_root"].StatusCode)
	}
	if got.Results["cookiecloud:update_valid_gzip"].StatusCode != 200 {
		t.Errorf("cookiecloud:update_valid_gzip status = %d, want 200", got.Results["cookiecloud:update_valid_gzip"].StatusCode)
	}
	if got.Results["cookiecloud:post_decrypt"].StatusCode != 200 {
		t.Errorf("cookiecloud:post_decrypt status = %d, want 200", got.Results["cookiecloud:post_decrypt"].StatusCode)
	}
	if got.Results["servarr:system_status"].StatusCode != 200 {
		t.Errorf("servarr:system_status status = %d, want 200", got.Results["servarr:system_status"].StatusCode)
	}
	if got.Results["dashboard:transfer_7d"].StatusCode != 200 {
		t.Errorf("dashboard:transfer_7d status = %d, want 200", got.Results["dashboard:transfer_7d"].StatusCode)
	}
}

func TestAPIDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 HTTP API differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch

	stats, err := evaluateAPIDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("evaluateAPIDifferential failed: %v", err)
	}

	t.Logf("Live V2-vs-Go HTTP API Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}
