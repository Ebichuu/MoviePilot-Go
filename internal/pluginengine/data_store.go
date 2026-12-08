package pluginengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// DefaultDataSettingPrefix 是插件 KV 数据在系统设置表里的键前缀。
// 每个插件独占一条 JSON 对象记录，便于重置或卸载时一次清空。
const DefaultDataSettingPrefix = "PluginData:v1:"

// DataStore 为每个 Go 原生插件提供隔离的 KV 持久化存储，对应 V2 PluginDataOper。
type DataStore interface {
	Get(ctx context.Context, pluginID, key string, target any) (bool, error)
	Set(ctx context.Context, pluginID, key string, value any) error
	Delete(ctx context.Context, pluginID, key string) error
	DeleteAll(ctx context.Context, pluginID string) error
	List(ctx context.Context, pluginID string) (map[string]any, error)
}

// MemoryDataStore 是进程内插件 KV 存储，用于单测与无库运行。
type MemoryDataStore struct {
	mu   sync.RWMutex
	data map[string]map[string]json.RawMessage
}

// NewMemoryDataStore 创建空的内存 KV 存储。
func NewMemoryDataStore() *MemoryDataStore {
	return &MemoryDataStore{data: make(map[string]map[string]json.RawMessage)}
}

func (s *MemoryDataStore) Get(_ context.Context, pluginID, key string, target any) (bool, error) {
	if strings.TrimSpace(pluginID) == "" || strings.TrimSpace(key) == "" {
		return false, nil
	}
	s.mu.RLock()
	raw, ok := s.data[pluginID][key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if target == nil {
		return true, nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return false, fmt.Errorf("解码插件数据 %s/%s: %w", pluginID, key, err)
	}
	return true, nil
}

func (s *MemoryDataStore) Set(_ context.Context, pluginID, key string, value any) error {
	if strings.TrimSpace(pluginID) == "" || strings.TrimSpace(key) == "" {
		return errors.New("插件 ID 与数据键不能为空")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("编码插件数据 %s/%s: %w", pluginID, key, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, ok := s.data[pluginID]
	if !ok {
		bucket = make(map[string]json.RawMessage)
		s.data[pluginID] = bucket
	}
	bucket[key] = encoded
	return nil
}

func (s *MemoryDataStore) Delete(_ context.Context, pluginID, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bucket, ok := s.data[pluginID]; ok {
		delete(bucket, key)
	}
	return nil
}

func (s *MemoryDataStore) DeleteAll(_ context.Context, pluginID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, pluginID)
	return nil
}

func (s *MemoryDataStore) List(_ context.Context, pluginID string) (map[string]any, error) {
	s.mu.RLock()
	bucket := s.data[pluginID]
	copied := make(map[string]json.RawMessage, len(bucket))
	for k, v := range bucket {
		copied[k] = append(json.RawMessage(nil), v...)
	}
	s.mu.RUnlock()
	out := make(map[string]any, len(copied))
	for k, raw := range copied {
		var val any
		if err := json.Unmarshal(raw, &val); err != nil {
			continue
		}
		out[k] = val
	}
	return out, nil
}

type settingsDataStore struct {
	mu     sync.Mutex
	store  SettingsStore
	prefix string
}

// NewSettingsDataStore 用设置表实现持久化的插件 KV 存储。
func NewSettingsDataStore(store SettingsStore, prefix string) (DataStore, error) {
	if store == nil {
		return nil, errors.New("设置存储未提供")
	}
	if strings.TrimSpace(prefix) == "" {
		prefix = DefaultDataSettingPrefix
	}
	return &settingsDataStore{store: store, prefix: prefix}, nil
}

func (s *settingsDataStore) loadBucket(ctx context.Context, pluginID string) (map[string]json.RawMessage, error) {
	bucket := make(map[string]json.RawMessage)
	found, err := s.store.GetSetting(ctx, s.prefix+pluginID, &bucket)
	if err != nil {
		return nil, err
	}
	if !found || bucket == nil {
		return make(map[string]json.RawMessage), nil
	}
	return bucket, nil
}

func (s *settingsDataStore) Get(ctx context.Context, pluginID, key string, target any) (bool, error) {
	if strings.TrimSpace(pluginID) == "" || strings.TrimSpace(key) == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, err := s.loadBucket(ctx, pluginID)
	if err != nil {
		return false, err
	}
	raw, ok := bucket[key]
	if !ok {
		return false, nil
	}
	if target == nil {
		return true, nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return false, fmt.Errorf("解码插件数据 %s/%s: %w", pluginID, key, err)
	}
	return true, nil
}

func (s *settingsDataStore) Set(ctx context.Context, pluginID, key string, value any) error {
	if strings.TrimSpace(pluginID) == "" || strings.TrimSpace(key) == "" {
		return errors.New("插件 ID 与数据键不能为空")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("编码插件数据 %s/%s: %w", pluginID, key, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, err := s.loadBucket(ctx, pluginID)
	if err != nil {
		return err
	}
	bucket[key] = encoded
	return s.store.SetSetting(ctx, s.prefix+pluginID, bucket, false)
}

func (s *settingsDataStore) Delete(ctx context.Context, pluginID, key string) error {
	if strings.TrimSpace(pluginID) == "" || strings.TrimSpace(key) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, err := s.loadBucket(ctx, pluginID)
	if err != nil {
		return err
	}
	if _, exists := bucket[key]; !exists {
		return nil
	}
	delete(bucket, key)
	return s.store.SetSetting(ctx, s.prefix+pluginID, bucket, false)
}

func (s *settingsDataStore) DeleteAll(ctx context.Context, pluginID string) error {
	if strings.TrimSpace(pluginID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.SetSetting(ctx, s.prefix+pluginID, map[string]json.RawMessage{}, false)
}

func (s *settingsDataStore) List(ctx context.Context, pluginID string) (map[string]any, error) {
	if strings.TrimSpace(pluginID) == "" {
		return map[string]any{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, err := s.loadBucket(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(bucket))
	for k, raw := range bucket {
		var val any
		if err := json.Unmarshal(raw, &val); err != nil {
			continue
		}
		out[k] = val
	}
	return out, nil
}
