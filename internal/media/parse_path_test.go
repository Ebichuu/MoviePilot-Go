package media

import "testing"

func TestParsePathInheritsParentDirectoryContext(t *testing.T) {
	t.Run("tv season folder with bare episode filename", func(t *testing.T) {
		got := ParsePath(`/downloads/三体 (2023)/Season 1/E01.mkv`, Options{})
		if got.Name() != "三体" {
			t.Fatalf("Name() = %q, want 三体", got.Name())
		}
		if got.Year != "2023" {
			t.Fatalf("Year = %q, want 2023", got.Year)
		}
		if got.Type != TypeTV {
			t.Fatalf("Type = %q, want %q", got.Type, TypeTV)
		}
		if got.BeginSeason != 1 || got.BeginEpisode != 1 {
			t.Fatalf("S%dE%d, want S1E1", got.BeginSeason, got.BeginEpisode)
		}
	})

	t.Run("movie folder with generic movie filename", func(t *testing.T) {
		got := ParsePath(`/media/movies/Dune Part Two (2024)/movie.mkv`, Options{})
		if got.Name() != "Dune Part Two" {
			t.Fatalf("Name() = %q, want Dune Part Two", got.Name())
		}
		if got.Year != "2024" {
			t.Fatalf("Year = %q, want 2024", got.Year)
		}
	})

	t.Run("specials folder sets season zero and tv type", func(t *testing.T) {
		got := ParsePath(`/tv/进击的巨人 (2013)/Specials/E02.mkv`, Options{})
		if got.Name() != "进击的巨人" {
			t.Fatalf("Name() = %q, want 进击的巨人", got.Name())
		}
		if got.Type != TypeTV {
			t.Fatalf("Type = %q, want %q", got.Type, TypeTV)
		}
		if got.BeginSeason != 0 || got.BeginEpisode != 2 {
			t.Fatalf("S%dE%d, want S0E2", got.BeginSeason, got.BeginEpisode)
		}
	})

	t.Run("bdmv stream m2ts is not misclassified as tv episode", func(t *testing.T) {
		got := ParsePath(`/downloads/Dune.2021.2160p.UHD.BluRay/BDMV/STREAM/00001.m2ts`, Options{DisableGlobalDefaults: true})
		if got.Type != TypeUnknown {
			t.Fatalf("Type = %q, want %q", got.Type, TypeUnknown)
		}
		if got.Name() != "Stream" {
			t.Fatalf("Name() = %q, want Stream", got.Name())
		}
		if got.Year != "" || got.Resolution != "" {
			t.Fatalf("Year/Resolution = (%q, %q), want empty", got.Year, got.Resolution)
		}
		if got.BeginEpisode != 0 || got.Season() != "" || got.Episode() != "" {
			t.Fatalf("BeginEpisode/Season/Episode = (%d, %q, %q), want (0, '', '')", got.BeginEpisode, got.Season(), got.Episode())
		}
	})

	t.Run("bdmv certificate short numeric file is not misclassified as tv episode", func(t *testing.T) {
		got := ParsePath(`/downloads/Dune.2021.2160p.UHD.BluRay/CERTIFICATE/0001.bdmv`, Options{DisableGlobalDefaults: true})
		if got.Type != TypeUnknown || got.BeginEpisode != 0 || got.Season() != "" || got.Episode() != "" {
			t.Fatalf("unexpected TV classification for CERTIFICATE file: %+v", got)
		}
	})

	t.Run("bilingual movie path matches V2", func(t *testing.T) {
		got := ParsePath(`/downloads/流浪地球2.The.Wandering.Earth.II.2023.2160p.WEB-DL.mkv`, Options{DisableGlobalDefaults: true})
		if got.ChineseName != "流浪地球2" || got.EnglishName != "The Wandering Earth Ii" || got.Name() != "The Wandering Earth Ii" {
			t.Fatalf("got (cn=%q en=%q name=%q), want (流浪地球2, The Wandering Earth Ii, The Wandering Earth Ii)", got.ChineseName, got.EnglishName, got.Name())
		}
	})
}

func TestSetVideoExtensionsRuntimeConfig(t *testing.T) {
	t.Cleanup(func() { SetVideoExtensions(nil) })
	SetVideoExtensions([]string{".mkv", ".customvid"})
	if !IsVideoExtension(".customvid") {
		t.Fatal("expected .customvid to be recognized")
	}
	if IsVideoExtension(".mp4") {
		t.Fatal("expected .mp4 to be excluded when overridden")
	}
}
