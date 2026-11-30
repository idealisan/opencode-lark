package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const pushInterval = 350 * time.Millisecond

type ToolCall struct {
	ID    string
	Name  string
	Title string
	State string
}

// StreamingCard maintains one Feishu interactive card per chat turn.
// State-based rendering: the full text, tool calls and status are kept as
// state and the card JSON is rebuilt on every sync. This avoids the duplicate
// text bug caused by treating cumulative deltas as incremental appends.
type StreamingCard struct {
	mu        sync.Mutex
	client    *Client
	chatID    string
	messageID string

	fullText string
	status   string
	tools    []ToolCall
	// subtaskButton adds a clickable "查看子任务" action to the card body.
	subtaskButtonID    string
	subtaskButtonLabel string
	concise            bool
	closed             bool
	closeOnce          sync.Once
	textDirty          bool
	toolDirty          bool

	lastSync    time.Time
	lastContent string
	sealed      bool
	registry    *CardRegistry
	done        chan struct{}
	queue       chan struct{}
}

// SetRegistry attaches a state registry for persistence and card sealing.
func (c *StreamingCard) SetRegistry(r *CardRegistry) {
	c.mu.Lock()
	c.registry = r
	c.mu.Unlock()
}

func NewStreamingCard(client *Client, chatID string, concise bool) *StreamingCard {
	c := &StreamingCard{
		client:  client,
		chatID:  chatID,
		concise: concise,
		done:    make(chan struct{}),
		queue:   make(chan struct{}, 1),
	}
	c.queue <- struct{}{}
	go c.throttleLoop()
	return c
}

func (c *StreamingCard) throttleLoop() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			c.mu.Lock()
			dirty := c.textDirty || c.toolDirty
			c.textDirty = false
			c.toolDirty = false
			c.mu.Unlock()
			if dirty {
				c.sync(false)
			}
		}
	}
}

// SetText replaces the whole accumulated text (deltas are cumulative).
func (c *StreamingCard) SetText(text string) {
	c.mu.Lock()
	c.fullText = text
	c.textDirty = true
	c.mu.Unlock()
}

func (c *StreamingCard) AddTool(id, name, title, state string) {
	if c.concise {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	found := -1
	for i := range c.tools {
		if c.tools[i].ID == id {
			found = i
			break
		}
	}
	if found >= 0 {
		c.tools[found].State = state
		if title != "" {
			c.tools[found].Title = title
		}
	} else {
		c.tools = append(c.tools, ToolCall{ID: id, Name: name, Title: title, State: state})
	}
	c.toolDirty = true
}

// SetSubtaskButton adds/last-wins a clickable view_subagent button.
func (c *StreamingCard) SetSubtaskButton(childID, label string) {
	c.mu.Lock()
	c.subtaskButtonID = childID
	c.subtaskButtonLabel = label
	c.toolDirty = true
	c.mu.Unlock()
}

func (c *StreamingCard) SetStatus(status string) {
	if c.concise {
		return
	}
	c.mu.Lock()
	c.status = status
	c.toolDirty = true
	c.mu.Unlock()
}

func (c *StreamingCard) buildElements() []map[string]any {
	elements := make([]map[string]any, 0, len(c.tools)+2)
	if strings.TrimSpace(c.fullText) != "" {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": ToFeishuMarkdown(c.fullText),
		})
	}
	if !c.concise && len(c.tools) > 0 {
		lines := make([]string, 0, len(c.tools))
		for _, t := range c.tools {
			icon := "🔄"
			switch t.State {
			case "completed":
				icon = "✅"
			case "error":
				icon = "❌"
			}
			line := fmt.Sprintf("- %s %s", icon, t.Name)
			if t.Title != "" {
				line += " · " + t.Title
			}
			lines = append(lines, line)
		}
		elements = append(elements, map[string]any{
			"tag": "collapsible_panel",
			// Keep the tool panel open while the turn is running and collapse
			// it when the card is closed, like the JS streaming card.
			"expanded":         !c.closed,
			"background_color": "grey-50",
			"border":           map[string]any{"color": "grey", "corner_radius": "8px"},
			"padding":          "8px 8px 8px 8px",
			"header": map[string]any{
				"title":               map[string]any{"tag": "plain_text", "content": fmt.Sprintf("🛠️ 工具 (%d)", len(c.tools))},
				"vertical_align":      "center",
				"padding":             "8px 8px 8px 8px",
				"icon":                map[string]any{"tag": "standard_icon", "token": "down-small-ccm_outlined", "color": "grey", "size": "16px 16px"},
				"icon_position":       "right",
				"icon_expanded_angle": -180,
			},
			"elements": []map[string]any{{"tag": "markdown", "content": strings.Join(lines, "\n")}},
		})
	}
	if c.status != "" {
		elements = append(elements, map[string]any{"tag": "markdown", "content": c.status})
	}
	if c.subtaskButtonID != "" {
		label := c.subtaskButtonLabel
		if label == "" {
			label = "查看子任务"
		}
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []map[string]any{{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": "🔗 " + label},
				"type": "primary",
				"value": map[string]any{
					"action": "view_subagent", "childSessionId": c.subtaskButtonID,
				},
			}},
		})
	}
	if len(elements) == 0 {
		elements = append(elements, map[string]any{"tag": "markdown", "content": " "})
	}
	return elements
}

func (c *StreamingCard) content() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contentLocked()
}

func (c *StreamingCard) contentLocked() string {
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"wide_screen_mode": true},
		"body":   map[string]any{"elements": c.buildElements()},
	}
	data, _ := json.Marshal(card)
	return string(data)
}

func tailText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

// countTags recursively counts card elements (Feishu caps at 200).
func countTags(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["tag"]; ok {
			n++
		}
		for _, val := range x {
			n += countTags(val)
		}
	case []map[string]any:
		for _, val := range x {
			n += countTags(val)
		}
	case []any:
		for _, val := range x {
			n += countTags(val)
		}
	}
	return n
}

// sync sends the card (create on first call, PATCH afterwards).
// force bypasses the closed guard and content dedup so Close() flushes.
func (c *StreamingCard) sync(force bool) {
	c.lock()
	defer c.unlock()

	c.mu.Lock()
	closed := c.closed
	messageID := c.messageID
	chatID := c.chatID
	sealed := c.sealed
	elements := c.buildElements()
	count := countTags(elements)
	content := c.contentLocked()
	last := c.lastContent
	c.lastSync = time.Now()
	registry := c.registry
	c.mu.Unlock()

	if closed && !force {
		return
	}
	ctx := context.Background()

	// Element budget exceeded: seal the old card and continue in a new one.
	if messageID != "" && count > 180 && !sealed {
		// Seal the old card with a truncation notice, then start a fresh card
		// with only the tail of the text so we don't resend the oversized card.
		sealed := map[string]any{
			"schema": "2.0",
			"config": map[string]any{"wide_screen_mode": true},
			"body": map[string]any{"elements": []map[string]any{
				{"tag": "markdown", "content": "（内容较长，续见下一条卡片）"},
			}},
		}
		data, _ := json.Marshal(sealed)
		_ = c.client.UpdateMessage(ctx, messageID, string(data))
		messageID = ""
		c.mu.Lock()
		c.messageID = ""
		c.sealed = true
		c.fullText = tailText(c.fullText, 2000)
		c.tools = nil
		c.mu.Unlock()
		content = c.content()
	}

	if messageID == "" {
		id, err := c.client.SendMessage(ctx, chatID, "interactive", content)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.messageID = id
		c.lastContent = content
		c.mu.Unlock()
		if registry != nil {
			registry.Update(chatID, id)
			registry.Register(c)
		}
		return
	}
	if !force && content == last {
		return
	}
	_ = c.client.UpdateMessage(ctx, messageID, content)
	c.mu.Lock()
	c.lastContent = content
	c.mu.Unlock()
}

func (c *StreamingCard) lock()   { <-c.queue }
func (c *StreamingCard) unlock() { c.queue <- struct{}{} }

// Close flushes the final text/status and forces one last sync. Guarded by
// sync.Once because two turns/listeners can share one card and both call
// Close — a second close(c.done) would panic and crash the whole bridge.
func (c *StreamingCard) Close(finalText, status string) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		if finalText != "" {
			c.fullText = finalText
		}
		if status != "" {
			c.status = status
		}
		c.closed = true
		c.mu.Unlock()
		close(c.done)
		c.sync(true)
	})
}

func (c *StreamingCard) MessageID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.messageID
}
