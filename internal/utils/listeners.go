// Package utils holds small shared helpers.
package utils

import "sync"

// Listeners is a concurrency-safe set of per-session event listeners.
type Listeners struct {
	mu   sync.RWMutex
	m    map[string]map[uint64]func(map[string]any)
	next uint64
}

func NewListeners() *Listeners {
	return &Listeners{m: make(map[string]map[uint64]func(map[string]any))}
}

// Add registers a listener for a session and returns an unsubscribe func.
func (l *Listeners) Add(sessionID string, fn func(map[string]any)) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m[sessionID] == nil {
		l.m[sessionID] = make(map[uint64]func(map[string]any))
	}
	id := l.next
	l.next++
	l.m[sessionID][id] = fn
	return func() { l.Remove(sessionID, id) }
}

func (l *Listeners) Remove(sessionID string, id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if set := l.m[sessionID]; set != nil {
		delete(set, id)
		if len(set) == 0 {
			delete(l.m, sessionID)
		}
	}
}

// Emit fans a payload out to every listener of a session.
func (l *Listeners) Emit(sessionID string, payload map[string]any) {
	l.mu.RLock()
	fns := make([]func(map[string]any), 0, len(l.m[sessionID]))
	for _, fn := range l.m[sessionID] {
		fns = append(fns, fn)
	}
	l.mu.RUnlock()
	for _, fn := range fns {
		fn(payload)
	}
}
