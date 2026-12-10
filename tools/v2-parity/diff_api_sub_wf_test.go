package main

import (
	"net/http"
	"path/filepath"
	"testing"
)

func TestAPISubscribeWorkflowGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeMP := newSubWfDiffFakeMPServer()
	t.Cleanup(fakeMP.Close)

	t.Run("subscribe", func(t *testing.T) {
		input := subWfDiffSubscribeInput(fakeMP.URL())
		got, err := subWfDiffRunGoProbe(input)
		if err != nil {
			t.Fatalf("subWfDiffRunGoProbe(subscribe) failed: %v", err)
		}
		if !got.OK {
			t.Fatalf("expected Go Subscribe probe OK=true")
		}
		if len(got.Results) != len(input.Requests) {
			t.Fatalf("got %d responses, want %d", len(got.Results), len(input.Requests))
		}
		if got.Results["sub:create_movie_alice"].StatusCode != http.StatusOK {
			t.Errorf("sub:create_movie_alice status = %d, want 200 (%s)",
				got.Results["sub:create_movie_alice"].StatusCode, got.Results["sub:create_movie_alice"].BodyText)
		}
		if got.Results["sub:popular_movies"].StatusCode != http.StatusOK {
			t.Errorf("sub:popular_movies status = %d, want 200 (%s)",
				got.Results["sub:popular_movies"].StatusCode, got.Results["sub:popular_movies"].BodyText)
		}
		for _, s := range got.State.Subscribes {
			if s.Name == "绝命毒师" && s.TotalEpisode == 0 {
				t.Errorf("expected 绝命毒师 total_episode > 0, got %+v", s)
			}
		}
	})

	t.Run("workflow", func(t *testing.T) {
		input := subWfDiffWorkflowInput(fakeMP.URL())
		got, err := subWfDiffRunGoProbe(input)
		if err != nil {
			t.Fatalf("subWfDiffRunGoProbe(workflow) failed: %v", err)
		}
		if !got.OK {
			t.Fatalf("expected Go Workflow probe OK=true")
		}
		if len(got.Results) != len(input.Requests) {
			t.Fatalf("got %d responses, want %d", len(got.Results), len(input.Requests))
		}
		if got.Results["wf:list_denied_non_manage"].StatusCode != http.StatusBadRequest {
			t.Errorf("wf:list_denied_non_manage status = %d, want 400",
				got.Results["wf:list_denied_non_manage"].StatusCode)
		}
		if got.Results["wf:run_dag_ok"].StatusCode != http.StatusOK {
			t.Errorf("wf:run_dag_ok status = %d, want 200 (%s)",
				got.Results["wf:run_dag_ok"].StatusCode, got.Results["wf:run_dag_ok"].BodyText)
		}
	})
}

func TestAPISubscribeDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 Subscribe HTTP API differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch

	stats, err := evaluateAPISubscribeDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("evaluateAPISubscribeDifferential failed: %v", err)
	}

	t.Logf("Live V2-vs-Go Subscribe HTTP API Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}

func TestAPIWorkflowDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live two-sided V2 Workflow HTTP API differential tests)")
	}

	type mismatch struct {
		domain string
		item   string
		detail string
	}
	var mismatches []mismatch

	stats, err := evaluateAPIWorkflowDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
	})
	if err != nil {
		t.Fatalf("evaluateAPIWorkflowDifferential failed: %v", err)
	}

	t.Logf("Live V2-vs-Go Workflow HTTP API Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
	}
}
