package httpapi

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
	"github.com/moviepilot-go/moviepilot-go/internal/version"
)

// radarrMovie 对齐 V2 `schemas.RadarrMovie`（供 Overseerr / Jellyseerr 等兼容接入）。
type radarrMovie struct {
	ID               *int64 `json:"id,omitempty"`
	Title            string `json:"title,omitempty"`
	Year             string `json:"year,omitempty"`
	IsAvailable      bool   `json:"isAvailable"`
	Monitored        bool   `json:"monitored"`
	TMDBID           int    `json:"tmdbId,omitempty"`
	IMDBID           string `json:"imdbId,omitempty"`
	TitleSlug        string `json:"titleSlug,omitempty"`
	FolderName       string `json:"folderName,omitempty"`
	ProfileID        int    `json:"profileId,omitempty"`
	QualityProfileID int    `json:"qualityProfileId,omitempty"`
	HasFile          bool   `json:"hasFile"`
}

type sonarrSeason struct {
	SeasonNumber int  `json:"seasonNumber"`
	Monitored    bool `json:"monitored"`
}

// sonarrSeries 对齐 V2 `schemas.SonarrSeries`。
type sonarrSeries struct {
	ID                *int64         `json:"id,omitempty"`
	Title             string         `json:"title,omitempty"`
	SeasonCount       int            `json:"seasonCount,omitempty"`
	Seasons           []sonarrSeason `json:"seasons,omitempty"`
	RemotePoster      string         `json:"remotePoster,omitempty"`
	Year              string         `json:"year,omitempty"`
	TMDBID            int            `json:"tmdbId,omitempty"`
	TVDBID            int            `json:"tvdbId,omitempty"`
	IMDBID            string         `json:"imdbId,omitempty"`
	ProfileID         int            `json:"profileId,omitempty"`
	LanguageProfileID int            `json:"languageProfileId,omitempty"`
	QualityProfileID  int            `json:"qualityProfileId,omitempty"`
	IsAvailable       bool           `json:"isAvailable"`
	Monitored         bool           `json:"monitored"`
	HasFile           bool           `json:"hasFile"`
}

// servarrRouter 实现 V2 `app/api/servarr.py` 的 Radarr / Sonarr v3 兼容接口，挂载在 `/api/v3`。
func (d Dependencies) servarrRouter() http.Handler {
	router := chi.NewRouter()
	router.Use(middlewareStripSlashes)
	router.Use(d.requireServarrAPIKey)

	router.Get("/system/status", d.servarrSystemStatus)
	router.Get("/qualityProfile", d.servarrQualityProfile)
	router.Get("/qualityprofile", d.servarrQualityProfile)
	router.Get("/rootfolder", d.servarrRootFolder)
	router.Get("/tag", d.servarrTag)
	router.Get("/languageprofile", d.servarrLanguageProfile)

	router.Get("/movie", d.servarrListMovies)
	router.Get("/movie/lookup", d.servarrLookupMovie)
	router.Get("/movie/{mid}", d.servarrGetMovie)
	router.Post("/movie", d.servarrAddMovie)
	router.Delete("/movie/{mid}", d.servarrDeleteMovie)

	router.Get("/series", d.servarrListSeries)
	router.Get("/series/lookup", d.servarrLookupSeries)
	router.Get("/series/{tid}", d.servarrGetSeries)
	router.Post("/series", d.servarrAddSeries)
	router.Put("/series", d.servarrAddSeries)
	router.Delete("/series/{tid}", d.servarrDeleteSeries)

	return router
}

func middlewareStripSlashes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Path) > 1 && strings.HasSuffix(r.URL.Path, "/") {
			r.URL.Path = strings.TrimRight(r.URL.Path, "/")
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) requireServarrAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-Api-Key"))
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("apikey"))
		}
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("api_key"))
		}
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("token"))
		}
		if !d.matchesAPIToken(provided) {
			writeError(w, http.StatusUnauthorized, "apikey 校验不通过")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d Dependencies) servarrSystemStatus(w http.ResponseWriter, _ *http.Request) {
	ver := version.Version
	if strings.TrimSpace(ver) == "" {
		ver = backendVersion
	}
	zeroVer := map[string]int{
		"major":         0,
		"minor":         0,
		"build":         0,
		"revision":      0,
		"majorRevision": 0,
		"minorRevision": 0,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"appName":                       "MoviePilot",
		"instanceName":                  "moviepilot",
		"version":                       ver,
		"buildTime":                     "",
		"isDebug":                       false,
		"isProduction":                  true,
		"isAdmin":                       true,
		"isUserInteractive":             true,
		"startupPath":                   "/app",
		"appData":                       d.Config.ConfigDir,
		"osName":                        runtime.GOOS,
		"osVersion":                     "",
		"isNetCore":                     true,
		"isLinux":                       runtime.GOOS == "linux",
		"isOsx":                         runtime.GOOS == "darwin",
		"isWindows":                     runtime.GOOS == "windows",
		"isDocker":                      true,
		"mode":                          "console",
		"branch":                        "main",
		"databaseType":                  "postgresql",
		"databaseVersion":               zeroVer,
		"authentication":                "none",
		"migrationVersion":              0,
		"urlBase":                       "",
		"runtimeVersion":                zeroVer,
		"runtimeName":                   "go",
		"startTime":                     "",
		"packageVersion":                ver,
		"packageAuthor":                 "jxxghp",
		"packageUpdateMechanism":        "builtIn",
		"packageUpdateMechanismMessage": "",
	})
}

func (d Dependencies) servarrQualityProfile(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"id":             1,
			"name":           "默认",
			"upgradeAllowed": true,
			"cutoff":         0,
			"items": []map[string]any{
				{
					"id":   0,
					"name": "默认",
					"quality": map[string]any{
						"id":         0,
						"name":       "默认",
						"source":     "0",
						"resolution": 0,
					},
					"items":   []string{"string"},
					"allowed": true,
				},
			},
			"minFormatScore":    0,
			"cutoffFormatScore": 0,
			"formatItems":       []map[string]any{{"id": 0, "format": 0, "name": "默认", "score": 0}},
		},
	})
}

func (d Dependencies) servarrRootFolder(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"id":              1,
			"path":            "/",
			"accessible":      true,
			"freeSpace":       0,
			"unmappedFolders": []any{},
		},
	})
}

func (d Dependencies) servarrTag(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{
		{"id": 1, "label": "默认"},
	})
}

func (d Dependencies) servarrLanguageProfile(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"id":             1,
			"name":           "默认",
			"upgradeAllowed": true,
			"cutoff":         map[string]any{"id": 1, "name": "默认"},
			"languages": []map[string]any{
				{"id": 1, "language": map[string]any{"id": 1, "name": "默认"}, "allowed": true},
			},
		},
	})
}

func servarrSubToRadarrMovie(sub database.Subscription) radarrMovie {
	id := sub.ID
	tmdbID, _ := strconv.Atoi(strings.TrimSpace(sub.MediaID))
	imdbID, _ := sub.Config["imdbid"].(string)
	return radarrMovie{
		ID:               &id,
		Title:            sub.Name,
		Year:             sub.Year,
		IsAvailable:      true,
		Monitored:        true,
		TMDBID:           tmdbID,
		IMDBID:           imdbID,
		ProfileID:        1,
		QualityProfileID: 1,
		HasFile:          sub.InternalState == subscription.Completed,
	}
}

func servarrSubToSonarrSeries(sub database.Subscription) sonarrSeries {
	id := sub.ID
	tmdbID, _ := strconv.Atoi(strings.TrimSpace(sub.MediaID))
	tvdbID := 0
	if raw, ok := sub.Config["tvdbid"]; ok {
		if parsed, err := strconv.Atoi(anyToTrimmedString(raw)); err == nil {
			tvdbID = parsed
		}
	}
	imdbID, _ := sub.Config["imdbid"].(string)
	poster, _ := sub.Config["poster"].(string)
	seasonNum := 1
	if sub.Season != nil && *sub.Season > 0 {
		seasonNum = *sub.Season
	}
	return sonarrSeries{
		ID:          &id,
		Title:       sub.Name,
		SeasonCount: 1,
		Seasons: []sonarrSeason{
			{SeasonNumber: seasonNum, Monitored: true},
		},
		RemotePoster:      poster,
		Year:              sub.Year,
		TMDBID:            tmdbID,
		TVDBID:            tvdbID,
		IMDBID:            imdbID,
		ProfileID:         1,
		LanguageProfileID: 1,
		QualityProfileID:  1,
		IsAvailable:       true,
		Monitored:         true,
		HasFile:           sub.InternalState == subscription.Completed,
	}
}

func isMovieMediaType(mtype string) bool {
	return mtype == "电影" || strings.EqualFold(strings.TrimSpace(mtype), "movie")
}

func isTVMediaType(mtype string) bool {
	return mtype == "电视剧" || strings.EqualFold(strings.TrimSpace(mtype), "tv")
}

func (d Dependencies) servarrListMovies(w http.ResponseWriter, r *http.Request) {
	out := make([]radarrMovie, 0)
	if d.Store != nil {
		subs, err := d.Store.ListSubscriptions(r.Context(), "", true)
		if err == nil {
			for _, sub := range subs {
				if isMovieMediaType(sub.MediaType) {
					out = append(out, servarrSubToRadarrMovie(sub))
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (d Dependencies) servarrLookupMovie(w http.ResponseWriter, r *http.Request) {
	term := strings.TrimSpace(r.URL.Query().Get("term"))
	tmdbStr := strings.TrimSpace(strings.TrimPrefix(term, "tmdb:"))
	tmdbID, _ := strconv.Atoi(tmdbStr)

	var (
		title     string
		year      string
		imdbID    string
		titleSlug string
	)
	if tmdbID > 0 && d.Metadata != nil {
		if detail, err := d.Metadata.Detail(r.Context(), "themoviedb", "movie:"+strconv.Itoa(tmdbID)); err == nil {
			title = detail.Title
			if detail.Year > 0 {
				year = strconv.Itoa(detail.Year)
			}
			titleSlug = detail.OriginalTitle
		}
	}
	if title == "" && term != "" && !strings.HasPrefix(term, "tmdb:") && d.Metadata != nil {
		if res, err := d.Metadata.Search(r.Context(), metadata.Query{Keyword: term, Source: "themoviedb"}); err == nil && len(res.Matches) > 0 {
			m := res.Matches[0].Media
			title = m.Title
			if m.Year > 0 {
				year = strconv.Itoa(m.Year)
			}
			if id, err := strconv.Atoi(strings.TrimSpace(m.ID)); err == nil {
				tmdbID = id
			}
			titleSlug = m.OriginalTitle
		}
	}

	var subID *int64
	monitored := false
	hasFile := false
	if d.Store != nil && tmdbID > 0 {
		if subs, err := d.Store.ListSubscriptions(r.Context(), "", true); err == nil {
			for _, sub := range subs {
				if isMovieMediaType(sub.MediaType) && strings.TrimSpace(sub.MediaID) == strconv.Itoa(tmdbID) {
					id := sub.ID
					subID = &id
					monitored = true
					if sub.InternalState == subscription.Completed {
						hasFile = true
					}
					if title == "" {
						title = sub.Name
					}
					if year == "" {
						year = sub.Year
					}
					break
				}
			}
		}
	}
	if title == "" && tmdbID == 0 {
		writeJSON(w, http.StatusOK, []radarrMovie{{}})
		return
	}
	folderName := title
	if year != "" && folderName != "" {
		folderName = title + " (" + year + ")"
	}
	writeJSON(w, http.StatusOK, []radarrMovie{{
		ID:               subID,
		Title:            title,
		Year:             year,
		IsAvailable:      true,
		Monitored:        monitored,
		TMDBID:           tmdbID,
		IMDBID:           imdbID,
		TitleSlug:        titleSlug,
		FolderName:       folderName,
		ProfileID:        1,
		QualityProfileID: 1,
		HasFile:          hasFile,
	}})
}

func (d Dependencies) findSubscriptionByID(r *http.Request, id int64) (database.Subscription, bool) {
	if d.Store == nil || id <= 0 {
		return database.Subscription{}, false
	}
	subs, err := d.Store.ListSubscriptions(r.Context(), "", true)
	if err != nil {
		return database.Subscription{}, false
	}
	for _, sub := range subs {
		if sub.ID == id {
			return sub, true
		}
	}
	return database.Subscription{}, false
}

func (d Dependencies) servarrGetMovie(w http.ResponseWriter, r *http.Request) {
	mid, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "mid")), 10, 64)
	if err != nil || mid <= 0 {
		writeError(w, http.StatusNotFound, "未找到该电影！")
		return
	}
	sub, found := d.findSubscriptionByID(r, mid)
	if !found {
		writeError(w, http.StatusNotFound, "未找到该电影！")
		return
	}
	writeJSON(w, http.StatusOK, servarrSubToRadarrMovie(sub))
}

func (d Dependencies) servarrAddMovie(w http.ResponseWriter, r *http.Request) {
	if d.Store == nil {
		writeError(w, http.StatusInternalServerError, "添加订阅失败：存储不可用")
		return
	}
	var req radarrMovie
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	tmdbStr := ""
	if req.TMDBID > 0 {
		tmdbStr = strconv.Itoa(req.TMDBID)
		if subs, err := d.Store.ListSubscriptions(r.Context(), "", true); err == nil {
			for _, sub := range subs {
				if isMovieMediaType(sub.MediaType) && strings.TrimSpace(sub.MediaID) == tmdbStr {
					writeJSON(w, http.StatusOK, map[string]any{"id": sub.ID})
					return
				}
			}
		}
	}
	cfg := map[string]any{}
	if req.IMDBID != "" {
		cfg["imdbid"] = req.IMDBID
	}
	sid, err := d.Store.CreateSubscription(r.Context(), database.NewSubscription{
		Username:    "Seerr",
		Name:        strings.TrimSpace(req.Title),
		Year:        strings.TrimSpace(req.Year),
		MediaType:   "电影",
		MediaSource: "themoviedb",
		MediaID:     tmdbStr,
		State:       subscription.PendingSearch,
		Config:      cfg,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "添加订阅失败："+err.Error())
		return
	}
	if d.PublishEvent != nil {
		d.PublishEvent("subscribe.added", "Seerr", map[string]any{
			"subscribe_id": sid,
			"name":         req.Title,
			"type":         "电影",
			"media_id":     tmdbStr,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": sid})
}

func (d Dependencies) servarrDeleteMovie(w http.ResponseWriter, r *http.Request) {
	mid, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "mid")), 10, 64)
	if err != nil || mid <= 0 || d.Store == nil {
		writeError(w, http.StatusNotFound, "未找到该电影！")
		return
	}
	deleted, err := d.Store.DeleteSubscription(r.Context(), mid, "", true)
	if err != nil || !deleted {
		writeError(w, http.StatusNotFound, "未找到该电影！")
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) servarrListSeries(w http.ResponseWriter, r *http.Request) {
	out := make([]sonarrSeries, 0)
	if d.Store != nil {
		subs, err := d.Store.ListSubscriptions(r.Context(), "", true)
		if err == nil {
			for _, sub := range subs {
				if isTVMediaType(sub.MediaType) {
					out = append(out, servarrSubToSonarrSeries(sub))
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (d Dependencies) servarrLookupSeries(w http.ResponseWriter, r *http.Request) {
	term := strings.TrimSpace(r.URL.Query().Get("term"))
	var (
		tvdbID       int
		tmdbID       int
		title        string
		year         string
		poster       string
		imdbID       string
		knownSeasons []int
		seasons      []sonarrSeason
	)
	switch {
	case strings.HasPrefix(strings.ToLower(term), "tvdb:"):
		tvdbID, _ = strconv.Atoi(strings.TrimSpace(term[len("tvdb:"):]))
		if tvdbID > 0 && d.Metadata != nil {
			if detail, err := d.Metadata.Detail(r.Context(), "thetvdb", strconv.Itoa(tvdbID)); err == nil {
				title = detail.Title
				if detail.Year > 0 {
					year = strconv.Itoa(detail.Year)
				}
				poster = detail.PosterURL
				for s := 1; s <= detail.NumberOfSeasons; s++ {
					knownSeasons = append(knownSeasons, s)
				}
			}
		}
	case strings.HasPrefix(strings.ToLower(term), "tmdb:"):
		tmdbID, _ = strconv.Atoi(strings.TrimSpace(term[len("tmdb:"):]))
		if tmdbID > 0 && d.Metadata != nil {
			if detail, err := d.Metadata.Detail(r.Context(), "themoviedb", "tv:"+strconv.Itoa(tmdbID)); err == nil {
				title = detail.Title
				if detail.Year > 0 {
					year = strconv.Itoa(detail.Year)
				}
				poster = detail.PosterURL
				for s := 1; s <= detail.NumberOfSeasons; s++ {
					knownSeasons = append(knownSeasons, s)
				}
			}
		}
	default:
		keyword := strings.ReplaceAll(term, "+", " ")
		if keyword != "" && d.Metadata != nil {
			if res, err := d.Metadata.Search(r.Context(), metadata.Query{Keyword: keyword, Source: "themoviedb"}); err == nil && len(res.Matches) > 0 {
				m := res.Matches[0].Media
				title = m.Title
				if m.Year > 0 {
					year = strconv.Itoa(m.Year)
				}
				poster = m.PosterURL
				if id, err := strconv.Atoi(strings.TrimSpace(m.ID)); err == nil {
					tmdbID = id
				}
			}
		}
	}

	var subID *int64
	monitored := false
	monitoredSeasons := map[int]bool{}
	if d.Store != nil {
		if subs, err := d.Store.ListSubscriptions(r.Context(), "", true); err == nil {
			for _, sub := range subs {
				if !isTVMediaType(sub.MediaType) {
					continue
				}
				matched := (tmdbID > 0 && strings.TrimSpace(sub.MediaID) == strconv.Itoa(tmdbID)) ||
					(tvdbID > 0 && anyToTrimmedString(sub.Config["tvdbid"]) == strconv.Itoa(tvdbID))
				if matched {
					id := sub.ID
					subID = &id
					monitored = true
					if sub.Season != nil && *sub.Season > 0 {
						monitoredSeasons[*sub.Season] = true
					}
					if title == "" {
						title = sub.Name
					}
					if year == "" {
						year = sub.Year
					}
				}
			}
		}
	}
	if len(knownSeasons) > 0 {
		for _, s := range knownSeasons {
			seasons = append(seasons, sonarrSeason{SeasonNumber: s, Monitored: monitoredSeasons[s]})
		}
	} else {
		for s := range monitoredSeasons {
			seasons = append(seasons, sonarrSeason{SeasonNumber: s, Monitored: true})
		}
	}
	if title == "" && tmdbID == 0 && tvdbID == 0 {
		writeJSON(w, http.StatusOK, []sonarrSeries{{}})
		return
	}
	writeJSON(w, http.StatusOK, []sonarrSeries{{
		ID:                subID,
		Title:             title,
		SeasonCount:       len(seasons),
		Seasons:           seasons,
		RemotePoster:      poster,
		Year:              year,
		TMDBID:            tmdbID,
		TVDBID:            tvdbID,
		IMDBID:            imdbID,
		ProfileID:         1,
		LanguageProfileID: 1,
		QualityProfileID:  1,
		IsAvailable:       true,
		Monitored:         monitored,
		HasFile:           false,
	}})
}

func (d Dependencies) servarrGetSeries(w http.ResponseWriter, r *http.Request) {
	tid, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "tid")), 10, 64)
	if err != nil || tid <= 0 {
		writeError(w, http.StatusNotFound, "未找到该电视剧！")
		return
	}
	sub, found := d.findSubscriptionByID(r, tid)
	if !found {
		writeError(w, http.StatusNotFound, "未找到该电视剧！")
		return
	}
	writeJSON(w, http.StatusOK, servarrSubToSonarrSeries(sub))
}

func (d Dependencies) servarrAddSeries(w http.ResponseWriter, r *http.Request) {
	if d.Store == nil {
		writeError(w, http.StatusInternalServerError, "添加订阅失败：存储不可用")
		return
	}
	var req sonarrSeries
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	tmdbStr := ""
	if req.TMDBID > 0 {
		tmdbStr = strconv.Itoa(req.TMDBID)
	}
	existingSeasons := map[int]int64{}
	if subs, err := d.Store.ListSubscriptions(r.Context(), "", true); err == nil {
		for _, sub := range subs {
			if !isTVMediaType(sub.MediaType) {
				continue
			}
			if (tmdbStr != "" && strings.TrimSpace(sub.MediaID) == tmdbStr) ||
				(req.TVDBID > 0 && anyToTrimmedString(sub.Config["tvdbid"]) == strconv.Itoa(req.TVDBID)) {
				sn := 1
				if sub.Season != nil {
					sn = *sub.Season
				}
				existingSeasons[sn] = sub.ID
			}
		}
	}
	var leftSeasons []sonarrSeason
	if len(req.Seasons) == 0 {
		leftSeasons = []sonarrSeason{{SeasonNumber: 1, Monitored: true}}
	} else {
		for _, s := range req.Seasons {
			if _, exists := existingSeasons[s.SeasonNumber]; exists {
				continue
			}
			leftSeasons = append(leftSeasons, s)
		}
	}
	if len(leftSeasons) == 0 {
		for _, id := range existingSeasons {
			writeJSON(w, http.StatusOK, map[string]any{"id": id})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": 1})
		return
	}
	var lastID int64
	var lastErr error
	for _, s := range leftSeasons {
		if !s.Monitored {
			continue
		}
		sn := s.SeasonNumber
		if sn <= 0 {
			sn = 1
		}
		cfg := map[string]any{}
		if req.TVDBID > 0 {
			cfg["tvdbid"] = req.TVDBID
		}
		if req.IMDBID != "" {
			cfg["imdbid"] = req.IMDBID
		}
		if req.RemotePoster != "" {
			cfg["poster"] = req.RemotePoster
		}
		sid, err := d.Store.CreateSubscription(r.Context(), database.NewSubscription{
			Username:    "Seerr",
			Name:        strings.TrimSpace(req.Title),
			Year:        strings.TrimSpace(req.Year),
			MediaType:   "电视剧",
			Season:      &sn,
			MediaSource: "themoviedb",
			MediaID:     tmdbStr,
			State:       subscription.PendingSearch,
			Config:      cfg,
		})
		if err != nil {
			lastErr = err
			continue
		}
		lastID = sid
		if d.PublishEvent != nil {
			d.PublishEvent("subscribe.added", "Seerr", map[string]any{
				"subscribe_id": sid,
				"name":         req.Title,
				"type":         "电视剧",
				"season":       sn,
				"media_id":     tmdbStr,
			})
		}
	}
	if lastID > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"id": lastID})
		return
	}
	if lastErr != nil {
		writeError(w, http.StatusInternalServerError, "添加订阅失败："+lastErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": 1})
}

func (d Dependencies) servarrDeleteSeries(w http.ResponseWriter, r *http.Request) {
	tid, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "tid")), 10, 64)
	if err != nil || tid <= 0 || d.Store == nil {
		writeError(w, http.StatusNotFound, "未找到该电视剧！")
		return
	}
	deleted, err := d.Store.DeleteSubscription(r.Context(), tid, "", true)
	if err != nil || !deleted {
		writeError(w, http.StatusNotFound, "未找到该电视剧！")
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}
