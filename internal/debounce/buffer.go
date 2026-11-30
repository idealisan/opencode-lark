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
	// A non-positive wait means "no debouncing": the timer fires almost
	// immediately. Callers that want to disable debouncing entirely should not
	// call Add at all, but this keeps New() free of surprising 10s defaults.
	if wait < 0 {
		wait = 0
	}
	return &Buffer{wait: wait, flush: flush, pending: map[string][]Item{}, timers: map[string]*time.Timer{}}
}

func (b *Buffer) Add(key string, item Item) {
	b.mu.Lock()
	b.pending[key] = append(b.pending[key], item)
	if b.timers[key] != nil {
		// Stop before Reset: a timer whose callback has fired but whose Flush
		// has not yet taken the lock may already be draining the bucket. Reset
		// without Stop in that window loses the new item. Flush deletes the
		// timer entry and Add recreates it when that happens.
		b.timers[key].Stop()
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
