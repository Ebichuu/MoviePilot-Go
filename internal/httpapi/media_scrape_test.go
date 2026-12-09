package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

type fakeManualScraper struct {
	movieNFOs   []int
	movieImgs   []int
	tvNFOs      []int
	episodeNFOs []string
	writeFiles  bool
}

func (f *fakeManualScraper) ScrapeMovieNFO(_ context.Context, tmdbID int, mediaPath string) error {
	f.movieNFOs = append(f.movieNFOs, tmdbID)
	if f.writeFiles {
		nfoPath := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".nfo"
		_ = os.MkdirAll(filepath.Dir(nfoPath), 0o755)
		return os.WriteFile(nfoPath, []byte(fmt.Sprintf("<movie><tmdbid>%d</tmdbid></movie>", tmdbID)), 0o600)
	}
	return nil
}

func (f *fakeManualScraper) ScrapeMovieImages(_ context.Context, tmdbID int, mediaPath string) error {
	f.movieImgs = append(f.movieImgs, tmdbID)
	if f.writeFiles {
		dir := filepath.Dir(mediaPath)
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "poster.jpg"), []byte("movie-poster"), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "fanart.jpg"), []byte("movie-fanart"), 0o600)
	}
	return nil
}

func (f *fakeManualScraper) ScrapeTVShowNFO(_ context.Context, tmdbID int, mediaPath string) error {
	f.tvNFOs = append(f.tvNFOs, tmdbID)
	if f.writeFiles {
		nfoPath := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".nfo"
		_ = os.MkdirAll(filepath.Dir(nfoPath), 0o755)
		return os.WriteFile(nfoPath, []byte(fmt.Sprintf("<tvshow><tmdbid>%d</tmdbid></tvshow>", tmdbID)), 0o600)
	}
	return nil
}

func (f *fakeManualScraper) ScrapeTVShowImages(_ context.Context, _ int, mediaPath string) error {
	if f.writeFiles {
		dir := filepath.Dir(mediaPath)
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "poster.jpg"), []byte("tv-poster"), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "backdrop.jpg"), []byte("tv-backdrop"), 0o600)
	}
	return nil
}

func (f *fakeManualScraper) ScrapeEpisodeNFO(_ context.Context, tmdbID, season, episode int, mediaPath string) error {
	f.episodeNFOs = append(f.episodeNFOs, fmt.Sprintf("ep-%d-%d", season, episode))
	if f.writeFiles {
		nfoPath := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".nfo"
		_ = os.MkdirAll(filepath.Dir(nfoPath), 0o755)
		return os.WriteFile(nfoPath, []byte(fmt.Sprintf("<episodedetails><tmdbid>%d</tmdbid><season>%d</season><episode>%d</episode></episodedetails>", tmdbID, season, episode)), 0o600)
	}
	return nil
}

func (f *fakeManualScraper) ScrapeEpisodeImages(_ context.Context, _, season, _ int, mediaPath string) error {
	if f.writeFiles {
		thumbPath := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".jpg"
		_ = os.MkdirAll(filepath.Dir(thumbPath), 0o755)
		_ = os.WriteFile(thumbPath, []byte("episode-thumb"), 0o600)
		seasonDir := filepath.Dir(mediaPath)
		showDir := filepath.Dir(seasonDir)
		_ = os.WriteFile(filepath.Join(showDir, fmt.Sprintf("season%02d-poster.jpg", season)), []byte("season-poster"), 0o600)
	}
	return nil
}

type fakeMediaServerRefresher struct {
	calls int
}

func (f *fakeMediaServerRefresher) RefreshAllMediaServers(_ context.Context) error {
	f.calls++
	return nil
}

type fakeRemoteScrapeStorage struct {
	mu       sync.Mutex
	listings map[string][]storage.Item
	uploaded map[string][]byte
}

func (s *fakeRemoteScrapeStorage) List(_ context.Context, storageName, requested, _, _ string) ([]storage.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, ok := s.listings[storageName+":"+requested]
	if !ok {
		return []storage.Item{}, nil
	}
	return items, nil
}

func (s *fakeRemoteScrapeStorage) Mkdir(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (s *fakeRemoteScrapeStorage) Delete(context.Context, string, string) (bool, error) {
	return true, nil
}

func (s *fakeRemoteScrapeStorage) Rename(context.Context, string, string, string, bool) (bool, error) {
	return true, nil
}

func (s *fakeRemoteScrapeStorage) Usage(context.Context, string) (storage.Usage, error) {
	return storage.Usage{}, nil
}

func (s *fakeRemoteScrapeStorage) TransType(context.Context, string) (map[string]any, error) {
	return map[string]any{"copy": "复制"}, nil
}

func (s *fakeRemoteScrapeStorage) Write(_ context.Context, storageName, path string, reader io.Reader, _ int64) error {
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uploaded == nil {
		s.uploaded = make(map[string][]byte)
	}
	s.uploaded[storageName+":"+path] = data
	return nil
}

func TestScrapeMediaAndManualTransferEnhanced(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	movieFile := filepath.Join(srcDir, "Dune.2021.2160p.mkv")
	if err := os.WriteFile(movieFile, []byte("movie-content"), 0o600); err != nil {
		t.Fatalf("write movie: %v", err)
	}

	scraper := &fakeManualScraper{}
	refresher := &fakeMediaServerRefresher{}
	authSvc := auth.NewService(nil, "scrape-jwt", "scrape-res", 3600_000_000_000)
	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	token, _ := authSvc.AccessToken(admin)

	router := NewRouter(Dependencies{
		Config:               config.Config{MaxRequestBody: 1 << 20, FrontendDir: t.TempDir()},
		Auth:                 authSvc,
		Users:                fakeUserLookup{user: admin},
		Scraper:              scraper,
		MediaServerRefresher: refresher,
	})

	t.Run("POST /media/scrape/local scrapes movie NFO and images", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{"path": movieFile, "name": "Dune.2021.2160p.mkv"})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/media/scrape/local?media_source=themoviedb&media_id=438631&type_name=电影", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Success {
			t.Fatalf("scrape response = %s", rec.Body.String())
		}
		if len(scraper.movieNFOs) != 1 || scraper.movieNFOs[0] != 438631 || len(scraper.movieImgs) != 1 {
			t.Fatalf("scraper calls nfo=%v imgs=%v", scraper.movieNFOs, scraper.movieImgs)
		}
	})

	t.Run("POST /transfer/manual copy + scrape + refresh", func(t *testing.T) {
		targetFile := filepath.Join(dstDir, "Dune (2021)", "Dune (2021).mkv")
		payload, _ := json.Marshal(map[string]any{
			"source_path":         movieFile,
			"target_path":         targetFile,
			"storage":             "local",
			"transfer_type":       "copy",
			"scrape":              true,
			"refresh_mediaserver": true,
			"tmdbid":              438631,
			"media_type":          "电影",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Success {
			t.Fatalf("manual transfer response = %s", rec.Body.String())
		}
		if _, err := os.Stat(targetFile); err != nil {
			t.Fatalf("copied target missing: %v", err)
		}
		if _, err := os.Stat(movieFile); err != nil {
			t.Fatalf("source should remain after copy: %v", err)
		}
		if refresher.calls != 1 {
			t.Fatalf("refresher calls = %d, want 1", refresher.calls)
		}
		if len(scraper.movieNFOs) != 2 {
			t.Fatalf("expected second scrape after manual transfer, got %v", scraper.movieNFOs)
		}
	})
}

func TestScrapeMediaCrossStorageMovieAndTVDirectoryUploads(t *testing.T) {
	t.Parallel()

	remoteBackend := &fakeRemoteScrapeStorage{
		listings: map[string][]storage.Item{
			"alipan:/Media/TV/Breaking Bad (2008)": {
				{
					Storage: "alipan",
					Type:    "dir",
					Name:    "Season 1",
					Path:    "/Media/TV/Breaking Bad (2008)/Season 1",
				},
			},
			"alipan:/Media/TV/Breaking Bad (2008)/Season 1": {
				{
					Storage: "alipan",
					Type:    "file",
					Name:    "Breaking.Bad.S01E01.1080p.mkv",
					Path:    "/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E01.1080p.mkv",
				},
				{
					Storage: "alipan",
					Type:    "file",
					Name:    "Breaking.Bad.S01E02.1080p.mkv",
					Path:    "/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E02.1080p.mkv",
				},
			},
		},
		uploaded: make(map[string][]byte),
	}

	registry := storage.NewProviderRegistry()
	registry.Register("u115", remoteBackend)
	registry.Register("alipan", remoteBackend)

	scraper := &fakeManualScraper{writeFiles: true}
	authSvc := auth.NewService(nil, "remote-scrape-jwt", "remote-scrape-res", 3600_000_000_000)
	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	token, _ := authSvc.AccessToken(admin)

	router := NewRouter(Dependencies{
		Config:  config.Config{MaxRequestBody: 1 << 20, FrontendDir: t.TempDir()},
		Auth:    authSvc,
		Users:   fakeUserLookup{user: admin},
		Scraper: scraper,
		Storage: registry,
	})

	t.Run("u115 movie file scrape uploads NFO and artwork without uploading placeholder video", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{
			"storage": "u115",
			"type":    "file",
			"name":    "Dune.2021.mkv",
			"path":    "/Media/Movies/Dune (2021)/Dune.2021.mkv",
		})
		req := httptest.NewRequest(
			http.MethodPost,
			"/api/v1/media/scrape/u115?media_source=themoviedb&media_id=438631&type_name=电影",
			strings.NewReader(string(payload)),
		)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Success {
			t.Fatalf("u115 scrape failed: %s", rec.Body.String())
		}
		for _, wantKey := range []string{
			"u115:/Media/Movies/Dune (2021)/Dune.2021.nfo",
			"u115:/Media/Movies/Dune (2021)/poster.jpg",
			"u115:/Media/Movies/Dune (2021)/fanart.jpg",
		} {
			if len(remoteBackend.uploaded[wantKey]) == 0 {
				t.Fatalf("missing uploaded metadata %q; uploaded=%v", wantKey, uploadedKeys(remoteBackend.uploaded))
			}
		}
		if _, exists := remoteBackend.uploaded["u115:/Media/Movies/Dune (2021)/Dune.2021.mkv"]; exists {
			t.Fatalf("placeholder video file must never be uploaded back to remote storage")
		}
	})

	t.Run("alipan TV directory scrape recursively lists Season subfolder and uploads show + episode NFOs and artwork", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{
			"storage": "alipan",
			"type":    "dir",
			"name":    "Breaking Bad (2008)",
			"path":    "/Media/TV/Breaking Bad (2008)",
		})
		req := httptest.NewRequest(
			http.MethodPost,
			"/api/v1/media/scrape/alipan?media_source=themoviedb&media_id=1396&type_name=电视剧",
			strings.NewReader(string(payload)),
		)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Success {
			t.Fatalf("alipan TV scrape failed: %s", rec.Body.String())
		}
		for _, wantKey := range []string{
			"alipan:/Media/TV/Breaking Bad (2008)/tvshow.nfo",
			"alipan:/Media/TV/Breaking Bad (2008)/poster.jpg",
			"alipan:/Media/TV/Breaking Bad (2008)/backdrop.jpg",
			"alipan:/Media/TV/Breaking Bad (2008)/season01-poster.jpg",
			"alipan:/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E01.1080p.nfo",
			"alipan:/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E01.1080p.jpg",
			"alipan:/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E02.1080p.nfo",
			"alipan:/Media/TV/Breaking Bad (2008)/Season 1/Breaking.Bad.S01E02.1080p.jpg",
		} {
			if len(remoteBackend.uploaded[wantKey]) == 0 {
				t.Fatalf("missing uploaded TV metadata %q; uploaded=%v", wantKey, uploadedKeys(remoteBackend.uploaded))
			}
		}
		for k := range remoteBackend.uploaded {
			if strings.HasSuffix(k, ".mkv") {
				t.Fatalf("placeholder video %q must not be uploaded", k)
			}
		}
	})

	t.Run("unregistered storage returns graceful success=false", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{"path": "/Movies/Dune.mkv"})
		req := httptest.NewRequest(
			http.MethodPost,
			"/api/v1/media/scrape/unknown_cloud?media_source=themoviedb&media_id=438631",
			strings.NewReader(string(payload)),
		)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.Success || !strings.Contains(resp.Message, "unknown_cloud") {
			t.Fatalf("expected graceful unsupported storage message, got %#v", resp)
		}
	})
}

func uploadedKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
