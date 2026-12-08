package telegrambot

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Media interaction actions, mirroring the V2 _resolve_action results.
const (
	ActionSubscribe   = "Subscribe"
	ActionReSubscribe = "ReSubscribe"
	ActionSearch      = "Search"
	ActionReSearch    = "ReSearch"
)

// InteractionPhase is the state of a pending media interaction.
type InteractionPhase string

const (
	PhaseMedia       InteractionPhase = "media"
	PhaseTorrent     InteractionPhase = "torrent"
	PhaseDownloadDir InteractionPhase = "download-dir"
)

// Callback actions carried by the media:<rid>:<action>[:<index>] protocol.
const (
	CallbackActionSelect      = "select"
	CallbackActionDownload    = "download"
	CallbackActionDownloadDir = "download-dir"
	CallbackActionPagePrev    = "page-prev"
	CallbackActionPageNext    = "page-next"
)

// Pending download modes used while the download-dir phase is active.
const (
	DownloadModeSingle = "single"
	DownloadModeAuto   = "auto"
)

const (
	// PageSize is the number of list items rendered per page (Telegram: 8).
	PageSize = 8
	// MaxButtonsPerRow is the maximum number of inline buttons in one row.
	MaxButtonsPerRow = 4
	// DefaultInteractionTTL is the lazy expiry window of a pending interaction.
	DefaultInteractionTTL = 24 * time.Hour
	// RequestIDLength is the number of hex characters in a request id.
	RequestIDLength = 12
	// callbackEnvelope is the fixed prefix the Telegram adapter adds to callbacks.
	callbackEnvelope = "CALLBACK:"
)

var (
	legacyCallbackPattern = regexp.MustCompile(`^(select|download)_(\d+)$`)
	seasonEpisodePattern  = regexp.MustCompile(`(?i)\bS\d{1,2}(?:E\d{1,3})?\b`)
	cnSeasonEpisode       = regexp.MustCompile(`第[一二三四五六七八九十百零〇\d]+[季集话話]`)
	yearPattern           = regexp.MustCompile(`(?:19|20)\d{2}`)
)

// chatUtterances is a small stop-list of obvious chat lines that must never be
// treated as a media title (V2 StringUtils.is_media_title_like).
var chatUtterances = map[string]struct{}{
	"你好": {}, "您好": {}, "大家好": {}, "谢谢": {}, "多谢": {}, "感谢": {},
	"在吗": {}, "在么": {}, "在不在": {}, "嗨": {}, "哈喽": {}, "早上好": {},
	"晚上好": {}, "晚安": {}, "好的": {}, "好": {}, "收到": {}, "测试": {},
	"hi": {}, "hello": {}, "hey": {}, "test": {}, "ok": {}, "okay": {},
	"thanks": {}, "ping": {},
}

// ClassifyMediaAction maps a text message to a media action and its keyword.
//
// Order is fixed (V2 _resolve_action): 订阅 > 洗版 > 搜索|下载 > link / non-title
// (returns an empty action) > Search.
func ClassifyMediaAction(text string) (action string, keyword string) {
	trimmed := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(trimmed, "订阅"):
		return ActionSubscribe, stripActionPrefix(trimmed, "订阅")
	case strings.HasPrefix(trimmed, "洗版"):
		return ActionReSubscribe, stripActionPrefix(trimmed, "洗版")
	case strings.HasPrefix(trimmed, "搜索"):
		return ActionReSearch, stripActionPrefix(trimmed, "搜索")
	case strings.HasPrefix(trimmed, "下载"):
		return ActionReSearch, stripActionPrefix(trimmed, "下载")
	}
	if IsMediaLink(trimmed) {
		return "", trimmed
	}
	if !IsMediaTitleLike(trimmed) {
		return "", trimmed
	}
	return ActionSearch, trimmed
}

// stripActionPrefix cuts the verb and any `:：`/whitespace separators after it.
func stripActionPrefix(text, prefix string) string {
	return strings.TrimLeft(strings.TrimPrefix(text, prefix), ":： \t\r\n")
}

// IsMediaLink reports whether the text is a URL or magnet link.
func IsMediaLink(text string) bool {
	return strings.Contains(text, "://") || strings.Contains(text, "magnet:?")
}

// IsMediaTitleLike reports whether the text plausibly names a media title.
// Season/episode/year noise is stripped before the length check, so pure
// punctuation, one-character snippets and chat lines are rejected.
func IsMediaTitleLike(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || IsMediaLink(trimmed) {
		return false
	}
	if _, ok := chatUtterances[strings.ToLower(strings.TrimRight(trimmed, "。．.!！~～,，"))]; ok {
		return false
	}
	core := seasonEpisodePattern.ReplaceAllString(trimmed, "")
	core = cnSeasonEpisode.ReplaceAllString(core, "")
	core = yearPattern.ReplaceAllString(core, "")
	var significant int
	for _, r := range core {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			significant++
		}
	}
	return significant >= 2
}

// MediaCandidate is one selectable media row.
type MediaCandidate struct {
	Title  string
	Year   string
	Type   string
	TMDBID int
	Season int
}

// TorrentCandidate is one selectable resource row.
type TorrentCandidate struct {
	Title     string
	Site      string
	Size      string
	Seeders   int
	URL       string
	Enclosure string
}

// DownloadDirCandidate is one selectable download directory row.
type DownloadDirCandidate struct {
	Name          string
	Path          string
	MediaType     string
	MediaCategory string
	Priority      int
	Auto          bool
}

// PendingInteraction is the in-memory state of one user's media interaction.
type PendingInteraction struct {
	RequestID string
	UserID    int64
	ChatID    int64
	Action    string
	Keyword   string
	Phase     InteractionPhase
	Page      int
	Title     string

	CurrentMedia *MediaCandidate
	Medias       []MediaCandidate
	Torrents     []TorrentCandidate
	DownloadDirs []DownloadDirCandidate

	PendingDownloadMode string
	PendingTorrentIndex int
	PendingTorrentPage  int

	CreatedAt time.Time
}

// MediaCallback is the parsed form of a media callback payload.
type MediaCallback struct {
	RequestID string
	Action    string
	Index     int
}

// ParseMediaCallback parses both the media:<rid>:<action>[:<index>] protocol and
// the legacy select_<n> / download_<n> / page_p / page_n forms. The CALLBACK:
// envelope is stripped at the fixed offset of 9 bytes, without trimming.
func ParseMediaCallback(data string) (MediaCallback, bool) {
	if strings.HasPrefix(data, callbackEnvelope) {
		data = data[len(callbackEnvelope):]
	}
	if strings.HasPrefix(data, "media:") {
		parts := strings.Split(data, ":")
		if len(parts) < 3 {
			return MediaCallback{}, false
		}
		action := parts[2]
		switch action {
		case CallbackActionSelect, CallbackActionDownload, CallbackActionDownloadDir,
			CallbackActionPagePrev, CallbackActionPageNext:
		default:
			return MediaCallback{}, false
		}
		cb := MediaCallback{RequestID: parts[1], Action: action}
		if len(parts) >= 4 && isDigits(parts[3]) {
			if index, err := strconv.Atoi(parts[3]); err == nil {
				cb.Index = index
			}
		}
		return cb, true
	}
	if match := legacyCallbackPattern.FindStringSubmatch(data); match != nil {
		index, err := strconv.Atoi(match[2])
		if err != nil {
			return MediaCallback{}, false
		}
		return MediaCallback{Action: match[1], Index: index}, true
	}
	switch data {
	case "page_p":
		return MediaCallback{Action: CallbackActionPagePrev}, true
	case "page_n":
		return MediaCallback{Action: CallbackActionPageNext}, true
	}
	return MediaCallback{}, false
}

// FormatMediaCallback renders a callback payload for the media namespace.
func FormatMediaCallback(rid, action string, index int) string {
	if action == CallbackActionPagePrev || action == CallbackActionPageNext {
		return fmt.Sprintf("media:%s:%s", rid, action)
	}
	return fmt.Sprintf("media:%s:%s:%d", rid, action, index)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// InteractionManager keeps pending media interactions in process memory with a
// two-level index (by request id and by user id). One valid session per user.
type InteractionManager struct {
	mu     sync.Mutex
	byID   map[string]*PendingInteraction
	byUser map[int64]string
	ttl    time.Duration
	now    func() time.Time
}

// NewInteractionManager builds a manager using the wall clock and 24h TTL.
func NewInteractionManager() *InteractionManager {
	return NewInteractionManagerWithClock(time.Now)
}

// NewInteractionManagerWithClock builds a manager with an injectable clock.
func NewInteractionManagerWithClock(now func() time.Time) *InteractionManager {
	if now == nil {
		now = time.Now
	}
	return &InteractionManager{
		byID:   make(map[string]*PendingInteraction),
		byUser: make(map[int64]string),
		ttl:    DefaultInteractionTTL,
		now:    now,
	}
}

// SetTTL overrides the lazy-expiry window.
func (m *InteractionManager) SetTTL(ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ttl = ttl
}

// CreateOrReplace stores req, replacing (and forgetting) the user's previous
// session, assigning a 12-character hex request id and the creation time.
func (m *InteractionManager) CreateOrReplace(req *PendingInteraction) *PendingInteraction {
	if req == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked()
	if rid, ok := m.byUser[req.UserID]; ok {
		delete(m.byID, rid)
		delete(m.byUser, req.UserID)
	}
	if req.RequestID == "" {
		req.RequestID = newRequestID()
	}
	if _, duplicated := m.byID[req.RequestID]; duplicated {
		req.RequestID = newRequestID()
	}
	if req.Phase == "" {
		req.Phase = PhaseMedia
	}
	req.CreatedAt = m.now()
	m.byID[req.RequestID] = req
	m.byUser[req.UserID] = req.RequestID
	return req
}

// GetByID returns the request only when it belongs to userID.
func (m *InteractionManager) GetByID(rid string, userID int64) (*PendingInteraction, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked()
	req, ok := m.byID[rid]
	if !ok || req.UserID != userID {
		return nil, false
	}
	return req, true
}

// GetByUser returns the user's single valid request.
func (m *InteractionManager) GetByUser(userID int64) (*PendingInteraction, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked()
	rid, ok := m.byUser[userID]
	if !ok {
		return nil, false
	}
	req, ok := m.byID[rid]
	if !ok {
		return nil, false
	}
	return req, true
}

// Remove drops the user's session from both indexes.
func (m *InteractionManager) Remove(userID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rid, ok := m.byUser[userID]; ok {
		delete(m.byID, rid)
		delete(m.byUser, userID)
	}
}

// Len reports the number of live sessions after a lazy cleanup.
func (m *InteractionManager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked()
	return len(m.byID)
}

func (m *InteractionManager) cleanupLocked() {
	now := m.now()
	for rid, req := range m.byID {
		if now.Sub(req.CreatedAt) <= m.ttl {
			continue
		}
		delete(m.byID, rid)
		if current, ok := m.byUser[req.UserID]; ok && current == rid {
			delete(m.byUser, req.UserID)
		}
	}
}

// newRequestID returns 12 hex characters (6 random bytes).
func newRequestID() string {
	buf := make([]byte, RequestIDLength/2)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano()&0xffffffffffff, 16)
	}
	return hex.EncodeToString(buf)
}

// SlicePage clamps page into [0, totalPages-1] and returns that page's slice.
func SlicePage[T any](items []T, page, pageSize int) (slice []T, clampedPage, totalPages int) {
	if pageSize <= 0 {
		pageSize = PageSize
	}
	totalPages = (len(items) + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	clampedPage = page
	if clampedPage < 0 {
		clampedPage = 0
	}
	if clampedPage > totalPages-1 {
		clampedPage = totalPages - 1
	}
	start := clampedPage * pageSize
	if start >= len(items) {
		return []T{}, clampedPage, totalPages
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[start:end], clampedPage, totalPages
}

// BuildMediaKeyboard renders 1-based select buttons (max 4 per row) plus
// navigation when more than one page exists.
func BuildMediaKeyboard(rid string, pageItems int, page, totalPages int) *InlineKeyboard {
	keyboard := &InlineKeyboard{}
	appendNumberedRows(keyboard, rid, CallbackActionSelect, pageItems)
	appendNavigationRows(keyboard, rid, page, totalPages)
	return keyboard
}

// BuildTorrentKeyboard renders the fixed auto-download row, then 1-based
// download buttons and navigation.
func BuildTorrentKeyboard(rid string, pageItems int, page, totalPages int) *InlineKeyboard {
	keyboard := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{
		{Text: "🤖 自动选择下载", CallbackData: FormatMediaCallback(rid, CallbackActionDownload, 0)},
	}}}
	appendNumberedRows(keyboard, rid, CallbackActionDownload, pageItems)
	appendNavigationRows(keyboard, rid, page, totalPages)
	return keyboard
}

// BuildDownloadDirKeyboard renders 1-based download-dir buttons plus navigation.
func BuildDownloadDirKeyboard(rid string, pageItems int, page, totalPages int) *InlineKeyboard {
	keyboard := &InlineKeyboard{}
	appendNumberedRows(keyboard, rid, CallbackActionDownloadDir, pageItems)
	appendNavigationRows(keyboard, rid, page, totalPages)
	return keyboard
}

func appendNumberedRows(keyboard *InlineKeyboard, rid, action string, pageItems int) {
	if pageItems < 0 {
		pageItems = 0
	}
	var row []InlineButton
	for i := 1; i <= pageItems; i++ {
		row = append(row, InlineButton{
			Text:         strconv.Itoa(i),
			CallbackData: FormatMediaCallback(rid, action, i),
		})
		if len(row) == MaxButtonsPerRow {
			keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, row)
			row = nil
		}
	}
	if len(row) > 0 {
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, row)
	}
}

func appendNavigationRows(keyboard *InlineKeyboard, rid string, page, totalPages int) {
	if totalPages <= 1 {
		return
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, InlineButton{
			Text:         "⬅️ 上一页",
			CallbackData: FormatMediaCallback(rid, CallbackActionPagePrev, 0),
		})
	}
	if page < totalPages-1 {
		nav = append(nav, InlineButton{
			Text:         "下一页 ➡️",
			CallbackData: FormatMediaCallback(rid, CallbackActionPageNext, 0),
		})
	}
	if len(nav) > 0 {
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, nav)
	}
}

// SessionCommandKind is the kind of a text reply inside an active interaction.
type SessionCommandKind string

const (
	SessionCommandNone     SessionCommandKind = ""
	SessionCommandExit     SessionCommandKind = "exit"
	SessionCommandPrevPage SessionCommandKind = "page-prev"
	SessionCommandNextPage SessionCommandKind = "page-next"
	SessionCommandSelect   SessionCommandKind = "select"
)

// SessionTextCommand is one parsed in-session text reply.
type SessionTextCommand struct {
	Kind  SessionCommandKind
	Index int
}

// ParseSessionTextCommand recognizes exit words, paging words and numeric
// selections (0 included: it means auto-select in the torrent phase).
func ParseSessionTextCommand(text string) SessionTextCommand {
	normalized := strings.ToLower(strings.TrimSpace(text))
	switch normalized {
	case "退出", "关闭", "q", "quit", "exit":
		return SessionTextCommand{Kind: SessionCommandExit}
	case "p", "prev", "上一页":
		return SessionTextCommand{Kind: SessionCommandPrevPage}
	case "n", "next", "下一页":
		return SessionTextCommand{Kind: SessionCommandNextPage}
	}
	if isDigits(normalized) {
		index, err := strconv.Atoi(normalized)
		if err != nil {
			return SessionTextCommand{Kind: SessionCommandNone}
		}
		return SessionTextCommand{Kind: SessionCommandSelect, Index: index}
	}
	return SessionTextCommand{Kind: SessionCommandNone}
}
