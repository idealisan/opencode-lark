// Package progress shows a "thinking" indicator while waiting for the first card.
package progress

import (
	"context"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/feishu"
)

type Logger interface{ Warn(string, ...any) }

type Tracker struct {
	client    *feishu.Client
	log       Logger
	mu        sync.Mutex
	reactions map[string]string
}

func New(client *feishu.Client, log Logger) *Tracker {
	return &Tracker{client: client, log: log, reactions: map[string]string{}}
}

// Start adds a Typing reaction after a short delay.
func (t *Tracker) Start(ctx context.Context, messageID string) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
		id, err := t.client.AddReaction(ctx, messageID, "Typing")
		if err == nil && id != "" {
			t.mu.Lock()
			t.reactions[messageID] = id
			t.mu.Unlock()
		}
	}()
}

// Stop removes the reaction.
func (t *Tracker) Stop(ctx context.Context, messageID string) {
	t.mu.Lock()
	id, ok := t.reactions[messageID]
	delete(t.reactions, messageID)
	t.mu.Unlock()
	if ok {
		_ = t.client.DeleteReaction(ctx, messageID, id)
	}
}
