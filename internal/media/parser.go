package media

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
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
	CustomWords []string
}

var (
	seasonEpisodeRE  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,3})(?:\s*-\s*S?(\d{1,3}))?(?:\s*E(\d{1,4})(?:\s*-\s*(?:E|S?\d{1,3}\s*E)?(\d{1,4}))?)?`)
	seasonRE         = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,3})(?:\s*-\s*S?(\d{1,3}))?(?:[^A-Za-z0-9]|$)`)
	yearRE           = regexp.MustCompile(`(?:^|[^0-9])(19\d{2}|20\d{2})(?:[^0-9]|$)`)
	resolutionRE     = regexp.MustCompile(`(?i)(?:^|[^0-9])(2160|1440|1080|720|576|480)(?:[pi]|)(?:[^0-9A-Za-z]|$)`)
	fourKRE          = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:4K|UHD)(?:[^A-Za-z0-9]|$)`)
	fpsRE            = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{2,3})\s*FPS(?:[^A-Za-z0-9]|$)`)
	chineseSeasonRE  = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万]+)\s*季`)
	chineseEpisodeRE = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百千万]+)\s*[集话話期幕]`)
	bracketEpisodeRE = regexp.MustCompile(`[\[【](\d{1,4})(?:v\d+)?[\]】]`)
	rangeFinRE       = regexp.MustCompile(`(?i)(?:^|[^0-9])\[?\s*(\d{1,4})\s*-\s*(\d{1,4})\s*(?:FIN|END|完结)(?:\s*\])?(?:[^0-9]|$)`)
	metaTagRE        = regexp.MustCompile(`(?i)\{?\[([^\]]+)\]\}?`)
	bracketRE        = regexp.MustCompile(`\[([^\]]+)\]|【([^】]+)】`)
	codecRE          = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(H\.?26[45]|X26[45]|HEVC|AVC|AV1|VC-?1|XVID|DIVX)(?:[^A-Za-z0-9]|$)`)
	bitRE            = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(8|10|12|16)\s*BIT(?:S)?(?:[^A-Za-z0-9]|$)`)
	audioRE          = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])((?:DTS(?:-?HD(?:\s+MA)?)?|TRUEHD|ATMOS|EAC3|DDP?|AC3|AAC|FLAC|LPCM|OPUS|VORBIS)(?:\s*[+.]?\s*\d(?:\.\d)?)*(?:\s*MA)?)(?:[^A-Za-z0-9]|$)`)
	partRE           = regexp.MustCompile(`(?i)(?:^|[ ._-])(PART|CD|DVD|DISC|DISK)\s*([0-9A-Z]+)`)
)

// Parse 解析影视标题。解析过程是有界、确定性的，不执行用户提供的代码或正则。
func Parse(title string, options Options) ParseResult {
	result := ParseResult{Type: TypeUnknown}
	working := strings.TrimSpace(title)
	working = trimVideoExtension(working)
	result.OriginalName = cleanDisplay(working)
	working, result.AppliedWords = applyCustomWords(working, options.CustomWords)
	working = extractMetaTags(working, &result)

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
	if result.BeginEpisode == 0 && result.Type == TypeTV {
		for _, match := range bracketEpisodeRE.FindAllStringSubmatch(working, -1) {
			episode, _ := strconv.Atoi(match[1])
			if episode > 0 && episode < 10000 && !(episode >= 1900 && episode <= 2155) && episode != 480 && episode != 576 && episode != 720 && episode != 1080 && episode != 1440 && episode != 2160 {
				result.BeginEpisode = episode
				break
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
	result.ChineseName, result.EnglishName = extractNames(working, result)
	if result.Type == TypeUnknown && result.BeginEpisode > 0 {
		result.Type = TypeTV
	}
	return result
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

func extractNames(input string, result ParseResult) (string, string) {
	candidates := make([]string, 0, 4)
	for _, match := range bracketRE.FindAllStringSubmatch(input, -1) {
		candidate := cleanDisplay(match[1])
		if candidate == "" {
			candidate = cleanDisplay(match[2])
		}
		if isNameCandidate(candidate) {
			candidates = append(candidates, candidate)
		}
	}
	clean := normalizeSeparators(input)
	stop := firstTechnicalIndex(clean)
	if stop > 0 {
		prefix := cleanDisplay(clean[:stop])
		if isNameCandidate(prefix) {
			candidates = append([]string{prefix}, candidates...)
		}
	}
	var chinese, english string
	for _, candidate := range candidates {
		candidate = strings.Trim(candidate, " -:[]()")
		candidate = cleanDisplay(chineseSeasonRE.ReplaceAllString(candidate, ""))
		candidate = cleanDisplay(chineseEpisodeRE.ReplaceAllString(candidate, ""))
		if candidate == "" || isTechnical(candidate) {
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
		if containsCJK(fallback) {
			chinese = fallback
		} else {
			english = titleCase(fallback)
		}
	}
	return chinese, english
}

func firstTechnicalIndex(value string) int {
	best := len(value)
	patterns := []*regexp.Regexp{seasonEpisodeRE, chineseSeasonRE, chineseEpisodeRE, yearRE, resolutionRE, fourKRE, codecRE, audioRE, fpsRE}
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

func normalizeAudio(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), ".", " ")
	value = strings.Join(strings.Fields(value), " ")
	return value
}

func part(value string) string {
	match := partRE.FindStringSubmatch(value)
	if match == nil {
		return ""
	}
	return strings.Title(strings.ToLower(match[1])) + match[2]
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

func trimVideoExtension(value string) string {
	extension := strings.ToLower(filepath.Ext(value))
	switch extension {
	case ".mkv", ".mp4", ".avi", ".mov", ".wmv", ".m2ts", ".ts", ".flv", ".webm", ".iso":
		return strings.TrimSuffix(value, filepath.Ext(value))
	default:
		return value
	}
}

func isTechnical(value string) bool {
	upper := strings.ToUpper(strings.ReplaceAll(value, "-", ""))
	return resolutionRE.MatchString(" "+value+" ") || codecRE.MatchString(" "+value+" ") || strings.Contains(upper, "WEB") || strings.Contains(upper, "BLURAY")
}

func isNameCandidate(value string) bool {
	if value == "" || isTechnical(value) || yearRE.MatchString(" "+value+" ") {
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

func isAllChinese(value string) bool {
	seen := false
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsDigit(r) {
			continue
		}
		seen = true
		if !unicode.Is(unicode.Han, r) {
			return false
		}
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
	result, _ := parseLocalizedNumber(value)
	return result
}

func numberFromMatch(value string, indexes []int, group int) int {
	start, end := indexes[group*2], indexes[group*2+1]
	if start < 0 || end < 0 {
		return 0
	}
	parsed, _ := strconv.Atoi(value[start:end])
	return parsed
}
