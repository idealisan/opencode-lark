// Package subagent tracks child sessions discovered during a turn.
package subagent

import (
	"context"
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

type outWriter struct{ s *string }

func (w *outWriter) Write(p []byte) (int, error) {
	*w.s += string(p)
	return len(p), nil
}
