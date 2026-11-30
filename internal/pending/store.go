// Package pending stores prompts that arrive while a session is busy.
package pending

import (
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type Prompt struct {
	ID     string
	Text   string
	ChatID string
	Files  []map[string]string
	Msg    *types.FeishuMessageEvent
}

type Store struct {
	mu     sync.Mutex
	m      map[string][]Prompt
	byID   map[string]Prompt
	nextID int
}

func New() *Store {
	return &Store{m: map[string][]Prompt{}, byID: map[string]Prompt{}}
}

func (s *Store) Add(sessionID, text, chatID string, files []map[string]string, msg *types.FeishuMessageEvent) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	id := fmtID(s.nextID)
	p := Prompt{ID: id, Text: text, ChatID: chatID, Files: files, Msg: msg}
	s.m[sessionID] = append(s.m[sessionID], p)
	s.byID[id] = p
	return id
}

func fmtID(n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		b[i] = digits[n&15]
		n >>= 4
	}
	return "pend_" + string(b)
}

// Take removes and returns one prompt by id.
func (s *Store) Take(id string) (Prompt, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byID[id]
	if !ok {
		return Prompt{}, false
	}
	delete(s.byID, id)
	for sid, items := range s.m {
		for i, item := range items {
			if item.ID == id {
				s.m[sid] = append(items[:i], items[i+1:]...)
				return p, true
			}
		}
	}
	return p, true
}

func (s *Store) Drain(sessionID string) []Prompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.m[sessionID]
	delete(s.m, sessionID)
	for _, p := range items {
		delete(s.byID, p.ID)
	}
	return items
}
