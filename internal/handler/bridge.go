// Package handler wires Feishu messages to opencode prompts and back.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/command"
	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/debounce"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/interactive"
	"github.com/idealisan/opencode-lark-go/internal/media"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
	"github.com/idealisan/opencode-lark-go/internal/pending"
	"github.com/idealisan/opencode-lark-go/internal/progress"
	"github.com/idealisan/opencode-lark-go/internal/replymode"
	"github.com/idealisan/opencode-lark-go/internal/session"
	"github.com/idealisan/opencode-lark-go/internal/streaming"
	"github.com/idealisan/opencode-lark-go/internal/subagent"
	"github.com/idealisan/opencode-lark-go/internal/supervisor"
	"github.com/idealisan/opencode-lark-go/internal/types"
	"github.com/idealisan/opencode-lark-go/internal/utils"
	"github.com/idealisan/opencode-lark-go/internal/welcome"
)

type Logger interface {
	Debug(string, ...any)
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
}

type Bridge struct {
	cfg     *config.Config
	gateway *opencode.Gateway
	client  *feishu.Client
	ws      *feishu.WSClient
	store   *session.Store
	proc    *streaming.Processor
	log     Logger
	botID   string

	commands  *command.Handler
	progress  *progress.Tracker
	pending   *pending.Store
	replyMode *replymode.Store
	welcome   *welcome.Store
	debounce  *debounce.Buffer
	subagents *subagent.Tracker
	registry  *feishu.CardRegistry
	poller    *interactive.Poller
	sup       *supervisor.Supervisor

	mu           sync.Mutex
	dedup        map[string]time.Time
	dedupMessage map[string]time.Time
	cards        map[string]*feishu.StreamingCard
	listeners    *utils.Listeners
	lastText     map[string]string
	chatSession  map[string]string

	modelMenusMu sync.Mutex
	modelMenus   map[string]*modelMenuEntry

	// sessionActivity records the last SSE event per session so the watchdog
	// can tell "opencode is still emitting (retry/step events)" from real
	// silence — without broadcasting synthetic events to业务 listeners.
	activityMu      sync.Mutex
	sessionActivity map[string]time.Time

	// connectCard holds the in-place result card for the last /connect per chat.
	connectCardMu sync.Mutex
	connectCard   map[string]string

	signedMu       sync.Mutex
	signedSessions map[string]bool

	cardDedupMu sync.Mutex
	cardDedup   map[string]time.Time
}

// modelMenuEntry tracks a sent model card so navigation patches it in place.
type modelMenuEntry struct {
	ID        string
	MessageID string
	ChatID    string
	Key       string
	Level     int
	Provider  string
	Page      int
	// CardJSON is the most recently published card for this menu. Card button
	// callbacks return it in the response so Feishu updates atomically.
	mu       sync.Mutex
	CardJSON string
}

func (e *modelMenuEntry) setCard(card string) {
	e.mu.Lock()
	e.CardJSON = card
	e.mu.Unlock()
}

func (e *modelMenuEntry) getCard() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.CardJSON
}

func New(cfg *config.Config, gateway *opencode.Gateway, client *feishu.Client,
	ws *feishu.WSClient, store *session.Store, registry *feishu.CardRegistry, log Logger, botID string) *Bridge {
	progressDebounceMs := 0
	if cfg.Progress != nil {
		progressDebounceMs = cfg.Progress.DebounceMs
	}
	b := &Bridge{
		cfg: cfg, gateway: gateway, client: client, ws: ws, store: store, registry: registry,
		proc: streaming.NewProcessor(), log: log, botID: botID,
		commands:        command.New(log),
		progress:        progress.New(client, log, progressDebounceMs),
		pending:         pending.New(),
		replyMode:       replymode.New(cfg),
		welcome:         welcome.New(cfg),
		subagents:       subagent.New(gateway),
		dedup:           map[string]time.Time{},
		dedupMessage:    map[string]time.Time{},
		cards:           map[string]*feishu.StreamingCard{},
		listeners:       utils.NewListeners(),
		lastText:        map[string]string{},
		chatSession:     map[string]string{},
		modelMenus:      map[string]*modelMenuEntry{},
		sessionActivity: map[string]time.Time{},
		connectCard:     map[string]string{},
		signedSessions:  map[string]bool{},
		cardDedup:       map[string]time.Time{},
	}
	b.debounce = debounce.New(time.Duration(cfg.MessageDebounceMs)*time.Millisecond, b.flushDebounced)
	return b
}

// SetPoller attaches the interactive poller so cards go to the active chat.
func (b *Bridge) SetPoller(p *interactive.Poller) { b.poller = p }

// SetSupervisor attaches the server supervisor so activity delays idle stop.
func (b *Bridge) SetSupervisor(s *supervisor.Supervisor) { b.sup = s }

// DedupCardAction reports whether a card callback is new (first delivery).
// Feishu redelivers card callbacks; call this at the outermost handler so a
// redelivery is dropped before it reaches Bridge or Poller (otherwise a form
// or permission action would be submitted twice).
func (b *Bridge) DedupCardAction(action *types.FeishuCardAction) bool {
	if action.EventID == "" {
		return true
	}
	b.cardDedupMu.Lock()
	defer b.cardDedupMu.Unlock()
	if last, ok := b.cardDedup[action.EventID]; ok && time.Since(last) < 5*time.Minute {
		return false
	}
	b.cardDedup[action.EventID] = time.Now()
	if len(b.cardDedup) > 2000 {
		for id, t := range b.cardDedup {
			if time.Since(t) > 5*time.Minute {
				delete(b.cardDedup, id)
			}
		}
	}
	return true
}

// HandleCardAction processes bridge-specific card callbacks (pending prompt
// choices and sub-agent views). Returns nil when not handled here.
// isHelpCommand matches /help and its "/" alias.
func isHelpCommand(text string) bool {
	t := strings.TrimSpace(text)
	return t == "/help" || t == "/"
}

// replyCommandResult presents a command's text result as an interactive card
// in the callback response. Feishu redraws the clicked card atomically with the
// card carried in the response — do NOT also ReplyMessage/SendMessage here, or
// the user sees two identical result cards.
func (b *Bridge) replyCommandResult(reply string) map[string]any {
	if strings.TrimSpace(reply) == "" {
		return nil
	}
	return feishu.CardCallbackResponse(feishu.BuildFinalResponseCard(reply))
}

// cardKey resolves the correct feishu session key for a card callback. A card
// created by the bridge stores the exact key (chatID for p2p, chatID:rootID for
// group threads) in its menu entry; use it instead of the bare chatID from the
// callback context, otherwise group-thread buttons bind the wrong session.
func (b *Bridge) cardKey(menuID, chatID string) string {
	if entry := b.menuForAction(menuID, chatID); entry != nil && entry.Key != "" {
		return entry.Key
	}
	// The help card has no menu entry (menu="help" is treated as no menu).
	// In group threads the real key is "chatID:rootID" — find it from the
	// session store so card commands resolve the right session there too.
	if mappings, err := b.store.List(context.Background()); err == nil {
		var best string
		var latest int64
		for _, m := range mappings {
			if (m.FeishuKey == chatID || strings.HasPrefix(m.FeishuKey, chatID+":")) && m.LastActive >= latest {
				best, latest = m.FeishuKey, m.LastActive
			}
		}
		if best != "" {
			return best
		}
	}
	return chatID
}

func (b *Bridge) HandleCardAction(ctx context.Context, action *types.FeishuCardAction) map[string]any {
	value := action.Action.Value
	switch value["action"] {
	case "command_execute":
		cmd := value["command"]
		if cmd == "" {
			return nil
		}
		if isNewCommand(cmd) {
			reply := b.createAndBindSession(ctx, b.cardKey(value["menu"], action.OpenChatID), action.OpenChatID)
			if result := b.replyCommandResult(reply); result != nil {
				return result
			}
			return nil
		}
		if reply, handled := b.runExtendedCommand(ctx, action.OpenChatID, b.cardKey(value["menu"], action.OpenChatID), action.OpenMessageID, value["menu"], cmd); handled {
			// Return the freshly published card in the callback response so
			// Feishu redraws atomically (PATCH alone leaves stale UI state).
			if r := b.menuCardResponse(value["menu"], action.OpenChatID); len(r) > 0 {
				return r
			}
			// No menu card (e.g. /状态, /abort): present the result as a card
			// replying to the clicked message, not a detached plain text.
			return b.replyCommandResult(reply)
		}
		// Commands like /状态, /abort, /compact depend on a SessionID. The card
		// callback context has none, so resolve it from the store via the same
		// feishu key used for messages (chatID for p2p, chatID:rootID for group
		// threads). Without this those commands always report "当前没有会话".
		cardSessionID := ""
		key := b.cardKey(value["menu"], action.OpenChatID)
		if mapping, err := b.store.Get(key); err == nil && mapping != nil {
			cardSessionID = mapping.SessionID
		} else {
			b.mu.Lock()
			cardSessionID = b.chatSession[action.OpenChatID]
			b.mu.Unlock()
		}
		reply, handled := b.commands.Handle(&command.Context{
			Ctx: ctx, ChatID: action.OpenChatID, SessionID: cardSessionID, Text: cmd, Gateway: b.gateway, Log: b.log,
		})
		if !handled {
			return nil
		}
		if isHelpCommand(cmd) {
			// The card in the callback response redraws the clicked card in
			// place — do NOT also PATCH the same message (double update race).
			return feishu.CardCallbackResponse(feishu.BuildHelpCard())
		}
		if strings.TrimSpace(cmd) == "/回复" || strings.TrimSpace(cmd) == "/reply" {
			// No-arg reply button: show a choice card instead of usage text.
			return feishu.CardCallbackResponse(feishu.BuildReplyModeCard(
				b.replyMode.Get(action.OpenChatID), value["menu"], ""))
		}
		// /回复 must update the store on BOTH paths (typed and card button),
		// before returning the result card below.
		if fields := strings.Fields(cmd); len(fields) > 0 && (fields[0] == "/回复" || fields[0] == "/reply") && len(fields) > 1 {
			if concise, ok := command.ParseReplyMode(strings.Join(fields[1:], " ")); ok {
				b.replyMode.Set(action.OpenChatID, concise)
			}
		}
		if result := b.replyCommandResult(reply); result != nil {
			return result
		}
		return nil
	case "view_subagent":
		// Show the child session's transcript in a new card, like JS.
		childID := value["childSessionId"]
		if childID == "" || action.OpenMessageID == "" {
			return nil
		}
		go b.showSubAgent(ctx, childID, action.OpenMessageID)
		return nil
	case "opencode_restart":
		// The upgrade card's "立即重启 / 稍后" button.
		choice := value["choice"]
		version := value["version"]
		if choice == "later" {
			_ = b.client.UpdateMessage(ctx, action.OpenMessageID, feishu.BuildUpgradeRestartResultCard("later", version))
			return nil
		}
		go b.restartOpencode(ctx, action.OpenMessageID, version)
		return nil
	case "session_connect":
		// Card button: re-run the encoded command (project list / connect).
		if cmd := value["command"]; cmd != "" {
			if reply, handled := b.runExtendedCommand(ctx, action.OpenChatID, b.cardKey(value["menu"], action.OpenChatID), action.OpenMessageID, value["menu"], cmd); handled {
				// /connect sets an in-place result card — return it first so the
				// bound session is shown on the card, never just a missable toast.
				if card := b.takeConnectCard(action.OpenChatID); card != "" {
					return feishu.CardCallbackResponse(card)
				}
				// A navigation command (/sessions <dir>) publishes a card whose
				// JSON is returned in the callback response.
				if r := b.menuCardResponse(value["menu"], action.OpenChatID); len(r) > 0 {
					return r
				}
				if reply != "" {
					typ := "success"
					if strings.Contains(reply, "失败") || strings.Contains(reply, "不存在") {
						typ = "error"
					}
					return map[string]any{"toast": map[string]any{"type": typ, "content": reply}}
				}
			}
		}
		return nil
	case "model_menu":
		// Card button: re-run the encoded command (provider / page / switch)
		// against the existing menu so navigation patches the card in place.
		if cmd := value["command"]; cmd != "" {
			if _, handled := b.runExtendedCommand(ctx, action.OpenChatID, b.cardKey(value["menu"], action.OpenChatID), action.OpenMessageID, value["menu"], cmd); handled {
				if r := b.menuCardResponse(value["menu"], action.OpenChatID); len(r) > 0 {
					return r
				}
			}
		}
		return nil
	case "idle_stop":
		// The idle-stop card's buttons carry a command like /自动关闭 15.
		if cmd := value["command"]; cmd != "" {
			if reply, handled := b.runExtendedCommand(ctx, action.OpenChatID, b.cardKey(value["menu"], action.OpenChatID), action.OpenMessageID, value["menu"], cmd); handled {
				return map[string]any{"toast": map[string]any{"type": "success", "content": reply}}
			}
		}
		return nil
	case "pending_prompt":
		choice := value["choice"]
		id := value["pendingId"]
		if choice == "cancel" {
			if _, ok := b.pending.Take(id); ok {
				return map[string]any{
					"toast": map[string]any{"type": "info", "content": "已取消"},
					"card":  map[string]any{"type": "raw", "data": feishu.BuildPendingResolvedCard("cancel")},
				}
			}
		}
		if choice == "interrupt" {
			if p, ok := b.pending.Take(id); ok {
				// Abort the running turn, then WAIT for it to actually stop before
				// starting the queued prompt. Otherwise the old turn's interrupted
				// event can close the new card after it is created.
				_ = b.gateway.Abort(ctx, value["sessionID"])
				go func() {
					sid := value["sessionID"]
					for i := 0; i < 25; i++ { // up to 5s
						statuses, err := b.gateway.ActiveStatuses(context.Background())
						if err != nil {
							break
						}
						if _, busy := statuses[sid]; !busy {
							break
						}
						time.Sleep(200 * time.Millisecond)
					}
					_ = b.processMessageWith(context.Background(), p.Msg, p.Text, p.Files)
				}()
			}
			return map[string]any{
				"toast": map[string]any{"type": "success", "content": "已打断，正在发送…"},
				"card":  map[string]any{"type": "raw", "data": feishu.BuildPendingResolvedCard("interrupt")},
			}
		}
		// queue: leave it in the store; it flushes when the turn ends.
		return map[string]any{
			"toast": map[string]any{"type": "success", "content": "已排队…"},
			"card":  map[string]any{"type": "raw", "data": feishu.BuildPendingResolvedCard("queue")},
		}
	}
	return nil
}

// ForwardSession relays a reply from a session started in the TUI (not by the
// bridge) back to the Feishu chat it is bound to.
func (b *Bridge) ForwardSession(ctx context.Context, sessionID string) {
	if b.proc.IsOwned(sessionID) {
		return
	}
	key, err := b.store.FindBySession(ctx, sessionID)
	if err != nil || key == "" {
		return
	}
	chatID := strings.SplitN(key, ":", 2)[0]
	// If the bridge is already streaming a reply into this chat's card, the
	// observer must not post a second static copy (JS busy/claimed sessions).
	b.mu.Lock()
	_, busy := b.cards[chatID]
	b.mu.Unlock()
	if busy {
		return
	}
	b.proc.Own(sessionID)
	var full string
	var unsub func()
	unsub = b.listeners.Add(sessionID, func(payload map[string]any) {
		if t, ok := payload["text"].(string); ok {
			full = t
			return
		}
		if payload["idle"] == true {
			if full != "" {
				// Send as an interactive card with toFeishuMarkdown so the
				// agent's markdown renders; a plain text message shows raw
				// "##" and backticks instead.
				_, _ = b.client.SendMessage(context.Background(), chatID, "interactive",
					feishu.BuildFinalResponseCard(full))
			}
			unsub()
			b.proc.Unown(sessionID)
		}
	})
}

// HandleWebhookMessage lets the webhook server feed messages into the bridge.
func (b *Bridge) HandleWebhookMessage(ctx context.Context, ev *types.FeishuMessageEvent) {
	go b.onMessage(ctx, ev)
}

func (b *Bridge) flushDebounced(key string, items []debounce.Item) {
	// Merge parsed text (NOT raw JSON) and all attachments from the batch.
	var text string
	var files []map[string]string
	for i, item := range items {
		if i > 0 && item.Text != "" && text != "" {
			text += "\n"
		}
		text += item.Text
		files = append(files, item.Files...)
	}
	go b.processMessageWith(context.Background(), items[len(items)-1].Msg, text, files)
}

func (b *Bridge) Run(ctx context.Context, events <-chan opencode.Event) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-events:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("opencode event stream stopped")
			}
			b.onEvent(ev)
		case wsEv, ok := <-b.ws.Events():
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("Feishu websocket event stream stopped")
			}
			switch wsEv.Type {
			case "im.message.receive_v1":
				if ev := feishu.NormalizeMessage(wsEv.Body); ev != nil {
					go b.onMessage(ctx, ev)
				}
			}
		}
	}
}

func (b *Bridge) onEvent(ev opencode.Event) {
	b.log.Debug("SSE event type=%s data=%s", ev.Type, string(ev.Data))
	// Track any SSE activity on a session so the watchdog can distinguish an
	// upstream 502 retry (which emits retry/step events but no text) from real
	// silence. Do NOT Emit a synthetic event to listeners — Emit broadcasts to
	// every listener of the session and would re-trigger a finished turn's
	// closeTurn (double card.Close panic).
	payload := ev.Payload()
	if sid, _ := payload["sessionID"].(string); sid != "" {
		b.activityMu.Lock()
		b.sessionActivity[sid] = time.Now()
		b.activityMu.Unlock()
	}
	for _, action := range b.proc.Process(ev) {
		b.log.Debug("SSE action type=%s session=%s text=%q", action.Type, action.SessionID, action.Text)
		switch action.Type {
		case streaming.ActTextDelta:
			b.mu.Lock()
			b.lastText[action.SessionID] += action.Text
			text := b.lastText[action.SessionID]
			b.mu.Unlock()
			b.listeners.Emit(action.SessionID, map[string]any{"text": text})
		case streaming.ActTool:
			b.listeners.Emit(action.SessionID, map[string]any{
				"tool": true, "id": action.CallID, "name": action.ToolName,
				"title": action.Title, "state": action.State,
			})
		case streaming.ActUsage:
			b.listeners.Emit(action.SessionID, map[string]any{"usage": action.Usage})
		case streaming.ActSubtask:
			b.subagents.Add(action.CallID, action.Text, action.ToolName)
			b.listeners.Emit(action.SessionID, map[string]any{"subagent": action.Text})
			// Add a clickable button to the card for the discovered child session.
			if childID := b.subagents.ChildSessionID(context.Background(), action.CallID); childID != "" {
				b.mu.Lock()
				// cards are keyed by chatID; find the chat bound to this session.
				var chatID string
				for cid, sid := range b.chatSession {
					if sid == action.SessionID {
						chatID = cid
						break
					}
				}
				c := b.cards[chatID]
				b.mu.Unlock()
				if c != nil {
					c.SetSubtaskButton(childID, action.Text)
				}
			}
		case streaming.ActSessionIdle:
			b.listeners.Emit(action.SessionID, map[string]any{
				"idle": true, "state": action.State, "error": action.Error,
			})
		}
	}
}

func (b *Bridge) onMessage(ctx context.Context, ev *types.FeishuMessageEvent) {
	b.log.Debug("received Lark message id=%s chat=%s type=%s", ev.MessageID, ev.ChatID, ev.Message.MessageType)
	if ev.Sender.SenderType == "app" {
		return
	}
	if ev.ChatType == "group" {
		if b.botID == "" {
			b.log.Warn("bot open_id unavailable — ignoring group message")
			return
		}
		mentioned := false
		for _, m := range ev.Mentions {
			if m.ID.OpenID == b.botID {
				mentioned = true
				break
			}
		}
		if !mentioned {
			// Solo group (only the bot and the sender) needs no @mention.
			if info, err := b.client.GetChatInfo(ctx, ev.ChatID); err == nil && info.UserCount == 1 {
				b.log.Info("solo group detected, processing without @mention")
			} else {
				return
			}
		}
	}
	b.mu.Lock()
	dup := false
	// Match JS MessageDedup TTLs: event_id 60s, message_id 24h.
	if last, ok := b.dedup[ev.EventID]; ok && time.Since(last) < 60*time.Second {
		dup = true
	}
	if last, ok := b.dedupMessage[ev.MessageID]; ok && time.Since(last) < 24*time.Hour {
		dup = true
	}
	if dup {
		b.mu.Unlock()
		return
	}
	b.dedup[ev.EventID] = time.Now()
	b.dedupMessage[ev.MessageID] = time.Now()
	b.mu.Unlock()

	text, files, err := media.Prepare(ctx, b.cfg, b.client, ev.MessageID, ev.Message)
	if err != nil {
		b.log.Warn("prepare media: %v", err)
		// Tell the user (via the model's answer) why the attachment is missing
		// instead of silently dropping it and leaving the message unanswered.
		if text == "" {
			text = fmt.Sprintf("[附件处理失败：%v]", err)
		} else {
			text += fmt.Sprintf("\n[附件处理失败：%v]", err)
		}
	}
	// A reply to a specific message ("改一下这个" / "按上面那个来") needs the
	// quoted message's text, otherwise the model sees only the short reply.
	if ev.ParentID != "" {
		if quoted, qerr := b.client.GetMessage(ctx, ev.ParentID); qerr == nil && quoted != nil && quoted.Text != "" {
			q := strings.TrimSpace(quoted.Text)
			if len([]rune(q)) > 2000 {
				q = string([]rune(q)[:2000]) + "…"
			}
			text = fmt.Sprintf("> %s\n\n%s", strings.ReplaceAll(q, "\n", "\n> "), text)
		}
	}

	// Replace @_user_N placeholders with names, strip our own mention.
	text = media.ResolveMentions(text, ev.Mentions, b.botID)

	// First message in this chat: send the command menu only. Never prepend
	// context to `text` here — doing so turns a first-message "/help" into a
	// plain prompt (the slash check below would no longer match). Lark context
	// is injected later by larkTag() inside processMessageWith.
	if b.welcome.ShouldGreet(ev.ChatID, b.cfg.Feishu.AppID) {
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive", feishu.BuildHelpCard())
	}

	b.mu.Lock()
	sessionID := b.chatSession[ev.ChatID]
	b.mu.Unlock()

	// Slash commands do not go to the model.
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		b.handleCommand(ctx, ev, text, sessionID)
		return
	}

	if b.poller != nil {
		b.poller.SetChatID(ev.ChatID)
	}
	// Debouncing is opt-in (messageDebounceMs > 0). With the default of 0 we
	// must answer immediately: routing every message through the buffer here
	// adds a full debounce window to *every* turn, because closeTurn clears
	// chatSession and the next message always looks like it has no session.
	if b.cfg.MessageDebounceMs > 0 && (sessionID == "" || files != nil) {
		// Use a per-chat (per-thread) key so rapid messages actually merge.
		// feishuKey() includes messageID for group messages and is used for the
		// session binding — it must stay unique there.
		debounceKey := ev.ChatID
		if ev.ChatType == "group" && ev.RootID != "" {
			debounceKey = ev.ChatID + ":" + ev.RootID
		}
		b.log.Debug("debouncing Lark message id=%s key=%s", ev.MessageID, debounceKey)
		b.progress.Start(ctx, ev.MessageID)
		b.debounce.Add(debounceKey, debounce.Item{Text: text, Files: files, Msg: ev})
		return
	}
	// If this session is already streaming a reply, queue instead of starting a
	// second concurrent turn that would mix two answers into one card.
	b.mu.Lock()
	_, busy := b.cards[ev.ChatID]
	b.mu.Unlock()
	if busy {
		pendingID := b.pending.Add(sessionID, text, ev.ChatID, files, ev)
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive",
			feishu.BuildPendingPromptCard(pendingID, text, sessionID))
		return
	}
	b.processMessageWith(ctx, ev, text, files)
}

// rootSessions drops child (sub-agent) sessions. opencode reports root
// sessions with an empty parentID; the string "null" is also accepted because
// some versions echo the query value back.
func rootSessions(sessions []opencode.Session) []opencode.Session {
	out := make([]opencode.Session, 0, len(sessions))
	for _, s := range sessions {
		if s.ParentID == "" || s.ParentID == "null" {
			out = append(out, s)
		}
	}
	return out
}

// processMessageWith is the public entry; the retry flag prevents the 404
// self-healing path from recursing forever.
func (b *Bridge) processMessageWith(ctx context.Context, ev *types.FeishuMessageEvent, text string, files []map[string]string, opCommand ...string) error {
	return b.processMessageWithRetry(ctx, ev, text, files, false, opCommand...)
}

// opCommand, when non-empty, runs an opencode-native command (/review etc.)
// instead of a plain prompt, while reusing the exact same streaming card flow.
func (b *Bridge) processMessageWithRetry(ctx context.Context, ev *types.FeishuMessageEvent, text string, files []map[string]string, retried bool, opCommand ...string) error {
	if strings.TrimSpace(text) == "" && len(files) == 0 {
		return nil
	}
	key := feishuKey(ev)
	mapping, err := b.store.Get(key)
	if err != nil {
		b.log.Warn("session lookup: %v", err)
		return err
	}
	var sessionID string
	if mapping != nil {
		sessionID = mapping.SessionID
		_ = b.store.Touch(key)
	} else {
		// Reuse the most recent root session. Prefer our configured directory,
		// but fall back to every project: opencode is often started from a
		// different cwd, and a fresh session would hide the existing chat.
		sessions, err := b.gateway.ListSessions(ctx, "null")
		if err == nil && len(sessions) == 0 {
			sessions, err = b.gateway.ListAllSessions(ctx)
		}
		if err == nil {
			sessions = rootSessions(sessions)
		}
		// Only reuse a session that belongs to THIS chat (title "Feishu chat
		// <key>"). Reusing the most-recently-updated arbitrary session would
		// bind a brand-new chat to someone else's conversation.
		var picked *opencode.Session
		for i := range sessions {
			if sessions[i].Title == "Feishu chat "+key {
				cp := sessions[i]
				picked = &cp
				break
			}
		}
		if picked != nil {
			sessionID = picked.ID
			b.log.Info("reusing own session %s for %s", sessionID, key)
			b.proc.Own(sessionID)
			_ = b.store.Upsert(types.SessionMapping{FeishuKey: key, SessionID: sessionID,
				Agent: picked.Agent, CreatedAt: time.Now().UnixMilli(), LastActive: time.Now().UnixMilli(), IsBound: true})
		} else {
			s, err := b.gateway.CreateSession(ctx, "Feishu chat "+key)
			if err != nil {
				b.log.Error("create session failed (directory=%s, server=%s): %v",
					b.gateway.Directory(), b.gateway.BaseURL(), err)
				return err
			}
			sessionID = s.ID
			b.proc.Own(sessionID)
			_ = b.store.Upsert(types.SessionMapping{FeishuKey: key, SessionID: sessionID,
				Agent: s.Agent, CreatedAt: time.Now().UnixMilli(), LastActive: time.Now().UnixMilli()})
		}
	}

	b.mu.Lock()
	b.chatSession[ev.ChatID] = sessionID
	b.mu.Unlock()

	// Lark context signature: full context on the first message of a session,
	// a lightweight "[Lark] from: <name>" tag afterwards. This lets the model
	// tell who is speaking in group chats.
	if b.cfg.LarkSignature && !strings.Contains(text, "[Lark context]") && !strings.Contains(text, "[Lark] from:") {
		text += "\n" + b.larkTag(sessionID, ev)
	}

	concise := b.replyMode.Get(ev.ChatID)
	card := b.newCard(ev.ChatID, concise)
	b.progress.Start(ctx, ev.MessageID)

	b.proc.Own(sessionID)
	var fullText string
	var lastUsage string
	// The listener callback (Run's event loop) writes fullText/lastUsage while
	// the watchdog callback (its own goroutine) reads them in closeTurn. Guard
	// both with this mutex; never hold it across card.Close/unsub/etc.
	var turnMu sync.Mutex
	var unsub func()
	var once sync.Once
	var watchdog *time.Timer

	closeTurn := func(state, errText string) {
		once.Do(func() {
			if watchdog != nil {
				watchdog.Stop()
			}
			// Snapshot the streamed text/usage under lock; do the slow work
			// (SendOutbound, card.Close, ...) after releasing it.
			turnMu.Lock()
			final := fullText
			usage := lastUsage
			turnMu.Unlock()
			status := "✅ 已完成"
			switch state {
			case "error":
				status = "❌ 失败"
				if final == "" {
					final = "❌ 本轮失败：" + errText
				}
			case "interrupted":
				status = "⚠️ 已中断（被新消息打断或服务重启）"
				if final == "" {
					final = "⚠️ 本轮已中断"
				}
			default:
				if final == "" {
					final = "（无回复）"
				}
			}
			b.progress.Stop(context.Background(), ev.MessageID)
			_ = media.SendOutbound(context.Background(), b.cfg, b.client, ev.ChatID, media.ExtractPaths(final))
			if usage != "" {
				status += " · " + usage
			}
			card.Close(final, status)
			b.mu.Lock()
			delete(b.cards, ev.ChatID)
			delete(b.lastText, sessionID)
			// Keep the chat→session binding cached. chatSession is not a
			// "currently streaming" flag (cards[] is), it is the resolved session
			// for this chat. Clearing it makes the next message look sessionless
			// and re-enters the debounce path.
			b.mu.Unlock()
			if b.registry != nil {
				b.registry.Unregister(ev.ChatID)
			}
			unsub()
			b.proc.Unown(sessionID)
			// Flush queued prompts strictly in order. Starting them as separate
			// goroutines makes them share one card and one session concurrently,
			// so answers interleave and a finished turn Unowns the session under
			// a still-running one (JS watchQueuedTurn is serial).
			queued := b.pending.Drain(sessionID)
			if len(queued) > 0 {
				go func(items []pending.Prompt) {
					for _, item := range items {
						_ = b.processMessageWith(context.Background(), item.Msg, item.Text, item.Files)
					}
				}(queued)
			}
		})
	}

	unsub = b.listeners.Add(sessionID, func(payload map[string]any) {
		// Any activity resets the turn-end watchdog (JS IDLE_CLOSE_MS = 120s).
		if watchdog != nil {
			watchdog.Reset(120 * time.Second)
		}
		if payload["text"] != nil {
			text := payload["text"].(string)
			turnMu.Lock()
			fullText = text
			turnMu.Unlock()
			card.SetText(text)
			return
		}
		if payload["tool"] == true {
			card.AddTool(fmt.Sprint(payload["id"]), fmt.Sprint(payload["name"]),
				fmt.Sprint(payload["title"]), fmt.Sprint(payload["state"]))
			return
		}
		if payload["usage"] != nil {
			usage := fmt.Sprint(payload["usage"])
			turnMu.Lock()
			lastUsage = usage
			turnMu.Unlock()
			card.SetStatus("⏳ 运行中… · " + usage)
			return
		}
		if payload["subagent"] != nil {
			summary := b.subagents.Summary(context.Background())
			// JS streaming-card adds a clickable link per subtask. Our tracker
			// summary is plain text; keep it as the status line.
			if summary != "" {
				card.SetStatus("⏳ 运行中… · " + summary)
			}
			return
		}
		if payload["idle"] == true {
			closeTurn(fmt.Sprint(payload["state"]), fmt.Sprint(payload["error"]))
		}
	})

	watchdog = time.AfterFunc(120*time.Second, func() {
		// If opencode is still emitting events (e.g. upstream 502 retries),
		// the turn is alive — re-arm instead of falsely marking interrupted.
		b.activityMu.Lock()
		last := b.sessionActivity[sessionID]
		b.activityMu.Unlock()
		if time.Since(last) < 2*time.Minute {
			watchdog.Reset(120 * time.Second)
			return
		}
		b.log.Warn("turn watchdog fired for session %s — closing card as interrupted", sessionID)
		closeTurn("interrupted", "")
	})

	if b.sup != nil {
		b.sup.Touch()
	}
	b.log.Info("sending Lark message %s to opencode session %s", ev.MessageID, sessionID)
	if len(opCommand) > 0 && opCommand[0] != "" {
		err = b.gateway.SendCommand(ctx, sessionID, opCommand[0], strings.TrimSpace(strings.TrimPrefix(text, "/"+opCommand[0])))
	} else {
		err = b.gateway.SendPrompt(ctx, sessionID, text, files)
	}
	if err != nil {
		b.log.Error("send prompt: %v", err)
		if watchdog != nil {
			watchdog.Stop()
		}
		// 404 self-healing: drop mapping and retry at most once, preserving
		// the opencode-native command (otherwise it degrades to plain text).
		if strings.Contains(err.Error(), "404") && !retried {
			_ = b.store.Delete(key)
			unsub()
			b.proc.Unown(sessionID)
			// newCard created a fresh StreamingCard (and its throttleLoop
			// goroutine) for this attempt. Close it and drop the map entry so
			// the recursive retry starts clean instead of leaking a live card.
			card.Close("", "")
			b.mu.Lock()
			delete(b.cards, ev.ChatID)
			// Clear accumulated text so the retry's first delta does not carry
			// the failed attempt's answer (which would duplicate the reply).
			delete(b.lastText, sessionID)
			b.mu.Unlock()
			return b.processMessageWithRetry(ctx, ev, text, files, true, opCommand...)
		}
		b.progress.Stop(context.Background(), ev.MessageID)
		card.Close("❌ 发送失败："+err.Error(), "❌ 失败")
		b.mu.Lock()
		delete(b.cards, ev.ChatID)
		b.mu.Unlock()
		unsub()
		b.proc.Unown(sessionID)
	}
	return err
}

func (b *Bridge) newCard(chatID string, concise bool) *feishu.StreamingCard {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[chatID]; c != nil {
		return c
	}
	c := feishu.NewStreamingCard(b.client, chatID, concise)
	if b.registry != nil {
		c.SetRegistry(b.registry)
	}
	b.cards[chatID] = c
	return c
}

func (b *Bridge) sendText(chatID, text string) {
	content, _ := json.Marshal(map[string]string{"text": text})
	_, _ = b.client.SendMessage(context.Background(), chatID, "text", string(content))
}

func (b *Bridge) handleCommand(ctx context.Context, ev *types.FeishuMessageEvent, text, sessionID string) {
	if isNewCommand(text) {
		reply := b.createAndBindSession(ctx, feishuKey(ev), ev.ChatID)
		if reply != "" {
			b.sendText(ev.ChatID, reply)
		}
		return
	}
	if reply, handled := b.runExtendedCommand(ctx, ev.ChatID, feishuKey(ev), ev.MessageID, "", text); handled {
		if reply != "" {
			b.sendText(ev.ChatID, reply)
		}
		return
	}
	// Unknown to the bridge: maybe it is one of opencode's own commands
	// (/review, /explain, …). Run it in the bound session with the same
	// streaming card a normal prompt gets.
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) > 0 && strings.HasPrefix(fields[0], "/") && !b.commands.Has(fields[0]) {
		if cmds, err := b.gateway.Commands(ctx); err == nil {
			name := strings.TrimLeft(fields[0], "/")
			for _, c := range cmds {
				if strings.EqualFold(c.Name, name) {
					b.log.Info("running opencode command /%s in session %s", c.Name, sessionID)
					go b.processMessageWith(ctx, ev, text, nil, c.Name)
					return
				}
			}
		}
	}

	reply, handled := b.commands.Handle(&command.Context{
		Ctx: ctx, ChatID: ev.ChatID, SessionID: sessionID, Text: text, Gateway: b.gateway, Log: b.log,
	})
	if !handled {
		return
	}
	if isHelpCommand(text) {
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive", feishu.BuildHelpCard())
		return
	}
	b.sendText(ev.ChatID, reply)
	if strings.HasPrefix(text, "/回复") || strings.HasPrefix(text, "/reply") {
		parts := strings.Fields(text)
		if len(parts) > 1 {
			if concise, ok := command.ParseReplyMode(strings.Join(parts[1:], " ")); ok {
				b.replyMode.Set(ev.ChatID, concise)
			}
		}
	}
}

func isNewCommand(text string) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "/new", "/新建", "/clear":
		return true
	default:
		return false
	}
}

func (b *Bridge) createAndBindSession(ctx context.Context, key, chatID string) string {
	s, err := b.gateway.CreateSession(ctx, "Feishu chat "+key)
	if err != nil {
		b.log.Error("create session: %v", err)
		return "新建会话失败：" + err.Error()
	}
	now := time.Now().UnixMilli()
	if err := b.store.Upsert(types.SessionMapping{
		FeishuKey: key, SessionID: s.ID, Agent: s.Agent,
		CreatedAt: now, LastActive: now, IsBound: true,
	}); err != nil {
		b.log.Error("bind new session: %v", err)
		return "绑定新会话失败：" + err.Error()
	}
	b.mu.Lock()
	b.chatSession[chatID] = s.ID
	b.mu.Unlock()
	b.proc.Own(s.ID)
	b.log.Info("bound Lark chat %s to new opencode session %s", key, s.ID)
	return "已新建并连接会话：" + s.ID
}

// runExtendedCommand implements commands that need bridge-owned dependencies
// (session store, gateway directory, supervisor). The simple commands remain
// in internal/command. Returns (reply, handled).
func (b *Bridge) runExtendedCommand(ctx context.Context, chatID, key, messageID, menuID, text string) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return "", false
	}
	switch fields[0] {
	case "/connect", "/bind":
		return b.cmdConnect(ctx, chatID, key, fields[1:])
	case "/项目", "/project":
		return b.cmdProject(ctx, chatID, key, fields[1:])
	case "/自动关闭", "/autostop", "/定时关闭":
		return b.cmdIdleStop(fields[1:])
	case "/更新", "/update":
		return b.cmdUpdate(ctx, chatID, messageID, menuID, fields[1:])
	case "/模式", "/mode":
		return b.cmdMode(ctx, chatID, fields[1:])
	case "/模型", "/model":
		return b.cmdModelMenu(ctx, chatID, key, messageID, menuID, fields[1:])
	case "/思考", "/thinking":
		return b.cmdThinking(ctx, chatID, key, messageID, menuID, fields[1:])
	case "/sessions":
		return b.cmdSessions(ctx, chatID, messageID, menuID, fields[1:])
	}
	return "", false
}

func recentRootSessions(sessions []opencode.Session) []opencode.Session {
	out := rootSessions(sessions)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Time.Updated > out[j].Time.Updated
	})
	return out
}

func (b *Bridge) cmdConnect(ctx context.Context, chatID, key string, args []string) (string, bool) {
	if len(args) == 0 {
		sessions, err := b.gateway.ListAllSessions(ctx)
		if err != nil {
			return "读取会话失败: " + err.Error(), true
		}
		sessions = recentRootSessions(sessions)
		if len(sessions) == 0 {
			return "没有可连接的会话", true
		}
		if len(sessions) > 20 {
			sessions = sessions[:20]
		}
		var out strings.Builder
		out.WriteString("可连接的会话（发送 /connect <会话ID> 连接）:\n")
		for _, s := range sessions {
			project := ""
			if s.Location.Directory != "" {
				project = " [" + filepath.Base(s.Location.Directory) + "]"
			}
			fmt.Fprintf(&out, "- %s%s · %s\n", s.ID, project, s.Title)
		}
		return out.String(), true
	}
	id := strings.TrimSpace(args[0])
	s, err := b.gateway.GetSession(ctx, id)
	if err != nil {
		return "读取会话失败: " + err.Error(), true
	}
	if s == nil {
		return "会话不存在: " + id, true
	}
	now := time.Now().UnixMilli()
	if err := b.store.Upsert(types.SessionMapping{FeishuKey: key, SessionID: s.ID, Agent: s.Agent,
		CreatedAt: now, LastActive: now, IsBound: true}); err != nil {
		return "连接会话失败: " + err.Error(), true
	}
	b.mu.Lock()
	b.chatSession[chatID] = s.ID
	b.mu.Unlock()
	b.proc.Own(s.ID)
	// Store an in-place result card so the card callback can return it (a toast
	// is easy to miss — the bound session should be unmistakable on the card).
	b.connectCardMu.Lock()
	b.connectCard[chatID] = feishu.BuildSessionConnectedCard(s.ID, s.Title, s.Location.Directory)
	b.connectCardMu.Unlock()
	return "已连接会话: " + s.ID, true
}

// takeConnectCard returns and clears the pending connect result card for a chat.
func (b *Bridge) takeConnectCard(chatID string) string {
	b.connectCardMu.Lock()
	defer b.connectCardMu.Unlock()
	card := b.connectCard[chatID]
	delete(b.connectCard, chatID)
	return card
}

func (b *Bridge) cmdProject(ctx context.Context, chatID, key string, args []string) (string, bool) {
	if len(args) == 0 {
		sessions, err := b.gateway.ListAllSessions(ctx)
		if err != nil {
			return "读取项目失败: " + err.Error(), true
		}
		dirs := map[string]bool{b.gateway.Directory(): true}
		for _, s := range sessions {
			if s.Location.Directory != "" {
				dirs[s.Location.Directory] = true
			}
		}
		var out strings.Builder
		fmt.Fprintf(&out, "当前项目目录: %s\n可用项目（发送 /项目 <路径> 切换）:\n", b.gateway.Directory())
		for d := range dirs {
			out.WriteString("- " + d + "\n")
		}
		return out.String(), true
	}
	dir := strings.TrimSpace(strings.Join(args, " "))
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "目录不存在: " + dir, true
	}
	b.gateway.SetDirectory(dir)
	b.mu.Lock()
	delete(b.chatSession, chatID)
	b.mu.Unlock()
	_ = b.store.Delete(key)
	return "已切换项目目录: " + dir + "\n下一条消息将连接该项目的会话。", true
}

func (b *Bridge) cmdIdleStop(args []string) (string, bool) {
	if b.sup == nil {
		return "这个命令不可用：桥没有管理 opencode 进程", true
	}
	if len(args) == 0 {
		return fmt.Sprintf("当前设置：空闲 %d 分钟后自动关闭（0=不关闭）\n用法: /自动关闭 <分钟>，或 /自动关闭 0 关闭，/自动关闭 now 立即停止",
			b.sup.IdleTimeoutMinutes()), true
	}
	switch strings.ToLower(args[0]) {
	case "0", "off", "never", "关闭", "不关闭":
		b.sup.SetIdleTimeout(0)
		return "已关闭空闲自动关闭", true
	case "now", "stop", "立即", "马上":
		b.sup.Stop()
		return "opencode 已停止（下一条消息会重新启动）", true
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 0 {
		return "用法: /自动关闭 <分钟> 或 0", true
	}
	b.sup.SetIdleTimeout(n)
	return fmt.Sprintf("已设置空闲 %d 分钟后自动关闭", n), true
}

func (b *Bridge) cmdUpdate(ctx context.Context, chatID, messageID, menuID string, args []string) (string, bool) {
	entry := b.menuForAction(menuID, chatID)
	id := menuID
	if entry != nil {
		chatID = entry.ChatID
	} else {
		id = newMenuID("upgrade")
	}

	// Publish the progress card immediately, then patch it in place so the
	// user sees activity during the ~1 minute download.
	b.publishModelMenu(ctx, chatID, messageID, entry, id,
		feishu.BuildUpgradeProgressCard("⏳ 正在准备更新 opencode…"), 5, "", 1, chatID)

	binary := ""
	if b.cfg.Opencode != nil && b.cfg.Opencode.Server != nil {
		binary = b.cfg.Opencode.Server.Command
	}
	if binary == "" {
		binary = "opencode"
	}
	cmdArgs := []string{"upgrade"}
	if len(args) > 0 {
		cmdArgs = append(cmdArgs, args[0])
	}
	target := ""
	if len(args) > 0 {
		target = args[0]
	}

	// Run in the background — the Feishu callback must return within 3s.
	go func() {
		cmdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		started := time.Now()
		out, err := exec.CommandContext(cmdCtx, binary, cmdArgs...).CombinedOutput()
		result := strings.TrimSpace(string(out))
		b.modelMenusMu.Lock()
		cur := b.modelMenus[id]
		b.modelMenusMu.Unlock()
		patch := func(card string) {
			b.publishModelMenu(context.Background(), chatID, messageID, cur, id, card, 5, "", 1, chatID)
		}
		if err != nil {
			if result == "" {
				result = err.Error()
			}
			patch(feishu.BuildUpgradeFailedCard("更新失败：" + result))
			return
		}
		if strings.Contains(strings.ToLower(result), "skipped") || strings.Contains(strings.ToLower(result), "already installed") {
			patch(feishu.BuildUpgradeNoopCard(target))
			return
		}
		version := target
		if version == "" {
			if m := regexp.MustCompile(`v?\d+\.\d+\.\d+`).FindAllString(result, -1); len(m) > 0 {
				version = m[len(m)-1]
			}
		}
		if version == "" {
			version = "最新版本"
		}
		// Stop the old server so the restart button starts the new binary.
		if b.sup != nil {
			b.sup.Stop()
		}
		patch(feishu.BuildUpgradeRestartCard(version, int(time.Since(started).Seconds())))
	}()
	return "", true
}

func (b *Bridge) cmdMode(ctx context.Context, chatID string, args []string) (string, bool) {
	if len(args) == 0 {
		agents, err := b.gateway.ListAgents(ctx)
		if err != nil {
			return "读取模式失败: " + err.Error(), true
		}
		var out strings.Builder
		out.WriteString("可用模式（发送 /模式 <id> 切换）:\n")
		for _, a := range agents {
			id := a.ID
			if id == "" {
				id = a.Name // fallback for older servers
			}
			fmt.Fprintf(&out, "- %s · %s\n", id, a.Name)
		}
		return out.String(), true
	}
	b.mu.Lock()
	sid := b.chatSession[chatID]
	b.mu.Unlock()
	if sid == "" {
		return "当前没有会话", true
	}
	// opencode's /api/agent/{id}/... expects the agent's id (e.g. "build"),
	// not its display name ("Build"). Accept either from the user.
	target := args[0]
	if agents, err := b.gateway.ListAgents(ctx); err == nil {
		for _, a := range agents {
			if strings.EqualFold(target, a.ID) {
				target = a.ID
				break
			}
			if strings.EqualFold(target, a.Name) && a.ID != "" {
				target = a.ID
				break
			}
		}
	}
	if err := b.gateway.SwitchAgent(ctx, sid, target); err != nil {
		return "切换模式失败: " + err.Error(), true
	}
	return "已切换模式: " + target, true
}

func feishuKey(ev *types.FeishuMessageEvent) string {
	if ev.ChatType == "group" && ev.RootID != "" {
		return ev.ChatID + ":" + ev.RootID
	}
	if ev.ChatType == "group" && ev.MessageID != "" {
		return ev.ChatID + ":" + ev.MessageID
	}
	return ev.ChatID
}

// ---------------------------------------------------------------------------
// Model menu — two-level self-updating card, ported from command-handler.ts.
// ---------------------------------------------------------------------------

// menuForAction resolves a card only when a button on THAT card was clicked
// (menuID comes from the card value). A typed command — or a button on the
// generic help card — has no menuID and must start a brand-new card. This is
// what keeps /模型, /思考, /sessions cards from overwriting each other.
func (b *Bridge) menuForAction(menuID, chatID string) *modelMenuEntry {
	if menuID == "" || menuID == "help" {
		return nil
	}
	b.modelMenusMu.Lock()
	defer b.modelMenusMu.Unlock()
	return b.modelMenus[menuID]
}

func newMenuID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

// menuCardResponse returns the latest card for a menu so a card button
// callback can carry it in the response and redraw the card atomically.
func (b *Bridge) menuCardResponse(menuID, chatID string) map[string]any {
	entry := b.menuForAction(menuID, chatID)
	if entry == nil {
		return nil
	}
	card := entry.getCard()
	if card == "" {
		return nil
	}
	return feishu.CardCallbackResponse(card)
}

func (b *Bridge) publishModelMenu(ctx context.Context, chatID, replyTo string, entry *modelMenuEntry,
	menuID, card string, level int, provider string, page int, key string) {
	if entry != nil {
		entry.setCard(card)
		entry.Level, entry.Provider, entry.Page = level, provider, page
		err := b.client.UpdateMessage(ctx, entry.MessageID, card)
		b.log.Debug("menu card PATCH id=%s menu=%s level=%d err=%v", entry.MessageID, menuID, level, err)
		return // never create a duplicate card if a PATCH fails
	}
	b.log.Debug("menu card NEW replyTo=%s menu=%s level=%d", replyTo, menuID, level)
	var id string
	var err error
	if replyTo != "" {
		id, err = b.client.ReplyMessage(ctx, replyTo, "interactive", card)
	} else {
		id, err = b.client.SendMessage(ctx, chatID, "interactive", card)
	}
	if err != nil {
		b.log.Warn("reply model menu: %v", err)
		return
	}
	entry = &modelMenuEntry{ID: menuID, MessageID: id, ChatID: chatID, Key: key,
		Level: level, Provider: provider, Page: page, CardJSON: card}
	b.modelMenusMu.Lock()
	b.modelMenus[menuID] = entry
	b.modelMenusMu.Unlock()
}

func modelOptions(models []opencode.Model) []feishu.ModelOption {
	out := make([]feishu.ModelOption, 0, len(models))
	for _, m := range models {
		if m.Enabled != nil && !*m.Enabled {
			continue
		}
		out = append(out, feishu.ModelOption{
			ProviderID: m.ProviderID, ID: m.ID, Name: m.Name,
			Free: strings.Contains(strings.ToLower(m.ID), "free"),
		})
	}
	return out
}

func (b *Bridge) modelSession(ctx context.Context, key, chatID string) (string, error) {
	if m, err := b.store.Get(key); err == nil && m != nil && m.SessionID != "" {
		return m.SessionID, nil
	}
	s, err := b.gateway.CreateSession(ctx, "Feishu chat "+key)
	if err != nil {
		return "", err
	}
	now := time.Now().UnixMilli()
	_ = b.store.Upsert(types.SessionMapping{FeishuKey: key, SessionID: s.ID, Agent: s.Agent,
		CreatedAt: now, LastActive: now, IsBound: true})
	b.mu.Lock()
	b.chatSession[chatID] = s.ID
	b.mu.Unlock()
	b.proc.Own(s.ID)
	return s.ID, nil
}

func (b *Bridge) cmdModelMenu(ctx context.Context, chatID, key, messageID, menuID string, args []string) (string, bool) {
	entry := b.menuForAction(menuID, chatID)
	if entry != nil {
		key, chatID = entry.Key, entry.ChatID
		menuID = entry.ID
	} else {
		menuID = newMenuID("model")
	}

	arg := strings.TrimSpace(strings.Join(args, " "))

	// provider|id — switch the model on the current session.
	if sep := strings.Index(arg, "|"); sep > 0 {
		providerID, modelID := arg[:sep], arg[sep+1:]
		sid, err := b.modelSession(ctx, key, chatID)
		if err != nil {
			return "切换模型失败: " + err.Error(), true
		}
		if err := b.gateway.SwitchModel(ctx, sid, modelID, providerID, ""); err != nil {
			return "切换模型失败: " + err.Error(), true
		}
		current := providerID + "/" + modelID
		name := modelID
		if models, err := b.gateway.ListModels(ctx); err == nil {
			for _, m := range models {
				if m.ProviderID == providerID && m.ID == modelID && m.Name != "" {
					name = m.Name
				}
			}
		}
		notice := "✅ 已切换到 " + current
		if entry != nil {
			b.publishModelMenu(ctx, chatID, messageID, entry, menuID,
				feishu.BuildModelSelectedCard(notice, current, name, menuID), 3, "", 1, key)
			return "", true
		}
		return notice, true
	}

	models, err := b.gateway.ListModels(ctx)
	if err != nil {
		return "获取模型列表失败: " + err.Error(), true
	}
	opts := modelOptions(models)

	current, currentName, currentProvider := "", "", ""
	if m, err := b.store.Get(key); err == nil && m != nil && m.SessionID != "" {
		if s, err := b.gateway.GetSession(ctx, m.SessionID); err == nil && s != nil && s.Model.ID != "" {
			current = s.Model.ProviderID + "/" + s.Model.ID
			currentProvider = s.Model.ProviderID
		}
	}
	for _, m := range models {
		if current != "" && m.ProviderID+"/"+m.ID == current {
			currentName = m.Name
		}
	}

	providers := []string{}
	seen := map[string]bool{}
	for _, m := range opts {
		if !seen[m.ProviderID] {
			seen[m.ProviderID] = true
			providers = append(providers, m.ProviderID)
		}
	}
	sort.Strings(providers)

	fields := strings.Fields(arg)
	if len(fields) == 0 {
		card := feishu.BuildModelProviderCard(providers, opts, currentProvider, currentName, menuID, "")
		b.publishModelMenu(ctx, chatID, messageID, entry, menuID, card, 1, "", 1, key)
		return "", true
	}

	provider := fields[0]
	page := 1
	if len(fields) > 1 {
		if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 {
			page = n
		}
	}
	isProvider := seen[provider]
	candidates := []feishu.ModelOption{}
	for _, m := range opts {
		if isProvider {
			if m.ProviderID == provider {
				candidates = append(candidates, m)
			}
		} else if strings.Contains(strings.ToLower(m.ID), strings.ToLower(provider)) ||
			strings.Contains(strings.ToLower(m.Name), strings.ToLower(provider)) {
			candidates = append(candidates, m)
		}
	}
	if len(candidates) == 0 {
		return "没有匹配「" + provider + "」的模型", true
	}
	// Free models first, stable within each group (JS does the same).
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Free && !candidates[j].Free
	})
	const perPage = 12
	pages := (len(candidates) + perPage - 1) / perPage
	if page > pages {
		page = pages
	}
	start := (page - 1) * perPage
	end := start + perPage
	if end > len(candidates) {
		end = len(candidates)
	}
	title := "provider：" + provider
	if !isProvider {
		title = "搜索「" + provider + "」"
	}
	cardProvider := ""
	if isProvider {
		cardProvider = provider
	}
	card := feishu.BuildModelCard(candidates[start:end], title, len(candidates), page, pages,
		cardProvider, current, menuID, "")
	b.publishModelMenu(ctx, chatID, messageID, entry, menuID, card, 2, provider, page, key)
	return "", true
}

// cmdThinking mirrors command-handler.ts handleThinking: switch the reasoning
// variant of the current session's model and publish a level-picker card.
func (b *Bridge) cmdThinking(ctx context.Context, chatID, key, messageID, menuID string, args []string) (string, bool) {
	entry := b.menuForAction(menuID, chatID)
	if entry != nil {
		key, chatID, menuID = entry.Key, entry.ChatID, entry.ID
	} else {
		menuID = newMenuID("thinking")
	}

	m, err := b.store.Get(key)
	if err != nil || m == nil || m.SessionID == "" {
		return "当前会话还没有模型，先发一条消息或用 /模型 选一个。", true
	}
	session, err := b.gateway.GetSession(ctx, m.SessionID)
	if err != nil || session == nil || session.Model.ID == "" {
		return "当前会话还没有模型，先发一条消息或用 /模型 选一个。", true
	}
	model := session.Model

	models, _ := b.gateway.ListModels(ctx)
	variants := []string{}
	for _, mm := range models {
		if mm.ProviderID == model.ProviderID && mm.ID == model.ID {
			for _, v := range mm.Variants {
				if v.ID != "" {
					variants = append(variants, v.ID)
				}
			}
			break
		}
	}
	current := model.Variant
	if current == "" {
		current = "default"
	}
	b.log.Debug("cmdThinking: session=%s model=%s/%s variant=%q args=%v", m.SessionID, model.ProviderID, model.ID, current, args)

	notice := ""
	target := strings.TrimSpace(strings.Join(args, " "))
	if target != "" {
		if target != "default" {
			ok := false
			for _, v := range variants {
				if v == target {
					ok = true
					break
				}
			}
			if !ok {
				return "未知思考级别：" + target, true
			}
		}
		if err := b.gateway.SwitchModel(ctx, m.SessionID, model.ID, model.ProviderID, target); err != nil {
			return "切换思考级别失败: " + err.Error(), true
		}
		current = target
		notice = "✅ 思考级别已切到 " + target
	}

	card := feishu.BuildThinkingCard(variants, current, menuID, notice)
	b.publishModelMenu(ctx, chatID, messageID, entry, menuID, card, 4, "", 1, key)
	return "", true
}

func (b *Bridge) showSubAgent(ctx context.Context, childID, messageID string) {
	msgs, err := b.subagents.GetChildMessages(ctx, childID, 50)
	if err != nil {
		b.log.Warn("view_subagent: %v", err)
		return
	}
	icons := map[string]string{"user": "👤", "assistant": "🤖", "tool": "🛠"}
	var out strings.Builder
	if len(msgs) == 0 {
		out.WriteString("暂无对话内容")
	}
	for _, m := range msgs {
		icon := icons[m.Role]
		if icon == "" {
			icon = "❓"
		}
		role := m.Role
		if role != "" {
			role = strings.ToUpper(role[:1]) + role[1:]
		}
		fmt.Fprintf(&out, "%s **%s**\n%s\n", icon, role, m.Text)
		if len(m.ToolCalls) > 0 {
			fmt.Fprintf(&out, "  _工具调用: %s_\n", strings.Join(m.ToolCalls, ", "))
		}
		out.WriteString("\n")
	}
	content := out.String()
	if len([]rune(content)) > 4000 {
		content = string([]rune(content)[:4000]) + "\n\n...(内容过长，已截断)"
	}
	_, _ = b.client.ReplyMessage(ctx, messageID, "interactive", feishu.BuildSubAgentCard("子任务进展", content))
}

func (b *Bridge) restartOpencode(ctx context.Context, messageID, version string) {
	outcome := "failed"
	if b.sup != nil {
		if b.sup.IsRunning(ctx) || b.sup.EnsureRunning(ctx) {
			outcome = "now"
		}
	}
	_ = b.client.UpdateMessage(ctx, messageID, feishu.BuildUpgradeRestartResultCard(outcome, version))
}

// larkTag returns the context signature for a message. The first message in a
// session gets the full Lark context, later ones a lightweight sender tag.
func (b *Bridge) larkTag(sessionID string, ev *types.FeishuMessageEvent) string {
	name := ev.Sender.SenderID.OpenID
	for _, m := range ev.Mentions {
		if m.Name != "" && m.ID.OpenID == ev.Sender.SenderID.OpenID {
			name = m.Name
			break
		}
	}
	// In group chats Feishu only includes a mention when the bot is @-ed, so
	// most senders have no name in the event. Fall back to the user API.
	if name == ev.Sender.SenderID.OpenID && ev.Sender.SenderID.OpenID != "" {
		if resolved, err := b.client.GetUserInfo(context.Background(), ev.Sender.SenderID.OpenID); err == nil && resolved != "" {
			name = resolved
		}
	}
	b.signedMu.Lock()
	if b.signedSessions == nil {
		b.signedSessions = map[string]bool{}
	}
	first := !b.signedSessions[sessionID]
	if first {
		if len(b.signedSessions) > 1000 {
			b.signedSessions = map[string]bool{}
		}
		b.signedSessions[sessionID] = true
	}
	b.signedMu.Unlock()

	if first {
		return fmt.Sprintf("[Lark context]\nChat: %s\nSender: %s (%s)\nSave files → %s (auto-sent to user)",
			ev.ChatID, name, ev.Sender.SenderID.OpenID, media.AttachmentsDir(b.cfg))
	}
	return "[Lark] from: " + name
}

// cmdSessions publishes a two-level session picker card: projects → sessions.
func (b *Bridge) cmdSessions(ctx context.Context, chatID, messageID, menuID string, args []string) (string, bool) {
	entry := b.menuForAction(menuID, chatID)
	id := menuID
	if entry != nil {
		chatID = entry.ChatID
	} else {
		id = newMenuID("sessions")
	}

	sessions, err := b.gateway.ListAllSessions(ctx)
	if err != nil {
		return "读取会话失败: " + err.Error(), true
	}
	sessions = recentRootSessions(sessions)

	if len(args) > 0 && args[0] != "" {
		// Level 2: sessions in the chosen directory.
		dir := strings.Join(args, " ")
		opts := []feishu.SessionOption{}
		for _, s := range sessions {
			if s.Location.Directory == dir {
				opts = append(opts, feishu.SessionOption{ID: s.ID, Title: s.Title,
					Directory: s.Location.Directory, Updated: s.Time.Updated})
			}
		}
		b.log.Debug("cmdSessions level2: dir=%q matched=%d total=%d", dir, len(opts), len(sessions))
		card := feishu.BuildSessionsCard(opts, id, dir)
		b.publishModelMenu(ctx, chatID, messageID, entry, id, card, 6, dir, 1, chatID)
		return "", true
	}

	// Level 1: projects grouped by directory.
	dirs := []string{}
	counts := map[string]int{}
	for _, s := range sessions {
		d := s.Location.Directory
		if d == "" {
			d = "（未知项目）"
		}
		if _, ok := counts[d]; !ok {
			dirs = append(dirs, d)
		}
		counts[d]++
	}
	sort.Strings(dirs)
	card := feishu.BuildProjectsCard(dirs, counts, id)
	b.publishModelMenu(ctx, chatID, messageID, entry, id, card, 6, "", 1, chatID)
	return "", true
}
