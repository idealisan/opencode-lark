package feishu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// OpenCardState is persisted so a restart can close dangling cards.
type OpenCardState struct {
	MessageID string `json:"messageId"`
	ChatID    string `json:"chatId"`
	UpdatedAt int64  `json:"updatedAt"`
}

// CardRegistry persists open cards to open-card.json.
type CardRegistry struct {
	path      string
	mu        sync.Mutex
	data      map[string]OpenCardState
	ticker    *time.Ticker
	stop      chan struct{}
	closeOnce sync.Once
	cards     map[string]*StreamingCard
}

func NewCardRegistry(dataDir string) *CardRegistry {
	r := &CardRegistry{
		path:  filepath.Join(dataDir, "open-card.json"),
		data:  map[string]OpenCardState{},
		cards: map[string]*StreamingCard{},
		stop:  make(chan struct{}),
	}
	_ = os.MkdirAll(dataDir, 0o755)
	if raw, err := os.ReadFile(r.path); err == nil {
		_ = json.Unmarshal(raw, &r.data)
	}
	r.ticker = time.NewTicker(2 * time.Second)
	go r.loop()
	return r
}

func (r *CardRegistry) loop() {
	for {
		select {
		case <-r.stop:
			return
		case <-r.ticker.C:
			r.save()
		}
	}
}

func (r *CardRegistry) save() {
	r.mu.Lock()
	data := make(map[string]OpenCardState, len(r.data))
	for k, v := range r.data {
		data[k] = v
	}
	r.mu.Unlock()
	raw, _ := json.Marshal(data)
	_ = os.WriteFile(r.path, raw, 0o644)
}

func (r *CardRegistry) Register(card *StreamingCard) {
	r.mu.Lock()
	r.cards[card.chatID] = card
	r.mu.Unlock()
}

func (r *CardRegistry) Unregister(chatID string) {
	r.mu.Lock()
	delete(r.cards, chatID)
	delete(r.data, chatID)
	r.mu.Unlock()
	r.save()
}

func (r *CardRegistry) Update(chatID, messageID string) {
	r.mu.Lock()
	r.data[chatID] = OpenCardState{MessageID: messageID, ChatID: chatID, UpdatedAt: time.Now().Unix()}
	r.mu.Unlock()
}

// Restore closes all cards left open by a previous process.
func (r *CardRegistry) Restore(ctx context.Context, client *Client) {
	r.mu.Lock()
	states := make(map[string]OpenCardState, len(r.data))
	for k, v := range r.data {
		states[k] = v
	}
	r.mu.Unlock()
	for chatID, state := range states {
		if state.MessageID == "" {
			continue
		}
		card := map[string]any{
			"schema": "2.0",
			"config": map[string]any{"wide_screen_mode": true},
			"body": map[string]any{"elements": []map[string]any{
				{"tag": "markdown", "content": "⚠️ 服务已重启，本轮回复已中断"},
			}},
		}
		data, _ := json.Marshal(card)
		_ = client.UpdateMessage(ctx, state.MessageID, string(data))
		r.mu.Lock()
		delete(r.data, chatID)
		r.mu.Unlock()
	}
	r.save()
}

func (r *CardRegistry) Close() {
	r.closeOnce.Do(func() {
		close(r.stop)
		r.ticker.Stop()
		r.save()
	})
}
