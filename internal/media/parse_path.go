package media

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

var (
	seasonDirPattern   = regexp.MustCompile(`(?i)^(?:season|s|第)\s*0*(\d{1,3})\s*季?(?:\s*\(\d{4}\))?$`)
	specialDirPattern  = regexp.MustCompile(`(?i)^(?:specials?|sp|ova|oad|extra|extras|season\s*0+|s0+)$`)
	bareEpisodePattern = regexp.MustCompile(`(?i)^(?:(?:ep?|episode|第)\s*0*(\d{1,4})(?:\s*[集话話])?|(\d{1,4})(?:v\d)?)$`)
	genericParentDirs  = map[string]struct{}{
		"downloads": {}, "download": {}, "media": {}, "video": {}, "videos": {},
		"movies": {}, "movie": {}, "tv": {}, "tvshows": {}, "series": {},
		"anime": {}, "动漫": {}, "电影": {}, "电视剧": {}, "剧集": {}, "综艺": {},
		"complete": {}, "completed": {},
		"incomplete": {}, "incoming": {}, "library": {}, "share": {}, "data": {},
		"mnt": {}, "vol": {}, "volume1": {}, "tmp": {}, "temp": {},
	}
)

// ParsePath 对齐 V2 `MetaInfoPath`：优先解析文件名，当片名、年份或季号缺失时，
// 自动回溯最多 2 级上级目录（如 `剧名 (2024)/Season 1/E01.mkv`、`三体/S01/01.mkv`）补全媒体元数据。
func ParsePath(fullPath string, opts Options) ParseResult {
	normalized := strings.ReplaceAll(strings.TrimSpace(fullPath), `\`, "/")
	normalized = strings.TrimRight(normalized, "/")
	if normalized == "" {
		return Parse("", opts)
	}
	base := path.Base(normalized)
	result := Parse(base, opts)

	// 收集最多 2 级有效上级目录（从近到远），对齐 V2 `MetaInfoPath` 的 parent + parent.parent。
	dir := path.Dir(normalized)
	var parents []string
	for depth := 0; depth < 2 && dir != "" && dir != "." && dir != "/"; depth++ {
		seg := strings.TrimSpace(path.Base(dir))
		if seg != "" && seg != "." && seg != "/" && !strings.HasSuffix(seg, ":") {
			parents = append(parents, seg)
		}
		next := path.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}

	// 若文件名是纯集号（如 E01.mkv、EP02.mp4、01.mkv、第03集.mkv），补齐 BeginEpisode 与 TypeTV；
	// BDMV/CERTIFICATE 内部文件（如 BDMV/STREAM/00001.m2ts）不按剧集纯数字集号解析。
	if result.BeginEpisode <= 0 && !isBluRayInternalPath(parents) {
		stem := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
		if m := bareEpisodePattern.FindStringSubmatch(stem); len(m) == 3 {
			rawNum := m[1]
			if rawNum == "" {
				rawNum = m[2]
			}
			if ep, err := strconv.Atoi(rawNum); err == nil && ep > 0 {
				result.BeginEpisode = ep
				result.Type = TypeTV
			}
		}
	}

	if len(parents) == 0 {
		return result
	}

	// 检查最近一级目录是否是 Season X / Specials 季目录。
	titleCandidateIdx := 0
	for i, seg := range parents {
		if m := seasonDirPattern.FindStringSubmatch(seg); len(m) == 2 {
			if sn, err := strconv.Atoi(m[1]); err == nil && sn >= 0 {
				if result.BeginSeason <= 0 {
					result.BeginSeason = sn
				}
				result.Type = TypeTV
			}
			if i == titleCandidateIdx {
				titleCandidateIdx = i + 1
			}
			continue
		}
		if specialDirPattern.MatchString(seg) {
			if result.BeginSeason <= 0 {
				result.BeginSeason = 0
			}
			result.Type = TypeTV
			if i == titleCandidateIdx {
				titleCandidateIdx = i + 1
			}
			continue
		}
		if _, isGeneric := genericParentDirs[strings.ToLower(seg)]; isGeneric {
			if i == titleCandidateIdx {
				titleCandidateIdx = i + 1
			}
		}
	}

	// 若文件名本身缺少清晰片名（如纯集号 `E01.mkv` / `01.mkv` / `EP03.mp4` 或泛称 `movie.mkv`），
	// 或缺少分辨率/年份/季号，从最接近的业务目录补全。
	needTitle := needsParentTitle(result, base)
	for i := titleCandidateIdx; i < len(parents); i++ {
		seg := parents[i]
		if _, isGeneric := genericParentDirs[strings.ToLower(seg)]; isGeneric {
			continue
		}
		if seasonDirPattern.MatchString(seg) || specialDirPattern.MatchString(seg) {
			continue
		}
		parentParsed := Parse(seg, opts)
		if needTitle && parentParsed.Name() != "" {
			result.ChineseName = parentParsed.ChineseName
			result.EnglishName = parentParsed.EnglishName
			needTitle = false
		}
		if result.Year == "" && parentParsed.Year != "" {
			result.Year = parentParsed.Year
		}
		if result.BeginSeason <= 0 && parentParsed.BeginSeason > 0 {
			result.BeginSeason = parentParsed.BeginSeason
			result.Type = TypeTV
		}
		if result.Type == TypeUnknown && parentParsed.Type != TypeUnknown {
			result.Type = parentParsed.Type
		}
		if result.Resolution == "" && parentParsed.Resolution != "" {
			result.Resolution = parentParsed.Resolution
		}
		if result.ResourceType == "" && parentParsed.ResourceType != "" {
			result.ResourceType = parentParsed.ResourceType
		}
		if !needTitle && result.Year != "" {
			break
		}
	}

	if result.BeginEpisode > 0 && result.Type != TypeTV {
		result.Type = TypeTV
	}
	return result
}

var pureEpisodeBaseRe = regexp.MustCompile(`(?i)^(?:s\d{1,2})?[ex_-]*\d{1,4}(?:v\d)?$`)

func isBluRayInternalPath(parents []string) bool {
	for _, seg := range parents {
		switch strings.ToUpper(strings.TrimSpace(seg)) {
		case "BDMV", "CERTIFICATE":
			return true
		}
	}
	return false
}

func needsParentTitle(parsed ParseResult, base string) bool {
	name := strings.TrimSpace(parsed.Name())
	if name == "" {
		return true
	}
	stem := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
	if pureEpisodeBaseRe.MatchString(stem) || pureEpisodeBaseRe.MatchString(name) || isAllDigits(stem) {
		return true
	}
	lowerName := strings.ToLower(name)
	switch lowerName {
	case "movie", "film", "video", "main", "disc", "index", "bdmv":
		return true
	}
	return false
}
