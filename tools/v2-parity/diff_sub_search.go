package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/indexer"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

// DomainDiffStats summarizes live V2-vs-Go differential results for one domain.
type DomainDiffStats struct {
	Domain string `json:"domain"`
	Total  int    `json:"total"`
	Passed int    `json:"passed"`
	Failed int    `json:"failed"`
}

// SubSearchDiffFixtures is the exact JSON payload fed to BOTH probe_sub_search.py and Go.
type SubSearchDiffFixtures struct {
	SeasonEpisodeCases []DiffSeasonEpisodeCase `json:"season_episode_cases"`
	MatchTorrentCases  []DiffMatchTorrentCase  `json:"match_torrent_cases"`
	FilterGroupCases   []DiffFilterGroupCase   `json:"filter_group_cases"`
	BestVersionCases   []DiffBestVersionCase   `json:"best_version_cases"`
	TVBestVersionCases []DiffTVBestVersionCase `json:"tv_best_version_cases"`
	PromoCases         []DiffPromoCase         `json:"promo_cases"`
	SortCases          []DiffSortCase          `json:"sort_cases"`
}

type DiffSeasonEpisodeCase struct {
	ID             string        `json:"id"`
	MediaTitle     string        `json:"media_title"`
	Title          string        `json:"title"`
	Description    string        `json:"description,omitempty"`
	SeasonEpisodes map[int][]int `json:"season_episodes"`
}

type DiffMatchTorrentCase struct {
	ID                 string            `json:"id"`
	MediaType          string            `json:"media_type"`
	MediaTitle         string            `json:"media_title"`
	OriginalTitle      string            `json:"original_title,omitempty"`
	Aliases            []string          `json:"aliases,omitempty"`
	Year               string            `json:"year,omitempty"`
	SeasonYears        map[string]string `json:"season_years,omitempty"`
	TorrentTitle       string            `json:"torrent_title"`
	TorrentDescription string            `json:"torrent_description,omitempty"`
	TorrentCategory    string            `json:"torrent_category,omitempty"`
}

type DiffBoolResult struct {
	Matched bool `json:"matched"`
}

type DiffRuleGroup struct {
	Name       string `json:"name"`
	RuleString string `json:"rule_string"`
	MediaType  string `json:"media_type,omitempty"`
	Category   string `json:"category,omitempty"`
}

type DiffCustomRule struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Include     string `json:"include,omitempty"`
	Exclude     string `json:"exclude,omitempty"`
	SizeRange   string `json:"size_range,omitempty"`
	Seeders     string `json:"seeders,omitempty"`
	PublishTime string `json:"publish_time,omitempty"`
}

type DiffSubTorrent struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	Description          string   `json:"description,omitempty"`
	Labels               []string `json:"labels,omitempty"`
	Size                 float64  `json:"size,omitempty"`
	Seeders              int      `json:"seeders,omitempty"`
	PriOrder             int      `json:"pri_order,omitempty"`
	SiteName             string   `json:"site_name,omitempty"`
	SiteOrder            int      `json:"site_order,omitempty"`
	UploadVolumeFactor   *float64 `json:"uploadvolumefactor,omitempty"`
	DownloadVolumeFactor *float64 `json:"downloadvolumefactor,omitempty"`
	HitAndRun            bool     `json:"hit_and_run,omitempty"`
	PublishedMinutesAgo  *int     `json:"published_minutes_ago,omitempty"`
	Category             string   `json:"category,omitempty"`
	MediaTitle           string   `json:"media_title,omitempty"`
	MediaType            string   `json:"media_type,omitempty"`
}

type DiffFilterGroupCase struct {
	ID               string           `json:"id"`
	Domain           string           `json:"domain"` // "diff_subscription" or "diff_search"
	RequestedGroups  []string         `json:"requested_groups"`
	Groups           []DiffRuleGroup  `json:"groups"`
	CustomRules      []DiffCustomRule `json:"custom_rules,omitempty"`
	MediaType        string           `json:"media_type,omitempty"`
	Category         string           `json:"category,omitempty"`
	OriginalLanguage string           `json:"original_language,omitempty"`
	Torrents         []DiffSubTorrent `json:"torrents"`
}

type DiffFilterGroupResult struct {
	KeptIDs   []string       `json:"kept_ids"`
	PriOrders map[string]int `json:"pri_orders"`
}

type DiffBestVersionCase struct {
	ID               string           `json:"id"`
	RuleString       string           `json:"rule_string"`
	UseDefaultRule   bool             `json:"use_default_rule,omitempty"`
	CustomRules      []DiffCustomRule `json:"custom_rules,omitempty"`
	CurrentPriority  *int             `json:"current_priority,omitempty"`
	MediaType        string           `json:"media_type,omitempty"`
	OriginalLanguage string           `json:"original_language,omitempty"`
	Torrent          DiffSubTorrent   `json:"torrent"`
}

type DiffBestVersionResult struct {
	Matched        bool `json:"matched"`
	PriOrder       int  `json:"pri_order"`
	Rank           int  `json:"rank"`
	UpgradeAllowed bool `json:"upgrade_allowed"`
	WillComplete   bool `json:"will_complete"`
}

type DiffTVBestVersionCase struct {
	ID                string      `json:"id"`
	Season            int         `json:"season"`
	StartEpisode      int         `json:"start_episode"`
	TotalEpisode      int         `json:"total_episode"`
	BestVersion       bool        `json:"best_version"`
	BestVersionFull   bool        `json:"best_version_full"`
	CurrentPriority   *int        `json:"current_priority,omitempty"`
	EpisodePriority   map[int]int `json:"episode_priority,omitempty"`
	Note              []int       `json:"note,omitempty"`
	CandidatePriority int         `json:"candidate_priority"`
	CandidateEpisodes []int       `json:"candidate_episodes,omitempty"`
}

type DiffTVBestVersionResult struct {
	CurrentPriority    int   `json:"current_priority"`
	Complete           bool  `json:"complete"`
	Allowed            bool  `json:"allowed"`
	InterestedEpisodes []int `json:"interested_episodes"`
	PreferFullPack     bool  `json:"prefer_full_pack"`
}

type DiffPromoCase struct {
	ID       string   `json:"id"`
	Upload   *float64 `json:"upload"`
	Download *float64 `json:"download"`
}

type DiffPromoResult struct {
	Label string `json:"label"`
}

type DiffSortCase struct {
	ID               string             `json:"id"`
	PriorityRules    []string           `json:"priority_rules,omitempty"`
	SiteUploads      map[string]float64 `json:"site_uploads,omitempty"`
	FilterRuleString string             `json:"filter_rule_string,omitempty"`
	Candidates       []DiffSubTorrent   `json:"candidates"`
}

type DiffSortResult struct {
	OrderedIDs []string `json:"ordered_ids"`
}

type SubSearchProbeOutput struct {
	OK                   bool                               `json:"ok"`
	Error                string                             `json:"error,omitempty"`
	Traceback            string                             `json:"traceback,omitempty"`
	V2Version            string                             `json:"v2_version,omitempty"`
	PythonVersion        string                             `json:"python_version,omitempty"`
	SeasonEpisodeResults map[string]DiffBoolResult          `json:"season_episode_results"`
	MatchTorrentResults  map[string]DiffBoolResult          `json:"match_torrent_results"`
	FilterGroupResults   map[string]DiffFilterGroupResult   `json:"filter_group_results"`
	BestVersionResults   map[string]DiffBestVersionResult   `json:"best_version_results"`
	TVBestVersionResults map[string]DiffTVBestVersionResult `json:"tv_best_version_results"`
	PromoResults         map[string]DiffPromoResult         `json:"promo_results"`
	SortResults          map[string]DiffSortResult          `json:"sort_results"`
}

func intPtr(v int) *int { return &v }

// defaultSubSearchDiffFixtures builds the shared Subscription + Search fixture
// suite executed against BOTH real Python V2 (probe_sub_search.py) and Go.
func defaultSubSearchDiffFixtures() SubSearchDiffFixtures {
	const mb = 1024 * 1024
	const gb = 1024 * mb

	return SubSearchDiffFixtures{
		SeasonEpisodeCases: []DiffSeasonEpisodeCase{
			{
				ID:             "single_ep_match",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01E03.1080p.WEB-DL.H264",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "multi_ep_range_overlap",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01E02-E05.1080p.WEB-DL.H264",
				SeasonEpisodes: map[int][]int{1: {4, 5, 6}},
			},
			{
				ID:             "whole_season_pack_with_missing",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01.1080p.BluRay.x264",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "whole_season_pack_empty_list",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01.Complete.2160p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {}},
			},
			{
				ID:             "mismatched_season",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S02E01.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "non_overlapping_episode",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01E07.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "default_season1_ep_match",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.EP03.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "default_season1_cn_ep_match",
				MediaTitle:     "三体",
				Title:          "三体.第03集.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "default_season1_mismatch_s2",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.EP03.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{2: {1, 2, 3}},
			},
			{
				ID:             "multi_season_pack_single_target",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01-S02.1080p.BluRay",
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
			{
				ID:             "multi_season_pack_both_targets",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S01-S02.1080p.BluRay",
				SeasonEpisodes: map[int][]int{1: {1, 2}, 2: {1, 2}},
			},
			{
				ID:             "season_zero_special_match",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S00E01.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{0: {1, 2}},
			},
			{
				ID:             "season_zero_special_mismatch",
				MediaTitle:     "Breaking Bad",
				Title:          "Breaking.Bad.S00E01.1080p.WEB-DL",
				SeasonEpisodes: map[int][]int{1: {1, 2}},
			},
		},
		MatchTorrentCases: []DiffMatchTorrentCase{
			{
				ID:           "movie_en_exact_year",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.2010.2160p.UHD.BluRay.x265",
			},
			{
				ID:            "movie_cn_title_orig_en",
				MediaType:     "电影",
				MediaTitle:    "盗梦空间",
				OriginalTitle: "Inception",
				Year:          "2010",
				TorrentTitle:  "Inception.2010.1080p.BluRay.x264",
			},
			{
				ID:            "movie_bilingual_cn_en",
				MediaType:     "电影",
				MediaTitle:    "流浪地球2",
				OriginalTitle: "The Wandering Earth II",
				Year:          "2023",
				TorrentTitle:  "流浪地球2.The.Wandering.Earth.II.2023.2160p.WEB-DL",
			},
			{
				ID:           "movie_alias_match",
				MediaType:    "电影",
				MediaTitle:   "蝙蝠侠：黑暗骑士",
				Aliases:      []string{"The Dark Knight", "黑暗骑士"},
				Year:         "2008",
				TorrentTitle: "The.Dark.Knight.2008.1080p.BluRay",
			},
			{
				ID:                 "movie_subtitle_description_match",
				MediaType:          "电影",
				MediaTitle:         "星际穿越",
				OriginalTitle:      "Interstellar",
				Year:               "2014",
				TorrentTitle:       "Space.Epic.2014.2160p.WEB-DL",
				TorrentDescription: "星际穿越 / 2014 科幻神作",
			},
			{
				ID:           "movie_wrong_year",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.2015.1080p.WEB-DL",
			},
			{
				ID:           "movie_year_plus_one",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.2011.1080p.BluRay",
			},
			{
				ID:           "movie_year_minus_one",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.2009.1080p.BluRay",
			},
			{
				ID:           "movie_missing_year_in_torrent",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.1080p.BluRay.x264",
			},
			{
				ID:           "movie_rejects_tv_torrent",
				MediaType:    "电影",
				MediaTitle:   "Inception",
				Year:         "2010",
				TorrentTitle: "Inception.2010.S01E01.1080p.WEB-DL",
			},
			{
				ID:              "movie_rejects_tv_site_category",
				MediaType:       "电影",
				MediaTitle:      "Inception",
				Year:            "2010",
				TorrentTitle:    "Inception.2010.1080p.WEB-DL",
				TorrentCategory: "电视剧",
			},
			{
				ID:           "tv_no_year_match",
				MediaType:    "电视剧",
				MediaTitle:   "Breaking Bad",
				Year:         "2008",
				SeasonYears:  map[string]string{"1": "2008"},
				TorrentTitle: "Breaking.Bad.S01E02.1080p.WEB-DL",
			},
			{
				ID:           "tv_cn_title_and_alias",
				MediaType:    "电视剧",
				MediaTitle:   "三体",
				Aliases:      []string{"Three-Body"},
				Year:         "2023",
				SeasonYears:  map[string]string{"1": "2023"},
				TorrentTitle: "Three-Body.S01E05.2160p.WEB-DL",
			},
			{
				ID:           "tv_unrelated_title_reject",
				MediaType:    "电视剧",
				MediaTitle:   "三体",
				Year:         "2023",
				SeasonYears:  map[string]string{"1": "2023"},
				TorrentTitle: "Breaking.Bad.S01E05.1080p.WEB-DL",
			},
			{
				ID:           "tv_wrong_year_reject",
				MediaType:    "电视剧",
				MediaTitle:   "Breaking Bad",
				Year:         "2008",
				SeasonYears:  map[string]string{"1": "2008"},
				TorrentTitle: "Breaking.Bad.2020.S01E02.1080p.WEB-DL",
			},
		},
		FilterGroupCases: []DiffFilterGroupCase{
			// ---- diff_subscription filter group cases ----
			{
				ID:              "builtin_not_blu",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"no_blu"},
				Groups:          []DiffRuleGroup{{Name: "no_blu", RuleString: "!BLU"}},
				Torrents: []DiffSubTorrent{
					{ID: "bd25", Title: "Dune.2021.1080p.BluRay.BD25.AVC"},
					{ID: "uhd_disc", Title: "Dune.2021.2160p.UHD.BluRay.HEVC.TrueHD"},
					{ID: "complete_bd", Title: "Dune.2021.COMPLETE.UHD.BluRay"},
					{ID: "remux", Title: "Dune.2021.2160p.UHD.BluRay.REMUX.HEVC"},
					{ID: "webdl", Title: "Dune.2021.2160p.WEB-DL.H265"},
					{ID: "encode", Title: "Dune.2021.1080p.BluRay.x265-GROUP"},
				},
			},
			{
				ID:              "builtin_res_source_priority_tiers",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"tiers"},
				Groups: []DiffRuleGroup{{
					Name:       "tiers",
					RuleString: "4K & REMUX & CNSUB > 4K & WEBDL & CNSUB > 1080P & WEBDL & CNSUB > 1080P",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "t_4k_remux_cn", Title: "Dune.2021.2160p.BluRay.REMUX.HEVC", Description: "简繁中字"},
					{ID: "t_4k_web_cn", Title: "Dune.2021.2160p.WEB-DL.H265.CHS"},
					{ID: "t_1080_web_cn", Title: "Dune.2021.1080p.WEB-DL.H264", Description: "中文字幕"},
					{ID: "t_1080_raw", Title: "Dune.2021.1080p.BluRay.x264-RAW"},
					{ID: "t_720_drop", Title: "Dune.2021.720p.WEB-DL.x264", Description: "中字"},
				},
			},
			{
				ID:              "builtin_free_and_not_free",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"free_first"},
				Groups:          []DiffRuleGroup{{Name: "free_first", RuleString: "FREE & 4K > !FREE & 4K"}},
				Torrents: []DiffSubTorrent{
					{ID: "free_4k", Title: "Dune.2021.2160p.WEB-DL", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
					{ID: "normal_4k", Title: "Dune.2021.2160p.WEB-DL", DownloadVolumeFactor: floatPtr(1), UploadVolumeFactor: floatPtr(1)},
					{ID: "free_1080", Title: "Dune.2021.1080p.WEB-DL", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
				},
			},
			{
				ID:               "builtin_cnsub_orig_lang_zh_bypass",
				Domain:           "diff_subscription",
				RequestedGroups:  []string{"cnsub_only"},
				Groups:           []DiffRuleGroup{{Name: "cnsub_only", RuleString: "CNSUB"}},
				MediaType:        "电影",
				OriginalLanguage: "zh",
				Torrents: []DiffSubTorrent{
					{ID: "no_sub_tag", Title: "The.Wandering.Earth.II.2023.2160p.WEB-DL.H265"},
					{ID: "with_sub_tag", Title: "The.Wandering.Earth.II.2023.1080p.WEB-DL.中字"},
				},
			},
			{
				ID:              "builtin_gz_labels_only",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"gz_only"},
				Groups:          []DiffRuleGroup{{Name: "gz_only", RuleString: "GZ"}},
				Torrents: []DiffSubTorrent{
					{ID: "label_official", Title: "Dune.2021.2160p.WEB-DL", Labels: []string{"官方", "中字"}},
					{ID: "title_only_official", Title: "Dune.2021.2160p.WEB-DL.官方组", Description: "官种发布", Labels: []string{"中字"}},
					{ID: "no_labels_official_title", Title: "Dune.2021.2160p.WEB-DL.官种", Labels: nil},
				},
			},
			{
				ID:              "builtin_effects_and_codecs",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"hdr_atmos"},
				Groups:          []DiffRuleGroup{{Name: "hdr_atmos", RuleString: "(DOLBY | HDR) & ATMOS & H265 & !3D"}},
				Torrents: []DiffSubTorrent{
					{ID: "dv_atmos_hevc", Title: "Dune.2021.2160p.WEB-DL.DDP5.1.Atmos.DoVi.H265"},
					{ID: "hdr10_atmos_3d", Title: "Dune.2021.2160p.3D.HDR10.Atmos.HEVC"},
					{ID: "sdr_atmos_hevc", Title: "Dune.2021.2160p.WEB-DL.SDR.Atmos.H265"},
					{ID: "hdr_no_atmos", Title: "Dune.2021.2160p.WEB-DL.HDR10.H265"},
				},
			},
			{
				ID:              "custom_rule_include_exclude_seeders",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"custom_grp"},
				Groups:          []DiffRuleGroup{{Name: "custom_grp", RuleString: "MYRULE & 4K"}},
				CustomRules: []DiffCustomRule{{
					ID:      "MYRULE",
					Name:    "Prefer Group",
					Include: "FRDS|CHD",
					Exclude: "CAM|TC",
					Seeders: "10",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "ok_frds", Title: "Dune.2021.2160p.BluRay.x265-FRDS", Seeders: 25},
					{ID: "low_seeders", Title: "Dune.2021.2160p.BluRay.x265-CHD", Seeders: 5},
					{ID: "excluded_cam", Title: "Dune.2021.2160p.CAM.FRDS", Seeders: 50},
					{ID: "wrong_group", Title: "Dune.2021.2160p.WEB-DL-OTHER", Seeders: 50},
				},
			},
			{
				ID:              "custom_rule_size_range_per_episode",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"size_grp"},
				Groups:          []DiffRuleGroup{{Name: "size_grp", RuleString: "SIZERULE"}},
				CustomRules: []DiffCustomRule{{
					ID:        "SIZERULE",
					Name:      "Per Episode Size",
					SizeRange: "500-2000",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "movie_ok", Title: "Dune.2021.1080p.WEB-DL", Size: 1200 * mb},
					{ID: "movie_too_big", Title: "Dune.2021.2160p.REMUX", Size: 3000 * mb},
					{ID: "tv_4ep_ok", Title: "Breaking.Bad.S01E01-E04.1080p.WEB-DL", Size: 4000 * mb},
					{ID: "tv_4ep_too_small", Title: "Breaking.Bad.S01E01-E04.720p.WEB-DL", Size: 800 * mb},
				},
			},
			{
				ID:              "custom_rule_publish_time",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"pub_grp"},
				Groups:          []DiffRuleGroup{{Name: "pub_grp", RuleString: "PUBRULE"}},
				CustomRules: []DiffCustomRule{{
					ID:          "PUBRULE",
					Name:        "Publish Window",
					PublishTime: "10-120",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "pub_45m", Title: "Dune.2021.1080p.WEB-DL", PublishedMinutesAgo: intPtr(45)},
					{ID: "pub_2m", Title: "Dune.2021.1080p.WEB-DL", PublishedMinutesAgo: intPtr(2)},
					{ID: "pub_240m", Title: "Dune.2021.1080p.WEB-DL", PublishedMinutesAgo: intPtr(240)},
				},
			},
			{
				ID:              "multi_group_persisted_order_and_last_priority",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"g_pref", "g_broad"},
				Groups: []DiffRuleGroup{
					{Name: "g_broad", RuleString: "1080P > 4K"},
					{Name: "g_pref", RuleString: "4K > 1080P"},
				},
				MediaType: "电影",
				Torrents: []DiffSubTorrent{
					{ID: "t_4k", Title: "Dune.2021.2160p.WEB-DL"},
					{ID: "t_1080", Title: "Dune.2021.1080p.WEB-DL"},
					{ID: "t_720", Title: "Dune.2021.720p.WEB-DL"},
				},
			},
			{
				ID:              "multi_group_media_category_scoping",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"anime_only", "movie_only", "global_grp"},
				Groups: []DiffRuleGroup{
					{Name: "anime_only", RuleString: "1080P", MediaType: "电视剧", Category: "动漫"},
					{Name: "movie_only", RuleString: "4K", MediaType: "电影", Category: ""},
					{Name: "global_grp", RuleString: "!BLU", MediaType: "", Category: ""},
				},
				MediaType: "电视剧",
				Category:  "动漫",
				Torrents: []DiffSubTorrent{
					{ID: "t_1080_web", Title: "Anime.S01E01.1080p.WEB-DL"},
					{ID: "t_4k_web", Title: "Anime.S01E01.2160p.WEB-DL"},
					{ID: "t_1080_bd", Title: "Anime.S01E01.1080p.BluRay.BD25"},
				},
			},
			{
				ID:              "boolean_precedence_parens",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"bool_grp"},
				Groups: []DiffRuleGroup{{
					Name:       "bool_grp",
					RuleString: "(4K | 1080P) & !BLU & (CNSUB | FREE)",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "t_4k_free", Title: "Dune.2021.2160p.WEB-DL", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
					{ID: "t_1080_cn", Title: "Dune.2021.1080p.WEB-DL.中字", DownloadVolumeFactor: floatPtr(1), UploadVolumeFactor: floatPtr(1)},
					{ID: "t_4k_blu_free", Title: "Dune.2021.2160p.COMPLETE.UHD.BluRay", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
					{ID: "t_1080_neither", Title: "Dune.2021.1080p.WEB-DL", DownloadVolumeFactor: floatPtr(1), UploadVolumeFactor: floatPtr(1)},
				},
			},
			{
				ID:              "extended_rules_vs_v2_builtins",
				Domain:          "diff_subscription",
				RequestedGroups: []string{"ext_grp"},
				Groups: []DiffRuleGroup{{
					Name:       "ext_grp",
					RuleString: "2XFREE & AV1 & !HR > H50 & IMAX",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "t_2xfree_av1", Title: "Dune.2021.2160p.AV1.WEB-DL", UploadVolumeFactor: floatPtr(2), DownloadVolumeFactor: floatPtr(0), HitAndRun: false},
					{ID: "t_h50_imax", Title: "Dune.2021.2160p.IMAX.WEB-DL", UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(0.5), HitAndRun: false},
				},
			},

			// ---- diff_search filter group cases ----
			{
				ID:              "search_4k_hdr_priority",
				Domain:          "diff_search",
				RequestedGroups: []string{"search_movie"},
				Groups: []DiffRuleGroup{{
					Name:       "search_movie",
					RuleString: "4K & (DOLBY | HDR) & !BLU > 4K & !BLU > 1080P & !BLU",
				}},
				MediaType: "电影",
				Torrents: []DiffSubTorrent{
					{ID: "s_4k_hdr", Title: "Dune.2021.2160p.WEB-DL.HDR10.H265"},
					{ID: "s_4k_sdr", Title: "Dune.2021.2160p.WEB-DL.SDR.H265"},
					{ID: "s_1080_web", Title: "Dune.2021.1080p.WEB-DL.H264"},
					{ID: "s_4k_bdmv", Title: "Dune.2021.2160p.UHD.BluRay.BDMV.HDR10"},
					{ID: "s_720", Title: "Dune.2021.720p.WEB-DL"},
				},
			},
			{
				ID:              "search_tv_cnsub_free_chain",
				Domain:          "diff_search",
				RequestedGroups: []string{"search_tv"},
				Groups: []DiffRuleGroup{{
					Name:       "search_tv",
					RuleString: "1080P & WEBDL & CNSUB & FREE > 1080P & WEBDL & CNSUB > 1080P & WEBDL",
				}},
				MediaType: "电视剧",
				Torrents: []DiffSubTorrent{
					{ID: "tv_free_cn", Title: "Show.S01E01.1080p.WEB-DL.中字", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
					{ID: "tv_paid_cn", Title: "Show.S01E01.1080p.WEB-DL.CHS", DownloadVolumeFactor: floatPtr(1), UploadVolumeFactor: floatPtr(1)},
					{ID: "tv_raw", Title: "Show.S01E01.1080p.WEB-DL.H264", DownloadVolumeFactor: floatPtr(1), UploadVolumeFactor: floatPtr(1)},
					{ID: "tv_bluray", Title: "Show.S01E01.1080p.BluRay.x264", DownloadVolumeFactor: floatPtr(0), UploadVolumeFactor: floatPtr(1)},
				},
			},
			{
				ID:              "search_custom_exclude_and_seeders",
				Domain:          "diff_search",
				RequestedGroups: []string{"search_clean"},
				Groups:          []DiffRuleGroup{{Name: "search_clean", RuleString: "CLEANSEARCH"}},
				CustomRules: []DiffCustomRule{{
					ID:        "CLEANSEARCH",
					Name:      "Clean Search",
					Exclude:   "CAM|TC|TS",
					Seeders:   "5",
					SizeRange: ">500",
				}},
				Torrents: []DiffSubTorrent{
					{ID: "clean_ok", Title: "Dune.2021.1080p.WEB-DL", Seeders: 12, Size: 2000 * mb},
					{ID: "too_small", Title: "Dune.2021.1080p.WEB-DL", Seeders: 20, Size: 200 * mb},
					{ID: "too_few_seeders", Title: "Dune.2021.1080p.WEB-DL", Seeders: 2, Size: 2000 * mb},
					{ID: "cam_release", Title: "Dune.2021.1080p.HDCAM", Seeders: 50, Size: 2000 * mb},
				},
			},
			{
				ID:              "search_unknown_group_passthrough",
				Domain:          "diff_search",
				RequestedGroups: []string{"nonexistent_group"},
				Groups:          []DiffRuleGroup{{Name: "other", RuleString: "4K"}},
				Torrents: []DiffSubTorrent{
					{ID: "a", Title: "Movie.2024.720p.WEB-DL"},
					{ID: "b", Title: "Movie.2024.1080p.WEB-DL"},
				},
			},
			{
				ID:              "search_multi_group_intersection",
				Domain:          "diff_search",
				RequestedGroups: []string{"g_noblu", "g_quality"},
				Groups: []DiffRuleGroup{
					{Name: "g_noblu", RuleString: "!BLU"},
					{Name: "g_quality", RuleString: "4K & CNSUB > 1080P & CNSUB"},
				},
				Torrents: []DiffSubTorrent{
					{ID: "m_4k_cn", Title: "Dune.2021.2160p.WEB-DL.中字"},
					{ID: "m_4k_bd_cn", Title: "Dune.2021.2160p.COMPLETE.UHD.BluRay.中字"},
					{ID: "m_1080_cn", Title: "Dune.2021.1080p.WEB-DL.简繁中字"},
					{ID: "m_4k_raw", Title: "Dune.2021.2160p.WEB-DL.H265"},
				},
			},
		},
		BestVersionCases: []DiffBestVersionCase{
			{
				ID:             "default_tier1_4k_blu_cnsub_initial",
				RuleString:     subscription.DefaultBestVersionRuleString,
				UseDefaultRule: true,
				Torrent:        DiffSubTorrent{ID: "bdmv4k", Title: "Dune.2021.2160p.UHD.Blu-Ray.HEVC.BD100.中字"},
			},
			{
				ID:              "default_tier2_4k_remux_upgrade_from_1080p",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(93),
				Torrent:         DiffSubTorrent{ID: "remux4k", Title: "Dune.2021.2160p.UHD.BluRay.REMUX.HEVC.简繁中字"},
			},
			{
				ID:              "default_tier4_4k_webdl_cnsub",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(93),
				Torrent:         DiffSubTorrent{ID: "web4k", Title: "Dune.2021.2160p.WEB-DL.H265.中字"},
			},
			{
				ID:              "default_tier8_1080p_webdl_downgrade_blocked",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(99),
				Torrent:         DiffSubTorrent{ID: "web1080", Title: "Dune.2021.1080p.WEB-DL.H265.中字"},
			},
			{
				ID:              "default_equal_priority_blocked",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(99),
				Torrent:         DiffSubTorrent{ID: "remux4k_eq", Title: "Dune.2021.2160p.UHD.BluRay.REMUX.HEVC.简繁中字"},
			},
			{
				ID:              "default_upgrade_to_terminal_100",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(99),
				Torrent:         DiffSubTorrent{ID: "bdmv4k_top", Title: "Dune.2021.2160p.UHD.Blu-Ray.HEVC.BD100.中字"},
			},
			{
				ID:              "default_zero_baseline_allows_upgrade",
				RuleString:      subscription.DefaultBestVersionRuleString,
				UseDefaultRule:  true,
				CurrentPriority: intPtr(0),
				Torrent:         DiffSubTorrent{ID: "web1080_zero", Title: "Dune.2021.1080p.WEB-DL.H265.中字"},
			},
			{
				ID:             "default_tier10_av1_only",
				RuleString:     subscription.DefaultBestVersionRuleString,
				UseDefaultRule: true,
				Torrent:        DiffSubTorrent{ID: "av1_only", Title: "Dune.2021.AV1.mkv"},
			},
			{
				ID:             "custom_wash_unmatched_rejected",
				RuleString:     "4K & REMUX > 4K & WEBDL",
				UseDefaultRule: false,
				Torrent:        DiffSubTorrent{ID: "low_720", Title: "Dune.2021.720p.HDTV.x264"},
			},
		},
		TVBestVersionCases: []DiffTVBestVersionCase{
			{
				ID:                "per_ep_partial_upgrade",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      4,
				BestVersion:       true,
				BestVersionFull:   false,
				EpisodePriority:   map[int]int{1: 100, 2: 95, 3: 95, 4: 0},
				CandidatePriority: 98,
				CandidateEpisodes: []int{1, 2, 3, 4},
			},
			{
				ID:                "per_ep_full_pack_preferred",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      4,
				BestVersion:       true,
				BestVersionFull:   false,
				EpisodePriority:   map[int]int{1: 92, 2: 95, 3: 90, 4: 95},
				CandidatePriority: 99,
				CandidateEpisodes: nil,
			},
			{
				ID:                "per_ep_all_complete_rejects",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      3,
				BestVersion:       true,
				BestVersionFull:   false,
				EpisodePriority:   map[int]int{1: 100, 2: 100, 3: 100},
				CandidatePriority: 100,
				CandidateEpisodes: []int{1, 2, 3},
			},
			{
				ID:                "full_season_mode_upgrade_allowed",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      6,
				BestVersion:       true,
				BestVersionFull:   true,
				CurrentPriority:   intPtr(95),
				CandidatePriority: 99,
				CandidateEpisodes: nil,
			},
			{
				ID:                "full_season_mode_equal_rejected",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      6,
				BestVersion:       true,
				BestVersionFull:   true,
				CurrentPriority:   intPtr(99),
				CandidatePriority: 99,
				CandidateEpisodes: nil,
			},
			{
				ID:                "legacy_current_priority_inheritance",
				Season:            1,
				StartEpisode:      1,
				TotalEpisode:      3,
				BestVersion:       true,
				BestVersionFull:   false,
				CurrentPriority:   intPtr(94),
				CandidatePriority: 96,
				CandidateEpisodes: []int{1, 2},
			},
		},
		PromoCases: []DiffPromoCase{
			{ID: "free_1_0", Upload: floatPtr(1), Download: floatPtr(0)},
			{ID: "upload0_download1", Upload: floatPtr(0), Download: floatPtr(1)},
			{ID: "2xfree_2_0", Upload: floatPtr(2), Download: floatPtr(0)},
			{ID: "4xfree_4_0", Upload: floatPtr(4), Download: floatPtr(0)},
			{ID: "half_1_05", Upload: floatPtr(1), Download: floatPtr(0.5)},
			{ID: "2x50_2_05", Upload: floatPtr(2), Download: floatPtr(0.5)},
			{ID: "thirty_1_03", Upload: floatPtr(1), Download: floatPtr(0.3)},
			{ID: "seventy_1_07", Upload: floatPtr(1), Download: floatPtr(0.7)},
			{ID: "seventyfive_1_075", Upload: floatPtr(1), Download: floatPtr(0.75)},
			{ID: "twentyfive_1_025", Upload: floatPtr(1), Download: floatPtr(0.25)},
			{ID: "2x_2_1", Upload: floatPtr(2), Download: floatPtr(1)},
			{ID: "4x_4_1", Upload: floatPtr(4), Download: floatPtr(1)},
			{ID: "normal_1_1", Upload: floatPtr(1), Download: floatPtr(1)},
			{ID: "unknown_15_05", Upload: floatPtr(1.5), Download: floatPtr(0.5)},
			{ID: "nil_factors", Upload: nil, Download: nil},
		},
		SortCases: []DiffSortCase{
			{
				ID:            "default_rule_pri_upload_seeder",
				PriorityRules: nil,
				SiteUploads:   map[string]float64{"SiteA": 200, "SiteB": 100},
				Candidates: []DiffSubTorrent{
					{ID: "low_pri", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteA", PriOrder: 80, Seeders: 1000, SiteOrder: 1},
					{ID: "low_upload", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteB", PriOrder: 90, Seeders: 500, SiteOrder: 1},
					{ID: "hi_upload_low_seed", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteA", PriOrder: 90, Seeders: 5, SiteOrder: 2},
					{ID: "hi_upload_hi_seed", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteA", PriOrder: 90, Seeders: 50, SiteOrder: 2},
				},
			},
			{
				ID:            "site_priority_first",
				PriorityRules: []string{"site", "torrent", "seeder"},
				SiteUploads:   map[string]float64{"SiteA": 10, "SiteB": 99999},
				Candidates: []DiffSubTorrent{
					{ID: "site_order_5", Title: "Example.S01E01.2160p", MediaTitle: "Example", SiteName: "SiteB", PriOrder: 100, Seeders: 500, SiteOrder: 5},
					{ID: "site_order_1", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteA", PriOrder: 80, Seeders: 10, SiteOrder: 1},
					{ID: "site_order_2", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteC", PriOrder: 95, Seeders: 300, SiteOrder: 2},
				},
			},
			{
				ID:               "promotion_free_filter_then_sort",
				PriorityRules:    []string{"torrent", "seeder"},
				FilterRuleString: "FREE & 4K > 4K",
				Candidates: []DiffSubTorrent{
					{ID: "paid_4k_hot", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteA", Seeders: 500, UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(1)},
					{ID: "free_4k_warm", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteB", Seeders: 20, UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(0)},
					{ID: "free_4k_hot", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteA", Seeders: 120, UploadVolumeFactor: floatPtr(2), DownloadVolumeFactor: floatPtr(0)},
				},
			},
			{
				ID:            "seeder_priority_first",
				PriorityRules: []string{"seeder", "torrent"},
				Candidates: []DiffSubTorrent{
					{ID: "pri100_seed10", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteA", PriOrder: 100, Seeders: 10},
					{ID: "pri80_seed500", Title: "Dune.2021.1080p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteB", PriOrder: 80, Seeders: 500},
					{ID: "pri95_seed500", Title: "Dune.2021.2160p.REMUX", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteC", PriOrder: 95, Seeders: 500},
				},
			},
			{
				ID:            "season_pack_and_episode_count_tiebreak",
				PriorityRules: nil,
				Candidates: []DiffSubTorrent{
					{ID: "single_ep", Title: "Breaking.Bad.S01E01.1080p.WEB-DL", MediaTitle: "Breaking Bad", SiteName: "SiteA", PriOrder: 90, Seeders: 10},
					{ID: "multi_ep", Title: "Breaking.Bad.S01E01-E04.1080p.WEB-DL", MediaTitle: "Breaking Bad", SiteName: "SiteA", PriOrder: 90, Seeders: 10},
					{ID: "season_pack", Title: "Breaking.Bad.S01.1080p.BluRay", MediaTitle: "Breaking Bad", SiteName: "SiteA", PriOrder: 90, Seeders: 10},
				},
			},
			{
				ID:            "media_title_prefix_unicode_and_ascii",
				PriorityRules: []string{"torrent", "seeder"},
				Candidates: []DiffSubTorrent{
					{ID: "alpha", Title: "Release.S01E01.1080p", MediaTitle: "Alpha Show", SiteName: "SiteA", PriOrder: 100, Seeders: 999},
					{ID: "zulu", Title: "Release.S01E01.1080p", MediaTitle: "Zulu Show", SiteName: "SiteA", PriOrder: 10, Seeders: 1},
					{ID: "cn_santi", Title: "Release.S01E01.1080p", MediaTitle: "三体", SiteName: "SiteA", PriOrder: 10, Seeders: 1},
				},
			},
			{
				ID:            "float_upload_string_padding",
				PriorityRules: []string{"upload"},
				SiteUploads:   map[string]float64{"SiteA": 1.25, "SiteB": 1.5, "SiteC": 0},
				Candidates: []DiffSubTorrent{
					{ID: "u_zero", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteC", Seeders: 100},
					{ID: "u_1_5", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteB", Seeders: 10},
					{ID: "u_1_25", Title: "Example.S01E01.1080p", MediaTitle: "Example", SiteName: "SiteA", Seeders: 1},
				},
			},
			{
				ID:            "stable_ties_and_size_neutral",
				PriorityRules: []string{"torrent", "seeder"},
				Candidates: []DiffSubTorrent{
					{ID: "first_10gb", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteA", PriOrder: 95, Seeders: 40, Size: 10 * gb},
					{ID: "second_2gb", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteB", PriOrder: 95, Seeders: 40, Size: 2 * gb},
					{ID: "third_50gb", Title: "Dune.2021.2160p.WEB-DL", MediaTitle: "Dune", MediaType: "电影", SiteName: "SiteC", PriOrder: 95, Seeders: 40, Size: 50 * gb},
				},
			},
		},
	}
}

// runGoSubSearchDifferential executes the exact same SubSearchDiffFixtures
// against real Go packages (internal/subscription, internal/indexer, internal/media).
func runGoSubSearchDifferential(fixtures SubSearchDiffFixtures) (SubSearchProbeOutput, error) {
	now := time.Now()
	out := SubSearchProbeOutput{
		OK:                   true,
		SeasonEpisodeResults: make(map[string]DiffBoolResult, len(fixtures.SeasonEpisodeCases)),
		MatchTorrentResults:  make(map[string]DiffBoolResult, len(fixtures.MatchTorrentCases)),
		FilterGroupResults:   make(map[string]DiffFilterGroupResult, len(fixtures.FilterGroupCases)),
		BestVersionResults:   make(map[string]DiffBestVersionResult, len(fixtures.BestVersionCases)),
		TVBestVersionResults: make(map[string]DiffTVBestVersionResult, len(fixtures.TVBestVersionCases)),
		PromoResults:         make(map[string]DiffPromoResult, len(fixtures.PromoCases)),
		SortResults:          make(map[string]DiffSortResult, len(fixtures.SortCases)),
	}

	// 1. Season/Episode matching via subscription.MatchV2DownloadCandidates
	for _, c := range fixtures.SeasonEpisodeCases {
		q := subscription.Query{
			Title:     c.MediaTitle,
			MediaType: media.TypeTV,
		}
		if len(c.SeasonEpisodes) == 1 {
			for s, eps := range c.SeasonEpisodes {
				seasonCopy := s
				q.Season = &seasonCopy
				for _, ep := range eps {
					q.MissingEpisodes = append(q.MissingEpisodes, subscription.Episode{Season: s, Episode: ep})
				}
			}
		} else if len(c.SeasonEpisodes) > 1 {
			seasons := make([]int, 0, len(c.SeasonEpisodes))
			for s := range c.SeasonEpisodes {
				seasons = append(seasons, s)
			}
			sort.Ints(seasons)
			for _, s := range seasons {
				for _, ep := range c.SeasonEpisodes[s] {
					q.MissingEpisodes = append(q.MissingEpisodes, subscription.Episode{Season: s, Episode: ep})
				}
			}
		}
		res := indexer.Resource{
			SiteID:      1,
			Site:        "TestSite",
			DownloadID:  c.ID,
			Title:       c.Title,
			Description: c.Description,
		}
		cands, err := subscription.MatchV2DownloadCandidates(q, []indexer.Resource{res})
		out.SeasonEpisodeResults[c.ID] = DiffBoolResult{Matched: err == nil && len(cands) == 1}
	}

	// 2. Torrent-to-media matching via subscription.MatchV2DownloadCandidates
	for _, c := range fixtures.MatchTorrentCases {
		mt := media.TypeMovie
		if c.MediaType == "电视剧" || strings.EqualFold(c.MediaType, "tv") {
			mt = media.TypeTV
		}
		var aliases []string
		if strings.TrimSpace(c.OriginalTitle) != "" {
			aliases = append(aliases, c.OriginalTitle)
		}
		aliases = append(aliases, c.Aliases...)
		q := subscription.Query{
			Title:     c.MediaTitle,
			Aliases:   aliases,
			Year:      c.Year,
			MediaType: mt,
		}
		res := indexer.Resource{
			SiteID:      1,
			Site:        "TestSite",
			DownloadID:  c.ID,
			Title:       c.TorrentTitle,
			Description: c.TorrentDescription,
			Category:    c.TorrentCategory,
		}
		cands, err := subscription.MatchV2DownloadCandidates(q, []indexer.Resource{res})
		out.MatchTorrentResults[c.ID] = DiffBoolResult{Matched: err == nil && len(cands) == 1}
	}

	// 3. Filter rule groups & custom rules via subscription.FilterV2Candidates
	for _, c := range fixtures.FilterGroupCases {
		groups := make([]subscription.V2FilterRuleGroup, 0, len(c.Groups))
		for _, g := range c.Groups {
			groups = append(groups, subscription.V2FilterRuleGroup{
				Name:       g.Name,
				RuleString: g.RuleString,
				MediaType:  g.MediaType,
				Category:   g.Category,
			})
		}
		customRules := make([]subscription.V2CustomFilterRule, 0, len(c.CustomRules))
		for _, r := range c.CustomRules {
			customRules = append(customRules, subscription.V2CustomFilterRule{
				ID:          r.ID,
				Name:        r.Name,
				Include:     r.Include,
				Exclude:     r.Exclude,
				SizeRange:   r.SizeRange,
				Seeders:     r.Seeders,
				PublishTime: r.PublishTime,
			})
		}
		candidates := make([]subscription.Candidate, 0, len(c.Torrents))
		for _, item := range c.Torrents {
			candidates = append(candidates, buildGoSubCandidate(item, now))
		}
		facts := subscription.V2FilterMedia{
			MediaType:        c.MediaType,
			Category:         c.Category,
			OriginalLanguage: c.OriginalLanguage,
		}
		filtered, err := subscription.FilterV2Candidates(candidates, c.RequestedGroups, groups, customRules, facts, now)
		if err != nil {
			return out, fmt.Errorf("FilterV2Candidates(%s): %w", c.ID, err)
		}
		keptIDs := make([]string, 0, len(filtered))
		priOrders := make(map[string]int, len(filtered))
		for _, cand := range filtered {
			keptIDs = append(keptIDs, cand.Key)
			priOrders[cand.Key] = cand.Resource.PriOrder
		}
		out.FilterGroupResults[c.ID] = DiffFilterGroupResult{
			KeptIDs:   keptIDs,
			PriOrders: priOrders,
		}
	}

	// 4. Best-version / wash priority & upgrade via EvaluateBestVersionUpgrade & ScoreDefaultBestVersionCandidates
	for _, c := range fixtures.BestVersionCases {
		cand := buildGoSubCandidate(c.Torrent, now)
		facts := subscription.V2FilterMedia{
			MediaType:        c.MediaType,
			OriginalLanguage: c.OriginalLanguage,
		}
		var groups []subscription.V2FilterRuleGroup
		var requested []string
		if !c.UseDefaultRule {
			groups = []subscription.V2FilterRuleGroup{{Name: "wash_probe_group", RuleString: c.RuleString}}
			requested = []string{"wash_probe_group"}
		}
		var customRules []subscription.V2CustomFilterRule
		for _, r := range c.CustomRules {
			customRules = append(customRules, subscription.V2CustomFilterRule{
				ID:          r.ID,
				Name:        r.Name,
				Include:     r.Include,
				Exclude:     r.Exclude,
				SizeRange:   r.SizeRange,
				Seeders:     r.Seeders,
				PublishTime: r.PublishTime,
			})
		}
		eval, err := subscription.EvaluateBestVersionUpgrade(cand, c.CurrentPriority, groups, requested, customRules, facts, now)
		if err != nil {
			return out, fmt.Errorf("EvaluateBestVersionUpgrade(%s): %w", c.ID, err)
		}
		// When testing the default rule set, also cross-verify ScoreDefaultBestVersionCandidates agrees on PriOrder.
		if c.UseDefaultRule && eval.Matched {
			scored := subscription.ScoreDefaultBestVersionCandidates([]subscription.Candidate{cand}, facts, now)
			if len(scored) != 1 || scored[0].Resource.PriOrder != eval.PriOrder {
				return out, fmt.Errorf("ScoreDefaultBestVersionCandidates(%s) pri=%d != EvaluateBestVersionUpgrade pri=%d",
					c.ID, scored[0].Resource.PriOrder, eval.PriOrder)
			}
		}
		out.BestVersionResults[c.ID] = DiffBestVersionResult{
			Matched:        eval.Matched,
			PriOrder:       eval.PriOrder,
			Rank:           eval.Rank,
			UpgradeAllowed: eval.UpgradeAllowed,
			WillComplete:   eval.WillComplete,
		}
	}

	// 5. TV best-version per-episode & full-season evaluation
	for _, c := range fixtures.TVBestVersionCases {
		snap := subscription.TVTargetSnapshot{
			Season:          c.Season,
			StartEpisode:    c.StartEpisode,
			TotalEpisode:    c.TotalEpisode,
			BestVersion:     c.BestVersion,
			BestVersionFull: c.BestVersionFull,
			CurrentPriority: c.CurrentPriority,
			EpisodePriority: c.EpisodePriority,
			Note:            c.Note,
		}
		facts, err := subscription.DescribeTVBestVersion(snap)
		if err != nil {
			return out, fmt.Errorf("DescribeTVBestVersion(%s): %w", c.ID, err)
		}
		candEps := make([]subscription.Episode, 0, len(c.CandidateEpisodes))
		for _, ep := range c.CandidateEpisodes {
			candEps = append(candEps, subscription.Episode{Season: c.Season, Episode: ep})
		}
		dec, err := subscription.PrepareTVBestVersionCandidate(snap, c.CandidatePriority, candEps)
		if err != nil {
			return out, fmt.Errorf("PrepareTVBestVersionCandidate(%s): %w", c.ID, err)
		}
		interested := make([]int, 0, len(dec.InterestedEpisodes))
		for _, ep := range dec.InterestedEpisodes {
			interested = append(interested, ep.Episode)
		}
		sort.Ints(interested)
		out.TVBestVersionResults[c.ID] = DiffTVBestVersionResult{
			CurrentPriority:    facts.CurrentPriority,
			Complete:           facts.Complete,
			Allowed:            dec.Allowed,
			InterestedEpisodes: interested,
			PreferFullPack:     dec.PreferFullPack,
		}
	}

	// 6. Promotion / volume_factor normalization via subscription.MatchV2DownloadCandidates (v2VolumeFactor)
	for _, c := range fixtures.PromoCases {
		label, err := probeGoSubscriptionVolumeFactor(c.Upload, c.Download)
		if err != nil {
			return out, fmt.Errorf("probeGoSubscriptionVolumeFactor(%s): %w", c.ID, err)
		}
		out.PromoResults[c.ID] = DiffPromoResult{Label: label}
	}

	// 7. Candidate ranking / sorting order via subscription.SortV2Candidates
	for _, c := range fixtures.SortCases {
		candidates := make([]subscription.Candidate, 0, len(c.Candidates))
		for _, item := range c.Candidates {
			cand := buildGoSubCandidate(item, now)
			cand.Parsed = media.ParseWithSubtitle(item.Title, item.Description, media.Options{DisableGlobalDefaults: true})
			candidates = append(candidates, cand)
		}
		if strings.TrimSpace(c.FilterRuleString) != "" {
			var err error
			candidates, err = subscription.FilterV2Candidates(
				candidates,
				[]string{"sort_probe_group"},
				[]subscription.V2FilterRuleGroup{{Name: "sort_probe_group", RuleString: c.FilterRuleString}},
				nil,
				subscription.V2FilterMedia{},
				now,
			)
			if err != nil {
				return out, fmt.Errorf("FilterV2Candidates(sort:%s): %w", c.ID, err)
			}
		}
		ordered := subscription.SortV2Candidates(candidates, c.PriorityRules, c.SiteUploads)
		ids := make([]string, 0, len(ordered))
		for _, cand := range ordered {
			ids = append(ids, cand.Key)
		}
		out.SortResults[c.ID] = DiffSortResult{OrderedIDs: ids}
	}

	return out, nil
}

func buildGoSubCandidate(item DiffSubTorrent, now time.Time) subscription.Candidate {
	siteName := item.SiteName
	if siteName == "" {
		siteName = "TestSite"
	}
	var pubAt time.Time
	if item.PublishedMinutesAgo != nil {
		pubAt = now.Add(-time.Duration(*item.PublishedMinutesAgo) * time.Minute)
	}
	return subscription.Candidate{
		Key:        item.ID,
		MediaTitle: item.MediaTitle,
		Resource: indexer.Resource{
			SiteID:               1,
			Site:                 siteName,
			SiteOrder:            item.SiteOrder,
			DownloadID:           item.ID,
			Title:                item.Title,
			Description:          item.Description,
			Labels:               append([]string(nil), item.Labels...),
			SizeBytes:            int64(item.Size),
			Seeders:              item.Seeders,
			PriOrder:             item.PriOrder,
			UploadVolumeFactor:   item.UploadVolumeFactor,
			DownloadVolumeFactor: item.DownloadVolumeFactor,
			HitAndRun:            item.HitAndRun,
			PublishedAt:          pubAt,
			Category:             item.Category,
			RecognizedMediaTitle: item.MediaTitle,
		},
	}
}

var knownV2VolumeFactors = []string{
	"普通", "免费", "2X", "4X", "2X免费", "4X免费",
	"50%", "2X 50%", "70%", "30%", "75%", "25%", "未知",
}

// probeGoSubscriptionVolumeFactor exercises Go's real unexported v2VolumeFactor
// inside internal/subscription/candidate_v2_filters.go through the exported
// subscription.MatchV2DownloadCandidates entrypoint using an exact case-sensitive
// suffix anchor on candidateFilterText ("<title> <desc> <labels> <volume_factor>").
func probeGoSubscriptionVolumeFactor(upload, download *float64) (string, error) {
	const sentinelTitle = "Inception.2010.1080p"
	res := indexer.Resource{
		SiteID:               1,
		Site:                 "PromoSite",
		DownloadID:           "promo-probe",
		Title:                sentinelTitle,
		UploadVolumeFactor:   upload,
		DownloadVolumeFactor: download,
	}
	for _, label := range knownV2VolumeFactors {
		q := subscription.Query{
			Title:     "Inception",
			Year:      "2010",
			MediaType: media.TypeMovie,
			Include:   []string{`(?-i)^` + regexp.QuoteMeta(sentinelTitle) + `   ` + regexp.QuoteMeta(label) + `$`},
		}
		matched, err := subscription.MatchV2DownloadCandidates(q, []indexer.Resource{res})
		if err != nil {
			return "", err
		}
		if len(matched) == 1 {
			return label, nil
		}
	}
	return "", fmt.Errorf("Go v2VolumeFactor produced unrecognized label for upload=%v download=%v", upload, download)
}

func runPythonSubSearchProbe(repoRoot, v2Root, pythonPath string, fixtures SubSearchDiffFixtures) (SubSearchProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "probe_sub_search.py")
	if _, err := os.Stat(probeScript); err != nil {
		return SubSearchProbeOutput{}, "", fmt.Errorf("probe_sub_search.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return SubSearchProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(fixtures)
	if err != nil {
		return SubSearchProbeOutput{}, resolvedPy, fmt.Errorf("marshal sub/search diff fixtures: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp SubSearchProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return SubSearchProbeOutput{}, resolvedPy, fmt.Errorf("decode probe_sub_search output: %w (runErr=%v, stderr=%s, stdout=%s)", unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()))
		}
	}
	if runErr != nil || !resp.OK {
		detail := resp.Error
		if detail == "" {
			detail = strings.TrimSpace(stderr.String())
		}
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return resp, resolvedPy, fmt.Errorf("probe_sub_search.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

// evaluateSubSearchDifferential runs the live two-sided Python V2 vs Go
// Subscription (diff_subscription) and Search (diff_search) differential suites.
func evaluateSubSearchDifferential(
	repoRoot, v2Root, v2Python string,
	addResult func(domain, item string, ok bool, detail string),
) ([]DomainDiffStats, error) {
	subStats := DomainDiffStats{Domain: "diff_subscription"}
	searchStats := DomainDiffStats{Domain: "diff_search"}

	v2Root = strings.TrimSpace(v2Root)
	if v2Root == "" {
		return []DomainDiffStats{subStats, searchStats}, fmt.Errorf("v2-root not provided")
	}
	if info, err := os.Stat(v2Root); err != nil || !info.IsDir() {
		return []DomainDiffStats{subStats, searchStats}, fmt.Errorf("v2-root is not a readable directory: %s", v2Root)
	}

	fixtures := defaultSubSearchDiffFixtures()
	v2Out, _, probeErr := runPythonSubSearchProbe(repoRoot, v2Root, v2Python, fixtures)
	if probeErr != nil {
		return []DomainDiffStats{subStats, searchStats}, probeErr
	}
	goOut, goErr := runGoSubSearchDifferential(fixtures)
	if goErr != nil {
		return []DomainDiffStats{subStats, searchStats}, fmt.Errorf("run Go sub/search differential fixtures: %w", goErr)
	}

	record := func(domain, item string, ok bool, detail string) {
		switch domain {
		case "diff_subscription":
			subStats.Total++
			if ok {
				subStats.Passed++
			} else {
				subStats.Failed++
			}
		case "diff_search":
			searchStats.Total++
			if ok {
				searchStats.Passed++
			} else {
				searchStats.Failed++
			}
		}
		if addResult != nil {
			addResult(domain, item, ok, detail)
		}
	}

	// ---- diff_subscription: 1. Season/Episode matching ----
	for _, c := range fixtures.SeasonEpisodeCases {
		v2Res := v2Out.SeasonEpisodeResults[c.ID]
		goRes := goOut.SeasonEpisodeResults[c.ID]
		ok := v2Res.Matched == goRes.Matched
		detail := fmt.Sprintf("V2=(matched=%v) vs Go=(matched=%v)", v2Res.Matched, goRes.Matched)
		record("diff_subscription", "season_ep:"+c.ID, ok, detail)
	}

	// ---- diff_subscription: 2. Torrent-to-media matching ----
	for _, c := range fixtures.MatchTorrentCases {
		v2Res := v2Out.MatchTorrentResults[c.ID]
		goRes := goOut.MatchTorrentResults[c.ID]
		ok := v2Res.Matched == goRes.Matched
		detail := fmt.Sprintf("V2=(matched=%v) vs Go=(matched=%v)", v2Res.Matched, goRes.Matched)
		record("diff_subscription", "match_torrent:"+c.ID, ok, detail)
	}

	// ---- diff_subscription & diff_search: 3. Filter rule groups & custom rules ----
	for _, c := range fixtures.FilterGroupCases {
		v2Res := v2Out.FilterGroupResults[c.ID]
		goRes := goOut.FilterGroupResults[c.ID]
		ok := reflect.DeepEqual(nonNilSlice(v2Res.KeptIDs), nonNilSlice(goRes.KeptIDs)) &&
			reflect.DeepEqual(nonNilIntMap(v2Res.PriOrders), nonNilIntMap(goRes.PriOrders))
		prefix := "filter_group:"
		if c.Domain == "diff_search" {
			prefix = "search_filter:"
		}
		detail := fmt.Sprintf("V2=(kept=%v pri=%v) vs Go=(kept=%v pri=%v)",
			v2Res.KeptIDs, v2Res.PriOrders, goRes.KeptIDs, goRes.PriOrders)
		record(c.Domain, prefix+c.ID, ok, detail)
	}

	// ---- diff_subscription: 4a. Best-version / wash priority & movie upgrade ----
	for _, c := range fixtures.BestVersionCases {
		v2Res := v2Out.BestVersionResults[c.ID]
		goRes := goOut.BestVersionResults[c.ID]
		ok := v2Res == goRes
		detail := fmt.Sprintf("V2=(matched=%v pri=%d rank=%d upgrade=%v complete=%v) vs Go=(matched=%v pri=%d rank=%d upgrade=%v complete=%v)",
			v2Res.Matched, v2Res.PriOrder, v2Res.Rank, v2Res.UpgradeAllowed, v2Res.WillComplete,
			goRes.Matched, goRes.PriOrder, goRes.Rank, goRes.UpgradeAllowed, goRes.WillComplete)
		record("diff_subscription", "best_version:"+c.ID, ok, detail)
	}

	// ---- diff_subscription: 4b. TV best-version per-episode & full-season ----
	for _, c := range fixtures.TVBestVersionCases {
		v2Res := v2Out.TVBestVersionResults[c.ID]
		goRes := goOut.TVBestVersionResults[c.ID]
		ok := v2Res.CurrentPriority == goRes.CurrentPriority &&
			v2Res.Complete == goRes.Complete &&
			v2Res.Allowed == goRes.Allowed &&
			v2Res.PreferFullPack == goRes.PreferFullPack &&
			reflect.DeepEqual(nonNilIntSlice(v2Res.InterestedEpisodes), nonNilIntSlice(goRes.InterestedEpisodes))
		detail := fmt.Sprintf("V2=(cur=%d complete=%v allowed=%v interested=%v fullpack=%v) vs Go=(cur=%d complete=%v allowed=%v interested=%v fullpack=%v)",
			v2Res.CurrentPriority, v2Res.Complete, v2Res.Allowed, v2Res.InterestedEpisodes, v2Res.PreferFullPack,
			goRes.CurrentPriority, goRes.Complete, goRes.Allowed, goRes.InterestedEpisodes, goRes.PreferFullPack)
		record("diff_subscription", "tv_best_version:"+c.ID, ok, detail)
	}

	// ---- diff_search: 5. Promotion / volume_factor normalization ----
	for _, c := range fixtures.PromoCases {
		v2Res := v2Out.PromoResults[c.ID]
		goRes := goOut.PromoResults[c.ID]
		ok := v2Res.Label == goRes.Label
		detail := fmt.Sprintf("V2=(label=%q) vs Go=(label=%q)", v2Res.Label, goRes.Label)
		record("diff_search", "promo:"+c.ID, ok, detail)
	}

	// ---- diff_search: 6. Candidate ranking / sorting order ----
	for _, c := range fixtures.SortCases {
		v2Res := v2Out.SortResults[c.ID]
		goRes := goOut.SortResults[c.ID]
		ok := reflect.DeepEqual(nonNilSlice(v2Res.OrderedIDs), nonNilSlice(goRes.OrderedIDs))
		detail := fmt.Sprintf("V2=(order=%v) vs Go=(order=%v)", v2Res.OrderedIDs, goRes.OrderedIDs)
		record("diff_search", "sort:"+c.ID, ok, detail)
	}

	return []DomainDiffStats{subStats, searchStats}, nil
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func nonNilIntSlice(in []int) []int {
	if in == nil {
		return []int{}
	}
	return in
}

func nonNilIntMap(in map[string]int) map[string]int {
	if in == nil {
		return map[string]int{}
	}
	return in
}
