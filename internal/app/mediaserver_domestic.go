package app

import (
	"context"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaindex"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/trimemedia"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/ugreen"
	"github.com/moviepilot-go/moviepilot-go/internal/mediaserver/zspace"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

func playURLDomesticEntry(entry *mediaServerEntry, itemID string) (string, bool) {
	switch {
	case entry.trime != nil:
		u := entry.trime.PlayURL(itemID, "")
		return u, u != ""
	case entry.ugreen != nil:
		u := entry.ugreen.PlayURL(itemID)
		return u, u != ""
	case entry.zspace != nil:
		u := entry.zspace.PlayURL(itemID)
		return u, u != ""
	default:
		return "", false
	}
}

func listDomesticLibraries(ctx context.Context, entry *mediaServerEntry) ([]httpapi.MediaServerLibrary, error) {
	switch {
	case entry.trime != nil:
		libs, err := entry.trime.ListLibraries(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]httpapi.MediaServerLibrary, 0, len(libs))
		for _, lib := range libs {
			out = append(out, httpapi.MediaServerLibrary{
				Name: lib.Name, Server: entry.setting.Name, Type: entry.setting.Type,
				Collection: strings.ToLower(lib.Category), Locations: append([]string(nil), lib.DirList...), ItemID: lib.GUID,
			})
		}
		return out, nil
	case entry.ugreen != nil:
		libs, err := entry.ugreen.ListLibraries(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]httpapi.MediaServerLibrary, 0, len(libs))
		for _, lib := range libs {
			out = append(out, httpapi.MediaServerLibrary{
				Name: lib.Name, Server: entry.setting.Name, Type: entry.setting.Type, ItemID: lib.ID,
			})
		}
		return out, nil
	case entry.zspace != nil:
		libs, err := entry.zspace.ListLibraries(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]httpapi.MediaServerLibrary, 0, len(libs))
		for _, lib := range libs {
			out = append(out, httpapi.MediaServerLibrary{
				Name: lib.Name, Server: entry.setting.Name, Type: entry.setting.Type,
				Collection: lib.CollectionType, Locations: append([]string(nil), lib.Paths...), ItemID: lib.ID,
			})
		}
		return out, nil
	default:
		return nil, nil
	}
}

type mediaIndexTrimeServer struct{ client *trimemedia.Client }

func (s mediaIndexTrimeServer) RefreshAll(ctx context.Context) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshAll(ctx); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexTrimeServer) RefreshPaths(ctx context.Context, paths []string) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshPaths(ctx, paths); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexTrimeServer) FindItems(ctx context.Context, query mediaindex.Query) ([]mediaindex.Item, error) {
	if s.client == nil {
		return nil, mediaindex.ErrServerUnavailable
	}
	term := strings.TrimSpace(query.Path)
	if term == "" {
		return nil, nil
	}
	items, err := s.client.SearchItems(ctx, term)
	if err != nil {
		return nil, &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	out := make([]mediaindex.Item, 0, len(items))
	for _, it := range items {
		pids := map[string]string{}
		if tid := it.TMDBID(); tid > 0 {
			pids["Tmdb"] = strconv.FormatInt(tid, 10)
		}
		out = append(out, mediaindex.Item{ID: it.GUID, Type: it.Type, ProviderIDs: pids})
	}
	return out, nil
}

type mediaIndexUgreenServer struct{ client *ugreen.Client }

func (s mediaIndexUgreenServer) RefreshAll(ctx context.Context) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshAll(ctx); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexUgreenServer) RefreshPaths(ctx context.Context, paths []string) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshPaths(ctx, paths); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexUgreenServer) FindItems(ctx context.Context, query mediaindex.Query) ([]mediaindex.Item, error) {
	if s.client == nil {
		return nil, mediaindex.ErrServerUnavailable
	}
	items, err := s.client.Search(ctx, query.Path)
	if err != nil {
		return nil, &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	out := make([]mediaindex.Item, 0, len(items))
	for _, it := range items {
		pids := map[string]string{}
		if it.TMDBID > 0 {
			pids["Tmdb"] = strconv.FormatInt(it.TMDBID, 10)
		}
		out = append(out, mediaindex.Item{ID: it.ID, Type: it.MediaType, Path: it.Path, ProviderIDs: pids})
	}
	return out, nil
}

type mediaIndexZSpaceServer struct{ client *zspace.Client }

func (s mediaIndexZSpaceServer) RefreshAll(ctx context.Context) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshAll(ctx); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexZSpaceServer) RefreshPaths(ctx context.Context, paths []string) error {
	if s.client == nil {
		return mediaindex.ErrServerUnavailable
	}
	if err := s.client.RefreshPaths(ctx, paths); err != nil {
		return &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	return nil
}

func (s mediaIndexZSpaceServer) FindItems(ctx context.Context, query mediaindex.Query) ([]mediaindex.Item, error) {
	if s.client == nil {
		return nil, mediaindex.ErrServerUnavailable
	}
	resp, err := s.client.SearchItems(ctx, "Movie,Series,Episode", query.Path, 10)
	if err != nil {
		return nil, &mediaindex.ServerError{Cause: err, Retryable: true}
	}
	out := make([]mediaindex.Item, 0, len(resp.Items))
	for _, it := range resp.Items {
		out = append(out, mediaindex.Item{
			ID: it.ID, Type: it.Type, Path: it.Path, ProviderIDs: cloneStringMap(it.ProviderIDs),
		})
	}
	return out, nil
}

func domesticLibrarySelected(selected []string, id, name string) bool {
	if len(selected) == 0 {
		return true
	}
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	for _, want := range selected {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		if strings.EqualFold(want, id) || strings.EqualFold(want, name) {
			return true
		}
	}
	return false
}

func syncDomesticServerItems(
	ctx context.Context,
	store mediaserver.ItemStore,
	entry *mediaServerEntry,
	syncTime string,
) error {
	serverName := strings.TrimSpace(entry.setting.Name)
	const pageSize = 200
	switch {
	case entry.trime != nil:
		libs, err := entry.trime.ListLibraries(ctx)
		if err != nil {
			return err
		}
		syncedLibs := 0
		for _, lib := range libs {
			if !domesticLibrarySelected(entry.setting.SyncLibraries, lib.GUID, lib.Name) {
				continue
			}
			syncedLibs++
			for page := 1; ; page++ {
				items, total, err := entry.trime.ListItems(ctx, lib.GUID, page, pageSize)
				if err != nil {
					return err
				}
				for _, it := range items {
					mtype := mediaserver.ItemTypeMovie
					if strings.EqualFold(it.Type, "TV") {
						mtype = mediaserver.ItemTypeTV
					}
					if err := store.UpsertMediaServerItem(ctx, mediaserver.Item{
						Server:        serverName,
						Library:       lib.GUID,
						ItemID:        it.GUID,
						ItemType:      mtype,
						Title:         it.Title,
						OriginalTitle: it.OriginalTitle,
						Year:          it.Year(),
						TMDBID:        it.TMDBID(),
						IMDBID:        it.IMDBID,
						LstModDate:    syncTime,
					}); err != nil {
						return err
					}
				}
				if len(items) < pageSize || (total > 0 && page*pageSize >= total) {
					break
				}
			}
		}
		if syncedLibs == 0 {
			return nil
		}
		_, err = store.DeleteStaleMediaServerItems(ctx, serverName, syncTime)
		return err
	case entry.zspace != nil:
		libs, err := entry.zspace.ListLibraries(ctx)
		if err != nil {
			return err
		}
		syncedLibs := 0
		for _, lib := range libs {
			if !domesticLibrarySelected(entry.setting.SyncLibraries, lib.ID, lib.Name) {
				continue
			}
			syncedLibs++
			for startIndex := 0; ; startIndex += pageSize {
				resp, err := entry.zspace.ListLibraryItems(ctx, lib.ID, startIndex, pageSize)
				if err != nil {
					return err
				}
				for _, it := range resp.Items {
					mtype, matched := mediaServerItemType(it.Type)
					if !matched {
						continue
					}
					tmdbID, _ := mediaServerTMDBID(it.ProviderIDs)
					if err := store.UpsertMediaServerItem(ctx, mediaserver.Item{
						Server:        serverName,
						Library:       lib.ID,
						ItemID:        it.ID,
						ItemType:      mtype,
						Title:         it.Name,
						OriginalTitle: it.OriginalTitle,
						Year:          mediaServerProductionYear(it.ProductionYear),
						TMDBID:        tmdbID,
						IMDBID:        embyProviderID(it.ProviderIDs, "imdb"),
						TVDBID:        embyProviderID(it.ProviderIDs, "tvdb"),
						Path:          it.Path,
						LstModDate:    syncTime,
					}); err != nil {
						return err
					}
				}
				if len(resp.Items) < pageSize || (resp.TotalRecordCount > 0 && startIndex+len(resp.Items) >= resp.TotalRecordCount) {
					break
				}
			}
		}
		if syncedLibs == 0 {
			return nil
		}
		_, err = store.DeleteStaleMediaServerItems(ctx, serverName, syncTime)
		return err
	case entry.ugreen != nil:
		// 绿联通过验证媒体库可达保证缓存不误删。
		if _, err := entry.ugreen.ListLibraries(ctx); err != nil {
			return err
		}
		return nil
	default:
		return nil
	}
}

func findDomesticExistingMovie(ctx context.Context, entry *mediaServerEntry, title, year, tmdbID string) (bool, error) {
	switch {
	case entry.trime != nil:
		items, err := entry.trime.SearchItems(ctx, title)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if !strings.EqualFold(it.Type, "Movie") {
				continue
			}
			if tmdbID != "" && strconv.FormatInt(it.TMDBID(), 10) == tmdbID {
				return true, nil
			}
			if it.Title == title && (year == "" || it.Year() == year) {
				return true, nil
			}
		}
		return false, nil
	case entry.ugreen != nil:
		items, err := entry.ugreen.Search(ctx, title)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if tmdbID != "" && strconv.FormatInt(it.TMDBID, 10) == tmdbID {
				return true, nil
			}
			if it.Title == title && (year == "" || it.Year == year) {
				return true, nil
			}
		}
		return false, nil
	case entry.zspace != nil:
		resp, err := entry.zspace.SearchItems(ctx, "Movie", title, 10)
		if err != nil {
			return false, err
		}
		for _, it := range resp.Items {
			if it.Name != title || (year != "" && mediaServerProductionYear(it.ProductionYear) != year) {
				continue
			}
			if tmdbID != "" {
				if pid, ok := embyTMDBProviderID(it.ProviderIDs); !ok || pid != tmdbID {
					continue
				}
			}
			return true, nil
		}
		return false, nil
	default:
		return false, nil
	}
}

func findDomesticExistingEpisodes(ctx context.Context, entry *mediaServerEntry, title, year, tmdbID string) ([]subscription.Episode, error) {
	switch {
	case entry.trime != nil:
		items, err := entry.trime.SearchItems(ctx, title)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if !strings.EqualFold(it.Type, "TV") {
				continue
			}
			if tmdbID != "" && strconv.FormatInt(it.TMDBID(), 10) != tmdbID {
				continue
			}
			seasons, err := entry.trime.ListSeasons(ctx, it.GUID)
			if err != nil {
				return nil, err
			}
			var eps []subscription.Episode
			for _, s := range seasons {
				epItems, err := entry.trime.ListEpisodes(ctx, s.GUID)
				if err != nil {
					continue
				}
				for _, ep := range epItems {
					if ep.SeasonNumber >= 0 && ep.EpisodeNumber >= 1 {
						eps = append(eps, subscription.Episode{Season: ep.SeasonNumber, Episode: ep.EpisodeNumber})
					}
				}
			}
			if len(eps) > 0 {
				return eps, nil
			}
		}
		return nil, nil
	case entry.zspace != nil:
		resp, err := entry.zspace.SearchItems(ctx, "Series", title, 10)
		if err != nil {
			return nil, err
		}
		for _, it := range resp.Items {
			if it.Name != title || (year != "" && mediaServerProductionYear(it.ProductionYear) != year) {
				continue
			}
			epResp, err := entry.zspace.ListEpisodes(ctx, it.ID)
			if err != nil {
				return nil, err
			}
			var eps []subscription.Episode
			for _, ep := range epResp.Items {
				if ep.ParentIndexNumber != nil && ep.IndexNumber != nil && *ep.ParentIndexNumber >= 0 && *ep.IndexNumber >= 1 {
					eps = append(eps, subscription.Episode{Season: *ep.ParentIndexNumber, Episode: *ep.IndexNumber})
				}
			}
			if len(eps) > 0 {
				return eps, nil
			}
		}
		return nil, nil
	default:
		return nil, nil
	}
}
