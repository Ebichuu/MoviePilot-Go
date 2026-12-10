package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIAuthHarnessSelfConsistent(t *testing.T) {
	t.Parallel()

	h, err := newAuthDiffHarness()
	if err != nil {
		t.Fatalf("newAuthDiffHarness failed: %v", err)
	}
	defer h.cleanup()

	// Verify all auth tiers on both /api/v1 and /api/v2 routers, including inactive user rejection.
	cases := []struct {
		name         string
		ep           authDiffEndpoint
		id           authDiffIdentity
		expectReject bool
		wantStatus   int
	}{
		{
			name:         "v1 ping anonymous rejected",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/ping", NormalizedPath: "/api/v1/system/ping", AuthTier: "get_current_active_user"},
			id:           authDiffIDAnonymous,
			expectReject: true,
			wantStatus:   401,
		},
		{
			name:         "v1 ping invalid token rejected",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/ping", NormalizedPath: "/api/v1/system/ping", AuthTier: "get_current_active_user"},
			id:           authDiffIDInvalidToken,
			expectReject: true,
			wantStatus:   403,
		},
		{
			name:         "v1 ping deleted user rejected 403",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/ping", NormalizedPath: "/api/v1/system/ping", AuthTier: "get_current_active_user"},
			id:           authDiffIDDeletedUser,
			expectReject: true,
			wantStatus:   403,
		},
		{
			name:         "v1 ping inactive user rejected",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/ping", NormalizedPath: "/api/v1/system/ping", AuthTier: "get_current_active_user"},
			id:           authDiffIDInactiveUser,
			expectReject: true,
			wantStatus:   403,
		},
		{
			name:         "v1 ping regular user allowed",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/ping", NormalizedPath: "/api/v1/system/ping", AuthTier: "get_current_active_user"},
			id:           authDiffIDRegularUser,
			expectReject: false,
		},
		{
			name:         "v1 nettest targets verify_token deleted user allowed",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/nettest/targets", NormalizedPath: "/api/v1/system/nettest/targets", AuthTier: "verify_token"},
			id:           authDiffIDDeletedUser,
			expectReject: false,
			wantStatus:   200,
		},
		{
			name:         "v1 nettest targets verify_token inactive user allowed",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/nettest/targets", NormalizedPath: "/api/v1/system/nettest/targets", AuthTier: "verify_token"},
			id:           authDiffIDInactiveUser,
			expectReject: false,
			wantStatus:   200,
		},
		{
			name:         "v1 system global missing token 422",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/global", NormalizedPath: "/api/v1/system/global", AuthTier: "public_static_token"},
			id:           authDiffIDAnonymous,
			expectReject: true,
			wantStatus:   422,
		},
		{
			name:         "v1 system global wrong token 403",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/system/global", NormalizedPath: "/api/v1/system/global", AuthTier: "public_static_token"},
			id:           authDiffIDInvalidToken,
			expectReject: true,
			wantStatus:   403,
		},
		{
			name:         "v1 plugin remotes wrong token 403",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/plugin/remotes", NormalizedPath: "/api/v1/plugin/remotes", AuthTier: "public_static_token"},
			id:           authDiffIDInvalidToken,
			expectReject: true,
			wantStatus:   403,
		},
		{
			name:         "v1 transfer manual regular user rejected 400",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/transfer/manual", NormalizedPath: "/api/v1/transfer/manual", AuthTier: "get_current_active_manage_user"},
			id:           authDiffIDRegularUser,
			expectReject: true,
			wantStatus:   400,
		},
		{
			name:         "v1 transfer manual manage user allowed",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/transfer/manual", NormalizedPath: "/api/v1/transfer/manual", AuthTier: "get_current_active_manage_user"},
			id:           authDiffIDManageUser,
			expectReject: false,
		},
		{
			name:         "v1 delete history transfer manage user allowed",
			ep:           authDiffEndpoint{Method: "DELETE", Path: "/api/v1/history/transfer", NormalizedPath: "/api/v1/history/transfer", AuthTier: "get_current_active_manage_user"},
			id:           authDiffIDManageUser,
			expectReject: false,
		},
		{
			name:         "v1 plugin list manage user rejected 400",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/plugin/", NormalizedPath: "/api/v1/plugin", AuthTier: "get_current_active_superuser"},
			id:           authDiffIDManageUser,
			expectReject: true,
			wantStatus:   400,
		},
		{
			name:         "v1 plugin list superuser allowed",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v1/plugin/", NormalizedPath: "/api/v1/plugin", AuthTier: "get_current_active_superuser"},
			id:           authDiffIDSuperuser,
			expectReject: false,
		},
		{
			name:         "v1 webhook regular user rejected 401",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/webhook/", NormalizedPath: "/api/v1/webhook", AuthTier: "verify_apitoken"},
			id:           authDiffIDRegularUser,
			expectReject: true,
			wantStatus:   401,
		},
		{
			name:         "v1 webhook api token allowed",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/webhook/", NormalizedPath: "/api/v1/webhook", AuthTier: "verify_apitoken"},
			id:           authDiffIDAPITokenQuery,
			expectReject: false,
		},
		{
			name:         "v1 seerr regular user rejected 400",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/subscribe/seerr", NormalizedPath: "/api/v1/subscribe/seerr", AuthTier: "seerr_apitoken"},
			id:           authDiffIDRegularUser,
			expectReject: true,
			wantStatus:   400,
		},
		{
			name:         "v1 seerr api token allowed",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v1/subscribe/seerr", NormalizedPath: "/api/v1/subscribe/seerr", AuthTier: "seerr_apitoken"},
			id:           authDiffIDSeerrHeader,
			expectReject: false,
		},
		{
			name:         "v2 system env manage user rejected 400",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v2/system/env", NormalizedPath: "/api/v2/system/env", AuthTier: "get_current_active_superuser"},
			id:           authDiffIDManageUser,
			expectReject: true,
			wantStatus:   400,
		},
		{
			name:         "v2 system env superuser allowed",
			ep:           authDiffEndpoint{Method: "GET", Path: "/api/v2/system/env", NormalizedPath: "/api/v2/system/env", AuthTier: "get_current_active_superuser"},
			id:           authDiffIDSuperuser,
			expectReject: false,
		},
		{
			name:         "v2 transfer manual regular user rejected 400",
			ep:           authDiffEndpoint{Method: "POST", Path: "/api/v2/transfer/manual", NormalizedPath: "/api/v2/transfer/manual", AuthTier: "get_current_active_manage_user"},
			id:           authDiffIDRegularUser,
			expectReject: true,
			wantStatus:   400,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			out := h.probe(tc.ep, tc.id)
			if out.RouteMissing {
				t.Fatalf("route missing: status=%d body=%s", out.StatusCode, out.Body)
			}
			if out.UnexpectedPanic != "" {
				t.Fatalf("unexpected panic: %s", out.UnexpectedPanic)
			}
			if out.AuthRejected != tc.expectReject {
				t.Errorf("AuthRejected=%v want=%v (status=%d body=%s)", out.AuthRejected, tc.expectReject, out.StatusCode, authDiffTrunc(out.Body))
			}
			if tc.wantStatus > 0 && out.StatusCode != tc.wantStatus {
				t.Errorf("StatusCode=%d want=%d (body=%s)", out.StatusCode, tc.wantStatus, authDiffTrunc(out.Body))
			}
		})
	}
}

func TestAPIAuthDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run full V2-vs-Go auth-tier parity audit)")
	}

	// Verify V2 inventory counts & breakdown are transparent and complete.
	inv, _, err := runPythonAPIAuthProbe(repoRoot, v2Root, "")
	if err != nil {
		t.Fatalf("runPythonAPIAuthProbe failed: %v", err)
	}
	t.Logf("V2 %s Auth Inventory: total=%d, in_scope=%d, excluded=%d (breakdown=%v)",
		inv.V2Version, inv.Summary.Total, inv.Summary.InScope, inv.Summary.Excluded, inv.Summary.ExcludedByReason,
	)
	if inv.Summary.Total < 350 {
		t.Fatalf("expected >= 350 V2 endpoints, got %d", inv.Summary.Total)
	}
	if inv.Summary.InScope+inv.Summary.Excluded != inv.Summary.Total {
		t.Fatalf("in_scope(%d) + excluded(%d) != total(%d)", inv.Summary.InScope, inv.Summary.Excluded, inv.Summary.Total)
	}

	type authGap struct {
		item   string
		detail string
	}
	var gaps []authGap

	stats, err := evaluateAPIAuthDifferential(repoRoot, v2Root, "", func(_ string, item string, ok bool, detail string) {
		if !ok {
			gaps = append(gaps, authGap{item: item, detail: detail})
		}
	})
	if err != nil {
		t.Fatalf("evaluateAPIAuthDifferential failed: %v", err)
	}

	t.Logf("All-Endpoint Auth-Tier Audit (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, g := range gaps {
		t.Errorf("%s -> %s", g.item, g.detail)
	}

	// Also verify /api/v2 mirror enforces identical auth on a representative matrix across every tier.
	h, err := newAuthDiffHarness()
	if err != nil {
		t.Fatalf("newAuthDiffHarness failed: %v", err)
	}
	defer h.cleanup()

	v2MirrorSample := []authDiffEndpoint{
		{Method: "GET", Path: "/api/v2/system/global", NormalizedPath: "/api/v2/system/global", AuthTier: "public_static_token"},
		{Method: "GET", Path: "/api/v2/transfer/now", NormalizedPath: "/api/v2/transfer/now", AuthTier: "verify_apitoken"},
		{Method: "POST", Path: "/api/v2/webhook/", NormalizedPath: "/api/v2/webhook", AuthTier: "verify_apitoken"},
		{Method: "POST", Path: "/api/v2/subscribe/seerr", NormalizedPath: "/api/v2/subscribe/seerr", AuthTier: "seerr_apitoken"},
		{Method: "GET", Path: "/api/v2/plugin/file/{plugin_id}/{filepath:path}", NormalizedPath: "/api/v2/plugin/file/{param}/{path}", AuthTier: "verify_plugin_static_file"},
		{Method: "GET", Path: "/api/v2/system/logging", NormalizedPath: "/api/v2/system/logging", AuthTier: "verify_resource_superuser"},
		{Method: "POST", Path: "/api/v2/transfer/manual", NormalizedPath: "/api/v2/transfer/manual", AuthTier: "get_current_active_manage_user"},
		{Method: "DELETE", Path: "/api/v2/history/transfer", NormalizedPath: "/api/v2/history/transfer", AuthTier: "get_current_active_manage_user"},
		{Method: "GET", Path: "/api/v2/plugin/", NormalizedPath: "/api/v2/plugin", AuthTier: "get_current_active_superuser"},
		{Method: "PUT", Path: "/api/v2/user/", NormalizedPath: "/api/v2/user", AuthTier: "get_current_active_superuser"},
	}
	for _, ep := range v2MirrorSample {
		expectations, err := authDiffExpectationsForTier(ep.AuthTier)
		if err != nil {
			t.Fatalf("expectations for %s: %v", ep.Path, err)
		}
		for _, exp := range expectations {
			// Normalize /api/v2 -> /api/v1 only for safe query-param injection in probe.
			probeEP := ep
			if strings.HasPrefix(probeEP.NormalizedPath, "/api/v2/") {
				probeEP.NormalizedPath = "/api/v1/" + strings.TrimPrefix(probeEP.NormalizedPath, "/api/v2/")
			}
			out := h.probe(probeEP, exp.Identity)
			if out.RouteMissing {
				t.Errorf("/api/v2 mirror %s %s missing for %s (status=%d)", ep.Method, ep.Path, exp.Identity, out.StatusCode)
				continue
			}
			if out.AuthRejected != exp.ExpectReject {
				t.Errorf("/api/v2 mirror %s %s (%s): AuthRejected=%v want=%v (status=%d body=%s)",
					ep.Method, ep.Path, exp.Identity, out.AuthRejected, exp.ExpectReject, out.StatusCode, authDiffTrunc(out.Body))
			} else if exp.ExpectReject && exp.ExpectedStatus > 0 && out.StatusCode != exp.ExpectedStatus {
				t.Errorf("/api/v2 mirror %s %s (%s): status=%d want=%d (body=%s)",
					ep.Method, ep.Path, exp.Identity, out.StatusCode, exp.ExpectedStatus, authDiffTrunc(out.Body))
			} else if exp.ExpectReject && exp.ExpectedBodyContains != "" && !strings.Contains(out.Body, exp.ExpectedBodyContains) {
				t.Errorf("/api/v2 mirror %s %s (%s): body=%s want substring %q",
					ep.Method, ep.Path, exp.Identity, authDiffTrunc(out.Body), exp.ExpectedBodyContains)
			}
		}
	}
}
