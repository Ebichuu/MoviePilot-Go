package media

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/dlclark/regexp2"
)

// MediaType 是 MoviePilot 的媒体类型枚举。
type MediaType string

const (
	TypeUnknown MediaType = "未知"
	TypeMovie   MediaType = "电影"
	TypeTV      MediaType = "电视剧"
)

// ParseResult 是标题解析后供搜索、订阅和整理共用的不可变结果。
type ParseResult struct {
	IsFile         bool      `json:"isfile,omitempty"`
	OrgString      string    `json:"org_string,omitempty"`
	OriginalName   string    `json:"original_name,omitempty"`
	ChineseName    string    `json:"cn_name,omitempty"`
	EnglishName    string    `json:"en_name,omitempty"`
	Type           MediaType `json:"type"`
	Year           string    `json:"year,omitempty"`
	BeginSeason    int       `json:"begin_season,omitempty"`
	EndSeason      int       `json:"end_season,omitempty"`
	BeginEpisode   int       `json:"begin_episode,omitempty"`
	EndEpisode     int       `json:"end_episode,omitempty"`
	ResourceType   string    `json:"resource_type,omitempty"`
	ResourceEffect string    `json:"resource_effect,omitempty"`
	Resolution     string    `json:"resource_pix,omitempty"`
	VideoEncode    string    `json:"video_encode,omitempty"`
	VideoBit       string    `json:"video_bit,omitempty"`
	AudioEncode    string    `json:"audio_encode,omitempty"`
	ResourceTeam   string    `json:"resource_team,omitempty"`
	Customization  string    `json:"customization,omitempty"`
	FPS            int       `json:"fps,omitempty"`
	Part           string    `json:"part,omitempty"`
	MediaSource    string    `json:"media_source,omitempty"`
	MediaID        string    `json:"media_id,omitempty"`
	EpisodeGroup   string    `json:"episode_group,omitempty"`
	AppliedWords   []string  `json:"apply_words,omitempty"`
}

// Name 返回与 V2 相同的首选名称。
func (r ParseResult) Name() string {
	if r.ChineseName != "" && isAllChinese(r.ChineseName) {
		return r.ChineseName
	}
	if r.EnglishName != "" {
		return r.EnglishName
	}
	return r.ChineseName
}

// Season 返回规范化季号；电视剧未标明季时默认为 S01。
func (r ParseResult) Season() string {
	if r.BeginSeason > 0 || r.EndSeason > 0 {
		if r.EndSeason > r.BeginSeason {
			return fmt.Sprintf("S%02d-S%02d", r.BeginSeason, r.EndSeason)
		}
		return fmt.Sprintf("S%02d", r.BeginSeason)
	}
	if r.Type == TypeTV {
		return "S01"
	}
	return ""
}

// Episode 返回规范化集号或集数范围。
func (r ParseResult) Episode() string {
	if r.BeginEpisode <= 0 {
		return ""
	}
	if r.EndEpisode > r.BeginEpisode {
		return fmt.Sprintf("E%02d-E%02d", r.BeginEpisode, r.EndEpisode)
	}
	return fmt.Sprintf("E%02d", r.BeginEpisode)
}

// SeasonList 返回订阅计算所需的季号列表。
func (r ParseResult) SeasonList() []int {
	if r.BeginSeason <= 0 {
		if r.Type == TypeTV {
			return []int{1}
		}
		return nil
	}
	end := r.EndSeason
	if end < r.BeginSeason {
		end = r.BeginSeason
	}
	items := make([]int, 0, end-r.BeginSeason+1)
	for season := r.BeginSeason; season <= end; season++ {
		items = append(items, season)
	}
	return items
}

// EpisodeList 返回有限的集号列表，拒绝异常大的范围以避免内存膨胀。
func (r ParseResult) EpisodeList() ([]int, error) {
	if r.BeginEpisode <= 0 {
		return nil, nil
	}
	end := r.EndEpisode
	if end < r.BeginEpisode {
		end = r.BeginEpisode
	}
	if end-r.BeginEpisode > 5000 {
		return nil, errors.New("集数范围超过 5000，拒绝分配无界列表")
	}
	items := make([]int, 0, end-r.BeginEpisode+1)
	for episode := r.BeginEpisode; episode <= end; episode++ {
		items = append(items, episode)
	}
	return items, nil
}

// Options 控制标题解析行为。
type Options struct {
	CustomWords           []string
	CustomReleaseGroups   []string
	Customization         []string
	DisableGlobalDefaults bool
}

var (
	globalDefaultsMu sync.RWMutex
	globalDefaults   Options
)

// SetGlobalDefaults 更新全局标题解析选项（CustomIdentifiers / CustomReleaseGroups / Customization）。
func SetGlobalDefaults(defaults Options) {
	cloned := Options{
		CustomWords:         append([]string(nil), defaults.CustomWords...),
		CustomReleaseGroups: append([]string(nil), defaults.CustomReleaseGroups...),
		Customization:       append([]string(nil), defaults.Customization...),
	}
	globalDefaultsMu.Lock()
	globalDefaults = cloned
	globalDefaultsMu.Unlock()
}

// GlobalDefaults 返回当前全局标题解析选项的只读副本。
func GlobalDefaults() Options {
	globalDefaultsMu.RLock()
	defer globalDefaultsMu.RUnlock()
	return Options{
		CustomWords:         append([]string(nil), globalDefaults.CustomWords...),
		CustomReleaseGroups: append([]string(nil), globalDefaults.CustomReleaseGroups...),
		Customization:       append([]string(nil), globalDefaults.Customization...),
	}
}

func effectiveOptions(options Options) Options {
	if options.DisableGlobalDefaults {
		return options
	}
	global := GlobalDefaults()
	merged := options
	if len(global.CustomWords) > 0 {
		if len(options.CustomWords) == 0 {
			merged.CustomWords = global.CustomWords
		} else {
			combined := make([]string, 0, len(global.CustomWords)+len(options.CustomWords))
			combined = append(combined, global.CustomWords...)
			combined = append(combined, options.CustomWords...)
			merged.CustomWords = combined
		}
	}
	if len(merged.CustomReleaseGroups) == 0 && len(global.CustomReleaseGroups) > 0 {
		merged.CustomReleaseGroups = global.CustomReleaseGroups
	}
	if len(merged.Customization) == 0 && len(global.Customization) > 0 {
		merged.Customization = global.Customization
	}
	return merged
}

var (
	seasonEpisodeRE        = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,3})(?:\s*-\s*S?(\d{1,3}))?(?:\s*EP?(\d{1,4})(?:\s*-\s*(?:EP?|S?\d{1,3}\s*EP?)?(\d{1,4}))?)?`)
	seasonRE               = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,3})(?:\s*-\s*S?(\d{1,3}))?(?:[^A-Za-z0-9]|$)`)
	standaloneEpisodeRE    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])EP?(\d{1,4})(?:v\d+)?(?:\s*-\s*(?:EP?)?(\d{1,4})(?:v\d+)?)?(?:[^A-Za-z0-9]|$)`)
	yearRE                 = regexp.MustCompile(`(?:^|[^0-9])(19\d{2}|20\d{2})(?:[^0-9]|$)`)
	resolutionRE           = regexp.MustCompile(`(?i)(?:^|[^0-9])(2160|1440|1080|720|576|480)(?:[pi]|)(?:[^0-9A-Za-z]|$)`)
	fourKRE                = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:4K|UHD)(?:[^A-Za-z0-9]|$)`)
	fpsRE                  = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{2,3})\s*FPS(?:[^A-Za-z0-9]|$)`)
	chineseSeasonRE        = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万弐参]+)\s*季`)
	chineseEpisodeRE       = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万]+)\s*[集话話期幕]`)
	chineseEpisodeNoPeriod = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万]+)\s*[集话話幕]`)
	chinesePeriodRE        = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万弐参]+)\s*期`)
	seasonDirFullWithYear  = regexp.MustCompile(`(?i)^(?:season\s+|s)0*(\d{1,3})(?:\s*\(\d{4}\))?$`)
	hashEpisodeRE          = regexp.MustCompile(`(^|[\s\[【(（])#(\d{1,4})($|[\s\]】)）._-])`)
	japaneseKanaRE         = regexp.MustCompile(`[\x{3040}-\x{30ff}]`)
	subtitleBracketRangeRE = regexp.MustCompile(`(?i)(?:^|[^0-9])[\[【]\s*(\d{1,3})\s*[-~～–—至]\s*(\d{1,3})\s*(?:(?:Fin|End)|完[结結])?\s*[\]】](?:[^0-9]|$)`)
	bracketEpisodeRE       = regexp.MustCompile(`[\[【](\d{1,4})(?:v\d+)?[\]】]`)
	animeHyphenEpisodeRE   = regexp.MustCompile(`(?:^|\s)-\s*(\d{1,4})(?:v\d+)?(?:\s*(?:END|FIN|完结))?\s*(?:[\[【(]|$)`)
	rangeFinRE             = regexp.MustCompile(`(?i)(?:^|[^0-9])\[?\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*(?:FIN|END|完[结結])(?:\s*\])?(?:[^0-9]|$)`)
	trailingGroupRE        = regexp.MustCompile(`(?i)[-@]([A-Za-z0-9]+(?:@[A-Za-z0-9]+)?)$`)
	trailingBracketTagRE   = regexp.MustCompile(`(?:\s*\[[^\]]*\])+$`)
	crc32TokenRE           = regexp.MustCompile(`^(?i)[0-9a-f]{8}$`)
	crc32WrappedRE         = regexp.MustCompile(`(?i)[(\[]\s*[0-9a-f]{8}\s*[)\]]`)
	metaTagRE              = regexp.MustCompile(`(?i)\{?\[([^\]]+)\]\}?`)
	bracketRE              = regexp.MustCompile(`\[([^\]]+)\]|【([^】]+)】`)
	codecRE                = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(H\.?26[45]|X26[45]|HEVC|AVC|AV1|VC-?1|XVID|DIVX)(?:[^A-Za-z0-9]|$)`)
	bitRE                  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(8|10|12|16)\s*BIT(?:S)?(?:[^A-Za-z0-9]|$)`)
	audioRE                = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])((?:DTS(?:-?HD(?:\s+MA)?)?|TRUEHD|ATMOS|EAC3|DDP?|AC3|AAC|FLAC|LPCM|OPUS|VORBIS)(?:\s*[+.]?\s*\d(?:\.\d)?)*(?:\s*MA)?)(?:[^A-Za-z0-9]|$)`)
	partRE                 = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(PART|CD|DVD|DISC|DISK)[ ._-]?((?:0?[0-9]|[1-9][0-9]?|[ABC]|I{1,3}))(?:[^A-Za-z0-9]|$)`)
	subtitlePromoRE        = regexp.MustCompile(`^(?:\s*(?:\(新\)|（新）|\[(?:热门|置顶|推荐|免费|2X免费|50%|30%|官方|禁转|驻站|限转|首发)\]|剩余时间\s*[:：]\s*(?:\d+\s*天)?\s*(?:\d+\s*时|\d+\s*小时)?\s*(?:\d+\s*分(?:钟)?)?))+`)
	subtitleBadgeRE        = regexp.MustCompile(`^(?:\s*(?:驻站|禁转|限转|官方|首发|国语|粤语|台配|中字|双语|简繁|HDR|分集|完结|短剧|合集))+`)
	subtitleShowTag        = regexp.MustCompile(`^(?:\s*(?:泰剧|韩剧|日剧|美剧|英剧|港剧|台剧|国产剧|日漫|国漫|\d{4}年\d{1,2}月新番)\s*[:：|]\s*)+`)
	subtitleMetaKey        = regexp.MustCompile(`^(?:导演|主演|演员|类型|类别|编剧|制片|地区|语言|上映|首播|集数|片长)\s*[:：]`)
	subtitleRegionRE       = regexp.MustCompile(`\s*[(（](?:台|港|新|马|陆|内地|港台)[)）]\s*$`)
	subtitleTotalEp        = regexp.MustCompile(`全\s*(\d{1,4})\s*[集话話期]`)
)

var noiseBracketWords = map[string]struct{}{
	"热门": {}, "置顶": {}, "推荐": {}, "免费": {}, "2x免费": {}, "官方": {}, "禁转": {}, "限转": {},
	"驻站": {}, "首发": {}, "独占": {}, "自购": {}, "自压": {}, "新": {}, "完结": {}, "分集": {},
	"合集": {}, "全集": {}, "国语": {}, "粤语": {}, "台配": {}, "中字": {}, "双语": {}, "简中": {},
	"繁中": {}, "简繁": {}, "多语": {}, "特效": {}, "内封": {}, "内嵌": {}, "外挂": {}, "无字": {},
	"生肉": {}, "熟肉": {}, "国粤双语": {}, "简繁中字": {}, "国语中字": {}, "粤语中字": {},
}

// Parse 解析影视标题。
func Parse(title string, options Options) ParseResult {
	opts := effectiveOptions(options)
	result := ParseResult{Type: TypeUnknown}
	trimmed := strings.TrimSpace(title)
	rawWorking, _ := splitMediaExtension(trimmed)
	result.OriginalName = cleanDisplay(rawWorking)
	// 对齐 V2 `metainfo.py:_build_meta_info`：先应用识别词与显式元数据标签，再判断是否媒体文件并剥离扩展名。
	var working string
	working, result.AppliedWords = applyCustomWords(trimmed, opts.CustomWords)
	working = extractMetaTags(working, &result)
	working, result.IsFile = splitMediaExtension(strings.TrimSpace(working))
	result.OrgString = strings.TrimSpace(working)
	// 季目录全名（如 "Season 5 (2026)"、"S05 (2026)"、"Season 5"）只识别季号，不把季名/年份当剧集名（V3 e70211088）。
	if m := seasonDirFullWithYear.FindStringSubmatch(strings.TrimSpace(working)); m != nil {
		if sn, err := strconv.Atoi(m[1]); err == nil && sn >= 0 {
			result.Type = TypeTV
			result.BeginSeason = sn
			return result
		}
	}
	// 将独立的 "#数字" 集号规整为 "E数字"，保留 C#10 / #10a 原样不误伤（Neo）。
	working = normalizeHashEpisode(working)
	result.Customization = extractCustomization(working, opts.Customization)
	if result.Customization == "" && rawWorking != working {
		result.Customization = extractCustomization(rawWorking, opts.Customization)
	}
	result.ResourceTeam = extractResourceTeam(working, rawWorking, opts.CustomReleaseGroups)

	if match := seasonEpisodeRE.FindStringSubmatchIndex(working); match != nil {
		result.BeginSeason = numberFromMatch(working, match, 1)
		result.EndSeason = numberFromMatch(working, match, 2)
		result.BeginEpisode = numberFromMatch(working, match, 3)
		result.EndEpisode = numberFromMatch(working, match, 4)
		result.Type = TypeTV
	} else if match := seasonRE.FindStringSubmatchIndex(working); match != nil {
		result.BeginSeason = numberFromMatch(working, match, 1)
		result.EndSeason = numberFromMatch(working, match, 2)
		result.Type = TypeTV
	}
	if match := chineseSeasonRE.FindStringSubmatch(working); match != nil && result.BeginSeason == 0 {
		result.BeginSeason = parseNumber(match[1])
		result.Type = TypeTV
	}
	if match := chineseEpisodeRE.FindStringSubmatch(working); match != nil && result.BeginEpisode == 0 {
		result.BeginEpisode = parseNumber(match[1])
		result.Type = TypeTV
	}
	if result.BeginEpisode == 0 {
		if match := standaloneEpisodeRE.FindStringSubmatchIndex(working); match != nil {
			begin := numberFromMatch(working, match, 1)
			end := numberFromMatch(working, match, 2)
			if begin > 0 {
				result.BeginEpisode = begin
				if end >= begin && !(end >= 1900 && end <= 2155) {
					result.EndEpisode = end
				}
				result.Type = TypeTV
			}
		}
	}
	bracketCount := max(len(bracketRE.FindAllString(working, -1)), len(bracketRE.FindAllString(rawWorking, -1)))
	if result.BeginEpisode == 0 && result.Type != TypeMovie && (result.Type == TypeTV || bracketCount >= 2) {
		for _, match := range bracketEpisodeRE.FindAllStringSubmatch(working, -1) {
			episode, _ := strconv.Atoi(match[1])
			if isPlausibleAnimeEpisode(episode) {
				result.BeginEpisode = episode
				break
			}
		}
		if result.BeginEpisode == 0 && bracketCount >= 2 {
			if match := animeHyphenEpisodeRE.FindStringSubmatch(working); match != nil {
				episode, _ := strconv.Atoi(match[1])
				if isPlausibleAnimeEpisode(episode) {
					result.BeginEpisode = episode
				}
			}
		}
	}
	if match := rangeFinRE.FindStringSubmatch(working); match != nil && result.BeginEpisode == 0 {
		begin, _ := strconv.Atoi(match[1])
		end, _ := strconv.Atoi(match[2])
		if begin > 0 && begin <= end && !(begin >= 1900 && end <= 2155) {
			result.BeginEpisode, result.EndEpisode, result.Type = begin, end, TypeTV
		}
	}

	if matches := yearRE.FindAllStringSubmatch(working, -1); len(matches) > 0 {
		result.Year = matches[len(matches)-1][1]
	}
	if match := resolutionRE.FindStringSubmatch(working); match != nil {
		result.Resolution = match[1] + "p"
	} else if fourKRE.MatchString(working) {
		result.Resolution = "2160p"
	}
	if match := fpsRE.FindStringSubmatch(working); match != nil {
		result.FPS, _ = strconv.Atoi(match[1])
	}
	result.ResourceType = resourceType(working)
	result.ResourceEffect = resourceEffect(working)
	if match := codecRE.FindStringSubmatch(working); match != nil {
		result.VideoEncode = strings.ReplaceAll(strings.ToUpper(strings.ReplaceAll(match[1], ".", "")), "X", "x")
		if strings.EqualFold(match[1], "hevc") {
			result.VideoEncode = "HEVC"
		}
	}
	if match := bitRE.FindStringSubmatch(working); match != nil {
		result.VideoBit = match[1] + "bit"
	}
	if match := audioRE.FindStringSubmatch(working); match != nil {
		result.AudioEncode = normalizeAudio(match[1])
	}
	result.Part = part(working)
	result.ChineseName, result.EnglishName = extractNames(working, result, opts.CustomReleaseGroups)
	if result.Type == TypeUnknown && result.BeginEpisode > 0 {
		result.Type = TypeTV
	}
	return result
}

// ParseWithSubtitle 对齐 V2 `MetaInfo(title, subtitle)`：先解析主标题保证英文名/年份/季集与技术规格不受副标题干扰，
// 再从 PT 站点副标题中剥离促销徽章并补全中文片名与缺失的中文季集信息。
func ParseWithSubtitle(title, subtitle string, options Options) ParseResult {
	opts := effectiveOptions(options)
	noGlobalOpts := opts
	noGlobalOpts.DisableGlobalDefaults = true
	result := Parse(title, noGlobalOpts)
	sub := strings.TrimSpace(subtitle)
	if sub == "" {
		return result
	}
	if len(opts.CustomWords) > 0 {
		var applied []string
		sub, applied = applyCustomWords(sub, opts.CustomWords)
		if len(applied) > 0 {
			result.AppliedWords = mergeUniqueWords(result.AppliedWords, applied)
		}
	}
	if result.Customization == "" && len(opts.Customization) > 0 {
		result.Customization = extractCustomization(sub, opts.Customization)
	}
	sub = extractMetaTags(sub, &result)
	sub = strings.TrimSpace(subtitlePromoRE.ReplaceAllString(sub, ""))
	sub = strings.TrimSpace(subtitleBadgeRE.ReplaceAllString(sub, ""))
	sub = strings.TrimSpace(subtitleShowTag.ReplaceAllString(sub, ""))

	applySubtitleSeasonEpisodes(&result, sub)

	// 对齐 V2 `MetaVideo.__init__`：仅在无英文片名，或英文片名为中文拼音且词数与中文片名等长时从副标题补全中文名。
	if result.ChineseName == "" {
		if cn := extractChineseTitleFromSubtitle(sub); cn != "" {
			if result.EnglishName == "" || (isLikelyPinyinTitle(result.EnglishName) && len([]rune(cn)) == len(strings.Fields(result.EnglishName))) {
				result.ChineseName = cn
			}
		}
	}
	return result
}

func isLikelyPinyinTitle(name string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(name)))
	if len(fields) == 0 {
		return false
	}
	for _, token := range fields {
		if !pinyinSyllableRE.MatchString(token) {
			return false
		}
	}
	return true
}

var pinyinSyllableRE = regexp.MustCompile(`^(?:[bpmfdtnlgkhjqxrzcsyw]?h?)?(?:a|o|e|i|u|v|ai|ei|ui|ao|ou|iu|ie|ve|er|an|en|in|un|vn|ang|eng|ing|ong|ia|iao|ian|iang|iong|ua|uo|uai|uan|uang)$`)

func extractChineseTitleFromSubtitle(sub string) string {
	// 移除副标题中的方括号字幕/版本说明（如 [国语/多语字幕]、[软字幕版]）
	cleaned := bracketRE.ReplaceAllStringFunc(sub, func(m string) string {
		inner := strings.Trim(m, "[]【】 ")
		if isNoiseBracketTag(inner) {
			return " "
		}
		return " | " + inner + " | "
	})
	for _, block := range strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == '|' || r == '/' || r == '*'
	}) {
		seg := strings.TrimSpace(block)
		seg = strings.TrimSpace(subtitlePromoRE.ReplaceAllString(seg, ""))
		seg = strings.TrimSpace(subtitleBadgeRE.ReplaceAllString(seg, ""))
		seg = strings.TrimSpace(subtitleShowTag.ReplaceAllString(seg, ""))
		if seg == "" || subtitleMetaKey.MatchString(seg) {
			continue
		}
		// 截断季集描述及其后续部分（如 "午夜规则 第01季 第08集"、"古乐风华录 全20集"）
		for _, re := range []*regexp.Regexp{chineseSeasonRE, chineseEpisodeRE, subtitleTotalEp, seasonEpisodeRE, standaloneEpisodeRE} {
			if loc := re.FindStringIndex(seg); loc != nil {
				seg = strings.TrimSpace(seg[:loc[0]])
			}
		}
		seg = strings.TrimSpace(subtitleRegionRE.ReplaceAllString(seg, ""))
		seg = strings.Trim(seg, " -:_[]【】()")
		if seg == "" || !containsCJK(seg) {
			continue
		}
		// 若同一字段并列了中日/中泰/中英多语名（如 "午夜规则 午夜規則 กฎหลังเที่ยงคืน"），取首段中文词组
		fields := strings.Fields(seg)
		if len(fields) > 1 && isAllChinese(fields[0]) {
			if !isAllChinese(fields[1]) || fields[0] != fields[1] {
				// 保留连续纯中文主名（但若第 2 段是繁体异体或外文则只取第 1 段）
				if !isAllChinese(fields[1]) || len([]rune(fields[0])) == len([]rune(fields[1])) {
					seg = fields[0]
				}
			}
		}
		if isNameCandidate(seg) {
			return seg
		}
	}
	return ""
}

func extractMetaTags(input string, result *ParseResult) string {
	return metaTagRE.ReplaceAllStringFunc(input, func(value string) string {
		inside := strings.Trim(value, "{}[]")
		if !strings.Contains(inside, "=") {
			return value
		}
		for _, field := range strings.Split(inside, ";") {
			parts := strings.SplitN(strings.TrimSpace(field), "=", 2)
			if len(parts) != 2 {
				continue
			}
			key, item := strings.ToLower(strings.TrimSpace(parts[0])), strings.TrimSpace(parts[1])
			switch key {
			case "tmdbid", "tmdb":
				result.MediaSource, result.MediaID = "tmdb", item
			case "doubanid", "douban":
				result.MediaSource, result.MediaID = "douban", item
			case "bangumiid", "bangumi":
				result.MediaSource, result.MediaID = "bangumi", item
			case "anilistid", "anilist":
				result.MediaSource, result.MediaID = "anilist", item
			case "type":
				if strings.EqualFold(item, "tv") || strings.Contains(item, "剧") {
					result.Type = TypeTV
				} else if strings.EqualFold(item, "movie") || strings.Contains(item, "影") {
					result.Type = TypeMovie
				}
			case "s":
				result.BeginSeason, _ = strconv.Atoi(item)
			case "g":
				result.EpisodeGroup = item
			}
		}
		return " "
	})
}

func extractNames(input string, result ParseResult, customGroups []string) (string, string) {
	isReleaseOrCustomTag := func(candidate string) bool {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "" {
			return true
		}
		if result.ResourceTeam != "" && strings.EqualFold(trimmed, result.ResourceTeam) {
			return true
		}
		if result.Customization != "" && (strings.EqualFold(trimmed, result.Customization) || containsCustomizationToken(trimmed, result.Customization)) {
			return true
		}
		if len(customGroups) > 0 && isPureCustomReleaseGroupTag(trimmed, customGroups) {
			return true
		}
		return false
	}

	candidates := make([]string, 0, 6)
	for _, match := range bracketRE.FindAllStringSubmatch(input, -1) {
		candidate := cleanDisplay(match[1])
		if candidate == "" {
			candidate = cleanDisplay(match[2])
		}
		if isReleaseOrCustomTag(candidate) {
			continue
		}
		for _, partCandidate := range splitBilingualCandidate(candidate) {
			if isNameCandidate(partCandidate) && !isReleaseOrCustomTag(partCandidate) {
				candidates = append(candidates, partCandidate)
			}
		}
	}
	withoutBrackets := stripBracketsStopAtTechnical(input, isReleaseOrCustomTag)
	clean := normalizeSeparators(withoutBrackets)
	if strings.TrimSpace(clean) == "" && len(candidates) == 0 {
		clean = normalizeSeparators(crc32WrappedRE.ReplaceAllString(input, " "))
	}
	stop := firstTechnicalIndex(clean)
	if stop > 0 {
		rawPrefix := strings.TrimSpace(clean[:stop])
		prefixes := splitBilingualCandidate(rawPrefix)
		prepend := make([]string, 0, len(prefixes))
		for _, p := range prefixes {
			cleanedPrefix := cleanDisplay(p)
			if isNameCandidate(cleanedPrefix) && !isReleaseOrCustomTag(cleanedPrefix) {
				prepend = append(prepend, cleanedPrefix)
			}
		}
		if len(prepend) > 0 {
			candidates = append(prepend, candidates...)
		}
	}
	var chinese, english string
	for _, candidate := range candidates {
		candidate = strings.Trim(candidate, " -:[]()")
		candidate = cleanDisplay(chineseSeasonRE.ReplaceAllString(candidate, ""))
		candidate = cleanDisplay(chineseEpisodeRE.ReplaceAllString(candidate, ""))
		if candidate == "" || isTechnical(candidate) || isReleaseOrCustomTag(candidate) {
			continue
		}
		if containsCJK(candidate) && chinese == "" {
			chinese = candidate
		}
		if !containsCJK(candidate) && english == "" {
			english = titleCase(candidate)
		}
	}
	if chinese == "" && english == "" {
		fallback := strings.TrimSpace(cleanDisplay(clean[:max(0, stop)]))
		if !isReleaseOrCustomTag(fallback) && !(isAllDigits(fallback) && stop == len(clean)) {
			if containsCJK(fallback) {
				chinese = fallback
			} else {
				english = titleCase(fallback)
			}
		}
	}
	return chinese, english
}

func stripBracketsStopAtTechnical(input string, isReleaseOrCustomTag func(string) bool) string {
	cleaned := crc32WrappedRE.ReplaceAllString(input, " ")
	matches := bracketRE.FindAllStringSubmatchIndex(cleaned, -1)
	if len(matches) == 0 {
		return cleaned
	}
	var out strings.Builder
	out.Grow(len(cleaned))
	prev := 0
	for _, m := range matches {
		out.WriteString(cleaned[prev:m[0]])
		inner := cleanDisplay(extractBracketInner(cleaned, m))
		if containsLetterOrCJK(out.String()) && (!isNameCandidate(inner) || isReleaseOrCustomTag(inner)) {
			return out.String()
		}
		out.WriteByte(' ')
		prev = m[1]
	}
	out.WriteString(cleaned[prev:])
	return out.String()
}

func firstTechnicalIndex(value string) int {
	best := len(value)
	patterns := []*regexp.Regexp{seasonEpisodeRE, seasonRE, standaloneEpisodeRE, chineseSeasonRE, chineseEpisodeRE, animeHyphenEpisodeRE, yearRE, resolutionRE, fourKRE, codecRE, audioRE, fpsRE}
	for _, pattern := range patterns {
		if loc := pattern.FindStringIndex(value); loc != nil && loc[0] < best {
			best = loc[0]
		}
	}
	if best == len(value) {
		return len(value)
	}
	return best
}

func isPlausibleAnimeEpisode(episode int) bool {
	return episode > 0 && episode < 10000 &&
		!(episode >= 1900 && episode <= 2155) &&
		episode != 480 && episode != 576 && episode != 720 &&
		episode != 1080 && episode != 1440 && episode != 2160
}

func splitBilingualCandidate(value string) []string {
	slashParts := splitBilingualSlashCandidate(value)
	out := make([]string, 0, len(slashParts))
	for _, p := range slashParts {
		out = append(out, splitBilingualSpaceCandidate(p)...)
	}
	return out
}

func splitBilingualSpaceCandidate(value string) []string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || !containsCJK(trimmed) {
		return []string{trimmed}
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return []string{trimmed}
	}
	hasCJKToken := false
	hasLatinToken := false
	for _, f := range fields {
		if containsCJK(f) {
			hasCJKToken = true
		} else if containsLatinLetter(f) {
			hasLatinToken = true
		}
	}
	if !hasCJKToken || !hasLatinToken {
		return []string{trimmed}
	}
	var cnParts, enParts []string
	lastLang := ""
	for _, f := range fields {
		if containsCJK(f) {
			cnParts = append(cnParts, f)
			lastLang = "cn"
			continue
		}
		if containsLatinLetter(f) {
			enParts = append(enParts, f)
			lastLang = "en"
			continue
		}
		switch lastLang {
		case "en":
			enParts = append(enParts, f)
		case "cn":
			if containsDigit(f) {
				cnParts = append(cnParts, f)
			}
		}
	}
	out := make([]string, 0, 2)
	if cn := strings.TrimSpace(strings.Join(cnParts, " ")); cn != "" {
		out = append(out, cn)
	}
	if en := strings.TrimSpace(strings.Join(enParts, " ")); en != "" {
		out = append(out, en)
	}
	if len(out) == 0 {
		return []string{trimmed}
	}
	return out
}

func splitBilingualSlashCandidate(value string) []string {
	trimmed := strings.TrimSpace(value)
	if !strings.Contains(trimmed, "/") {
		return []string{trimmed}
	}
	// 仅在显式 ` / ` 分隔或斜杠两侧一侧含汉字另一侧不含汉字时拆分双语别名，保留 `Fate/stay night` 等带斜杠原名。
	parts := strings.Split(trimmed, "/")
	hasSpacedSlash := strings.Contains(trimmed, " / ")
	hasCJK := false
	hasNonCJK := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if containsCJK(p) {
			hasCJK = true
		} else if containsLetterOrCJK(p) {
			hasNonCJK = true
		}
	}
	if !hasSpacedSlash && !(hasCJK && hasNonCJK) {
		return []string{trimmed}
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{trimmed}
	}
	return out
}

func containsCustomizationToken(candidate, customization string) bool {
	for _, token := range strings.Split(customization, "@") {
		if token = strings.TrimSpace(token); token != "" && strings.EqualFold(candidate, token) {
			return true
		}
	}
	return false
}

func extractCustomization(input string, patterns []string) string {
	if strings.TrimSpace(input) == "" || len(patterns) == 0 {
		return ""
	}
	seen := make(map[string]struct{})
	matchedTokens := make([]string, 0, 2)
	for index, raw := range patterns {
		if index >= maxCustomWordRules {
			break
		}
		for _, line := range strings.Split(raw, "\n") {
			pattern := strings.TrimSpace(strings.TrimRight(line, "\r\n"))
			if pattern == "" || strings.HasPrefix(pattern, "#") || len(pattern) > maxCustomWordLength {
				continue
			}
			re, ok := getCompiledCustomizationPCRE(pattern)
			if !ok {
				continue
			}
			match, err := re.FindStringMatch(input)
			for err == nil && match != nil {
				token := strings.TrimSpace(match.String())
				if token != "" {
					key := strings.ToLower(token)
					if _, exists := seen[key]; !exists {
						seen[key] = struct{}{}
						matchedTokens = append(matchedTokens, token)
					}
				}
				if match.Length == 0 {
					break
				}
				match, err = re.FindNextMatch(match)
			}
		}
	}
	return strings.Join(matchedTokens, "@")
}

var (
	compiledCustomMetaMu    sync.Mutex
	compiledCustomMetaRules = make(map[string]*regexp2.Regexp)
)

func getCompiledCustomizationPCRE(pattern string) (*regexp2.Regexp, bool) {
	key := "cust:" + pattern
	compiledCustomMetaMu.Lock()
	if existing, found := compiledCustomMetaRules[key]; found {
		compiledCustomMetaMu.Unlock()
		return existing, existing != nil
	}
	compiledCustomMetaMu.Unlock()

	re, err := compilePCREPattern(pattern, regexp2.IgnoreCase)
	compiledCustomMetaMu.Lock()
	defer compiledCustomMetaMu.Unlock()
	if len(compiledCustomMetaRules) >= maxCompiledWordRules {
		compiledCustomMetaRules = make(map[string]*regexp2.Regexp)
	}
	if err != nil {
		compiledCustomMetaRules[key] = nil
		return nil, false
	}
	compiledCustomMetaRules[key] = re
	return re, true
}

func getCompiledReleaseGroupPCRE(pattern string) (*regexp2.Regexp, bool) {
	key := "grp:" + pattern
	compiledCustomMetaMu.Lock()
	if existing, found := compiledCustomMetaRules[key]; found {
		compiledCustomMetaMu.Unlock()
		return existing, existing != nil
	}
	compiledCustomMetaMu.Unlock()

	wrapped := `(?<![A-Za-z0-9])(?:` + pattern + `)(?![A-Za-z0-9])`
	re, err := compilePCREPattern(wrapped, regexp2.IgnoreCase)
	compiledCustomMetaMu.Lock()
	defer compiledCustomMetaMu.Unlock()
	if len(compiledCustomMetaRules) >= maxCompiledWordRules {
		compiledCustomMetaRules = make(map[string]*regexp2.Regexp)
	}
	if err != nil {
		compiledCustomMetaRules[key] = nil
		return nil, false
	}
	compiledCustomMetaRules[key] = re
	return re, true
}

func matchCustomReleaseGroups(input string, groups []string) string {
	if strings.TrimSpace(input) == "" || len(groups) == 0 {
		return ""
	}
	// 若首部方括号是联合字幕组（如 `[喵萌奶茶屋&LoliHouse]`）且各子项均命中自定义制作组，保留完整联合组名。
	if m := bracketRE.FindStringSubmatch(strings.TrimSpace(input)); len(m) >= 3 {
		inner := strings.TrimSpace(m[1])
		if inner == "" {
			inner = strings.TrimSpace(m[2])
		}
		if strings.ContainsAny(inner, "&×+") && isPureCustomReleaseGroupTag(inner, groups) {
			return inner
		}
	}
	best := ""
	bestRuneLen := 0
	for index, raw := range groups {
		if index >= maxCustomWordRules {
			break
		}
		for _, line := range strings.Split(raw, "\n") {
			pattern := strings.TrimSpace(strings.TrimRight(line, "\r\n"))
			if pattern == "" || strings.HasPrefix(pattern, "#") || len(pattern) > maxCustomWordLength {
				continue
			}
			re, ok := getCompiledReleaseGroupPCRE(pattern)
			if !ok {
				continue
			}
			match, err := re.FindStringMatch(input)
			if err != nil || match == nil {
				continue
			}
			candidate := strings.TrimSpace(match.String())
			if candidate == "" {
				continue
			}
			if strings.EqualFold(candidate, pattern) {
				candidate = pattern
			}
			if n := len([]rune(candidate)); n > bestRuneLen {
				best = candidate
				bestRuneLen = n
			}
		}
	}
	return best
}

func isPureCustomReleaseGroupTag(tag string, groups []string) bool {
	parts := strings.FieldsFunc(tag, func(r rune) bool {
		return r == '&' || r == '×' || r == '+'
	})
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		matched := matchCustomReleaseGroups(part, groups)
		if matched == "" || !strings.EqualFold(matched, part) {
			return false
		}
	}
	return true
}

var builtinReleaseGroupRE = regexp.MustCompile(
	`(?i)(?:^|[\s.\-_@\[\(【])(` +
		`FF(?:(?:A|WE)B|CD|E(?:DU|B)|TV)|` +
		`Audies|AD(?:Audio|E(?:book|)|Music|Web)|` +
		`BeiTai|Bts(?:CHOOL|HD|PAD|TV)|Zone|CarPT|` +
		`CHD(?:Bits|PAD|(?:|HK)TV|WEB|)|StBOX|OneHD|Lee|xiaopie|` +
		`(?:(?:iNT|(?:HALFC|Mini(?:S|H|FH)D))-|)TLF|` +
		`(?:DG|GBWE)B|Hares(?:(?:M|T)V|Web|)|` +
		`HDA(?:pad|rea|TV)|EPiC|` +
		`HDC(?:hina|TV|)|k9611|tudou|iHD|` +
		`D(?:ream|BTV)|(?:HD|QHstudI)o|beAst(?:TV|)|` +
		`HDH(?:ome|Pad|TV|WEB|)|HDPT(?:Web|)|` +
		`HDS(?:ky|TV|Pad|WEB|)|AQLJ|HDZ(?:one|)|` +
		`HHWEB|HTPT|FRDS|Yumi|cXcY|` +
		`L(?:eague(?:(?:C|H)D|(?:M|T)V|NF|WEB)|HD)|i18n|CiNT|` +
		`MTeam(?:TV|)|MPAD|MWeb|` +
		`Our(?:Bits|TV)|FLTTH|Ao|PbK|MGs|iLove(?:HD|TV)|` +
		`Panda|AilMWeb|PiGo(?:NF|(?:H|WE)B)|` +
		`PTer(?:DIY|Game|(?:M|T)V|WEB|)|` +
		`PTH(?:Audio|eBook|music|ome|tv|WEB|)|` +
		`PTsbao|OPS|F(?:Fans(?:AIeNcE|BD|D(?:VD|IY)|TV|WEB)|HDMv)|SGXT|` +
		`PuTao|CMCT(?:V|)|Shark(?:WEB|DIY|TV|MV|)|TJUPT|` +
		`TTG|WiKi|NGB|DoA|(?:ARi|ExRE)N|` +
		`B(?:MDru|eyondHD|TN)|C(?:fandora|trlhd|MRG)|DON|EVO|FLUX|HONE(?:yG|)|` +
		`N(?:oGroup|T(?:b|G))|PandaMoon|SMURF|T(?:EPES|aengoo|rollHD)|` +
		`ANi|HYSUB|KTXP|LoliHouse|MCE|Nekomoe kissaten|SweetSub|MingY|` +
		`(?:Lilith|NC)-Raws|织梦字幕组|枫叶字幕组|猎户手抄部|喵萌奶茶屋|漫猫字幕社|` +
		`霜庭云花Sub|北宇治字幕组|氢气烤肉架|云歌字幕组|萌樱字幕组|极影字幕社|悠哈璃羽字幕社|` +
		`❀拨雪寻春❀|沸羊羊(?:制作|字幕组)|(?:桜|樱)都字幕组|` +
		`FROG(?:E|Web|)|UB(?:its|WEB|TV)` +
		`)(?:$|[\s.\-_@\]\)】])`,
)

func matchBuiltinReleaseGroups(input string) string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return ""
	}
	matches := builtinReleaseGroupRE.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return ""
	}
	// 对齐 V2 `ReleaseGroupsMatcher.match`：取最后一个命中的已知制作组，避免误把标题词当作制作组。
	return strings.TrimSpace(matches[len(matches)-1][1])
}

func extractResourceTeam(working, rawWorking string, customGroups []string) string {
	if team := matchCustomReleaseGroups(working, customGroups); team != "" {
		return team
	}
	if rawWorking != working {
		if team := matchCustomReleaseGroups(rawWorking, customGroups); team != "" {
			return team
		}
	}
	if team := extractLeadingSubgroupBracket(working); team != "" {
		return team
	}
	if rawWorking != working {
		if team := extractLeadingSubgroupBracket(rawWorking); team != "" {
			return team
		}
	}
	if team := matchBuiltinReleaseGroups(working); team != "" {
		return team
	}
	if rawWorking != working {
		if team := matchBuiltinReleaseGroups(rawWorking); team != "" {
			return team
		}
	}
	return ""
}

func extractTrailingReleaseGroup(input string) string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return ""
	}
	cleaned := strings.TrimSpace(trailingBracketTagRE.ReplaceAllString(trimmed, ""))
	m := trailingGroupRE.FindStringSubmatch(cleaned)
	if len(m) < 2 {
		return ""
	}
	candidate := strings.TrimSpace(m[1])
	switch strings.ToUpper(candidate) {
	case "", "DL", "RIP", "RAY", "HD", "HDR", "HDR10", "DV", "AAC", "AC3", "DTS", "FLAC",
		"X264", "X265", "H264", "H265", "HEVC", "AVC", "10BIT", "8BIT", "1080P", "2160P", "720P", "4K", "BIT", "MA":
		return ""
	}
	if len(candidate) < 2 || len(candidate) > 24 {
		return ""
	}
	if _, err := strconv.Atoi(candidate); err == nil {
		return ""
	}
	return candidate
}

func extractLeadingSubgroupBracket(input string) string {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "【") {
		return ""
	}
	brackets := bracketRE.FindAllStringSubmatchIndex(trimmed, -1)
	if len(brackets) < 2 || brackets[0][0] != 0 {
		return ""
	}
	firstInner := extractBracketInner(trimmed, brackets[0])
	if firstInner == "" || len([]rune(firstInner)) > 28 || isTechnical(firstInner) || isNoiseBracketTag(firstInner) || !containsLetterOrCJK(firstInner) {
		return ""
	}
	// 全方括号番剧格式：`[SubGroup][Title][1150][1080P]` —— 第 1、2 个方括号均为非技术名称候选时，第 1 个为字幕组。
	if len(brackets) >= 3 {
		between := strings.TrimSpace(trimmed[brackets[0][1]:brackets[1][0]])
		secondInner := extractBracketInner(trimmed, brackets[1])
		if between == "" && isNameCandidate(secondInner) {
			if isLikelySubgroupToken(firstInner, secondInner) {
				return firstInner
			}
		}
	}
	// `[SubGroup] Title - 01 [1080p]` 格式：首方括号后紧跟非方括号片名，且后面仍有技术/集数方括号。
	betweenFirstAndSecond := strings.TrimSpace(trimmed[brackets[0][1]:brackets[1][0]])
	if betweenFirstAndSecond != "" {
		cleanBetween := normalizeSeparators(betweenFirstAndSecond)
		stop := firstTechnicalIndex(cleanBetween)
		titleSegment := strings.TrimSpace(cleanDisplay(cleanBetween[:max(0, stop)]))
		if isNameCandidate(titleSegment) && isLikelySubgroupToken(firstInner, titleSegment) {
			return firstInner
		}
	}
	return ""
}

func extractBracketInner(s string, idx []int) string {
	if len(idx) >= 4 && idx[2] >= 0 && idx[3] >= 0 {
		return strings.TrimSpace(s[idx[2]:idx[3]])
	}
	if len(idx) >= 6 && idx[4] >= 0 && idx[5] >= 0 {
		return strings.TrimSpace(s[idx[4]:idx[5]])
	}
	return ""
}

func isLikelySubgroupToken(firstBracket, followingTitle string) bool {
	if !containsCJK(firstBracket) {
		return true
	}
	for _, marker := range []string{"字幕", "压制", "汉化", "漢化", "工作室", "制作组", "製作組"} {
		if strings.Contains(firstBracket, marker) {
			return true
		}
	}
	// 若首方括号含汉字而后续片名也是汉字（如 `[新组] 葬送的芙莉莲 [01][1080p]`），首方括号不是中英双语译名而是字幕组；
	// 反之 `[中文译名].English.Title.2026...[1080p]` 中后续片名无汉字，保留首方括号作为中文片名。
	return containsCJK(followingTitle)
}

func resourceType(value string) string {
	upper := strings.ToUpper(value)
	compact := strings.ReplaceAll(upper, "-", "")
	if strings.Contains(compact, "WEBDL") {
		return "WEB-DL"
	}
	if strings.Contains(compact, "WEBRIP") {
		return "WEBRip"
	}
	if strings.Contains(compact, "BLURAY") {
		if strings.Contains(upper, "REMUX") {
			return "BluRay REMUX"
		}
		return "BluRay"
	}
	for _, item := range []string{"BDRIP", "DVDRIP", "HDTV", "HDDVD"} {
		if strings.Contains(upper, item) {
			return item
		}
	}
	return ""
}

func resourceEffect(value string) string {
	upper := strings.ToUpper(strings.ReplaceAll(value, " ", ""))
	for _, item := range []string{"HDRVIVID", "HDR10+", "HDR10PLUS", "DOVI", "DOLBYVISION", "HDR", "HLG", "3D"} {
		if strings.Contains(upper, item) {
			if item == "HDR10PLUS" {
				return "HDR10+"
			}
			if item == "DOLBYVISION" {
				return "DoVi"
			}
			return item
		}
	}
	return ""
}

var audioCodecChannelSplitRE = regexp.MustCompile(`(?i)\b(DDP|DD\+|DD|AAC|DTS|LPCM|FLAC|OPUS|VORBIS|TRUEHD)(\d(?:\.\d)?)\b`)

func normalizeAudio(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	// 保护声道小数点（如 5.1 / 7.1 / 2.0），对齐 V2 `MetaVideo.__init_audio_encode` 输出 `DDP 5.1`。
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '.' {
			prevDigit := i > 0 && trimmed[i-1] >= '0' && trimmed[i-1] <= '9'
			nextDigit := i+1 < len(trimmed) && trimmed[i+1] >= '0' && trimmed[i+1] <= '9'
			if prevDigit && nextDigit {
				b.WriteByte('.')
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteByte(trimmed[i])
	}
	normalized := audioCodecChannelSplitRE.ReplaceAllString(b.String(), "$1 $2")
	return strings.Join(strings.Fields(normalized), " ")
}

func part(value string) string {
	match := partRE.FindStringSubmatch(value)
	if match == nil {
		return ""
	}
	return match[1] + match[2]
}

func normalizeSeparators(value string) string {
	value = strings.NewReplacer(".", " ", "_", " ", "|", " ", "–", "-", "—", "-").Replace(value)
	return strings.Join(strings.Fields(value), " ")
}

func cleanDisplay(value string) string {
	value = normalizeSeparators(value)
	value = strings.Trim(value, "[]【】() ")
	return strings.Join(strings.Fields(value), " ")
}

func splitMediaExtension(value string) (string, bool) {
	ext := filepath.Ext(value)
	switch strings.ToLower(ext) {
	case ".mkv", ".mp4", ".avi", ".mov", ".wmv", ".m2ts", ".ts", ".flv", ".webm", ".iso",
		".rmvb", ".rm", ".asf", ".divx", ".mpg", ".mpeg", ".mpe", ".vob", ".3gp", ".strm",
		".srt", ".ass", ".ssa", ".sup", ".sub", ".vtt",
		".mp3", ".flac", ".aac", ".m4a", ".wav", ".ogg", ".ape":
		return strings.TrimSuffix(value, ext), true
	default:
		return value, false
	}
}

func trimVideoExtension(value string) string {
	trimmed, _ := splitMediaExtension(value)
	return trimmed
}

func isTechnical(value string) bool {
	trimmed := strings.TrimSpace(value)
	if crc32TokenRE.MatchString(trimmed) {
		return true
	}
	padded := " " + value + " "
	upper := strings.ToUpper(strings.ReplaceAll(value, "-", ""))
	return resolutionRE.MatchString(padded) ||
		codecRE.MatchString(padded) ||
		seasonEpisodeRE.MatchString(padded) ||
		seasonRE.MatchString(padded) ||
		standaloneEpisodeRE.MatchString(padded) ||
		strings.Contains(upper, "WEB") ||
		strings.Contains(upper, "BLURAY")
}

func isNoiseBracketTag(value string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		return true
	}
	if _, ok := noiseBracketWords[trimmed]; ok {
		return true
	}
	if strings.Contains(trimmed, "字幕组") || strings.Contains(trimmed, "字幕社") || strings.Contains(trimmed, "字幕屋") {
		return false
	}
	for _, marker := range []string{
		"字幕", "简繁中字", "双语中字", "国语中字", "粤语中字",
		"双语", "多语", "内封", "内嵌", "外挂", "软字幕", "硬字幕",
		"fps版", "高码版", "臻彩", "杜比视界", "剩余时间",
	} {
		if strings.Contains(trimmed, marker) {
			return true
		}
	}
	return false
}

func isNameCandidate(value string) bool {
	if value == "" || isTechnical(value) || isNoiseBracketTag(value) || yearRE.MatchString(" "+value+" ") {
		return false
	}
	return containsLetterOrCJK(value)
}

func containsLetterOrCJK(value string) bool {
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func containsCJK(value string) bool {
	for _, r := range value {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func containsLatinLetter(value string) bool {
	for _, r := range value {
		if unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func containsDigit(value string) bool {
	for _, r := range value {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isAllChinese(value string) bool {
	seen := false
	for _, r := range value {
		if r == ' ' {
			continue
		}
		if r < '\u4e00' || r > '\u9fff' {
			return false
		}
		seen = true
	}
	return seen
}

func titleCase(value string) string {
	words := strings.Fields(value)
	for i, word := range words {
		if word == "" {
			continue
		}
		letters := []rune(strings.ToLower(word))
		if len(letters) > 0 {
			letters[0] = unicode.ToUpper(letters[0])
		}
		words[i] = string(letters)
	}
	return strings.Join(words, " ")
}

func parseNumber(value string) int {
	normalized := strings.NewReplacer("弐", "二", "参", "三").Replace(strings.TrimSpace(value))
	result, _ := parseLocalizedNumber(normalized)
	return result
}

func normalizeHashEpisode(title string) string {
	if !strings.Contains(title, "#") {
		return title
	}
	return hashEpisodeRE.ReplaceAllStringFunc(title, func(m string) string {
		parts := hashEpisodeRE.FindStringSubmatch(m)
		if len(parts) != 4 {
			return m
		}
		ep, err := strconv.Atoi(parts[2])
		if err != nil || ep <= 0 || (ep >= 1900 && ep <= 2155) {
			return m
		}
		return parts[1] + "E" + parts[2] + parts[3]
	})
}

func mergeUniqueWords(base, extra []string) []string {
	merged := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]struct{}, len(base)+len(extra))
	for _, w := range base {
		if _, ok := seen[w]; !ok {
			seen[w] = struct{}{}
			merged = append(merged, w)
		}
	}
	for _, w := range extra {
		if _, ok := seen[w]; !ok {
			seen[w] = struct{}{}
			merged = append(merged, w)
		}
	}
	return merged
}

func isPrecededBySubtitleNegation(text string, matchStart int) bool {
	if matchStart <= 0 || matchStart > len(text) {
		return false
	}
	prefix := strings.TrimRightFunc(text[:matchStart], unicode.IsSpace)
	for _, neg := range []string{"不包含", "不包括", "不含"} {
		if strings.HasSuffix(prefix, neg) {
			return true
		}
	}
	return false
}

func isPrecededByAllQuantifier(text string, matchStart int) bool {
	if matchStart <= 0 || matchStart > len(text) {
		return false
	}
	prefix := strings.TrimRightFunc(text[:matchStart], unicode.IsSpace)
	return strings.HasSuffix(prefix, "全") || strings.HasSuffix(prefix, "共")
}

func isJapaneseSeasonPeriod(alias string, period int, priorSeasons map[int]bool) bool {
	if period < 0 || period > 100 {
		return false
	}
	if japaneseKanaRE.MatchString(alias) {
		return true
	}
	if priorSeasons[period] {
		// 平行译名片段（如 "王者天下 第五季 / Kingdom 第5期"）不含「第M季」但与前序片段季号一致，按季处理；
		// 同一片段直书 "奔跑吧 第二季 第2期" 的综艺保持按期数（集数）识别。
		hasOwnSeason := false
		for _, loc := range chineseSeasonRE.FindAllStringSubmatchIndex(alias, -1) {
			if !isPrecededBySubtitleNegation(alias, loc[0]) && !isPrecededByAllQuantifier(alias, loc[0]) {
				hasOwnSeason = true
				break
			}
		}
		if !hasOwnSeason {
			return true
		}
	}
	return false
}

func applySubtitleSeasonEpisodes(result *ParseResult, sub string) {
	type epCandidate struct {
		priority int // 0 = explicit range/集/话/全N集, 1 = variety 第N期
		pos      int
		begin    int
		end      int
	}
	var best *epCandidate
	consider := func(c epCandidate) {
		if best == nil || c.priority < best.priority || (c.priority == best.priority && c.pos < best.pos) {
			copyC := c
			best = &copyC
		}
	}

	sections := strings.FieldsFunc(sub, func(r rune) bool {
		return r == '|' || r == '｜' || r == '\n'
	})
	offset := 0
	for _, section := range sections {
		priorSeasons := make(map[int]bool)
		if result.BeginSeason > 0 {
			priorSeasons[result.BeginSeason] = true
		}
		for _, alias := range strings.Split(section, "/") {
			// 1. 非否定的「第N季」
			for _, loc := range chineseSeasonRE.FindAllStringSubmatchIndex(alias, -1) {
				if isPrecededBySubtitleNegation(alias, loc[0]) || isPrecededByAllQuantifier(alias, loc[0]) {
					continue
				}
				s := parseNumber(alias[loc[2]:loc[3]])
				if s > 0 && s <= 100 {
					priorSeasons[s] = true
					if result.BeginSeason == 0 {
						result.BeginSeason = s
						if result.Type == TypeUnknown {
							result.Type = TypeTV
						}
					}
					break
				}
			}
			// 2. 日番「第N期」季号（含日文假名或与平行译名季号一致）
			for _, loc := range chinesePeriodRE.FindAllStringSubmatchIndex(alias, -1) {
				if isPrecededBySubtitleNegation(alias, loc[0]) || isPrecededByAllQuantifier(alias, loc[0]) {
					continue
				}
				p := parseNumber(alias[loc[2]:loc[3]])
				if p > 0 && isJapaneseSeasonPeriod(alias, p, priorSeasons) {
					if result.BeginSeason == 0 {
						result.BeginSeason = p
						if result.Type == TypeUnknown {
							result.Type = TypeTV
						}
					}
					break
				}
			}

			// 3. 集数解析（主标题已有集号时不覆盖）
			if result.BeginEpisode == 0 {
				// Fin/End 集数范围（优先于期数）
				for _, loc := range rangeFinRE.FindAllStringSubmatchIndex(alias, -1) {
					b, _ := strconv.Atoi(alias[loc[2]:loc[3]])
					e, _ := strconv.Atoi(alias[loc[4]:loc[5]])
					if b > 0 && b <= e && e < 10000 && !(b >= 1900 && e <= 2155) {
						consider(epCandidate{priority: 0, pos: offset + loc[0], begin: b, end: e})
					}
				}
				// 方括号集数范围 [01-12] / 【01-12】
				for _, loc := range subtitleBracketRangeRE.FindAllStringSubmatchIndex(alias, -1) {
					b, _ := strconv.Atoi(alias[loc[2]:loc[3]])
					e, _ := strconv.Atoi(alias[loc[4]:loc[5]])
					if b > 0 && b < e && e < 1000 && !(b >= 1900 && e <= 2155) {
						consider(epCandidate{priority: 0, pos: offset + loc[0], begin: b, end: e})
					}
				}
				// 非否定的「第N集/话/幕」
				for _, loc := range chineseEpisodeNoPeriod.FindAllStringSubmatchIndex(alias, -1) {
					if isPrecededBySubtitleNegation(alias, loc[0]) || isPrecededByAllQuantifier(alias, loc[0]) {
						continue
					}
					ep := parseNumber(alias[loc[2]:loc[3]])
					if ep > 0 && ep < 10000 {
						consider(epCandidate{priority: 0, pos: offset + loc[0], begin: ep})
					}
				}
				// 「全N集/话/期」
				for _, loc := range subtitleTotalEp.FindAllStringSubmatchIndex(alias, -1) {
					if total, err := strconv.Atoi(alias[loc[2]:loc[3]]); err == nil && total > 0 && total <= 5000 {
						consider(epCandidate{priority: 0, pos: offset + loc[0], begin: 1, end: total})
					}
				}
				// 综艺「第N期」（排除日番季号）
				for _, loc := range chinesePeriodRE.FindAllStringSubmatchIndex(alias, -1) {
					if isPrecededBySubtitleNegation(alias, loc[0]) || isPrecededByAllQuantifier(alias, loc[0]) {
						continue
					}
					p := parseNumber(alias[loc[2]:loc[3]])
					if p <= 0 || p >= 10000 || isJapaneseSeasonPeriod(alias, p, priorSeasons) {
						continue
					}
					consider(epCandidate{priority: 1, pos: offset + loc[0], begin: p})
				}
			}
			offset += len(alias) + 1
		}
		offset++
	}

	if result.BeginEpisode == 0 && best != nil {
		result.BeginEpisode = best.begin
		result.EndEpisode = best.end
		if result.Type == TypeUnknown {
			result.Type = TypeTV
		}
	}
}

func numberFromMatch(value string, indexes []int, group int) int {
	start, end := indexes[group*2], indexes[group*2+1]
	if start < 0 || end < 0 {
		return 0
	}
	parsed, _ := strconv.Atoi(value[start:end])
	return parsed
}
