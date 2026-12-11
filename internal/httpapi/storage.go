package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

type fileItemRequest struct {
	Path    string `json:"path"`
	Storage string `json:"storage"`
}

type localRootProvider interface {
	Root(name string) (string, bool)
}

func (d Dependencies) localStorageRoot(storageName string) string {
	name := strings.TrimSpace(storageName)
	if name == "" {
		name = "local"
	}
	if rp, ok := d.storageProvider().(localRootProvider); ok {
		if root, found := rp.Root(name); found && strings.TrimSpace(root) != "" {
			return filepath.ToSlash(filepath.Clean(root))
		}
	}
	if strings.EqualFold(name, "local") && strings.TrimSpace(d.Config.StorageLocalPath) != "" {
		return filepath.ToSlash(filepath.Clean(d.Config.StorageLocalPath))
	}
	return ""
}

func isStorageASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func decodeFileItem(w http.ResponseWriter, r *http.Request) (fileItemRequest, bool) {
	return (Dependencies{}).decodeFileItem(w, r)
}

func (d Dependencies) decodeFileItem(w http.ResponseWriter, r *http.Request) (fileItemRequest, bool) {
	var input fileItemRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "存储请求无效")
		return fileItemRequest{}, false
	}
	// 兼容两类本地存储路径输入：
	// 1. V2 完整服务器绝对路径（位于 local root 内，如 "<root>/sub"）：原样透传给 LocalProvider 校验根监狱；
	// 2. 前端虚拟根相对路径（如 "/"、"/downloads/"）：仅当不位于 local root 前缀下且非 UNC/越界时剥离单斜杠前缀。
	storageName := strings.TrimSpace(input.Storage)
	if (storageName == "" || strings.EqualFold(storageName, "local")) &&
		strings.HasPrefix(input.Path, "/") && !strings.HasPrefix(input.Path, "//") {
		slashed := strings.ReplaceAll(strings.TrimSpace(input.Path), `\`, "/")
		rootSlash := d.localStorageRoot(storageName)
		inLocalRoot := rootSlash != "" && (slashed == rootSlash || strings.HasPrefix(slashed, rootSlash+"/"))
		if !inLocalRoot {
			input.Path = strings.TrimLeft(input.Path, "/")
		}
	}
	return input, true
}

func (d Dependencies) storageProvider() storage.Provider {
	return d.Storage
}

func writeStorageFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrUnsupportedStorage):
		writeError(w, http.StatusOK, "存储实现未接入")
	case errors.Is(err, storage.ErrPathRejected), errors.Is(err, storage.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, "存储请求无效")
	default:
		writeError(w, http.StatusInternalServerError, "存储操作失败")
	}
}

func isSafeStorageChildName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return false
	}
	return !strings.ContainsAny(trimmed, `/\`+"\x00")
}

func splitStorageQualifiedPath(rawPath, defaultStorage string) (string, string) {
	storageName := strings.ToLower(strings.TrimSpace(defaultStorage))
	if storageName == "" {
		storageName = "local"
	}
	trimmed := strings.TrimSpace(rawPath)
	if idx := strings.Index(trimmed, ":"); idx >= 2 {
		prefix := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		if isSubtitleStorageScheme(prefix) {
			rest := trimmed[idx+1:]
			if rest == "" {
				rest = "/"
			}
			return prefix, rest
		}
	}
	return storageName, trimmed
}

func evalPathWithAncestors(target string) string {
	cleaned := filepath.Clean(target)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func isLocalPathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (d Dependencies) resolveManageLocalPath(storageName, rawPath string) (string, bool) {
	p := strings.TrimSpace(rawPath)
	if p == "" || p == "/" {
		root := d.localStorageRoot(storageName)
		if root == "" {
			return "", false
		}
		return evalPathWithAncestors(filepath.FromSlash(root)), true
	}
	native := filepath.FromSlash(strings.ReplaceAll(p, `\`, "/"))
	if filepath.IsAbs(native) {
		return evalPathWithAncestors(native), true
	}
	root := d.localStorageRoot(storageName)
	if root == "" {
		return "", false
	}
	joined := filepath.Join(filepath.FromSlash(root), strings.TrimLeft(native, `/\`))
	return evalPathWithAncestors(joined), true
}

func hasDotDotPathSegment(raw string) bool {
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (d Dependencies) isManageStoragePathAllowed(ctx context.Context, reqStorage, reqPath string) bool {
	store := d.userConfigStore()
	if store == nil {
		return false
	}
	var dirs []struct {
		Storage        string `json:"storage"`
		DownloadPath   string `json:"download_path"`
		LibraryStorage string `json:"library_storage"`
		LibraryPath    string `json:"library_path"`
	}
	found, err := store.GetSetting(ctx, "Directories", &dirs)
	if err != nil || !found || len(dirs) == 0 {
		return false
	}
	explicitReqStorage := strings.ToLower(strings.TrimSpace(reqStorage))
	if explicitReqStorage == "" {
		explicitReqStorage = "local"
	}
	targetStorage, targetRaw := splitStorageQualifiedPath(reqPath, explicitReqStorage)
	// 若请求声称 storage=local（或其他存储）但路径携带了不同存储前缀（如 u115:/../../../../etc/passwd），
	// 直接拒绝，防止校验层按远端存储放行而执行层按本地路径解析导致越权读取。
	if targetStorage != explicitReqStorage {
		return false
	}
	if targetStorage == "local" {
		targetAbs, ok := d.resolveManageLocalPath(targetStorage, targetRaw)
		if !ok {
			return false
		}
		for _, dir := range dirs {
			for _, pair := range [][2]string{
				{dir.DownloadPath, dir.Storage},
				{dir.LibraryPath, dir.LibraryStorage},
			} {
				if strings.TrimSpace(pair[0]) == "" {
					continue
				}
				rootStorage, rootRaw := splitStorageQualifiedPath(pair[0], pair[1])
				if rootStorage != "local" {
					continue
				}
				rootAbs, rootOK := d.resolveManageLocalPath(rootStorage, rootRaw)
				if !rootOK {
					continue
				}
				if isLocalPathWithin(rootAbs, targetAbs) {
					return true
				}
			}
		}
		return false
	}
	if hasDotDotPathSegment(targetRaw) {
		return false
	}
	targetClean := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(targetRaw, `\`, "/"), "/"))
	for _, dir := range dirs {
		for _, pair := range [][2]string{
			{dir.DownloadPath, dir.Storage},
			{dir.LibraryPath, dir.LibraryStorage},
		} {
			if strings.TrimSpace(pair[0]) == "" {
				continue
			}
			rootStorage, rootRaw := splitStorageQualifiedPath(pair[0], pair[1])
			if rootStorage != targetStorage {
				continue
			}
			rootClean := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(rootRaw, `\`, "/"), "/"))
			if targetClean == rootClean || strings.HasPrefix(targetClean, strings.TrimRight(rootClean, "/")+"/") {
				return true
			}
		}
	}
	return false
}

// ensureManageStoragePath 对齐 V3 914abf627：超级管理员保留完整文件管理范围，
// 非超级管理员（含仅具 manage 权限用户）只能访问已配置的下载或媒体库目录。
func (d Dependencies) ensureManageStoragePath(w http.ResponseWriter, r *http.Request, reqStorage, reqPath string) bool {
	if d.isRequestSuperuser(r) {
		return true
	}
	if !d.isManageStoragePathAllowed(r.Context(), reqStorage, reqPath) {
		writeError(w, http.StatusForbidden, "管理用户只能操作已配置的存储目录")
		return false
	}
	return true
}

func storageChildPath(reqStorage, parentPath, childName string) string {
	storageName, raw := splitStorageQualifiedPath(parentPath, reqStorage)
	if storageName == "local" {
		if strings.TrimSpace(raw) == "" {
			return childName
		}
		return filepath.ToSlash(filepath.Join(filepath.FromSlash(raw), childName))
	}
	cleanParent := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(raw, `\`, "/"), "/"))
	return path.Join(cleanParent, childName)
}

func storageSiblingPath(reqStorage, targetPath, newName string) string {
	storageName, raw := splitStorageQualifiedPath(targetPath, reqStorage)
	if storageName == "local" {
		parent := filepath.Dir(filepath.FromSlash(strings.TrimSpace(raw)))
		if parent == "." {
			return newName
		}
		return filepath.ToSlash(filepath.Join(parent, newName))
	}
	cleanTarget := path.Clean("/" + strings.TrimLeft(strings.ReplaceAll(raw, `\`, "/"), "/"))
	return path.Join(path.Dir(cleanTarget), newName)
}

// storageList 复刻 V2 `/storage/list`（app/api/endpoints/storage.py:90–114）。
func (d Dependencies) storageList(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) {
		return
	}
	items, err := provider.List(
		r.Context(), input.Storage, input.Path,
		strings.TrimSpace(r.URL.Query().Get("sort")),
		strings.TrimSpace(r.URL.Query().Get("keyword")),
	)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, []storage.Item{})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	if items == nil {
		items = []storage.Item{}
	} else {
		for i := range items {
			items[i].Path = normalizeV2StorageItemPath(input.Storage, items[i])
		}
	}
	writeJSON(w, http.StatusOK, items)
}

func normalizeV2StorageItemPath(requestedStorage string, item storage.Item) string {
	storageName := strings.TrimSpace(item.Storage)
	if storageName == "" {
		storageName = strings.TrimSpace(requestedStorage)
	}
	if storageName != "" && !strings.EqualFold(storageName, "local") {
		return item.Path
	}
	slashed := strings.ReplaceAll(strings.TrimSpace(item.Path), `\`, "/")
	if slashed == "" {
		cleaned := strings.Trim(strings.ReplaceAll(item.Name, `\`, "/"), "/")
		if cleaned == "" || cleaned == "." {
			return "/"
		}
		if strings.EqualFold(strings.TrimSpace(item.Type), "dir") {
			return "/" + cleaned + "/"
		}
		return "/" + cleaned
	}
	isFullWindows := len(slashed) >= 3 && isStorageASCIIAlpha(slashed[0]) && slashed[1] == ':' && slashed[2] == '/'
	isFullPosix := strings.HasPrefix(slashed, "/")
	if isFullWindows || isFullPosix {
		trimmed := strings.TrimRight(slashed, "/")
		if trimmed == "" {
			return "/"
		}
		if strings.EqualFold(strings.TrimSpace(item.Type), "dir") {
			return trimmed + "/"
		}
		return trimmed
	}
	cleaned := strings.Trim(slashed, "/")
	if cleaned == "" || cleaned == "." {
		return "/"
	}
	if strings.EqualFold(strings.TrimSpace(item.Type), "dir") {
		return "/" + cleaned + "/"
	}
	return "/" + cleaned
}

// storageMkdir 复刻 V2 `/storage/mkdir`（app/api/endpoints/storage.py:117–134）。
func (d Dependencies) storageMkdir(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, Response{Success: false})
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeJSON(w, http.StatusOK, Response{Success: false})
		return
	}
	if !isSafeStorageChildName(name) {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "目录名不能包含路径分隔符"})
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) ||
		!d.ensureManageStoragePath(w, r, input.Storage, storageChildPath(input.Storage, input.Path, name)) {
		return
	}
	created, err := provider.Mkdir(r.Context(), input.Storage, input.Path, name)
	if err != nil {
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: created})
}

// storageDelete 复刻 V2 `/storage/delete`（app/api/endpoints/storage.py:137–149）。
func (d Dependencies) storageDelete(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, Response{Success: false})
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) {
		return
	}
	deleted, err := provider.Delete(r.Context(), input.Storage, input.Path)
	if err != nil {
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: deleted})
}

// storageRename 复刻 V2 `/storage/rename`（app/api/endpoints/storage.py:184–205）。
func (d Dependencies) storageRename(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, Response{Success: false})
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	newName := strings.TrimSpace(r.URL.Query().Get("new_name"))
	if newName == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "新名称为空"})
		return
	}
	if !isSafeStorageChildName(newName) {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "名称不能包含路径分隔符"})
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) ||
		!d.ensureManageStoragePath(w, r, input.Storage, storageSiblingPath(input.Storage, input.Path, newName)) {
		return
	}
	recursive := strings.EqualFold(r.URL.Query().Get("recursive"), "true")
	renamed, err := provider.Rename(r.Context(), input.Storage, input.Path, newName, recursive)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, Response{Success: false})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: renamed})
}

// storageUsage 复刻 V2 `/storage/usage/{name}`（app/api/endpoints/storage.py:258–268）：
// 未配置凭据或未接入的存储返回零容量 `{"total":0,"available":0}`，避免目录设置页首屏出现 500。
func (d Dependencies) storageUsage(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, storage.Usage{})
		return
	}
	usage, err := provider.Usage(r.Context(), strings.TrimSpace(chi.URLParam(r, "name")))
	if err != nil {
		if errors.Is(err, storage.ErrUnsupportedStorage) ||
			errors.Is(err, storage.ErrOperationFailed) ||
			errors.Is(err, storage.ErrInvalidRequest) {
			writeJSON(w, http.StatusOK, storage.Usage{})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

// storageDownload 复刻 V2 `/storage/download`（app/api/endpoints/storage.py:152–165）。
func (d Dependencies) storageDownload(w http.ResponseWriter, r *http.Request) {
	opener, ok := d.storageProvider().(storage.FileOpener)
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false})
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) {
		return
	}
	file, contentType, err := opener.Open(r.Context(), input.Storage, input.Path)
	if err != nil {
		writeStorageFailure(w, err)
		return
	}
	defer func() { _ = file.Close() }()
	w.Header().Set("Content-Type", contentType)
	_, _ = io.Copy(w, file)
}

// storageImage 复刻 V2 `/storage/image`（app/api/endpoints/storage.py:168–181）。
func (d Dependencies) storageImage(w http.ResponseWriter, r *http.Request) {
	opener, ok := d.storageProvider().(storage.FileOpener)
	if !ok {
		writeError(w, http.StatusInternalServerError, "图片读取出错")
		return
	}
	input, ok := d.decodeFileItem(w, r)
	if !ok {
		return
	}
	if !d.ensureManageStoragePath(w, r, input.Storage, input.Path) {
		return
	}
	file, _, err := opener.Open(r.Context(), input.Storage, input.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "图片读取出错")
		return
	}
	defer func() { _ = file.Close() }()
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = io.Copy(w, file)
}

// StorageAuthManager 是可选能力：远端存储的扫码/OAuth 登录与配置保存/重置。
type StorageAuthManager interface {
	QRCode(ctx context.Context, name string) (any, string, error)
	AuthURL(ctx context.Context, name string) (any, string, error)
	CheckLogin(ctx context.Context, name, ck, token string) (any, string, error)
	SaveConfig(ctx context.Context, name string, conf map[string]any) error
	ResetConfig(ctx context.Context, name string) error
}

func (d Dependencies) storageAuthManager() (StorageAuthManager, bool) {
	manager, ok := d.storageProvider().(StorageAuthManager)
	return manager, ok
}

// storageQRCode 复刻 V2 `/storage/qrcode/{name}`（app/api/endpoints/storage.py:29–37）。
func (d Dependencies) storageQRCode(w http.ResponseWriter, r *http.Request) {
	manager, ok := d.storageAuthManager()
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储实现未接入"})
		return
	}
	data, message, err := manager.QRCode(r.Context(), strings.TrimSpace(chi.URLParam(r, "name")))
	if err != nil && !errors.Is(err, storage.ErrOperationFailed) {
		writeStorageFailure(w, err)
		return
	}
	if data == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: message})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: data, Message: message})
}

// storageAuthURL 复刻 V2 `/storage/auth_url/{name}`（app/api/endpoints/storage.py:40–50）。
func (d Dependencies) storageAuthURL(w http.ResponseWriter, r *http.Request) {
	manager, ok := d.storageAuthManager()
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储实现未接入"})
		return
	}
	data, message, err := manager.AuthURL(r.Context(), strings.TrimSpace(chi.URLParam(r, "name")))
	if err != nil && !errors.Is(err, storage.ErrOperationFailed) {
		writeStorageFailure(w, err)
		return
	}
	if data == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: message})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: data})
}

// storageCheck 复刻 V2 `/storage/check/{name}`（app/api/endpoints/storage.py:53–69）。
func (d Dependencies) storageCheck(w http.ResponseWriter, r *http.Request) {
	manager, ok := d.storageAuthManager()
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "存储实现未接入"})
		return
	}
	data, message, err := manager.CheckLogin(
		r.Context(), strings.TrimSpace(chi.URLParam(r, "name")),
		r.URL.Query().Get("ck"), r.URL.Query().Get("t"),
	)
	if err != nil && !errors.Is(err, storage.ErrOperationFailed) {
		writeStorageFailure(w, err)
		return
	}
	if data == nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: message})
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true, Data: data})
}

// storageSave 复刻 V2 `/storage/save/{name}`（app/api/endpoints/storage.py:72–78）。
func (d Dependencies) storageSave(w http.ResponseWriter, r *http.Request) {
	manager, ok := d.storageAuthManager()
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: true})
		return
	}
	var conf map[string]any
	if err := json.NewDecoder(r.Body).Decode(&conf); err != nil {
		writeError(w, http.StatusBadRequest, "存储配置请求无效")
		return
	}
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	if err := manager.SaveConfig(r.Context(), name, conf); err != nil {
		if errors.Is(err, storage.ErrUnsupportedStorage) && d.persistCustomStorageConfig(r.Context(), name, conf) {
			writeJSON(w, http.StatusOK, Response{Success: true})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

// storageReset 复刻 V2 `/storage/reset/{name}`（app/api/endpoints/storage.py:81–87）。
func (d Dependencies) storageReset(w http.ResponseWriter, r *http.Request) {
	manager, ok := d.storageAuthManager()
	if !ok {
		writeJSON(w, http.StatusOK, Response{Success: true})
		return
	}
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	if err := manager.ResetConfig(r.Context(), name); err != nil {
		if errors.Is(err, storage.ErrUnsupportedStorage) && d.persistCustomStorageConfig(r.Context(), name, map[string]any{}) {
			writeJSON(w, http.StatusOK, Response{Success: true})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) persistCustomStorageConfig(ctx context.Context, name string, conf map[string]any) bool {
	store := d.userConfigStore()
	if store == nil || name == "" {
		return false
	}
	if conf == nil {
		conf = map[string]any{}
	}
	var items []map[string]any
	found, err := store.GetSetting(ctx, "Storages", &items)
	if err != nil {
		return false
	}
	if !found || len(items) == 0 {
		items = defaultStoragesSettingValue()
	}
	updated := false
	for i := range items {
		t, _ := items[i]["type"].(string)
		if strings.EqualFold(strings.TrimSpace(t), name) {
			items[i]["config"] = conf
			updated = true
		}
	}
	if !updated {
		items = append(items, map[string]any{
			"type":   name,
			"name":   name,
			"config": conf,
		})
	}
	return store.SetSetting(ctx, "Storages", items, false) == nil
}

// storageTransType 复刻 V2 `/storage/transtype/{name}`（app/api/endpoints/storage.py:271–285）。
func (d Dependencies) storageTransType(w http.ResponseWriter, r *http.Request) {
	provider := d.storageProvider()
	if provider == nil {
		writeJSON(w, http.StatusOK, map[string]any{"transtype": map[string]any{}})
		return
	}
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	transtype, err := provider.TransType(r.Context(), name)
	if err != nil {
		if errors.Is(err, storage.ErrUnsupportedStorage) ||
			errors.Is(err, storage.ErrOperationFailed) ||
			errors.Is(err, storage.ErrInvalidRequest) {
			if strings.EqualFold(name, "alistgo") {
				writeJSON(w, http.StatusOK, map[string]any{
					"transtype": map[string]any{"copy": "复制", "move": "移动"},
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"transtype": map[string]any{}})
			return
		}
		writeStorageFailure(w, err)
		return
	}
	if transtype == nil {
		transtype = map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"transtype": transtype})
}
