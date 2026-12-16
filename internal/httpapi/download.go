package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadconfig"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/downloadflow"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	sitesvc "github.com/moviepilot-go/moviepilot-go/internal/site"
)

const (
	directoriesSettingKey           = "Directories"
	defaultDownloadRequestBodyLimit = int64(1 << 20)
)

// DownloadSubmission 是下载 HTTP 边界消费的原子提交契约。
type DownloadSubmission interface {
	Submit(
		ctx context.Context,
		username string,
		intent downloader.Intent,
		plan database.DownloadIntentPlan,
		successInput organization.SuccessInput,
	) (uuid.UUID, error)
}

// DownloadRequestStore 是下载请求解析所需的最小服务端设置契约。
type DownloadRequestStore interface {
	LoadDownloaders(context.Context) ([]downloadconfig.Downloader, bool, error)
	GetSetting(context.Context, string, any) (bool, error)
}

// NamedDownloadTask 是下载器运行时向 HTTP 边界提供的带实例名任务快照。
type NamedDownloadTask struct {
	Downloader string
	Task       downloader.Task
}

// DownloadTaskSource 是 HTTP 下载列表消费的有界只读查询契约。
type DownloadTaskSource interface {
	ListDownloading(context.Context, string) ([]NamedDownloadTask, error)
}

// DownloadHistorySource 是下载历史消费的只读契约：仅下载器支持时才会被使用。
type DownloadHistorySource interface {
	ListDownloadHistory(context.Context, string) ([]NamedDownloadTask, error)
}

// DownloadIntentOwnerStore 批量解析确定性任务标签的持久化 owner。
type DownloadIntentOwnerStore interface {
	ListDownloadIntentOwners(context.Context, []string) (map[string]database.DownloadIntentOwner, error)
}

type dtFlexString string

func (s *dtFlexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = ""
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		*s = dtFlexString(str)
		return nil
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&num); err == nil {
		*s = dtFlexString(num.String())
		return nil
	}
	var flag bool
	if err := json.Unmarshal(data, &flag); err == nil {
		if flag {
			*s = "true"
		} else {
			*s = "false"
		}
		return nil
	}
	return errors.New("invalid string value")
}

type dtFlexInt int

func (n *dtFlexInt) UnmarshalJSON(data []byte) error {
	v, ok, err := parseDTFlexInt64(data)
	if err != nil {
		return err
	}
	if !ok {
		*n = 0
		return nil
	}
	*n = dtFlexInt(v)
	return nil
}

type dtFlexInt64 int64

func (n *dtFlexInt64) UnmarshalJSON(data []byte) error {
	v, ok, err := parseDTFlexInt64(data)
	if err != nil {
		return err
	}
	if !ok {
		*n = 0
		return nil
	}
	*n = dtFlexInt64(v)
	return nil
}

type dtFlexOptInt struct {
	Val *int
}

func (n *dtFlexOptInt) UnmarshalJSON(data []byte) error {
	v, ok, err := parseDTFlexInt64(data)
	if err != nil {
		return err
	}
	if !ok {
		n.Val = nil
		return nil
	}
	iv := int(v)
	n.Val = &iv
	return nil
}

type dtFlexFloat64 float64

func (n *dtFlexFloat64) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*n = 0
		return nil
	}
	var fv float64
	if err := json.Unmarshal(data, &fv); err == nil {
		*n = dtFlexFloat64(fv)
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			*n = 0
			return nil
		}
		parsed, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return err
		}
		*n = dtFlexFloat64(parsed)
		return nil
	}
	return errors.New("invalid float value")
}

type dtFlexBool bool

func (b *dtFlexBool) UnmarshalJSON(data []byte) error {
	v, ok, err := parseDTFlexBool(data)
	if err != nil {
		return err
	}
	if !ok {
		*b = false
		return nil
	}
	*b = dtFlexBool(v)
	return nil
}

type dtFlexOptBool struct {
	Val *bool
}

func (b *dtFlexOptBool) UnmarshalJSON(data []byte) error {
	v, ok, err := parseDTFlexBool(data)
	if err != nil {
		return err
	}
	if !ok {
		b.Val = nil
		return nil
	}
	b.Val = &v
	return nil
}

func parseDTFlexInt64(data []byte) (int64, bool, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return 0, false, nil
	}
	var iv int64
	if err := json.Unmarshal(data, &iv); err == nil {
		return iv, true, nil
	}
	var fv float64
	if err := json.Unmarshal(data, &fv); err == nil {
		return int64(fv), true, nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			return 0, false, nil
		}
		if strings.HasPrefix(strings.ToUpper(str), "S") && len(str) > 1 {
			if sv, sErr := strconv.ParseInt(strings.TrimSpace(str[1:]), 10, 64); sErr == nil {
				return sv, true, nil
			}
		}
		if iv, err := strconv.ParseInt(str, 10, 64); err == nil {
			return iv, true, nil
		}
		if fv, err := strconv.ParseFloat(str, 64); err == nil {
			return int64(fv), true, nil
		}
		return 0, false, errors.New("invalid int string")
	}
	return 0, false, errors.New("invalid int value")
}

func parseDTFlexBool(data []byte) (bool, bool, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return false, false, nil
	}
	var flag bool
	if err := json.Unmarshal(data, &flag); err == nil {
		return flag, true, nil
	}
	var iv int64
	if err := json.Unmarshal(data, &iv); err == nil {
		return iv != 0, true, nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			return false, false, nil
		}
		parsed, err := strconv.ParseBool(str)
		if err != nil {
			return false, false, err
		}
		return parsed, true, nil
	}
	return false, false, errors.New("invalid bool value")
}

type downloadRequest struct {
	TorrentIn   *downloadTorrentInput `json:"torrent_in"`
	MediaIn     downloadMediaInput    `json:"media_in,omitempty"`
	Downloader  string                `json:"downloader"`
	SavePath    string                `json:"save_path"`
	MediaSource dtFlexString          `json:"media_source"`
	MediaID     dtFlexString          `json:"media_id"`
	TMDBID      dtFlexInt64           `json:"tmdbid"`
}

// downloadTorrentInput 故意不声明 Cookie、UA、代理及连接字段。
// json.Decoder 会忽略这些浏览器字段，下载凭据只从服务端设置恢复。
type downloadTorrentInput struct {
	Site           int    `json:"site"`
	SiteDownloader string `json:"site_downloader"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Enclosure      string `json:"enclosure"`
}

// downloadMediaInput 只接收 V2 下载入口构建整理成功通知所需的媒体字段。
// MediaInfo 的其余字段和浏览器附带的未知字段由 encoding/json 兼容性忽略。
type downloadMediaInput struct {
	Source        string  `json:"source"`
	MediaIDPrefix string  `json:"mediaid_prefix"`
	MediaID       string  `json:"media_id"`
	MediaType     string  `json:"type"`
	Title         string  `json:"title"`
	Year          string  `json:"year"`
	TitleYear     string  `json:"title_year"`
	Season        *int    `json:"season"`
	TMDBID        int64   `json:"tmdb_id"`
	TMDBIDAlt     int64   `json:"tmdbid"`
	DoubanID      string  `json:"douban_id"`
	BangumiID     int64   `json:"bangumi_id"`
	AniListID     int64   `json:"anilist_id"`
	PosterPath    string  `json:"poster_path"`
	BackdropPath  string  `json:"backdrop_path"`
	VoteAverage   float64 `json:"vote_average"`
	Category      string  `json:"category"`
}

type downloadDirectorySetting = downloadconfig.Directory

type downloadDirectoryView struct {
	Name          *string `json:"name"`
	Storage       string  `json:"storage"`
	DownloadPath  string  `json:"download_path"`
	SavePath      string  `json:"save_path"`
	Priority      int     `json:"priority"`
	MediaType     *string `json:"media_type"`
	MediaCategory *string `json:"media_category"`
}

type downloadTorrentView struct {
	Downloader       string         `json:"downloader"`
	Hash             string         `json:"hash"`
	Title            string         `json:"title"`
	SiteName         string         `json:"site_name"`
	Name             string         `json:"name"`
	Year             string         `json:"year"`
	SeasonEpisode    string         `json:"season_episode"`
	Path             string         `json:"path"`
	Size             int64          `json:"size"`
	Progress         float64        `json:"progress"`
	State            string         `json:"state"`
	UpSpeed          string         `json:"upspeed"`
	DownSpeed        string         `json:"dlspeed"`
	Tags             string         `json:"tags"`
	SavePath         string         `json:"save_path"`
	ContentPath      string         `json:"content_path"`
	Category         string         `json:"category"`
	DownloadLimit    float64        `json:"download_limit"`
	UploadLimit      float64        `json:"upload_limit"`
	RatioLimit       float64        `json:"ratio_limit"`
	SeedingTimeLimit int64          `json:"seeding_time_limit"`
	Trackers         []string       `json:"trackers"`
	Media            map[string]any `json:"media"`
	UserID           string         `json:"userid"`
	Username         string         `json:"username"`
	LeftTime         string         `json:"left_time"`
	Bucket           string         `json:"bucket,omitempty"`
	ErrorMessage     string         `json:"error_message,omitempty"`
	ShareRatio       float64        `json:"share_ratio,omitempty"`
	SeedingTime      int64          `json:"seeding_time,omitempty"`
	OrganizeStatus   string         `json:"organize_status,omitempty"`
	SourceKind       string         `json:"source_kind,omitempty"`
}

func (d Dependencies) listDownloads(w http.ResponseWriter, r *http.Request) {
	if _, ok := claimsFromContext(r.Context()); !ok {
		writeError(w, http.StatusForbidden, "用户身份无效")
		return
	}
	if d.DownloadTasks == nil {
		writeError(w, http.StatusInternalServerError, "下载任务查询暂不可用")
		return
	}

	tasks, err := d.DownloadTasks.ListDownloading(r.Context(), strings.TrimSpace(r.URL.Query().Get("name")))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询下载任务失败")
		return
	}
	visible, err := d.filterVisibleDownloadTasks(r, tasks)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询下载任务失败")
		return
	}

	tmdbDomain := d.effectiveTMDBImageDomain(r.Context())
	items := make([]downloadTorrentView, 0, len(visible))
	for _, entry := range visible {
		items = append(items, projectDownloadTorrentWithDomain(entry.task, entry.owner, tmdbDomain))
	}
	writeJSON(w, http.StatusOK, items)
}

type visibleDownloadTask struct {
	task  NamedDownloadTask
	owner database.DownloadIntentOwner
}

func (d Dependencies) filterVisibleDownloadTasks(r *http.Request, tasks []NamedDownloadTask) ([]visibleDownloadTask, error) {
	claims, _ := claimsFromContext(r.Context())
	user, found := d.authorizedUser(r)
	if !found {
		id, _ := strconv.ParseInt(claims.Subject, 10, 64)
		user = auth.User{
			ID:        id,
			Username:  claims.Username,
			SuperUser: claims.SuperUser,
		}
	}
	labels := downloadTaskLabels(tasks)
	ownerStore := d.downloadIntentOwnerStore()
	if len(labels) > 0 && ownerStore == nil {
		return nil, errors.New("下载归属存储不可用")
	}
	owners := map[string]database.DownloadIntentOwner{}
	if len(labels) > 0 {
		var err error
		owners, err = ownerStore.ListDownloadIntentOwners(r.Context(), labels)
		if err != nil {
			return nil, err
		}
	}
	visible := make([]visibleDownloadTask, 0, len(tasks))
	for _, named := range tasks {
		if strings.TrimSpace(named.Task.Label) == "" {
			if !user.SuperUser || !hasV2MoviePilotTag(named.Task.Tags) {
				continue
			}
			visible = append(visible, visibleDownloadTask{task: named})
			continue
		}
		owner, ok := owners[named.Task.Label]
		if !ok || (!user.SuperUser && owner.UserID != user.ID) {
			continue
		}
		visible = append(visible, visibleDownloadTask{task: named, owner: owner})
	}
	return visible, nil
}

func (d Dependencies) downloadIntentOwnerStore() DownloadIntentOwnerStore {
	if d.DownloadOwners != nil {
		return d.DownloadOwners
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

func downloadTaskLabels(tasks []NamedDownloadTask) []string {
	labels := make([]string, 0, len(tasks))
	seen := make(map[string]struct{}, len(tasks))
	for _, named := range tasks {
		label := strings.TrimSpace(named.Task.Label)
		if label == "" {
			continue
		}
		if _, exists := seen[label]; exists {
			continue
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
	}
	return labels
}

func projectDownloadTorrent(named NamedDownloadTask, owner database.DownloadIntentOwner) downloadTorrentView {
	return projectDownloadTorrentWithDomain(named, owner, "")
}

func projectDownloadTorrentWithDomain(named NamedDownloadTask, owner database.DownloadIntentOwner, tmdbDomain string) downloadTorrentView {
	task := named.Task
	parsed := media.Parse(task.Title, media.Options{})
	progress := task.ProgressPercent
	if progress < 0 {
		progress = 0
	} else if progress > 100 {
		progress = 100
	}
	state := strings.TrimSpace(task.State)
	if state == "" {
		state = downloader.TaskStateDownloading
	}
	name := parsed.Name()
	if strings.TrimSpace(name) == "" {
		name = strings.TrimSpace(owner.MediaTitle)
	}
	year := parsed.Year
	if strings.TrimSpace(year) == "" {
		year = strings.TrimSpace(owner.MediaYear)
	}
	imgDomain := strings.TrimSpace(tmdbDomain)
	if imgDomain == "" {
		imgDomain = "image.tmdb.org"
	}
	mediaMap := map[string]any{}
	if strings.TrimSpace(owner.MediaTitle) != "" || strings.TrimSpace(owner.MediaType) != "" || strings.TrimSpace(owner.MediaID) != "" ||
		strings.TrimSpace(owner.Poster) != "" || strings.TrimSpace(owner.Backdrop) != "" {
		if t := strings.TrimSpace(owner.MediaTitle); t != "" {
			mediaMap["title"] = t
		}
		if y := strings.TrimSpace(owner.MediaYear); y != "" {
			mediaMap["year"] = y
		}
		if mt := strings.TrimSpace(owner.MediaType); mt != "" {
			mediaMap["type"] = mt
		}
		if strings.EqualFold(strings.TrimSpace(owner.MediaSource), "themoviedb") {
			if tmdbID, convErr := strconv.Atoi(strings.TrimSpace(owner.MediaID)); convErr == nil && tmdbID > 0 {
				mediaMap["tmdbid"] = tmdbID
			}
		}
		poster := resolveTMDBArtworkURL(owner.Poster, imgDomain)
		backdrop := resolveTMDBArtworkURL(owner.Backdrop, imgDomain)
		if poster != "" {
			mediaMap["poster"] = poster
			mediaMap["poster_path"] = poster
			mediaMap["image"] = poster
		} else if backdrop != "" {
			mediaMap["poster"] = backdrop
			mediaMap["image"] = backdrop
		}
		if backdrop != "" {
			mediaMap["backdrop_path"] = backdrop
		}
		if owner.Season > 0 {
			mediaMap["season"] = fmt.Sprintf("S%02d", owner.Season)
			if ep := strings.TrimSpace(parsed.Episode()); ep != "" {
				mediaMap["episode"] = ep
			}
		}
	}
	return downloadTorrentView{
		Downloader:       strings.TrimSpace(named.Downloader),
		Hash:             task.Hash,
		Title:            task.Title,
		SiteName:         strings.TrimSpace(owner.SiteName),
		Name:             name,
		Year:             year,
		SeasonEpisode:    parsed.Season() + parsed.Episode(),
		Path:             task.ContentPath,
		Size:             task.SizeBytes,
		Progress:         progress,
		State:            state,
		UpSpeed:          formatDownloadSpeed(task.UpSpeedBytes),
		DownSpeed:        formatDownloadSpeed(task.DownSpeedBytes),
		Tags:             publicDownloadTags(task.Tags, task.Label),
		SavePath:         task.SavePath,
		ContentPath:      task.ContentPath,
		Category:         task.Category,
		DownloadLimit:    float64(task.DownloadLimitBytes) / 1024,
		UploadLimit:      float64(task.UploadLimitBytes) / 1024,
		RatioLimit:       task.RatioLimit,
		SeedingTimeLimit: task.SeedingTimeLimit,
		Trackers:         []string{},
		Media:            mediaMap,
		UserID:           strconv.FormatInt(owner.UserID, 10),
		Username:         owner.Username,
		LeftTime:         formatDownloadDuration(task.ETASeconds),
		Bucket:           downloadBucketForState(state, progress),
	}
}

func formatDownloadSpeed(bytes int64) string {
	if bytes < 0 {
		bytes = 0
	}
	if bytes < 1024 {
		return strconv.FormatFloat(float64(bytes), 'f', 1, 64) + "B"
	}
	value := float64(bytes)
	unit := "K"
	for _, candidate := range []string{"K", "M", "G", "T"} {
		unit = candidate
		value /= 1024
		if value < 1024 || candidate == "T" {
			break
		}
	}
	formatted := strconv.FormatFloat(value, 'f', 2, 64)
	formatted = strings.TrimSuffix(formatted, "0")
	return formatted + unit
}

func formatDownloadDuration(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	hours := seconds / 3600
	minutes := seconds % 3600 / 60
	remaining := seconds % 60
	var value strings.Builder
	if hours > 0 {
		value.WriteString(strconv.FormatInt(hours, 10))
		value.WriteString("时")
	}
	if minutes > 0 {
		value.WriteString(strconv.FormatInt(minutes, 10))
		value.WriteString("分")
	}
	value.WriteString(strconv.FormatInt(remaining, 10))
	value.WriteString("秒")
	return value.String()
}

func publicDownloadTags(tags, internalLabel string) string {
	public := make([]string, 0)
	for _, raw := range strings.Split(tags, ",") {
		tag := strings.TrimSpace(raw)
		if tag == "" || tag == internalLabel || isInternalDownloadTag(tag) {
			continue
		}
		public = append(public, tag)
	}
	return strings.Join(public, ",")
}

func isInternalDownloadTag(tag string) bool {
	if len(tag) != len("mp-")+32 || !strings.HasPrefix(tag, "mp-") {
		return false
	}
	for _, character := range tag[len("mp-"):] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func hasV2MoviePilotTag(tags string) bool {
	for _, raw := range strings.Split(tags, ",") {
		if strings.EqualFold(strings.TrimSpace(raw), "MOVIEPILOT") {
			return true
		}
	}
	return false
}

func (d Dependencies) downloadPaths(w http.ResponseWriter, r *http.Request) {
	directories, err := d.loadDownloadDirectories(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取下载目录失败")
		return
	}

	paths := make([]downloadDirectoryView, 0, len(directories))
	for _, directory := range directories {
		path, ok := localDownloadPath(directory)
		if !ok {
			continue
		}
		priority := 0
		if directory.Priority != nil {
			priority = *directory.Priority
		}
		paths = append(paths, downloadDirectoryView{
			Name:          directory.Name,
			Storage:       "local",
			DownloadPath:  path,
			SavePath:      path,
			Priority:      priority,
			MediaType:     directory.MediaType,
			MediaCategory: directory.MediaCategory,
		})
	}
	writeJSON(w, http.StatusOK, paths)
}

func (d Dependencies) submitDownload(w http.ResponseWriter, r *http.Request) {
	request, err := decodeDownloadRequest(r, d.Config.MaxRequestBody)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "下载请求 JSON 无效")
		return
	}

	claims, ok := claimsFromContext(r.Context())
	username := strings.TrimSpace(claims.Username)
	if !ok || username == "" {
		writeDownloadFailure(w, "用户身份无效")
		return
	}

	siteID, locator, err := parseDownloadEnclosure(normalizeSameHostEnclosure(r, request.TorrentIn.Enclosure))
	if err != nil || request.TorrentIn.Site <= 0 || request.TorrentIn.Site != siteID {
		writeDownloadFailure(w, "下载来源无效")
		return
	}
	resolver, err := d.downloadResolver(siteID)
	if err != nil {
		writeDownloadFailure(w, "下载来源无效")
		return
	}

	selectedDownloader, err := d.selectDownloadClient(
		r.Context(),
		request.Downloader,
		request.TorrentIn.SiteDownloader,
	)
	if err != nil {
		if errors.Is(err, errDownloadRequestStoreUnavailable) {
			writeDownloadFailure(w, "下载服务暂不可用")
		} else {
			writeDownloadFailure(w, "没有可用的下载器")
		}
		return
	}

	savePath, err := d.allowedDownloadSavePath(r.Context(), request.SavePath)
	if err != nil {
		if errors.Is(err, errDownloadRequestStoreUnavailable) {
			writeDownloadFailure(w, "下载服务暂不可用")
		} else {
			writeDownloadFailure(w, "保存路径不在允许的下载目录中")
		}
		return
	}
	mediaIn := mergeTopLevelDownloadMedia(r.Context(), d, request)
	if savePath == "" && (strings.TrimSpace(mediaIn.MediaType) != "" || strings.TrimSpace(mediaIn.Category) != "") {
		if dirs, loadErr := d.loadDownloadDirectories(r.Context()); loadErr == nil && len(dirs) > 0 {
			if _, localPath, matched := downloadconfig.SelectLocalDownloadDir(dirs, mediaIn.MediaType, mediaIn.Category); matched {
				savePath = localPath
			}
		}
	}

	resourceID, resourceSecret, err := downloadflow.ProtectResourceLocator(locator)
	if err != nil {
		writeDownloadFailure(w, "下载来源无效")
		return
	}
	resolverKind := strings.ToLower(strings.TrimSpace(resolver.ResolverKind()))
	resolverVersion := resolver.ResolverVersion()
	reference := downloadflow.SourceReference{
		SiteID:          int64(siteID),
		ResolverKind:    resolverKind,
		ResolverVersion: resolverVersion,
		ResourceID:      resourceID,
		DownloaderID:    selectedDownloader.ID,
	}
	candidate, err := reference.Candidate(savePath, false)
	if err != nil {
		writeDownloadFailure(w, "下载请求无效")
		return
	}
	intent, err := downloader.NewIntent(username, candidate)
	if err != nil {
		writeDownloadFailure(w, "下载请求无效")
		return
	}
	plan := database.DownloadIntentPlan{
		IntentID:        intent.ID,
		SiteID:          int64(siteID),
		DownloaderID:    selectedDownloader.ID,
		ResolverKind:    resolverKind,
		ResolverVersion: resolverVersion,
		ResourceID:      resourceID,
		ResourceSecret:  resourceSecret,
		SavePath:        savePath,
		Paused:          false,
	}

	if d.DownloadSubmissions == nil {
		writeDownloadFailure(w, "下载服务暂不可用")
		return
	}
	successInput, err := buildDownloadSuccessInput(intent.ID, username, *request.TorrentIn, mediaIn)
	if err != nil {
		writeDownloadFailure(w, "下载请求无效")
		return
	}
	downloadID, err := d.DownloadSubmissions.Submit(r.Context(), username, intent, plan, successInput)
	if err != nil || downloadID == uuid.Nil {
		writeDownloadFailure(w, "任务添加失败")
		return
	}
	if d.PublishEvent != nil {
		torrentTag := "MOVIEPILOT"
		downloadSub := false
		if d.EnvironmentSettings != nil {
			snap := d.EnvironmentSettings.Snapshot()
			if t, ok := snap["TORRENT_TAG"].(string); ok && strings.TrimSpace(t) != "" {
				torrentTag = strings.TrimSpace(t)
			}
			if b, ok := snap["DOWNLOAD_SUBTITLE"].(bool); ok {
				downloadSub = b
			}
		}
		d.PublishEvent("download.added", username, map[string]any{
			"download_id":       downloadID.String(),
			"title":             request.TorrentIn.Title,
			"downloader":        request.Downloader,
			"save_path":         request.SavePath,
			"torrent_tag":       torrentTag,
			"download_subtitle": downloadSub,
		})
	}
	writeSuccess(w, map[string]any{"download_id": downloadID.String()})
}

func mergeTopLevelDownloadMedia(ctx context.Context, d Dependencies, req downloadRequest) downloadMediaInput {
	out := req.MediaIn
	if out.TMDBID <= 0 && out.TMDBIDAlt > 0 {
		out.TMDBID = out.TMDBIDAlt
	}
	if strings.TrimSpace(out.Source) == "" && strings.TrimSpace(out.MediaIDPrefix) != "" {
		out.Source = out.MediaIDPrefix
	}
	topID := strings.TrimSpace(string(req.MediaID))
	topSrc := strings.TrimSpace(string(req.MediaSource))
	if topID == "" && req.TMDBID > 0 {
		topID = strconv.FormatInt(int64(req.TMDBID), 10)
		if topSrc == "" {
			topSrc = "themoviedb"
		}
	}
	if topID != "" {
		if topSrc == "" {
			topSrc = strings.TrimSpace(out.Source)
			if topSrc == "" {
				topSrc = "themoviedb"
			}
		}
		out.Source = topSrc
		out.MediaID = topID
		if strings.TrimSpace(out.Title) == "" && d.Metadata != nil {
			normSrc := strings.ToLower(topSrc)
			if normSrc == "tmdb" {
				normSrc = "themoviedb"
			}
			if meta, ok := d.lookupManualMetadata(ctx, normSrc, topID, out.MediaType); ok {
				out.Title = meta.Title
				if meta.Year > 0 && strings.TrimSpace(out.Year) == "" {
					out.Year = strconv.Itoa(meta.Year)
				}
				if strings.TrimSpace(out.MediaType) == "" && meta.Type != "" {
					out.MediaType = normalizeV2MediaTypeLabel(meta.Type)
				}
				if strings.TrimSpace(out.PosterPath) == "" && meta.PosterURL != "" {
					out.PosterPath = meta.PosterURL
				}
				if strings.TrimSpace(out.BackdropPath) == "" && meta.BackdropURL != "" {
					out.BackdropPath = meta.BackdropURL
				}
				if out.VoteAverage <= 0 && meta.VoteAverage > 0 {
					out.VoteAverage = meta.VoteAverage
				}
			}
		}
	}
	return out
}

func resolveTMDBArtworkURL(rawURL, imageDomain string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	domain := strings.TrimSpace(imageDomain)
	if domain == "" {
		domain = "image.tmdb.org"
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		if strings.Contains(domain, "://") {
			return strings.TrimRight(domain, "/") + "/t/p/w500" + trimmed
		}
		return "https://" + strings.TrimRight(domain, "/") + "/t/p/w500" + trimmed
	}
	return rewriteTMDBImageHost(trimmed, domain)
}

func buildDownloadSuccessInput(
	intentID uuid.UUID,
	username string,
	torrent downloadTorrentInput,
	mediaInput downloadMediaInput,
) (organization.SuccessInput, error) {
	parsed := media.Parse(strings.TrimSpace(torrent.Title+" "+torrent.Description), media.Options{})
	episodeNumbers, err := parsed.EpisodeList()
	if err != nil {
		return organization.SuccessInput{}, err
	}
	season := parsed.BeginSeason
	if season <= 0 && len(episodeNumbers) > 0 {
		if mediaInput.Season != nil {
			season = *mediaInput.Season
		} else {
			season = 1
		}
	}
	episodes := make([]organization.Episode, 0, len(episodeNumbers))
	for _, episode := range episodeNumbers {
		episodes = append(episodes, organization.Episode{Season: season, Episode: episode})
	}

	source, mediaID := downloadMediaIdentity(mediaInput)
	input := organization.SuccessInput{
		IntentID:   intentID,
		Version:    1,
		Username:   username,
		Manual:     false,
		Background: true,
		Media: organization.MediaContext{
			Source:  source,
			MediaID: mediaID,
			// V2 的 MediaInfo.from_dict 会跳过 title_year 属性，必须由 title 和 year 重算。
			TitleYear:   downloadMediaTitleYear(mediaInput.Title, mediaInput.Year),
			MediaType:   mediaInput.MediaType,
			Category:    mediaInput.Category,
			VoteAverage: mediaInput.VoteAverage,
			PosterURL:   mediaInput.PosterPath,
			BackdropURL: mediaInput.BackdropPath,
		},
		ResourceTerm: strings.Join(nonEmptyStrings(
			parsed.ResourceType,
			parsed.ResourceEffect,
			parsed.Resolution,
		), " "),
		Episodes: episodes,
	}
	return organization.NormalizeSuccessInput(input)
}

func downloadMediaIdentity(input downloadMediaInput) (string, string) {
	source := strings.ToLower(strings.TrimSpace(input.Source))
	if source == "" {
		source = strings.ToLower(strings.TrimSpace(input.MediaIDPrefix))
	}
	if source == "tmdb" {
		source = "themoviedb"
	}
	if mediaID := strings.TrimSpace(input.MediaID); source != "" && mediaID != "" {
		return source, mediaID
	}

	tmdbID := input.TMDBID
	if tmdbID <= 0 {
		tmdbID = input.TMDBIDAlt
	}
	identities := []struct {
		source string
		id     string
	}{
		{source: "themoviedb", id: positiveDownloadMediaID(tmdbID)},
		{source: "douban", id: strings.TrimSpace(input.DoubanID)},
		{source: "bangumi", id: positiveDownloadMediaID(input.BangumiID)},
		{source: "anilist", id: positiveDownloadMediaID(input.AniListID)},
	}
	if source != "" {
		for _, identity := range identities {
			if identity.source == source && identity.id != "" {
				return identity.source, identity.id
			}
		}
		return "", ""
	}
	for _, identity := range identities {
		if identity.id != "" {
			return identity.source, identity.id
		}
	}
	return "", ""
}

func positiveDownloadMediaID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func downloadMediaTitleYear(title, year string) string {
	title = strings.TrimSpace(title)
	year = strings.TrimSpace(year)
	if title == "" || year == "" {
		return title
	}
	return title + " (" + year + ")"
}

func nonEmptyStrings(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

var (
	errDownloadRequestStoreUnavailable = errors.New("下载请求设置存储不可用")
	errDownloadClientUnavailable       = errors.New("下载器不可用")
	errDownloadPathNotAllowed          = errors.New("下载路径不在允许范围")
	errDownloadResolverUnavailable     = errors.New("下载来源解析器不可用")
)

func decodeDownloadRequest(r *http.Request, maxBytes int64) (downloadRequest, error) {
	if r == nil || r.Body == nil {
		return downloadRequest{}, errors.New("下载请求为空")
	}
	if maxBytes <= 0 {
		maxBytes = defaultDownloadRequestBodyLimit
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil || int64(len(body)) > maxBytes {
		return downloadRequest{}, errors.New("读取下载请求失败")
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	var request downloadRequest
	if err := decoder.Decode(&request); err != nil {
		return downloadRequest{}, errors.New("下载请求 JSON 无效")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return downloadRequest{}, errors.New("下载请求包含多个 JSON 值")
	}
	if request.TorrentIn == nil {
		return downloadRequest{}, errors.New("缺少必填字段 torrent_in")
	}
	return request, nil
}

func normalizeSameHostEnclosure(r *http.Request, value string) string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		return value
	}
	if r == nil {
		return value
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" {
		return value
	}
	reqHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.Index(reqHost, ","); idx >= 0 {
		reqHost = strings.TrimSpace(reqHost[:idx])
	}
	if reqHost == "" {
		reqHost = strings.TrimSpace(r.Host)
	}
	if reqHost == "" || !strings.EqualFold(parsed.Host, reqHost) {
		return value
	}
	return parsed.EscapedPath()
}

func parseDownloadEnclosure(value string) (int, string, error) {
	if value == "" || !strings.HasPrefix(value, "/api/v1/resource/download/") {
		return 0, "", errors.New("资源地址无效")
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return 0, "", errors.New("资源地址无效")
	}
	parts := strings.Split(parsed.EscapedPath(), "/")
	if len(parts) != 7 || parts[0] != "" || parts[1] != "api" || parts[2] != "v1" ||
		parts[3] != "resource" || parts[4] != "download" || parts[5] == "" || parts[6] == "" {
		return 0, "", errors.New("资源地址无效")
	}
	siteID, err := strconv.Atoi(parts[5])
	if err != nil || siteID <= 0 {
		return 0, "", errors.New("资源地址无效")
	}
	locator, err := url.PathUnescape(parts[6])
	if err != nil || strings.TrimSpace(locator) == "" || locator == "." || locator == ".." || strings.ContainsRune(locator, 0) {
		return 0, "", errors.New("资源地址无效")
	}
	return siteID, locator, nil
}

func (d Dependencies) downloadResolver(siteID int) (sitesvc.VersionedDownloadResolver, error) {
	if d.SiteService == nil || siteID <= 0 {
		return nil, errDownloadResolverUnavailable
	}
	resolver, ok := d.SiteService.DownloadResolverForSite(siteID)
	if !ok {
		return nil, errDownloadResolverUnavailable
	}
	return resolver, nil
}

func (d Dependencies) selectDownloadClient(
	ctx context.Context,
	requestedName string,
	siteDownloader string,
) (downloadconfig.Downloader, error) {
	store := d.downloadRequestStore()
	if store == nil {
		return downloadconfig.Downloader{}, errDownloadRequestStoreUnavailable
	}
	downloaders, found, err := store.LoadDownloaders(ctx)
	if err != nil {
		return downloadconfig.Downloader{}, errDownloadRequestStoreUnavailable
	}
	if !found {
		return downloadconfig.Downloader{}, errDownloadClientUnavailable
	}

	selector := strings.TrimSpace(requestedName)
	if selector == "" {
		selector = strings.TrimSpace(siteDownloader)
	}
	if selector != "" {
		if selected, ok := downloadconfig.SelectEnabledDownloader(downloaders, selector); ok {
			return selected, nil
		}
		return downloadconfig.Downloader{}, errDownloadClientUnavailable
	}
	if selected, ok := downloadconfig.SelectEnabledDownloader(downloaders, ""); ok {
		return selected, nil
	}
	return downloadconfig.Downloader{}, errDownloadClientUnavailable
}

func usableQBittorrent(configured downloadconfig.Downloader) bool {
	return downloadconfig.UsableDownloader(configured)
}

func (d Dependencies) allowedDownloadSavePath(ctx context.Context, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if strings.HasPrefix(strings.ToLower(requested), "local:") {
		requested = strings.TrimSpace(requested[len("local:"):])
	}
	if requested == "" {
		return "", nil
	}
	directories, err := d.loadDownloadDirectories(ctx)
	if err != nil {
		return "", errDownloadRequestStoreUnavailable
	}
	if path, ok := downloadconfig.AllowedLocalSavePath(directories, requested); ok {
		return path, nil
	}
	return "", errDownloadPathNotAllowed
}

func (d Dependencies) loadDownloadDirectories(ctx context.Context) ([]downloadDirectorySetting, error) {
	store := d.downloadRequestStore()
	if store == nil {
		return nil, errDownloadRequestStoreUnavailable
	}
	var directories []downloadDirectorySetting
	found, err := store.GetSetting(ctx, directoriesSettingKey, &directories)
	if err != nil {
		return nil, errDownloadRequestStoreUnavailable
	}
	if !found || directories == nil {
		return []downloadDirectorySetting{}, nil
	}
	return directories, nil
}

func (d Dependencies) downloadRequestStore() DownloadRequestStore {
	if d.DownloadRequests != nil {
		return d.DownloadRequests
	}
	if d.Store != nil {
		return d.Store
	}
	return nil
}

func localDownloadPath(directory downloadDirectorySetting) (string, bool) {
	return directory.LocalDownloadPath()
}

func writeDownloadFailure(w http.ResponseWriter, message string) {
	writeError(w, http.StatusOK, message)
}
