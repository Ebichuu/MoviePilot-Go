package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBGSubRSSRealPipelineSelfConsistent(t *testing.T) {
	t.Parallel()

	loc := bgPipeDiffLocation()
	site1, site2, catalog := bgPipeDiffBuildRSSFixtures(loc)
	fakeQB := newBGPipeDiffFakeQBServer()
	defer fakeQB.Close()
	fakeRSS := newBGPipeDiffFakeRSSServer(site1, site2)
	defer fakeRSS.Close()

	tmpSave, err := os.MkdirTemp("", "mp-go-bg-sub-rss-real-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpSave)

	res, err := bgSubRSSRunGoRealPipeline(fakeQB, fakeRSS, catalog, tmpSave)
	if err != nil {
		t.Fatalf("bgSubRSSRunGoRealPipeline failed: %v", err)
	}

	wantPushed := []string{
		"Andor.S01E02.1080p.WEB-DL.x264-GRP",
		"Dune.2021.1080p.WEB-DL.x264-GRP",
		"Inception.2010.2160p.UHD.BluRay.x265.HDR-GRP",
		"LibraryAssistedShow.S01E03.1080p.WEB-DL.x264-GRP",
		"PendingIdentShow.S01E01.1080p.WEB-DL.x264-GRP",
		"PendingIdentShow.S01E02.1080p.WEB-DL.x264-GRP",
		"Three.Body.S01E03.1080p.WEB-DL.x264-GRP",
		"Three.Body.S01E04.1080p.WEB-DL.x264-GRP",
	}
	if !reflect.DeepEqual(res.Pass1Pushed, wantPushed) {
		t.Fatalf("Pass1Pushed = %v, want %v", res.Pass1Pushed, wantPushed)
	}
	if len(res.Pass2Pushed) != 0 {
		t.Fatalf("Pass2Pushed = %v, want empty (zero duplicate downloads)", res.Pass2Pushed)
	}
	if len(res.Passes) != 2 || !reflect.DeepEqual(res.Passes[0], res.Passes[1]) {
		t.Fatalf("expected identical pass 1 & pass 2 snapshots, got %+v", res.Passes)
	}
}

func TestBGSubRSSRealPipelineDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 differential test)")
	}

	var mismatches []string
	stats, err := evaluateBGSubscribeRefreshRSSDifferential(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
		if ok {
			t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
			return
		}
		mismatches = append(mismatches, "["+domain+"] "+item+": "+detail)
	})
	if err != nil {
		t.Fatalf("evaluateBGSubscribeRefreshRSSDifferential failed: %v", err)
	}
	t.Logf("Live V2-vs-Go Real Production RSS Pipeline Differential (%s): %d/%d passed (%d failed)",
		stats.Domain, stats.Passed, stats.Total, stats.Failed,
	)
	for _, m := range mismatches {
		t.Error(m)
	}
}
