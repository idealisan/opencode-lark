// Package subagent tracks child sessions discovered during a turn.
package subagent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Task struct {
	ID        string
	Prompt    string
	Agent     string
	SessionID string
	Status    string
}

type Tracker struct {
	gateway *opencode.Gateway
	mu      sync.Mutex
	tasks   map[string]*Task
}

func New(gateway *opencode.Gateway) *Tracker {
	return &Tracker{gateway: gateway, tasks: map[string]*Task{}}
}

func (t *Tracker) Add(id, prompt, agent string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tasks[id]; !ok {
		t.tasks[id] = &Task{ID: id, Prompt: prompt, Agent: agent, Status: "running"}
	}
}

// Summary builds a markdown summary of all known subtasks.
func (t *Tracker) Summary(ctx context.Context) string {
	t.mu.Lock()
	tasks := make([]*Task, 0, len(t.tasks))
	for _, task := range t.tasks {
		tasks = append(tasks, task)
	}
	t.mu.Unlock()
	if len(tasks) == 0 {
		return ""
	}
	out := "**子代理任务**\n"
	for _, task := range tasks {
		if task.SessionID == "" {
			children, err := t.gateway.Children(ctx, task.ID)
			if err == nil && len(children) > 0 {
				task.SessionID = children[0].ID
			}
		}
		fmt.Fprintf(&outWriter{&out}, "- %s · %s（%s）\n", task.Agent, task.Prompt, task.Status)
	}
	return out
}

// ChildSessionID resolves the real opencode child session id for a discovered
// subtask, looking it up once via /api/session and caching it on the task.
func (t *Tracker) ChildSessionID(ctx context.Context, callID string) string {
	t.mu.Lock()
	task := t.tasks[callID]
	t.mu.Unlock()
	if task == nil {
		return ""
	}
	if task.SessionID != "" {
		return task.SessionID
	}
	children, err := t.gateway.Children(ctx, callID)
	if err != nil || len(children) == 0 {
		return ""
	}
	t.mu.Lock()
	task.SessionID = children[0].ID
	t.mu.Unlock()
	return task.SessionID
}

// GetChildMessages returns a compact, display-ready summary of a child
// session's messages, for the view_subagent card.
func (t *Tracker) GetChildMessages(ctx context.Context, sessionID string, limit int) ([]MessageSummary, error) {
	msgs, err := t.gateway.Messages(ctx, sessionID, limit, "asc")
	if err != nil {
		return nil, err
	}
	out := make([]MessageSummary, 0, len(msgs))
	for _, raw := range msgs {
		summary, ok := parseMessageSummary(raw)
		if ok {
			out = append(out, summary)
		}
	}
	return out, nil
}

// parseMessageSummary maps one /api/session/{id}/message entry to a display
// summary. opencode v2.4.2 stores the role in the top-level "type" field and
// the body in "content" (text parts and tool parts); older versions used
// "role"/"text"/"toolCalls" or "parts". All shapes are accepted here.
func parseMessageSummary(raw json.RawMessage) (MessageSummary, bool) {
	var m struct {
		Type string `json:"type"`
		Role string `json:"role"`
		Text string `json:"text"`
		Info struct {
			Role string `json:"role"`
		} `json:"info"`
		Parts   []part `json:"parts"`
		Content []part `json:"content"`
		// Legacy toolCalls array (pre-content messages).
		ToolCalls []json.RawMessage `json:"toolCalls"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return MessageSummary{}, false
	}

	role := m.Type // v2.4.2: type == "user" / "assistant"
	if role == "" {
		role = m.Role
	}
	if role == "" {
		role = m.Info.Role
	}
	if role == "" {
		role = "unknown"
	}

	text := m.Text
	if text == "" {
		for _, p := range m.Parts { // legacy parts[] shape
			if p.Type == "text" {
				text += p.Text
			}
		}
	}
	if text == "" {
		for _, p := range m.Content { // v2.4.2: content[] with type=text
			if p.Type == "text" {
				text += p.Text
			}
		}
	}

	summary := MessageSummary{Role: role, Text: text}
	for _, p := range m.Content { // v2.4.2: tool parts carry the tool name inline
		if p.Type == "tool" {
			name := p.Name
			if name == "" {
				name = p.Tool // some versions use "tool" instead of "name"
			}
			if name == "" {
				name = "unknown"
			}
			summary.ToolCalls = append(summary.ToolCalls, name)
		}
	}
	if len(summary.ToolCalls) == 0 {
		for _, tc := range m.ToolCalls { // legacy toolCalls[] shape
			var obj map[string]any
			name := "unknown"
			if json.Unmarshal(tc, &obj) == nil {
				if n, ok := obj["name"].(string); ok && n != "" {
					name = n
				}
			}
			summary.ToolCalls = append(summary.ToolCalls, name)
		}
	}
	if text == "" && len(summary.ToolCalls) == 0 {
		return MessageSummary{}, false
	}
	return summary, true
}

type part struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
	Tool string `json:"tool"`
}

// MessageSummary is one message in the view_subagent card.
type MessageSummary struct {
	Role      string
	Text      string
	ToolCalls []string
}

type outWriter struct{ s *string }

func (w *outWriter) Write(p []byte) (int, error) {
	*w.s += string(p)
	return len(p), nil
}
