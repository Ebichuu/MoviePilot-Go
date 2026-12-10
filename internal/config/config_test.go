package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadDefaultsAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "app.env")
	content := "APP_DOMAIN=https://from-file.example\nMOVIEPILOT_HTTP_ADDR=:4000\nSUBSCRIBE_RSS_INTERVAL=15\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write app.env: %v", err)
	}

	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("MOVIEPILOT_ENV", "development")
	t.Setenv("MOVIEPILOT_HTTP_ADDR", ":5000")
	t.Setenv("MOVIEPILOT_TIMEZONE", "")
	t.Setenv("TZ", "")
	// 空值应视为未设置，不遮盖 app.env 中的 APP_DOMAIN。
	t.Setenv("APP_DOMAIN", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.HTTPAddr != ":5000" {
		t.Fatalf("HTTPAddr = %q, want :5000", cfg.HTTPAddr)
	}
	if cfg.AppDomain != "https://from-file.example" {
		t.Fatalf("AppDomain = %q, want https://from-file.example", cfg.AppDomain)
	}
	if cfg.SubscribeRSSInterval != 15*time.Minute {
		t.Fatalf("SubscribeRSSInterval = %v, want 15m", cfg.SubscribeRSSInterval)
	}
	if cfg.Location == nil || cfg.Location.String() != "Asia/Shanghai" {
		t.Fatalf("Location = %v, want Asia/Shanghai", cfg.Location)
	}
	if cfg.JWTSecret == "" || cfg.ResourceSecret == "" || len(cfg.MasterKey) < 16 {
		t.Fatal("development defaults must populate runtime secrets")
	}
	if cfg.DownloaderTimeout != 60*time.Second {
		t.Fatalf("DownloaderTimeout = %v, want 60s", cfg.DownloaderTimeout)
	}
	if cfg.MetadataTimeout != 15*time.Second || cfg.MetadataCacheTTL != 24*time.Hour {
		t.Fatalf("MetadataTimeout=%v MetadataCacheTTL=%v, want 15s/24h", cfg.MetadataTimeout, cfg.MetadataCacheTTL)
	}
	if cfg.MetadataMinInterval != 0 || cfg.MetadataMaxBackoff != 0 {
		t.Fatalf("MetadataMinInterval=%v MetadataMaxBackoff=%v, want 0/0", cfg.MetadataMinInterval, cfg.MetadataMaxBackoff)
	}
	if cfg.AccessTokenLifetime != 8*24*time.Hour || !cfg.SiteMessage {
		t.Fatalf("AccessTokenLifetime=%v SiteMessage=%v, want 192h/true", cfg.AccessTokenLifetime, cfg.SiteMessage)
	}
}

func TestLoadProductionRequiresSecrets(t *testing.T) {
	t.Setenv("CONFIG_DIR", t.TempDir())
	t.Setenv("MOVIEPILOT_ENV", "production")
	t.Setenv("MOVIEPILOT_DATABASE_URL", "")
	t.Setenv("MOVIEPILOT_JWT_SECRET", "")
	t.Setenv("MOVIEPILOT_RESOURCE_SECRET", "")
	t.Setenv("MOVIEPILOT_MASTER_KEY", "")
	t.Setenv("MOVIEPILOT_BOOTSTRAP_PASSWORD", "")

	if _, err := Load(); err == nil {
		t.Fatal("expected production Load() without secrets to fail")
	}
}

func TestDefaultEnvironmentIsProductionAndDevMasterKeyIsNotHardcoded(t *testing.T) {
	// Default (unset MOVIEPILOT_ENV) must be production and reject missing secrets.
	t.Setenv("CONFIG_DIR", t.TempDir())
	t.Setenv("MOVIEPILOT_ENV", "")
	t.Setenv("MOVIEPILOT_DATABASE_URL", "")
	t.Setenv("MOVIEPILOT_JWT_SECRET", "")
	t.Setenv("MOVIEPILOT_RESOURCE_SECRET", "")
	t.Setenv("MOVIEPILOT_MASTER_KEY", "")
	t.Setenv("MOVIEPILOT_BOOTSTRAP_PASSWORD", "")

	if _, err := Load(); err == nil {
		t.Fatal("expected unset MOVIEPILOT_ENV to default to production and require secrets")
	}

	// Explicit development mode generates unique random keys per config dir (never a hardcoded constant).
	dirA := t.TempDir()
	t.Setenv("MOVIEPILOT_ENV", "development")
	t.Setenv("CONFIG_DIR", dirA)
	cfgA1, err := Load()
	if err != nil {
		t.Fatalf("Load dev A1: %v", err)
	}
	cfgA2, err := Load()
	if err != nil {
		t.Fatalf("Load dev A2: %v", err)
	}
	if cfgA1.MasterKey != cfgA2.MasterKey {
		t.Fatalf("expected persisted dev master key across reloads in same dir")
	}

	dirB := t.TempDir()
	t.Setenv("CONFIG_DIR", dirB)
	cfgB, err := Load()
	if err != nil {
		t.Fatalf("Load dev B: %v", err)
	}
	if cfgA1.MasterKey == cfgB.MasterKey {
		t.Fatalf("expected distinct random dev master keys across fresh config dirs, got identical %q", cfgA1.MasterKey)
	}
}

func TestEnvironmentSettingsUpdateAndPersist(t *testing.T) {
	dir := t.TempDir()
	var gotRSS time.Duration
	settings := NewEnvironmentSettings(Config{
		ConfigDir:            dir,
		Location:             time.UTC,
		SubscribeRSSInterval: 30 * time.Minute,
	}, func(_ context.Context, interval time.Duration) error {
		gotRSS = interval
		return nil
	})

	results, err := settings.Update(context.Background(), map[string]any{
		"APP_DOMAIN":             "https://mp.example",
		"SUBSCRIBE_RSS_INTERVAL": json.Number("10"),
		"SITE_MESSAGE":           true,
		"MOVIEPILOT_MASTER_KEY":  "forbidden",
	})
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if !results["APP_DOMAIN"].Changed || !results["SUBSCRIBE_RSS_INTERVAL"].Changed || !results["SITE_MESSAGE"].Changed {
		t.Fatalf("unexpected results = %#v", results)
	}
	if !results["MOVIEPILOT_MASTER_KEY"].Failed {
		t.Fatalf("expected protected key to fail, got %#v", results["MOVIEPILOT_MASTER_KEY"])
	}
	if gotRSS != 10*time.Minute {
		t.Fatalf("rss callback = %v, want 10m", gotRSS)
	}
	if !settings.SiteMessagesEnabled() {
		t.Fatal("SiteMessagesEnabled() = false, want true")
	}

	persisted, err := loadEnvFile(filepath.Join(dir, "app.env"))
	if err != nil {
		t.Fatalf("loadEnvFile() error = %v", err)
	}
	if persisted["APP_DOMAIN"] != "https://mp.example" {
		t.Fatalf("persisted APP_DOMAIN = %q", persisted["APP_DOMAIN"])
	}
	if _, leaked := persisted["MOVIEPILOT_MASTER_KEY"]; leaked {
		t.Fatal("protected key must not be persisted to app.env")
	}
}

func TestEnvironmentSettingsPreservesTypesAcrossReload(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		ConfigDir:            dir,
		BootstrapUsername:    "admin",
		Location:             time.UTC,
		SubscribeRSSInterval: 30 * time.Minute,
	}
	settings := NewEnvironmentSettings(cfg, nil)

	initSnap := settings.Snapshot()
	if initSnap["SUPERUSER"] != "admin" || initSnap["DB_TYPE"] != "postgresql" || initSnap["SUBSCRIBE_MODE"] != "spider" {
		t.Fatalf("initial defaults = %#v", initSnap)
	}
	if ccLocal, ok := initSnap["COOKIECLOUD_ENABLE_LOCAL"].(bool); !ok || ccLocal {
		t.Fatalf("COOKIECLOUD_ENABLE_LOCAL = %#v (%T), want bool false", initSnap["COOKIECLOUD_ENABLE_LOCAL"], initSnap["COOKIECLOUD_ENABLE_LOCAL"])
	}
	if domains, ok := initSnap["SECURITY_IMAGE_DOMAINS"].([]string); !ok || len(domains) != 16 {
		t.Fatalf("SECURITY_IMAGE_DOMAINS = %#v (%T), want 16 V2 default domains", initSnap["SECURITY_IMAGE_DOMAINS"], initSnap["SECURITY_IMAGE_DOMAINS"])
	}

	results, err := settings.Update(context.Background(), map[string]any{
		"LOCAL_EXISTS_SEARCH":                false,
		"SUBSCRIBE_SEARCH":                   "false",
		"TMDB_SCRAP_ORIGINAL_IMAGE":          nil,
		"SUBSCRIBE_SEARCH_INTERVAL":          json.Number("24"),
		"LLM_TEMPERATURE":                    "0.7",
		"SECURITY_IMAGE_DOMAINS":             []any{"img.example.com", " cdn.example.com "},
		"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES": []any{},
		"SUBSCRIBE_MODE":                     "auto",
		"MOVIEPILOT_AUTO_UPDATE":             "release",
	})
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	for key, res := range results {
		if res.Failed {
			t.Fatalf("key %s unexpectedly failed: %#v", key, res)
		}
	}

	reloaded := NewEnvironmentSettings(cfg, nil)
	snap := reloaded.Snapshot()

	for _, boolKey := range []string{"LOCAL_EXISTS_SEARCH", "SUBSCRIBE_SEARCH", "TMDB_SCRAP_ORIGINAL_IMAGE", "COOKIECLOUD_ENABLE_LOCAL"} {
		v, ok := snap[boolKey].(bool)
		if !ok || v {
			t.Fatalf("reloaded %s = %#v (%T), want bool false", boolKey, snap[boolKey], snap[boolKey])
		}
	}
	if v, ok := snap["SUBSCRIBE_SEARCH_INTERVAL"].(int64); !ok || v != 24 {
		t.Fatalf("reloaded SUBSCRIBE_SEARCH_INTERVAL = %#v (%T), want int64(24)", snap["SUBSCRIBE_SEARCH_INTERVAL"], snap["SUBSCRIBE_SEARCH_INTERVAL"])
	}
	if v, ok := snap["LLM_TEMPERATURE"].(float64); !ok || v != 0.7 {
		t.Fatalf("reloaded LLM_TEMPERATURE = %#v (%T), want float64(0.7)", snap["LLM_TEMPERATURE"], snap["LLM_TEMPERATURE"])
	}
	if domains, ok := snap["SECURITY_IMAGE_DOMAINS"].([]string); !ok || len(domains) != 2 || domains[0] != "img.example.com" || domains[1] != "cdn.example.com" {
		t.Fatalf("reloaded SECURITY_IMAGE_DOMAINS = %#v (%T)", snap["SECURITY_IMAGE_DOMAINS"], snap["SECURITY_IMAGE_DOMAINS"])
	}
	if ranges, ok := snap["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"].([]string); !ok || len(ranges) != 0 {
		t.Fatalf("reloaded IMAGE_PROXY_ALLOWED_PRIVATE_RANGES = %#v (%T), want empty []string", snap["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"], snap["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"])
	}
	if snap["SUBSCRIBE_MODE"] != "spider" {
		t.Fatalf("reloaded SUBSCRIBE_MODE = %#v, want spider", snap["SUBSCRIBE_MODE"])
	}
	if snap["MOVIEPILOT_AUTO_UPDATE"] != "release" {
		t.Fatalf("reloaded MOVIEPILOT_AUTO_UPDATE = %#v, want release", snap["MOVIEPILOT_AUTO_UPDATE"])
	}
}

func TestEnvironmentSettingsInvalidIntResetsToV2Default(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		ConfigDir: dir,
		Location:  time.UTC,
	}
	settings := NewEnvironmentSettings(cfg, nil)

	results, err := settings.Update(context.Background(), map[string]any{
		"TRANSFER_THREADS": "not-an-int",
	})
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	res := results["TRANSFER_THREADS"]
	if res.Failed || !res.Changed {
		t.Fatalf("TRANSFER_THREADS result = %#v, want Changed=true Failed=false", res)
	}
	wantMsg := "配置项 'TRANSFER_THREADS' 的值 'not-an-int' 无效，已替换为 '1'"
	if res.Message != wantMsg {
		t.Fatalf("TRANSFER_THREADS message = %q, want %q", res.Message, wantMsg)
	}
	if got := settings.Snapshot()["TRANSFER_THREADS"]; got != int64(1) {
		t.Fatalf("snapshot TRANSFER_THREADS = %#v, want int64(1)", got)
	}
	reloaded := NewEnvironmentSettings(cfg, nil)
	if got := reloaded.Snapshot()["TRANSFER_THREADS"]; got != int64(1) {
		t.Fatalf("reloaded TRANSFER_THREADS = %#v, want int64(1)", got)
	}
}
