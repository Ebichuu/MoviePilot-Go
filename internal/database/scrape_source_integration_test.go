//go:build integration

package database

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/scrapeflow"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

func TestLoadScrapeSourcePostgres(t *testing.T) {
	store := newSiteStatisticsIntegrationStore(t)

	t.Run("movie identity", func(t *testing.T) {
		username := "scrape-source-movie-" + uuid.NewString()
		insertSubscriptionIntegrationUsers(t, store, username)
		subscriptionID, err := store.CreateSubscription(t.Context(), NewSubscription{
			Username: username, Name: "Movie", MediaType: "电影", Year: "2026",
			MediaSource: "tmdb", MediaID: "42", State: subscription.PendingSearch,
		})
		if err != nil {
			t.Fatal(err)
		}
		intentID := insertScrapeSourceIntent(t, store, username, subscriptionID)
		source, err := store.LoadScrapeSource(t.Context(), intentID)
		if err != nil {
			t.Fatal(err)
		}
		want := scrapeflow.Source{
			Username: username, SubscriptionID: subscriptionID, MediaType: "电影",
			MediaSource: "tmdb", MediaID: "42",
		}
		if !reflect.DeepEqual(source, want) {
			t.Fatalf("LoadScrapeSource() = %#v, want %#v", source, want)
		}
	})

	t.Run("TV episodes belong to current intent only", func(t *testing.T) {
		username := "scrape-source-tv-" + uuid.NewString()
		insertSubscriptionIntegrationUsers(t, store, username)
		season := 2
		subscriptionID, err := store.CreateSubscription(t.Context(), NewSubscription{
			Username: username, Name: "Show", MediaType: "电视剧", Year: "2026", Season: &season,
			MediaSource: "themoviedb", MediaID: "1399", State: subscription.PendingSearch,
		})
		if err != nil {
			t.Fatal(err)
		}
		intentID := insertScrapeSourceIntent(t, store, username, subscriptionID)
		otherIntentID := insertScrapeSourceIntent(t, store, username, subscriptionID)
		if _, err := store.db.Pool.Exec(t.Context(), `
			INSERT INTO subscription_episodes (
				subscription_id, season, episode, state, download_intent_id
			) VALUES
				($1,2,3,'pending_organization',$2),
				($1,2,1,'pending_organization',$2),
				($1,2,2,'pending_organization',$3),
				($1,2,4,'missing',NULL)`, subscriptionID, intentID, otherIntentID); err != nil {
			t.Fatal(err)
		}

		source, err := store.LoadScrapeSource(t.Context(), intentID)
		if err != nil {
			t.Fatal(err)
		}
		wantEpisodes := []scrapeflow.Episode{{Season: 2, Episode: 1}, {Season: 2, Episode: 3}}
		if source.Username != username || source.SubscriptionID != subscriptionID ||
			source.MediaType != "电视剧" || source.MediaSource != "themoviedb" ||
			source.MediaID != "1399" || source.Season != 2 ||
			!reflect.DeepEqual(source.Episodes, wantEpisodes) {
			t.Fatalf("LoadScrapeSource() = %#v, want episodes %#v", source, wantEpisodes)
		}
	})

	t.Run("TV season-pack or washing falls back to download_intent_plans.tv_coverage", func(t *testing.T) {
		username := "scrape-source-pack-" + uuid.NewString()
		insertSubscriptionIntegrationUsers(t, store, username)
		season := 1
		subscriptionID, err := store.CreateSubscription(t.Context(), NewSubscription{
			Username: username, Name: "SeasonPackShow", MediaType: "电视剧", Year: "2026", Season: &season,
			MediaSource: "tmdb", MediaID: "19885", State: subscription.PendingSearch,
		})
		if err != nil {
			t.Fatal(err)
		}
		intentID := insertScrapeSourceIntent(t, store, username, subscriptionID)
		// Existing subscription_episodes have no rows bound to intentID (e.g. best_version=1 washing or recovered season pack).
		if _, err := store.db.Pool.Exec(t.Context(), `
			INSERT INTO subscription_episodes (
				subscription_id, season, episode, state, download_intent_id
			) VALUES
				($1,1,1,'indexed',NULL),
				($1,1,2,'indexed',NULL)`, subscriptionID); err != nil {
			t.Fatal(err)
		}
		insertScrapeSourcePlanCoverage(t, store, intentID, `[{"season":1,"episode":3},{"season":1,"episode":1},{"season":1,"episode":2},{"season":1,"episode":1}]`)

		source, err := store.LoadScrapeSource(t.Context(), intentID)
		if err != nil {
			t.Fatal(err)
		}
		wantEpisodes := []scrapeflow.Episode{{Season: 1, Episode: 1}, {Season: 1, Episode: 2}, {Season: 1, Episode: 3}}
		if source.Username != username || source.SubscriptionID != subscriptionID ||
			source.MediaType != "电视剧" || source.MediaSource != "tmdb" ||
			source.MediaID != "19885" || source.Season != 1 ||
			!reflect.DeepEqual(source.Episodes, wantEpisodes) {
			t.Fatalf("LoadScrapeSource() = %#v, want fallback episodes %#v", source, wantEpisodes)
		}
	})

	t.Run("TV bound subscription_episodes take precedence over download_intent_plans.tv_coverage", func(t *testing.T) {
		username := "scrape-source-precedence-" + uuid.NewString()
		insertSubscriptionIntegrationUsers(t, store, username)
		season := 1
		subscriptionID, err := store.CreateSubscription(t.Context(), NewSubscription{
			Username: username, Name: "PrecedenceShow", MediaType: "电视剧", Year: "2026", Season: &season,
			MediaSource: "tmdb", MediaID: "19886", State: subscription.PendingSearch,
		})
		if err != nil {
			t.Fatal(err)
		}
		intentID := insertScrapeSourceIntent(t, store, username, subscriptionID)
		if _, err := store.db.Pool.Exec(t.Context(), `
			INSERT INTO subscription_episodes (
				subscription_id, season, episode, state, download_intent_id
			) VALUES ($1,1,2,'pending_organization',$2)`, subscriptionID, intentID); err != nil {
			t.Fatal(err)
		}
		insertScrapeSourcePlanCoverage(t, store, intentID, `[{"season":1,"episode":1},{"season":1,"episode":2},{"season":1,"episode":3}]`)

		source, err := store.LoadScrapeSource(t.Context(), intentID)
		if err != nil {
			t.Fatal(err)
		}
		wantEpisodes := []scrapeflow.Episode{{Season: 1, Episode: 2}}
		if !reflect.DeepEqual(source.Episodes, wantEpisodes) {
			t.Fatalf("LoadScrapeSource() episodes = %#v, want bound episodes %#v", source.Episodes, wantEpisodes)
		}
	})

	t.Run("standalone intent", func(t *testing.T) {
		username := "scrape-source-standalone-" + uuid.NewString()
		insertSubscriptionIntegrationUsers(t, store, username)
		intentID := insertScrapeSourceIntent(t, store, username, 0)
		source, err := store.LoadScrapeSource(t.Context(), intentID)
		if err != nil {
			t.Fatal(err)
		}
		if source.Username != username || source.SubscriptionID != 0 || source.MediaType != "" ||
			source.MediaSource != "" || source.MediaID != "" || source.Season != 0 || len(source.Episodes) != 0 {
			t.Fatalf("standalone source = %#v", source)
		}
	})
}

func TestLoadScrapeSourcePostgresSanitizesFailures(t *testing.T) {
	store := newSiteStatisticsIntegrationStore(t)
	if _, err := store.LoadScrapeSource(t.Context(), uuid.New()); !errors.Is(err, scrapeflow.ErrPersistence) {
		t.Fatalf("missing intent error = %v, want %v", err, scrapeflow.ErrPersistence)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.LoadScrapeSource(cancelled, uuid.New()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled error = %v, want context.Canceled", err)
	}
}

func insertScrapeSourceIntent(t *testing.T, store *Store, username string, subscriptionID int64) uuid.UUID {
	t.Helper()
	intentID := uuid.New()
	var linkedSubscription any
	if subscriptionID > 0 {
		linkedSubscription = subscriptionID
	}
	if _, err := store.db.Pool.Exec(t.Context(), `
		INSERT INTO download_intents (
			id, username, subscription_id, candidate_key, label, state
		) VALUES ($1,$2,$3,$4,$5,'completed')`, intentID, username, linkedSubscription,
		"sha256"+uuid.NewString()+uuid.NewString(), "mp-"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	return intentID
}

func insertScrapeSourcePlanCoverage(t *testing.T, store *Store, intentID uuid.UUID, coverageJSON string) {
	t.Helper()
	var siteID int64
	if err := store.db.Pool.QueryRow(t.Context(), `
		INSERT INTO sites (name, url, adapter)
		VALUES ($1, $2, 'generic')
		RETURNING id`, "scrape-source-site-"+uuid.NewString(), "https://tracker.example.test").Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Pool.Exec(t.Context(), `
		INSERT INTO download_intent_plans (
			intent_id, site_id, downloader_id, resolver_kind, resolver_version,
			resource_id, tv_coverage, tv_full_coverage
		) VALUES ($1,$2,$3,'fixture',1,'pack-1',$4::jsonb,TRUE)`,
		intentID, siteID, uuid.NewString(), coverageJSON); err != nil {
		t.Fatal(err)
	}
}
