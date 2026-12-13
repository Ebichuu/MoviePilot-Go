package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
)

func TestEmbyTVWebhookUsesSeriesIDAndDoesNotUseEpisodeProviderIDs(t *testing.T) {
	t.Parallel()

	for _, itemType := range []string{"Episode", "Season"} {
		payload, _ := json.Marshal(map[string]any{
			"Event": "playback.start",
			"Item": map[string]any{
				"Type":              itemType,
				"Id":                "child-item-1",
				"Name":              "第 24 集",
				"SeriesName":        "生逢其时",
				"SeriesId":          "series-item-1",
				"ParentIndexNumber": 1,
				"IndexNumber":       24,
				"ProviderIds":       map[string]any{"Tmdb": "7750138"},
			},
		})
		ev, ok := parseWebhookPayload(payload, "emby")
		if !ok {
			t.Fatalf("%s webhook parse failed", itemType)
		}
		if ev.ItemID != "series-item-1" {
			t.Fatalf("%s ItemID = %q, want series-item-1", itemType, ev.ItemID)
		}
		if ev.MediaSource != "" || ev.MediaID != "" {
			t.Fatalf("%s should NOT copy episode/season ProviderIds as series identity, got (%q, %q)", itemType, ev.MediaSource, ev.MediaID)
		}
	}

	// Movie webhooks still extract canonical ProviderIds.
	moviePayload, _ := json.Marshal(map[string]any{
		"Event": "playback.start",
		"Item": map[string]any{
			"Type":        "Movie",
			"Id":          "movie-item-1",
			"Name":        "Dune",
			"ProviderIds": map[string]any{"Tmdb": "438631", "Imdb": "tt1160419"},
		},
	})
	movieEv, ok := parseWebhookPayload(moviePayload, "emby")
	if !ok {
		t.Fatal("movie webhook parse failed")
	}
	if movieEv.ItemID != "movie-item-1" || movieEv.MediaSource != "themoviedb" || movieEv.MediaID != "438631" {
		t.Fatalf("movie webhook identity = (%q, %q, %q)", movieEv.ItemID, movieEv.MediaSource, movieEv.MediaID)
	}
}

func TestNormalizedSiteDomainPreservesMultiLevelDomains(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"https://u2.dmhy.org/torrents.php": "u2.dmhy.org",
		"https://share.dmhy.org/":          "share.dmhy.org",
		"https://pt.ecust.pp.ua/":          "pt.ecust.pp.ua",
	}
	for rawURL, want := range cases {
		if got := normalizedSiteDomain(rawURL); got != want {
			t.Errorf("normalizedSiteDomain(%q) = %q, want %q", rawURL, got, want)
		}
	}
	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatalf("defs.Load: %v", err)
	}
	if def, ok := cat.ByDomain("https://www.uhddolby.com/"); !ok || def.ID != 52 {
		t.Errorf("ByDomain(uhddolby) = (%+v, %t), want ID 52", def, ok)
	}
	if def, ok := cat.ByDomain("https://www.colapt.com/"); !ok || def.ID != 138 {
		t.Errorf("ByDomain(colapt) = (%+v, %t), want ID 138", def, ok)
	}
}

func TestStaticHandlerRewritesTopLeftV2BadgeToGo(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sampleJS := `Ge("h1",{class:"leading-normal text-xl"},[Ge("span",{class:"moviepilot-wordmark"},"MOVIEPILOT"),Je(),Ge("span",{class:"text-sm text-gray-500"},"v2")],-1);const api="v2";`
	if err := os.WriteFile(filepath.Join(assetsDir, "default-test.js"), []byte(sampleJS), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := staticHandler(dir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/default-test.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `class:"text-sm text-gray-500"},"Go"`) {
		t.Fatalf("wordmark badge not rewritten to Go: %s", body)
	}
	if !strings.Contains(body, `const api="v2";`) {
		t.Fatalf("unrelated v2 literal was altered: %s", body)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache for patched asset", rec.Header().Get("Cache-Control"))
	}
}

func TestManualTransferSupportsLocalDirectorySource(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	srcDir := filepath.Join(root, "downloads", "Dune.2021")
	dstDir := filepath.Join(root, "library")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "Dune.2021.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("fake-mkv-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(map[string]any{
		"storage":       "local",
		"source_path":   srcDir,
		"target_path":   dstDir,
		"transfer_type": "copy",
	})
	deps := Dependencies{
		TransferTracker: NewTransferTracker(),
	}
	rec := httptest.NewRecorder()
	deps.manualTransfer(rec, httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual", strings.NewReader(string(payload))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v body=%s", err, rec.Body.String())
	}
	if !resp.Success {
		t.Fatalf("manualTransfer directory failed: message=%q body=%s", resp.Message, rec.Body.String())
	}
	// Verify the file was actually copied into dstDir (not rejected as non-regular file).
	var copied int
	_ = filepath.WalkDir(dstDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(p), ".mkv") {
			copied++
		}
		return nil
	})
	if copied != 1 {
		t.Fatalf("expected 1 copied mkv in %s, got %d (resp=%s)", dstDir, copied, rec.Body.String())
	}
}

func TestSiteUpdateUpgradesLegacyNexusPHPAdapterForDedicatedSite(t *testing.T) {
	t.Parallel()
	current := database.Site{
		ID:      7,
		Name:    "www.colapt.com",
		Domain:  "www.colapt.com",
		URL:     "https://www.colapt.com/",
		Adapter: "nexusphp",
		Enabled: true,
		Config:  map[string]any{},
	}
	apiKey := "cola-key"
	req := siteRequest{
		ID:     siteOptionalInt{Set: true, Value: 7},
		URL:    "https://www.colapt.com/",
		Parser: "nexusphp",
		APIKey: &apiKey,
	}
	cat, err := defs.Load("", nil)
	if err != nil {
		t.Fatalf("defs.Load: %v", err)
	}
	updated, err := req.toSite(false, current, cat)
	if err != nil {
		t.Fatalf("toSite() error = %v", err)
	}
	if updated.Adapter != "mTorrent" {
		t.Fatalf("updated.Adapter = %q, want mTorrent", updated.Adapter)
	}
}

func TestManualTransferSupportsLocalDirectoryTarget(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	srcDir := filepath.Join(root, "downloads")
	dstDir := filepath.Join(root, "media", "电视剧")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "Sherlock.S01E04.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("fake-sherlock-e04"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(map[string]any{
		"storage":       "local",
		"source_path":   srcFile,
		"target_path":   dstDir,
		"transfer_type": "copy",
	})
	deps := Dependencies{
		TransferTracker: NewTransferTracker(),
	}
	rec := httptest.NewRecorder()
	deps.manualTransfer(rec, httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual", strings.NewReader(string(payload))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v body=%s", err, rec.Body.String())
	}
	if !resp.Success {
		t.Fatalf("manualTransfer to directory target failed: message=%q body=%s", resp.Message, rec.Body.String())
	}
	expectedFile := filepath.Join(dstDir, "Sherlock.S01E04.1080p.mkv")
	if _, err := os.Stat(expectedFile); err != nil {
		t.Fatalf("expected transferred file %s to exist: %v", expectedFile, err)
	}
}
