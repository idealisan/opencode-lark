// Package interactive polls opencode forms/questions/permissions and drives
// Feishu interactive cards for them.
package interactive

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Logger interface {
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
}

type Poller struct {
	gateway *opencode.Gateway
	client  *feishu.Client
	log     Logger
	chatID  string

	mu        sync.Mutex
	forms     map[string]bool
	perms     map[string]bool
	questions map[string]bool
	stop      chan struct{}
}

func New(gateway *opencode.Gateway, client *feishu.Client, chatID string, log Logger) *Poller {
	return &Poller{
		gateway: gateway, client: client, chatID: chatID, log: log,
		forms: map[string]bool{}, perms: map[string]bool{}, questions: map[string]bool{},
		stop: make(chan struct{}),
	}
}

func (p *Poller) Close() { close(p.stop) }

// SetChatID updates the chat where interactive cards are posted.
func (p *Poller) SetChatID(chatID string) {
	p.mu.Lock()
	p.chatID = chatID
	p.mu.Unlock()
}

func (p *Poller) targetChat() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.chatID
}

// Run polls every 3 seconds until stopped.
func (p *Poller) Run(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.stop:
			return
		case <-ticker.C:
			p.pollForms(ctx)
			p.pollPermissions(ctx)
			p.pollQuestions(ctx)
		}
	}
}

func (p *Poller) pollForms(ctx context.Context) {
	forms, err := p.gateway.ListForms(ctx)
	if err != nil {
		return
	}
	for _, form := range forms {
		p.mu.Lock()
		seen := p.forms[form.ID]
		p.forms[form.ID] = true
		p.mu.Unlock()
		if seen {
			continue
		}
		elements := []map[string]any{}
		for _, f := range form.Fields {
			label := f.Title
			if label == "" {
				label = f.Key
			}
			switch f.Type {
			case "select", "multi_select":
				options := make([]map[string]any, 0, len(f.Options))
				for _, o := range f.Options {
					options = append(options, map[string]any{"text": map[string]any{"tag": "plain_text", "content": o}, "value": o})
				}
				elements = append(elements, map[string]any{
					"tag": "select", "name": f.Key, "placeholder": map[string]any{"tag": "plain_text", "content": label},
					"options": options, "multi": f.Type == "multi_select",
				})
			default:
				elements = append(elements, map[string]any{
					"tag": "input", "name": f.Key, "placeholder": map[string]any{"tag": "plain_text", "content": label},
				})
			}
		}
		elements = append(elements, map[string]any{
			"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "提交"},
			"type": "primary", "action": map[string]any{"tag": "button", "value": map[string]string{"kind": "form", "id": form.ID, "sessionID": form.SessionID}},
		})
		card := map[string]any{
			"schema": "2.0",
			"config": map[string]any{"wide_screen_mode": true},
			"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": form.Title}, "template": "blue"},
			"body":   map[string]any{"elements": elements},
		}
		data, _ := json.Marshal(card)
		_, _ = p.client.SendMessage(context.Background(), p.targetChat(), "interactive", string(data))
		if p.log != nil {
			p.log.Info("form card sent: %s", form.ID)
		}
	}
}

func (p *Poller) pollPermissions(ctx context.Context) {
	perms, err := p.gateway.ListPermissions(ctx)
	if err != nil {
		return
	}
	for _, perm := range perms {
		p.mu.Lock()
		seen := p.perms[perm.ID]
		p.perms[perm.ID] = true
		p.mu.Unlock()
		if seen {
			continue
		}
		title := perm.Action
		if len(perm.Resources) > 0 {
			title = perm.Resources[0]
		}
		card := map[string]any{
			"schema": "2.0",
			"config": map[string]any{"wide_screen_mode": true},
			"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": "权限请求"}, "template": "orange"},
			"body": map[string]any{"elements": []map[string]any{
				{"tag": "markdown", "content": fmt.Sprintf("**%s**\n%s", perm.Action, title)},
				{"tag": "action_group", "actions": []map[string]any{
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "允许一次"}, "value": map[string]string{"kind": "perm", "id": perm.ID, "sessionID": perm.SessionID, "decision": "once"}},
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "总是允许"}, "value": map[string]string{"kind": "perm", "id": perm.ID, "sessionID": perm.SessionID, "decision": "always"}},
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "拒绝"}, "value": map[string]string{"kind": "perm", "id": perm.ID, "sessionID": perm.SessionID, "decision": "reject"}},
				}},
			}},
		}
		data, _ := json.Marshal(card)
		_, _ = p.client.SendMessage(context.Background(), p.targetChat(), "interactive", string(data))
	}
}

func (p *Poller) pollQuestions(ctx context.Context) {
	questions, err := p.gateway.ListQuestions(ctx)
	if err != nil {
		return
	}
	for _, q := range questions {
		p.mu.Lock()
		seen := p.questions[q.ID]
		p.questions[q.ID] = true
		p.mu.Unlock()
		if seen {
			continue
		}
		card := map[string]any{
			"schema": "2.0",
			"config": map[string]any{"wide_screen_mode": true},
			"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": "问题"}, "template": "purple"},
			"body": map[string]any{"elements": []map[string]any{
				{"tag": "markdown", "content": "agent 正在等待回答，请在卡片中操作"},
			}},
		}
		data, _ := json.Marshal(card)
		_, _ = p.client.SendMessage(context.Background(), p.targetChat(), "interactive", string(data))
	}
}

// HandleAction processes a card button callback.
func (p *Poller) HandleAction(ctx context.Context, action *struct {
	Tag       string
	Value     map[string]string
	FormValue map[string]any
}) map[string]any {
	kind := action.Value["kind"]
	switch kind {
	case "form":
		answer := map[string]any{}
		for k, v := range action.FormValue {
			answer[k] = v
		}
		if err := p.gateway.ReplyForm(ctx, action.Value["sessionID"], action.Value["id"], answer); err != nil {
			return map[string]any{"toast": map[string]any{"content": "提交失败：" + err.Error(), "type": "error"}}
		}
		return map[string]any{"toast": map[string]any{"content": "已提交", "type": "success"}}
	case "perm":
		if err := p.gateway.ReplyPermission(ctx, action.Value["sessionID"], action.Value["id"], action.Value["decision"], ""); err != nil {
			return map[string]any{"toast": map[string]any{"content": "回复失败：" + err.Error(), "type": "error"}}
		}
		return map[string]any{"toast": map[string]any{"content": "已回复", "type": "success"}}
	}
	return map[string]any{"toast": map[string]any{"content": "收到", "type": "info"}}
}
