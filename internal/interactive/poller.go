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
	"github.com/idealisan/opencode-lark-go/internal/types"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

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
	// chatForSession resolves the chat bound to a session, so a form or
	// permission card goes to the right conversation instead of whichever
	// chat happened to send the last message.
	chatForSession func(string) string

	mu        sync.Mutex
	forms     map[string]bool
	perms     map[string]bool
	questions map[string]bool
	formsData map[string]*opencode.FormInfo
	stop      chan struct{}
	closeOnce sync.Once
}

func New(gateway *opencode.Gateway, client *feishu.Client, chatID string, log Logger) *Poller {
	return &Poller{
		gateway: gateway, client: client, chatID: chatID, log: log,
		forms: map[string]bool{}, perms: map[string]bool{}, questions: map[string]bool{},
		formsData: map[string]*opencode.FormInfo{},
		stop:      make(chan struct{}),
	}
}

func (p *Poller) Close() {
	p.closeOnce.Do(func() { close(p.stop) })
}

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
		}
	}
}

// SetChatForSession injects a session→chat resolver (from the session store).
func (p *Poller) SetChatForSession(fn func(string) string) {
	p.mu.Lock()
	p.chatForSession = fn
	p.mu.Unlock()
}

func (p *Poller) send(card string) { p.sendTo("", card) }

func (p *Poller) sendTo(sessionID, card string) {
	chat := ""
	if sessionID != "" {
		p.mu.Lock()
		fn := p.chatForSession
		p.mu.Unlock()
		if fn != nil {
			chat = fn(sessionID)
		}
	}
	if chat == "" {
		chat = p.targetChat() // fallback to the last active chat
	}
	if chat == "" {
		return
	}
	_, _ = p.client.SendMessage(context.Background(), chat, "interactive", card)
}

func (p *Poller) pollForms(ctx context.Context) {
	forms, err := p.gateway.ListForms(ctx)
	if err != nil {
		return
	}
	for i := range forms {
		form := &forms[i]
		p.mu.Lock()
		seen := p.forms[form.ID]
		p.forms[form.ID] = true
		p.formsData[form.ID] = form
		p.mu.Unlock()
		if seen {
			continue
		}
		p.sendTo(form.SessionID, feishu.BuildFormCard(form))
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
		// Build the same three-button permission card as the JS version.
		card := map[string]any{
			"config": map[string]any{"wide_screen_mode": true},
			"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": "权限请求"}, "template": "orange"},
			"elements": []map[string]any{
				{"tag": "markdown", "content": fmt.Sprintf("**%s**\n%s", perm.Action, title)},
				{"tag": "action", "actions": []map[string]any{
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "允许一次"}, "type": "primary",
						"value": map[string]any{"action": "permission_reply", "id": perm.ID, "sessionID": perm.SessionID, "reply": "once"}},
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "总是允许"}, "type": "default",
						"value": map[string]any{"action": "permission_reply", "id": perm.ID, "sessionID": perm.SessionID, "reply": "always"}},
					{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": "拒绝"}, "type": "danger",
						"value": map[string]any{"action": "permission_reply", "id": perm.ID, "sessionID": perm.SessionID, "reply": "reject"}},
				}},
			},
		}
		b, _ := jsonMarshal(card)
		p.sendTo(perm.SessionID, string(b))
	}
}

// HandleAction processes a card button callback, mirroring the JS
// interactive-card-response.ts: returns a toast + optional updated card.
func (p *Poller) HandleAction(ctx context.Context, action *types.FeishuCardAction) map[string]any {
	value := action.Action.Value
	actionType := value["action"]

	switch actionType {
	case "form_submit":
		return p.handleFormSubmit(ctx, action, value)
	case "permission_reply":
		reply := value["reply"]
		if err := p.gateway.ReplyPermission(ctx, value["sessionID"], value["id"], reply, ""); err != nil {
			return map[string]any{"toast": map[string]any{"type": "error", "content": "回复失败：" + err.Error()}}
		}
		label := map[string]string{"once": "Allowed (once)", "always": "Always allowed", "reject": "Rejected"}[reply]
		if label == "" {
			label = reply
		}
		content := "✅ " + label
		typ := "success"
		if reply == "reject" {
			content = "❌ " + label
			typ = "warning"
		}
		return map[string]any{
			"toast": map[string]any{"type": typ, "content": content},
			"card":  map[string]any{"type": "raw", "data": answeredPermissionCard(reply)},
		}
	case "pending_prompt":
		choice := value["choice"]
		if choice == "" || choice == "steer" {
			choice = "queue"
		}
		label := map[string]string{"queue": "已排队…", "interrupt": "已打断，正在发送…", "cancel": "已取消"}[choice]
		typ := "success"
		if choice == "cancel" {
			typ = "info"
		}
		return map[string]any{
			"toast": map[string]any{"type": typ, "content": label},
			"card":  map[string]any{"type": "raw", "data": feishu.BuildPendingResolvedCard(choice)},
		}
	case "opencode_restart":
		content := "正在重启 opencode 服务…"
		if value["choice"] == "later" {
			content = "好的，下一条消息时启动新版本"
		}
		return map[string]any{"toast": map[string]any{"type": "info", "content": content}}
	// The actions below are handled by bridge.HandleCardAction, which the
	// caller tries first. Returning nil here means "not handled" so the
	// caller can fall through — never show a misleading "do it in the
	// terminal" toast for a button that has a real in-app implementation.
	case "view_subagent", "model_menu", "session_connect", "idle_stop":
		return nil
	}
	// Unknown actions are intentionally silent; a fallback toast here would
	// mislead users into thinking an unimplemented button did something.
	return nil
}

func (p *Poller) handleFormSubmit(ctx context.Context, action *types.FeishuCardAction, value map[string]string) map[string]any {
	formID := value["formId"]
	sessionID := value["sessionId"]
	p.mu.Lock()
	form := p.formsData[formID]
	p.mu.Unlock()

	values := map[string]any{}
	for k, v := range action.Action.FormValue {
		values[k] = v
	}
	// Single-choice button answers carry the choice directly.
	if field := value["field"]; field != "" && value["choice"] != "" {
		values[field] = value["choice"]
	}
	if form == nil {
		// Fallback: use form values as-is.
		if err := p.gateway.ReplyForm(ctx, sessionID, formID, values); err != nil {
			return map[string]any{"toast": map[string]any{"type": "error", "content": "提交失败：" + err.Error()}}
		}
		return map[string]any{"toast": map[string]any{"type": "info", "content": "正在提交选择…"}}
	}
	answer := feishu.FormAnswer(form, values)
	if err := p.gateway.ReplyForm(ctx, sessionID, formID, answer); err != nil {
		return map[string]any{"toast": map[string]any{"type": "error", "content": "提交失败：" + err.Error()}}
	}
	return map[string]any{
		"toast": map[string]any{"type": "info", "content": "正在提交选择…"},
		"card":  map[string]any{"type": "raw", "data": feishu.BuildAnsweredFormCard()},
	}
}

func answeredPermissionCard(reply string) string {
	labels := map[string]string{"once": "Allowed (once)", "always": "Always allowed", "reject": "Rejected"}
	label := labels[reply]
	rejected := reply == "reject"
	title := "✅ Permission Request Resolved"
	tmpl := "green"
	if label != "" {
		if rejected {
			title = "❌ Permission: " + label
			tmpl = "red"
		} else {
			title = "✅ Permission: " + label
		}
	}
	content := "**Status:** Already handled in opencode TUI."
	if label != "" {
		content = "**Decision:** " + label
	}
	b, _ := jsonMarshal(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   map[string]any{"title": map[string]any{"tag": "plain_text", "content": title}, "template": tmpl},
		"elements": []map[string]any{{"tag": "div", "text": map[string]any{"tag": "lark_md", "content": content}}},
	})
	return string(b)
}
