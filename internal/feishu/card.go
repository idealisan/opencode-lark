package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const elementBudget = 180

type ToolCall struct {
	ID    string
	Name  string
	Title string
	State string // running | completed | error
}

// StreamingCard maintains one Feishu interactive card per chat turn.
type StreamingCard struct {
	mu        sync.Mutex
	client    *Client
	chatID    string
	messageID string
	blocks    []map[string]any
	tools     []ToolCall
	status    string
	sealed    bool
	concise   bool
	closed    bool

	pendingText string
	timer       *time.Timer
	queue       chan struct{}
	done        chan struct{}
}

func NewStreamingCard(client *Client, chatID string, concise bool) *StreamingCard {
	c := &StreamingCard{
		client:  client,
		chatID:  chatID,
		concise: concise,
		queue:   make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	c.queue <- struct{}{}
	go c.throttleLoop()
	return c
}

func (c *StreamingCard) throttleLoop() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			c.mu.Lock()
			has := len(c.pendingText) > 0
			if has {
				c.appendTextLocked(c.pendingText)
				c.pendingText = ""
			}
			c.mu.Unlock()
			if has && time.Since(last) >= 350*time.Millisecond {
				c.sync()
				last = time.Now()
			}
		}
	}
}

func (c *StreamingCard) lock() { <-c.queue }
func (c *StreamingCard) unlock() {
	c.queue <- struct{}{}
}

// AddText accumulates incremental text; it is flushed on a timer.
func (c *StreamingCard) AddText(text string) {
	if text == "" {
		return
	}
	c.mu.Lock()
	c.pendingText += text
	c.mu.Unlock()
}

func (c *StreamingCard) appendTextLocked(text string) {
	if len(c.blocks) > 0 {
		last := c.blocks[len(c.blocks)-1]
		if last["tag"] == "markdown" {
			last["content"] = ToFeishuMarkdown(fmt.Sprint(last["content"]) + text)
			return
		}
	}
	c.blocks = append(c.blocks, map[string]any{
		"tag":     "markdown",
		"content": ToFeishuMarkdown(text),
	})
}

// AddTool records a tool call. Consecutive calls are grouped into one panel.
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
	c.rebuildToolBlocksLocked()
}

func (c *StreamingCard) rebuildToolBlocksLocked() {
	// Remove existing tool panels.
	kept := c.blocks[:0]
	for _, b := range c.blocks {
		if b["tag"] != "collapsible_panel" {
			kept = append(kept, b)
		}
	}
	c.blocks = kept
	if len(c.tools) == 0 {
		return
	}
	// Insert panel before the trailing status element if present.
	var lines []string
	for i, t := range c.tools {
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
		_ = i
		lines = append(lines, line)
	}
	panel := map[string]any{
		"tag":              "collapsible_panel",
		"expanded":         false,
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
		"elements": []map[string]any{{
			"tag":     "markdown",
			"content": strings.Join(lines, "\n"),
		}},
	}
	// Append at end; status (if any) is rebuilt by SetStatus.
	c.blocks = append(c.blocks, panel)
}

func (c *StreamingCard) SetStatus(status string) {
	if c.concise {
		return
	}
	c.mu.Lock()
	c.status = status
	// Remove existing status markdown (last element with a known status prefix).
	if len(c.blocks) > 0 {
		last := c.blocks[len(c.blocks)-1]
		if last["tag"] == "markdown" {
			s := fmt.Sprint(last["content"])
			for _, p := range []string{"⏳ 运行中", "✅ 已完成", "❌ 失败", "⚠️ 已中断", "❌ 本轮失败"} {
				if strings.HasPrefix(s, p) {
					c.blocks = c.blocks[:len(c.blocks)-1]
					break
				}
			}
		}
	}
	c.blocks = append(c.blocks, map[string]any{"tag": "markdown", "content": status})
	c.mu.Unlock()
}

func (c *StreamingCard) content() string {
	elements := c.blocks
	if len(elements) == 0 {
		elements = []map[string]any{{"tag": "markdown", "content": " "}}
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"wide_screen_mode": true},
		"body":   map[string]any{"elements": elements},
	}
	data, _ := json.Marshal(card)
	return string(data)
}

// sync sends the first card or patches the existing one.
func (c *StreamingCard) sync() {
	c.lock()
	defer c.unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	content := c.content()
	messageID := c.messageID
	chatID := c.chatID
	c.mu.Unlock()

	ctx := context.Background()
	if messageID == "" {
		id, err := c.client.SendMessage(ctx, chatID, "interactive", content)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.messageID = id
		c.mu.Unlock()
		return
	}
	_ = c.client.UpdateMessage(ctx, messageID, content)
}

// Close flushes any buffered text and writes the final text to the card.
func (c *StreamingCard) Close(finalText, status string) {
	c.mu.Lock()
	if c.pendingText != "" {
		c.appendTextLocked(c.pendingText)
		c.pendingText = ""
	}
	if finalText != "" {
		c.appendTextLocked(finalText)
	}
	c.closed = true
	c.mu.Unlock()
	close(c.done)
	if status != "" {
		c.SetStatus(status)
	}
	c.sync()
}

func (c *StreamingCard) MessageID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.messageID
}
