package organization

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

func TestExecuteLocalTransferBluRayCompanionWashAndFailureEvent(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	libRoot := filepath.Join(tmp, "library")

	// 1. Blu-ray BDMV whole-disc transfer preserves BDMV & CERTIFICATE hierarchy.
	discDir := filepath.Join(dlRoot, "Interstellar.2014.2160p.UHD.BluRay")
	for rel, content := range map[string]string{
		"BDMV/index.bdmv":        "idx",
		"BDMV/STREAM/00001.m2ts": "stream",
		"CERTIFICATE/id.bdmv":    "cert",
	} {
		full := filepath.Join(discDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
		EntryPoint: "unit_test",
		SourcePath: discDir,
		SourceRoot: dlRoot,
		TargetRoot: libRoot,
		Mode:       organizer.Copy,
	})
	if err != nil {
		t.Fatalf("ExecuteLocalTransfer BDMV error: %v", err)
	}
	if !res.IsBluRay || res.FilesTransferred != 3 {
		t.Fatalf("unexpected BDMV result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(res.TargetPath, "BDMV", "STREAM", "00001.m2ts")); err != nil {
		t.Fatalf("BDMV stream file missing at target: %v", err)
	}

	// 2. Regular video + companion subtitles/audio + wash delete old 1080p version.
	vidDir := filepath.Join(dlRoot, "movies")
	if err := os.MkdirAll(vidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	vidSrc := filepath.Join(vidDir, "Dune.2021.2160p.mkv")
	subSrc := filepath.Join(vidDir, "Dune.2021.2160p.srt")
	audSrc := filepath.Join(vidDir, "Dune.2021.2160p.mka")
	for _, f := range []string{vidSrc, subSrc, audSrc} {
		if err := os.WriteFile(f, []byte("data-"+filepath.Base(f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	targetDir := filepath.Join(libRoot, "Dune (2021)")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(targetDir, "Dune (2021) - 1080p.mkv")
	oldNFO := filepath.Join(targetDir, "Dune (2021) - 1080p.nfo")
	if err := os.WriteFile(oldFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldNFO, []byte("<movie/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotEvents := map[string]int{}
	newTarget := filepath.Join(targetDir, "Dune (2021) - 2160p.mkv")
	vRes, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
		EntryPoint:    "unit_test",
		SourcePath:    vidSrc,
		SourceRoot:    dlRoot,
		TargetPath:    newTarget,
		TargetRoot:    libRoot,
		Mode:          organizer.Copy,
		OverwriteMode: "size",
		EmitEvent: func(eventType string, _ map[string]any) {
			gotEvents[eventType]++
		},
	})
	if err != nil {
		t.Fatalf("ExecuteLocalTransfer video error: %v", err)
	}
	if len(vRes.ReplacedFiles) != 1 || len(vRes.CompanionsTransferred) != 2 {
		t.Fatalf("unexpected video transfer result: %+v", vRes)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old 1080p version deleted, err=%v", err)
	}
	if _, err := os.Stat(oldNFO); !os.IsNotExist(err) {
		t.Fatalf("expected old NFO deleted, err=%v", err)
	}
	if gotEvents[events.TypeSubtitleTransferComplete] != 1 || gotEvents[events.TypeAudioTransferComplete] != 1 {
		t.Fatalf("expected subtitle & audio transfer complete events, got %v", gotEvents)
	}

	// 3. Failure emits transfer.failed.
	_, err = ExecuteLocalTransfer(context.Background(), TransferRequest{
		EntryPoint: "unit_test",
		SourcePath: filepath.Join(dlRoot, "missing.mkv"),
		TargetPath: filepath.Join(libRoot, "missing.mkv"),
		Mode:       organizer.Copy,
		EmitEvent: func(eventType string, _ map[string]any) {
			gotEvents[eventType]++
		},
	})
	if err == nil || gotEvents[events.TypeTransferFailed] != 1 {
		t.Fatalf("expected failure and transfer.failed event, err=%v events=%v", err, gotEvents)
	}
}
