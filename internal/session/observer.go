package session

import (
	"context"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Logger interface {
	Warn(string, ...any)
	Error(string, ...any)
}

// Observer polls active sessions and notifies when a session not owned by the
// bridge becomes active (e.g. started from the TUI).
type Observer struct {
	gateway   *opencode.Gateway
	log       Logger
	mu        sync.Mutex
	known     map[string]bool
	onSeen    func(string)
	stop      chan struct{}
	closeOnce sync.Once
}

func NewObserver(gateway *opencode.Gateway, log Logger, onSeen func(string)) *Observer {
	return &Observer{gateway: gateway, log: log, onSeen: onSeen, known: map[string]bool{}, stop: make(chan struct{})}
}

func (o *Observer) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-o.stop:
			return
		case <-ticker.C:
			statuses, err := o.gateway.ActiveStatuses(ctx)
			if err != nil {
				continue
			}
			for id := range statuses {
				o.mu.Lock()
				seen := o.known[id]
				o.known[id] = true
				o.mu.Unlock()
				if !seen && o.onSeen != nil {
					o.onSeen(id)
				}
			}
		}
	}
}

func (o *Observer) Close() {
	o.closeOnce.Do(func() { close(o.stop) })
}
