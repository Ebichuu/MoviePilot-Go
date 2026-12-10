package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBGPipelinesGoSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeTR := newBGPipeDiffFakeTRServer()
	defer fakeTR.Close()

	// Flow 1: Go download-completed auto-transfer (real production pipeline, qBittorrent + Transmission)
	trRes, err := bgPipeDiffRunGoDownloadTransfer(fakeQB, fakeTR)
	if err != nil {
		t.Fatalf("bgPipeDiffRunGoDownloadTransfer failed: %v", err)
	}
	if _, ok := trRes.LibraryFiles["Inception (2010)/Inception (2010) - 2160p.mkv"]; !ok {
		t.Fatalf("expected Inception organized via qBittorrent, got %v", trRes.LibraryFiles)
	}
	if _, ok := trRes.LibraryFiles["Interstellar (2014)/Interstellar (2014) - 1080p.mkv"]; !ok {
		t.Fatalf("expected Interstellar organized via Transmission, got %v", trRes.LibraryFiles)
	}
	if _, ok := trRes.LibraryFiles["Arrival (2016)/Arrival (2016) - 1080p.mkv"]; !ok {
		t.Fatalf("expected Arrival moved via Transmission, got %v", trRes.LibraryFiles)
	}
	if _, ok := trRes.LibraryFiles["Dune (2021)/Dune (2021) - 1080p.mkv"]; ok {
		t.Fatalf("expected wash/latest to remove old Dune 1080p, got %v", trRes.LibraryFiles)
	}

	// Flow 2: Go subscribe refresh & RSS
	loc := bgPipeDiffLocation()
	site1, site2, _ := bgPipeDiffBuildRSSFixtures(loc)
	fakeRSS := newBGPipeDiffFakeRSSServer(site1, site2)
	defer fakeRSS.Close()
	tmpSave, err := os.MkdirTemp("", "mp-go-bg-sub-self-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpSave)
	subRes, err := bgPipeDiffRunGoSubscribeRSS(fakeQB, fakeRSS, tmpSave)
	if err != nil {
		t.Fatalf("bgPipeDiffRunGoSubscribeRSS failed: %v", err)
	}
	if len(subRes.Pass1Pushed) == 0 || len(subRes.Pass2Pushed) != 0 {
		t.Fatalf("unexpected push counts: pass1=%v pass2=%v", subRes.Pass1Pushed, subRes.Pass2Pushed)
	}

	// Flow 5: Go delete linkage (real app.WireDownloadDeleteLinkage, qBittorrent + Transmission)
	delQB, err := bgPipeDiffRunGoDeleteLinkageForDownloader("qBittorrent", fakeQB, fakeTR)
	if err != nil {
		t.Fatalf("bgPipeDiffRunGoDeleteLinkageForDownloader(qBittorrent) failed: %v", err)
	}
	if len(delQB.QBDeleteCalls) == 0 {
		t.Fatalf("expected qBittorrent delete calls, got none")
	}
	if _, ok := delQB.DownloadFilesDisk["MultiShow/Show.S01E02.1080p.mkv"]; !ok {
		t.Fatalf("expected sibling file preserved on disk (qB), got %v", delQB.DownloadFilesDisk)
	}
	delTR, err := bgPipeDiffRunGoDeleteLinkageForDownloader("Transmission", fakeQB, fakeTR)
	if err != nil {
		t.Fatalf("bgPipeDiffRunGoDeleteLinkageForDownloader(Transmission) failed: %v", err)
	}
	if len(delTR.TRDeleteCalls) == 0 {
		t.Fatalf("expected Transmission delete calls, got none")
	}
	if _, ok := delTR.DownloadFilesDisk["MultiShow/Show.S01E02.1080p.mkv"]; !ok {
		t.Fatalf("expected sibling file preserved on disk (TR), got %v", delTR.DownloadFilesDisk)
	}
}

func TestBGPipelinesDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 background pipelines differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "download_transfer", fn: evaluateBGDownloadTransferDifferential},
		{name: "subscribe_refresh_rss", fn: evaluateBGSubscribeRefreshRSSDifferential},
		{name: "delete_linkage", fn: evaluateBGDeleteLinkageDifferential},
	}

	for _, suite := range suites {
		t.Run(suite.name, func(t *testing.T) {
			type mismatch struct {
				domain string
				item   string
				detail string
			}
			var mismatches []mismatch
			stats, err := suite.fn(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
				if ok {
					t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
					return
				}
				mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
			})
			if err != nil {
				t.Fatalf("evaluate %s failed: %v", suite.name, err)
			}
			t.Logf("Live V2-vs-Go Background Pipelines Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
