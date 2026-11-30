// Package handler wires Feishu messages to opencode prompts and back.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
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
}

func New(cfg *config.Config, gateway *opencode.Gateway, client *feishu.Client,
	ws *feishu.WSClient, store *session.Store, registry *feishu.CardRegistry, log Logger, botID string) *Bridge {
	b := &Bridge{
		cfg: cfg, gateway: gateway, client: client, ws: ws, store: store, registry: registry,
		proc: streaming.NewProcessor(), log: log, botID: botID,
		commands:     command.New(log),
		progress:     progress.New(client, log),
		pending:      pending.New(),
		replyMode:    replymode.New(cfg),
		welcome:      welcome.New(cfg),
		subagents:    subagent.New(gateway),
		dedup:        map[string]time.Time{},
		dedupMessage: map[string]time.Time{},
		cards:        map[string]*feishu.StreamingCard{},
		listeners:    utils.NewListeners(),
		lastText:     map[string]string{},
		chatSession:  map[string]string{},
	}
	b.debounce = debounce.New(time.Duration(cfg.MessageDebounceMs)*time.Millisecond, b.flushDebounced)
	return b
}

// SetPoller attaches the interactive poller so cards go to the active chat.
func (b *Bridge) SetPoller(p *interactive.Poller) { b.poller = p }

// SetSupervisor attaches the server supervisor so activity delays idle stop.
func (b *Bridge) SetSupervisor(s *supervisor.Supervisor) { b.sup = s }

// HandleCardAction processes bridge-specific card callbacks (pending prompt
// choices and sub-agent views). Returns nil when not handled here.
func (b *Bridge) HandleCardAction(ctx context.Context, action *types.FeishuCardAction) map[string]any {
	value := action.Action.Value
	switch value["action"] {
	case "command_execute":
		cmd := value["command"]
		if cmd == "" {
			return nil
		}
		if isNewCommand(cmd) {
			reply := b.createAndBindSession(ctx, action.OpenChatID, action.OpenChatID)
			if reply != "" {
				b.sendText(action.OpenChatID, reply)
			}
			return nil
		}
		reply, handled := b.commands.Handle(&command.Context{
			Ctx: ctx, ChatID: action.OpenChatID, Text: cmd, Gateway: b.gateway, Log: b.log,
		})
		if !handled {
			return nil
		}
		if strings.TrimSpace(cmd) == "/help" {
			_, _ = b.client.SendMessage(ctx, action.OpenChatID, "interactive", feishu.BuildHelpCard())
		} else if reply != "" {
			b.sendText(action.OpenChatID, reply)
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
				// Abort the running turn, then send the queued prompt.
				_ = b.gateway.Abort(ctx, value["sessionID"])
				go b.processMessageWith(ctx, p.Msg, p.Text, nil)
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
				b.sendText(chatID, full)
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
	for _, action := range b.proc.Process(ev) {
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
	}
	// Replace @_user_N placeholders with names, strip our own mention.
	text = media.ResolveMentions(text, ev.Mentions, b.botID)

	// First message in this chat: send the command menu and inject Lark context.
	firstGreeting := b.welcome.ShouldGreet(ev.ChatID, b.cfg.Feishu.AppID)
	if firstGreeting {
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive", feishu.BuildHelpCard())
		text = fmt.Sprintf("[Lark context] chat=%s sender=%s attachments=%s\n%s",
			ev.ChatID, ev.Sender.SenderID.OpenID, media.AttachmentsDir(b.cfg), text)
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
	key := feishuKey(ev)

	if sessionID == "" || files != nil {
		b.log.Debug("debouncing Lark message id=%s key=%s", ev.MessageID, key)
		b.progress.Start(ctx, ev.MessageID)
		b.debounce.Add(key, debounce.Item{Text: text, Files: files, Msg: ev})
		return
	}
	// If this session is already streaming a reply, queue instead of starting a
	// second concurrent turn that would mix two answers into one card.
	b.mu.Lock()
	_, busy := b.cards[ev.ChatID]
	b.mu.Unlock()
	if busy {
		pendingID := b.pending.Add(sessionID, text, ev.ChatID, ev)
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive",
			feishu.BuildPendingPromptCard(pendingID, text, sessionID))
		return
	}
	b.processMessageWith(ctx, ev, text, files)
}

func (b *Bridge) processMessageWith(ctx context.Context, ev *types.FeishuMessageEvent, text string, files []map[string]string) error {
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
		// Reuse only a root session for the configured working directory. Using
		// an arbitrary session from another project leaks unrelated context and
		// makes commands run in the wrong directory.
		sessions, err := b.gateway.ListSessions(ctx, "null")
		if err == nil && len(sessions) > 0 {
			sessionID = sessions[0].ID
			b.log.Info("reusing existing opencode session %s", sessionID)
			// Mark owned immediately so SessionObserver does not treat this
			// session as an external TUI session and forward a duplicate reply.
			b.proc.Own(sessionID)
			_ = b.store.Upsert(types.SessionMapping{FeishuKey: key, SessionID: sessionID,
				Agent: sessions[0].Agent, CreatedAt: time.Now().UnixMilli(), LastActive: time.Now().UnixMilli(), IsBound: true})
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

	concise := b.replyMode.Get(ev.ChatID)
	card := b.newCard(ev.ChatID, concise)
	b.progress.Start(ctx, ev.MessageID)

	b.proc.Own(sessionID)
	var fullText string
	var unsub func()
	var once sync.Once
	var watchdog *time.Timer

	closeTurn := func(state, errText string) {
		once.Do(func() {
			if watchdog != nil {
				watchdog.Stop()
			}
			status := "✅ 已完成"
			final := fullText
			switch state {
			case "error":
				status = "❌ 失败"
				if final == "" {
					final = "❌ 本轮失败：" + errText
				}
			case "interrupted":
				status = "⚠️ 已中断"
				if final == "" {
					final = "⚠️ 本轮已中断"
				}
			default:
				if final == "" {
					final = "（无回复）"
				}
			}
			b.progress.Stop(context.Background(), ev.MessageID)
			_ = media.SendOutbound(context.Background(), b.cfg, b.client, ev.ChatID, media.ExtractPaths(fullText))
			card.Close(final, status)
			b.mu.Lock()
			delete(b.cards, ev.ChatID)
			delete(b.lastText, sessionID)
			delete(b.chatSession, ev.ChatID)
			b.mu.Unlock()
			if b.registry != nil {
				b.registry.Unregister(ev.ChatID)
			}
			unsub()
			b.proc.Unown(sessionID)
			for _, item := range b.pending.Drain(sessionID) {
				go b.processMessageWith(context.Background(), item.Msg, item.Text, nil)
			}
		})
	}

	unsub = b.listeners.Add(sessionID, func(payload map[string]any) {
		// Any activity resets the turn-end watchdog (JS IDLE_CLOSE_MS = 120s).
		if watchdog != nil {
			watchdog.Reset(5 * time.Minute)
		}
		if payload["text"] != nil {
			fullText = payload["text"].(string)
			card.SetText(fullText)
			return
		}
		if payload["tool"] == true {
			card.AddTool(fmt.Sprint(payload["id"]), fmt.Sprint(payload["name"]),
				fmt.Sprint(payload["title"]), fmt.Sprint(payload["state"]))
			return
		}
		if payload["usage"] != nil {
			card.SetStatus("⏳ 运行中… · " + fmt.Sprint(payload["usage"]))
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

	watchdog = time.AfterFunc(5*time.Minute, func() {
		b.log.Warn("turn watchdog fired for session %s — closing card as interrupted", sessionID)
		closeTurn("interrupted", "")
	})

	if b.sup != nil {
		b.sup.Touch()
	}
	b.log.Info("sending Lark message %s to opencode session %s", ev.MessageID, sessionID)
	err = b.gateway.SendPrompt(ctx, sessionID, text, files)
	if err != nil {
		b.log.Error("send prompt: %v", err)
		if watchdog != nil {
			watchdog.Stop()
		}
		// 404 self-healing: drop mapping and retry once.
		if strings.Contains(err.Error(), "404") {
			_ = b.store.Delete(key)
			unsub()
			b.proc.Unown(sessionID)
			return b.processMessageWith(ctx, ev, text, files)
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
	reply, handled := b.commands.Handle(&command.Context{
		Ctx: ctx, ChatID: ev.ChatID, SessionID: sessionID, Text: text, Gateway: b.gateway, Log: b.log,
	})
	if !handled {
		return
	}
	if strings.TrimSpace(text) == "/help" {
		_, _ = b.client.SendMessage(context.Background(), ev.ChatID, "interactive", feishu.BuildHelpCard())
		return
	}
	b.sendText(ev.ChatID, reply)
	if strings.HasPrefix(text, "/回复") {
		parts := strings.Fields(text)
		if len(parts) > 1 {
			b.replyMode.Set(ev.ChatID, parts[1] == "简洁")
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

func feishuKey(ev *types.FeishuMessageEvent) string {
	if ev.ChatType == "group" && ev.RootID != "" {
		return ev.ChatID + ":" + ev.RootID
	}
	if ev.ChatType == "group" && ev.MessageID != "" {
		return ev.ChatID + ":" + ev.MessageID
	}
	return ev.ChatID
}
