package downloadconfig

import "strings"

// Directory is the stable server-side projection of one V2 Directories item.
type Directory struct {
	Name                   *string `json:"name"`
	Storage                *string `json:"storage"`
	DownloadPath           *string `json:"download_path"`
	Priority               *int    `json:"priority"`
	MediaType              *string `json:"media_type"`
	MediaCategory          *string `json:"media_category"`
	DownloadTypeFolder     *bool   `json:"download_type_folder"`
	DownloadCategoryFolder *bool   `json:"download_category_folder"`
	MonitorType            *string `json:"monitor_type"`
	MonitorMode            *string `json:"monitor_mode"`
	TransferType           *string `json:"transfer_type"`
	OverwriteMode          *string `json:"overwrite_mode"`
	LibraryPath            *string `json:"library_path"`
	LibraryStorage         *string `json:"library_storage"`
	Renaming               *bool   `json:"renaming"`
	Scraping               *bool   `json:"scraping"`
	Notify                 *bool   `json:"notify"`
	LibraryTypeFolder      *bool   `json:"library_type_folder"`
	LibraryCategoryFolder  *bool   `json:"library_category_folder"`
}

// LocalDownloadPath returns an exact local download root, if configured.
func (d Directory) LocalDownloadPath() (string, bool) {
	return localPath(d.Storage, d.DownloadPath)
}

// LocalLibraryPath returns the configured local media-library root. An empty
// storage type retains V2's local-storage default.
func (d Directory) LocalLibraryPath() (string, bool) {
	return localPath(d.LibraryStorage, d.LibraryPath)
}

// AllowedLocalSavePath accepts only an exact configured root. An empty path
// keeps the downloader's own default location.
func AllowedLocalSavePath(directories []Directory, requested string) (string, bool) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", true
	}
	for _, directory := range directories {
		path, ok := directory.LocalDownloadPath()
		if ok && requested == path {
			return path, true
		}
	}
	return "", false
}

// SelectDownloadDir 按配置优先级升序（同优先级保留配置顺序）选择首个匹配媒体类型/分类
// 且配置了 download_path 的下载目录（对齐 V3 dc9eab695：类型或分类精确度不得盖过配置优先级）。
func SelectDownloadDir(directories []Directory, mediaType, mediaCategory string) (Directory, bool) {
	return selectDownloadDir(directories, mediaType, mediaCategory, false)
}

// SelectLocalDownloadDir 按配置优先级升序（同优先级保留配置顺序）选择首个匹配媒体类型/分类
// 且配置了本地 download_path 的下载目录；若更高优先级匹配项为网盘目录，会自动回退到下一个匹配的本地目录。
func SelectLocalDownloadDir(directories []Directory, mediaType, mediaCategory string) (Directory, string, bool) {
	dir, ok := selectDownloadDir(directories, mediaType, mediaCategory, true)
	if !ok {
		return Directory{}, "", false
	}
	localPath, ok := dir.LocalDownloadPath()
	if !ok {
		return Directory{}, "", false
	}
	return dir, localPath, true
}

func selectDownloadDir(directories []Directory, mediaType, mediaCategory string, requireLocal bool) (Directory, bool) {
	if len(directories) == 0 {
		return Directory{}, false
	}
	type indexedDir struct {
		idx      int
		priority int
		dir      Directory
	}
	candidates := make([]indexedDir, 0, len(directories))
	for i, dir := range directories {
		if requireLocal {
			if _, ok := dir.LocalDownloadPath(); !ok {
				continue
			}
		} else if dir.DownloadPath == nil || strings.TrimSpace(*dir.DownloadPath) == "" {
			continue
		}
		prio := 0
		if dir.Priority != nil {
			prio = *dir.Priority
		}
		candidates = append(candidates, indexedDir{idx: i, priority: prio, dir: dir})
	}
	for i := 1; i < len(candidates); i++ {
		cur := candidates[i]
		j := i - 1
		for j >= 0 && (candidates[j].priority > cur.priority ||
			(candidates[j].priority == cur.priority && candidates[j].idx > cur.idx)) {
			candidates[j+1] = candidates[j]
			j--
		}
		candidates[j+1] = cur
	}
	wantType := normalizeDirectoryMediaType(mediaType)
	wantCat := strings.TrimSpace(mediaCategory)
	for _, item := range candidates {
		if !directoryMatchesMedia(item.dir, wantType, wantCat) {
			continue
		}
		return item.dir, true
	}
	return Directory{}, false
}

func directoryMatchesMedia(dir Directory, wantType, wantCategory string) bool {
	if dir.MediaType != nil {
		dirType := normalizeDirectoryMediaType(*dir.MediaType)
		if dirType != "" && dirType != wantType {
			return false
		}
	}
	if dir.MediaCategory != nil {
		dirCat := strings.TrimSpace(*dir.MediaCategory)
		if dirCat != "" && !strings.EqualFold(dirCat, wantCategory) {
			return false
		}
	}
	return true
}

func normalizeDirectoryMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "全部", "all":
		return ""
	case "movie", "movies", "电影":
		return "movie"
	case "tv", "series", "show", "电视剧":
		return "tv"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func localPath(storageValue, pathValue *string) (string, bool) {
	storage := ""
	if storageValue != nil {
		storage = strings.TrimSpace(*storageValue)
	}
	if storage != "" && !strings.EqualFold(storage, "local") {
		return "", false
	}
	if pathValue == nil {
		return "", false
	}
	path := strings.TrimSpace(*pathValue)
	return path, path != ""
}
