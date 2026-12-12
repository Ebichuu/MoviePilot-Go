package httpapi

import (
	"net/http"

	siteservice "github.com/moviepilot-go/moviepilot-go/internal/site/service"
)

func (d Dependencies) lastSearchSource() *siteservice.DefaultService {
	return d.SiteService
}

// lastSearch 复刻 V2 `/search/last`（app/api/endpoints/search.py:352–358）。
func (d Dependencies) lastSearch(w http.ResponseWriter, r *http.Request) {
	source := d.lastSearchSource()
	if source == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, searchContexts(source.LastSearchResults(), d.Config.Location))
}

// lastSearchContext 复刻 V2 `/search/last/context`（app/api/endpoints/search.py:361–380）。
func (d Dependencies) lastSearchContext(w http.ResponseWriter, r *http.Request) {
	source := d.lastSearchSource()
	if source == nil {
		writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{
			"params": map[string]any{}, "results": []any{},
		}})
		return
	}
	req := source.LastSearchRequest()
	rawResults := source.LastSearchResults()
	keyword := req.Keyword
	if keyword == "" && len(req.Keywords) > 0 {
		keyword = req.Keywords[0]
	}
	if keyword == "" && len(rawResults) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{
			"params": map[string]any{}, "results": []any{},
		}})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{
		"params": map[string]any{
			"keyword":     keyword,
			"type":        "",
			"area":        "title",
			"title":       "",
			"year":        "",
			"season":      "",
			"episode":     "",
			"sites":       "",
			"result_type": "torrent",
			"page":        req.Page,
			"limit":       req.Limit,
		},
		"results": searchContexts(rawResults, d.Config.Location),
	}})
}
