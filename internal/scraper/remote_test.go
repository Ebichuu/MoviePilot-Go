package scraper

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type fakeLocalScraper struct{}

func (fakeLocalScraper) ScrapeMovieNFO(_ context.Context, _ int, moviePath string) error {
	return os.WriteFile(filepath.Join(filepath.Dir(moviePath), "movie.nfo"), []byte("<movie/>"), 0o600)
}
func (fakeLocalScraper) ScrapeMovieImages(_ context.Context, _ int, moviePath string) error {
	return os.WriteFile(filepath.Join(filepath.Dir(moviePath), "poster.jpg"), []byte("img"), 0o600)
}
func (fakeLocalScraper) ScrapeTVShowNFO(_ context.Context, _ int, showPath string) error {
	return os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(showPath)), "tvshow.nfo"), []byte("<tvshow/>"), 0o600)
}
func (fakeLocalScraper) ScrapeTVShowImages(_ context.Context, _ int, _ string) error { return nil }
func (fakeLocalScraper) ScrapeEpisodeNFO(_ context.Context, _, _, _ int, epPath string) error {
	stem := epPath[:len(epPath)-len(filepath.Ext(epPath))]
	return os.WriteFile(stem+".nfo", []byte("<episodedetails/>"), 0o600)
}
func (fakeLocalScraper) ScrapeEpisodeImages(_ context.Context, _, _, _ int, _ string) error {
	return nil
}

type recordingStorageWriter struct {
	written map[string][]byte
}

func (w *recordingStorageWriter) Write(_ context.Context, storageName, remotePath string, r io.Reader, _ int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if w.written == nil {
		w.written = make(map[string][]byte)
	}
	w.written[storageName+":"+remotePath] = data
	return nil
}

func TestScrapeRemoteUploadsMovieAndTVArtifacts(t *testing.T) {
	writer := &recordingStorageWriter{}
	n, err := ScrapeRemote(context.Background(), fakeLocalScraper{}, writer, "u115", "/Movies/Dune (2024)/Dune (2024).mkv", false, 693134, 0, 0)
	if err != nil {
		t.Fatalf("ScrapeRemote movie err = %v", err)
	}
	if n != 2 {
		t.Fatalf("uploaded = %d, want 2", n)
	}
	if string(writer.written["u115:/Movies/Dune (2024)/movie.nfo"]) != "<movie/>" {
		t.Fatalf("missing remote movie.nfo: %+v", writer.written)
	}
	if string(writer.written["u115:/Movies/Dune (2024)/poster.jpg"]) != "img" {
		t.Fatalf("missing remote poster.jpg: %+v", writer.written)
	}

	tvWriter := &recordingStorageWriter{}
	nTV, err := ScrapeRemote(context.Background(), fakeLocalScraper{}, tvWriter, "u115", "/TV/Show (2024)/Season 1/Show - S01E01.mkv", true, 12345, 1, 1)
	if err != nil {
		t.Fatalf("ScrapeRemote tv err = %v", err)
	}
	if nTV != 2 {
		t.Fatalf("uploaded tv = %d, want 2 (%+v)", nTV, tvWriter.written)
	}
	if string(tvWriter.written["u115:/TV/Show (2024)/tvshow.nfo"]) != "<tvshow/>" {
		t.Fatalf("missing remote tvshow.nfo: %+v", tvWriter.written)
	}
	if string(tvWriter.written["u115:/TV/Show (2024)/Season 1/Show - S01E01.nfo"]) != "<episodedetails/>" {
		t.Fatalf("missing remote episode nfo: %+v", tvWriter.written)
	}
}
