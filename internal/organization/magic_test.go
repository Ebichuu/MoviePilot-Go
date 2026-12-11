package organization

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectVideoExtensionAndIsVideoFile(t *testing.T) {
	t.Parallel()

	tsHeader := make([]byte, 400)
	tsHeader[0] = 0x47
	tsHeader[188] = 0x47
	tsHeader[376] = 0x47

	m2tsHeader := make([]byte, 400)
	m2tsHeader[4] = 0x47
	m2tsHeader[196] = 0x47
	m2tsHeader[388] = 0x47

	cases := []struct {
		name    string
		file    string
		header  []byte
		wantExt string
		wantVid bool
	}{
		{
			name:    "extensionless MKV",
			file:    "Sherlock_S01E01",
			header:  []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'},
			wantExt: ".mkv",
			wantVid: true,
		},
		{
			name:    "dot-containing release name without video ext (MKV)",
			file:    "Sherlock.S01E01.1080p",
			header:  []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02, 0x03, 0x04},
			wantExt: ".mkv",
			wantVid: true,
		},
		{
			name:    "extensionless WebM",
			file:    "clip_webm",
			header:  []byte{0x1A, 0x45, 0xDF, 0xA3, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'},
			wantExt: ".webm",
			wantVid: true,
		},
		{
			name:    "extensionless MP4",
			file:    "Sintel.2010.1080p",
			header:  []byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'},
			wantExt: ".mp4",
			wantVid: true,
		},
		{
			name:    "extensionless MOV",
			file:    "sample_mov",
			header:  []byte{0x00, 0x00, 0x00, 0x14, 'f', 't', 'y', 'p', 'q', 't', ' ', ' '},
			wantExt: ".mov",
			wantVid: true,
		},
		{
			name:    "extensionless AVI",
			file:    "old_movie",
			header:  []byte{'R', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00, 'A', 'V', 'I', ' '},
			wantExt: ".avi",
			wantVid: true,
		},
		{
			name:    "extensionless FLV",
			file:    "stream_flv",
			header:  []byte{'F', 'L', 'V', 0x01, 0x05, 0x00, 0x00, 0x00, 0x09},
			wantExt: ".flv",
			wantVid: true,
		},
		{
			name:    "extensionless RMVB",
			file:    "classic_rm",
			header:  []byte{'.', 'R', 'M', 'F', 0x00, 0x00, 0x00, 0x12},
			wantExt: ".rmvb",
			wantVid: true,
		},
		{
			name:    "extensionless WMV with ASF video stream GUID",
			file:    "clip_wmv",
			header:  append(append([]byte{}, asfMagicHeader...), asfVideoMediaGUID...),
			wantExt: ".wmv",
			wantVid: true,
		},
		{
			name:    "extensionless WMA audio-only ASF is not video",
			file:    "audio_wma",
			header:  append(append([]byte{}, asfMagicHeader...), []byte{0x40, 0x9E, 0x69, 0xF8}...),
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "m4a audio with ftyp M4A is not video",
			file:    "soundtrack.m4a",
			header:  []byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "extensionless m4b audiobook is not video",
			file:    "audiobook_noext",
			header:  []byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'M', '4', 'B', ' '},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "heic image is not video",
			file:    "poster.heic",
			header:  []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c'},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "extensionless avif image is not video",
			file:    "cover_avif",
			header:  []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f'},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "extensionless video ending with .AAC is recognized",
			file:    "Movie.2024.1080p.WEB-DL.AAC",
			header:  []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'},
			wantExt: ".mkv",
			wantVid: true,
		},
		{
			name:    "extensionless video ending with .DTS is recognized",
			file:    "Show.S01E01.1080p.DTS",
			header:  []byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'},
			wantExt: ".mp4",
			wantVid: true,
		},
		{
			name:    "real .aac raw audio is not video",
			file:    "track.aac",
			header:  []byte{0xFF, 0xF1, 0x50, 0x80, 0x02, 0x1F, 0xFC},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "extensionless MPEG-PS",
			file:    "clip_mpg",
			header:  []byte{0x00, 0x00, 0x01, 0xBA, 0x44, 0x00},
			wantExt: ".mpg",
			wantVid: true,
		},
		{
			name:    "extensionless MPEG-TS",
			file:    "broadcast_ts",
			header:  tsHeader,
			wantExt: ".ts",
			wantVid: true,
		},
		{
			name:    "extensionless M2TS",
			file:    "bdav_m2ts",
			header:  m2tsHeader,
			wantExt: ".m2ts",
			wantVid: true,
		},
		{
			name:    "extensionless plain text is not video",
			file:    "README",
			header:  []byte("hello world plain text"),
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "known non-video extension skips magic check",
			file:    "fake.nfo",
			header:  []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02, 0x03, 0x04},
			wantExt: "",
			wantVid: false,
		},
		{
			name:    "normal .mkv passes fast path without magic",
			file:    "normal.mkv",
			header:  []byte("dummy"),
			wantExt: "",
			wantVid: true,
		},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.file)
			if err := os.WriteFile(p, tc.header, 0o600); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
			if got := DetectVideoExtension(p); got != tc.wantExt {
				t.Fatalf("DetectVideoExtension(%q) = %q, want %q", tc.file, got, tc.wantExt)
			}
			if got := IsVideoFile(p); got != tc.wantVid {
				t.Fatalf("IsVideoFile(%q) = %v, want %v", tc.file, got, tc.wantVid)
			}
		})
	}
}

func TestRenderRelativeTargetInfersExtensionForExtensionlessVideo(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tvPath := filepath.Join(dir, "Sherlock.S01E01.1080p")
	mkvHeader := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'}
	if err := os.WriteFile(tvPath, mkvHeader, 0o600); err != nil {
		t.Fatal(err)
	}

	gotTV, err := RenderRelativeTarget(NamingInput{
		SourcePath: tvPath,
		MediaType:  "电视剧",
		Title:      "神探夏洛克",
		Year:       "2010",
	}, NamingTemplates{})
	if err != nil {
		t.Fatalf("RenderRelativeTarget(tv) error = %v", err)
	}
	wantTV := "神探夏洛克 (2010)/Season 1/神探夏洛克 - S01E01 - 第 1 集.mkv"
	if gotTV != wantTV {
		t.Fatalf("tv target = %q, want %q", gotTV, wantTV)
	}

	moviePath := filepath.Join(dir, "Sintel.2010.1080p")
	mp4Header := []byte{0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}
	if err := os.WriteFile(moviePath, mp4Header, 0o600); err != nil {
		t.Fatal(err)
	}

	gotMovie, err := RenderRelativeTarget(NamingInput{
		SourcePath: moviePath,
		MediaType:  "电影",
		Title:      "寻龙记",
		Year:       "2010",
	}, NamingTemplates{})
	if err != nil {
		t.Fatalf("RenderRelativeTarget(movie) error = %v", err)
	}
	wantMovie := "寻龙记 (2010)/寻龙记 (2010) - 1080p.mp4"
	if gotMovie != wantMovie {
		t.Fatalf("movie target = %q, want %q", gotMovie, wantMovie)
	}
}
