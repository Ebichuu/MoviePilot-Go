package media

import "testing"

func TestParseBilingualBracketedTitleAndNexusPHPSubtitle(t *testing.T) {
	t.Parallel()

	// 1. PT 常见双语种子文件夹/文件名：[中文名].English.Title.Year.S01E15...
	res := Parse("[此刻的生活].Live.in.This.Moment.2026.S01E15.2160p.WEB-DL.60Fps.HDRVivid.H265.10bit.DDP5.1-UBWEB.mkv", Options{})
	if res.ChineseName != "此刻的生活" {
		t.Fatalf("ChineseName=%q, want 此刻的生活", res.ChineseName)
	}
	if res.EnglishName != "Live In This Moment" {
		t.Fatalf("EnglishName=%q, want Live In This Moment", res.EnglishName)
	}
	if res.Name() != "此刻的生活" {
		t.Fatalf("Name()=%q, want 此刻的生活", res.Name())
	}
	if res.BeginSeason != 1 || res.BeginEpisode != 15 || res.Year != "2026" {
		t.Fatalf("Season/Episode/Year=(%d,%d,%q), want (1,15,2026)", res.BeginSeason, res.BeginEpisode, res.Year)
	}

	// 2. NexusPHP 副标题带 (新) [热门] 剩余时间 与 语言标签，不应把 [热门] 误认为片名
	subRes := ParseWithSubtitle(
		"Oh! My Guard 2026 S01E13 1080p NowPlayer WEB-DL H264 AAC-UBWEB",
		"(新) [热门] 剩余时间：1天22时中字分集不着边际的你 | 第13集 | 导演: Lee Seung-hoon-X | 主演: 郑容和 [韩语/简繁中字]",
		Options{},
	)
	if subRes.ChineseName != "不着边际的你" {
		t.Fatalf("subRes.ChineseName=%q, want 不着边际的你", subRes.ChineseName)
	}
	if subRes.Name() != "不着边际的你" {
		t.Fatalf("subRes.Name()=%q, want 不着边际的你", subRes.Name())
	}
}

func TestParsePCRECustomWordsCRLFReleaseGroupsCustomizationAndAnimeEpisodes(t *testing.T) {
	t.Parallel()

	opts := Options{
		CustomWords: []string{
			// Windows CRLF 粘贴带 \r 的屏蔽词、PCRE 零宽断言替换词、多空格分隔替换词
			"(?<=\\[SBSUB\\]\\[)CONAN(?=\\]) => 名侦探柯南\r",
			"\\[SBSUB\\]\r",
			"\\([0-9A-Fa-f]{8}\\)\r",
			"(?i)\\[(CHS|SC|GB)_?(JP|JPN)\\] => [简日双语]\r",
			"(?i)\\[(CHS|SC|GB)&?(CHT|TC|BIG5)&?(JP|JPN)\\] => [简繁日内封]\r",
			"(?<=(?:VCB-Studio|ANi).*?)(?i)Season *0?(\\d+) => S\\1\r",
			"_ =>   \r",
		},
		CustomReleaseGroups: []string{
			"喵萌奶茶屋\r",
			"银色子弹字幕组\r",
			"LoliHouse\r",
			"VCB-Studio\r",
			"7³ACG\r",
		},
		Customization: []string{
			"\\b(简繁内封|简繁日内封|简繁日英内封|简日双语|简体内封)\\b\r",
		},
		DisableGlobalDefaults: true,
	}

	// 1. PCRE 零宽断言 + CRLF 屏蔽词 + 第 1 季无 S01 的四位集号番剧
	conan := Parse("[SBSUB][CONAN][1150][1080P][CHS_JP](1234ABCD).mp4", opts)
	if conan.ChineseName != "名侦探柯南" || conan.Name() != "名侦探柯南" {
		t.Fatalf("conan ChineseName=%q Name()=%q, want 名侦探柯南", conan.ChineseName, conan.Name())
	}
	if conan.Type != TypeTV || conan.BeginEpisode != 1150 || conan.Season() != "S01" || conan.Episode() != "E1150" {
		t.Fatalf("conan type/season/ep = (%q, %q, %q, %d), want (电视剧, S01, E1150, 1150)", conan.Type, conan.Season(), conan.Episode(), conan.BeginEpisode)
	}
	if conan.Customization != "简日双语" {
		t.Fatalf("conan Customization=%q, want 简日双语", conan.Customization)
	}
	if conan.ResourceTeam != "SBSUB" {
		t.Fatalf("conan ResourceTeam=%q, want SBSUB", conan.ResourceTeam)
	}
	if len(conan.AppliedWords) < 4 {
		t.Fatalf("conan AppliedWords=%v, expected >=4 matched rules", conan.AppliedWords)
	}

	// 2. 联合字幕组 + 中英斜杠双语名 + [01] 集号 + 自定义占位符提取
	frieren := Parse("[喵萌奶茶屋&LoliHouse] 葬送的芙莉莲 / Sousou no Frieren [01][WebRip 1080p HEVC-10bit AAC][CHS&CHT&JPN].mkv", opts)
	if frieren.ChineseName != "葬送的芙莉莲" || frieren.EnglishName != "Sousou No Frieren" {
		t.Fatalf("frieren names=(%q, %q), want (葬送的芙莉莲, Sousou No Frieren)", frieren.ChineseName, frieren.EnglishName)
	}
	if frieren.ResourceTeam != "喵萌奶茶屋&LoliHouse" {
		t.Fatalf("frieren ResourceTeam=%q, want 喵萌奶茶屋&LoliHouse", frieren.ResourceTeam)
	}
	if frieren.Customization != "简繁日内封" {
		t.Fatalf("frieren Customization=%q, want 简繁日内封", frieren.Customization)
	}
	if frieren.Type != TypeTV || frieren.BeginEpisode != 1 {
		t.Fatalf("frieren Type=%q BeginEpisode=%d, want (电视剧, 1)", frieren.Type, frieren.BeginEpisode)
	}

	// 3. ANi 连字符集号 `- 01 [` + PCRE Season 替换
	ani := Parse("[ANi] 败犬女主太多了！ Season 2 - 03 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4", opts)
	if ani.ChineseName != "败犬女主太多了！" {
		t.Fatalf("ani ChineseName=%q, want 败犬女主太多了！", ani.ChineseName)
	}
	if ani.ResourceTeam != "ANi" || ani.BeginSeason != 2 || ani.BeginEpisode != 3 {
		t.Fatalf("ani team/season/ep=(%q, %d, %d), want (ANi, 2, 3)", ani.ResourceTeam, ani.BeginSeason, ani.BeginEpisode)
	}

	// 4. 用户实机规则链：`[SBSUB][CONAN][` -> `[银色子弹字幕组][名侦探柯南][S01E` + 通用去字幕组后方括号 + 尾部 `(1234ABCD)` CRC32
	realUserOpts := Options{
		CustomWords: []string{
			`\[SBSUB\]\[CONAN\]\[ => [银色子弹字幕组][名侦探柯南][S01E`,
			`(?<=[\[【].*?(?:组|組|sub|S(?:UB|ub|tudio)|Raw(?:|s)|社)[\]】])(?:(?:\[|【|★|)\d{1,2}月新番(?:\]|】|★|)|)[\[【](.*?)[\]】] => \1`,
			`(?i)(CHS|GB|SC)(_|&|＆|\x20)JA?PN? => 简日双语`,
		},
		CustomReleaseGroups:   []string{"银色子弹字幕组"},
		Customization:         []string{`\b(简日双语)\b`},
		DisableGlobalDefaults: true,
	}
	realConan := Parse("[SBSUB][CONAN][1150][1080P][CHS_JP](1234ABCD).mp4", realUserOpts)
	if realConan.Name() != "名侦探柯南" || realConan.ChineseName != "名侦探柯南" || realConan.EnglishName != "" {
		t.Fatalf("realConan Name=%q CN=%q EN=%q, want 名侦探柯南 / empty EN", realConan.Name(), realConan.ChineseName, realConan.EnglishName)
	}
	if realConan.ResourceTeam != "银色子弹字幕组" || realConan.Customization != "简日双语" || realConan.Season() != "S01" || realConan.Episode() != "E1150" {
		t.Fatalf("realConan meta=(%q, %q, %s%s)", realConan.ResourceTeam, realConan.Customization, realConan.Season(), realConan.Episode())
	}
}

func TestMatchTransferExcludeSupportsPCREAndCRLF(t *testing.T) {
	t.Parallel()

	excludes := []string{
		`(?i)(^|/)(NCOP|NCED|Menu|PV|CM|Teaser)\d*(\.|\b)` + "\r",
		`(?i)/(SPs|特典|Extras?)/` + "\r",
	}
	if !MatchTransferExclude(`D:\Downloads\Frieren\SPs\[VCB-Studio] Frieren [01].mkv`, excludes) {
		t.Fatal("expected SPs path to match transfer exclude")
	}
	if !MatchTransferExclude(`/downloads/Frieren/NCOP1.mkv`, excludes) {
		t.Fatal("expected NCOP1.mkv to match transfer exclude")
	}
	if MatchTransferExclude(`/downloads/Frieren/[VCB-Studio] Sousou no Frieren [01][1080p].mkv`, excludes) {
		t.Fatal("expected main episode not to be excluded")
	}
}
