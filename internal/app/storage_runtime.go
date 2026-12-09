package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
	"github.com/moviepilot-go/moviepilot-go/internal/subtitle"
)

const storagesSettingKey = "Storages"

type storageSettingStore interface {
	GetSetting(ctx context.Context, key string, target any) (bool, error)
	SetSetting(ctx context.Context, key string, value any, encrypted bool) error
}

type persistedStorageEntry struct {
	Type   string         `json:"type"`
	Name   string         `json:"name"`
	Config map[string]any `json:"config"`
}

type storageSettingPersister struct {
	mu    sync.Mutex
	store storageSettingStore
}

func (p *storageSettingPersister) loadConfig(ctx context.Context, storageType string) map[string]any {
	if p == nil || p.store == nil {
		return nil
	}
	var entries []persistedStorageEntry
	found, err := p.store.GetSetting(ctx, storagesSettingKey, &entries)
	if err != nil || !found {
		return nil
	}
	for _, entry := range entries {
		if strings.EqualFold(strings.TrimSpace(entry.Type), storageType) {
			return entry.Config
		}
	}
	return nil
}

func (p *storageSettingPersister) saveCallback(storageType, displayName string) func(context.Context, map[string]any) error {
	if p == nil || p.store == nil {
		return nil
	}
	return func(ctx context.Context, conf map[string]any) error {
		p.mu.Lock()
		defer p.mu.Unlock()

		var entries []persistedStorageEntry
		_, _ = p.store.GetSetting(ctx, storagesSettingKey, &entries)

		updated := false
		for i := range entries {
			if strings.EqualFold(strings.TrimSpace(entries[i].Type), storageType) {
				entries[i].Config = conf
				if strings.TrimSpace(entries[i].Name) == "" {
					entries[i].Name = displayName
				}
				updated = true
				break
			}
		}
		if !updated {
			entries = append(entries, persistedStorageEntry{
				Type:   storageType,
				Name:   displayName,
				Config: conf,
			})
		}
		return p.store.SetSetting(ctx, storagesSettingKey, entries, true)
	}
}

func buildStorageProvider(
	ctx context.Context,
	cfg config.Config,
	store storageSettingStore,
	logger *slog.Logger,
) storage.Provider {
	registry := storage.NewProviderRegistry()
	persister := &storageSettingPersister{store: store}

	storageRoot := strings.TrimSpace(cfg.StorageLocalPath)
	if storageRoot == "" {
		if runtime.GOOS == "windows" {
			if abs, err := filepath.Abs("."); err == nil {
				storageRoot = abs
			}
		} else {
			storageRoot = "/"
		}
	}
	if storageRoot != "" {
		registry.Register("local", storage.NewLocalProvider(map[string]string{"local": storageRoot}))
	}
	rcloneDynamic := newDynamicStorageProvider(
		"rclone",
		map[string]any{"copy": "复制", "move": "移动"},
		persister.saveCallback("rclone", "Rclone"),
		func(conf map[string]any) (storage.Provider, error) {
			urlVal := firstNonEmpty(mapStr(conf, "url"), mapStr(conf, "rc_url"), cfg.StorageRcloneURL)
			fsVal := firstNonEmpty(mapStr(conf, "filepath"), mapStr(conf, "filesystem"), mapStr(conf, "remote"), cfg.StorageRcloneFS)
			userVal := firstNonEmpty(mapStr(conf, "username"), cfg.StorageRcloneUsername)
			passVal := firstNonEmpty(mapStr(conf, "password"), cfg.StorageRclonePassword)
			return storage.NewRcloneProvider(storage.RcloneConfig{
				Name:       "rclone",
				URL:        urlVal,
				FileSystem: fsVal,
				Username:   userVal,
				Password:   passVal,
				Timeout:    cfg.RequestTimeout,
			})
		},
	)
	rcloneDynamic.init(persister.loadConfig(ctx, "rclone"), logger)
	registry.Register("rclone", rcloneDynamic)

	alistDynamic := newDynamicStorageProvider(
		"alist",
		map[string]any{"copy": "复制", "move": "移动"},
		persister.saveCallback("alist", "AList"),
		func(conf map[string]any) (storage.Provider, error) {
			urlVal := firstNonEmpty(mapStr(conf, "url"), mapStr(conf, "host"), cfg.StorageAlistURL)
			userVal := firstNonEmpty(mapStr(conf, "username"), cfg.StorageAlistUsername)
			passVal := firstNonEmpty(mapStr(conf, "password"), cfg.StorageAlistPassword)
			rootVal := firstNonEmpty(mapStr(conf, "root"), cfg.StorageAlistRoot)
			return storage.NewAlistProvider(storage.AlistConfig{
				Name:     "alist",
				URL:      urlVal,
				Username: userVal,
				Password: passVal,
				Root:     rootVal,
				Timeout:  cfg.RequestTimeout,
			})
		},
	)
	alistDynamic.init(persister.loadConfig(ctx, "alist"), logger)
	registry.Register("alist", alistDynamic)

	smbCfg := storage.SMBConfig{
		Host:           cfg.StorageSMBHost,
		Port:           cfg.StorageSMBPort,
		Share:          cfg.StorageSMBShare,
		Username:       cfg.StorageSMBUsername,
		Password:       cfg.StorageSMBPassword,
		Domain:         cfg.StorageSMBDomain,
		Root:           cfg.StorageSMBRoot,
		Timeout:        cfg.RequestTimeout,
		OnConfigChange: persister.saveCallback("smb", "SMB"),
	}
	if saved := persister.loadConfig(ctx, "smb"); len(saved) > 0 {
		applySavedSMBConfig(&smbCfg, saved)
	}
	if smb, err := storage.NewSMBProvider(smbCfg); err == nil {
		registry.Register(smb.Name(), smb)
	}

	alipanCfg := storage.AlipanConfig{
		AppID:          cfg.StorageAlipanAppID,
		AccessToken:    cfg.StorageAlipanAccessToken,
		RefreshToken:   cfg.StorageAlipanRefreshToken,
		DriveID:        cfg.StorageAlipanDriveID,
		Timeout:        cfg.RequestTimeout,
		OnConfigChange: persister.saveCallback("alipan", "阿里云盘"),
	}
	if saved := persister.loadConfig(ctx, "alipan"); len(saved) > 0 {
		applySavedAlipanConfig(&alipanCfg, saved)
	}
	if alipan, err := storage.NewAlipanProvider(alipanCfg); err == nil {
		registry.Register(alipan.Name(), alipan)
	}

	u115Cfg := storage.U115Config{
		AppID:          cfg.StorageU115AppID,
		AuthServerURL:  cfg.StorageU115AuthServer,
		AccessToken:    cfg.StorageU115AccessToken,
		RefreshToken:   cfg.StorageU115RefreshToken,
		Timeout:        cfg.RequestTimeout,
		OnConfigChange: persister.saveCallback("u115", "115网盘"),
	}
	if saved := persister.loadConfig(ctx, "u115"); len(saved) > 0 {
		applySavedU115Config(&u115Cfg, saved)
	}
	if u115, err := storage.NewU115Provider(u115Cfg); err == nil {
		registry.Register(u115.Name(), u115)
	}

	return registry
}

func buildSubtitleCoordinator(cfg config.Config, logger *slog.Logger) *subtitle.Coordinator {
	client := &http.Client{Timeout: cfg.RequestTimeout}
	var providers []subtitle.Provider
	if apiKey := strings.TrimSpace(cfg.OpenSubtitlesAPIKey); apiKey != "" {
		p, err := subtitle.NewOpenSubtitlesProvider(subtitle.OpenSubtitlesConfig{
			APIKey: apiKey,
			Token:  cfg.OpenSubtitlesToken,
			Client: client,
		})
		if err == nil {
			providers = append(providers, p)
		} else if logger != nil {
			logger.Warn("初始化 OpenSubtitles 字幕源失败", "error", err)
		}
	}
	if token := strings.TrimSpace(cfg.AssrtToken); token != "" {
		p, err := subtitle.NewAssrtProvider(subtitle.AssrtConfig{
			Token:  token,
			Client: client,
		})
		if err == nil {
			providers = append(providers, p)
		} else if logger != nil {
			logger.Warn("初始化 Assrt 字幕源失败", "error", err)
		}
	}
	return subtitle.NewCoordinator(client, cfg.SubtitleLanguages, providers...)
}

func applySavedSMBConfig(dst *storage.SMBConfig, saved map[string]any) {
	if dst.Host == "" {
		dst.Host = mapStr(saved, "host")
	}
	if dst.Share == "" {
		dst.Share = mapStr(saved, "share")
	}
	if dst.Username == "" {
		dst.Username = mapStr(saved, "username")
	}
	if dst.Password == "" {
		dst.Password = mapStr(saved, "password")
	}
	if dst.Domain == "" {
		dst.Domain = mapStr(saved, "domain")
	}
	if dst.Root == "" {
		dst.Root = mapStr(saved, "root")
	}
	if port := mapInt(saved, "port"); port > 0 && dst.Port == 445 {
		dst.Port = port
	}
}

func applySavedAlipanConfig(dst *storage.AlipanConfig, saved map[string]any) {
	if dst.AccessToken == "" {
		dst.AccessToken = mapStr(saved, "access_token")
	}
	if dst.RefreshToken == "" {
		dst.RefreshToken = mapStr(saved, "refresh_token")
	}
	if dst.DriveID == "" {
		dst.DriveID = mapStr(saved, "drive_id")
	}
	if dst.ResourceDriveID == "" {
		dst.ResourceDriveID = mapStr(saved, "resource_drive_id")
	}
	if dst.BackupDriveID == "" {
		dst.BackupDriveID = mapStr(saved, "backup_drive_id")
	}
	if dst.DefaultDriveID == "" {
		dst.DefaultDriveID = mapStr(saved, "default_drive_id")
	}
	if dst.ExpiresIn == 0 {
		dst.ExpiresIn = mapInt64(saved, "expires_in")
	}
	if dst.RefreshTime == 0 {
		dst.RefreshTime = mapInt64(saved, "refresh_time")
	}
}

func applySavedU115Config(dst *storage.U115Config, saved map[string]any) {
	if dst.AccessToken == "" {
		dst.AccessToken = mapStr(saved, "access_token")
	}
	if dst.RefreshToken == "" {
		dst.RefreshToken = mapStr(saved, "refresh_token")
	}
	if dst.ExpiresIn == 0 {
		dst.ExpiresIn = mapInt64(saved, "expires_in")
	}
	if dst.RefreshTime == 0 {
		dst.RefreshTime = mapInt64(saved, "refresh_time")
	}
}

func mapStr(m map[string]any, key string) string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func mapInt(m map[string]any, key string) int {
	return int(mapInt64(m, key))
}

func mapInt64(m map[string]any, key string) int64 {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	default:
		return 0
	}
}

// dynamicStorageProvider 让 Rclone / Alist 等存储可在 Web UI「设定→存储」热保存与重载，
// 无需预先通过环境变量启动配置。
type dynamicStorageProvider struct {
	name             string
	defaultTransType map[string]any
	onSave           func(context.Context, map[string]any) error
	build            func(map[string]any) (storage.Provider, error)

	mu    sync.RWMutex
	inner storage.Provider
}

func newDynamicStorageProvider(
	name string,
	defaultTransType map[string]any,
	onSave func(context.Context, map[string]any) error,
	build func(map[string]any) (storage.Provider, error),
) *dynamicStorageProvider {
	return &dynamicStorageProvider{
		name:             name,
		defaultTransType: defaultTransType,
		onSave:           onSave,
		build:            build,
	}
}

func (d *dynamicStorageProvider) init(saved map[string]any, logger *slog.Logger) {
	p, err := d.build(saved)
	if err == nil && p != nil {
		d.mu.Lock()
		d.inner = p
		d.mu.Unlock()
	} else if len(saved) > 0 && logger != nil {
		logger.Warn("加载持久化存储配置失败", "storage", d.name, "error", err)
	}
}

func (d *dynamicStorageProvider) current() (storage.Provider, error) {
	d.mu.RLock()
	p := d.inner
	d.mu.RUnlock()
	if p == nil {
		return nil, storage.ErrOperationFailed
	}
	return p, nil
}

func (d *dynamicStorageProvider) List(ctx context.Context, name, p, sortKey, kw string) ([]storage.Item, error) {
	inner, err := d.current()
	if err != nil {
		return nil, err
	}
	return inner.List(ctx, name, p, sortKey, kw)
}

func (d *dynamicStorageProvider) Mkdir(ctx context.Context, name, p, dir string) (bool, error) {
	inner, err := d.current()
	if err != nil {
		return false, err
	}
	return inner.Mkdir(ctx, name, p, dir)
}

func (d *dynamicStorageProvider) Delete(ctx context.Context, name, p string) (bool, error) {
	inner, err := d.current()
	if err != nil {
		return false, err
	}
	return inner.Delete(ctx, name, p)
}

func (d *dynamicStorageProvider) Rename(ctx context.Context, name, p, newName string, rec bool) (bool, error) {
	inner, err := d.current()
	if err != nil {
		return false, err
	}
	return inner.Rename(ctx, name, p, newName, rec)
}

func (d *dynamicStorageProvider) Usage(ctx context.Context, name string) (storage.Usage, error) {
	inner, err := d.current()
	if err != nil {
		return storage.Usage{}, nil
	}
	return inner.Usage(ctx, name)
}

func (d *dynamicStorageProvider) TransType(ctx context.Context, name string) (map[string]any, error) {
	if inner, err := d.current(); err == nil {
		return inner.TransType(ctx, name)
	}
	out := make(map[string]any, len(d.defaultTransType))
	for k, v := range d.defaultTransType {
		out[k] = v
	}
	return out, nil
}

func (d *dynamicStorageProvider) Open(ctx context.Context, name, p string) (io.ReadCloser, string, error) {
	inner, err := d.current()
	if err != nil {
		return nil, "", err
	}
	opener, ok := inner.(storage.FileOpener)
	if !ok {
		return nil, "", storage.ErrUnsupportedStorage
	}
	return opener.Open(ctx, name, p)
}

func (d *dynamicStorageProvider) Write(ctx context.Context, name, p string, r io.Reader, size int64) error {
	inner, err := d.current()
	if err != nil {
		return err
	}
	writer, ok := inner.(storage.FileWriter)
	if !ok {
		return storage.ErrUnsupportedStorage
	}
	return writer.Write(ctx, name, p, r, size)
}

func (d *dynamicStorageProvider) Move(ctx context.Context, name, src, dst string) (bool, error) {
	inner, err := d.current()
	if err != nil {
		return false, err
	}
	t, ok := inner.(storage.FileTransferer)
	if !ok {
		return false, storage.ErrUnsupportedStorage
	}
	return t.Move(ctx, name, src, dst)
}

func (d *dynamicStorageProvider) Copy(ctx context.Context, name, src, dst string) (bool, error) {
	inner, err := d.current()
	if err != nil {
		return false, err
	}
	t, ok := inner.(storage.FileTransferer)
	if !ok {
		return false, storage.ErrUnsupportedStorage
	}
	return t.Copy(ctx, name, src, dst)
}

func (d *dynamicStorageProvider) QRCode(context.Context, string) (any, string, error) {
	return nil, "该存储不支持扫码登录", nil
}

func (d *dynamicStorageProvider) AuthURL(context.Context, string) (any, string, error) {
	return nil, "该存储不支持 OAuth 授权", nil
}

func (d *dynamicStorageProvider) CheckLogin(context.Context, string, string, string) (any, string, error) {
	return nil, "该存储无需登录确认", nil
}

func (d *dynamicStorageProvider) SaveConfig(ctx context.Context, _ string, conf map[string]any) error {
	if p, err := d.build(conf); err == nil && p != nil {
		d.mu.Lock()
		d.inner = p
		d.mu.Unlock()
	}
	if d.onSave != nil {
		return d.onSave(ctx, conf)
	}
	return nil
}

func (d *dynamicStorageProvider) ResetConfig(ctx context.Context, _ string) error {
	d.mu.Lock()
	d.inner = nil
	d.mu.Unlock()
	if d.onSave != nil {
		return d.onSave(ctx, map[string]any{})
	}
	return nil
}

var _ storage.Provider = (*dynamicStorageProvider)(nil)
var _ storage.FileOpener = (*dynamicStorageProvider)(nil)
var _ storage.FileWriter = (*dynamicStorageProvider)(nil)
var _ storage.FileTransferer = (*dynamicStorageProvider)(nil)
var _ storage.AuthManager = (*dynamicStorageProvider)(nil)
