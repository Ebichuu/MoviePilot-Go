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
