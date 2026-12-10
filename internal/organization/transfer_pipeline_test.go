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
		OverwriteMode: "latest",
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
	if _, err := os.Stat(oldNFO); err != nil {
		t.Fatalf("expected old NFO preserved under latest (V2 issue #5449), err=%v", err)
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

func TestExecuteLocalTransferOverwriteAlwaysAndSizeDoNotDeleteOtherVersions(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"always", "size"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			dlRoot := filepath.Join(tmp, "downloads")
			libRoot := filepath.Join(tmp, "library")

			src := filepath.Join(dlRoot, "Dune.2021.2160p.mkv")
			if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src, []byte("new-2160p-larger-payload"), 0o644); err != nil {
				t.Fatal(err)
			}

			targetDir := filepath.Join(libRoot, "Dune (2021)")
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				t.Fatal(err)
			}
			oldFile := filepath.Join(targetDir, "Dune (2021) - 1080p.mkv")
			if err := os.WriteFile(oldFile, []byte("old-1080p"), 0o644); err != nil {
				t.Fatal(err)
			}
			newTarget := filepath.Join(targetDir, "Dune (2021) - 2160p.mkv")

			res, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
				EntryPoint:    "unit_test",
				SourcePath:    src,
				SourceRoot:    dlRoot,
				TargetPath:    newTarget,
				TargetRoot:    libRoot,
				Mode:          organizer.Copy,
				OverwriteMode: mode,
			})
			if err != nil {
				t.Fatalf("ExecuteLocalTransfer(%s) error: %v", mode, err)
			}
			if len(res.ReplacedFiles) != 0 {
				t.Fatalf("overwriteMode=%s must not delete other versions, replaced=%v", mode, res.ReplacedFiles)
			}
			if _, err := os.Stat(oldFile); err != nil {
				t.Fatalf("expected old 1080p file preserved under overwriteMode=%s, err=%v", mode, err)
			}
			if _, err := os.Stat(newTarget); err != nil {
				t.Fatalf("expected new 2160p file transferred, err=%v", err)
			}
		})
	}
}

func TestExecuteLocalTransferLatestDeletesOnlyVideoPreservesSubAudioNFO(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dlRoot := filepath.Join(tmp, "downloads")
	libRoot := filepath.Join(tmp, "library")

	src := filepath.Join(dlRoot, "Inception.2010.2160p.mkv")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new-2160p"), 0o644); err != nil {
		t.Fatal(err)
	}

	targetDir := filepath.Join(libRoot, "Inception (2010)")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldVideo := filepath.Join(targetDir, "Inception (2010) - 1080p.mkv")
	oldSub := filepath.Join(targetDir, "Inception (2010) - 1080p.chs.srt")
	oldAudio := filepath.Join(targetDir, "Inception (2010) - 1080p.mka")
	oldNFO := filepath.Join(targetDir, "Inception (2010) - 1080p.nfo")
	for _, p := range []string{oldVideo, oldSub, oldAudio, oldNFO} {
		if err := os.WriteFile(p, []byte("old-"+filepath.Base(p)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	newTarget := filepath.Join(targetDir, "Inception (2010) - 2160p.mkv")
	res, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
		EntryPoint:    "unit_test",
		SourcePath:    src,
		SourceRoot:    dlRoot,
		TargetPath:    newTarget,
		TargetRoot:    libRoot,
		Mode:          organizer.Copy,
		OverwriteMode: "latest",
	})
	if err != nil {
		t.Fatalf("ExecuteLocalTransfer(latest) error: %v", err)
	}
	if len(res.ReplacedFiles) != 1 || filepath.Clean(res.ReplacedFiles[0]) != filepath.Clean(oldVideo) {
		t.Fatalf("ReplacedFiles = %v, want [%s]", res.ReplacedFiles, oldVideo)
	}
	if _, err := os.Stat(oldVideo); !os.IsNotExist(err) {
		t.Fatalf("expected old video deleted, err=%v", err)
	}
	for _, keep := range []string{oldSub, oldAudio, oldNFO, newTarget} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("expected %s to be preserved under latest, err=%v", filepath.Base(keep), err)
		}
	}
}

func TestExecuteLocalTransferLatestPreservesMultiPartFiles(t *testing.T) {
	t.Parallel()

	t.Run("tv_part1_and_part2", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		dlRoot := filepath.Join(tmp, "downloads")
		libRoot := filepath.Join(tmp, "library")

		srcPart2 := filepath.Join(dlRoot, "Show.S01E01.Part2.1080p.mkv")
		if err := os.MkdirAll(filepath.Dir(srcPart2), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(srcPart2, []byte("part2-video"), 0o644); err != nil {
			t.Fatal(err)
		}

		targetDir := filepath.Join(libRoot, "Show (2024)", "Season 1")
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		existingPart1 := filepath.Join(targetDir, "Show - S01E01-Part1 - 1080p.mkv")
		if err := os.WriteFile(existingPart1, []byte("part1-video"), 0o644); err != nil {
			t.Fatal(err)
		}

		targetPart2 := filepath.Join(targetDir, "Show - S01E01-Part2 - 1080p.mkv")
		res, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
			EntryPoint:    "unit_test",
			SourcePath:    srcPart2,
			SourceRoot:    dlRoot,
			TargetPath:    targetPart2,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: "latest",
		})
		if err != nil {
			t.Fatalf("ExecuteLocalTransfer TV Part2 error: %v", err)
		}
		if len(res.ReplacedFiles) != 0 {
			t.Fatalf("Part2 must not delete Part1, replaced=%v", res.ReplacedFiles)
		}
		if _, err := os.Stat(existingPart1); err != nil {
			t.Fatalf("expected TV Part1 preserved, err=%v", err)
		}
		if _, err := os.Stat(targetPart2); err != nil {
			t.Fatalf("expected TV Part2 transferred, err=%v", err)
		}

		// Upgrading Part1 from 1080p to 2160p deletes old Part1 ONLY and keeps Part2.
		srcPart1UHD := filepath.Join(dlRoot, "Show.S01E01.Part1.2160p.mkv")
		if err := os.WriteFile(srcPart1UHD, []byte("part1-4k"), 0o644); err != nil {
			t.Fatal(err)
		}
		targetPart1UHD := filepath.Join(targetDir, "Show - S01E01-Part1 - 2160p.mkv")
		resUHD, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
			EntryPoint:    "unit_test",
			SourcePath:    srcPart1UHD,
			SourceRoot:    dlRoot,
			TargetPath:    targetPart1UHD,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: "latest",
		})
		if err != nil {
			t.Fatalf("ExecuteLocalTransfer TV Part1 2160p error: %v", err)
		}
		if len(resUHD.ReplacedFiles) != 1 || filepath.Clean(resUHD.ReplacedFiles[0]) != filepath.Clean(existingPart1) {
			t.Fatalf("Part1 2160p replaced = %v, want [%s]", resUHD.ReplacedFiles, existingPart1)
		}
		if _, err := os.Stat(existingPart1); !os.IsNotExist(err) {
			t.Fatalf("expected old TV Part1 1080p deleted, err=%v", err)
		}
		if _, err := os.Stat(targetPart2); err != nil {
			t.Fatalf("expected TV Part2 still preserved, err=%v", err)
		}
	})

	t.Run("movie_part1_part2_and_cd1_cd2", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		dlRoot := filepath.Join(tmp, "downloads")
		libRoot := filepath.Join(tmp, "library")
		if err := os.MkdirAll(dlRoot, 0o755); err != nil {
			t.Fatal(err)
		}

		// Movie Part1 / Part2
		srcMovieP2 := filepath.Join(dlRoot, "Titanic.1997.Part2.1080p.mkv")
		if err := os.WriteFile(srcMovieP2, []byte("movie-part2"), 0o644); err != nil {
			t.Fatal(err)
		}
		movieDir := filepath.Join(libRoot, "Titanic (1997)")
		if err := os.MkdirAll(movieDir, 0o755); err != nil {
			t.Fatal(err)
		}
		existingMovieP1 := filepath.Join(movieDir, "Titanic (1997)-Part1 - 1080p.mkv")
		if err := os.WriteFile(existingMovieP1, []byte("movie-part1"), 0o644); err != nil {
			t.Fatal(err)
		}
		targetMovieP2 := filepath.Join(movieDir, "Titanic (1997)-Part2 - 1080p.mkv")
		resP2, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
			EntryPoint:    "unit_test",
			SourcePath:    srcMovieP2,
			SourceRoot:    dlRoot,
			TargetPath:    targetMovieP2,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: "latest",
		})
		if err != nil {
			t.Fatalf("ExecuteLocalTransfer movie Part2 error: %v", err)
		}
		if len(resP2.ReplacedFiles) != 0 {
			t.Fatalf("movie Part2 must not delete Part1, replaced=%v", resP2.ReplacedFiles)
		}
		if _, err := os.Stat(existingMovieP1); err != nil {
			t.Fatalf("expected movie Part1 preserved, err=%v", err)
		}

		// Movie CD1 / CD2
		srcCD2 := filepath.Join(dlRoot, "Matrix.1999.CD2.1080p.mkv")
		if err := os.WriteFile(srcCD2, []byte("cd2"), 0o644); err != nil {
			t.Fatal(err)
		}
		cdDir := filepath.Join(libRoot, "Matrix (1999)")
		if err := os.MkdirAll(cdDir, 0o755); err != nil {
			t.Fatal(err)
		}
		existingCD1 := filepath.Join(cdDir, "Matrix (1999)-CD1 - 1080p.mkv")
		if err := os.WriteFile(existingCD1, []byte("cd1"), 0o644); err != nil {
			t.Fatal(err)
		}
		targetCD2 := filepath.Join(cdDir, "Matrix (1999)-CD2 - 1080p.mkv")
		resCD2, err := ExecuteLocalTransfer(context.Background(), TransferRequest{
			EntryPoint:    "unit_test",
			SourcePath:    srcCD2,
			SourceRoot:    dlRoot,
			TargetPath:    targetCD2,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: "latest",
		})
		if err != nil {
			t.Fatalf("ExecuteLocalTransfer movie CD2 error: %v", err)
		}
		if len(resCD2.ReplacedFiles) != 0 {
			t.Fatalf("movie CD2 must not delete CD1, replaced=%v", resCD2.ReplacedFiles)
		}
		if _, err := os.Stat(existingCD1); err != nil {
			t.Fatalf("expected movie CD1 preserved, err=%v", err)
		}
	})
}
