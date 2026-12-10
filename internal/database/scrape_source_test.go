package database

import (
	"errors"
	"reflect"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/scrapeflow"
)

func TestDecodePlannedScrapeEpisodes(t *testing.T) {
	t.Parallel()

	got, err := decodePlannedScrapeEpisodes([]byte(`[{"season":1,"episode":3},{"season":1,"episode":1},{"season":1,"episode":2},{"season":1,"episode":1}]`))
	if err != nil {
		t.Fatalf("decodePlannedScrapeEpisodes() err = %v", err)
	}
	want := []scrapeflow.Episode{
		{Season: 1, Episode: 1},
		{Season: 1, Episode: 2},
		{Season: 1, Episode: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decodePlannedScrapeEpisodes() = %#v, want %#v", got, want)
	}

	if got, err := decodePlannedScrapeEpisodes([]byte(`null`)); err != nil || len(got) != 0 {
		t.Fatalf("null coverage = %#v, %v", got, err)
	}
	if _, err := decodePlannedScrapeEpisodes([]byte(`[{"season":1,"episode":0}]`)); !errors.Is(err, scrapeflow.ErrPersistence) {
		t.Fatalf("invalid episode err = %v, want ErrPersistence", err)
	}
}
