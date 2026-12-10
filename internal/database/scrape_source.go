package database

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/scrapeflow"
)

const maxScrapeSourceEpisodes = 10_000

// LoadScrapeSource reads only the persisted identity needed to derive an NFO
// plan. Database structs and query errors never cross the scrapeflow boundary.
func (s *Store) LoadScrapeSource(ctx context.Context, intentID uuid.UUID) (scrapeflow.Source, error) {
	if ctx == nil || intentID == uuid.Nil || s == nil || s.db == nil || s.db.Pool == nil {
		return scrapeflow.Source{}, scrapeflow.ErrPersistence
	}
	if err := ctx.Err(); err != nil {
		return scrapeflow.Source{}, err
	}

	var source scrapeflow.Source
	var subscriptionID *int64
	if err := s.db.Pool.QueryRow(ctx, `
		SELECT di.username, di.subscription_id,
			COALESCE(s.media_type, ''), COALESCE(s.media_source, ''),
			COALESCE(s.media_id, ''), COALESCE(s.season, 0)
		FROM download_intents AS di
		LEFT JOIN subscriptions AS s ON s.id=di.subscription_id
		WHERE di.id=$1`, intentID).Scan(
		&source.Username, &subscriptionID, &source.MediaType,
		&source.MediaSource, &source.MediaID, &source.Season,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return scrapeflow.Source{}, scrapeflow.ErrPersistence
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return scrapeflow.Source{}, ctxErr
		}
		return scrapeflow.Source{}, scrapeflow.ErrPersistence
	}
	if subscriptionID == nil || *subscriptionID < 1 {
		source.Username = strings.TrimSpace(source.Username)
		if source.Username == "" {
			return scrapeflow.Source{}, scrapeflow.ErrPersistence
		}
		return source, nil
	}
	source.SubscriptionID = *subscriptionID

	rows, err := s.db.Pool.Query(ctx, `
		SELECT season, episode
		FROM subscription_episodes
		WHERE subscription_id=$1 AND download_intent_id=$2
		ORDER BY season, episode
		LIMIT $3`, source.SubscriptionID, intentID, maxScrapeSourceEpisodes+1)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return scrapeflow.Source{}, ctxErr
		}
		return scrapeflow.Source{}, scrapeflow.ErrPersistence
	}
	defer rows.Close()
	for rows.Next() {
		var episode scrapeflow.Episode
		if err := rows.Scan(&episode.Season, &episode.Episode); err != nil {
			return scrapeflow.Source{}, scrapeflow.ErrPersistence
		}
		if episode.Season < 0 || episode.Season > 999 || episode.Episode < 1 || episode.Episode > 5000 {
			return scrapeflow.Source{}, scrapeflow.ErrPersistence
		}
		source.Episodes = append(source.Episodes, episode)
		if len(source.Episodes) > maxScrapeSourceEpisodes {
			return scrapeflow.Source{}, scrapeflow.ErrPersistence
		}
	}
	if err := rows.Err(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return scrapeflow.Source{}, ctxErr
		}
		return scrapeflow.Source{}, scrapeflow.ErrPersistence
	}
	if len(source.Episodes) == 0 {
		planned, err := s.loadPlannedScrapeEpisodes(ctx, intentID)
		if err != nil {
			return scrapeflow.Source{}, err
		}
		source.Episodes = planned
	}
	source.Username = strings.TrimSpace(source.Username)
	if source.Username == "" {
		return scrapeflow.Source{}, scrapeflow.ErrPersistence
	}
	return source, nil
}

// loadPlannedScrapeEpisodes falls back to download_intent_plans.tv_coverage when
// subscription_episodes has no rows bound to intentID (for example, best_version
// washing or recovered TV intents that do not overwrite subscription_episodes).
func (s *Store) loadPlannedScrapeEpisodes(ctx context.Context, intentID uuid.UUID) ([]scrapeflow.Episode, error) {
	var raw []byte
	err := s.db.Pool.QueryRow(ctx, `
		SELECT tv_coverage
		FROM download_intent_plans
		WHERE intent_id=$1`, intentID).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, scrapeflow.ErrPersistence
	}
	return decodePlannedScrapeEpisodes(raw)
}

func decodePlannedScrapeEpisodes(raw []byte) ([]scrapeflow.Episode, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return nil, nil
	}
	var items []struct {
		Season  int `json:"season"`
		Episode int `json:"episode"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, scrapeflow.ErrPersistence
	}
	seen := make(map[scrapeflow.Episode]struct{}, len(items))
	result := make([]scrapeflow.Episode, 0, len(items))
	for _, item := range items {
		if item.Season < 0 || item.Season > 999 || item.Episode < 1 || item.Episode > 5000 {
			return nil, scrapeflow.ErrPersistence
		}
		ep := scrapeflow.Episode{Season: item.Season, Episode: item.Episode}
		if _, dup := seen[ep]; dup {
			continue
		}
		seen[ep] = struct{}{}
		result = append(result, ep)
		if len(result) > maxScrapeSourceEpisodes {
			return nil, scrapeflow.ErrPersistence
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Season != result[j].Season {
			return result[i].Season < result[j].Season
		}
		return result[i].Episode < result[j].Episode
	})
	return result, nil
}

var _ scrapeflow.SourceStore = (*Store)(nil)
