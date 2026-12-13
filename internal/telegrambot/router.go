package telegrambot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/command"
)

const (
	searchPageSize      = 5
	searchSessionTTL    = 30 * time.Minute
	searchSessionLimit  = 64
	searchResultCeiling = 30
)

// commandLocalNames 是机器人自带实现、不走共享命令表的命令名。
// 它们排在共享表之前命中，格式按聊天场景定制（按钮、分页、条数上限）。
var commandLocalNames = map[string]struct{}{
	"help": {}, "start": {}, "subscribes": {}, "subs": {}, "sites": {},
}

// SearchResult is one normalized search hit handed to the bot.
type SearchResult struct {
	Title     string
	Site      string
	Size      int64
	Seeders   int
	DetailURL string
}

// UserFacingError 表示可直接展示给 Telegram 用户的脱敏错误提示（例如所有站点搜索失败的原因）。
type UserFacingError interface {
	error
	UserMessage() string
}

// Services is the small slice of the application the bot is allowed to touch.
// It is deliberately read-only: mutations stay in the Web UI.
type Services interface {
	// SearchTitles runs one indexer search and returns normalized hits.
	SearchTitles(ctx context.Context, keyword string, limit int) ([]SearchResult, error)
	// Subscriptions lists the operator's subscriptions as ready-to-print lines.
	Subscriptions(ctx context.Context) ([]string, error)
	// Sites lists configured indexer sites as ready-to-print lines.
	Sites(ctx context.Context) ([]string, error)
}

// MediaServices is the optional business slice the media interaction loop needs.
//
// It is intentionally separate from Services so that existing deployments keep
// compiling and working: when it is not injected (nil) the router behaves
// exactly as before and plain text still answers "发送 /help 查看可用命令。".
type MediaServices interface {
	SearchMedia(ctx context.Context, keyword string) ([]MediaCandidate, error)
	CheckMediaExists(ctx context.Context, media MediaCandidate) (exists bool, missingSummary string, err error)
	SearchTorrents(ctx context.Context, media MediaCandidate) ([]TorrentCandidate, error)
	SubscribeMedia(ctx context.Context, userID int64, username string, media MediaCandidate, bestVersion bool) (string, error)
	DownloadTorrent(ctx context.Context, userID int64, username string, media MediaCandidate, torrent TorrentCandidate, savePath string) (string, error)
	AutoDownload(ctx context.Context, userID int64, username string, media MediaCandidate, torrents []TorrentCandidate, savePath string) (string, error)
	ListDownloadDirs(ctx context.Context, media MediaCandidate) ([]DownloadDirCandidate, error)
}

type searchSession struct {
	keyword string
	results []SearchResult
	touched time.Time
}

// Router turns Telegram updates into replies. It keeps only short-lived
// per-chat search sessions so inline buttons can address earlier results.
type Router struct {
	logger   *slog.Logger
	services Services
	now      func() time.Time

	// commands 是共享的预设命令表（internal/command），由上层注入。
	// nil 表示机器人只提供自带命令：未知文本仍按「未知命令」回复。
	commands     *command.Registry
	commandUser  string
	commandAdmin bool

	// mediaServices / interactions 是 V2「聊片名 → 选媒体 → 订阅 / 选种 →
	// 选目录 → 下载」闭环所需的状态；未注入时为 nil，走老路径。
	mediaServices MediaServices
	interactions  *InteractionManager

	mu       sync.Mutex
	sessions map[int64]*searchSession
}

// NewRouter builds a router. A nil Services disables every command except help.
func NewRouter(logger *slog.Logger, services Services) *Router {
	if logger == nil {
		logger = slog.Default()
	}
	return &Router{
		logger:       logger,
		services:     services,
		now:          time.Now,
		sessions:     make(map[int64]*searchSession),
		interactions: NewInteractionManager(),
	}
}

// SetCommands 接入共享的预设命令表。username 是机器人代表的操作账号（V2 单机器人
// 部署里就是超级管理员），admin 决定「仅管理员」命令能否执行。
//
// 表与 HTTP `/api/v1/command` 是同一份实现，因此 Telegram 也能执行 /doctor、/downloads，
// 且命令名、权限标记与文案不会在两边漂移。
func (r *Router) SetCommands(registry *command.Registry, username string, admin bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = registry
	r.commandUser = strings.TrimSpace(username)
	r.commandAdmin = admin
}

func (r *Router) commandState() (*command.Registry, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.commands, r.commandUser, r.commandAdmin
}

// HandleUpdate dispatches one update. Callback queries are always acknowledged.
func (r *Router) HandleUpdate(ctx context.Context, api *apiClient, update Update) {
	if r == nil || api == nil {
		return
	}
	switch {
	case update.CallbackQuery != nil:
		r.handleCallback(ctx, api, update.CallbackQuery)
	case update.Message != nil:
		r.handleMessage(ctx, api, update.Message)
	}
}

func (r *Router) handleMessage(ctx context.Context, api *apiClient, message *Message) {
	chatID := message.Chat.ID
	text := strings.TrimSpace(message.Text)
	if chatID == 0 {
		return
	}
	if !strings.HasPrefix(text, "/") {
		if r.handleMediaMessage(ctx, api, message, chatID) {
			return
		}
		r.reply(ctx, api, chatID, "发送 /help 查看可用命令。", nil)
		return
	}
	name, argument := splitCommand(text)
	switch name {
	case "/start", "/help":
		r.reply(ctx, api, chatID, r.helpText(), nil)
	case "/id":
		r.reply(ctx, api, chatID, fmt.Sprintf("chat_id: %d\nuser_id: %d", chatID, message.From.ID), nil)
	case "/search":
		r.handleSearch(ctx, api, chatID, argument, 1)
	case "/subs", "/subscriptions":
		r.handleList(ctx, api, chatID, "订阅", r.subscriptions)
	case "/sites":
		r.handleList(ctx, api, chatID, "站点", r.sites)
	case "/version":
		r.reply(ctx, api, chatID, "MoviePilot-Go · Telegram 入站已启用", nil)
	default:
		r.handleSharedCommand(ctx, api, chatID, name, argument)
	}
}

// helpText 是帮助文本：自带命令固定，共享命令表按接入情况动态追加。
// 已经把 /help、/subs、/sites 写在前面的，不再重复列出。
func (r *Router) helpText() string {
	registry, _, _ := r.commandState()
	if registry == nil {
		return helpText
	}
	var builder strings.Builder
	builder.WriteString(helpText)
	builder.WriteString("\n共享命令（与 Web 端 /api/v1/command 同源）")
	added := 0
	for _, item := range registry.List() {
		if _, local := commandLocalNames[item.Name]; local {
			continue
		}
		builder.WriteString("\n/" + item.Name)
		if item.Title != "" {
			builder.WriteString("　" + item.Title)
		}
		if item.AdminOnly {
			builder.WriteString("（仅管理员）")
		}
		added++
	}
	if added == 0 {
		return helpText
	}
	return builder.String()
}

// handleSharedCommand 把未命中自带命令的文本交给共享预设命令表执行。
//
// 未接入注册表时行为与加这个能力之前一致：明确回复「未知命令」。
// 未配置会话白名单（allowAny）时拒绝共享命令：/doctor 会打印依赖与对账细节，
// 不能因为「谁都能给机器人发消息」就泄露出去。
func (r *Router) handleSharedCommand(ctx context.Context, api *apiClient, chatID int64, name, argument string) {
	unknown := "未知命令 " + name + "。发送 /help 查看可用命令。"
	registry, username, admin := r.commandState()
	if registry == nil {
		r.reply(ctx, api, chatID, unknown, nil)
		return
	}
	if !commandsAuthorized(ctx) {
		r.reply(ctx, api, chatID, "未配置允许的会话（chat_id），共享命令不可用。", nil)
		return
	}
	result, err := registry.ExecuteName(ctx, name, command.Request{
		Username: username,
		Admin:    admin,
		Args:     strings.Fields(argument),
	})
	if err != nil {
		switch {
		case errors.Is(err, command.ErrUnknown):
			r.reply(ctx, api, chatID, unknown, nil)
		case errors.Is(err, command.ErrForbidden):
			r.reply(ctx, api, chatID, "没有权限执行 "+name+"。", nil)
		case errors.Is(err, command.ErrEmpty):
			r.reply(ctx, api, chatID, "用法：/"+strings.TrimPrefix(name, "/")+" <参数>", nil)
		default:
			r.logger.Warn("telegram 共享命令执行失败", "command", name, "error", err)
			r.reply(ctx, api, chatID, "命令执行失败，请稍后重试或到 Web 端查看。", nil)
		}
		return
	}
	// 超长输出由 apiClient.sendMessage 统一截断（maxReplyRunes），这里不再重复处理。
	r.reply(ctx, api, chatID, result.Text, nil)
}

const helpText = `可用命令
/search <关键词>  搜索资源（结果带按钮）
/subs             我的订阅
/sites            站点列表
/id               查看当前 chat id
/help             显示本帮助

说明：下载与订阅的新增仍在 Web 端完成，机器人只做查询与跳转。`

func (r *Router) handleSearch(ctx context.Context, api *apiClient, chatID int64, keyword string, page int) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		r.reply(ctx, api, chatID, "用法：/search 沙丘", nil)
		return
	}
	if r.services == nil {
		r.reply(ctx, api, chatID, "搜索服务未就绪，暂时无法搜索。", nil)
		return
	}
	results, err := r.services.SearchTitles(ctx, keyword, searchResultCeiling)
	if err != nil {
		r.logger.Warn("telegram 搜索失败", "error", err)
		var userErr UserFacingError
		if errors.As(err, &userErr) && strings.TrimSpace(userErr.UserMessage()) != "" {
			r.reply(ctx, api, chatID, strings.TrimSpace(userErr.UserMessage()), nil)
			return
		}
		r.reply(ctx, api, chatID, "搜索失败，请稍后再试。", nil)
		return
	}
	if len(results) == 0 {
		r.reply(ctx, api, chatID, "没有搜索到资源："+keyword, nil)
		return
	}
	r.storeSession(chatID, keyword, results)
	r.renderSearchPage(ctx, api, chatID, 0, 0)
}

func (r *Router) renderSearchPage(ctx context.Context, api *apiClient, chatID int64, messageID, page int) {
	session := r.loadSession(chatID)
	if session == nil {
		r.reply(ctx, api, chatID, "搜索上下文已过期，请重新 /search。", nil)
		return
	}
	total := len(session.results)
	pages := (total + searchPageSize - 1) / searchPageSize
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	start := page * searchPageSize
	end := start + searchPageSize
	if end > total {
		end = total
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "“%s” 共 %d 条（第 %d/%d 页）\n", session.keyword, total, page+1, pages)
	keyboard := &InlineKeyboard{}
	for index, result := range session.results[start:end] {
		absolute := start + index
		fmt.Fprintf(&builder, "\n%d. %s\n   %s · %s\n", absolute+1, result.Title, result.Site, formatSize(result.Size))
		row := []InlineButton{{Text: fmt.Sprintf("详情 %d", absolute+1), CallbackData: fmt.Sprintf("d:%d", absolute)}}
		if result.DetailURL != "" {
			row = append(row, InlineButton{Text: "打开", URL: result.DetailURL})
		}
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, row)
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, InlineButton{Text: "上一页", CallbackData: fmt.Sprintf("p:%d", page-1)})
	}
	if page+1 < pages {
		nav = append(nav, InlineButton{Text: "下一页", CallbackData: fmt.Sprintf("p:%d", page+1)})
	}
	if len(nav) > 0 {
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, nav)
	}
	keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, []InlineButton{{Text: "收起", CallbackData: "x"}})

	if messageID > 0 {
		if err := api.editMessageText(ctx, chatID, messageID, builder.String(), keyboard); err == nil {
			return
		}
	}
	r.reply(ctx, api, chatID, builder.String(), keyboard)
}

func (r *Router) handleList(ctx context.Context, api *apiClient, chatID int64, label string, load func(context.Context) ([]string, error)) {
	if r.services == nil {
		r.reply(ctx, api, chatID, label+"查询未就绪。", nil)
		return
	}
	lines, err := load(ctx)
	if err != nil {
		r.logger.Warn("telegram 列表查询失败", "label", label, "error", err)
		r.reply(ctx, api, chatID, label+"查询失败，请稍后再试。", nil)
		return
	}
	if len(lines) == 0 {
		r.reply(ctx, api, chatID, "暂无"+label+"。", nil)
		return
	}
	if len(lines) > 30 {
		lines = append(lines[:30], fmt.Sprintf("…其余 %d 条请在 Web 端查看", len(lines)-30))
	}
	r.reply(ctx, api, chatID, label+"（"+strconv.Itoa(len(lines))+"）\n\n"+strings.Join(lines, "\n"), nil)
}

func (r *Router) subscriptions(ctx context.Context) ([]string, error) {
	return r.services.Subscriptions(ctx)
}

func (r *Router) sites(ctx context.Context) ([]string, error) {
	return r.services.Sites(ctx)
}

func (r *Router) handleCallback(ctx context.Context, api *apiClient, query *CallbackQuery) {
	if query == nil {
		return
	}
	// 先应答，避免客户端一直转圈。
	if err := api.answerCallback(ctx, query.ID, ""); err != nil {
		r.logger.Debug("telegram answerCallbackQuery 失败", "error", err)
	}
	var chatID int64
	var messageID int
	if query.Message != nil {
		chatID = query.Message.Chat.ID
		messageID = query.Message.MessageID
	}
	data := strings.TrimSpace(query.Data)
	// 媒体交互回调优先：media:<rid>:<action>[:<index>] 与旧格式，仅当注入
	// MediaServices 时才接管，否则沿用下方的老分支。
	if callback, ok := ParseMediaCallback(data); ok {
		if services, _ := r.mediaRuntime(); services != nil {
			r.handleMediaCallback(ctx, api, query, callback, chatID, messageID)
			return
		}
	}
	switch {
	case data == "x":
		if chatID != 0 && messageID != 0 {
			if err := api.deleteMessage(ctx, chatID, messageID); err != nil {
				r.logger.Debug("telegram deleteMessage 失败", "error", err)
			}
		}
	case strings.HasPrefix(data, "p:"):
		page, err := strconv.Atoi(strings.TrimPrefix(data, "p:"))
		if err != nil || chatID == 0 {
			return
		}
		r.renderSearchPage(ctx, api, chatID, messageID, page)
	case strings.HasPrefix(data, "d:"):
		index, err := strconv.Atoi(strings.TrimPrefix(data, "d:"))
		if err != nil || chatID == 0 {
			return
		}
		r.renderDetail(ctx, api, chatID, messageID, index)
	case strings.HasPrefix(data, "b:"):
		page, err := strconv.Atoi(strings.TrimPrefix(data, "b:"))
		if err != nil || chatID == 0 {
			return
		}
		r.renderSearchPage(ctx, api, chatID, 0, page)
	default:
		if chatID != 0 {
			r.reply(ctx, api, chatID, "按钮已失效，请重新 /search。", nil)
		}
	}
}

// ---------------------------------------------------------------------------
// 媒体交互闭环（V2 P1-2）：聊片名 → 选媒体 → 订阅 / 选种 → 选目录 → 下载
// ---------------------------------------------------------------------------

// 交互文案与 V2 的中文字面量保持一致，便于逐条对账。
const (
	mediaMsgExpired       = "交互已失效，请重新搜索或订阅"
	mediaMsgEnded         = "媒体交互已结束"
	mediaMsgFirstPage     = "已经是第一页了！"
	mediaMsgLastPage      = "已经是最后一页了！"
	mediaMsgInvalidInput  = "输入有误！"
	mediaMsgUnrecognized  = "无法识别输入内容！"
	mediaMsgDownloadGone  = "下载操作已失效，请重新选择资源"
	mediaMsgDBCheckFailed = "查询媒体库状态失败，请稍后再试。"
	mediaMsgSearchFailed  = "搜索失败，请稍后再试。"
	mediaMsgTorrentFailed = "搜索资源失败，请稍后再试。"
	mediaMsgSubscribeFail = "订阅失败，请稍后再试。"
	mediaMsgDownloadFail  = "下载失败，请稍后再试。"
)

// SetMediaServices 注入媒体闭环所需的业务实现。允许传 nil（回到老路径）。
func (r *Router) SetMediaServices(services MediaServices) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mediaServices = services
	if r.interactions == nil {
		r.interactions = NewInteractionManager()
	}
}

// mediaRuntime 返回当前注入的服务与会话管理器（管理器按需初始化）。
// 管理器内部有锁，但 PendingInteraction 字段的读写在调用方串行执行。
func (r *Router) mediaRuntime() (MediaServices, *InteractionManager) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.interactions == nil {
		r.interactions = NewInteractionManager()
	}
	return r.mediaServices, r.interactions
}

// handleMediaMessage 处理非 `/` 文本：会话内指令优先，其次才是动作归类与搜片。
// 返回 false 表示这条文本与媒体闭环无关（未注入 MediaServices / 空文本），
// 调用方继续走原有的兜底回复。
func (r *Router) handleMediaMessage(ctx context.Context, api *apiClient, message *Message, chatID int64) bool {
	services, interactions := r.mediaRuntime()
	if services == nil {
		return false
	}
	text := strings.TrimSpace(message.Text)
	if text == "" {
		return false
	}
	userID, username := messageIdentity(message, chatID)

	switch command := ParseSessionTextCommand(text); command.Kind {
	case SessionCommandExit:
		interactions.Remove(userID)
		r.reply(ctx, api, chatID, mediaMsgEnded, nil)
		return true
	case SessionCommandPrevPage, SessionCommandNextPage:
		request, ok := interactions.GetByUser(userID)
		if !ok {
			r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
			return true
		}
		r.turnMediaPage(ctx, api, chatID, 0, request, command.Kind == SessionCommandNextPage)
		return true
	case SessionCommandSelect:
		request, ok := interactions.GetByUser(userID)
		if !ok {
			r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
			return true
		}
		r.applySelectionByPhase(ctx, api, chatID, 0, request, command.Index, userID, username)
		return true
	}

	action, keyword := ClassifyMediaAction(text)
	switch {
	case action == "":
		r.reply(ctx, api, chatID, mediaMsgUnrecognized, nil)
		return true
	case strings.TrimSpace(keyword) == "":
		r.reply(ctx, api, chatID, mediaMsgUnrecognized, nil)
		return true
	}

	medias, err := services.SearchMedia(ctx, keyword)
	if err != nil {
		r.logger.Warn("telegram 媒体搜索失败", "error", err, "keyword", keyword)
		r.reply(ctx, api, chatID, mediaMsgSearchFailed, nil)
		return true
	}
	if len(medias) == 0 {
		r.reply(ctx, api, chatID, keyword+" 没有找到对应的媒体信息！", nil)
		return true
	}
	request := interactions.CreateOrReplace(&PendingInteraction{
		UserID:  userID,
		ChatID:  chatID,
		Action:  action,
		Keyword: keyword,
		Phase:   PhaseMedia,
		Page:    0,
		Title:   keyword,
		Medias:  medias,
	})
	r.renderMediaPage(ctx, api, chatID, 0, request)
	return true
}

// messageIdentity 取用户维度标识：优先 from.id，缺失时退回 chat id。
func messageIdentity(message *Message, chatID int64) (int64, string) {
	userID, username := chatID, ""
	if message != nil && message.From != nil {
		if message.From.ID != 0 {
			userID = message.From.ID
		}
		username = message.From.Username
	}
	return userID, username
}

// handleMediaCallback 处理 media 命名空间的按钮回调。
func (r *Router) handleMediaCallback(ctx context.Context, api *apiClient, query *CallbackQuery, callback MediaCallback, chatID int64, messageID int) {
	_, interactions := r.mediaRuntime()
	userID := query.From.ID
	var (
		request *PendingInteraction
		ok      bool
	)
	if callback.RequestID != "" {
		request, ok = interactions.GetByID(callback.RequestID, userID)
	} else {
		// 旧格式 select_<n> / download_<n> / page_p / page_n 不带 request id。
		request, ok = interactions.GetByUser(userID)
	}
	if !ok {
		if chatID != 0 {
			r.reply(ctx, api, chatID, mediaMsgExpired, nil)
		}
		return
	}
	if chatID == 0 {
		chatID = request.ChatID
	}
	if chatID == 0 {
		return
	}
	username := query.From.Username

	switch callback.Action {
	case CallbackActionPagePrev:
		r.turnMediaPage(ctx, api, chatID, messageID, request, false)
	case CallbackActionPageNext:
		r.turnMediaPage(ctx, api, chatID, messageID, request, true)
	case CallbackActionSelect:
		r.applyMediaSelection(ctx, api, chatID, messageID, request, callback.Index, userID, username)
	case CallbackActionDownload:
		r.applyTorrentSelection(ctx, api, chatID, messageID, request, callback.Index, userID, username)
	case CallbackActionDownloadDir:
		r.applyDownloadDirSelection(ctx, api, chatID, messageID, request, callback.Index, userID, username)
	}
}

// turnMediaPage 按当前阶段翻页：首页再上一页 / 末页再下一页都回固定文案。
func (r *Router) turnMediaPage(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, forward bool) {
	total := 0
	switch request.Phase {
	case PhaseMedia:
		total = len(request.Medias)
	case PhaseTorrent:
		total = len(request.Torrents)
	case PhaseDownloadDir:
		total = len(request.DownloadDirs)
	}
	_, page, totalPages := SlicePage(make([]struct{}, total), request.Page, PageSize)
	if forward {
		if page >= totalPages-1 {
			r.reply(ctx, api, chatID, mediaMsgLastPage, nil)
			return
		}
		request.Page = page + 1
	} else {
		if page <= 0 {
			r.reply(ctx, api, chatID, mediaMsgFirstPage, nil)
			return
		}
		request.Page = page - 1
	}
	r.renderPhasePage(ctx, api, chatID, messageID, request)
}

// renderPhasePage 按当前阶段原地刷新列表消息。
func (r *Router) renderPhasePage(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction) {
	switch request.Phase {
	case PhaseTorrent:
		r.renderTorrentPage(ctx, api, chatID, messageID, request)
	case PhaseDownloadDir:
		r.renderDownloadDirPage(ctx, api, chatID, messageID, request)
	default:
		r.renderMediaPage(ctx, api, chatID, messageID, request)
	}
}

func (r *Router) renderMediaPage(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction) {
	items, page, totalPages := SlicePage(request.Medias, request.Page, PageSize)
	request.Page = page
	var builder strings.Builder
	fmt.Fprintf(&builder, "【%s】共找到%d条相关信息，请选择操作", request.Title, len(request.Medias))
	if totalPages > 1 {
		fmt.Fprintf(&builder, "（第 %d/%d 页）", page+1, totalPages)
	}
	for index, media := range items {
		fmt.Fprintf(&builder, "\n%d. %s", index+1, mediaDisplayTitle(media))
		if extra := mediaDisplayMeta(media); extra != "" {
			builder.WriteString("\n   " + extra)
		}
	}
	r.replyOrEdit(ctx, api, chatID, messageID, builder.String(),
		BuildMediaKeyboard(request.RequestID, len(items), page, totalPages))
}

func (r *Router) renderTorrentPage(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction) {
	items, page, totalPages := SlicePage(request.Torrents, request.Page, PageSize)
	request.Page = page
	var builder strings.Builder
	fmt.Fprintf(&builder, "【%s】共找到%d条相关资源，请选择下载", request.Title, len(request.Torrents))
	if totalPages > 1 {
		fmt.Fprintf(&builder, "（第 %d/%d 页）", page+1, totalPages)
	}
	for index, torrent := range items {
		fmt.Fprintf(&builder, "\n%d. %s", index+1, torrent.Title)
		meta := torrentDisplayMeta(torrent)
		if meta != "" {
			builder.WriteString("\n   " + meta)
		}
	}
	r.replyOrEdit(ctx, api, chatID, messageID, builder.String(),
		BuildTorrentKeyboard(request.RequestID, len(items), page, totalPages))
}

func (r *Router) renderDownloadDirPage(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction) {
	items, page, totalPages := SlicePage(request.DownloadDirs, request.Page, PageSize)
	request.Page = page
	var builder strings.Builder
	fmt.Fprintf(&builder, "【%s】请选择下载目录", request.Title)
	if totalPages > 1 {
		fmt.Fprintf(&builder, "（第 %d/%d 页）", page+1, totalPages)
	}
	for index, dir := range items {
		label := strings.TrimSpace(dir.Name)
		path := strings.TrimSpace(dir.Path)
		switch {
		case label != "" && path != "":
			fmt.Fprintf(&builder, "\n%d. %s (%s)", index+1, label, path)
		case label != "":
			fmt.Fprintf(&builder, "\n%d. %s", index+1, label)
		default:
			fmt.Fprintf(&builder, "\n%d. %s", index+1, path)
		}
	}
	r.replyOrEdit(ctx, api, chatID, messageID, builder.String(),
		BuildDownloadDirKeyboard(request.RequestID, len(items), page, totalPages))
}

// replyOrEdit 有 messageID 时原地编辑，失败（或没有 messageID）时新发一条。
func (r *Router) replyOrEdit(ctx context.Context, api *apiClient, chatID int64, messageID int, text string, keyboard *InlineKeyboard) {
	if messageID > 0 {
		if err := api.editMessageText(ctx, chatID, messageID, text, keyboard); err == nil {
			return
		}
	}
	r.reply(ctx, api, chatID, text, keyboard)
}

// applySelectionByPhase 让纯数字文本按当前阶段分派（media / torrent / download-dir）。
func (r *Router) applySelectionByPhase(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, index int, userID int64, username string) {
	switch request.Phase {
	case PhaseTorrent:
		r.applyTorrentSelection(ctx, api, chatID, messageID, request, index, userID, username)
	case PhaseDownloadDir:
		r.applyDownloadDirSelection(ctx, api, chatID, messageID, request, index, userID, username)
	default:
		r.applyMediaSelection(ctx, api, chatID, messageID, request, index, userID, username)
	}
}

// applyMediaSelection 处理「选片」：媒体列表的下标（1-based）分派到订阅或搜种。
func (r *Router) applyMediaSelection(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, index int, userID int64, username string) {
	if request.Phase != PhaseMedia {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	items, _, _ := SlicePage(request.Medias, request.Page, PageSize)
	if index < 1 || index > len(items) {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	media := items[index-1]
	request.CurrentMedia = &media
	switch request.Action {
	case ActionSubscribe, ActionReSubscribe:
		r.subscribeSelectedMedia(ctx, api, chatID, request, media, userID, username)
	case ActionSearch, ActionReSearch:
		r.searchSelectedMedia(ctx, api, chatID, messageID, request, media)
	default:
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
	}
}

// subscribeSelectedMedia：非洗版先查库存在，已存在只提示不继续。
func (r *Router) subscribeSelectedMedia(ctx context.Context, api *apiClient, chatID int64, request *PendingInteraction, media MediaCandidate, userID int64, username string) {
	services, _ := r.mediaRuntime()
	bestVersion := request.Action == ActionReSubscribe
	if !bestVersion {
		exists, _, err := services.CheckMediaExists(ctx, media)
		if err != nil {
			r.logger.Warn("telegram 查询媒体库状态失败", "error", err)
			r.reply(ctx, api, chatID, mediaMsgDBCheckFailed, nil)
			return
		}
		if exists {
			r.reply(ctx, api, chatID, "媒体库中已存在，如需洗版请发送：洗版 "+media.Title, nil)
			return
		}
	}
	result, err := services.SubscribeMedia(ctx, userID, username, media, bestVersion)
	if err != nil {
		r.logger.Warn("telegram 订阅失败", "error", err)
		r.reply(ctx, api, chatID, mediaMsgSubscribeFail, nil)
		return
	}
	if strings.TrimSpace(result) == "" {
		result = "订阅已提交：" + mediaDisplayTitle(media)
	}
	r.reply(ctx, api, chatID, result, nil)
}

// searchSelectedMedia：Search 命中库存在只提示；否则先发缺集提示，再搜种并切到选种阶段。
func (r *Router) searchSelectedMedia(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, media MediaCandidate) {
	services, _ := r.mediaRuntime()
	exists, missing, err := services.CheckMediaExists(ctx, media)
	if err != nil {
		r.logger.Warn("telegram 查询媒体库状态失败", "error", err)
		r.reply(ctx, api, chatID, mediaMsgDBCheckFailed, nil)
		return
	}
	if exists && request.Action == ActionSearch {
		r.reply(ctx, api, chatID, "媒体库中已存在，如需重新下载请发送：搜索 "+media.Title, nil)
		return
	}
	if summary := strings.TrimSpace(missing); summary != "" {
		r.reply(ctx, api, chatID, summary, nil)
	}
	torrents, err := services.SearchTorrents(ctx, media)
	if err != nil {
		r.logger.Warn("telegram 搜索资源失败", "error", err)
		r.reply(ctx, api, chatID, mediaMsgTorrentFailed, nil)
		return
	}
	if len(torrents) == 0 {
		r.reply(ctx, api, chatID, mediaDisplayTitle(media)+" 未搜索到需要的资源！", nil)
		return
	}
	request.Torrents = torrents
	request.Title = mediaDisplayTitle(media)
	request.Phase = PhaseTorrent
	request.Page = 0
	r.renderTorrentPage(ctx, api, chatID, messageID, request)
}

// applyTorrentSelection 处理「选种」：0 = 自动选择，1..N = 单个种子。
func (r *Router) applyTorrentSelection(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, index int, userID int64, username string) {
	if request.Phase != PhaseTorrent {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	if request.CurrentMedia == nil {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	mode := DownloadModeAuto
	torrentIndex := 0
	if index > 0 {
		items, _, _ := SlicePage(request.Torrents, request.Page, PageSize)
		if index > len(items) {
			r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
			return
		}
		mode = DownloadModeSingle
		torrentIndex = index
	}

	services, _ := r.mediaRuntime()
	dirs, err := services.ListDownloadDirs(ctx, *request.CurrentMedia)
	if err != nil {
		r.logger.Warn("telegram 获取下载目录失败", "error", err)
		dirs = nil
	}
	if len(dirs) >= 2 {
		request.DownloadDirs = dirs
		request.PendingDownloadMode = mode
		request.PendingTorrentIndex = torrentIndex
		request.PendingTorrentPage = request.Page
		request.Phase = PhaseDownloadDir
		request.Page = 0
		r.renderDownloadDirPage(ctx, api, chatID, messageID, request)
		return
	}
	savePath := ""
	if len(dirs) == 1 {
		savePath = dirs[0].Path
	}
	r.executePendingDownload(ctx, api, chatID, request, mode, torrentIndex, request.Page, savePath, userID, username)
}

// applyDownloadDirSelection 处理「选目录」：按所选目录执行暂存下载，并恢复选种阶段。
func (r *Router) applyDownloadDirSelection(ctx context.Context, api *apiClient, chatID int64, messageID int, request *PendingInteraction, index int, userID int64, username string) {
	if request.Phase != PhaseDownloadDir {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	items, _, _ := SlicePage(request.DownloadDirs, request.Page, PageSize)
	if index < 1 || index > len(items) {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	mode := request.PendingDownloadMode
	torrentIndex := request.PendingTorrentIndex
	torrentPage := request.PendingTorrentPage
	// 先恢复资源阶段与页码，失败也不会把用户留在选目录界面。
	request.Phase = PhaseTorrent
	request.Page = torrentPage
	request.PendingDownloadMode = ""
	request.PendingTorrentIndex = 0
	request.PendingTorrentPage = 0

	if mode == "" {
		r.reply(ctx, api, chatID, mediaMsgDownloadGone, nil)
		return
	}
	r.executePendingDownload(ctx, api, chatID, request, mode, torrentIndex, torrentPage, items[index-1].Path, userID, username)
}

// executePendingDownload 执行下载并新发一条结果消息（提示类消息永不编辑）。
func (r *Router) executePendingDownload(ctx context.Context, api *apiClient, chatID int64, request *PendingInteraction, mode string, torrentIndex, torrentPage int, savePath string, userID int64, username string) {
	if request.CurrentMedia == nil {
		r.reply(ctx, api, chatID, mediaMsgInvalidInput, nil)
		return
	}
	services, _ := r.mediaRuntime()
	media := *request.CurrentMedia
	var (
		result string
		err    error
	)
	if mode == DownloadModeAuto {
		result, err = services.AutoDownload(ctx, userID, username, media, request.Torrents, savePath)
	} else {
		torrent, ok := torrentAt(request.Torrents, torrentPage, torrentIndex)
		if !ok {
			r.reply(ctx, api, chatID, mediaMsgDownloadGone, nil)
			return
		}
		result, err = services.DownloadTorrent(ctx, userID, username, media, torrent, savePath)
	}
	if err != nil {
		r.logger.Warn("telegram 下载失败", "error", err)
		r.reply(ctx, api, chatID, mediaMsgDownloadFail, nil)
		return
	}
	if strings.TrimSpace(result) == "" {
		result = "下载任务已提交：" + mediaDisplayTitle(media)
	}
	r.reply(ctx, api, chatID, result, nil)
}

// torrentAt 按页码 + 页内 1-based 下标取种子。
func torrentAt(torrents []TorrentCandidate, page, index int) (TorrentCandidate, bool) {
	if page < 0 || index < 1 {
		return TorrentCandidate{}, false
	}
	offset := page*PageSize + index - 1
	if offset >= len(torrents) {
		return TorrentCandidate{}, false
	}
	return torrents[offset], true
}

func mediaDisplayTitle(media MediaCandidate) string {
	title := strings.TrimSpace(media.Title)
	if title == "" {
		title = "未知标题"
	}
	if year := strings.TrimSpace(media.Year); year != "" {
		title += " (" + year + ")"
	}
	return title
}

func mediaDisplayMeta(media MediaCandidate) string {
	var parts []string
	if kind := strings.TrimSpace(media.Type); kind != "" {
		parts = append(parts, kind)
	}
	if media.TMDBID > 0 {
		parts = append(parts, "TMDB "+strconv.Itoa(media.TMDBID))
	}
	if media.Season > 0 {
		parts = append(parts, "第 "+strconv.Itoa(media.Season)+" 季")
	}
	return strings.Join(parts, " · ")
}

func torrentDisplayMeta(torrent TorrentCandidate) string {
	var parts []string
	if site := strings.TrimSpace(torrent.Site); site != "" {
		parts = append(parts, site)
	}
	if size := strings.TrimSpace(torrent.Size); size != "" {
		parts = append(parts, size)
	}
	if torrent.Seeders > 0 {
		parts = append(parts, "做种 "+strconv.Itoa(torrent.Seeders))
	}
	return strings.Join(parts, " · ")
}

func (r *Router) renderDetail(ctx context.Context, api *apiClient, chatID int64, messageID, index int) {
	session := r.loadSession(chatID)
	if session == nil || index < 0 || index >= len(session.results) {
		r.reply(ctx, api, chatID, "该结果已过期，请重新 /search。", nil)
		return
	}
	result := session.results[index]
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s\n\n站点：%s\n大小：%s\n", result.Title, result.Site, formatSize(result.Size))
	if result.Seeders > 0 {
		fmt.Fprintf(&builder, "做种：%d\n", result.Seeders)
	}
	if result.DetailURL != "" {
		fmt.Fprintf(&builder, "详情页：%s\n", result.DetailURL)
	}
	builder.WriteString("\n下载请回到 Web 端的搜索结果页操作。")
	keyboard := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{
		{Text: "返回列表", CallbackData: fmt.Sprintf("b:%d", index/searchPageSize)},
		{Text: "收起", CallbackData: "x"},
	}}}
	if messageID > 0 {
		if err := api.editMessageText(ctx, chatID, messageID, builder.String(), keyboard); err == nil {
			return
		}
	}
	r.reply(ctx, api, chatID, builder.String(), keyboard)
}

func (r *Router) reply(ctx context.Context, api *apiClient, chatID int64, text string, keyboard *InlineKeyboard) {
	if _, err := api.sendMessage(ctx, chatID, text, keyboard); err != nil {
		r.logger.Warn("telegram 回复失败", "error", err, "chat_id", chatID)
	}
}

func (r *Router) storeSession(chatID int64, keyword string, results []SearchResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for id, session := range r.sessions {
		if now.Sub(session.touched) > searchSessionTTL {
			delete(r.sessions, id)
		}
	}
	if len(r.sessions) >= searchSessionLimit {
		for id := range r.sessions {
			delete(r.sessions, id)
			break
		}
	}
	r.sessions[chatID] = &searchSession{keyword: keyword, results: results, touched: now}
}

func (r *Router) loadSession(chatID int64) *searchSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	session, ok := r.sessions[chatID]
	if !ok {
		return nil
	}
	if r.now().Sub(session.touched) > searchSessionTTL {
		delete(r.sessions, chatID)
		return nil
	}
	session.touched = r.now()
	return session
}

func splitCommand(text string) (string, string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", ""
	}
	command := fields[0]
	if index := strings.IndexByte(command, '@'); index >= 0 {
		command = command[:index]
	}
	return strings.ToLower(command), strings.TrimSpace(strings.Join(fields[1:], " "))
}

func formatSize(size int64) string {
	if size <= 0 {
		return "未知大小"
	}
	const unit = 1024
	value := float64(size)
	for _, suffix := range []string{"B", "KB", "MB", "GB", "TB"} {
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
		value /= unit
	}
	return fmt.Sprintf("%.1f PB", value)
}
