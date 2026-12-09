package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/subscriptionflow"
	"github.com/moviepilot-go/moviepilot-go/internal/telegrambot"
)

func TestTelegramAutoDownloadTVComplementaryBatchAndFallbackSubscription(t *testing.T) {
	t.Parallel()

	var downloaded []string
	var createdSubs []database.NewSubscription

	svc := newTelegramMediaServices(nil, nil, nil, nil, nil, nil, "admin")
	svc.detailFn = func(_ context.Context, source, id string) (metadata.Media, error) {
		if source != "themoviedb" || id != "tv:95396" {
			t.Fatalf("unexpected detail query %s / %s", source, id)
		}
		return metadata.Media{
			Source: "themoviedb",
			ID:     "95396",
			Type:   "tv",
			Title:  "Severance",
			SeasonInfo: []metadata.SeasonInfo{
				{SeasonNumber: 1, EpisodeCount: 6},
			},
		}, nil
	}
	svc.existingEpisodesFn = func(_ context.Context, _ subscriptionflow.ExistingEpisodesQuery) ([]subscription.Episode, error) {
		// 媒体库中已存在 S01E01
		return []subscription.Episode{{Season: 1, Episode: 1}}, nil
	}
	svc.downloadOneFn = func(_ context.Context, _ int64, _ string, _ telegrambot.MediaCandidate, torrent telegrambot.TorrentCandidate, _ string) (string, error) {
		downloaded = append(downloaded, torrent.Title)
		return "已提交下载：" + torrent.Title, nil
	}
	svc.createSubFn = func(_ context.Context, input database.NewSubscription) (int64, error) {
		createdSubs = append(createdSubs, input)
		return 42, nil
	}

	torrents := []telegrambot.TorrentCandidate{
		{Title: "Severance.S02E01.2160p.WEB-DL", Seeders: 999},     // 非当前季，必须排除
		{Title: "Severance.S01E01.1080p.WEB-DL", Seeders: 500},     // 媒体库已有，必须跳过
		{Title: "Severance.S01E02-E03.1080p.WEB-DL", Seeders: 80},  // 互补覆盖 E02, E03
		{Title: "Severance.S01E03-E04.1080p.WEB-DL", Seeders: 120}, // 与 E03 重叠，优先级低于零重叠的 E04
		{Title: "Severance.S01E04.1080p.WEB-DL", Seeders: 60},      // 零重叠互补覆盖 E04
	}

	msg, err := svc.AutoDownload(
		context.Background(),
		1001,
		"admin",
		telegrambot.MediaCandidate{
			Title:  "人生切割术",
			Year:   "2022",
			Type:   "电视剧",
			TMDBID: 95396,
			Season: 1,
		},
		torrents,
		"/downloads/tv",
	)
	if err != nil {
		t.Fatalf("AutoDownload returned error: %v", err)
	}

	wantDownloaded := []string{
		"Severance.S01E02-E03.1080p.WEB-DL",
		"Severance.S01E04.1080p.WEB-DL",
	}
	if !reflect.DeepEqual(downloaded, wantDownloaded) {
		t.Fatalf("downloaded = %#v, want %#v", downloaded, wantDownloaded)
	}

	if len(createdSubs) != 1 {
		t.Fatalf("createdSubs count = %d, want 1", len(createdSubs))
	}
	sub := createdSubs[0]
	if sub.Season == nil || *sub.Season != 1 || sub.State != subscription.PendingSearch {
		t.Fatalf("unexpected fallback subscription = %#v", sub)
	}
	if sub.Config["total_episode"] != 6 || sub.Config["lack_episode"] != 2 {
		t.Fatalf("unexpected episode counts in config = %#v", sub.Config)
	}
	wantNote := []int{1, 2, 3, 4}
	if !reflect.DeepEqual(sub.Config["note"], wantNote) {
		t.Fatalf("config.note = %#v, want %#v", sub.Config["note"], wantNote)
	}
	if sub.Config["save_path"] != "/downloads/tv" {
		t.Fatalf("config.save_path = %#v, want /downloads/tv", sub.Config["save_path"])
	}
	if !strings.Contains(msg, "#42") || !strings.Contains(msg, "2 个下载任务") {
		t.Fatalf("unexpected summary message = %q", msg)
	}
}

func TestTelegramAutoDownloadTVFullSeasonPackAndCompleteCoverageSkipSubscription(t *testing.T) {
	t.Parallel()

	t.Run("empty library prefers full-season pack without creating fallback subscription", func(t *testing.T) {
		var downloaded []string
		subCalls := 0

		svc := newTelegramMediaServices(nil, nil, nil, nil, nil, nil, "admin")
		svc.detailFn = func(context.Context, string, string) (metadata.Media, error) {
			return metadata.Media{
				SeasonInfo: []metadata.SeasonInfo{{SeasonNumber: 1, EpisodeCount: 8}},
			}, nil
		}
		svc.downloadOneFn = func(_ context.Context, _ int64, _ string, _ telegrambot.MediaCandidate, torrent telegrambot.TorrentCandidate, _ string) (string, error) {
			downloaded = append(downloaded, torrent.Title)
			return "已提交下载：" + torrent.Title, nil
		}
		svc.createSubFn = func(context.Context, database.NewSubscription) (int64, error) {
			subCalls++
			return 99, nil
		}

		msg, err := svc.AutoDownload(
			context.Background(),
			1001,
			"admin",
			telegrambot.MediaCandidate{Title: "Fallout", Type: "电视剧", TMDBID: 106379, Season: 1},
			[]telegrambot.TorrentCandidate{
				{Title: "Fallout.S01E01.1080p.WEB-DL", Seeders: 300},
				{Title: "Fallout.S01.2160p.WEB-DL", Seeders: 150},
			},
			"",
		)
		if err != nil {
			t.Fatalf("AutoDownload error: %v", err)
		}
		if !reflect.DeepEqual(downloaded, []string{"Fallout.S01.2160p.WEB-DL"}) {
			t.Fatalf("expected season pack download, got %#v", downloaded)
		}
		if subCalls != 0 {
			t.Fatalf("expected 0 fallback subscriptions when full-season pack succeeds, got %d", subCalls)
		}
		if !strings.Contains(msg, "Fallout.S01.2160p.WEB-DL") {
			t.Fatalf("unexpected msg = %q", msg)
		}
	})

	t.Run("complementary episodes covering 100% of remaining missing episodes do not create subscription", func(t *testing.T) {
		var downloaded []string
		subCalls := 0

		svc := newTelegramMediaServices(nil, nil, nil, nil, nil, nil, "admin")
		svc.detailFn = func(context.Context, string, string) (metadata.Media, error) {
			return metadata.Media{
				SeasonInfo: []metadata.SeasonInfo{{SeasonNumber: 1, EpisodeCount: 3}},
			}, nil
		}
		svc.existingEpisodesFn = func(context.Context, subscriptionflow.ExistingEpisodesQuery) ([]subscription.Episode, error) {
			return []subscription.Episode{{Season: 1, Episode: 1}}, nil
		}
		svc.downloadOneFn = func(_ context.Context, _ int64, _ string, _ telegrambot.MediaCandidate, torrent telegrambot.TorrentCandidate, _ string) (string, error) {
			downloaded = append(downloaded, torrent.Title)
			return "已提交下载：" + torrent.Title, nil
		}
		svc.createSubFn = func(context.Context, database.NewSubscription) (int64, error) {
			subCalls++
			return 100, nil
		}

		msg, err := svc.AutoDownload(
			context.Background(),
			1001,
			"admin",
			telegrambot.MediaCandidate{Title: "Chernobyl", Type: "电视剧", TMDBID: 87108, Season: 1},
			[]telegrambot.TorrentCandidate{
				{Title: "Chernobyl.S01E02.1080p.BluRay", Seeders: 50},
				{Title: "Chernobyl.S01E03.1080p.BluRay", Seeders: 45},
			},
			"",
		)
		if err != nil {
			t.Fatalf("AutoDownload error: %v", err)
		}
		if len(downloaded) != 2 || subCalls != 0 {
			t.Fatalf("downloaded=%v subCalls=%d, want 2 downloads and 0 subscriptions (msg=%q)", downloaded, subCalls, msg)
		}
	})
}

func TestTelegramAutoDownloadMovieRetryAndFallbackSubscription(t *testing.T) {
	t.Parallel()

	t.Run("retries next highest-seeder torrent when top torrent fails", func(t *testing.T) {
		var tried []string
		svc := newTelegramMediaServices(nil, nil, nil, nil, nil, nil, "admin")
		svc.downloadOneFn = func(_ context.Context, _ int64, _ string, _ telegrambot.MediaCandidate, torrent telegrambot.TorrentCandidate, _ string) (string, error) {
			tried = append(tried, torrent.Title)
			if torrent.Title == "Dune.Part.Two.Broken" {
				return "", errors.New("tracker timeout")
			}
			return "已提交下载：" + torrent.Title, nil
		}

		msg, err := svc.AutoDownload(
			context.Background(),
			1001,
			"admin",
			telegrambot.MediaCandidate{Title: "沙丘2", Type: "电影", TMDBID: 693134},
			[]telegrambot.TorrentCandidate{
				{Title: "Dune.Part.Two.Good", Seeders: 80},
				{Title: "Dune.Part.Two.Broken", Seeders: 200},
			},
			"",
		)
		if err != nil {
			t.Fatalf("AutoDownload error: %v", err)
		}
		if !reflect.DeepEqual(tried, []string{"Dune.Part.Two.Broken", "Dune.Part.Two.Good"}) || !strings.Contains(msg, "Dune.Part.Two.Good") {
			t.Fatalf("unexpected retry sequence tried=%v msg=%q", tried, msg)
		}
	})

	t.Run("creates fallback movie subscription when all movie downloads fail", func(t *testing.T) {
		var created []database.NewSubscription
		svc := newTelegramMediaServices(nil, nil, nil, nil, nil, nil, "admin")
		svc.downloadOneFn = func(context.Context, int64, string, telegrambot.MediaCandidate, telegrambot.TorrentCandidate, string) (string, error) {
			return "", errors.New("downloader offline")
		}
		svc.createSubFn = func(_ context.Context, sub database.NewSubscription) (int64, error) {
			created = append(created, sub)
			return 77, nil
		}

		msg, err := svc.AutoDownload(
			context.Background(),
			1001,
			"admin",
			telegrambot.MediaCandidate{Title: "沙丘2", Type: "电影", TMDBID: 693134},
			[]telegrambot.TorrentCandidate{{Title: "Dune.Part.Two.2160p", Seeders: 50}},
			"",
		)
		if err != nil {
			t.Fatalf("expected fallback subscription recovery, got err: %v", err)
		}
		if len(created) != 1 || !strings.Contains(msg, "#77") {
			t.Fatalf("expected 1 movie subscription (#77), got created=%#v msg=%q", created, msg)
		}
	})
}
