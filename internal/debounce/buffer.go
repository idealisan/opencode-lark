// Package debounce merges rapid messages into one prompt.
package debounce

import (
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type Item struct {
	Text  string
	Files []map[string]string
	Msg   *types.FeishuMessageEvent
}

type Buffer struct {
	mu      sync.Mutex
	wait    time.Duration
	pending map[string][]Item
	timers  map[string]*time.Timer
	flush   func(string, []Item)
}

func New(wait time.Duration, flush func(string, []Item)) *Buffer {
	if wait <= 0 {
		wait = 10 * time.Second
	}
	return &Buffer{wait: wait, flush: flush, pending: map[string][]Item{}, timers: map[string]*time.Timer{}}
}

func (b *Buffer) Add(key string, item Item) {
	b.mu.Lock()
	b.pending[key] = append(b.pending[key], item)
	if b.timers[key] != nil {
		b.timers[key].Reset(b.wait)
	} else {
		b.timers[key] = time.AfterFunc(b.wait, func() { b.Flush(key) })
	}
	b.mu.Unlock()
}

func (b *Buffer) Flush(key string) {
	b.mu.Lock()
	items := b.pending[key]
	delete(b.pending, key)
	delete(b.timers, key)
	b.mu.Unlock()
	if len(items) > 0 && b.flush != nil {
		b.flush(key, items)
	}
}
