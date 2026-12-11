package metadata

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const doubanUserAgent = "api-client/1 com.douban.frodo/7.22.0 Android/23 platform/AndroidPad"

// Douban 是豆瓣 Frodo API 的强类型客户端，凭据由部署配置注入。
type Douban struct {
	http      *HTTPClient
	baseURL   string
	basePath  string
	apiKey    string
	secretKey string
	now       func() time.Time
}

// NewDouban 创建豆瓣客户端。baseURL 通常为 https://frodo.douban.com/api/v2。
func NewDouban(client *HTTPClient, baseURL, apiKey, secretKey string) *Douban {
	base := strings.TrimRight(baseURL, "/")
	basePath := ""
	if parsed, err := url.Parse(base); err == nil {
		basePath = strings.TrimRight(parsed.Path, "/")
	}
	return &Douban{
		http: client, baseURL: base, basePath: basePath, apiKey: apiKey,
		secretKey: secretKey, now: time.Now,
	}
}

func (c *Douban) Name() string { return "douban" }

func (c *Douban) Search(ctx context.Context, keyword string) ([]Media, error) {
	if strings.TrimSpace(keyword) == "" {
		return nil, errors.New("豆瓣搜索关键词不能为空")
	}
	var response struct {
		Items []struct {
			TypeName string        `json:"type_name"`
			Target   doubanSubject `json:"target"`
		} `json:"items"`
	}
	query := url.Values{"q": {keyword}, "start": {"0"}, "count": {"20"}}
	if err := c.get(ctx, "/search/weixin", query, &response); err != nil {
		return nil, err
	}
	result := make([]Media, 0, len(response.Items))
	for _, item := range response.Items {
		mediaType := doubanMediaType(item.TypeName, item.Target.Type)
		if mediaType == "" || item.Target.ID == "" || item.Target.Title == "" {
			continue
		}
		result = append(result, item.Target.media(mediaType))
	}
	return result, nil
}

// Detail 查询豆瓣详情，ID 使用 movie:123 或 tv:123。
func (c *Douban) Detail(ctx context.Context, id string) (Media, error) {
	mediaType, subjectID, err := typedMediaID(id)
	if err != nil {
		return Media{}, err
	}
	var response doubanSubject
	if err := c.get(ctx, "/"+mediaType+"/"+url.PathEscape(subjectID), nil, &response); err != nil {
		return Media{}, err
	}
	if response.ID == "" {
		response.ID = flexibleString(subjectID)
	}
	if needsDoubanCelebrities(response.Directors, response.Actors) {
		var celebs struct {
			Directors []doubanCelebrity `json:"directors"`
			Actors    []doubanCelebrity `json:"actors"`
		}
		if err := c.get(ctx, "/"+mediaType+"/"+url.PathEscape(subjectID)+"/celebrities", nil, &celebs); err == nil {
			if len(celebs.Directors) > 0 {
				response.Directors = celebs.Directors
			}
			if len(celebs.Actors) > 0 {
				response.Actors = celebs.Actors
			}
		}
	}
	return response.media(mediaType), nil
}

func needsDoubanCelebrities(directors, actors []doubanCelebrity) bool {
	for _, d := range directors {
		if strings.TrimSpace(string(d.ID)) == "" && firstNonEmpty(strings.TrimSpace(d.Name), strings.TrimSpace(d.Title)) != "" {
			return true
		}
	}
	for _, a := range actors {
		if strings.TrimSpace(string(a.ID)) == "" && firstNonEmpty(strings.TrimSpace(a.Name), strings.TrimSpace(a.Title)) != "" {
			return true
		}
	}
	return false
}

func (c *Douban) get(ctx context.Context, path string, query url.Values, target any) error {
	if c.http == nil || c.baseURL == "" {
		return errors.New("豆瓣客户端未配置")
	}
	if query == nil {
		query = make(url.Values)
	}
	path = "/" + strings.TrimPrefix(path, "/")
	timestamp := c.now().Format("20060102")
	query.Set("apiKey", c.apiKey)
	query.Set("os_rom", "android")
	query.Set("_ts", timestamp)
	if c.secretKey != "" {
		query.Set("_sig", c.signature(c.basePath+path, timestamp))
	}
	headers := make(http.Header)
	headers.Set("User-Agent", doubanUserAgent)
	if err := c.http.DoJSON(ctx, http.MethodGet, c.baseURL+path+"?"+query.Encode(), headers, nil, target); err != nil {
		return fmt.Errorf("豆瓣请求 %s: %w", path, err)
	}
	return nil
}

func (c *Douban) signature(path, timestamp string) string {
	mac := hmac.New(sha1.New, []byte(c.secretKey))
	_, _ = mac.Write([]byte("GET&" + url.QueryEscape(path) + "&" + timestamp))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

type flexibleString string

func (s *flexibleString) UnmarshalJSON(value []byte) error {
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" || trimmed == "null" {
		*s = ""
		return nil
	}
	var text string
	if len(value) > 0 && value[0] == '"' {
		if err := json.Unmarshal(value, &text); err != nil {
			return err
		}
		*s = flexibleString(text)
		return nil
	}
	*s = flexibleString(trimmed)
	return nil
}

type doubanAvatar string

func (a *doubanAvatar) UnmarshalJSON(value []byte) error {
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" || trimmed == "null" {
		*a = ""
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return err
		}
		*a = doubanAvatar(strings.TrimSpace(text))
		return nil
	}
	var obj struct {
		Normal string `json:"normal"`
		Large  string `json:"large"`
		Small  string `json:"small"`
	}
	if err := json.Unmarshal(value, &obj); err != nil {
		*a = ""
		return nil
	}
	*a = doubanAvatar(firstNonEmpty(obj.Normal, obj.Large, obj.Small))
	return nil
}

type doubanCelebrity struct {
	ID        flexibleString `json:"id"`
	Name      string         `json:"name"`
	Title     string         `json:"title"`
	Character string         `json:"character"`
	Roles     []string       `json:"roles"`
	Avatar    doubanAvatar   `json:"avatar"`
}

// UnmarshalJSON 兼容豆瓣详情接口的对象数组（{"id":...,"name":...}）与合集/推荐接口的
// 纯字符串数组（["导演名"]），避免探索页与 /system/doctor 反序列化失败。
func (c *doubanCelebrity) UnmarshalJSON(value []byte) error {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*c = doubanCelebrity{}
		return nil
	}
	var rawName string
	if err := json.Unmarshal(trimmed, &rawName); err == nil {
		*c = doubanCelebrity{Name: strings.TrimSpace(rawName)}
		return nil
	}
	type alias doubanCelebrity
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*c = doubanCelebrity(obj)
	return nil
}

type doubanSubject struct {
	ID            flexibleString    `json:"id"`
	Type          string            `json:"type"`
	Title         string            `json:"title"`
	OriginalTitle string            `json:"original_title"`
	Year          flexibleString    `json:"year"`
	Intro         string            `json:"intro"`
	CardSubtitle  string            `json:"card_subtitle"`
	CoverURL      string            `json:"cover_url"`
	AKA           []string          `json:"aka"`
	Genres        []string          `json:"genres"`
	Countries     []string          `json:"countries"`
	Pubdate       []string          `json:"pubdate"`
	ReleaseDate   flexibleString    `json:"release_date"`
	Durations     []string          `json:"durations"`
	Directors     []doubanCelebrity `json:"directors"`
	Actors        []doubanCelebrity `json:"actors"`
	Pic           struct {
		Large  string `json:"large"`
		Normal string `json:"normal"`
	} `json:"pic"`
	Cover struct {
		URL string `json:"url"`
	} `json:"cover"`
	Rating struct {
		Value float64 `json:"value"`
		Count int     `json:"count"`
	} `json:"rating"`
	EpisodesCount int `json:"episodes_count"`
}

var (
	doubanFullDateRe     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
	doubanYearMonthRe    = regexp.MustCompile(`\d{4}-\d{2}`)
	doubanDurationMinRe  = regexp.MustCompile(`(\d+)\s*(?:分钟|分|min|m\b)`)
	doubanLeadingDigitRe = regexp.MustCompile(`^\d+$`)
)

func (s doubanSubject) media(mediaType string) Media {
	year := yearFromDate(string(s.Year))
	releaseDate := doubanExtractReleaseDate(string(s.ReleaseDate), s.Pubdate, year)
	if year == 0 && releaseDate != "" {
		year = yearFromDate(releaseDate)
	}
	runtime := doubanExtractRuntime(s.Durations)
	var episodeRunTime []int
	if mediaType == "tv" && runtime > 0 {
		episodeRunTime = []int{runtime}
	}
	countries := cleanNonEmptyStrings(s.Countries)
	genres := cleanNonEmptyStrings(s.Genres)
	directors := make([]MediaPerson, 0, len(s.Directors))
	for _, person := range s.Directors {
		name := firstNonEmpty(strings.TrimSpace(person.Name), strings.TrimSpace(person.Title))
		if name == "" {
			continue
		}
		role := strings.TrimSpace(person.Character)
		if role == "" && len(person.Roles) > 0 {
			role = strings.TrimSpace(person.Roles[0])
		}
		if role == "" {
			role = "导演"
		}
		directors = append(directors, MediaPerson{
			Source:      "douban",
			ID:          strings.TrimSpace(string(person.ID)),
			Name:        name,
			Character:   role,
			ProfilePath: string(person.Avatar),
		})
	}
	actors := make([]MediaPerson, 0, len(s.Actors))
	for _, person := range s.Actors {
		name := firstNonEmpty(strings.TrimSpace(person.Name), strings.TrimSpace(person.Title))
		if name == "" {
			continue
		}
		role := strings.TrimSpace(person.Character)
		if role == "" && len(person.Roles) > 0 {
			role = strings.TrimSpace(person.Roles[0])
		}
		actors = append(actors, MediaPerson{
			Source:      "douban",
			ID:          strings.TrimSpace(string(person.ID)),
			Name:        name,
			Character:   role,
			ProfilePath: string(person.Avatar),
		})
	}
	aliases := append([]string(nil), s.AKA...)
	aliases = append(aliases, s.OriginalTitle)
	return Media{
		Source:              "douban",
		ID:                  string(s.ID),
		Type:                mediaType,
		Title:               s.Title,
		OriginalTitle:       s.OriginalTitle,
		Year:                year,
		ReleaseDate:         releaseDate,
		Runtime:             runtime,
		EpisodeRunTime:      episodeRunTime,
		Overview:            firstNonEmpty(s.Intro, s.CardSubtitle),
		PosterURL:           firstNonEmpty(s.CoverURL, s.Pic.Large, s.Pic.Normal, s.Cover.URL),
		VoteAverage:         s.Rating.Value,
		VoteCount:           s.Rating.Count,
		Genres:              genres,
		OriginCountries:     countries,
		ProductionCountries: countries,
		Directors:           directors,
		Actors:              actors,
		Aliases:             uniqueAliases(aliases...),
		EpisodeCount:        s.EpisodesCount,
	}
}

func doubanExtractReleaseDate(releaseDate string, pubdates []string, subjectYear int) string {
	candidates := make([]string, 0, 1+len(pubdates))
	if trimmed := strings.TrimSpace(releaseDate); trimmed != "" {
		candidates = append(candidates, trimmed)
	}
	candidates = append(candidates, pubdates...)
	yearPrefix := ""
	if subjectYear > 0 {
		yearPrefix = strconv.Itoa(subjectYear) + "-"
	}
	var earliestAny, earliestMatchingYear string
	for _, raw := range candidates {
		m := doubanFullDateRe.FindString(raw)
		if m == "" {
			continue
		}
		if earliestAny == "" || m < earliestAny {
			earliestAny = m
		}
		if yearPrefix != "" && strings.HasPrefix(m, yearPrefix) {
			if earliestMatchingYear == "" || m < earliestMatchingYear {
				earliestMatchingYear = m
			}
		}
	}
	if earliestMatchingYear != "" {
		return earliestMatchingYear
	}
	if earliestAny != "" {
		return earliestAny
	}
	for _, raw := range candidates {
		if m := doubanYearMonthRe.FindString(raw); m != "" {
			return m
		}
	}
	return ""
}

func doubanExtractRuntime(durations []string) int {
	for _, raw := range durations {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if m := doubanDurationMinRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if minutes, err := strconv.Atoi(m[1]); err == nil && minutes > 0 {
				return minutes
			}
		}
		if doubanLeadingDigitRe.MatchString(trimmed) {
			if minutes, err := strconv.Atoi(trimmed); err == nil && minutes > 0 {
				return minutes
			}
		}
	}
	return 0
}

func cleanNonEmptyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func doubanMediaType(typeName, subjectType string) string {
	switch strings.ToLower(strings.TrimSpace(subjectType)) {
	case "movie":
		return "movie"
	case "tv":
		return "tv"
	}
	switch strings.TrimSpace(typeName) {
	case "电影":
		return "movie"
	case "电视剧", "电视", "剧集":
		return "tv"
	default:
		return ""
	}
}

func typedMediaID(id string) (string, string, error) {
	parts := strings.SplitN(strings.TrimSpace(id), ":", 2)
	if len(parts) != 2 || (parts[0] != "movie" && parts[0] != "tv") || strings.TrimSpace(parts[1]) == "" {
		return "", "", errors.New("媒体 ID 必须使用 movie:123 或 tv:123")
	}
	return parts[0], parts[1], nil
}
