// Package handler wires Feishu messages to opencode prompts and back.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
	"github.com/idealisan/opencode-lark-go/internal/session"
	"github.com/idealisan/opencode-lark-go/internal/streaming"
	"github.com/idealisan/opencode-lark-go/internal/types"
	"github.com/idealisan/opencode-lark-go/internal/utils"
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

	mu        sync.Mutex
	dedup     map[string]time.Time
	cards     map[string]*feishu.StreamingCard
	listeners *utils.Listeners
	lastText  map[string]string
}

func New(cfg *config.Config, gateway *opencode.Gateway, client *feishu.Client,
	ws *feishu.WSClient, store *session.Store, log Logger, botID string) *Bridge {
	return &Bridge{
		cfg:       cfg,
		gateway:   gateway,
		client:    client,
		ws:        ws,
		store:     store,
		proc:      streaming.NewProcessor(),
		log:       log,
		botID:     botID,
		dedup:     map[string]time.Time{},
		cards:     map[string]*feishu.StreamingCard{},
		listeners: utils.NewListeners(),
		lastText:  map[string]string{},
	}
}

func (b *Bridge) Run(ctx context.Context, events <-chan opencode.Event) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-events:
			b.onEvent(ev)
		case wsEv := <-b.ws.Events():
			switch wsEv.Type {
			case "im.message.receive_v1":
				if ev := feishu.NormalizeMessage(wsEv.Body); ev != nil {
					go b.onMessage(ctx, ev)
				}
			case "card.action.trigger":
				// Card callbacks are handled by the webhook server when enabled.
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

		case streaming.ActSessionIdle:
			b.listeners.Emit(action.SessionID, map[string]any{
				"idle": true, "state": action.State, "error": action.Error,
			})
		}
	}
}

func (b *Bridge) onMessage(ctx context.Context, ev *types.FeishuMessageEvent) {
	if ev.Sender.SenderType == "app" {
		return
	}
	if ev.ChatType == "group" {
		if b.botID == "" {
			b.log.Warn("bot open_id unavailable — ignoring group message to avoid replying to everything")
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
			return
		}
	}

	// Dedup by event/message id.
	b.mu.Lock()
	if last, ok := b.dedup[ev.EventID]; ok && time.Since(last) < 10*time.Minute {
		b.mu.Unlock()
		return
	}
	b.dedup[ev.EventID] = time.Now()
	b.mu.Unlock()

	text := extractText(ev.Message.Content)
	if strings.TrimSpace(text) == "" {
		return
	}

	key := feishuKey(ev)
	mapping, err := b.store.Get(key)
	if err != nil {
		b.log.Warn("session lookup: %v", err)
		return
	}
	var sessionID string
	if mapping != nil {
		sessionID = mapping.SessionID
		_ = b.store.Touch(key)
	} else {
		sessions, err := b.gateway.ListSessions(ctx, "null")
		if err == nil && len(sessions) > 0 {
			sessionID = sessions[0].ID
			_ = b.store.Upsert(types.SessionMapping{
				FeishuKey: key, SessionID: sessionID, Agent: sessions[0].Agent,
				CreatedAt: time.Now().UnixMilli(), LastActive: time.Now().UnixMilli(), IsBound: true,
			})
		} else {
			s, err := b.gateway.CreateSession(ctx, "Feishu chat "+key)
			if err != nil {
				b.log.Error("create session: %v", err)
				return
			}
			sessionID = s.ID
			_ = b.store.Upsert(types.SessionMapping{
				FeishuKey: key, SessionID: sessionID, Agent: s.Agent,
				CreatedAt: time.Now().UnixMilli(), LastActive: time.Now().UnixMilli(),
			})
		}
	}

	// Register listener before sending the prompt so no delta is missed.
	b.proc.Own(sessionID)
	var fullText string
	var unsub func()
	unsub = b.listeners.Add(sessionID, func(payload map[string]any) {
		card := b.cardFor(ev.ChatID)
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
		if payload["idle"] == true {
			state := fmt.Sprint(payload["state"])
			status := "✅ 已完成"
			final := fullText
			switch state {
			case "error":
				status = "❌ 失败"
				if final == "" {
					final = "❌ 本轮失败：" + fmt.Sprint(payload["error"])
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
			card.Close(final, status)
			b.mu.Lock()
			delete(b.cards, ev.ChatID)
			delete(b.lastText, sessionID)
			b.mu.Unlock()
			unsub()
			b.proc.Unown(sessionID)
		}
	})

	if err := b.gateway.SendPrompt(ctx, sessionID, text, nil); err != nil {
		b.log.Error("send prompt: %v", err)
		unsub()
		b.proc.Unown(sessionID)
	}
}

func (b *Bridge) cardFor(chatID string) *feishu.StreamingCard {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.cards[chatID]; c != nil {
		return c
	}
	c := feishu.NewStreamingCard(b.client, chatID, false)
	b.cards[chatID] = c
	return c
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

func extractText(content string) string {
	var obj struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &obj); err == nil && obj.Text != "" {
		return obj.Text
	}
	return content
}
