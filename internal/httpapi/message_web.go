package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxIncomingMessageBytes int64 = 2 << 20

// WebMessageItem aligns with V2 Message.to_dict() returned by GET /message/web.
type WebMessageItem struct {
	ID      int64           `json:"id"`
	Channel string          `json:"channel"`
	Source  *string         `json:"source"`
	MType   *string         `json:"mtype"`
	Title   *string         `json:"title"`
	Text    *string         `json:"text"`
	Image   *string         `json:"image"`
	Link    *string         `json:"link"`
	UserID  *string         `json:"userid"`
	RegTime string          `json:"reg_time"`
	Action  int             `json:"action"`
	Note    json.RawMessage `json:"note"`
}

// IncomingMessageRecord captures a received user message (action=0) from Web or Telegram.
type IncomingMessageRecord struct {
	Channel  string
	Source   string
	UserID   string
	Username string
	Text     string
	Images   []string
	Action   int
}

type webMessageStore interface {
	ListWebMessages(ctx context.Context, page, count int) ([]WebMessageItem, error)
	RecordIncomingMessage(ctx context.Context, msg IncomingMessageRecord) error
}

// listWebMessages implements V2 GET /api/v1/message/web (app/api/endpoints/message.py:151-169).
func (d Dependencies) listWebMessages(w http.ResponseWriter, r *http.Request) {
	page, count, err := notificationHistoryPage(r)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "消息分页参数无效")
		return
	}
	if store := d.webMessageStore(); store != nil {
		items, err := store.ListWebMessages(r.Context(), page, count)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "获取WEB消息列表失败")
			return
		}
		if items == nil {
			items = []WebMessageItem{}
		}
		writeJSON(w, http.StatusOK, items)
		return
	}
	if store := d.notificationHistoryStore(); store != nil {
		events, err := store.ListNotificationHistory(r.Context(), page, count)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "获取WEB消息列表失败")
			return
		}
		location := d.Config.Location
		if location == nil {
			location = time.Local
		}
		items := make([]WebMessageItem, 0, len(events))
		for _, event := range events {
			v2Item, projErr := event.V2(location)
			if projErr != nil {
				continue
			}
			items = append(items, WebMessageItem{
				ID:      v2Item.ID,
				Channel: v2Item.Channel,
				Source:  v2Item.Source,
				MType:   v2Item.MType,
				Title:   v2Item.Title,
				Text:    v2Item.Text,
				Image:   v2Item.Image,
				Link:    v2Item.Link,
				UserID:  v2Item.UserID,
				RegTime: v2Item.RegTime,
				Action:  v2Item.Action,
				Note:    v2Item.Note,
			})
		}
		writeJSON(w, http.StatusOK, items)
		return
	}
	writeJSON(w, http.StatusOK, []WebMessageItem{})
}

// postWebMessage implements V2 POST /api/v1/message/web (app/api/endpoints/message.py:112-148).
func (d Dependencies) postWebMessage(w http.ResponseWriter, r *http.Request) {
	user, ok := d.authorizedUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "未认证")
		return
	}
	text := r.URL.Query().Get("text")
	var images []string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "application/json") && r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxIncomingMessageBytes))
		if err == nil && len(raw) > 0 {
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil && payload != nil {
				if v, exists := payload["text"]; exists && v != nil {
					if s, ok := v.(string); ok {
						text = s
					} else {
						text = fmt.Sprint(v)
					}
				}
				if rawImgs, exists := payload["images"]; exists && rawImgs != nil {
					switch typed := rawImgs.(type) {
					case []any:
						for _, elem := range typed {
							if s := strings.TrimSpace(fmt.Sprint(elem)); s != "" {
								images = append(images, s)
							}
						}
					case string:
						if s := strings.TrimSpace(typed); s != "" {
							images = append(images, s)
						}
					}
				}
				if img, exists := payload["image"]; exists && img != nil {
					if s := strings.TrimSpace(fmt.Sprint(img)); s != "" {
						images = append(images, s)
					}
				}
			}
		}
	}

	rec := IncomingMessageRecord{
		Channel:  "Web",
		Source:   user.Username,
		UserID:   user.Username,
		Username: user.Username,
		Text:     strings.TrimSpace(text),
		Images:   images,
		Action:   0,
	}
	if store := d.webMessageStore(); store != nil && rec.Text != "" && !strings.HasPrefix(rec.Text, "CALLBACK:") {
		_ = store.RecordIncomingMessage(r.Context(), rec)
	}
	if d.PublishEvent != nil {
		d.PublishEvent("message.action", user.Username, map[string]any{
			"channel":  rec.Channel,
			"source":   rec.Source,
			"userid":   rec.UserID,
			"username": rec.Username,
			"text":     rec.Text,
		})
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

// verifyIncomingMessage implements V2 GET /api/v1/message/ (app/api/endpoints/message.py:263-282).
func (d Dependencies) verifyIncomingMessage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if strings.TrimSpace(q.Get("echostr")) != "" &&
		strings.TrimSpace(q.Get("msg_signature")) != "" &&
		strings.TrimSpace(q.Get("timestamp")) != "" &&
		strings.TrimSpace(q.Get("nonce")) != "" {
		// WeChat callback verification is an excluded third-party channel.
		writeJSON(w, http.StatusOK, "未找到对应的消息配置")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "OK"})
}

// handleIncomingMessage implements V2 POST /api/v1/message/ (app/api/endpoints/message.py:72-109),
// scoped to Telegram Bot webhook updates and callbacks.
func (d Dependencies) handleIncomingMessage(w http.ResponseWriter, r *http.Request) {
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(io.LimitReader(r.Body, maxIncomingMessageBytes))
	}
	if rec, ok := parseTelegramWebhookUpdate(raw, source); ok {
		if store := d.webMessageStore(); store != nil && rec.Text != "" && !strings.HasPrefix(rec.Text, "CALLBACK:") {
			_ = store.RecordIncomingMessage(r.Context(), rec)
		}
		if d.PublishEvent != nil {
			d.PublishEvent("message.action", rec.Username, map[string]any{
				"channel":  rec.Channel,
				"source":   rec.Source,
				"userid":   rec.UserID,
				"username": rec.Username,
				"text":     rec.Text,
			})
		}
	}
	writeJSON(w, http.StatusOK, Response{Success: true})
}

func (d Dependencies) webMessageStore() webMessageStore {
	if s, ok := any(d.NotificationHistory).(webMessageStore); ok && s != nil {
		return s
	}
	if d.Store != nil {
		if s, ok := any(d.Store).(webMessageStore); ok && s != nil {
			return s
		}
	}
	return nil
}

// parseTelegramWebhookUpdate parses V2 TelegramModule.message_parser JSON payloads
// (ordinary message updates and inline-keyboard callback_query updates).
func parseTelegramWebhookUpdate(raw []byte, source string) (IncomingMessageRecord, bool) {
	if len(raw) == 0 {
		return IncomingMessageRecord{}, false
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return IncomingMessageRecord{}, false
	}

	if cb := mapField(payload, "callback_query"); cb != nil {
		data := strings.TrimSpace(stringField(cb, "data"))
		from := mapField(cb, "from")
		userID := stringField(from, "id")
		username := stringField(from, "username")
		if username == "" {
			username = userID
		}
		if userID == "" || data == "" {
			return IncomingMessageRecord{}, false
		}
		return IncomingMessageRecord{
			Channel:  "Telegram",
			Source:   source,
			UserID:   userID,
			Username: username,
			Text:     "CALLBACK:" + data,
			Action:   0,
		}, true
	}

	msg := mapField(payload, "message")
	if msg == nil {
		msg = mapField(payload, "edited_message")
	}
	if msg == nil {
		return IncomingMessageRecord{}, false
	}
	text := strings.TrimSpace(stringField(msg, "text"))
	if text == "" {
		text = strings.TrimSpace(stringField(msg, "caption"))
	}
	from := mapField(msg, "from")
	chat := mapField(msg, "chat")
	userID := stringField(from, "id")
	if userID == "" {
		userID = stringField(chat, "id")
	}
	username := stringField(from, "username")
	if username == "" {
		username = stringField(chat, "username")
	}
	if username == "" {
		username = userID
	}
	if userID == "" || text == "" {
		return IncomingMessageRecord{}, false
	}
	return IncomingMessageRecord{
		Channel:  "Telegram",
		Source:   source,
		UserID:   userID,
		Username: username,
		Text:     text,
		Action:   0,
	}, true
}
