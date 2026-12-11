package subscription

import (
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

func TestMatchRecognizedMediaIdentityRejectsMovieTVCollision(t *testing.T) {
	t.Parallel()

	// Same TMDB numeric ID 100, but resource was recognized as movie:100 while subscription is TV.
	matched, conflict := matchRecognizedMediaIdentity(
		"themoviedb",
		"100",
		media.TypeTV,
		indexer.Resource{
			RecognizedMediaSource: "themoviedb",
			RecognizedMediaID:     "movie:100",
			RecognizedTMDBID:      "movie:100",
		},
	)
	if matched || !conflict {
		t.Fatalf("movie:100 vs tv query = (matched=%v, conflict=%v), want (false, true)", matched, conflict)
	}

	// Same TMDB ID and same media type -> matches cleanly.
	matched, conflict = matchRecognizedMediaIdentity(
		"themoviedb",
		"100",
		media.TypeTV,
		indexer.Resource{
			RecognizedMediaSource: "themoviedb",
			RecognizedMediaID:     "tv:100",
			RecognizedTMDBID:      "tv:100",
		},
	)
	if !matched || conflict {
		t.Fatalf("tv:100 vs tv query = (matched=%v, conflict=%v), want (true, false)", matched, conflict)
	}
}
