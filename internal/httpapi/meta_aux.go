package httpapi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
)

func (d Dependencies) bangumiPassthrough(w http.ResponseWriter, r *http.Request, build func(*http.Request) string) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("bangumi")
	bangumi, assertOK := provider.(*metadata.Bangumi)
	if !ok || !assertOK || bangumi == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 Bangumi 数据源"})
		return
	}
	result, err := bangumi.Raw(r.Context(), build(r), url.Values{})
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("Bangumi 请求失败", "path", build(r), "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "Bangumi 请求失败，请检查网络"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// bangumiSubject 对应 V2 `GET /bangumi/{bangumiid}`：返回统一 V2 `schemas.MediaInfo`（58 键）。
func (d Dependencies) bangumiSubject(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("bangumi")
	bangumi, assertOK := provider.(*metadata.Bangumi)
	if !ok || !assertOK || bangumi == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 Bangumi 数据源"})
		return
	}
	rawID := strings.TrimSpace(chi.URLParam(r, "bangumiid"))
	if rawID == "" {
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	item, err := d.Metadata.Detail(r.Context(), "bangumi", rawID)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("Bangumi 请求失败", "path", "v0/subjects/"+rawID, "error", err)
		}
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	writeJSON(w, http.StatusOK, v2MediaInfo(item, 0))
}

// bangumiCredits 对应 V2 `GET /bangumi/credits/{bangumiid}`（人物列表，支持 page/count 分页）。
//
// 不能原样透传：V2 返回的是 MediaPerson 列表，每条要带 source="bangumi"（前端
// PersonCard 靠 source 决定头像字段，bangumi 读 images.medium）。透传原始
// 对象数组的话卡片只有名字没有头像。
func (d Dependencies) bangumiCredits(w http.ResponseWriter, r *http.Request) {
	persons := []any{}
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	provider, ok := d.Metadata.Provider("bangumi")
	bangumi, assertOK := provider.(*metadata.Bangumi)
	if !ok || !assertOK || bangumi == nil {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	subjectID := chi.URLParam(r, "bangumiid")
	// 对齐 V2 `BangumiApi.credits`：优先查询 `/v0/subjects/{id}/characters`，取每个角色首位声优并把角色名写入 `career`。
	// 若上游仅提供 `/persons`（兼容旧测试桩）则回退。
	result, err := bangumi.Raw(r.Context(), "v0/subjects/"+subjectID+"/characters", nil)
	usedCharacters := err == nil
	if err != nil {
		result, err = bangumi.Raw(r.Context(), "v0/subjects/"+subjectID+"/persons", nil)
	}
	if err != nil {
		slog.WarnContext(r.Context(), "Bangumi 演职员查询失败", "bangumiid", subjectID, "error", err)
		writeJSON(w, http.StatusOK, persons)
		return
	}
	entries, assertOK := result.([]any)
	if !assertOK {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	for _, entry := range entries {
		item, itemOK := entry.(map[string]any)
		if !itemOK {
			continue
		}
		if usedCharacters {
			actors, _ := item["actors"].([]any)
			if len(actors) == 0 {
				continue
			}
			actorObj, ok := actors[0].(map[string]any)
			if !ok || actorObj == nil {
				continue
			}
			fields := make(map[string]any, len(actorObj)+1)
			for k, v := range actorObj {
				if k == "images" {
					v = normalizeBangumiImages(v)
				}
				fields[k] = v
			}
			if charName, ok := item["name"].(string); ok && strings.TrimSpace(charName) != "" {
				fields["career"] = []string{charName}
			}
			persons = append(persons, v2MediaPerson("bangumi", fields))
			continue
		}
		fields := make(map[string]any, len(item))
		for k, v := range item {
			if k == "images" {
				v = normalizeBangumiImages(v)
			}
			fields[k] = v
		}
		persons = append(persons, v2MediaPerson("bangumi", fields))
	}
	page := creditsPageFromRequest(r)
	count := parseHistoryInt(r.URL.Query().Get("count"), tmdbMediaListPageSize, 1, 100)
	start := (page - 1) * count
	if start >= len(persons) {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	end := min(start+count, len(persons))
	writeJSON(w, http.StatusOK, persons[start:end])
}

// bangumiPerson 对应 V2 `GET /bangumi/person/{person_id}`。
func (d Dependencies) bangumiPerson(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("bangumi")
	bangumi, assertOK := provider.(*metadata.Bangumi)
	if !ok || !assertOK || bangumi == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 Bangumi 数据源"})
		return
	}
	path := "v0/persons/" + chi.URLParam(r, "person_id")
	result, err := bangumi.Raw(r.Context(), path, url.Values{})
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("Bangumi 请求失败", "path", path, "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "Bangumi 请求失败，请检查网络"})
		return
	}
	obj, ok := result.(map[string]any)
	if !ok || obj == nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	fields := map[string]any{
		"id":        obj["id"],
		"name":      obj["name"],
		"images":    normalizeBangumiImages(obj["images"]),
		"biography": obj["summary"],
		"gender":    obj["gender"],
	}
	if bd, exists := obj["birth_day"]; exists && bd != nil {
		if n, okInt := anyToInt(bd); okInt {
			fields["birthday"] = strconv.Itoa(n)
		} else {
			fields["birthday"] = strings.TrimSpace(anyToTrimmedString(bd))
		}
	}
	writeJSON(w, http.StatusOK, v2MediaPerson("bangumi", fields))
}

func normalizeBangumiImages(raw any) any {
	if raw == nil {
		return nil
	}
	imgMap, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	for _, v := range imgMap {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return imgMap
		}
	}
	return nil
}

// bangumiPersonCredits 对应 V2 `GET /bangumi/person/credits/{person_id}`，返回 `List[MediaInfo]`。
func (d Dependencies) bangumiPersonCredits(w http.ResponseWriter, r *http.Request) {
	d.bangumiMediaListEndpoint(w, r, "v0/persons/"+strings.TrimSpace(chi.URLParam(r, "person_id"))+"/subjects")
}

// bangumiRecommend 对应 V2 `GET /bangumi/recommend/{bangumiid}`（关联条目），返回 `List[MediaInfo]`。
func (d Dependencies) bangumiRecommend(w http.ResponseWriter, r *http.Request) {
	d.bangumiMediaListEndpoint(w, r, "v0/subjects/"+strings.TrimSpace(chi.URLParam(r, "bangumiid"))+"/subjects")
}

func (d Dependencies) bangumiMediaListEndpoint(w http.ResponseWriter, r *http.Request, path string) {
	empty := []map[string]any{}
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	provider, ok := d.Metadata.Provider("bangumi")
	bangumi, assertOK := provider.(*metadata.Bangumi)
	if !ok || !assertOK || bangumi == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	result, err := bangumi.Raw(r.Context(), path, url.Values{})
	if err != nil {
		slog.WarnContext(r.Context(), "Bangumi 关联媒体查询失败", "path", path, "error", err)
		writeJSON(w, http.StatusOK, empty)
		return
	}
	entries, ok := result.([]any)
	if !ok || len(entries) == 0 {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	medias := make([]metadata.Media, 0, len(entries))
	seen := make(map[int]struct{}, len(entries))
	for _, entry := range entries {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id, ok := anyToInt(obj["id"])
		if !ok || id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		nameCN, _ := obj["name_cn"].(string)
		name, _ := obj["name"].(string)
		title := strings.TrimSpace(nameCN)
		if title == "" {
			title = strings.TrimSpace(name)
		}
		if title == "" {
			continue
		}
		year := 0
		if dateStr, _ := obj["date"].(string); len(strings.TrimSpace(dateStr)) >= 4 {
			if y, yErr := strconv.Atoi(strings.TrimSpace(dateStr)[:4]); yErr == nil && y > 0 {
				year = y
			}
		}
		var poster string
		if imgMap, ok := obj["images"].(map[string]any); ok {
			for _, k := range []string{"large", "common", "medium"} {
				if u, _ := imgMap[k].(string); strings.TrimSpace(u) != "" {
					poster = strings.TrimSpace(u)
					break
				}
			}
		} else if imgStr, ok := obj["image"].(string); ok {
			poster = strings.TrimSpace(imgStr)
		}
		summary, _ := obj["summary"].(string)
		var vote float64
		if vf, ok := obj["score"].(float64); ok {
			vote = vf
		} else if ratingMap, ok := obj["rating"].(map[string]any); ok {
			if rf, ok := ratingMap["score"].(float64); ok {
				vote = rf
			}
		}
		medias = append(medias, metadata.Media{
			Source:        "bangumi",
			ID:            strconv.Itoa(id),
			Type:          "tv",
			Title:         title,
			OriginalTitle: strings.TrimSpace(name),
			Year:          year,
			Overview:      summary,
			PosterURL:     poster,
			VoteAverage:   vote,
		})
	}
	page := creditsPageFromRequest(r)
	if page > 1 {
		start := (page - 1) * tmdbMediaListPageSize
		if start >= len(medias) {
			writeMediaList(w, nil)
			return
		}
		end := start + tmdbMediaListPageSize
		if end > len(medias) {
			end = len(medias)
		}
		medias = medias[start:end]
	}
	writeMediaList(w, medias)
}

const (
	anilistSubjectQuery = "query($id:Int){Media(id:$id,type:ANIME){id format title{romaji english native} seasonYear startDate{year month day} endDate{year month day} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore popularity duration episodes status isAdult countryOfOrigin genres synonyms studios(isMain:true){nodes{name}}}}"
	// 演职员照 V2 的写法取「角色边 + 日语配音演员」：给出来的 id 是 Staff id，
	// 前端点进去才落到正确的人物页（直接拿角色 id 会查错人）。
	anilistCreditsQuery       = "query($id:Int,$page:Int,$count:Int){Media(id:$id,type:ANIME){characters(page:$page,perPage:$count,sort:[ROLE,RELEVANCE]){edges{role node{name{full native}} voiceActors(language:JAPANESE,sort:[RELEVANCE]){id name{full native alternative} image{large medium} siteUrl}}}}}"
	anilistDiscoverQuery      = "query{Page(page:1,perPage:20){media(sort:POPULARITY_DESC,type:ANIME){id format title{romaji english native} coverImage{large} averageScore}}}"
	anilistPersonQuery        = "query($id:Int){Staff(id:$id){id name{full native alternative} image{large medium} description(asHtml:false) dateOfBirth{year month day} dateOfDeath{year month day} gender homeTown primaryOccupations siteUrl}}"
	anilistPersonCreditsQuery = "query($id:Int,$page:Int,$count:Int){Staff(id:$id){characterMedia(page:$page,perPage:$count,sort:[POPULARITY_DESC]){nodes{id format title{romaji english native} seasonYear startDate{year month day} endDate{year month day} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore popularity duration episodes status isAdult countryOfOrigin genres synonyms studios(isMain:true){nodes{name}}}} staffMedia(page:$page,perPage:$count,sort:START_DATE_DESC){nodes{id format title{romaji english native} seasonYear startDate{year month day} endDate{year month day} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore popularity duration episodes status isAdult countryOfOrigin genres synonyms studios(isMain:true){nodes{name}}}}}}"
	anilistRecommendQuery     = "query($id:Int,$page:Int,$count:Int){Media(id:$id){recommendations(page:$page,perPage:$count,sort:[RATING_DESC,ID]){nodes{mediaRecommendation{id format title{romaji english native} seasonYear startDate{year month day} endDate{year month day} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore popularity duration episodes status isAdult countryOfOrigin genres synonyms studios(isMain:true){nodes{name}}}}}}}"
)

func (d Dependencies) anilistPassthrough(w http.ResponseWriter, r *http.Request, query string, variables map[string]any) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 AniList 数据源"})
		return
	}
	result, err := anilist.Raw(r.Context(), query, variables)
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("AniList 请求失败", "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "AniList 请求失败，请检查网络"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func anilistIDParam(r *http.Request, name string) int {
	return parseHistoryInt(chi.URLParam(r, name), 0, 0, 2_000_000_000)
}

// anilistSubject 对应 V2 `GET /anilist/{anilist_id}`：返回统一 V2 `schemas.MediaInfo`（58 键），查不到返回空 MediaInfo。
func (d Dependencies) anilistSubject(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 AniList 数据源"})
		return
	}
	result, err := anilist.Raw(r.Context(), anilistSubjectQuery, map[string]any{"id": anilistIDParam(r, "anilist_id")})
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("AniList 请求失败", "error", err)
		}
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	mediaObj, mediaOK := result["Media"].(map[string]any)
	if !mediaOK || mediaObj == nil {
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	parsed, ok := parseRawAniListMedia(mediaObj)
	if !ok {
		writeJSON(w, http.StatusOK, emptyMediaInfo())
		return
	}
	writeJSON(w, http.StatusOK, v2MediaInfo(parsed, 0))
}

// anilistCredits 对应 V2 `GET /anilist/credits/{anilist_id}`。
//
// 同样要把 GraphQL 返回的 edges 摊平成 MediaPerson 列表：前端是 `concat` 进数组的，
// 直接透传 `{Media:{characters:{edges:[...]}}}` 对象的话演员卡片整块空白。
func (d Dependencies) anilistCredits(w http.ResponseWriter, r *http.Request) {
	persons := []any{}
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	count := parseHistoryInt(r.URL.Query().Get("count"), 20, 1, 50)
	data, err := anilist.Raw(r.Context(), anilistCreditsQuery, map[string]any{
		"id":    anilistIDParam(r, "anilist_id"),
		"page":  creditsPageFromRequest(r),
		"count": count,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "AniList 演职员查询失败", "anilist_id", chi.URLParam(r, "anilist_id"), "error", err)
		writeJSON(w, http.StatusOK, persons)
		return
	}
	media, mediaOK := data["Media"].(map[string]any)
	if !mediaOK {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	characters, charactersOK := media["characters"].(map[string]any)
	if !charactersOK {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	edges, edgesOK := characters["edges"].([]any)
	if !edgesOK {
		writeJSON(w, http.StatusOK, persons)
		return
	}
	for _, rawEdge := range edges {
		edge, edgeOK := rawEdge.(map[string]any)
		if !edgeOK {
			continue
		}
		voiceActors, actorsOK := edge["voiceActors"].([]any)
		if !actorsOK || len(voiceActors) == 0 {
			// 没有配音演员的角色（例如只出现在原作里的角色）不产出人物卡。
			continue
		}
		actor, actorOK := voiceActors[0].(map[string]any)
		if !actorOK {
			continue
		}
		name := anilistPersonName(actor)
		if name == "" {
			continue
		}
		nameMap, _ := actor["name"].(map[string]any)
		origName, _ := nameMap["full"].(string)
		altNames := anilistStringSlice(nameMap["alternative"])
		fields := map[string]any{
			"id":            actor["id"],
			"name":          name,
			"original_name": optionalText(strings.TrimSpace(origName)),
			"also_known_as": altNames,
			"type":          1,
		}
		if character, charOK := edge["node"].(map[string]any); charOK {
			if characterName := anilistPersonName(character); characterName != "" {
				fields["character"] = characterName
			}
		}
		if image, hasImage := actor["image"]; hasImage {
			fields["images"] = image
			fields["avatar"] = image
		}
		if siteURL, hasURL := actor["siteUrl"]; hasURL {
			fields["url"] = siteURL
		}
		persons = append(persons, v2MediaPerson("anilist", fields))
	}
	writeJSON(w, http.StatusOK, persons)
}

// anilistPersonName 对齐 V2 `AniListModule._person_name`：优先原语言 `native`，为空时退回 `full`。
func anilistPersonName(item map[string]any) string {
	name, nameOK := item["name"].(map[string]any)
	if !nameOK {
		return ""
	}
	if native, nativeOK := name["native"].(string); nativeOK && strings.TrimSpace(native) != "" {
		return strings.TrimSpace(native)
	}
	full, _ := name["full"].(string)
	return strings.TrimSpace(full)
}

func anilistStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func anilistFuzzyDate(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	year, okY := anyToInt(m["year"])
	if !okY || year <= 0 {
		return nil
	}
	month, okM := anyToInt(m["month"])
	day, okD := anyToInt(m["day"])
	if okM && month > 0 && okD && day > 0 {
		return strconv.Itoa(year) + "-" + pad2(month) + "-" + pad2(day)
	}
	if okM && month > 0 {
		return strconv.Itoa(year) + "-" + pad2(month)
	}
	return strconv.Itoa(year)
}

// anilistDiscover 已迁到 recommend_compat.go：探索页要的是 V2 的 MediaInfo 列表，
// 不能像这里其它接口那样透传 GraphQL 的 `{Page:{media:[...]}}` 对象。

// anilistPerson 对应 V2 `GET /anilist/person/{person_id}`：返回扁平 `MediaPerson` 供 `PersonDetailView` 渲染。
func (d Dependencies) anilistPerson(w http.ResponseWriter, r *http.Request) {
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置元数据源"})
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "未配置 AniList 数据源"})
		return
	}
	result, err := anilist.Raw(r.Context(), anilistPersonQuery, map[string]any{"id": anilistIDParam(r, "person_id")})
	if err != nil {
		if d.Logger != nil {
			d.Logger.Warn("AniList 请求失败", "error", err)
		}
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "AniList 请求失败，请检查网络"})
		return
	}
	staff, ok := result["Staff"].(map[string]any)
	if !ok || staff == nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	nameMap, _ := staff["name"].(map[string]any)
	origName, _ := nameMap["full"].(string)
	aliases := anilistStringSlice(nameMap["alternative"])
	desc, _ := staff["description"].(string)
	fields := map[string]any{
		"id":             staff["id"],
		"type":           1,
		"name":           anilistPersonName(staff),
		"original_name":  optionalText(strings.TrimSpace(origName)),
		"also_known_as":  aliases,
		"images":         staff["image"],
		"avatar":         staff["image"],
		"biography":      optionalText(desc),
		"birthday":       anilistFuzzyDate(staff["dateOfBirth"]),
		"deathday":       anilistFuzzyDate(staff["dateOfDeath"]),
		"gender":         staff["gender"],
		"place_of_birth": staff["homeTown"],
		"career":         anilistStringSlice(staff["primaryOccupations"]),
		"url":            staff["siteUrl"],
	}
	writeJSON(w, http.StatusOK, v2MediaPerson("anilist", fields))
}

// anilistPersonCredits 对应 V2 `GET /anilist/person/credits/{person_id}`，返回 `List[MediaInfo]`。
func (d Dependencies) anilistPersonCredits(w http.ResponseWriter, r *http.Request) {
	empty := []map[string]any{}
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	count := parseHistoryInt(r.URL.Query().Get("count"), 20, 1, 50)
	data, err := anilist.Raw(r.Context(), anilistPersonCreditsQuery, map[string]any{
		"id":    anilistIDParam(r, "person_id"),
		"page":  creditsPageFromRequest(r),
		"count": count,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "AniList 人物作品查询失败", "person_id", chi.URLParam(r, "person_id"), "error", err)
		writeJSON(w, http.StatusOK, empty)
		return
	}
	staff, _ := data["Staff"].(map[string]any)
	var nodes []any
	if charMedia, ok := staff["characterMedia"].(map[string]any); ok {
		nodes, _ = charMedia["nodes"].([]any)
	}
	if len(nodes) == 0 {
		if staffMedia, ok := staff["staffMedia"].(map[string]any); ok {
			nodes, _ = staffMedia["nodes"].([]any)
		}
	}
	items := make([]metadata.Media, 0, len(nodes))
	for _, entry := range nodes {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if m, ok := parseRawAniListMedia(obj); ok {
			items = append(items, m)
		}
	}
	writeMediaList(w, items)
}

// anilistRecommend 对应 V2 `GET /anilist/recommend/{anilist_id}`，返回 `List[MediaInfo]`。
func (d Dependencies) anilistRecommend(w http.ResponseWriter, r *http.Request) {
	empty := []map[string]any{}
	if d.Metadata == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	provider, ok := d.Metadata.Provider("anilist")
	anilist, assertOK := provider.(*metadata.AniList)
	if !ok || !assertOK || anilist == nil {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	count := parseHistoryInt(r.URL.Query().Get("count"), 20, 1, 50)
	data, err := anilist.Raw(r.Context(), anilistRecommendQuery, map[string]any{
		"id":    anilistIDParam(r, "anilist_id"),
		"page":  creditsPageFromRequest(r),
		"count": count,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "AniList 推荐查询失败", "anilist_id", chi.URLParam(r, "anilist_id"), "error", err)
		writeJSON(w, http.StatusOK, empty)
		return
	}
	mediaObj, _ := data["Media"].(map[string]any)
	recs, _ := mediaObj["recommendations"].(map[string]any)
	nodes, _ := recs["nodes"].([]any)
	items := make([]metadata.Media, 0, len(nodes))
	for _, entry := range nodes {
		node, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		recObj, ok := node["mediaRecommendation"].(map[string]any)
		if !ok {
			continue
		}
		if m, ok := parseRawAniListMedia(recObj); ok {
			items = append(items, m)
		}
	}
	writeMediaList(w, items)
}
