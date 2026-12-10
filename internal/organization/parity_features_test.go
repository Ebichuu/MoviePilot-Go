package organization

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBluRayDiscDetectionAndTargetDir(t *testing.T) {
	root := t.TempDir()
	discDir := filepath.Join(root, "Dune.Part.Two.2024.2160p.UHD.BluRay")
	streamDir := filepath.Join(discDir, "BDMV", "STREAM")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	streamFile := filepath.Join(streamDir, "00001.m2ts")
	if err := os.WriteFile(streamFile, []byte("m2ts"), 0o600); err != nil {
		t.Fatal(err)
	}

	if !IsBluRayDir(discDir) {
		t.Fatal("expected IsBluRayDir to return true")
	}
	foundRoot, ok := FindBluRayRoot(streamFile)
	if !ok || filepath.Clean(foundRoot) != filepath.Clean(discDir) {
		t.Fatalf("FindBluRayRoot = (%q, %v), want (%q, true)", foundRoot, ok, discDir)
	}
	relDir, err := RenderBluRayTargetDir(discDir, NamingTemplates{})
	if err != nil {
		t.Fatalf("RenderBluRayTargetDir err = %v", err)
	}
	if !strings.Contains(relDir, "Dune Part Two") || !strings.Contains(relDir, "2024") {
		t.Fatalf("unexpected BluRay target dir: %q", relDir)
	}
}

func TestFindCompanionFilesAndDefaultSub(t *testing.T) {
	t.Cleanup(func() { SetRuntimeConfig(defaultRuntimeConfig()) })
	SetRuntimeConfig(RuntimeConfig{
		MediaExts:  []string{".mkv"},
		SubExts:    []string{".srt", ".ass"},
		AudioExts:  []string{".mka"},
		DefaultSub: "zh-cn",
	})

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	videoSrc := filepath.Join(srcDir, "Movie.2024.mkv")
	videoDst := filepath.Join(dstDir, "Movie (2024).mkv")
	for _, name := range []string{"Movie.2024.mkv", "Movie.2024.srt", "Movie.2024.chs.ass", "Movie.2024.mka", "Other.srt"} {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	companions := FindCompanionFiles(videoSrc, videoDst)
	if len(companions) != 3 {
		t.Fatalf("len(companions) = %d, want 3 (%+v)", len(companions), companions)
	}
	byBase := make(map[string]CompanionFile)
	for _, c := range companions {
		byBase[filepath.Base(c.TargetPath)] = c
	}
	if _, ok := byBase["Movie (2024).zh-cn.default.srt"]; !ok {
		t.Fatalf("missing default-tagged subtitle in %+v", byBase)
	}
	if _, ok := byBase["Movie (2024).chs.ass"]; !ok {
		t.Fatalf("missing language-tagged subtitle in %+v", byBase)
	}
	if c, ok := byBase["Movie (2024).mka"]; !ok || c.Kind != CompanionAudio {
		t.Fatalf("missing audio companion in %+v", byBase)
	}
}

func TestShouldDeleteReplacedFilesOnlyForLatest(t *testing.T) {
	if !ShouldDeleteReplacedFiles("latest") || !ShouldDeleteReplacedFiles(" LATEST ") {
		t.Fatal("expected ShouldDeleteReplacedFiles to return true for latest")
	}
	for _, mode := range []string{"", "never", "always", "size", "ALWAYS", "SIZE"} {
		if ShouldDeleteReplacedFiles(mode) {
			t.Fatalf("expected ShouldDeleteReplacedFiles(%q) = false", mode)
		}
	}
}

func TestDeleteReplacedFilesRemovesOlderBestVersion(t *testing.T) {
	dir := t.TempDir()
	oldVideo := filepath.Join(dir, "Show - S01E01 - 1080p.mkv")
	oldNFO := filepath.Join(dir, "Show - S01E01 - 1080p.nfo")
	oldSub := filepath.Join(dir, "Show - S01E01 - 1080p.zh-cn.srt")
	oldAudio := filepath.Join(dir, "Show - S01E01 - 1080p.mka")
	newVideo := filepath.Join(dir, "Show - S01E01 - 2160p.mkv")
	otherEp := filepath.Join(dir, "Show - S01E02 - 1080p.mkv")
	for _, p := range []string{oldVideo, oldNFO, oldSub, oldAudio, newVideo, otherEp} {
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := DeleteReplacedFiles(newVideo, nil)
	if err != nil {
		t.Fatalf("DeleteReplacedFiles err = %v", err)
	}
	if len(deleted) != 1 || filepath.Clean(deleted[0]) != filepath.Clean(oldVideo) {
		t.Fatalf("deleted = %v, want [%s]", deleted, oldVideo)
	}
	if _, err := os.Stat(oldVideo); !os.IsNotExist(err) {
		t.Fatal("expected old 1080p video to be deleted")
	}
	if _, err := os.Stat(oldNFO); err != nil {
		t.Fatal("expected old NFO to remain (V2 issue #5449)")
	}
	if _, err := os.Stat(oldSub); err != nil {
		t.Fatal("expected old subtitle to remain (V2 issue #5449)")
	}
	if _, err := os.Stat(oldAudio); err != nil {
		t.Fatal("expected old audio track to remain (V2 issue #5449)")
	}
	if _, err := os.Stat(newVideo); err != nil {
		t.Fatal("expected new 2160p video to remain")
	}
	if _, err := os.Stat(otherEp); err != nil {
		t.Fatal("expected unrelated S01E02 video to remain")
	}
}

func TestIsBluRayDirSupportsBDMVAndCertificate(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	certOnly := filepath.Join(root, "CertOnlyDisc")
	if err := os.MkdirAll(filepath.Join(certOnly, "CERTIFICATE"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !IsBluRayDir(certOnly) {
		t.Fatal("expected CERTIFICATE-only directory to be detected as Blu-ray dir")
	}

	lowerCertOnly := filepath.Join(root, "LowerCertDisc")
	if err := os.MkdirAll(filepath.Join(lowerCertOnly, "certificate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !IsBluRayDir(lowerCertOnly) {
		t.Fatal("expected lowercase certificate directory to be detected as Blu-ray dir")
	}

	fileNamedCert := filepath.Join(root, "NotADisc")
	if err := os.MkdirAll(fileNamedCert, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileNamedCert, "CERTIFICATE"), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if IsBluRayDir(fileNamedCert) {
		t.Fatal("expected file named CERTIFICATE not to be detected as Blu-ray dir")
	}

	regularDir := filepath.Join(root, "RegularMovie")
	if err := os.MkdirAll(regularDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if IsBluRayDir(regularDir) {
		t.Fatal("expected regular empty directory not to be detected as Blu-ray dir")
	}
}

func TestDefaultRuntimeConfigAudioExtsMatchesV2(t *testing.T) {
	t.Cleanup(func() { SetRuntimeConfig(defaultRuntimeConfig()) })
	SetRuntimeConfig(defaultRuntimeConfig())

	wantAudioExts := []string{
		".aac", ".ac3", ".amr", ".caf", ".cda", ".dsf", ".dff", ".kar",
		".m4a", ".mp1", ".mp2", ".mp3", ".mid", ".mod", ".mka", ".mpc",
		".nsf", ".ogg", ".pcm", ".rmi", ".s3m", ".snd", ".spx", ".tak",
		".tta", ".vqf", ".wav", ".wma", ".aifc", ".aiff", ".alac", ".adif",
		".adts", ".flac", ".midi", ".opus", ".sfalc",
	}
	cfg := CurrentRuntimeConfig()
	if len(cfg.AudioExts) != len(wantAudioExts) {
		t.Fatalf("len(AudioExts) = %d, want %d (%v)", len(cfg.AudioExts), len(wantAudioExts), cfg.AudioExts)
	}
	for _, ext := range wantAudioExts {
		if !IsAudioExt(ext) {
			t.Fatalf("expected default RMT_AUDIOEXT to include %s", ext)
		}
	}

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	videoSrc := filepath.Join(srcDir, "Inception.2010.2160p.mkv")
	videoDst := filepath.Join(dstDir, "Inception (2010) - 2160p.mkv")
	for _, name := range []string{
		"Inception.2010.2160p.mkv",
		"Inception.2010.2160p.mka",
		"Inception.2010.2160p.flac",
		"Inception.2010.2160p.ac3",
		"Inception.2010.2160p.aac",
		"Inception.2010.2160p.opus",
	} {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	companions := FindCompanionFiles(videoSrc, videoDst)
	if len(companions) != 5 {
		t.Fatalf("len(companions) = %d, want 5 (%+v)", len(companions), companions)
	}
	for _, c := range companions {
		if c.Kind != CompanionAudio {
			t.Fatalf("expected CompanionAudio for %s, got %s", c.SourcePath, c.Kind)
		}
	}
}
