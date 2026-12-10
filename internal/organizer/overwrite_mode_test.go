package organizer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecuteOverwriteModesNeverSizeAndAlways(t *testing.T) {
	t.Parallel()

	t.Run("never_rejects_different_existing_target", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dlRoot := filepath.Join(root, "dl")
		libRoot := filepath.Join(root, "lib")
		src := filepath.Join(dlRoot, "movie.mkv")
		dst := filepath.Join(libRoot, "movie.mkv")
		if err := os.MkdirAll(dlRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(libRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte("incoming"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("existing"), 0o644); err != nil {
			t.Fatal(err)
		}
		size, sum, err := FingerprintFile(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := BuildPlan(libRoot, []Operation{{
			Source:         src,
			Target:         dst,
			Mode:           Move,
			OverwriteMode:  "never",
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}})
		if err != nil {
			t.Fatal(err)
		}
		err = ExecuteWithinSourceRoot(t.Context(), dlRoot, plan)
		if err == nil {
			t.Fatal("expected rejection error for overwrite_mode=never")
		}
		if !errors.Is(err, ErrTargetExistsSkip) || !errors.Is(err, ErrOverwriteRejected) {
			t.Fatalf("expected ErrTargetExistsSkip/ErrOverwriteRejected, got %v", err)
		}
		var rej *OverwriteRejectedError
		if !errors.As(err, &rej) || rej.Mode != "never" {
			t.Fatalf("expected OverwriteRejectedError(mode=never), got %v", err)
		}
		if !strings.Contains(err.Error(), "媒体库存在同名文件，当前覆盖模式为不覆盖") {
			t.Fatalf("unexpected error text: %q", err.Error())
		}
		if got, _ := os.ReadFile(dst); string(got) != "existing" {
			t.Fatalf("existing target modified: %q", string(got))
		}
		if _, statErr := os.Stat(src); statErr != nil {
			t.Fatalf("source must remain intact on never rejection: %v", statErr)
		}
	})

	t.Run("size_rejects_smaller_or_equal_and_overwrites_larger", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dlRoot := filepath.Join(root, "dl")
		libRoot := filepath.Join(root, "lib")
		if err := os.MkdirAll(dlRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(libRoot, 0o755); err != nil {
			t.Fatal(err)
		}

		dst := filepath.Join(libRoot, "movie.mkv")
		if err := os.WriteFile(dst, []byte("existing-medium-file"), 0o644); err != nil {
			t.Fatal(err)
		}

		smallSrc := filepath.Join(dlRoot, "small.mkv")
		if err := os.WriteFile(smallSrc, []byte("tiny"), 0o644); err != nil {
			t.Fatal(err)
		}
		size, sum, err := FingerprintFile(t.Context(), smallSrc)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := BuildPlan(libRoot, []Operation{{
			Source:         smallSrc,
			Target:         dst,
			Mode:           Copy,
			OverwriteMode:  "size",
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}})
		if err != nil {
			t.Fatal(err)
		}
		err = ExecuteWithinSourceRoot(t.Context(), dlRoot, plan)
		if err == nil || !errors.Is(err, ErrTargetExistsSkip) {
			t.Fatalf("expected ErrTargetExistsSkip for smaller source, got %v", err)
		}
		var rej *OverwriteRejectedError
		if !errors.As(err, &rej) || rej.Mode != "size" {
			t.Fatalf("expected OverwriteRejectedError(mode=size), got %v", err)
		}
		if !strings.Contains(err.Error(), "媒体库存在同名文件，且质量更好") {
			t.Fatalf("unexpected error text: %q", err.Error())
		}
		if got, _ := os.ReadFile(dst); string(got) != "existing-medium-file" {
			t.Fatalf("existing target modified on smaller source: %q", string(got))
		}

		largeSrc := filepath.Join(dlRoot, "large.mkv")
		if err := os.WriteFile(largeSrc, []byte("much-larger-incoming-video-file"), 0o644); err != nil {
			t.Fatal(err)
		}
		lSize, lSum, err := FingerprintFile(t.Context(), largeSrc)
		if err != nil {
			t.Fatal(err)
		}
		largePlan, err := BuildPlan(libRoot, []Operation{{
			Source:         largeSrc,
			Target:         dst,
			Mode:           Copy,
			OverwriteMode:  "size",
			ExpectedSize:   lSize,
			ExpectedSHA256: lSum,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := ExecuteWithinSourceRoot(t.Context(), dlRoot, largePlan); err != nil {
			t.Fatalf("larger source should overwrite under size mode, err=%v", err)
		}
		if got, _ := os.ReadFile(dst); string(got) != "much-larger-incoming-video-file" {
			t.Fatalf("target content = %q", string(got))
		}
	})

	t.Run("idempotent_retry_with_identical_fingerprint_still_succeeds", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dlRoot := filepath.Join(root, "dl")
		libRoot := filepath.Join(root, "lib")
		if err := os.MkdirAll(dlRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(libRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(dlRoot, "movie.mkv")
		dst := filepath.Join(libRoot, "movie.mkv")
		if err := os.WriteFile(src, []byte("identical-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("identical-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		size, sum, err := FingerprintFile(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := BuildPlan(libRoot, []Operation{{
			Source:         src,
			Target:         dst,
			Mode:           Copy,
			OverwriteMode:  "never",
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := ExecuteWithinSourceRoot(t.Context(), dlRoot, plan); err != nil {
			t.Fatalf("expected idempotent retry with identical fingerprint to succeed, got %v", err)
		}
	})
}
