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
	debounce  time.Duration
	mu        sync.Mutex
	reactions map[string]string
}

const defaultDebounce = 800 * time.Millisecond

func New(client *feishu.Client, log Logger, debounceMs ...int) *Tracker {
	d := defaultDebounce
	if len(debounceMs) > 0 && debounceMs[0] > 0 {
		d = time.Duration(debounceMs[0]) * time.Millisecond
	}
	return &Tracker{client: client, log: log, debounce: d, reactions: map[string]string{}}
}

// Start adds a Typing reaction after a short delay.
func (t *Tracker) Start(ctx context.Context, messageID string) {
	t.mu.Lock()
	if _, exists := t.reactions[messageID]; exists {
		t.mu.Unlock()
		return
	}
	t.reactions[messageID] = ""
	t.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			t.mu.Lock()
			delete(t.reactions, messageID)
			t.mu.Unlock()
			return
		case <-time.After(t.debounce):
		}
		reactionID, err := t.client.AddReaction(ctx, messageID, "Typing")
		t.mu.Lock()
		if err != nil {
			delete(t.reactions, messageID)
		} else if _, stillActive := t.reactions[messageID]; !stillActive {
			// Stop() ran while AddReaction was in flight. The reaction was
			// added after Stop looked at the map (id was still ""), so nobody
			// removed it — do it here instead of leaking it on the message.
			t.mu.Unlock()
			if delErr := t.client.DeleteReaction(ctx, messageID, reactionID); delErr != nil && t.log != nil {
				t.log.Warn("remove stale typing reaction: %v", delErr)
			}
			return
		} else {
			t.reactions[messageID] = reactionID
		}
		t.mu.Unlock()
		if err != nil && t.log != nil {
			t.log.Warn("add typing reaction: %v", err)
		}
	}()
}

// Stop removes the reaction.
func (t *Tracker) Stop(ctx context.Context, messageID string) {
	t.mu.Lock()
	id, ok := t.reactions[messageID]
	delete(t.reactions, messageID)
	t.mu.Unlock()
	if ok && id != "" {
		_ = t.client.DeleteReaction(ctx, messageID, id)
	}
}
