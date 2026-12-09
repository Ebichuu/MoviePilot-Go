package database

import (
	"context"
	"path/filepath"
	"strings"
)

// SubscriptionDownloadFile 是某条订阅对应的下载文件。
type SubscriptionDownloadFile struct {
	Path        string
	SizeBytes   int64
	Selected    bool
	TorrentHash string
	IntentState string
	Downloader  string
	SiteName    string
}

// SubscriptionLibraryFile 是某条订阅对应的已入库媒体库文件。
type SubscriptionLibraryFile struct {
	FilePath   string
	Storage    string
	Server     string
	ItemID     string
	ServerType string
}

var subscriptionVideoExts = map[string]struct{}{
	".mkv": {}, ".mp4": {}, ".avi": {}, ".ts": {}, ".m2ts": {},
	".mov": {}, ".wmv": {}, ".flv": {}, ".iso": {}, ".rmvb": {}, ".webm": {},
}

func isSubscriptionVideoPath(p string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))))
	_, ok := subscriptionVideoExts[ext]
	return ok
}

// ListSubscriptionDownloadFiles 按订阅列出已登记的下载文件（来自 download_files 与 download_intents）。
func (s *Store) ListSubscriptionDownloadFiles(ctx context.Context, subscriptionID int64) ([]SubscriptionDownloadFile, error) {
	files := []SubscriptionDownloadFile{}
	if s == nil || s.db == nil || s.db.Pool == nil || subscriptionID <= 0 {
		return files, nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT f.path, COALESCE(f.size_bytes, 0), f.selected,
		       COALESCE(i.torrent_hash, ''), i.state,
		       COALESCE(i.downloader, ''), COALESCE(st.name, '')
		FROM download_files f
		JOIN download_intents i ON i.id = f.intent_id
		LEFT JOIN download_intent_plans p ON p.intent_id = i.id
		LEFT JOIN sites st ON st.id = p.site_id
		WHERE i.subscription_id = $1
		ORDER BY f.id DESC`, subscriptionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file SubscriptionDownloadFile
		if scanErr := rows.Scan(
			&file.Path, &file.SizeBytes, &file.Selected,
			&file.TorrentHash, &file.IntentState, &file.Downloader, &file.SiteName,
		); scanErr != nil {
			return nil, scanErr
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

// ListSubscriptionResolvedFiles 综合 download_files、organization_files/organization_batches 及 media_server_items，
// 返回某条订阅已关联的下载源文件与已入库目标文件。
func (s *Store) ListSubscriptionResolvedFiles(
	ctx context.Context,
	subscriptionID int64,
	mediaSource, mediaID, title string,
) ([]SubscriptionDownloadFile, []SubscriptionLibraryFile, error) {
	downloads, err := s.ListSubscriptionDownloadFiles(ctx, subscriptionID)
	if err != nil {
		return nil, nil, err
	}
	libraries := []SubscriptionLibraryFile{}
	if s == nil || s.db == nil || s.db.Pool == nil || subscriptionID <= 0 {
		return downloads, libraries, nil
	}

	seenDownload := make(map[string]struct{}, len(downloads))
	for _, d := range downloads {
		if key := strings.TrimSpace(d.Path); key != "" {
			seenDownload[key] = struct{}{}
		}
	}
	seenLibrary := make(map[string]struct{})

	mediaSource = strings.TrimSpace(mediaSource)
	mediaID = strings.TrimSpace(mediaID)
	title = strings.TrimSpace(title)

	orgRows, orgErr := s.db.Pool.Query(ctx, `
		SELECT COALESCE(of.source_path, ''),
		       COALESCE(of.target_path, ''),
		       COALESCE(of.expected_size, 0),
		       COALESCE(of.state, ''),
		       COALESCE(di.torrent_hash, ''),
		       COALESCE(di.state, ''),
		       COALESCE(di.downloader, ''),
		       COALESCE(st.name, ''),
		       COALESCE(msi.server, ''),
		       COALESCE(msi.item_id, '')
		FROM organization_files of
		JOIN organization_batches ob ON ob.id = of.batch_id
		LEFT JOIN download_intents di ON di.id = ob.intent_id
		LEFT JOIN download_intent_plans dip ON dip.intent_id = di.id
		LEFT JOIN sites st ON st.id = dip.site_id
		LEFT JOIN organization_success_snapshots oss ON oss.batch_id = ob.id
		LEFT JOIN media_server_items msi ON msi.path = of.target_path
		WHERE di.subscription_id = $1
		   OR ($2 <> '' AND $3 <> '' AND LOWER(COALESCE(oss.media_source, '')) = LOWER($2) AND COALESCE(oss.media_id, '') = $3)
		ORDER BY of.id DESC`, subscriptionID, mediaSource, mediaID)
	if orgErr == nil {
		defer orgRows.Close()
		for orgRows.Next() {
			var srcPath, dstPath, fileState, hash, intentState, downloader, siteName, srvName, itemID string
			var sizeBytes int64
			if scanErr := orgRows.Scan(
				&srcPath, &dstPath, &sizeBytes, &fileState,
				&hash, &intentState, &downloader, &siteName, &srvName, &itemID,
			); scanErr != nil {
				continue
			}
			srcPath = strings.TrimSpace(srcPath)
			dstPath = strings.TrimSpace(dstPath)
			if srcPath != "" && isSubscriptionVideoPath(srcPath) {
				if _, dup := seenDownload[srcPath]; !dup {
					seenDownload[srcPath] = struct{}{}
					st := intentState
					if st == "" {
						st = fileState
					}
					downloads = append(downloads, SubscriptionDownloadFile{
						Path:        srcPath,
						SizeBytes:   sizeBytes,
						Selected:    true,
						TorrentHash: hash,
						IntentState: st,
						Downloader:  downloader,
						SiteName:    siteName,
					})
				}
			}
			if dstPath != "" && fileState == "completed" && isSubscriptionVideoPath(dstPath) {
				if _, dup := seenLibrary[dstPath]; !dup {
					seenLibrary[dstPath] = struct{}{}
					srvType := ""
					if srvName != "" {
						srvType = "emby"
					}
					libraries = append(libraries, SubscriptionLibraryFile{
						FilePath:   dstPath,
						Storage:    "local",
						Server:     srvName,
						ItemID:     itemID,
						ServerType: srvType,
					})
				}
			}
		}
	}

	if mediaID != "" || title != "" {
		msiRows, msiErr := s.db.Pool.Query(ctx, `
			SELECT COALESCE(path, ''), COALESCE(server, ''), COALESCE(item_id, '')
			FROM media_server_items
			WHERE path <> ''
			  AND (($1 <> '' AND tmdbid = $1) OR ($2 <> '' AND position($2 in path) > 0))
			ORDER BY id DESC`, mediaID, title)
		if msiErr == nil {
			defer msiRows.Close()
			for msiRows.Next() {
				var p, srv, iid string
				if scanErr := msiRows.Scan(&p, &srv, &iid); scanErr != nil {
					continue
				}
				p = strings.TrimSpace(p)
				if p == "" || !isSubscriptionVideoPath(p) {
					continue
				}
				if _, dup := seenLibrary[p]; dup {
					continue
				}
				seenLibrary[p] = struct{}{}
				srvType := ""
				if srv != "" {
					srvType = "emby"
				}
				libraries = append(libraries, SubscriptionLibraryFile{
					FilePath:   p,
					Storage:    "local",
					Server:     srv,
					ItemID:     iid,
					ServerType: srvType,
				})
			}
		}
	}

	return downloads, libraries, nil
}

// CountMediaServerLibraryItems 统计媒体服务器指定媒体库下已同步的媒体条目数量。
func (s *Store) CountMediaServerLibraryItems(
	ctx context.Context,
	serverName, libID, itemID string,
	locations []string,
) (int, bool) {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return 0, false
	}
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return 0, false
	}
	prefixes := make([]string, 0, len(locations))
	seen := map[string]struct{}{}
	for _, loc := range locations {
		cleaned := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(loc), "\\", "/"), "/")
		if cleaned == "" {
			continue
		}
		prefix := cleaned + "/%"
		if _, ok := seen[prefix]; !ok {
			seen[prefix] = struct{}{}
			prefixes = append(prefixes, prefix)
		}
	}
	var count int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM media_server_items
		WHERE LOWER(server) = LOWER($1)
		  AND (
		      ($2 <> '' AND library = $2)
		   OR ($3 <> '' AND library = $3)
		   OR (cardinality($4::text[]) > 0 AND path LIKE ANY($4::text[]))
		  )`,
		serverName, strings.TrimSpace(libID), strings.TrimSpace(itemID), prefixes,
	).Scan(&count)
	if err != nil {
		return 0, false
	}
	return count, true
}

// MediaServerPosterFallback 在媒体服务器条目自身尚未生成缩略图（404/500）时，
// 从已入库快照或订阅海报中查找对应的 TMDB/海报地址。
func (s *Store) MediaServerPosterFallback(ctx context.Context, itemID string) string {
	if s == nil || s.db == nil || s.db.Pool == nil {
		return ""
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return ""
	}
	var poster string
	_ = s.db.Pool.QueryRow(ctx, `
		SELECT COALESCE(oss.poster_url, '')
		FROM media_server_items msi
		JOIN organization_files of ON of.target_path = msi.path
		JOIN organization_success_snapshots oss ON oss.batch_id = of.batch_id
		WHERE msi.item_id = $1 AND COALESCE(oss.poster_url, '') <> ''
		ORDER BY oss.created_at DESC
		LIMIT 1`, itemID).Scan(&poster)
	if strings.TrimSpace(poster) != "" {
		return strings.TrimSpace(poster)
	}
	_ = s.db.Pool.QueryRow(ctx, `
		SELECT COALESCE(sub.config->>'poster', '')
		FROM media_server_items msi
		JOIN subscriptions sub ON (msi.tmdbid <> '' AND sub.media_id = msi.tmdbid)
		   OR (sub.title <> '' AND position(sub.title in msi.path) > 0)
		WHERE msi.item_id = $1 AND COALESCE(sub.config->>'poster', '') <> ''
		ORDER BY sub.updated_at DESC
		LIMIT 1`, itemID).Scan(&poster)
	return strings.TrimSpace(poster)
}
