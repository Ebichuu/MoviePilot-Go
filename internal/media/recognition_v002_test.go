package media

import (
	"reflect"
	"testing"
)

// TestRecognitionV002 ports the 11 V3/Neo recognition regression test cases into Go.
func TestRecognitionV002(t *testing.T) {
	t.Parallel()

	t.Run("1_explicit_SxxEyy_overrides_bare_digit", func(t *testing.T) {
		res := Parse("Mobile.Suit.Gundam.00.S01E01.2007.1080p.BluRay.x265.FLAC.2.0-FROGE", Options{DisableGlobalDefaults: true})
		if res.BeginSeason != 1 || res.BeginEpisode != 1 || res.EndEpisode != 0 {
			t.Fatalf("got S%d E%d-%d, want S1 E1-0", res.BeginSeason, res.BeginEpisode, res.EndEpisode)
		}
	})

	t.Run("2_crc32_8hex_not_episode", func(t *testing.T) {
		titles := []string{
			"[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)[B7858E21].mkv",
			"[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)(B7858E21).mkv",
			"[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)【B7858E21】.mkv",
			"Show.2026.1080p.BD.FLAC.B7858E21.mkv",
			"Another.Show.2026.1080p.WEB-DL.[A1F2E005].mkv",
		}
		for _, title := range titles {
			res := Parse(title, Options{DisableGlobalDefaults: true})
			if res.BeginEpisode != 0 || res.BeginSeason != 0 {
				t.Fatalf("%q: got S%d E%d, want S0 E0", title, res.BeginSeason, res.BeginEpisode)
			}
		}
		epRes := Parse("Show S01E21 [B7858E21].mkv", Options{DisableGlobalDefaults: true})
		if epRes.Type != TypeTV || epRes.BeginSeason != 1 || epRes.BeginEpisode != 21 {
			t.Fatalf("real ep with crc32: got type=%q S%d E%d", epRes.Type, epRes.BeginSeason, epRes.BeginEpisode)
		}
		movieRes := Parse("Movie 2026 (20260101) [A1B2C3D4].mkv", Options{DisableGlobalDefaults: true})
		if movieRes.Year != "2026" || movieRes.BeginEpisode != 0 {
			t.Fatalf("movie with date+crc32: got year=%q E%d", movieRes.Year, movieRes.BeginEpisode)
		}
	})

	t.Run("3_season_dir_with_year_not_tv_root", func(t *testing.T) {
		for _, tc := range []struct {
			title  string
			season int
		}{
			{"Season 5 (2026)", 5},
			{"S05 (2026)", 5},
			{"Season 12 (2024)", 12},
		} {
			res := Parse(tc.title, Options{DisableGlobalDefaults: true})
			if res.Type != TypeTV || res.BeginSeason != tc.season || res.ChineseName != "" || res.EnglishName != "" || res.Year != "" {
				t.Fatalf("%q: got type=%q S%d cn=%q en=%q year=%q", tc.title, res.Type, res.BeginSeason, res.ChineseName, res.EnglishName, res.Year)
			}
		}
		pRes := ParsePath("/tv/克拉克森的农场 (2021)/Season 5 (2026)/", Options{DisableGlobalDefaults: true})
		if pRes.Type != TypeTV || pRes.ChineseName != "克拉克森的农场" || pRes.Year != "2021" || pRes.BeginSeason != 5 {
			t.Fatalf("path got type=%q cn=%q en=%q year=%q S%d", pRes.Type, pRes.ChineseName, pRes.EnglishName, pRes.Year, pRes.BeginSeason)
		}
	})

	t.Run("4_fin_episode_range_beats_subtitle_period", func(t *testing.T) {
		r1 := ParseWithSubtitle(
			"The Angel Next Door Spoils Me Rotten S02 2026 1080p BluRay x265 10bit FLAC 2.0-ADE",
			"关于邻家的天使大人不知不觉把我惯成了废人这档子事 第二季 / お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [01-12Fin] [简繁中日双语字幕]",
			Options{DisableGlobalDefaults: true},
		)
		if r1.Type != TypeTV || r1.BeginSeason != 2 || r1.BeginEpisode != 1 || r1.EndEpisode != 12 {
			t.Fatalf("r1 got type=%q S%d E%d-%d, want S2 E1-12", r1.Type, r1.BeginSeason, r1.BeginEpisode, r1.EndEpisode)
		}
		r2 := ParseWithSubtitle(
			"Some Anime 2025 1080p WEB-DL",
			"某个番剧 第2期 13-24Fin",
			Options{DisableGlobalDefaults: true},
		)
		if r2.Type != TypeTV || r2.BeginEpisode != 13 || r2.EndEpisode != 24 {
			t.Fatalf("r2 got type=%q E%d-%d, want E13-24", r2.Type, r2.BeginEpisode, r2.EndEpisode)
		}
		// Explicit title episode must NOT be overridden by subtitle Fin range
		r3 := ParseWithSubtitle(
			"The Angel Next Door Spoils Me Rotten S02E02 2026 1080p WEB-DL",
			"お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [01-12Fin]",
			Options{DisableGlobalDefaults: true},
		)
		if r3.BeginSeason != 2 || r3.BeginEpisode != 2 || r3.EndEpisode != 0 {
			t.Fatalf("r3 got S%d E%d-%d, want S2 E2-0", r3.BeginSeason, r3.BeginEpisode, r3.EndEpisode)
		}
	})

	t.Run("5_negated_season_episode_in_subtitle_ignored", func(t *testing.T) {
		for _, sub := range []string{
			"【赛博朋克：边缘行者】 转载 不包含 第二季",
			"赛博朋克：边缘行者 不含第2季",
			"赛博朋克：边缘行者 不包括 第二季",
		} {
			res := ParseWithSubtitle("[Nekomoe kissaten&VCB-Studio] Cyberpunk Edgerunners [Ma10p_1080p]", sub, Options{DisableGlobalDefaults: true})
			if res.BeginSeason != 0 {
				t.Fatalf("sub=%q: got BeginSeason=%d, want 0", sub, res.BeginSeason)
			}
		}
		kept := ParseWithSubtitle("Cyberpunk Edgerunners 2022 1080p NF WEB-DL x264 DDP5.1-GRP", "赛博朋克：边缘行者 第一季 不包含第二季", Options{DisableGlobalDefaults: true})
		if kept.BeginSeason != 1 {
			t.Fatalf("kept season = %d, want 1", kept.BeginSeason)
		}
		negEp := ParseWithSubtitle("Some Show S01 2022 1080p WEB-DL H264-GRP", "某剧 不含第13集", Options{DisableGlobalDefaults: true})
		if negEp.BeginEpisode != 0 {
			t.Fatalf("negEp BeginEpisode = %d, want 0", negEp.BeginEpisode)
		}
	})

	t.Run("6_anime_bare_year_not_episode", func(t *testing.T) {
		res := Parse("[绿茶字幕组] 攻壳机动队 The Ghost in the Shell / Koukaku Kidoutai 2026 [02][WebRip][1080p][简繁日内封]", Options{DisableGlobalDefaults: true})
		if res.BeginEpisode != 2 || res.Year != "2026" {
			t.Fatalf("got ep=%d year=%q en=%q, want ep=2 year=2026", res.BeginEpisode, res.Year, res.EnglishName)
		}
	})

	t.Run("7_hash_number_episode", func(t *testing.T) {
		res := Parse("[AYN&AI-Raws] ガイキング LEGEND OF DAIKU-MARYU #10 (DVD HEVC 1304x720 AC3).mkv", Options{DisableGlobalDefaults: true})
		if res.Type != TypeTV || res.BeginEpisode != 10 {
			t.Fatalf("hash #10 got type=%q ep=%d, want TV ep=10", res.Type, res.BeginEpisode)
		}
		res2 := Parse("Title #09 (BD 1080p).mkv", Options{DisableGlobalDefaults: true})
		if res2.Type != TypeTV || res2.BeginEpisode != 9 {
			t.Fatalf("hash #09 got type=%q ep=%d, want TV ep=9", res2.Type, res2.BeginEpisode)
		}
		// Must not treat C#10 or #10a as episode
		nonEp1 := Parse("C#10 Tutorial 1080p.mkv", Options{DisableGlobalDefaults: true})
		if nonEp1.BeginEpisode == 10 {
			t.Fatalf("C#10 should not be episode 10")
		}
		nonEp2 := Parse("Title #10a 1080p.mkv", Options{DisableGlobalDefaults: true})
		if nonEp2.BeginEpisode == 10 {
			t.Fatalf("#10a should not be episode 10")
		}
	})

	t.Run("8_standalone_dvd_not_part", func(t *testing.T) {
		cases := []struct {
			title string
			part  string
		}{
			{"Some Show S01E05 DVD x264 AC3.mkv", ""},
			{"Some.Movie.2003.DVD.720p.x264.mkv", ""},
			{"[AYN&AI-Raws] ガイキング LEGEND OF DAIKU-MARYU #10 (DVD HEVC 1304x720 AC3).mkv", ""},
			{"Some.Movie.2003.DVD1.avi", "DVD1"},
			{"Some Movie 2003 DVD 2 720p.avi", "DVD2"},
			{"Some.Movie.2003.CD1.avi", "CD1"},
			{"Some.Movie.2003.Disc2.1080p.mkv", "Disc2"},
		}
		for _, tc := range cases {
			res := Parse(tc.title, Options{DisableGlobalDefaults: true})
			if res.Part != tc.part {
				t.Fatalf("%q: Part = %q, want %q", tc.title, res.Part, tc.part)
			}
		}
	})

	t.Run("9_custom_words_apply_to_subtitle", func(t *testing.T) {
		words := []string{
			`Fox.Spirit.Matchmaker.S13(?=.*ADWeb) => Fox.Spirit.Matchmaker.{[tmdbid=75787;type=tv]}S01 && S01 <> 2026 >> EP+167`,
			`狐妖小红娘 第168-183集 => 狐妖小红娘`,
		}
		res := ParseWithSubtitle(
			"Fox Spirit Matchmaker S13E10 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb",
			"[国创连载] 狐妖小红娘 第十三季 第10集 | 类型： 剧情 喜剧 动作 爱情 动画 奇幻 | 主演： 杨天翔 刘校妤 | 狐妖小红娘13 黄风岭篇 / 狐妖小红娘 第168-183集 / 狐妖小红娘之黄风岭篇",
			Options{CustomWords: words, DisableGlobalDefaults: true},
		)
		if res.MediaID != "75787" || res.BeginSeason != 1 || res.BeginEpisode != 177 || res.EndEpisode != 0 {
			t.Fatalf("got media_id=%q S%d E%d-%d, want media_id=75787 S1 E177-0", res.MediaID, res.BeginSeason, res.BeginEpisode, res.EndEpisode)
		}
		if !reflect.DeepEqual(res.AppliedWords, words) {
			t.Fatalf("AppliedWords = %#v, want %#v", res.AppliedWords, words)
		}
	})

	t.Run("10_jp_period_and_bracket_range", func(t *testing.T) {
		// 日番第2期 + [01-12] (stripped Fin)
		r1 := ParseWithSubtitle(
			"The Angel Next Door Spoils Me Rotten S02 2026 1080p BluRay x265-ADE",
			"关于邻家的天使大人 第二季 / お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [01-12]",
			Options{DisableGlobalDefaults: true},
		)
		if r1.BeginSeason != 2 || r1.BeginEpisode != 1 || r1.EndEpisode != 12 {
			t.Fatalf("r1 got S%d E%d-%d, want S2 E1-12", r1.BeginSeason, r1.BeginEpisode, r1.EndEpisode)
		}
		// 日番第2期 without episode range -> NOT single episode
		r2 := ParseWithSubtitle(
			"The Angel Next Door Spoils Me Rotten S02 2026 1080p BluRay x265-ADE",
			"关于邻家的天使大人 第二季 / お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [简繁日字幕]",
			Options{DisableGlobalDefaults: true},
		)
		if r2.BeginSeason != 2 || r2.BeginEpisode != 0 || r2.EndEpisode != 0 {
			t.Fatalf("r2 got S%d E%d-%d, want S2 E0-0", r2.BeginSeason, r2.BeginEpisode, r2.EndEpisode)
		}
		// 日文第弐期 -> S02, no episode
		r3 := ParseWithSubtitle(
			"Otonari no Tenshi-sama 2026 1080p BluRay x265-ADE",
			"お隣の天使様にいつの間にか駄目人間にされていた件 第弐期 [简繁日字幕]",
			Options{DisableGlobalDefaults: true},
		)
		if r3.BeginSeason != 2 || r3.BeginEpisode != 0 {
			t.Fatalf("r3 got S%d E%d, want S2 E0", r3.BeginSeason, r3.BeginEpisode)
		}
		// 平行译名：王者天下 第五季 / Kingdom 第5期
		r4 := ParseWithSubtitle(
			"Kingdom S05 2024 1080p BluRay x265-GRP",
			"王者天下 第五季 / Kingdom 第5期",
			Options{DisableGlobalDefaults: true},
		)
		if r4.BeginSeason != 5 || r4.BeginEpisode != 0 {
			t.Fatalf("r4 got S%d E%d, want S5 E0", r4.BeginSeason, r4.BeginEpisode)
		}
		// 中文综艺第N期仍为单集
		v1 := ParseWithSubtitle(
			"Keep Running S02 20180420 1080p WEB-DL H264 AAC-HDSWEB",
			"奔跑吧 第二季 第2期 嘉宾：特辑",
			Options{DisableGlobalDefaults: true},
		)
		if v1.BeginSeason != 2 || v1.BeginEpisode != 2 || v1.EndEpisode != 0 {
			t.Fatalf("variety v1 got S%d E%d-%d, want S2 E2-0", v1.BeginSeason, v1.BeginEpisode, v1.EndEpisode)
		}
		v2 := ParseWithSubtitle(
			"Hello Saturday 20260502 1080p WEB-DL H264 AAC",
			"你好星期六 第18期",
			Options{DisableGlobalDefaults: true},
		)
		if v2.BeginEpisode != 18 || v2.EndEpisode != 0 {
			t.Fatalf("variety v2 got E%d-%d, want E18-0", v2.BeginEpisode, v2.EndEpisode)
		}
	})

	t.Run("11_anime_dash_version_adjacent_bracket", func(t *testing.T) {
		res := Parse("[NEST] Black Torch - 12 [V2][CR WEB-DL 1080p AVC AAC].mkv", Options{DisableGlobalDefaults: true})
		if res.Type != TypeTV || res.BeginEpisode != 12 || res.EndEpisode != 0 {
			t.Fatalf("got type=%q name=%q S%d E%d-%d, want TV E12", res.Type, res.Name(), res.BeginSeason, res.BeginEpisode, res.EndEpisode)
		}
		if res.Name() != "Black Torch" {
			t.Fatalf("Name() = %q, want Black Torch", res.Name())
		}
	})
}
