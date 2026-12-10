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
	result, err := bangumi.Raw(r.Context(), "v0/subjects/"+chi.URLParam(r, "bangumiid")+"/persons", nil)
	if err != nil {
		slog.WarnContext(r.Context(), "Bangumi 演职员查询失败", "bangumiid", chi.URLParam(r, "bangumiid"), "error", err)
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
		person := map[string]any{"source": "bangumi"}
		// 只保留 MediaPerson 里有的字段，避免把 bangumi 的私有结构灌给前端。
		for _, key := range []string{"id", "name", "type", "images", "relation", "career"} {
			if value, exists := item[key]; exists {
				if key == "images" {
					value = normalizeBangumiImages(value)
				}
				person[key] = value
			}
		}
		persons = append(persons, person)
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
	if obj, ok := result.(map[string]any); ok {
		if _, hasBio := obj["biography"]; !hasBio {
			if summary, ok := obj["summary"].(string); ok {
				obj["biography"] = summary
			}
		}
		if _, hasSource := obj["source"]; !hasSource {
			obj["source"] = "bangumi"
		}
		if imgs, hasImgs := obj["images"]; hasImgs {
			obj["images"] = normalizeBangumiImages(imgs)
		}
	}
	writeJSON(w, http.StatusOK, result)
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
	anilistSubjectQuery = "query($id:Int){Media(id:$id){id title{romaji native} coverImage{large} description(asHtml:false) startDate{year}}}"
	// 演职员照 V2 的写法取「角色边 + 日语配音演员」：给出来的 id 是 Staff id，
	// 前端点进去才落到正确的人物页（直接拿角色 id 会查错人）。
	anilistCreditsQuery       = "query($id:Int,$page:Int,$count:Int){Media(id:$id,type:ANIME){characters(page:$page,perPage:$count,sort:[ROLE,RELEVANCE]){edges{role node{name{full native}} voiceActors(language:JAPANESE,sort:[RELEVANCE]){id name{full native} image{large medium} siteUrl}}}}}"
	anilistDiscoverQuery      = "query{Page(page:1,perPage:20){media(sort:POPULARITY_DESC,type:ANIME){id title{romaji native} coverImage{large} averageScore}}}"
	anilistPersonQuery        = "query($id:Int){Staff(id:$id){id name{full native alternative} image{large medium} description(asHtml:false)}}"
	anilistPersonCreditsQuery = "query($id:Int,$page:Int,$count:Int){Staff(id:$id){staffMedia(page:$page,perPage:$count,sort:START_DATE_DESC){nodes{id title{romaji english native} seasonYear startDate{year} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore episodes synonyms}}}}"
	anilistRecommendQuery     = "query($id:Int,$page:Int,$count:Int){Media(id:$id){recommendations(page:$page,perPage:$count,sort:[RATING_DESC,ID]){nodes{mediaRecommendation{id title{romaji english native} seasonYear startDate{year} description(asHtml:false) coverImage{extraLarge large} bannerImage averageScore episodes synonyms}}}}}"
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

// anilistSubject 对应 V2 `GET /anilist/{anilist_id}`。
func (d Dependencies) anilistSubject(w http.ResponseWriter, r *http.Request) {
	d.anilistPassthrough(w, r, anilistSubjectQuery, map[string]any{"id": anilistIDParam(r, "anilist_id")})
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
	data, err := anilist.Raw(r.Context(), anilistCreditsQuery, map[string]any{
		"id":    anilistIDParam(r, "anilist_id"),
		"page":  creditsPageFromRequest(r),
		"count": tmdbCreditsPageSize,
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
		person := map[string]any{"source": "anilist", "id": actor["id"], "name": name, "type": 1}
		if character, charOK := edge["node"].(map[string]any); charOK {
			if characterName := anilistPersonName(character); characterName != "" {
				person["character"] = characterName
			}
		}
		if image, hasImage := actor["image"]; hasImage {
			person["images"] = image
		}
		if siteURL, hasURL := actor["siteUrl"]; hasURL {
			person["url"] = siteURL
		}
		persons = append(persons, person)
	}
	writeJSON(w, http.StatusOK, persons)
}

// anilistPersonName 取 AniList 的 `name{full native}`，全名为空时退回原名。
func anilistPersonName(item map[string]any) string {
	name, nameOK := item["name"].(map[string]any)
	if !nameOK {
		return ""
	}
	if full, fullOK := name["full"].(string); fullOK && strings.TrimSpace(full) != "" {
		return strings.TrimSpace(full)
	}
	native, _ := name["native"].(string)
	return strings.TrimSpace(native)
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
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	aliases := []string{}
	if nameMap, ok := staff["name"].(map[string]any); ok {
		if native, ok := nameMap["native"].(string); ok && strings.TrimSpace(native) != "" {
			aliases = append(aliases, strings.TrimSpace(native))
		}
		if rawAlt, ok := nameMap["alternative"].([]any); ok {
			for _, item := range rawAlt {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					aliases = append(aliases, strings.TrimSpace(s))
				}
			}
		}
	}
	desc, _ := staff["description"].(string)
	person := map[string]any{
		"source":        "anilist",
		"id":            staff["id"],
		"name":          anilistPersonName(staff),
		"images":        staff["image"],
		"biography":     desc,
		"also_known_as": aliases,
	}
	writeJSON(w, http.StatusOK, person)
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
	data, err := anilist.Raw(r.Context(), anilistPersonCreditsQuery, map[string]any{
		"id":    anilistIDParam(r, "person_id"),
		"page":  creditsPageFromRequest(r),
		"count": tmdbMediaListPageSize,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "AniList 人物作品查询失败", "person_id", chi.URLParam(r, "person_id"), "error", err)
		writeJSON(w, http.StatusOK, empty)
		return
	}
	staff, _ := data["Staff"].(map[string]any)
	staffMedia, _ := staff["staffMedia"].(map[string]any)
	nodes, _ := staffMedia["nodes"].([]any)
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
	data, err := anilist.Raw(r.Context(), anilistRecommendQuery, map[string]any{
		"id":    anilistIDParam(r, "anilist_id"),
		"page":  creditsPageFromRequest(r),
		"count": tmdbMediaListPageSize,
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
