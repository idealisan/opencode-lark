// Package streaming parses opencode SSE events into bridge actions.
package streaming

import (
	"fmt"
	"strings"
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type ActionType string

const (
	ActTextDelta   ActionType = "text_delta"
	ActTool        ActionType = "tool"
	ActSessionIdle ActionType = "session_idle"
	ActUsage       ActionType = "usage"
	ActSubtask     ActionType = "subtask"
)

type Action struct {
	Type      ActionType
	SessionID string
	Text      string
	CallID    string
	ToolName  string
	Title     string
	State     string
	Outcome   string
	Error     string
	Usage     string
}

// Processor converts raw events to actions and filters to owned sessions.
type Processor struct {
	mu        sync.Mutex
	owned     map[string]bool
	toolNames map[string]string
	reasoning map[string]bool
}

func NewProcessor() *Processor {
	return &Processor{
		owned:     map[string]bool{},
		toolNames: map[string]string{},
		reasoning: map[string]bool{},
	}
}

func (p *Processor) Own(id string)   { p.mu.Lock(); p.owned[id] = true; p.mu.Unlock() }
func (p *Processor) Unown(id string) { p.mu.Lock(); delete(p.owned, id); p.mu.Unlock() }

// IsOwned reports whether a session was started by this bridge.
func (p *Processor) IsOwned(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owned[id]
}

func (p *Processor) isOwned(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owned[id]
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func nested(obj map[string]any, key string) map[string]any {
	if v, ok := obj[key].(map[string]any); ok {
		return v
	}
	return nil
}

// Process converts one raw event into zero or more actions.
func (p *Processor) Process(ev opencode.Event) []Action {
	payload := ev.Payload()
	if payload == nil {
		return nil
	}
	sid := str(payload["sessionID"])
	if sid == "" && nested(payload, "part") != nil {
		sid = str(nested(payload, "part")["sessionID"])
	}

	switch ev.Type {
	case "session.text.delta", "session.next.text.delta":
		if !p.isOwned(sid) {
			return nil
		}
		delta := str(payload["delta"])
		if delta == "" {
			return nil
		}
		return []Action{{Type: ActTextDelta, SessionID: sid, Text: delta}}

	case "message.part.delta":
		if !p.isOwned(sid) {
			return nil
		}
		partID := str(payload["partID"])
		p.mu.Lock()
		reasoning := p.reasoning[partID]
		p.mu.Unlock()
		if reasoning || str(payload["field"]) != "text" {
			return nil
		}
		delta := str(payload["delta"])
		if delta == "" {
			return nil
		}
		return []Action{{Type: ActTextDelta, SessionID: sid, Text: delta}}

	case "message.part.updated":
		if !p.isOwned(sid) {
			return nil
		}
		part := nested(payload, "part")
		if part == nil {
			return nil
		}
		switch str(part["type"]) {
		case "text":
			delta := str(payload["delta"])
			if delta == "" {
				return nil
			}
			return []Action{{Type: ActTextDelta, SessionID: sid, Text: delta}}
		case "reasoning":
			p.mu.Lock()
			p.reasoning[str(part["id"])] = true
			p.mu.Unlock()
		case "tool":
			tool := str(part["tool"])
			state := nested(part, "state")
			status := str(state["status"])
			if status == "" {
				status = "running"
			}
			title := deriveToolTitle(state["input"])
			return []Action{{Type: ActTool, SessionID: sid, CallID: str(part["id"]), ToolName: tool, Title: title, State: status}}
		case "subtask":
			return []Action{{Type: ActSubtask, SessionID: sid, Text: str(part["prompt"]), Title: str(part["description"]), ToolName: str(part["agent"])}}
		}
		return nil

	case "session.tool.input.started":
		id, name := str(payload["id"]), str(payload["name"])
		if id != "" && name != "" {
			p.mu.Lock()
			p.toolNames[id] = name
			p.mu.Unlock()
		}
		return nil

	case "session.tool.called", "session.tool.success", "session.tool.failed":
		if !p.isOwned(sid) {
			return nil
		}
		id := str(payload["id"])
		p.mu.Lock()
		name := p.toolNames[id]
		p.mu.Unlock()
		if name == "" {
			name = "tool"
		}
		state := "running"
		errText := ""
		switch ev.Type {
		case "session.tool.success":
			state = "completed"
		case "session.tool.failed":
			state = "error"
			errText = errorText(payload["error"])
		}
		title := deriveToolTitle(payload["input"])
		return []Action{{Type: ActTool, SessionID: sid, CallID: id, ToolName: name, Title: title, State: state, Error: errText}}

	case "session.execution.succeeded":
		if !p.isOwned(sid) {
			return nil
		}
		return []Action{{Type: ActSessionIdle, SessionID: sid, State: "completed"}}
	case "session.execution.failed":
		if !p.isOwned(sid) {
			return nil
		}
		return []Action{{Type: ActSessionIdle, SessionID: sid, State: "error", Outcome: "failed", Error: errorText(payload["error"])}}
	case "session.execution.interrupted":
		if !p.isOwned(sid) {
			return nil
		}
		return []Action{{Type: ActSessionIdle, SessionID: sid, State: "interrupted", Outcome: "interrupted"}}
	case "session.idle":
		if !p.isOwned(sid) {
			return nil
		}
		return []Action{{Type: ActSessionIdle, SessionID: sid, State: "completed"}}

	case "session.usage.updated":
		if !p.isOwned(sid) {
			return nil
		}
		tokens := nested(payload, "tokens")
		if tokens == nil {
			return nil
		}
		return []Action{{Type: ActUsage, SessionID: sid, Usage: formatUsage(tokens)}}

	case "session.step.started", "session.step.ended":
		return nil
	}
	return nil
}

func errorText(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	if m, ok := v.(map[string]any); ok {
		if s := str(m["message"]); s != "" {
			return s
		}
		return str(m["type"])
	}
	return ""
}

// deriveToolTitle picks the most descriptive field from a tool input.
func deriveToolTitle(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"command", "filePath", "file_path", "path", "pattern", "query", "url", "description", "prompt"} {
		if s := str(m[key]); s != "" {
			s = strings.Join(strings.Fields(s), " ")
			if len(s) > 80 {
				s = "…" + s[len(s)-79:]
			}
			return s
		}
	}
	return ""
}

// formatTokens mirrors src/streaming/usage.ts formatTokens:
// 1234 -> "1.2k", 1_500_000 -> "1.5M", 1_004_600_000 -> "1.00B".
func formatTokens(n int64) string {
	abs := n
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 999_950_000:
		return fmt.Sprintf("%.2fB", float64(n)/1_000_000_000)
	case abs >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case abs >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func nestedNumber(v any, key string) int64 {
	if m, ok := v.(map[string]any); ok {
		return number(m[key])
	}
	return 0
}

func formatUsage(tokens map[string]any) string {
	in := number(tokens["input"])
	out := number(tokens["output"])
	reasoning := number(tokens["reasoning"])
	cacheRead := nestedNumber(tokens["cache"], "read")
	cacheWrite := nestedNumber(tokens["cache"], "write")
	total := in + out + reasoning + cacheRead + cacheWrite
	// Cache hit rate: cache.read / (cache.read + fresh input).
	hit := 0.0
	if cacheRead+in > 0 {
		hit = float64(cacheRead) / float64(cacheRead+in)
	}
	pct := fmt.Sprintf("%.2f", hit*100)
	pct = strings.TrimRight(strings.TrimRight(pct, "0"), ".")
	return fmt.Sprintf("%s total · %s in / %s out · %s reasoning · cache hit %s%%",
		formatTokens(total), formatTokens(in), formatTokens(out), formatTokens(reasoning), pct)
}

func number(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}
