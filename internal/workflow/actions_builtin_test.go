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

func TestFilterTorrentsIncludeExcludeLabelsAndVolumeFactor(t *testing.T) {
	t.Parallel()

	torrents := []any{
		map[string]any{
			"id":            "t_label_str_slice",
			"title":         "Movie.2024.1080p",
			"description":   "普通",
			"labels":        []string{"官方", "中字"},
			"volume_factor": "普通",
		},
		map[string]any{
			"id":            "t_label_any_slice",
			"title":         "Movie.2024.1080p",
			"description":   "普通",
			"labels":        []any{"禁转", "中字"},
			"volume_factor": "普通",
		},
		map[string]any{
			"id":            "t_free_explicit",
			"title":         "Movie.2024.1080p",
			"description":   "普通",
			"labels":        []string{},
			"volume_factor": "免费",
		},
		map[string]any{
			"id": "t_free_derived_nested",
			"torrent_info": map[string]any{
				"title":                "Movie.2024.1080p",
				"description":          "普通",
				"labels":               []any{"国语"},
				"uploadvolumefactor":   2.0,
				"downloadvolumefactor": 0.0,
			},
		},
		map[string]any{
			"id":            "t_plain",
			"title":         "Movie.2024.1080p",
			"description":   "普通",
			"labels":        []string{},
			"volume_factor": "普通",
		},
	}

	cases := []struct {
		name    string
		data    map[string]any
		wantIDs []string
	}{
		{
			name:    "include matches []string labels and volume_factor",
			data:    map[string]any{"include": "官方|免费"},
			wantIDs: []string{"t_label_str_slice", "t_free_explicit", "t_free_derived_nested"},
		},
		{
			name:    "include matches []any labels",
			data:    map[string]any{"include": "禁转|国语"},
			wantIDs: []string{"t_label_any_slice", "t_free_derived_nested"},
		},
		{
			name:    "exclude filters by []any labels and volume_factor",
			data:    map[string]any{"exclude": "禁转|2X免费"},
			wantIDs: []string{"t_label_str_slice", "t_free_explicit", "t_plain"},
		},
	}

	reg := NewRegistry(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actx := NewActionContext()
			actx.Torrents = append([]any(nil), torrents...)
			res := reg.ExecuteAction(context.Background(), 1, Action{
				ID:   "filter",
				Type: "FilterTorrentsAction",
				Data: tc.data,
			}, actx)
			if !res.Success {
				t.Fatalf("FilterTorrentsAction failed: %s", res.Message)
			}
			gotIDs := make([]string, 0, len(res.Context.Torrents))
			for _, item := range res.Context.Torrents {
				m, _ := item.(map[string]any)
				id, _ := m["id"].(string)
				gotIDs = append(gotIDs, id)
			}
			if len(gotIDs) != len(tc.wantIDs) {
				t.Fatalf("data=%v: got %v, want %v", tc.data, gotIDs, tc.wantIDs)
			}
			for i, want := range tc.wantIDs {
				if gotIDs[i] != want {
					t.Fatalf("data=%v: torrent[%d]=%q, want %q (all=%v)", tc.data, i, gotIDs[i], want, gotIDs)
				}
			}
		})
	}
}

func TestFilterTorrentsQualityResolutionEffectTitleOnlyNotDescription(t *testing.T) {
	t.Parallel()

	torrents := []any{
		map[string]any{
			"id":          "t_title_match",
			"title":       "Movie.2024.2160p.BluRay.HDR10.x265",
			"description": "普通版",
		},
		map[string]any{
			"id":          "t_desc_only",
			"title":       "Movie.2024.1080p.HDTV.SDR.x264",
			"description": "2160p BluRay HDR10 DoVi source",
		},
		map[string]any{
			"id":              "t_explicit_fields",
			"title":           "Movie.2024.x264",
			"description":     "无特效",
			"resource_type":   "BluRay",
			"resource_pix":    "2160p",
			"resource_effect": "HDR",
		},
	}

	cases := []struct {
		name    string
		data    map[string]any
		wantIDs []string
	}{
		{
			name:    "quality matches title only and ignores description",
			data:    map[string]any{"quality": "WEB-DL|BluRay"},
			wantIDs: []string{"t_title_match"},
		},
		{
			name:    "quality exact explicit field match still works",
			data:    map[string]any{"quality": "BluRay"},
			wantIDs: []string{"t_title_match", "t_explicit_fields"},
		},
		{
			name:    "resolution matches title only and ignores description",
			data:    map[string]any{"resolution": "2160p|4K"},
			wantIDs: []string{"t_title_match"},
		},
		{
			name:    "resolution exact explicit field match still works",
			data:    map[string]any{"resolution": "2160p"},
			wantIDs: []string{"t_title_match", "t_explicit_fields"},
		},
		{
			name:    "effect matches title only and ignores description",
			data:    map[string]any{"effect": "HDR|DoVi"},
			wantIDs: []string{"t_title_match"},
		},
		{
			name:    "effect exact explicit field match still works",
			data:    map[string]any{"effect": "HDR"},
			wantIDs: []string{"t_title_match", "t_explicit_fields"},
		},
	}

	reg := NewRegistry(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actx := NewActionContext()
			actx.Torrents = append([]any(nil), torrents...)
			res := reg.ExecuteAction(context.Background(), 1, Action{
				ID:   "filter",
				Type: "FilterTorrentsAction",
				Data: tc.data,
			}, actx)
			if !res.Success {
				t.Fatalf("FilterTorrentsAction failed: %s", res.Message)
			}
			gotIDs := make([]string, 0, len(res.Context.Torrents))
			for _, item := range res.Context.Torrents {
				m, _ := item.(map[string]any)
				id, _ := m["id"].(string)
				gotIDs = append(gotIDs, id)
			}
			if len(gotIDs) != len(tc.wantIDs) {
				t.Fatalf("data=%v: got %v, want %v", tc.data, gotIDs, tc.wantIDs)
			}
			for i, want := range tc.wantIDs {
				if gotIDs[i] != want {
					t.Fatalf("data=%v: torrent[%d]=%q, want %q (all=%v)", tc.data, i, gotIDs[i], want, gotIDs)
				}
			}
		})
	}
}
