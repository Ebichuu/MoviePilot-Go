package subscriptionflow

import (
	"context"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

// MediaSupplementer adds bounded TMDB facts without replacing the primary media identity.
type MediaSupplementer interface {
	Supplement(context.Context, metadata.TMDBSupplementInput) (metadata.Media, bool, error)
}

// SetMediaSupplementer attaches the optional TMDB auxiliary resolver used by subscription facts.
func (h *Handler) SetMediaSupplementer(supplementer MediaSupplementer) {
	if h != nil {
		h.mediaSupplementer = supplementer
	}
}

// subscriptionMediaFacts reads the primary provider first, then fills missing TMDB facts.
// A supplement failure returns the successful primary detail together with the error so each
// consumer can preserve its existing context-cancellation and fail-open behavior.
func (h *Handler) subscriptionMediaFacts(
	ctx context.Context,
	target persistedSubscription,
) (metadata.Media, bool, error) {
	return h.subscriptionMediaFactsRead(ctx, target, false)
}

type freshMediaDetailResolver interface {
	DetailFresh(context.Context, string, string) (metadata.Media, error)
}

func (h *Handler) subscriptionMediaFactsRead(
	ctx context.Context,
	target persistedSubscription,
	fresh bool,
) (metadata.Media, bool, error) {
	if h == nil || h.mediaDetails == nil || ctx == nil ||
		strings.TrimSpace(target.MediaSource) == "" || strings.TrimSpace(target.MediaID) == "" {
		return metadata.Media{}, false, nil
	}
	detailID := subscriptionMetadataDetailID(target.MediaSource, target.MediaID, target.MediaType)
	var primary metadata.Media
	var err error
	if reader, ok := h.mediaDetails.(freshMediaDetailResolver); fresh && ok {
		primary, err = reader.DetailFresh(ctx, target.MediaSource, detailID)
	} else {
		primary, err = h.mediaDetails.Detail(ctx, target.MediaSource, detailID)
	}
	if err != nil {
		return metadata.Media{}, false, err
	}
	if h.mediaSupplementer == nil {
		return primary, true, nil
	}

	supplemented, found, err := h.mediaSupplementer.Supplement(ctx, metadata.TMDBSupplementInput{
		Media: primary, Season: target.Season,
		SeasonYear: subscriptionSeasonYear(primary, target.Season, target.Year),
	})
	if err != nil || !found {
		return primary, true, err
	}
	// V2 _merge_tmdb_auxiliary never merges seasons, including an empty primary.
	supplemented.EpisodeCount = primary.EpisodeCount
	supplemented.SeasonInfo = append([]metadata.SeasonInfo(nil), primary.SeasonInfo...)
	return supplemented, true, nil
}

func subscriptionSeasonYear(primary metadata.Media, season *int, fallback string) int {
	if season != nil {
		for _, item := range primary.SeasonInfo {
			if item.SeasonNumber != *season || len(item.AirDate) < 4 {
				continue
			}
			if year := parseMetadataYear(item.AirDate[:4]); year > 0 {
				return year
			}
		}
	}
	if primary.Year > 0 {
		return primary.Year
	}
	return parseMetadataYear(fallback)
}

// enrichQueryWithMediaAliases 补齐中英文原名与别名，并产出用于回退搜索的关键词（去年代中文名、原名），
// 解决中文 PT 站种子主标题为英文原名、中文名在副标题导致精确搜索零命中的问题。
func (h *Handler) enrichQueryWithMediaAliases(
	ctx context.Context,
	target persistedSubscription,
	query *subscription.Query,
	primaryKeyword string,
) ([]string, bool) {
	if query == nil {
		return nil, false
	}
	beforeAliases := len(query.Aliases)
	seenAlias := make(map[string]struct{}, len(query.Aliases)+4)
	addAlias := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || len(trimmed) > 200 || len(query.Aliases) >= 32 {
			return
		}
		key := strings.ToLower(trimmed)
		if key == strings.ToLower(strings.TrimSpace(query.Title)) {
			return
		}
		if _, exists := seenAlias[key]; exists {
			return
		}
		seenAlias[key] = struct{}{}
		query.Aliases = append(query.Aliases, trimmed)
	}
	for _, a := range query.Aliases {
		seenAlias[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
	}

	seenKW := map[string]struct{}{
		strings.ToLower(strings.TrimSpace(primaryKeyword)): {},
	}
	var fallbacks []string
	addFallback := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, exists := seenKW[key]; exists {
			return
		}
		seenKW[key] = struct{}{}
		fallbacks = append(fallbacks, trimmed)
	}

	detail, ok, _ := h.subscriptionMediaFacts(ctx, target)
	if !ok {
		return nil, false
	}
	addAlias(detail.Title)
	addAlias(detail.OriginalTitle)
	for _, alias := range detail.Aliases {
		addAlias(alias)
	}
	enriched := len(query.Aliases) > beforeAliases
	if configText(target.Config, "keyword") == "" && enriched {
		addFallback(target.Name)
		addFallback(detail.OriginalTitle)
	}
	return fallbacks, enriched
}
