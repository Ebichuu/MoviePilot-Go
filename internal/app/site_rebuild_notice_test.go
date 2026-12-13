package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/httpapi"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationhistory"
)

type fakeSiteRebuildNoticeStore struct {
	settings  map[string][]byte
	published []notificationhistory.Plan
	pubErr    error
}

func (f *fakeSiteRebuildNoticeStore) GetSetting(_ context.Context, key string, target any) (bool, error) {
	raw, ok := f.settings[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return false, err
	}
	return true, nil
}

func (f *fakeSiteRebuildNoticeStore) SetSetting(_ context.Context, key string, value any, _ bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if f.settings == nil {
		f.settings = make(map[string][]byte)
	}
	f.settings[key] = raw
	return nil
}

func (f *fakeSiteRebuildNoticeStore) PublishNotificationHistory(_ context.Context, plan notificationhistory.Plan) (bool, error) {
	if f.pubErr != nil {
		return false, f.pubErr
	}
	f.published = append(f.published, plan)
	return true, nil
}

func TestPublishSiteRebuildNoticePersistsHistoryAndClearsPending(t *testing.T) {
	t.Parallel()

	raw, _ := json.Marshal(map[string]any{
		"pending": true,
		"title":   "站点模块已重建",
		"message": "站点已重建，请重新添加站点",
	})
	store := &fakeSiteRebuildNoticeStore{
		settings: map[string][]byte{
			siteRebuildNoticeSettingKey: raw,
		},
	}
	hub := httpapi.NewSystemMessageHub()

	publishSiteRebuildNoticeIfPending(context.Background(), store, hub, nil)

	if len(store.published) != 1 {
		t.Fatalf("expected 1 persisted notification event, got %d", len(store.published))
	}
	ev := store.published[0]
	if !ev.Valid() || ev.PublishedAt == nil {
		t.Fatalf("persisted plan must be valid and published: %+v", ev)
	}
	if ev.EventKey != siteRebuildNoticeEventKey {
		t.Fatalf("event_key = %q, want %q", ev.EventKey, siteRebuildNoticeEventKey)
	}
	if ev.Image != nil {
		t.Fatalf("system rebuild notice should have nil image, got %v", *ev.Image)
	}
	if ev.Title == nil || *ev.Title != "站点模块已重建" || ev.Text == nil || *ev.Text != "站点已重建，请重新添加站点" {
		t.Fatalf("unexpected title/text: %+v", ev)
	}

	// Pending 应已被清零，再次调用不重复写入。
	var after struct {
		Pending bool `json:"pending"`
	}
	found, err := store.GetSetting(context.Background(), siteRebuildNoticeSettingKey, &after)
	if err != nil || !found || after.Pending {
		t.Fatalf("expected pending cleared, found=%v err=%v pending=%v", found, err, after.Pending)
	}
	publishSiteRebuildNoticeIfPending(context.Background(), store, hub, nil)
	if len(store.published) != 1 {
		t.Fatalf("second call should be a no-op, got %d events", len(store.published))
	}
}

func TestPublishSiteRebuildNoticeKeepsPendingWhenHistoryWriteFails(t *testing.T) {
	t.Parallel()

	raw, _ := json.Marshal(map[string]any{
		"pending": true,
	})
	store := &fakeSiteRebuildNoticeStore{
		settings: map[string][]byte{
			siteRebuildNoticeSettingKey: raw,
		},
		pubErr: errors.New("db unavailable"),
	}

	publishSiteRebuildNoticeIfPending(context.Background(), store, nil, nil)

	var after struct {
		Pending bool `json:"pending"`
	}
	found, err := store.GetSetting(context.Background(), siteRebuildNoticeSettingKey, &after)
	if err != nil || !found || !after.Pending {
		t.Fatalf("pending should remain true when persistence fails, found=%v err=%v pending=%v", found, err, after.Pending)
	}
}
