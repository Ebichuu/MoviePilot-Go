package workflow

import (
	"context"
	"testing"
)

func TestFilterTorrentsSizeUnitsMatchV2MBDefault(t *testing.T) {
	t.Parallel()

	const mb = 1024.0 * 1024.0
	torrents := []any{
		map[string]any{"title": "Tiny.100MB.mkv", "size": 100 * mb},
		map[string]any{"title": "Mid.1024MB.mkv", "size": 1024 * mb},
		map[string]any{"title": "Large.5GB.mkv", "size": 5 * 1024 * mb},
	}

	cases := []struct {
		name       string
		sizeSpec   string
		wantTitles []string
	}{
		{name: "unitless range defaults to MB", sizeSpec: "500-2000", wantTitles: []string{"Mid.1024MB.mkv"}},
		{name: "unitless greater-than defaults to MB", sizeSpec: ">1024", wantTitles: []string{"Mid.1024MB.mkv", "Large.5GB.mkv"}},
		{name: "unitless less-than defaults to MB", sizeSpec: "<1024", wantTitles: []string{"Tiny.100MB.mkv", "Mid.1024MB.mkv"}},
		{name: "explicit GB range still works", sizeSpec: "2GB-10GB", wantTitles: []string{"Large.5GB.mkv"}},
		{name: "mixed MB and GB units", sizeSpec: "500MB-2GB", wantTitles: []string{"Mid.1024MB.mkv"}},
		{name: "single bare number is unknown and keeps all torrents", sizeSpec: "5000", wantTitles: []string{"Tiny.100MB.mkv", "Mid.1024MB.mkv", "Large.5GB.mkv"}},
	}

	reg := NewRegistry(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actx := NewActionContext()
			actx.Torrents = append([]any(nil), torrents...)
			res := reg.ExecuteAction(context.Background(), 1, Action{
				ID:   "filter",
				Type: "FilterTorrentsAction",
				Data: map[string]any{"size": tc.sizeSpec},
			}, actx)
			if !res.Success {
				t.Fatalf("FilterTorrentsAction failed: %s", res.Message)
			}
			if len(res.Context.Torrents) != len(tc.wantTitles) {
				t.Fatalf("size=%q: got %d torrents (%v), want %v", tc.sizeSpec, len(res.Context.Torrents), res.Context.Torrents, tc.wantTitles)
			}
			for i, want := range tc.wantTitles {
				m, _ := res.Context.Torrents[i].(map[string]any)
				if got := m["title"]; got != want {
					t.Fatalf("size=%q: torrent[%d]=%v, want %q", tc.sizeSpec, i, got, want)
				}
			}
		})
	}
}
