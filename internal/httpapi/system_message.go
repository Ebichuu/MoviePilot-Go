package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	maxPendingSystemMessages = 128
	maxRecentMessageDedup    = 500
	systemMessageDedupTTL    = 60 * time.Second
	subscriberBufferSize     = 32
)

// SystemMessage 对齐 V2 `MessageHelper` 与前端顶部消息中心 SSE 载荷结构。
type SystemMessage struct {
	Type   string `json:"type"`
	MType  string `json:"mtype,omitempty"`
	Title  string `json:"title,omitempty"`
	Text   string `json:"text"`
	Image  string `json:"image,omitempty"`
	Link   string `json:"link,omitempty"`
	Date   string `json:"date"`
	Action int    `json:"action,omitempty"`
	Note   any    `json:"note,omitempty"`
}

// SystemMessageHub 负责系统、插件与业务通知的 60 秒去重、离线缓冲与多端 SSE 实时广播。
type SystemMessageHub struct {
	mu          sync.Mutex
	nextID      uint64
	subscribers map[uint64]chan string
	pending     []string
	recent      map[string]time.Time
	location    *time.Location
	now         func() time.Time
}

// NewSystemMessageHub 创建系统实时消息总线。
func NewSystemMessageHub() *SystemMessageHub {
	return &SystemMessageHub{
		subscribers: make(map[uint64]chan string),
		recent:      make(map[string]time.Time),
		location:    time.Local,
		now:         time.Now,
	}
}

// SetLocation 配置消息时间戳时区。
func (h *SystemMessageHub) SetLocation(loc *time.Location) {
	if h == nil || loc == nil {
		return
	}
	h.mu.Lock()
	h.location = loc
	h.mu.Unlock()
}

// Put 按 V2 `MessageHelper.put(message, role, title, note)` 语义推入一条系统或插件消息。
func (h *SystemMessageHub) Put(role, title, text string, note any) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "system"
	}
	if role != "system" && role != "plugin" && role != "notification" {
		return false
	}
	return h.Publish(SystemMessage{
		Type:  role,
		Title: strings.TrimSpace(title),
		Text:  strings.TrimSpace(text),
		Note:  note,
	})
}

// Publish 校验、去重并广播一条结构化实时消息。
func (h *SystemMessageHub) Publish(msg SystemMessage) bool {
	if h == nil {
		return false
	}
	msg.Type = strings.ToLower(strings.TrimSpace(msg.Type))
	if msg.Type == "" {
		msg.Type = "system"
	}
	msg.Title = strings.TrimSpace(msg.Title)
	msg.Text = strings.TrimSpace(msg.Text)
	if msg.Title == "" && msg.Text == "" {
		return false
	}
	if msg.Type == "plugin" && msg.Title == "" {
		msg.Title = "插件通知"
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	nowFn := h.now
	if nowFn == nil {
		nowFn = time.Now
	}
	loc := h.location
	if loc == nil {
		loc = time.Local
	}
	now := nowFn().In(loc)
	if strings.TrimSpace(msg.Date) == "" {
		msg.Date = now.Format("2006-01-02 15:04:05")
	}

	h.pruneRecentLocked(now)
	dedupKey := buildSystemMessageDedupKey(msg, now)
	if exp, exists := h.recent[dedupKey]; exists && now.Before(exp) {
		return false
	}
	if len(h.recent) >= maxRecentMessageDedup {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range h.recent {
			if oldestKey == "" || v.Before(oldestTime) {
				oldestKey = k
				oldestTime = v
			}
		}
		if oldestKey != "" {
			delete(h.recent, oldestKey)
		}
	}
	h.recent[dedupKey] = now.Add(systemMessageDedupTTL)

	encoded, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	payload := string(encoded)

	if len(h.subscribers) == 0 {
		if len(h.pending) >= maxPendingSystemMessages {
			copy(h.pending, h.pending[1:])
			h.pending[len(h.pending)-1] = payload
		} else {
			h.pending = append(h.pending, payload)
		}
		return true
	}

	for _, ch := range h.subscribers {
		select {
		case ch <- payload:
		default:
			// 慢消费者满了时丢弃最旧一条再推入最新消息，避免阻塞业务线程。
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- payload:
			default:
			}
		}
	}
	return true
}

func (h *SystemMessageHub) pruneRecentLocked(now time.Time) {
	for k, exp := range h.recent {
		if !now.Before(exp) {
			delete(h.recent, k)
		}
	}
}

func buildSystemMessageDedupKey(msg SystemMessage, now time.Time) string {
	notePart := ""
	if msg.Note != nil {
		if raw, err := json.Marshal(msg.Note); err == nil {
			notePart = string(raw)
		}
	}
	return msg.Type + "|" + msg.MType + "|" + msg.Title + "|" + msg.Text + "|" + notePart + "|" + now.Format("2006-01-02 15:04")
}

func (h *SystemMessageHub) subscribe() (<-chan string, []string, func()) {
	if h == nil {
		ch := make(chan string)
		return ch, nil, func() {}
	}
	ch := make(chan string, subscriberBufferSize)
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	if h.subscribers == nil {
		h.subscribers = make(map[uint64]chan string)
	}
	h.subscribers[id] = ch
	var backlog []string
	if len(h.pending) > 0 {
		backlog = make([]string, len(h.pending))
		copy(backlog, h.pending)
		h.pending = nil
	}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subscribers, id)
			h.mu.Unlock()
		})
	}
	return ch, backlog, unsub
}

// systemMessage 对应 V2 `GET /api/v1/system/message?role=system|notification`：
// 通过 SSE 实时推送系统/插件/业务通知，空闲时每 3 秒输出空帧保活。
func (d Dependencies) systemMessage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	writeFrame := func(payload string) bool {
		if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	ch, backlog, unsub := d.SystemMessages.subscribe()
	defer unsub()

	if len(backlog) > 0 {
		for _, item := range backlog {
			if !writeFrame(item) {
				return
			}
		}
	} else {
		if !writeFrame("") {
			return
		}
	}

	ticker := time.NewTicker(systemMessagePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case payload := <-ch:
			if !writeFrame(payload) {
				return
			}
		case <-ticker.C:
			if !writeFrame("") {
				return
			}
		}
	}
}
