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

// SummaryWithLinks builds a markdown summary where each subtask has a
// clickable view_subagent link, mirroring JS streaming-card.addSubtaskButton.
func (t *Tracker) SummaryWithLinks(ctx context.Context) string {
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
		link := ""
		if task.SessionID != "" {
			link = fmt.Sprintf(" 🔗 [查看](https://example.com/view_subagent?childSessionId=%s)", task.SessionID)
		}
		fmt.Fprintf(&outWriter{&out}, "- %s · %s（%s）%s\n", task.Agent, task.Prompt, task.Status, link)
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
		var m struct {
			Role string `json:"role"`
			Info struct {
				Role string `json:"role"`
			} `json:"info"`
			Text      string `json:"text"`
			ToolCalls []any  `json:"toolCalls"`
			Parts     []struct {
				Type  string `json:"type"`
				Text  string `json:"text"`
				State struct {
					Status string `json:"status"`
				} `json:"state"`
			} `json:"parts"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role := m.Info.Role
		if role == "" {
			role = m.Role
		}
		text := m.Text
		if text == "" {
			for _, p := range m.Parts {
				if p.Type == "text" && p.Text != "" {
					text += p.Text
				}
			}
		}
		if text == "" {
			continue
		}
		summary := MessageSummary{Role: role, Text: text}
		for _, tc := range m.ToolCalls {
			name := "unknown"
			if obj, ok := tc.(map[string]any); ok {
				if n, ok := obj["name"].(string); ok && n != "" {
					name = n
				}
			}
			summary.ToolCalls = append(summary.ToolCalls, name)
		}
		out = append(out, summary)
	}
	return out, nil
}

// MessageSummary is one message in the view_subagent card.
type MessageSummary struct {
	Role      string
	Text      string
	ToolCalls []string
}

// GetTask returns a task by child session id.
func (t *Tracker) GetTask(sessionID string) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, task := range t.tasks {
		if task.SessionID == sessionID {
			return task
		}
	}
	return nil
}

type outWriter struct{ s *string }

func (w *outWriter) Write(p []byte) (int, error) {
	*w.s += string(p)
	return len(p), nil
}
