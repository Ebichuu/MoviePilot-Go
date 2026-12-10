package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
	"github.com/moviepilot-go/moviepilot-go/internal/workflow"
)

// DifferentialSummary records live two-sided Python V2 vs Go comparison stats.
type DifferentialSummary struct {
	Ran                        bool   `json:"ran"`
	SkippedReason              string `json:"skipped_reason,omitempty"`
	V2Root                     string `json:"v2_root,omitempty"`
	V2Version                  string `json:"v2_version,omitempty"`
	PythonPath                 string `json:"python_path,omitempty"`
	PythonVersion              string `json:"python_version,omitempty"`
	TotalCases                 int    `json:"total_cases"`
	PassedCases                int    `json:"passed_cases"`
	FailedCases                int    `json:"failed_cases"`
	TransferTotal              int    `json:"transfer_total"`
	TransferPass               int    `json:"transfer_passed"`
	TransferFail               int    `json:"transfer_failed"`
	WorkflowTotal              int    `json:"workflow_total"`
	WorkflowPass               int    `json:"workflow_passed"`
	WorkflowFail               int    `json:"workflow_failed"`
	SubscriptionTotal          int    `json:"subscription_total"`
	SubscriptionPass           int    `json:"subscription_passed"`
	SubscriptionFail           int    `json:"subscription_failed"`
	SearchTotal                int    `json:"search_total"`
	SearchPass                 int    `json:"search_passed"`
	SearchFail                 int    `json:"search_failed"`
	APITotal                   int    `json:"api_total"`
	APIPass                    int    `json:"api_passed"`
	APIFail                    int    `json:"api_failed"`
	APIAuthTotal               int    `json:"api_auth_total"`
	APIAuthPass                int    `json:"api_auth_passed"`
	APIAuthFail                int    `json:"api_auth_failed"`
	APIHistoryTotal            int    `json:"api_history_total"`
	APIHistoryPass             int    `json:"api_history_passed"`
	APIHistoryFail             int    `json:"api_history_failed"`
	APIStorageTotal            int    `json:"api_storage_total"`
	APIStoragePass             int    `json:"api_storage_passed"`
	APIStorageFail             int    `json:"api_storage_failed"`
	APITransferTotal           int    `json:"api_transfer_total"`
	APITransferPass            int    `json:"api_transfer_passed"`
	APITransferFail            int    `json:"api_transfer_failed"`
	APIDownloadTotal           int    `json:"api_download_total"`
	APIDownloadPass            int    `json:"api_download_passed"`
	APIDownloadFail            int    `json:"api_download_failed"`
	APISystemWriteTotal        int    `json:"api_system_write_total"`
	APISystemWritePass         int    `json:"api_system_write_passed"`
	APISystemWriteFail         int    `json:"api_system_write_failed"`
	APISiteWriteTotal          int    `json:"api_site_write_total"`
	APISiteWritePass           int    `json:"api_site_write_passed"`
	APISiteWriteFail           int    `json:"api_site_write_failed"`
	APIUsersMFATotal           int    `json:"api_users_mfa_total"`
	APIUsersMFAPass            int    `json:"api_users_mfa_passed"`
	APIUsersMFAFail            int    `json:"api_users_mfa_failed"`
	APISubscribeTotal          int    `json:"api_subscribe_total"`
	APISubscribePass           int    `json:"api_subscribe_passed"`
	APISubscribeFail           int    `json:"api_subscribe_failed"`
	APIWorkflowTotal           int    `json:"api_workflow_total"`
	APIWorkflowPass            int    `json:"api_workflow_passed"`
	APIWorkflowFail            int    `json:"api_workflow_failed"`
	APISearchTotal             int    `json:"api_search_total"`
	APISearchPass              int    `json:"api_search_passed"`
	APISearchFail              int    `json:"api_search_failed"`
	APIMediaTotal              int    `json:"api_media_total"`
	APIMediaPass               int    `json:"api_media_passed"`
	APIMediaFail               int    `json:"api_media_failed"`
	APIMessageWebhookTotal     int    `json:"api_message_webhook_total"`
	APIMessageWebhookPass      int    `json:"api_message_webhook_passed"`
	APIMessageWebhookFail      int    `json:"api_message_webhook_failed"`
	APIMediaServerTotal        int    `json:"api_mediaserver_total"`
	APIMediaServerPass         int    `json:"api_mediaserver_passed"`
	APIMediaServerFail         int    `json:"api_mediaserver_failed"`
	APIDashboardTotal          int    `json:"api_dashboard_total"`
	APIDashboardPass           int    `json:"api_dashboard_passed"`
	APIDashboardFail           int    `json:"api_dashboard_failed"`
	APISiteReadTotal           int    `json:"api_site_read_total"`
	APISiteReadPass            int    `json:"api_site_read_passed"`
	APISiteReadFail            int    `json:"api_site_read_failed"`
	APIRecommendDiscoverTotal  int    `json:"api_recommend_discover_total"`
	APIRecommendDiscoverPass   int    `json:"api_recommend_discover_passed"`
	APIRecommendDiscoverFail   int    `json:"api_recommend_discover_failed"`
	APITorrentCacheTotal       int    `json:"api_torrent_cache_total"`
	APITorrentCachePass        int    `json:"api_torrent_cache_passed"`
	APITorrentCacheFail        int    `json:"api_torrent_cache_failed"`
	APIPluginTotal             int    `json:"api_plugin_total"`
	APIPluginPass              int    `json:"api_plugin_passed"`
	APIPluginFail              int    `json:"api_plugin_failed"`
	APISystemReadTotal         int    `json:"api_system_read_total"`
	APISystemReadPass          int    `json:"api_system_read_passed"`
	APISystemReadFail          int    `json:"api_system_read_failed"`
	BGDownloadTransferTotal    int    `json:"bg_download_transfer_total"`
	BGDownloadTransferPass     int    `json:"bg_download_transfer_passed"`
	BGDownloadTransferFail     int    `json:"bg_download_transfer_failed"`
	BGSubscribeRefreshRSSTotal int    `json:"bg_subscribe_refresh_rss_total"`
	BGSubscribeRefreshRSSPass  int    `json:"bg_subscribe_refresh_rss_passed"`
	BGSubscribeRefreshRSSFail  int    `json:"bg_subscribe_refresh_rss_failed"`
	BGDeleteLinkageTotal       int    `json:"bg_delete_linkage_total"`
	BGDeleteLinkagePass        int    `json:"bg_delete_linkage_passed"`
	BGDeleteLinkageFail        int    `json:"bg_delete_linkage_failed"`
	BGSiteSyncTotal            int    `json:"bg_site_sync_total"`
	BGSiteSyncPass             int    `json:"bg_site_sync_passed"`
	BGSiteSyncFail             int    `json:"bg_site_sync_failed"`
	BGMediaServerSyncTotal     int    `json:"bg_mediaserver_sync_total"`
	BGMediaServerSyncPass      int    `json:"bg_mediaserver_sync_passed"`
	BGMediaServerSyncFail      int    `json:"bg_mediaserver_sync_failed"`
}

// DiffFixtures is the exact JSON payload fed to BOTH v2_probe.py and Go.
type DiffFixtures struct {
	MediaPathCases     []DiffMediaPathCase     `json:"media_path_cases"`
	RenameCases        []DiffRenameCase        `json:"rename_cases"`
	WashCases          []DiffWashCase          `json:"wash_cases"`
	BluRayCases        []DiffBluRayCase        `json:"bluray_cases"`
	CompanionCases     []DiffCompanionCase     `json:"companion_cases"`
	TorrentFilterCases []DiffTorrentFilterCase `json:"torrent_filter_cases"`
	ConditionCases     []DiffConditionCase     `json:"condition_cases"`
	DAGCases           []DiffDAGCase           `json:"dag_cases"`
}

type DiffMediaPathCase struct {
	ID    string `json:"id"`
	Mode  string `json:"mode"` // "path" or "title"
	Input string `json:"input"`
}

type DiffMediaPathResult struct {
	Type         string `json:"type"`
	Name         string `json:"name"`
	CNName       string `json:"cn_name"`
	ENName       string `json:"en_name"`
	Year         string `json:"year"`
	BeginSeason  int    `json:"begin_season"`
	EndSeason    int    `json:"end_season"`
	BeginEpisode int    `json:"begin_episode"`
	EndEpisode   int    `json:"end_episode"`
	Resolution   string `json:"resolution"`
	Part         string `json:"part"`
	Season       string `json:"season"`
	Episode      string `json:"episode"`
}

type DiffRenameCase struct {
	ID               string `json:"id"`
	SourcePath       string `json:"source_path"`
	MediaType        string `json:"media_type"`
	Title            string `json:"title"`
	Year             string `json:"year,omitempty"`
	Category         string `json:"category,omitempty"`
	Season           int    `json:"season,omitempty"`
	Episodes         []int  `json:"episodes,omitempty"`
	TMDBID           string `json:"tmdbid,omitempty"`
	IMDBID           string `json:"imdbid,omitempty"`
	MovieTemplate    string `json:"movie_template,omitempty"`
	TVTemplate       string `json:"tv_template,omitempty"`
	ExplicitTemplate string `json:"explicit_template,omitempty"`
}

type DiffRenameResult struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

type DiffWashCase struct {
	ID            string            `json:"id"`
	OverwriteMode string            `json:"overwrite_mode"`
	MediaType     string            `json:"media_type"`
	Title         string            `json:"title,omitempty"`
	Year          string            `json:"year,omitempty"`
	SourceRel     string            `json:"source_rel"`
	SourceContent string            `json:"source_content"`
	TargetRel     string            `json:"target_rel"`
	ExistingFiles map[string]string `json:"existing_files"`
}

type DiffWashResult struct {
	Success        bool     `json:"success"`
	Message        string   `json:"message"`
	SurvivingFiles []string `json:"surviving_files"`
	TargetContent  string   `json:"target_content"`
}

type DiffBluRayCase struct {
	ID    string            `json:"id"`
	Dirs  []string          `json:"dirs"`
	Files map[string]string `json:"files"`
}

type DiffBluRayResult struct {
	IsBluRay bool `json:"is_bluray"`
}

type DiffCompanionCase struct {
	ID            string   `json:"id"`
	VideoFilename string   `json:"video_filename"`
	Candidates    []string `json:"candidates"`
}

type DiffCompanionResult struct {
	Subtitles []string `json:"subtitles"`
	Audios    []string `json:"audios"`
}

type DiffTorrentItem struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	Description          string   `json:"description,omitempty"`
	Labels               []string `json:"labels,omitempty"`
	UploadVolumeFactor   *float64 `json:"uploadvolumefactor,omitempty"`
	DownloadVolumeFactor *float64 `json:"downloadvolumefactor,omitempty"`
	VolumeFactor         string   `json:"volume_factor,omitempty"`
	Size                 float64  `json:"size"`
}

type DiffTorrentFilter struct {
	Size       string `json:"size,omitempty"`
	Include    string `json:"include,omitempty"`
	Exclude    string `json:"exclude,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Effect     string `json:"effect,omitempty"`
}

type DiffTorrentFilterCase struct {
	ID       string            `json:"id"`
	Filter   DiffTorrentFilter `json:"filter"`
	Torrents []DiffTorrentItem `json:"torrents"`
}

type DiffTorrentFilterResult struct {
	KeptIDs []string `json:"kept_ids"`
}

type DiffConditionCase struct {
	ID         string         `json:"id"`
	Expression string         `json:"expression"`
	Context    map[string]any `json:"context"`
}

type DiffConditionResult struct {
	Matched bool   `json:"matched"`
	IsError bool   `json:"is_error"`
	Error   string `json:"error"`
}

type DiffDAGAction struct {
	ID           string         `json:"id"`
	Type         string         `json:"type,omitempty"`
	Name         string         `json:"name,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
	BranchPolicy string         `json:"branch_policy,omitempty"`
	JoinPolicy   string         `json:"join_policy,omitempty"`
	FailPolicy   string         `json:"fail_policy,omitempty"`
}

type DiffDAGFlow struct {
	ID        string         `json:"id"`
	Source    string         `json:"source"`
	Target    string         `json:"target"`
	Condition string         `json:"condition,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

type DiffDAGBehavior struct {
	Success         *bool          `json:"success,omitempty"`
	Message         string         `json:"message,omitempty"`
	Outputs         map[string]any `json:"outputs,omitempty"`
	WorkflowContext map[string]any `json:"workflow_context,omitempty"`
}

type DiffDAGCase struct {
	ID            string                     `json:"id"`
	Actions       []DiffDAGAction            `json:"actions"`
	Flows         []DiffDAGFlow              `json:"flows"`
	Context       map[string]any             `json:"context,omitempty"`
	NodeBehaviors map[string]DiffDAGBehavior `json:"node_behaviors,omitempty"`
}

type DiffDAGResult struct {
	Success    bool              `json:"success"`
	Executed   []string          `json:"executed"`
	NodeStates map[string]string `json:"node_states"`
	Error      string            `json:"error"`
}

type DiffProbeOutput struct {
	OK                   bool                               `json:"ok"`
	Error                string                             `json:"error,omitempty"`
	Traceback            string                             `json:"traceback,omitempty"`
	V2Version            string                             `json:"v2_version,omitempty"`
	PythonVersion        string                             `json:"python_version,omitempty"`
	MediaPathResults     map[string]DiffMediaPathResult     `json:"media_path_results"`
	RenameResults        map[string]DiffRenameResult        `json:"rename_results"`
	WashResults          map[string]DiffWashResult          `json:"wash_results"`
	BluRayResults        map[string]DiffBluRayResult        `json:"bluray_results"`
	CompanionResults     map[string]DiffCompanionResult     `json:"companion_results"`
	TorrentFilterResults map[string]DiffTorrentFilterResult `json:"torrent_filter_results"`
	ConditionResults     map[string]DiffConditionResult     `json:"condition_results"`
	DAGResults           map[string]DiffDAGResult           `json:"dag_results"`
}

func floatPtr(v float64) *float64 { return &v }
func boolPtr(v bool) *bool        { return &v }

// defaultDiffFixtures builds the shared Transfer + Workflow fixture suite fed to
// both Python V2 (v2_probe.py) and Go packages.
func defaultDiffFixtures() DiffFixtures {
	const mb = 1024 * 1024
	return DiffFixtures{
		MediaPathCases: []DiffMediaPathCase{
			{ID: "movie_4k_hdr", Mode: "path", Input: "/downloads/Inception.2010.2160p.UHD.BluRay.x265.HDR.mkv"},
			{ID: "movie_cn_en", Mode: "path", Input: "/downloads/流浪地球2.The.Wandering.Earth.II.2023.2160p.WEB-DL.mkv"},
			{ID: "tv_s01e02", Mode: "path", Input: "/downloads/Breaking.Bad.S01E02.1080p.BluRay.x264.mkv"},
			{ID: "tv_ep_range", Mode: "path", Input: "/downloads/The.Office.S03E01-E02.720p.WEB-DL.mkv"},
			{ID: "tv_parent_season_dir", Mode: "path", Input: "/downloads/Show (2024)/Season 2/E03.mkv"},
			{ID: "tv_parent_cn_bare_ep", Mode: "path", Input: "/downloads/三体 (2023)/Season 1/01.mkv"},
			{ID: "multipart_part1", Mode: "path", Input: "/downloads/Show.S01E01.Part1.1080p.mkv"},
			{ID: "multipart_part2", Mode: "path", Input: "/downloads/Show.S01E01.Part2.1080p.mkv"},
			{ID: "multipart_cd1", Mode: "path", Input: "/downloads/Titanic.1997.CD1.1080p.BluRay.mkv"},
			{ID: "multipart_cd2", Mode: "path", Input: "/downloads/Titanic.1997.CD2.1080p.BluRay.mkv"},
			{ID: "bdmv_disc_dir", Mode: "path", Input: "/downloads/Dune.2021.2160p.UHD.BluRay"},
			{ID: "bdmv_stream_m2ts", Mode: "path", Input: "/downloads/Dune.2021.2160p.UHD.BluRay/BDMV/STREAM/00001.m2ts"},
			{ID: "title_mode_movie", Mode: "title", Input: "Interstellar.2014.1080p.BluRay.x264-GROUP"},
		},
		RenameCases: []DiffRenameCase{
			{
				ID:            "movie_default_4k",
				SourcePath:    "/downloads/Inception.2010.2160p.mkv",
				MediaType:     "电影",
				Title:         "盗梦空间",
				Year:          "2010",
				MovieTemplate: organization.DefaultMovieRenameFormat,
			},
			{
				ID:            "movie_default_multipart_cd1",
				SourcePath:    "/downloads/Titanic.1997.CD1.1080p.mkv",
				MediaType:     "电影",
				Title:         "Titanic",
				Year:          "1997",
				MovieTemplate: organization.DefaultMovieRenameFormat,
			},
			{
				ID:               "movie_custom_template",
				SourcePath:       "/downloads/Dune.2021.2160p.mkv",
				MediaType:        "电影",
				Title:            "Dune",
				Year:             "2021",
				ExplicitTemplate: "{{title}} ({{year}})/{{title}} - {{videoFormat}}{{fileExt}}",
			},
			{
				ID:         "tv_default_single_ep",
				SourcePath: "/downloads/Three.Body.S01E05.1080p.mkv",
				MediaType:  "电视剧",
				Title:      "三体",
				Year:       "2023",
				TVTemplate: organization.DefaultTVRenameFormat,
			},
			{
				ID:         "tv_default_multi_ep",
				SourcePath: "/downloads/The.Office.S03E01-E02.1080p.mkv",
				MediaType:  "电视剧",
				Title:      "The Office",
				Year:       "2005",
				Season:     3,
				Episodes:   []int{1, 2},
				TVTemplate: organization.DefaultTVRenameFormat,
			},
			{
				ID:         "tv_default_multipart_part2",
				SourcePath: "/downloads/Show.S01E01.Part2.1080p.mkv",
				MediaType:  "电视剧",
				Title:      "Show",
				Year:       "2024",
				TVTemplate: organization.DefaultTVRenameFormat,
			},
			{
				ID:               "tv_custom_template",
				SourcePath:       "/downloads/Breaking.Bad.S02E04.1080p.mkv",
				MediaType:        "电视剧",
				Title:            "Breaking Bad",
				Year:             "2008",
				Season:           2,
				Episodes:         []int{4},
				ExplicitTemplate: "{{title}}/S{{season}}/{{title}} {{season_episode}}{{fileExt}}",
			},
		},
		WashCases: []DiffWashCase{
			{
				ID:            "always_preserves_other_version",
				OverwriteMode: "always",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "video-4k-payload",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 1080p.mkv": "old-1080p",
				},
			},
			{
				ID:            "always_overwrites_same_name",
				OverwriteMode: "always",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "new-payload-data",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 2160p.mkv": "old-payload",
				},
			},
			{
				ID:            "size_preserves_other_version",
				OverwriteMode: "size",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "video-4k-payload-larger",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 1080p.mkv": "old-1080p",
				},
			},
			{
				ID:            "size_smaller_does_not_overwrite",
				OverwriteMode: "size",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "tiny",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 2160p.mkv": "much-larger-existing-video-payload",
				},
			},
			{
				ID:            "size_larger_overwrites_same_name",
				OverwriteMode: "size",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "much-larger-incoming-video-payload",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 2160p.mkv": "tiny",
				},
			},
			{
				ID:            "never_rejects_same_name",
				OverwriteMode: "never",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "new-payload",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 2160p.mkv": "existing-payload",
				},
			},
			{
				ID:            "latest_deletes_old_video_keeps_srt_mka_nfo",
				OverwriteMode: "latest",
				MediaType:     "电影",
				Title:         "Inception",
				Year:          "2010",
				SourceRel:     "Inception.2010.2160p.mkv",
				SourceContent: "video-4k-payload",
				TargetRel:     "Inception (2010)/Inception (2010) - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Inception (2010)/Inception (2010) - 1080p.mkv":     "old-1080p",
					"Inception (2010)/Inception (2010) - 1080p.chs.srt": "old-sub",
					"Inception (2010)/Inception (2010) - 1080p.mka":     "old-aud",
					"Inception (2010)/Inception (2010) - 1080p.nfo":     "<movie/>",
				},
			},
			{
				ID:            "latest_preserves_part1_and_part2",
				OverwriteMode: "latest",
				MediaType:     "电视剧",
				Title:         "Show",
				Year:          "2024",
				SourceRel:     "Show.S01E01.Part2.1080p.mkv",
				SourceContent: "part2-payload",
				TargetRel:     "Show (2024)/Season 1/Show - S01E01-Part2 - 1080p.mkv",
				ExistingFiles: map[string]string{
					"Show (2024)/Season 1/Show - S01E01-Part1 - 1080p.mkv": "part1-payload",
				},
			},
			{
				ID:            "latest_preserves_cd1_and_cd2",
				OverwriteMode: "latest",
				MediaType:     "电影",
				Title:         "Titanic",
				Year:          "1997",
				SourceRel:     "Titanic.1997.CD2.1080p.mkv",
				SourceContent: "cd2-payload",
				TargetRel:     "Titanic (1997)/Titanic (1997)-CD2 - 1080p.mkv",
				ExistingFiles: map[string]string{
					"Titanic (1997)/Titanic (1997)-CD1 - 1080p.mkv": "cd1-payload",
				},
			},
			{
				ID:            "latest_tv_preserves_other_episode",
				OverwriteMode: "latest",
				MediaType:     "电视剧",
				Title:         "Show",
				Year:          "2024",
				SourceRel:     "Show.S01E02.2160p.mkv",
				SourceContent: "ep2-payload",
				TargetRel:     "Show (2024)/Season 1/Show - S01E02 - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Show (2024)/Season 1/Show - S01E01 - 1080p.mkv": "ep1-payload",
				},
			},
			{
				ID:            "latest_tv_replaces_same_episode",
				OverwriteMode: "latest",
				MediaType:     "电视剧",
				Title:         "Show",
				Year:          "2024",
				SourceRel:     "Show.S01E01.2160p.mkv",
				SourceContent: "ep1-4k-payload",
				TargetRel:     "Show (2024)/Season 1/Show - S01E01 - 2160p.mkv",
				ExistingFiles: map[string]string{
					"Show (2024)/Season 1/Show - S01E01 - 1080p.mkv": "ep1-1080p-payload",
				},
			},
		},
		BluRayCases: []DiffBluRayCase{
			{
				ID:    "bdmv_and_certificate",
				Dirs:  []string{"BDMV/STREAM", "CERTIFICATE"},
				Files: map[string]string{"BDMV/index.bdmv": "idx", "BDMV/STREAM/00001.m2ts": "stream", "CERTIFICATE/id.bdmv": "cert"},
			},
			{
				ID:    "bdmv_only",
				Dirs:  []string{"BDMV"},
				Files: map[string]string{"BDMV/index.bdmv": "idx"},
			},
			{
				ID:    "certificate_only",
				Dirs:  []string{"CERTIFICATE"},
				Files: map[string]string{"CERTIFICATE/id.bdmv": "cert"},
			},
			{
				ID:    "regular_movie_dir",
				Dirs:  []string{},
				Files: map[string]string{"Inception.2010.2160p.mkv": "video"},
			},
			{
				ID:    "empty_dir",
				Dirs:  []string{},
				Files: map[string]string{},
			},
		},
		CompanionCases: []DiffCompanionCase{
			{
				ID:            "standard_subs_and_mka",
				VideoFilename: "Inception.2010.2160p.mkv",
				Candidates: []string{
					"Inception.2010.2160p.chs.srt",
					"Inception.2010.2160p.ass",
					"Inception.2010.2160p.ssa",
					"Inception.2010.2160p.sup",
					"Inception.2010.2160p.mka",
					"Inception.2010.2160p.nfo",
					"OtherMovie.2010.2160p.srt",
				},
			},
			{
				ID:            "extended_audio_exts",
				VideoFilename: "Inception.2010.2160p.mkv",
				Candidates: []string{
					"Inception.2010.2160p.mka",
					"Inception.2010.2160p.flac",
					"Inception.2010.2160p.ac3",
					"Inception.2010.2160p.aac",
					"Inception.2010.2160p.opus",
				},
			},
			{
				ID:            "prefix_collision_guard",
				VideoFilename: "Show.S01E01.mkv",
				Candidates: []string{
					"Show.S01E01.eng.srt",
					"Show.S01E01.zh-cn.ass",
					"Show.S01E010.srt",
				},
			},
		},
		TorrentFilterCases: []DiffTorrentFilterCase{
			{
				ID:     "size_range_mb_boundaries",
				Filter: DiffTorrentFilter{Size: "500-2000"},
				Torrents: []DiffTorrentItem{
					{ID: "t_100m", Title: "Movie.100MB", Size: 100 * mb},
					{ID: "t_500m", Title: "Movie.500MB", Size: 500 * mb},
					{ID: "t_1000m", Title: "Movie.1000MB", Size: 1000 * mb},
					{ID: "t_2000m", Title: "Movie.2000MB", Size: 2000 * mb},
					{ID: "t_5g", Title: "Movie.5GB", Size: 5 * 1024 * mb},
				},
			},
			{
				ID:     "size_gt_1024mb",
				Filter: DiffTorrentFilter{Size: ">1024"},
				Torrents: []DiffTorrentItem{
					{ID: "t_500m", Title: "Movie.500MB", Size: 500 * mb},
					{ID: "t_1024m", Title: "Movie.1024MB", Size: 1024 * mb},
					{ID: "t_2048m", Title: "Movie.2048MB", Size: 2048 * mb},
				},
			},
			{
				ID:     "size_lt_500mb",
				Filter: DiffTorrentFilter{Size: "<500"},
				Torrents: []DiffTorrentItem{
					{ID: "t_100m", Title: "Movie.100MB", Size: 100 * mb},
					{ID: "t_500m", Title: "Movie.500MB", Size: 500 * mb},
					{ID: "t_600m", Title: "Movie.600MB", Size: 600 * mb},
				},
			},
			{
				ID:     "size_bare_number_5000",
				Filter: DiffTorrentFilter{Size: "5000"},
				Torrents: []DiffTorrentItem{
					{ID: "t_100m", Title: "Movie.100MB", Size: 100 * mb},
					{ID: "t_6000m", Title: "Movie.6000MB", Size: 6000 * mb},
				},
			},
			{
				ID:     "size_whitespace_range",
				Filter: DiffTorrentFilter{Size: " 500 - 2000 "},
				Torrents: []DiffTorrentItem{
					{ID: "t_400m", Title: "Movie.400MB", Size: 400 * mb},
					{ID: "t_1200m", Title: "Movie.1200MB", Size: 1200 * mb},
					{ID: "t_2500m", Title: "Movie.2500MB", Size: 2500 * mb},
				},
			},
			{
				ID:     "include_regex_title_and_desc",
				Filter: DiffTorrentFilter{Include: "HDR|DoVi"},
				Torrents: []DiffTorrentItem{
					{ID: "t_hdr", Title: "Dune.2021.2160p.HDR.mkv", Description: "4K", Size: 2000 * mb},
					{ID: "t_dovi_desc", Title: "Dune.2021.2160p.mkv", Description: "杜比视界 DoVi", Size: 2000 * mb},
					{ID: "t_sdr", Title: "Dune.2021.1080p.SDR.mkv", Description: "普通版", Size: 2000 * mb},
				},
			},
			{
				ID:     "include_labels_and_volume_factor",
				Filter: DiffTorrentFilter{Include: "官方|免费"},
				Torrents: []DiffTorrentItem{
					{ID: "t_label", Title: "Movie.2024.1080p", Description: "普通", Labels: []string{"官方", "中字"}, UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(1), VolumeFactor: "普通", Size: 1000 * mb},
					{ID: "t_free", Title: "Movie.2024.1080p", Description: "普通", Labels: []string{}, UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(0), VolumeFactor: "免费", Size: 1000 * mb},
					{ID: "t_plain", Title: "Movie.2024.1080p", Description: "普通", Labels: []string{}, UploadVolumeFactor: floatPtr(1), DownloadVolumeFactor: floatPtr(1), VolumeFactor: "普通", Size: 1000 * mb},
				},
			},
			{
				ID:     "exclude_regex",
				Filter: DiffTorrentFilter{Exclude: "CAM|TS|枪版"},
				Torrents: []DiffTorrentItem{
					{ID: "t_cam", Title: "Movie.2024.HDCAM.x264", Size: 1000 * mb},
					{ID: "t_ts_desc", Title: "Movie.2024.1080p", Description: "抢先枪版", Size: 1000 * mb},
					{ID: "t_clean", Title: "Movie.2024.1080p.BluRay", Description: "中英字幕", Size: 1000 * mb},
				},
			},
			{
				ID:     "quality_title_only_vs_desc",
				Filter: DiffTorrentFilter{Quality: "WEB-DL|BluRay"},
				Torrents: []DiffTorrentItem{
					{ID: "t_title_bluray", Title: "Movie.2024.1080p.BluRay.x264", Description: "", Size: 1000 * mb},
					{ID: "t_desc_only_bluray", Title: "Movie.2024.1080p.HDTV.x264", Description: "BluRay source", Size: 1000 * mb},
					{ID: "t_none", Title: "Movie.2024.1080p.HDTV.x264", Description: "TV rip", Size: 1000 * mb},
				},
			},
			{
				ID:     "resolution_and_effect",
				Filter: DiffTorrentFilter{Resolution: "2160p|4K", Effect: "HDR|DV"},
				Torrents: []DiffTorrentItem{
					{ID: "t_match", Title: "Movie.2024.2160p.WEB-DL.HDR10", Size: 3000 * mb},
					{ID: "t_no_effect", Title: "Movie.2024.2160p.WEB-DL.SDR", Size: 3000 * mb},
					{ID: "t_wrong_res", Title: "Movie.2024.1080p.WEB-DL.HDR", Size: 3000 * mb},
				},
			},
			{
				ID: "combined_filters",
				Filter: DiffTorrentFilter{
					Size:       "500-5000",
					Resolution: "1080p|2160p",
					Include:    "x265|HEVC",
					Exclude:    "REMUX",
				},
				Torrents: []DiffTorrentItem{
					{ID: "t_keep", Title: "Movie.2024.2160p.WEB-DL.HEVC", Size: 2500 * mb},
					{ID: "t_remux", Title: "Movie.2024.2160p.REMUX.HEVC", Size: 2500 * mb},
					{ID: "t_too_big", Title: "Movie.2024.2160p.WEB-DL.x265", Size: 6000 * mb},
					{ID: "t_x264", Title: "Movie.2024.1080p.WEB-DL.x264", Size: 1500 * mb},
				},
			},
		},
		ConditionCases: []DiffConditionCase{
			{
				ID:         "empty_condition",
				Expression: "",
				Context:    map[string]any{},
			},
			{
				ID:         "bool_symbols_and_or",
				Expression: "torrents.count > 0 && (workflow_context.enabled == true || false)",
				Context: map[string]any{
					"torrents":         []any{map[string]any{"title": "A"}, map[string]any{"title": "B"}},
					"workflow_context": map[string]any{"enabled": true},
				},
			},
			{
				ID:         "python_not_and",
				Expression: "not (medias.count > 0) and torrents.count == 2",
				Context: map[string]any{
					"torrents": []any{map[string]any{"title": "A"}, map[string]any{"title": "B"}},
					"medias":   []any{},
				},
			},
			{
				ID:         "chained_comparison_true",
				Expression: "1 <= torrents.count < 5",
				Context: map[string]any{
					"torrents": []any{map[string]any{"title": "A"}, map[string]any{"title": "B"}},
				},
			},
			{
				ID:         "chained_comparison_false",
				Expression: "5 <= torrents.count < 10",
				Context: map[string]any{
					"torrents": []any{map[string]any{"title": "A"}, map[string]any{"title": "B"}},
				},
			},
			{
				ID:         "in_and_not_in",
				Expression: "'4k' in workflow_context.tags and 'cam' not in workflow_context.tags",
				Context: map[string]any{
					"workflow_context": map[string]any{"tags": []any{"4k", "hdr"}},
				},
			},
			{
				ID:         "subscript_and_attr",
				Expression: "torrents[0].title == 'A' and node_outputs.n1.status == 'ok'",
				Context: map[string]any{
					"torrents":     []any{map[string]any{"title": "A"}},
					"node_outputs": map[string]any{"n1": map[string]any{"status": "ok"}},
				},
			},
			{
				ID:         "direct_node_output_name",
				Expression: "n1.count_val >= 3",
				Context: map[string]any{
					"node_outputs": map[string]any{"n1": map[string]any{"count_val": 3}},
				},
			},
			{
				ID:         "last_outputs_access",
				Expression: "last.passed == true",
				Context: map[string]any{
					"runtime_state": map[string]any{"last_outputs": map[string]any{"passed": true}},
				},
			},
			{
				ID:         "none_and_null_check",
				Expression: "workflow_context.missing == none and workflow_context.missing == null",
				Context: map[string]any{
					"workflow_context": map[string]any{},
				},
			},
			{
				ID:         "unknown_variable_error",
				Expression: "does_not_exist == 1",
				Context:    map[string]any{},
			},
			{
				ID:         "syntax_error",
				Expression: "torrents.count >",
				Context:    map[string]any{},
			},
		},
		DAGCases: []DiffDAGCase{
			{
				ID: "exclusive_branch_any_success_join",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Start", BranchPolicy: "exclusive"},
					{ID: "b1", Name: "High"},
					{ID: "b2", Name: "Mid"},
					{ID: "join", Name: "Join", JoinPolicy: "any_success"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "b1", Condition: "workflow_context.score >= 8"},
					{ID: "f2", Source: "a", Target: "b2", Condition: "workflow_context.score >= 5"},
					{ID: "f3", Source: "b1", Target: "join"},
					{ID: "f4", Source: "b2", Target: "join"},
				},
				Context: map[string]any{
					"workflow_context": map[string]any{"score": 9},
				},
			},
			{
				ID: "parallel_branch_all_success_join",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Start", BranchPolicy: "parallel"},
					{ID: "b1", Name: "Left"},
					{ID: "b2", Name: "Right"},
					{ID: "join", Name: "Join", JoinPolicy: "all_success"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "b1", Condition: "workflow_context.score >= 8"},
					{ID: "f2", Source: "a", Target: "b2", Condition: "workflow_context.score >= 5"},
					{ID: "f3", Source: "b1", Target: "join"},
					{ID: "f4", Source: "b2", Target: "join"},
				},
				Context: map[string]any{
					"workflow_context": map[string]any{"score": 9},
				},
			},
			{
				ID: "all_success_skips_when_branch_unmatched",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Start"},
					{ID: "b1", Name: "Matched"},
					{ID: "b2", Name: "Unmatched"},
					{ID: "join", Name: "Join", JoinPolicy: "all_success"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "b1", Condition: "workflow_context.score >= 8"},
					{ID: "f2", Source: "a", Target: "b2", Condition: "workflow_context.score >= 20"},
					{ID: "f3", Source: "b1", Target: "join"},
					{ID: "f4", Source: "b2", Target: "join"},
				},
				Context: map[string]any{
					"workflow_context": map[string]any{"score": 9},
				},
			},
			{
				ID: "all_done_runs_after_branch_skip",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Start"},
					{ID: "b1", Name: "Matched"},
					{ID: "b2", Name: "Unmatched"},
					{ID: "join", Name: "Join", JoinPolicy: "all_done"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "b1", Condition: "workflow_context.score >= 8"},
					{ID: "f2", Source: "a", Target: "b2", Condition: "workflow_context.score >= 20"},
					{ID: "f3", Source: "b1", Target: "join"},
					{ID: "f4", Source: "b2", Target: "join"},
				},
				Context: map[string]any{
					"workflow_context": map[string]any{"score": 9},
				},
			},
			{
				ID: "fail_fast_join_skips_on_upstream_failure",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Start"},
					{ID: "b1", Name: "FailBranch", FailPolicy: "continue"},
					{ID: "b2", Name: "OkBranch"},
					{ID: "join", Name: "Join", JoinPolicy: "fail_fast"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "b1"},
					{ID: "f2", Source: "a", Target: "b2"},
					{ID: "f3", Source: "b1", Target: "join"},
					{ID: "f4", Source: "b2", Target: "join"},
				},
				NodeBehaviors: map[string]DiffDAGBehavior{
					"b1": {Success: boolPtr(false), Message: "boom"},
				},
			},
			{
				ID: "dynamic_context_routing",
				Actions: []DiffDAGAction{
					{ID: "a", Name: "Router"},
					{ID: "fast", Name: "Fast"},
					{ID: "slow", Name: "Slow"},
				},
				Flows: []DiffDAGFlow{
					{ID: "f1", Source: "a", Target: "fast", Condition: "workflow_context.route == 'fast'"},
					{ID: "f2", Source: "a", Target: "slow", Condition: "workflow_context.route == 'slow'"},
				},
				NodeBehaviors: map[string]DiffDAGBehavior{
					"a": {WorkflowContext: map[string]any{"route": "fast"}},
				},
			},
		},
	}
}

// runGoDifferential executes the exact same DiffFixtures against Go packages.
func runGoDifferential(fixtures DiffFixtures) (DiffProbeOutput, error) {
	out := DiffProbeOutput{
		OK:                   true,
		MediaPathResults:     make(map[string]DiffMediaPathResult, len(fixtures.MediaPathCases)),
		RenameResults:        make(map[string]DiffRenameResult, len(fixtures.RenameCases)),
		WashResults:          make(map[string]DiffWashResult, len(fixtures.WashCases)),
		BluRayResults:        make(map[string]DiffBluRayResult, len(fixtures.BluRayCases)),
		CompanionResults:     make(map[string]DiffCompanionResult, len(fixtures.CompanionCases)),
		TorrentFilterResults: make(map[string]DiffTorrentFilterResult, len(fixtures.TorrentFilterCases)),
		ConditionResults:     make(map[string]DiffConditionResult, len(fixtures.ConditionCases)),
		DAGResults:           make(map[string]DiffDAGResult, len(fixtures.DAGCases)),
	}

	// 1. Media Path Recognition
	for _, c := range fixtures.MediaPathCases {
		var parsed media.ParseResult
		if c.Mode == "title" {
			parsed = media.Parse(c.Input, media.Options{DisableGlobalDefaults: true})
		} else {
			parsed = media.ParsePath(c.Input, media.Options{DisableGlobalDefaults: true})
		}
		out.MediaPathResults[c.ID] = DiffMediaPathResult{
			Type:         string(parsed.Type),
			Name:         parsed.Name(),
			CNName:       parsed.ChineseName,
			ENName:       parsed.EnglishName,
			Year:         parsed.Year,
			BeginSeason:  parsed.BeginSeason,
			EndSeason:    parsed.EndSeason,
			BeginEpisode: parsed.BeginEpisode,
			EndEpisode:   parsed.EndEpisode,
			Resolution:   parsed.Resolution,
			Part:         parsed.Part,
			Season:       parsed.Season(),
			Episode:      parsed.Episode(),
		}
	}

	// 2. Rename Path Rendering
	for _, c := range fixtures.RenameCases {
		rel, err := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath:       c.SourcePath,
			MediaType:        c.MediaType,
			Title:            c.Title,
			Year:             c.Year,
			Category:         c.Category,
			Season:           c.Season,
			Episodes:         c.Episodes,
			TMDBID:           c.TMDBID,
			IMDBID:           c.IMDBID,
			ExplicitTemplate: c.ExplicitTemplate,
		}, organization.NamingTemplates{
			Movie: c.MovieTemplate,
			TV:    c.TVTemplate,
		})
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		out.RenameResults[c.ID] = DiffRenameResult{Path: rel, Error: errStr}
	}

	// 3. Wash / Replace Behavior
	for _, c := range fixtures.WashCases {
		tmpDir, err := os.MkdirTemp("", "go-diff-wash-"+c.ID+"-*")
		if err != nil {
			return out, err
		}
		dlRoot := filepath.Join(tmpDir, "downloads")
		libRoot := filepath.Join(tmpDir, "library")
		srcFile := filepath.Join(dlRoot, filepath.FromSlash(c.SourceRel))
		mustMkWrite(srcFile, c.SourceContent)
		for relPath, body := range c.ExistingFiles {
			mustMkWrite(filepath.Join(libRoot, filepath.FromSlash(relPath)), body)
		}
		targetFile := filepath.Join(libRoot, filepath.FromSlash(c.TargetRel))
		_, xferErr := organization.ExecuteLocalTransfer(context.Background(), organization.TransferRequest{
			EntryPoint:    "diff_parity",
			SourcePath:    srcFile,
			SourceRoot:    dlRoot,
			TargetPath:    targetFile,
			TargetRoot:    libRoot,
			Mode:          organizer.Copy,
			OverwriteMode: c.OverwriteMode,
		})
		surviving := listRelativeFiles(libRoot)
		targetContent := ""
		if rawBytes, readErr := os.ReadFile(targetFile); readErr == nil {
			targetContent = string(rawBytes)
		}
		_ = os.RemoveAll(tmpDir)
		msg := ""
		if xferErr != nil {
			msg = xferErr.Error()
		}
		out.WashResults[c.ID] = DiffWashResult{
			Success:        xferErr == nil,
			Message:        msg,
			SurvivingFiles: surviving,
			TargetContent:  targetContent,
		}
	}

	// 4. Blu-ray BDMV Directory Detection
	for _, c := range fixtures.BluRayCases {
		tmpDir, err := os.MkdirTemp("", "go-diff-bluray-"+c.ID+"-*")
		if err != nil {
			return out, err
		}
		for _, d := range c.Dirs {
			_ = os.MkdirAll(filepath.Join(tmpDir, filepath.FromSlash(d)), 0o755)
		}
		for relF, body := range c.Files {
			mustMkWrite(filepath.Join(tmpDir, filepath.FromSlash(relF)), body)
		}
		isBD := organization.IsBluRayDir(tmpDir)
		_ = os.RemoveAll(tmpDir)
		out.BluRayResults[c.ID] = DiffBluRayResult{IsBluRay: isBD}
	}

	// 5. Companion Subtitle & Audio Discovery
	for _, c := range fixtures.CompanionCases {
		tmpDir, err := os.MkdirTemp("", "go-diff-comp-"+c.ID+"-*")
		if err != nil {
			return out, err
		}
		srcDir := filepath.Join(tmpDir, "src")
		dstDir := filepath.Join(tmpDir, "dst")
		videoSrc := filepath.Join(srcDir, c.VideoFilename)
		videoDst := filepath.Join(dstDir, c.VideoFilename)
		mustMkWrite(videoSrc, "video")
		for _, cand := range c.Candidates {
			mustMkWrite(filepath.Join(srcDir, cand), "extra")
		}
		companions := organization.FindCompanionFiles(videoSrc, videoDst)
		var subs, auds []string
		for _, comp := range companions {
			base := filepath.Base(comp.SourcePath)
			switch comp.Kind {
			case organization.CompanionSubtitle:
				subs = append(subs, base)
			case organization.CompanionAudio:
				auds = append(auds, base)
			}
		}
		sort.Strings(subs)
		sort.Strings(auds)
		if subs == nil {
			subs = []string{}
		}
		if auds == nil {
			auds = []string{}
		}
		_ = os.RemoveAll(tmpDir)
		out.CompanionResults[c.ID] = DiffCompanionResult{Subtitles: subs, Audios: auds}
	}

	// 6. Torrent Filtering (FilterTorrentsAction)
	reg := workflow.NewRegistry(nil)
	for _, c := range fixtures.TorrentFilterCases {
		actx := workflow.NewActionContext()
		torrents := make([]any, 0, len(c.Torrents))
		for _, ti := range c.Torrents {
			m := map[string]any{
				"id":          ti.ID,
				"title":       ti.Title,
				"description": ti.Description,
				"size":        ti.Size,
			}
			if len(ti.Labels) > 0 {
				m["labels"] = ti.Labels
			}
			if ti.VolumeFactor != "" {
				m["volume_factor"] = ti.VolumeFactor
			}
			if ti.UploadVolumeFactor != nil {
				m["uploadvolumefactor"] = *ti.UploadVolumeFactor
			}
			if ti.DownloadVolumeFactor != nil {
				m["downloadvolumefactor"] = *ti.DownloadVolumeFactor
			}
			torrents = append(torrents, m)
		}
		actx.Torrents = torrents

		data := map[string]any{}
		if c.Filter.Size != "" {
			data["size"] = c.Filter.Size
		}
		if c.Filter.Include != "" {
			data["include"] = c.Filter.Include
		}
		if c.Filter.Exclude != "" {
			data["exclude"] = c.Filter.Exclude
		}
		if c.Filter.Quality != "" {
			data["quality"] = c.Filter.Quality
		}
		if c.Filter.Resolution != "" {
			data["resolution"] = c.Filter.Resolution
		}
		if c.Filter.Effect != "" {
			data["effect"] = c.Filter.Effect
		}

		res := reg.ExecuteAction(context.Background(), 1, workflow.Action{
			ID:   "filter-" + c.ID,
			Type: "FilterTorrentsAction",
			Data: data,
		}, actx)
		kept := []string{}
		if res.Success && res.Context != nil {
			for _, item := range res.Context.Torrents {
				if m, ok := item.(map[string]any); ok {
					if id, ok := m["id"].(string); ok {
						kept = append(kept, id)
					}
				}
			}
		}
		out.TorrentFilterResults[c.ID] = DiffTorrentFilterResult{KeptIDs: kept}
	}

	// 7. Workflow Condition Evaluation
	for _, c := range fixtures.ConditionCases {
		actx := buildGoActionContext(c.Context)
		matched, err := workflow.EvaluateCondition(c.Expression, actx)
		if err != nil {
			out.ConditionResults[c.ID] = DiffConditionResult{Matched: false, IsError: true, Error: err.Error()}
		} else {
			out.ConditionResults[c.ID] = DiffConditionResult{Matched: matched, IsError: false}
		}
	}

	// 8. Workflow DAG Branching & Joins
	for idx, c := range fixtures.DAGCases {
		var mu sync.Mutex
		executed := []string{}
		dagReg := workflow.NewRegistry(nil)
		dagReg.MustRegister(probeActionHandler{
			behaviors: c.NodeBehaviors,
			onExec: func(id string) {
				mu.Lock()
				executed = append(executed, id)
				mu.Unlock()
			},
		})
		actions := make([]workflow.Action, 0, len(c.Actions))
		for _, a := range c.Actions {
			actType := a.Type
			if actType == "" {
				actType = "ProbeAction"
			}
			actName := a.Name
			if actName == "" {
				actName = a.ID
			}
			actions = append(actions, workflow.Action{
				ID:           a.ID,
				Type:         actType,
				Name:         actName,
				Data:         a.Data,
				BranchPolicy: a.BranchPolicy,
				JoinPolicy:   a.JoinPolicy,
				FailPolicy:   a.FailPolicy,
			})
		}
		flows := make([]workflow.ActionFlow, 0, len(c.Flows))
		for _, f := range c.Flows {
			flows = append(flows, workflow.ActionFlow{
				ID:        f.ID,
				Source:    f.Source,
				Target:    f.Target,
				Condition: f.Condition,
				Data:      f.Data,
			})
		}
		wf := workflow.Workflow{
			ID:      9100 + idx + 1,
			Name:    "diff-dag-" + c.ID,
			Actions: actions,
			Flows:   flows,
		}
		exec := workflow.NewWorkflowExecutor(&wf, dagReg)
		exec.SetMaxWorkers(1)
		if c.Context != nil {
			exec.SetContext(buildGoActionContext(c.Context))
		}
		res := exec.Execute(context.Background())

		nodeStates := make(map[string]string, len(c.Actions))
		for _, a := range c.Actions {
			if st, ok := res.State.NodeState(a.ID); ok && st != "" {
				nodeStates[a.ID] = st
			} else {
				nodeStates[a.ID] = "pending"
			}
		}
		out.DAGResults[c.ID] = DiffDAGResult{
			Success:    res.Success,
			Executed:   executed,
			NodeStates: nodeStates,
			Error:      res.Message,
		}
	}

	return out, nil
}

type probeActionHandler struct {
	behaviors map[string]DiffDAGBehavior
	onExec    func(id string)
}

func (p probeActionHandler) Type() string                      { return "ProbeAction" }
func (p probeActionHandler) Name() string                      { return "ProbeAction" }
func (p probeActionHandler) Description() string               { return "Differential probe action" }
func (p probeActionHandler) Contract() workflow.ActionContract { return workflow.ActionContract{} }
func (p probeActionHandler) Data() map[string]any              { return map[string]any{} }
func (p probeActionHandler) Execute(env *workflow.ActionEnv) workflow.ActionResult {
	env.EnsureContext()
	if p.onExec != nil {
		p.onExec(env.Action.ID)
	}
	beh := p.behaviors[env.Action.ID]
	ok := true
	if beh.Success != nil {
		ok = *beh.Success
	}
	for k, v := range beh.WorkflowContext {
		env.Context.WorkflowContext[k] = v
	}
	msg := beh.Message
	if msg == "" {
		if ok {
			msg = "ok"
		} else {
			msg = "forced failure"
		}
	}
	return workflow.ActionResult{
		Success:    ok,
		Message:    msg,
		Context:    env.Context,
		Outputs:    beh.Outputs,
		NextPolicy: workflow.PolicyDone,
	}
}

func buildGoActionContext(raw map[string]any) *workflow.ActionContext {
	actx := workflow.NewActionContext()
	if raw == nil {
		return actx
	}
	if v, ok := raw["torrents"].([]any); ok {
		actx.Torrents = v
	}
	if v, ok := raw["medias"].([]any); ok {
		actx.Medias = v
	}
	if v, ok := raw["downloads"].([]any); ok {
		actx.Downloads = v
	}
	if v, ok := raw["fileitems"].([]any); ok {
		actx.FileItems = v
	}
	if v, ok := raw["workflow_context"].(map[string]any); ok {
		for k, val := range v {
			actx.WorkflowContext[k] = val
		}
	}
	if v, ok := raw["node_outputs"].(map[string]any); ok {
		for k, val := range v {
			if m, ok := val.(map[string]any); ok {
				actx.NodeOutputs[k] = m
			}
		}
	}
	if v, ok := raw["runtime_state"].(map[string]any); ok {
		for k, val := range v {
			actx.RuntimeState[k] = val
		}
	}
	if v, ok := raw["artifacts"].(map[string]any); ok {
		for k, val := range v {
			actx.Artifacts[k] = val
		}
	}
	return actx
}

func listRelativeFiles(root string) []string {
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	if files == nil {
		return []string{}
	}
	return files
}

// detectV2Root resolves the local moviepilot_v2 checkout path from the explicit
// CLI flag, V2_PARITY_ROOT env var, or a sibling ../moviepilot_v2 directory.
func detectV2Root(repoRoot, explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if env := strings.TrimSpace(os.Getenv("V2_PARITY_ROOT")); env != "" {
		return env
	}
	absRepo, err := filepath.Abs(repoRoot)
	if err != nil {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(absRepo), "moviepilot_v2")
	if info, statErr := os.Stat(filepath.Join(candidate, "app", "schemas", "types.py")); statErr == nil && !info.IsDir() {
		return candidate
	}
	return ""
}

// resolveV2Python locates a working Python interpreter capable of running v2_probe.py.
func resolveV2Python(v2Root, explicitPython string) (string, error) {
	candidates := []string{}
	if strings.TrimSpace(explicitPython) != "" {
		candidates = append(candidates, strings.TrimSpace(explicitPython))
	}
	if envPy := strings.TrimSpace(os.Getenv("V2_PARITY_PYTHON")); envPy != "" {
		candidates = append(candidates, envPy)
	}
	if strings.TrimSpace(v2Root) != "" {
		if runtime.GOOS == "windows" {
			candidates = append(candidates,
				filepath.Join(v2Root, ".venv", "Scripts", "python.exe"),
				filepath.Join(v2Root, "venv", "Scripts", "python.exe"),
			)
		} else {
			candidates = append(candidates,
				filepath.Join(v2Root, ".venv", "bin", "python"),
				filepath.Join(v2Root, "venv", "bin", "python"),
			)
		}
	}
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			candidates = append(candidates, filepath.Join(localAppData, "moviepilot-v2-parity-venv", "Scripts", "python.exe"))
		}
	} else {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".local", "share", "moviepilot-v2-parity-venv", "bin", "python"))
		}
	}
	for _, name := range []string{"python3", "python"} {
		if found, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, found)
		}
	}

	seen := map[string]struct{}{}
	var tried []string
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if _, dup := seen[cand]; dup {
			continue
		}
		seen[cand] = struct{}{}
		if info, err := os.Stat(cand); err != nil || info.IsDir() {
			continue
		}
		// Reject Windows Store stub or broken binaries by checking --version.
		cmd := exec.Command(cand, "--version")
		out, err := cmd.CombinedOutput()
		if err == nil && strings.Contains(string(out), "Python 3.") {
			return cand, nil
		}
		tried = append(tried, fmt.Sprintf("%s (%v)", cand, err))
	}
	return "", fmt.Errorf("no working Python 3 interpreter found (tried: %s); set -v2-python or V2_PARITY_PYTHON or create %%LOCALAPPDATA%%/moviepilot-v2-parity-venv", strings.Join(tried, ", "))
}

// runPythonV2Probe executes tools/v2-parity/v2_probe.py against a real V2 checkout.
func runPythonV2Probe(repoRoot, v2Root, pythonPath string, fixtures DiffFixtures) (DiffProbeOutput, string, error) {
	probeScript := filepath.Join(repoRoot, "tools", "v2-parity", "v2_probe.py")
	if _, err := os.Stat(probeScript); err != nil {
		return DiffProbeOutput{}, "", fmt.Errorf("v2_probe.py not found at %s: %w", probeScript, err)
	}
	resolvedPy, err := resolveV2Python(v2Root, pythonPath)
	if err != nil {
		return DiffProbeOutput{}, "", err
	}
	inputJSON, err := json.Marshal(fixtures)
	if err != nil {
		return DiffProbeOutput{}, resolvedPy, fmt.Errorf("marshal diff fixtures: %w", err)
	}

	cmd := exec.Command(resolvedPy, probeScript, "--v2-root", v2Root)
	cmd.Stdin = bytes.NewReader(inputJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp DiffProbeOutput
	if len(bytes.TrimSpace(stdout.Bytes())) > 0 {
		if unmarshalErr := json.Unmarshal(stdout.Bytes(), &resp); unmarshalErr != nil {
			return DiffProbeOutput{}, resolvedPy, fmt.Errorf("decode v2_probe output: %w (runErr=%v, stderr=%s, stdout=%s)", unmarshalErr, runErr, strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()))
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
		return resp, resolvedPy, fmt.Errorf("v2_probe.py failed using %s: %s", resolvedPy, detail)
	}
	return resp, resolvedPy, nil
}

// evaluateDifferentialParity runs the two-sided V2-vs-Go differential suite when
// v2Root is provided (or fails if requireV2 is true and V2 cannot be executed).
func evaluateDifferentialParity(
	repoRoot string,
	v2Root string,
	pythonPath string,
	requireV2 bool,
	addResult func(domain, item string, ok bool, detail string),
) (DifferentialSummary, error) {
	summary := DifferentialSummary{V2Root: strings.TrimSpace(v2Root)}
	if summary.V2Root == "" {
		summary.SkippedReason = "v2-root not provided"
		if requireV2 {
			return summary, errors.New("-require-v2 set, but -v2-root was not provided")
		}
		return summary, nil
	}
	if info, err := os.Stat(summary.V2Root); err != nil || !info.IsDir() {
		summary.SkippedReason = fmt.Sprintf("v2-root unavailable: %s", summary.V2Root)
		if requireV2 {
			return summary, fmt.Errorf("-require-v2 set, but v2-root is not a readable directory: %s", summary.V2Root)
		}
		return summary, nil
	}

	fixtures := defaultDiffFixtures()
	v2Out, resolvedPy, probeErr := runPythonV2Probe(repoRoot, summary.V2Root, pythonPath, fixtures)
	summary.PythonPath = resolvedPy
	if probeErr != nil {
		summary.SkippedReason = probeErr.Error()
		if requireV2 {
			return summary, probeErr
		}
		return summary, nil
	}

	goOut, goErr := runGoDifferential(fixtures)
	if goErr != nil {
		return summary, fmt.Errorf("run Go differential fixtures: %w", goErr)
	}

	summary.Ran = true
	summary.V2Version = v2Out.V2Version
	summary.PythonVersion = v2Out.PythonVersion

	record := func(domain, item string, ok bool, detail string) {
		summary.TotalCases++
		if ok {
			summary.PassedCases++
		} else {
			summary.FailedCases++
		}
		switch domain {
		case "diff_transfer":
			summary.TransferTotal++
			if ok {
				summary.TransferPass++
			} else {
				summary.TransferFail++
			}
		case "diff_workflow":
			summary.WorkflowTotal++
			if ok {
				summary.WorkflowPass++
			} else {
				summary.WorkflowFail++
			}
		}
		addResult(domain, item, ok, detail)
	}

	// ---- diff_transfer: 1. Media Path Recognition ----
	for _, c := range fixtures.MediaPathCases {
		v2Res := v2Out.MediaPathResults[c.ID]
		goRes := goOut.MediaPathResults[c.ID]
		diffs := diffMediaPath(v2Res, goRes)
		record("diff_transfer", "media_path:"+c.ID, len(diffs) == 0, strings.Join(diffs, "; "))
	}

	// ---- diff_transfer: 2. Target Rename Path Rendering ----
	for _, c := range fixtures.RenameCases {
		v2Res := v2Out.RenameResults[c.ID]
		goRes := goOut.RenameResults[c.ID]
		ok := (v2Res.Error == "") == (goRes.Error == "") && v2Res.Path == goRes.Path
		detail := fmt.Sprintf("V2=(path=%q err=%q) vs Go=(path=%q err=%q)", v2Res.Path, v2Res.Error, goRes.Path, goRes.Error)
		record("diff_transfer", "rename:"+c.ID, ok, detail)
	}

	// ---- diff_transfer: 3. Wash / Replace Behavior ----
	for _, c := range fixtures.WashCases {
		v2Res := v2Out.WashResults[c.ID]
		goRes := goOut.WashResults[c.ID]
		ok := v2Res.Success == goRes.Success &&
			v2Res.TargetContent == goRes.TargetContent &&
			reflect.DeepEqual(v2Res.SurvivingFiles, goRes.SurvivingFiles)
		detail := fmt.Sprintf("V2=(success=%v content=%q files=%v msg=%q) vs Go=(success=%v content=%q files=%v msg=%q)",
			v2Res.Success, v2Res.TargetContent, v2Res.SurvivingFiles, v2Res.Message,
			goRes.Success, goRes.TargetContent, goRes.SurvivingFiles, goRes.Message)
		record("diff_transfer", "wash:"+c.ID, ok, detail)
	}

	// ---- diff_transfer: 4. Blu-ray BDMV Directory Detection ----
	for _, c := range fixtures.BluRayCases {
		v2Res := v2Out.BluRayResults[c.ID]
		goRes := goOut.BluRayResults[c.ID]
		ok := v2Res.IsBluRay == goRes.IsBluRay
		detail := fmt.Sprintf("V2=(is_bluray=%v) vs Go=(is_bluray=%v)", v2Res.IsBluRay, goRes.IsBluRay)
		record("diff_transfer", "bluray:"+c.ID, ok, detail)
	}

	// ---- diff_transfer: 5. Companion Subtitle & Audio Discovery ----
	for _, c := range fixtures.CompanionCases {
		v2Res := v2Out.CompanionResults[c.ID]
		goRes := goOut.CompanionResults[c.ID]
		ok := reflect.DeepEqual(v2Res.Subtitles, goRes.Subtitles) && reflect.DeepEqual(v2Res.Audios, goRes.Audios)
		detail := fmt.Sprintf("V2=(subs=%v audios=%v) vs Go=(subs=%v audios=%v)",
			v2Res.Subtitles, v2Res.Audios, goRes.Subtitles, goRes.Audios)
		record("diff_transfer", "companion:"+c.ID, ok, detail)
	}

	// ---- diff_workflow: 6. Torrent Filtering ----
	for _, c := range fixtures.TorrentFilterCases {
		v2Res := v2Out.TorrentFilterResults[c.ID]
		goRes := goOut.TorrentFilterResults[c.ID]
		ok := reflect.DeepEqual(v2Res.KeptIDs, goRes.KeptIDs)
		detail := fmt.Sprintf("V2=(kept=%v) vs Go=(kept=%v)", v2Res.KeptIDs, goRes.KeptIDs)
		record("diff_workflow", "torrent_filter:"+c.ID, ok, detail)
	}

	// ---- diff_workflow: 7. Condition Evaluation ----
	for _, c := range fixtures.ConditionCases {
		v2Res := v2Out.ConditionResults[c.ID]
		goRes := goOut.ConditionResults[c.ID]
		ok := v2Res.IsError == goRes.IsError && (v2Res.IsError || v2Res.Matched == goRes.Matched)
		detail := fmt.Sprintf("V2=(matched=%v is_err=%v err=%q) vs Go=(matched=%v is_err=%v err=%q)",
			v2Res.Matched, v2Res.IsError, v2Res.Error, goRes.Matched, goRes.IsError, goRes.Error)
		record("diff_workflow", "condition:"+c.ID, ok, detail)
	}

	// ---- diff_workflow: 8. DAG Branching & Joins ----
	for _, c := range fixtures.DAGCases {
		v2Res := v2Out.DAGResults[c.ID]
		goRes := goOut.DAGResults[c.ID]
		v2Exec := sortedCopy(v2Res.Executed)
		goExec := sortedCopy(goRes.Executed)
		ok := v2Res.Success == goRes.Success &&
			reflect.DeepEqual(v2Exec, goExec) &&
			reflect.DeepEqual(v2Res.NodeStates, goRes.NodeStates)
		detail := fmt.Sprintf("V2=(success=%v executed=%v states=%v) vs Go=(success=%v executed=%v states=%v)",
			v2Res.Success, v2Res.Executed, v2Res.NodeStates, goRes.Success, goRes.Executed, goRes.NodeStates)
		record("diff_workflow", "dag:"+c.ID, ok, detail)
	}

	return summary, nil
}

func diffMediaPath(v2, g DiffMediaPathResult) []string {
	var diffs []string
	cmpStr := func(field, a, b string) {
		if a != b {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%q vs Go=%q", field, a, b))
		}
	}
	cmpInt := func(field string, a, b int) {
		if a != b {
			diffs = append(diffs, fmt.Sprintf("%s: V2=%d vs Go=%d", field, a, b))
		}
	}
	cmpStr("type", v2.Type, g.Type)
	cmpStr("name", v2.Name, g.Name)
	cmpStr("year", v2.Year, g.Year)
	cmpInt("begin_season", v2.BeginSeason, g.BeginSeason)
	cmpInt("end_season", v2.EndSeason, g.EndSeason)
	cmpInt("begin_episode", v2.BeginEpisode, g.BeginEpisode)
	cmpInt("end_episode", v2.EndEpisode, g.EndEpisode)
	cmpStr("resolution", v2.Resolution, g.Resolution)
	cmpStr("part", v2.Part, g.Part)
	cmpStr("season", v2.Season, g.Season)
	cmpStr("episode", v2.Episode, g.Episode)
	return diffs
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	if out == nil {
		return []string{}
	}
	return out
}
