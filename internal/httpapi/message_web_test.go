package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/auth"
	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/notificationhistory"
)

type fakeWebMessageStore struct {
	notificationHistoryStoreFake
	items    []WebMessageItem
	recorded []IncomingMessageRecord
}

func (s *fakeWebMessageStore) ListWebMessages(_ context.Context, page, count int) ([]WebMessageItem, error) {
	start := (page - 1) * count
	if start >= len(s.items) {
		return []WebMessageItem{}, nil
	}
	end := min(start+count, len(s.items))
	return append([]WebMessageItem(nil), s.items[start:end]...), nil
}

func (s *fakeWebMessageStore) RecordIncomingMessage(_ context.Context, msg IncomingMessageRecord) error {
	s.recorded = append(s.recorded, msg)
	text := msg.Text
	src := msg.Source
	uid := msg.UserID
	s.items = append([]WebMessageItem{{
		ID:      int64(len(s.items) + 1),
		Channel: msg.Channel,
		Source:  &src,
		Text:    &text,
		UserID:  &uid,
		RegTime: "2026-01-10 12:00:00",
		Action:  msg.Action,
		Note:    json.RawMessage(`{}`),
	}}, s.items...)
	return nil
}

type fakeWebPushRuntime struct {
	subs []database.WebPushSubscription
}

func (f *fakeWebPushRuntime) UpsertWebPushSubscription(_ context.Context, sub database.WebPushSubscription) error {
	f.subs = append(f.subs, sub)
	return nil
}

func (f *fakeWebPushRuntime) SendWebPush(_ context.Context, _, _, _ string) error {
	return nil
}

func TestMessageWebAndTelegramWebhookRoutes(t *testing.T) {
	t.Parallel()

	store := &fakeWebMessageStore{}
	wp := &fakeWebPushRuntime{}
	var published []map[string]any

	authSvc := auth.NewService(nil, "msg-web-jwt-secret", "msg-web-res-secret", time.Hour)
	admin := auth.User{ID: 1, Username: "admin", SuperUser: true}
	token, err := authSvc.AccessToken(admin)
	if err != nil {
		t.Fatal(err)
	}

	router := NewRouter(Dependencies{
		Auth:                authSvc,
		Users:               fakeUserLookup{user: admin},
		NotificationHistory: store,
		WebPush:             wp,
		Config: config.Config{
			APIToken:          "msg-api-token-1234",
			BootstrapUsername: "admin",
			MaxRequestBody:    1 << 20,
			FrontendDir:       t.TempDir(),
			Location:          time.UTC,
		},
		PublishEvent: func(eventType, _ string, payload map[string]any) {
			cp := map[string]any{"_type": eventType}
			for k, v := range payload {
				cp[k] = v
			}
			published = append(published, cp)
		},
	})

	// 1. GET /api/v1/message/ returns {"status":"OK"} with API token.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/message/?token=msg-api-token-1234", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"OK"}` {
		t.Fatalf("GET /message/ = %d %s", rec.Code, rec.Body.String())
	}

	// 2. POST /api/v1/message/ parses Telegram message with numeric user ID without scientific notation.
	tgBody := `{"update_id":1,"message":{"message_id":9,"from":{"id":987654321,"username":"tgadmin"},"chat":{"id":987654321},"text":"/ping"}}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/message/?token=msg-api-token-1234&source=HomeTG", strings.NewReader(tgBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /message/ = %d %s", rec.Code, rec.Body.String())
	}
	if len(store.recorded) != 1 || store.recorded[0].UserID != "987654321" || store.recorded[0].Channel != "Telegram" {
		t.Fatalf("recorded = %+v", store.recorded)
	}

	// 3. POST /api/v1/message/web (JSON & query) + GET /api/v1/message/web.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/message/web", strings.NewReader(`{"text":"web msg"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /message/web = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/message/web?page=1&count=10", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /message/web = %d %s", rec.Code, rec.Body.String())
	}
	var listed []WebMessageItem
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed) != 2 {
		t.Fatalf("listed web messages = %d %s (err=%v)", len(listed), rec.Body.String(), err)
	}

	// 4. WebPush subscribe uses d.WebPush when d.Store is nil (no nil-pointer panic).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/message/webpush/subscribe",
		strings.NewReader(`{"endpoint":"http://127.0.0.1/push/1","keys":{"p256dh":"k1","auth":"a1"}}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(wp.subs) != 1 {
		t.Fatalf("POST /message/webpush/subscribe = %d %s (subs=%d)", rec.Code, rec.Body.String(), len(wp.subs))
	}

	// 5. Emby form-urlencoded `data=<JSON>` webhook payload parses cleanly and emits event.
	embyForm := url.Values{"data": {`{"Event":"playback.start","User":{"Name":"alice"},"Item":{"Type":"Movie","Name":"Dune"}}`}}.Encode()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook/?token=msg-api-token-1234&source=HomeEmby", strings.NewReader(embyForm))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /webhook/ form data = %d %s", rec.Code, rec.Body.String())
	}
	foundEmbyEvent := false
	for _, ev := range published {
		if ev["_type"] == "webhook.message" && ev["source"] == "emby" && ev["server_name"] == "HomeEmby" {
			foundEmbyEvent = true
		}
	}
	if !foundEmbyEvent {
		t.Fatalf("expected emby webhook.message event in %+v", published)
	}

	// 6. Empty webhook body returns HTTP 200 success=true (matching V2).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook/?token=msg-api-token-1234", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var resp Response
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || !resp.Success {
		t.Fatalf("POST /webhook/ empty = %d %s", rec.Code, rec.Body.String())
	}

	// Ensure unused import guard isn't needed.
	_ = notificationhistory.ScopeAll
}
