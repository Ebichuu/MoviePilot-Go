package httpapi

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

const (
	maxMetadataEpisodeNumber = 5_000
	maxMetadataEpisodes      = 10_000
	maxMetadataSeason        = 999
)

// SettingGetter 是读取系统配置键的最小契约。
type SettingGetter interface {
	GetSetting(ctx context.Context, key string, target any) (bool, error)
}

func sanitizeLineListSettingValue(key string, value any) any {
	switch key {
	case "CustomIdentifiers", "CustomReleaseGroups", "Customization", "TransferExcludeWords":
	default:
		return value
	}
	switch typed := value.(type) {
	case string:
		cleaned := strings.ReplaceAll(typed, "\r\n", "\n")
		return strings.ReplaceAll(cleaned, "\r", "")
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, strings.TrimRight(item, "\r\n"))
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok {
				out = append(out, strings.TrimRight(s, "\r\n"))
			} else {
				out = append(out, item)
			}
		}
		return out
	default:
		return value
	}
}

// ParseSettingLines 将系统设置中的字符串或字符串切片统一解析为去除 `\r` 后的行列表。
func ParseSettingLines(raw any) []string {
	switch typed := raw.(type) {
	case nil:
		return nil
	case string:
		cleaned := strings.ReplaceAll(typed, "\r\n", "\n")
		cleaned = strings.ReplaceAll(cleaned, "\r", "")
		if strings.TrimSpace(cleaned) == "" {
			return nil
		}
		lines := strings.Split(cleaned, "\n")
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				out = append(out, line)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			cleaned := strings.TrimRight(item, "\r\n")
			if strings.TrimSpace(cleaned) != "" {
				out = append(out, cleaned)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			s, ok := item.(string)
			if !ok {
				continue
			}
			cleaned := strings.TrimRight(s, "\r\n")
			if strings.TrimSpace(cleaned) != "" {
				out = append(out, cleaned)
			}
		}
		return out
	default:
		return nil
	}
}

// LoadMediaParserOptions 从持久化配置加载全局自定义识别词、自定义制作组与自定义占位符。
func LoadMediaParserOptions(ctx context.Context, store SettingGetter) media.Options {
	if store == nil {
		return media.Options{}
	}
	var rawIdentifiers, rawGroups, rawCustomization any
	_, _ = store.GetSetting(ctx, "CustomIdentifiers", &rawIdentifiers)
	_, _ = store.GetSetting(ctx, "CustomReleaseGroups", &rawGroups)
	_, _ = store.GetSetting(ctx, "Customization", &rawCustomization)
	return media.Options{
		CustomWords:         ParseSettingLines(rawIdentifiers),
		CustomReleaseGroups: ParseSettingLines(rawGroups),
		Customization:       ParseSettingLines(rawCustomization),
	}
}

// LoadTransferExcludeWords 从持久化配置加载文件整理屏蔽词（TransferExcludeWords）。
func LoadTransferExcludeWords(ctx context.Context, store SettingGetter) []string {
	if store == nil {
		return nil
	}
	var raw any
	if found, err := store.GetSetting(ctx, "TransferExcludeWords", &raw); err == nil && found {
		return ParseSettingLines(raw)
	}
	return nil
}

func (d Dependencies) mediaParseOptions(ctx context.Context, extraWords []string) media.Options {
	// 生产环境由 app 启动与 ReloadMediaParser 维护进程级快照，免去高频逐条查库；
	// 独立单测未装配 ReloadMediaParser 时直接从当前 Dependencies 的配置库读取并隔离全局状态。
	if d.ReloadMediaParser == nil {
		if store := d.userConfigStore(); store != nil {
			opts := LoadMediaParserOptions(ctx, store)
			if len(extraWords) > 0 {
				opts.CustomWords = append(opts.CustomWords, extraWords...)
			}
			opts.DisableGlobalDefaults = true
			return opts
		}
	}
	return media.Options{CustomWords: extraWords}
}

func (d Dependencies) identifyMedia(
	ctx context.Context,
	parsed media.ParseResult,
	requestedSource string,
	fallbackTitle string,
) (metadata.Media, bool, error) {
	source := strings.TrimSpace(requestedSource)
	if source == "" {
		source = parsed.MediaSource
	}
	if parsed.MediaID != "" && source != "" {
		id := typedMetadataID(source, parsed.MediaID, parsed.Type)
		item, err := d.Metadata.Detail(ctx, source, id)
		return item, err == nil, err
	}
	keywords := make([]string, 0, 3)
	addKeyword := func(raw string) {
		k := strings.TrimSpace(raw)
		if k == "" {
			return
		}
		for _, existing := range keywords {
			if strings.EqualFold(existing, k) {
				return
			}
		}
		keywords = append(keywords, k)
	}
	addKeyword(parsed.Name())
	addKeyword(parsed.ChineseName)
	addKeyword(parsed.EnglishName)
	if len(keywords) == 0 {
		addKeyword(fallbackTitle)
	}

	year, _ := strconv.Atoi(parsed.Year)
	mType := metadataMediaType(parsed.Type)
	var lastErr error
	for _, kw := range keywords {
		match, found, err := d.Metadata.Recognize(ctx, metadata.Query{
			Keyword: kw,
			Type:    mType,
			Year:    year,
			Source:  source,
		})
		if err != nil {
			lastErr = err
			continue
		}
		if found {
			return match.Media, true, nil
		}
	}
	// 多季剧集（S02+）标题中的年份常为当季播出年份而非 TMDB 首播年份（Season 1），回退无年份精确剧集检索。
	if year > 0 && parsed.Type == media.TypeTV && parsed.BeginSeason > 1 {
		for _, kw := range keywords {
			match, found, err := d.Metadata.Recognize(ctx, metadata.Query{
				Keyword: kw,
				Type:    mType,
				Year:    0,
				Source:  source,
			})
			if err != nil {
				lastErr = err
				continue
			}
			if found {
				return match.Media, true, nil
			}
		}
	}
	return metadata.Media{}, false, lastErr
}

func typedMetadataID(source, id string, mediaType media.MediaType) string {
	if strings.Contains(id, ":") {
		return id
	}
	if !strings.EqualFold(source, "tmdb") &&
		!strings.EqualFold(source, "themoviedb") &&
		!strings.EqualFold(source, "douban") {
		return id
	}
	if value := metadataMediaType(mediaType); value != "" {
		return value + ":" + id
	}
	return id
}

// v2MediaInfoDefaults 返回 V2 `schemas.MediaInfo` 的完整字段集合的空值。
//
// 两件事必须守住：
//  1. **字段个数与 V2 一致**（58 个）。前端有些地方直接下标/遍历，字段缺失时
//     `undefined[0]`、`.map` 会抛 TypeError，Vue 渲染中断，整页变空白
//     （2026-11-20 用户反馈「点电影进去后面又是空白」）。
//  2. **数组字段给空数组、数值字段给 0**，不要给 null 或缺省：模板写的是
//     `media.runtime || media.episode_run_time[0]`，`undefined[0]` 直接抛异常。
//
// 数据源没给的部分一律留空，不编造；ID 类字段保持 null，与 V2 的
// `Optional[int] = None` 序列化结果一致，由 setV2SourceID 按来源填真实值。
func v2MediaInfoDefaults() map[string]any {
	return map[string]any{
		"source":               nil,
		"scrape_source":        nil,
		"type":                 nil,
		"title":                nil,
		"en_title":             nil,
		"year":                 nil,
		"title_year":           nil,
		"season":               nil,
		"tmdb_id":              nil,
		"imdb_id":              nil,
		"tvdb_id":              nil,
		"douban_id":            nil,
		"bangumi_id":           nil,
		"anilist_id":           nil,
		"anidb_id":             nil,
		"collection_id":        nil,
		"mediaid_prefix":       nil,
		"media_id":             nil,
		"original_language":    nil,
		"original_title":       nil,
		"release_date":         nil,
		"backdrop_path":        nil,
		"poster_path":          nil,
		"vote_average":         0.0,
		"overview":             nil,
		"category":             "",
		"seasons":              map[string]any{},
		"season_info":          []any{},
		"names":                []string{},
		"actors":               []any{},
		"directors":            []any{},
		"detail_link":          nil,
		"adult":                false,
		"created_by":           []any{},
		"episode_run_time":     []int{},
		"genres":               []any{},
		"first_air_date":       nil,
		"homepage":             nil,
		"languages":            []string{},
		"last_air_date":        nil,
		"networks":             []any{},
		"number_of_episodes":   0,
		"number_of_seasons":    0,
		"origin_country":       []string{},
		"original_name":        nil,
		"production_companies": []any{},
		"production_countries": []any{},
		"spoken_languages":     []any{},
		"release_dates":        []any{},
		"status":               nil,
		"tagline":              nil,
		"genre_ids":            []int{},
		"vote_count":           0,
		"popularity":           0.0,
		"runtime":              nil,
		"next_episode_to_air":  map[string]any{},
		"episode_groups":       []any{},
		"episode_group":        nil,
	}
}

func v2MediaInfo(item metadata.Media, season int) map[string]any {
	mediaType := ""
	switch strings.ToLower(item.Type) {
	case "movie":
		mediaType = "电影"
	case "tv", "anime":
		mediaType = "电视剧"
	}
	seasons, seasonInfo := v2MediaSeasons(item, season)
	info := v2MediaInfoDefaults()
	// 与 V2 `MediaInfo.to_dict()` 一致：非空媒体对象中未由数据源提供的数值属性为 null（空 `schemas.MediaInfo()` 仍保持 0）。
	info["number_of_episodes"] = nil
	info["number_of_seasons"] = nil
	info["vote_count"] = nil
	info["popularity"] = nil
	info["runtime"] = nil
	source := strings.ToLower(strings.TrimSpace(item.Source))
	info["source"] = item.Source
	info["type"] = mediaType
	info["title"] = item.Title
	if strings.TrimSpace(item.EnglishTitle) != "" {
		info["en_title"] = strings.TrimSpace(item.EnglishTitle)
	} else if source == "douban" {
		info["en_title"] = optionalText(item.OriginalTitle)
	} else {
		info["en_title"] = nil
	}
	info["year"] = strconv.Itoa(item.Year)
	info["original_title"] = optionalText(item.OriginalTitle)
	if source == "themoviedb" && mediaType == "电视剧" && strings.TrimSpace(item.OriginalTitle) != "" {
		info["original_name"] = item.OriginalTitle
	}
	info["overview"] = item.Overview
	info["poster_path"] = optionalText(item.PosterURL)
	// Aliases 为空时给空数组：前端会直接 names.map，null 会抛异常。
	aliases := item.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	info["names"] = aliases
	info["mediaid_prefix"] = item.Source
	cleanID := strings.TrimPrefix(strings.TrimPrefix(item.ID, "movie:"), "tv:")
	info["media_id"] = cleanID
	info["seasons"] = seasons
	info["season_info"] = seasonInfo
	info["backdrop_path"] = optionalText(item.BackdropURL)
	info["vote_average"] = item.VoteAverage
	info["original_language"] = optionalText(item.OriginalLanguage)
	if source != "douban" && item.OriginCountries != nil {
		info["origin_country"] = item.OriginCountries
	}
	if len(item.ProductionCountries) > 0 {
		countries := make([]any, 0, len(item.ProductionCountries))
		for _, country := range item.ProductionCountries {
			if trimmed := strings.TrimSpace(country); trimmed != "" {
				if source == "douban" {
					countries = append(countries, map[string]any{"id": trimmed, "name": trimmed})
				} else {
					countries = append(countries, map[string]any{"iso_3166_1": trimmed, "name": trimmed})
				}
			}
		}
		info["production_countries"] = countries
	}
	if len(item.ProductionCompanies) > 0 {
		companies := make([]any, 0, len(item.ProductionCompanies))
		for _, company := range item.ProductionCompanies {
			if trimmed := strings.TrimSpace(company); trimmed != "" {
				companies = append(companies, map[string]any{"name": trimmed})
			}
		}
		info["production_companies"] = companies
	}
	if item.GenreIDs != nil {
		info["genre_ids"] = item.GenreIDs
	}
	if item.Year == 0 {
		info["year"] = ""
		info["title_year"] = item.Title
	} else {
		info["title_year"] = fmt.Sprintf("%s (%d)", item.Title, item.Year)
	}
	if season > 0 {
		info["season"] = season
	}
	// 详情页的「类型 / 片长 / 演员 / 导演」区块读这些字段：数据源给了就填，
	// 没给就保持空数组/null，前端不渲染整块，而不是显示空白卡片。
	info["actors"] = v2MediaPersons(item.Actors)
	info["directors"] = v2MediaDirectors(item.Directors)
	if len(item.Genres) > 0 {
		genres := make([]any, 0, len(item.Genres))
		for _, name := range item.Genres {
			if source == "douban" || source == "bangumi" || source == "anilist" {
				genres = append(genres, map[string]any{"id": name, "name": name})
			} else {
				genres = append(genres, map[string]any{"id": 0, "name": name})
			}
		}
		info["genres"] = genres
	}
	if item.Runtime > 0 {
		info["runtime"] = item.Runtime
	}
	if len(item.EpisodeRunTime) > 0 {
		info["episode_run_time"] = item.EpisodeRunTime
	}
	// 剧集的「片长」就是单集时长：TMDB 的 tv 详情不给 runtime 时取 episode_run_time[0]，
	// 与前端 `media.runtime || media.episode_run_time[0]` 的取值保持一致。
	if item.Runtime == 0 && len(item.EpisodeRunTime) > 0 {
		info["runtime"] = item.EpisodeRunTime[0]
	}
	if item.NumberOfSeasons > 0 {
		info["number_of_seasons"] = item.NumberOfSeasons
	}
	if item.NumberOfEpisodes > 0 {
		info["number_of_episodes"] = item.NumberOfEpisodes
	}
	if item.ReleaseDate != "" {
		info["release_date"] = item.ReleaseDate
		if (source == "themoviedb" && mediaType == "电视剧") || source == "anilist" {
			info["first_air_date"] = item.ReleaseDate
		}
	}
	if item.LastAirDate != "" {
		info["last_air_date"] = item.LastAirDate
	}
	if item.Status != "" {
		info["status"] = item.Status
	}
	if item.Adult {
		info["adult"] = true
	}
	if source != "douban" && item.VoteCount > 0 {
		info["vote_count"] = item.VoteCount
	}
	if item.Popularity > 0 {
		info["popularity"] = item.Popularity
	}
	setV2SourceID(info, item)
	return info
}

// v2MediaInfoToDictDefaults 返回 V2 `app/core/context.py:MediaInfo.to_dict()` 的完整 68 键默认映射：
// 58 个 `schemas.MediaInfo` 字段 + 10 个内部/扩展字段（`hk_title`、`tw_title`、`sg_title`、
// `logo_path`、`season_years`、`tmdb_info`、`douban_info`、`bangumi_info`、`anilist_info`、`content_rating`）。
// 用于 V2 声明 `response_model=List[dict]` 或直接将 `MediaInfo.to_dict()` 放入 `Response.data` 的接口
// （如 `GET /media/search`、`GET /system/ruletest`、`GET /search/media/{mediaid}`），这些接口不经
// FastAPI `schemas.MediaInfo` 裁剪，会原样输出全部 68 个键。
// 与 V2 `MediaInfo.to_dict()` 保持一致：4 个 `*_info` 字段在序列化时固定为 null，`season_years` 为 `{}`。
func v2MediaInfoToDictDefaults() map[string]any {
	info := v2MediaInfoDefaults()
	info["hk_title"] = nil
	info["tw_title"] = nil
	info["sg_title"] = nil
	info["logo_path"] = nil
	info["season_years"] = map[string]any{}
	info["tmdb_info"] = nil
	info["douban_info"] = nil
	info["bangumi_info"] = nil
	info["anilist_info"] = nil
	info["content_rating"] = nil
	return info
}

// v2MediaInfoToDict 将统一媒体模型投影为 V2 `MediaInfo.to_dict()` 的完整 68 键 JSON 映射。
func v2MediaInfoToDict(item metadata.Media, season int) map[string]any {
	info := v2MediaInfo(item, season)
	info["hk_title"] = optionalText(strings.TrimSpace(item.HKTitle))
	info["tw_title"] = optionalText(strings.TrimSpace(item.TWTitle))
	info["sg_title"] = optionalText(strings.TrimSpace(item.SGTitle))
	info["logo_path"] = optionalText(strings.TrimSpace(item.LogoPath))
	info["season_years"] = v2MediaSeasonYears(item, season)
	info["tmdb_info"] = nil
	info["douban_info"] = nil
	info["bangumi_info"] = nil
	info["anilist_info"] = nil
	info["content_rating"] = optionalText(strings.TrimSpace(item.ContentRating))
	return info
}

// v2MediaSeasonYears 对齐 V2 `MediaInfo.season_years` 的构建规则：
//   - TV 存在带 `air_date` 的分季信息时，按季号取年份前 4 位；
//   - 豆瓣 / AniList TV 无分季明细时按 V2 回退逻辑写入对应季的年份；
//   - 电影、合集或无年份数据时返回空对象 `{}`（不为 null）。
func v2MediaSeasonYears(item metadata.Media, requestedSeason int) map[string]any {
	years := map[string]any{}
	if item.Type != "tv" && item.Type != "anime" {
		return years
	}
	for _, info := range item.SeasonInfo {
		if info.SeasonNumber < 0 || info.SeasonNumber > maxMetadataSeason {
			continue
		}
		airDate := strings.TrimSpace(info.AirDate)
		if len(airDate) >= 4 {
			years[strconv.Itoa(info.SeasonNumber)] = airDate[:4]
		}
	}
	if len(years) > 0 {
		return years
	}
	season := requestedSeason
	if season <= 0 {
		season = 1
	}
	if season > maxMetadataSeason {
		return years
	}
	switch strings.ToLower(strings.TrimSpace(item.Source)) {
	case "douban":
		if item.Year > 0 {
			years[strconv.Itoa(season)] = strconv.Itoa(item.Year)
		} else {
			years[strconv.Itoa(season)] = nil
		}
	case "anilist":
		if item.EpisodeCount > 0 && item.Year > 0 {
			years[strconv.Itoa(season)] = strconv.Itoa(item.Year)
		}
	}
	return years
}

// v2MediaPersonDefaults 返回 V2 `schemas.MediaPerson` 的完整 25 键默认映射。
func v2MediaPersonDefaults() map[string]any {
	return map[string]any{
		"source":               nil,
		"id":                   nil,
		"type":                 1,
		"name":                 nil,
		"character":            nil,
		"images":               map[string]any{},
		"profile_path":         nil,
		"gender":               nil,
		"original_name":        nil,
		"credit_id":            nil,
		"also_known_as":        []string{},
		"birthday":             nil,
		"deathday":             nil,
		"imdb_id":              nil,
		"known_for_department": nil,
		"place_of_birth":       nil,
		"popularity":           nil,
		"biography":            nil,
		"roles":                []string{},
		"title":                nil,
		"url":                  nil,
		"avatar":               nil,
		"latin_name":           nil,
		"career":               []string{},
		"relation":             nil,
	}
}

// v2MediaPerson 将任意元数据源的原始人物字段投影为完整的 V2 `schemas.MediaPerson`（精确 25 键）。
func v2MediaPerson(source string, fields map[string]any) map[string]any {
	out := v2MediaPersonDefaults()
	if trimmed := strings.TrimSpace(source); trimmed != "" {
		out["source"] = trimmed
	}
	if fields == nil {
		return out
	}
	for k := range out {
		if k == "source" {
			if out["source"] != nil {
				continue
			}
		}
		val, exists := fields[k]
		if !exists {
			continue
		}
		switch k {
		case "id":
			if val == nil {
				out[k] = nil
			} else if n, ok := anyToInt(val); ok {
				out[k] = n
			} else if s := strings.TrimSpace(fmt.Sprint(val)); s != "" {
				out[k] = s
			}
		case "type":
			if val == nil {
				continue
			}
			if s, ok := val.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
			out[k] = val
		case "images":
			if val == nil {
				out[k] = map[string]any{}
			} else if m, ok := val.(map[string]any); ok {
				out[k] = m
			}
		case "also_known_as", "roles", "career":
			if val == nil {
				out[k] = []string{}
			} else {
				out[k] = val
			}
		default:
			out[k] = val
		}
	}
	return out
}

// v2MediaPersons 把识别层的演职员转成 V2 `schemas.MediaPerson` 的 JSON 形状。
// 前端 PersonCard 读 source / name / character，头像优先 profile_path（TMDB）或 avatar（豆瓣）。
func v2MediaPersons(people []metadata.MediaPerson) []any {
	result := make([]any, 0, len(people))
	for _, person := range people {
		entry := map[string]any{
			"source": person.Source, "id": person.ID, "type": person.Type,
			"name": person.Name, "character": person.Character,
		}
		if person.ProfilePath != "" {
			entry["profile_path"] = person.ProfilePath
			if strings.EqualFold(person.Source, "douban") {
				entry["avatar"] = person.ProfilePath
			}
		}
		result = append(result, entry)
	}
	return result
}

// v2MediaDirectors 在 MediaPerson 基础上补齐详情页导演列表依赖的 job / roles / url 字段，
// 避免豆瓣详情页 `director.roles.join("、")` 因 roles 缺省抛 TypeError 导致白屏。
func v2MediaDirectors(people []metadata.MediaPerson) []any {
	result := make([]any, 0, len(people))
	for _, person := range people {
		job := strings.TrimSpace(person.Character)
		if job == "" {
			job = "Director"
		}
		roleLabel := strings.TrimSpace(person.Character)
		if roleLabel == "" {
			roleLabel = "导演"
		}
		entry := map[string]any{
			"source":    person.Source,
			"id":        person.ID,
			"type":      person.Type,
			"name":      person.Name,
			"character": person.Character,
			"job":       job,
			"roles":     []string{roleLabel},
		}
		if person.ProfilePath != "" {
			entry["profile_path"] = person.ProfilePath
			if strings.EqualFold(person.Source, "douban") {
				entry["avatar"] = person.ProfilePath
			}
		}
		if strings.EqualFold(person.Source, "douban") && strings.TrimSpace(person.ID) != "" {
			entry["url"] = "https://movie.douban.com/celebrity/" + strings.TrimSpace(person.ID) + "/"
		}
		result = append(result, entry)
	}
	return result
}

var releaseGroupSuffixRe = regexp.MustCompile(`(?i)[-@]([A-Za-z0-9]+(?:@[A-Za-z0-9]+)?)(?:\.[A-Za-z0-9]{2,4})?$`)
var trailingBracketTagsRe = regexp.MustCompile(`(?:\s*\[[^\]]*\])+$`)

var builtinWebSources = []struct {
	pattern *regexp.Regexp
	label   string
}{
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:NF|Netflix)(?:$|[\s.\-_\]])`), "Netflix"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:DSNP|Disney\+)(?:$|[\s.\-_\]])`), "Disney+"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:AMZN|Amazon)(?:$|[\s.\-_\]])`), "Amazon"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:ATVP|AppleTV\+?)(?:$|[\s.\-_\]])`), "AppleTV+"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:HMAX|HBO\s*Max)(?:$|[\s.\-_\]])`), "Max"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:Baha|Bilibili|B-Global)(?:$|[\s.\-_\]])`), "Bilibili"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:iQIYI|IQ)(?:$|[\s.\-_\]])`), "iQIYI"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:WeTV|Tencent)(?:$|[\s.\-_\]])`), "Tencent"},
	{regexp.MustCompile(`(?i)(?:^|[\s.\-_\[])(?:CR|Crunchyroll)(?:$|[\s.\-_\]])`), "Crunchyroll"},
}

// v2MetaInfo 将标题解析结果投影为完整的 V2 `schemas.MetaInfo`（精确 34 键）。
func v2MetaInfo(parsed media.ParseResult, rawTitle, rawSubtitle string) map[string]any {
	rawTitle = strings.TrimSpace(rawTitle)
	rawSubtitle = strings.TrimSpace(rawSubtitle)
	orgString := strings.TrimSpace(parsed.OrgString)
	if orgString == "" {
		orgString = rawTitle
	}
	name := strings.TrimSpace(parsed.Name())
	if name == "" {
		name = orgString
	}
	seasonStr := strings.TrimSpace(parsed.Season())
	episodeStr := strings.TrimSpace(parsed.Episode())
	seasonEpisode := ""
	if parsed.Type == media.TypeTV {
		if seasonStr != "" && episodeStr != "" {
			seasonEpisode = seasonStr + " " + episodeStr
		} else if seasonStr != "" {
			seasonEpisode = seasonStr
		} else if episodeStr != "" {
			seasonEpisode = episodeStr
		}
	}

	totalSeason := 0
	if parsed.BeginSeason > 0 {
		if parsed.EndSeason > parsed.BeginSeason {
			totalSeason = parsed.EndSeason - parsed.BeginSeason + 1
		} else {
			totalSeason = 1
		}
	}
	totalEpisode := 0
	if parsed.BeginEpisode > 0 {
		if parsed.EndEpisode > parsed.BeginEpisode {
			totalEpisode = parsed.EndEpisode - parsed.BeginEpisode + 1
		} else {
			totalEpisode = 1
		}
	}
	episodeList, _ := parsed.EpisodeList()
	if episodeList == nil {
		episodeList = []int{}
	}

	editionParts := make([]string, 0, 2)
	if rt := strings.TrimSpace(parsed.ResourceType); rt != "" {
		editionParts = append(editionParts, rt)
	}
	if re := strings.TrimSpace(parsed.ResourceEffect); re != "" {
		editionParts = append(editionParts, re)
	}
	edition := strings.Join(editionParts, " ")

	webSource := extractMetaWebSource(orgString)
	team := strings.TrimSpace(parsed.ResourceTeam)

	applied := parsed.AppliedWords
	if applied == nil {
		applied = []string{}
	}

	var tmdbID, doubanID, bangumiID, anilistID any
	mediaSource := strings.TrimSpace(parsed.MediaSource)
	mediaID := strings.TrimSpace(parsed.MediaID)
	switch strings.ToLower(mediaSource) {
	case "themoviedb", "tmdb":
		if n, err := strconv.Atoi(mediaID); err == nil && n > 0 {
			tmdbID = n
		}
	case "douban":
		if mediaID != "" {
			doubanID = mediaID
		}
	case "bangumi":
		if n, err := strconv.Atoi(mediaID); err == nil && n > 0 {
			bangumiID = n
		}
	case "anilist":
		if n, err := strconv.Atoi(mediaID); err == nil && n > 0 {
			anilistID = n
		}
	}

	return map[string]any{
		"isfile":          parsed.IsFile,
		"org_string":      optionalText(orgString),
		"title":           optionalText(rawTitle),
		"subtitle":        optionalText(rawSubtitle),
		"type":            string(parsed.Type),
		"name":            name,
		"cn_name":         optionalText(parsed.ChineseName),
		"en_name":         optionalText(parsed.EnglishName),
		"year":            optionalText(parsed.Year),
		"total_season":    totalSeason,
		"begin_season":    nilIfZero(parsed.BeginSeason),
		"end_season":      nilIfZero(parsed.EndSeason),
		"total_episode":   totalEpisode,
		"begin_episode":   nilIfZero(parsed.BeginEpisode),
		"end_episode":     nilIfZero(parsed.EndEpisode),
		"season_episode":  seasonEpisode,
		"episode_list":    episodeList,
		"part":            optionalText(strings.TrimSpace(parsed.Part)),
		"resource_type":   optionalText(strings.TrimSpace(parsed.ResourceType)),
		"resource_effect": optionalText(strings.TrimSpace(parsed.ResourceEffect)),
		"resource_pix":    optionalText(strings.TrimSpace(parsed.Resolution)),
		"resource_team":   optionalText(team),
		"video_encode":    optionalText(strings.TrimSpace(parsed.VideoEncode)),
		"audio_encode":    optionalText(strings.TrimSpace(parsed.AudioEncode)),
		"edition":         edition,
		"web_source":      optionalText(webSource),
		"apply_words":     applied,
		"episode_group":   optionalText(strings.TrimSpace(parsed.EpisodeGroup)),
		"media_source":    optionalText(mediaSource),
		"media_id":        optionalText(mediaID),
		"tmdbid":          tmdbID,
		"doubanid":        doubanID,
		"bangumiid":       bangumiID,
		"anilistid":       anilistID,
	}
}

// v2Context 构造与 V2 `schemas.Context` 顶层 8 键完全对齐的上下文响应对象。
func v2Context(metaInfo, mediaInfo any, matchSource string, candidateRecognized bool) map[string]any {
	if matchSource == "" {
		matchSource = "unknown"
	}
	return map[string]any{
		"meta_info":               metaInfo,
		"media_info":              mediaInfo,
		"torrent_info":            nil,
		"resource_source":         "unknown",
		"match_source":            matchSource,
		"candidate_recognized":    candidateRecognized,
		"media_info_is_target":    false,
		"confirmed_full_coverage": false,
	}
}

func nilIfZero(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func extractMetaWebSource(raw string) string {
	if raw == "" {
		return ""
	}
	for _, item := range builtinWebSources {
		if item.pattern.MatchString(raw) {
			return item.label
		}
	}
	return ""
}

func extractMetaReleaseGroup(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// 去除末尾圆括号/方括号补充标签（如 `[免费]`）后再提取 `-GROUP`。
	cleaned := strings.TrimSpace(trailingBracketTagsRe.ReplaceAllString(trimmed, ""))
	m := releaseGroupSuffixRe.FindStringSubmatch(cleaned)
	if len(m) < 2 {
		return ""
	}
	candidate := strings.TrimSpace(m[1])
	upper := strings.ToUpper(candidate)
	switch upper {
	case "", "DL", "RIP", "RAY", "HD", "HDR", "HDR10", "DV", "AAC", "AC3", "DTS", "FLAC",
		"X264", "X265", "H264", "H265", "HEVC", "AVC", "10BIT", "8BIT", "1080P", "2160P", "720P", "4K":
		return ""
	}
	if len(candidate) < 2 || len(candidate) > 24 {
		return ""
	}
	return candidate
}

func v2MediaSeasons(item metadata.Media, requestedSeason int) (map[int]any, []metadata.SeasonInfo) {
	seasons := make(map[int]any)
	if item.Type != "tv" && item.Type != "anime" {
		return seasons, []metadata.SeasonInfo{}
	}
	if len(item.SeasonInfo) == 0 {
		if item.EpisodeCount < 1 || item.EpisodeCount > maxMetadataEpisodeNumber {
			return seasons, []metadata.SeasonInfo{}
		}
		if requestedSeason <= 0 {
			requestedSeason = 1
		}
		if requestedSeason > maxMetadataSeason {
			return seasons, []metadata.SeasonInfo{}
		}
		seasons[requestedSeason] = v2EpisodeNumbers(item.EpisodeCount)
		return seasons, []metadata.SeasonInfo{}
	}

	seasonInfo := make([]metadata.SeasonInfo, 0, len(item.SeasonInfo))
	seen := make(map[int]struct{}, len(item.SeasonInfo))
	total := 0
	for _, info := range item.SeasonInfo {
		if info.SeasonNumber < 0 || info.SeasonNumber > maxMetadataSeason ||
			info.EpisodeCount < 0 || info.EpisodeCount > maxMetadataEpisodeNumber {
			return map[int]any{}, []metadata.SeasonInfo{}
		}
		if _, exists := seen[info.SeasonNumber]; exists || total > maxMetadataEpisodes-info.EpisodeCount {
			return map[int]any{}, []metadata.SeasonInfo{}
		}
		seen[info.SeasonNumber] = struct{}{}
		total += info.EpisodeCount
		seasonInfo = append(seasonInfo, info)
		seasons[info.SeasonNumber] = v2EpisodeNumbers(info.EpisodeCount)
	}
	return seasons, seasonInfo
}

func v2EpisodeNumbers(count int) []int {
	episodes := make([]int, count)
	for index := range episodes {
		episodes[index] = index + 1
	}
	return episodes
}

func setV2SourceID(info map[string]any, item metadata.Media) {
	id := strings.TrimPrefix(strings.TrimPrefix(item.ID, "movie:"), "tv:")
	switch item.Source {
	case "themoviedb", "tmdb":
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			info["tmdb_id"] = n
			if strings.EqualFold(item.Type, "movie") {
				info["detail_link"] = fmt.Sprintf("https://www.themoviedb.org/movie/%d", n)
			} else {
				info["detail_link"] = fmt.Sprintf("https://www.themoviedb.org/tv/%d", n)
			}
		}
	case "douban":
		if id != "" {
			info["douban_id"] = id
			info["detail_link"] = "https://movie.douban.com/subject/" + id
		}
	case "bangumi":
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			info["bangumi_id"] = n
			info["detail_link"] = fmt.Sprintf("http://bgm.tv/subject/%d", n)
		}
	case "anilist":
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			info["anilist_id"] = n
			info["detail_link"] = fmt.Sprintf("https://anilist.co/anime/%d", n)
		}
	}
}

func metadataMediaType(value media.MediaType) string {
	switch value {
	case media.TypeMovie:
		return "movie"
	case media.TypeTV:
		return "tv"
	default:
		return ""
	}
}

func metadataMatchSource(source string) string {
	switch source {
	case "themoviedb", "tmdb":
		return "tmdbid"
	case "douban":
		return "doubanid"
	case "bangumi":
		return "bangumiid"
	case "anilist":
		return "anilistid"
	default:
		return "unknown"
	}
}
