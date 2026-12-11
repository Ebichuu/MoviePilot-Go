package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestAPIUsersMFADifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeWallpaperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"urls":["https://cdn.example.com/wall1.jpg","https://cdn.example.com/wall2.jpg"]}`))
	}))
	t.Cleanup(fakeWallpaperSrv.Close)

	input := usersDiffDefaultInput(fakeWallpaperSrv.URL)
	got, err := usersDiffRunGoProbe(input)
	if err != nil {
		t.Fatalf("usersDiffRunGoProbe failed: %v", err)
	}
	if !got.OK {
		t.Fatalf("expected Go Users/MFA probe OK=true")
	}
	if len(got.Results) != len(input.Requests) {
		t.Fatalf("got %d responses, want %d", len(got.Results), len(input.Requests))
	}

	// Sanity checks on critical end-to-end flows against Go's SQLite-backed store
	if got.Results["login:admin_valid"].StatusCode != http.StatusOK {
		t.Errorf("login:admin_valid status = %d, want 200 (%s)", got.Results["login:admin_valid"].StatusCode, got.Results["login:admin_valid"].BodyText)
	}
	if got.Results["login:alice_valid_after_6_failures"].StatusCode != http.StatusTooManyRequests {
		t.Errorf("login:alice_valid_after_6_failures status = %d, want 429 (%s)",
			got.Results["login:alice_valid_after_6_failures"].StatusCode,
			got.Results["login:alice_valid_after_6_failures"].BodyText)
	}
	if got.Results["login:otp_required_no_code"].StatusCode != http.StatusUnauthorized ||
		got.Results["login:otp_required_no_code"].Headers.XMFARequired != "true" {
		t.Errorf("login:otp_required_no_code = (%d, header=%q, body=%s)",
			got.Results["login:otp_required_no_code"].StatusCode,
			got.Results["login:otp_required_no_code"].Headers.XMFARequired,
			got.Results["login:otp_required_no_code"].BodyText)
	}
	if got.Results["login:otp_required_valid_code"].StatusCode != http.StatusOK {
		t.Errorf("login:otp_required_valid_code status = %d, want 200 (%s)",
			got.Results["login:otp_required_valid_code"].StatusCode,
			got.Results["login:otp_required_valid_code"].BodyText)
	}
	if got.Results["mfa:passkey_auth_finish_live"].StatusCode != http.StatusOK {
		t.Errorf("mfa:passkey_auth_finish_live status = %d, want 200 (%s)",
			got.Results["mfa:passkey_auth_finish_live"].StatusCode,
			got.Results["mfa:passkey_auth_finish_live"].BodyText)
	}
	for _, id := range []string{"user:disabled_jwt_verify_token", "user:deleted_jwt_verify_token"} {
		if got.Results[id].StatusCode != http.StatusOK {
			t.Errorf("%s status = %d, want 200 (%s)", id, got.Results[id].StatusCode, got.Results[id].BodyText)
		}
	}
	if got.Results["user:disabled_jwt_list_admin"].StatusCode != http.StatusBadRequest {
		t.Errorf("user:disabled_jwt_list_admin status = %d, want 400 (%s)",
			got.Results["user:disabled_jwt_list_admin"].StatusCode,
			got.Results["user:disabled_jwt_list_admin"].BodyText)
	}
	if len(got.DBSnapshot.Users) != 4 {
		t.Errorf("final DB user count = %d, want 4 (%+v)", len(got.DBSnapshot.Users), got.DBSnapshot.Users)
	}
}

func TestAPIUsersMFADifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 Users/MFA HTTP API differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch

	stats, err := evaluateAPIUsersMFADifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("evaluateAPIUsersMFADifferential failed: %v", err)
	}

	t.Logf("Live V2-vs-Go Users/MFA HTTP API Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}
