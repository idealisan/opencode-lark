// Package pending stores prompts that arrive while a session is busy.
package pending

import (
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type Prompt struct {
	Text   string
	ChatID string
	Msg    *types.FeishuMessageEvent
}

type Store struct {
	mu sync.Mutex
	m  map[string][]Prompt
}

func New() *Store { return &Store{m: map[string][]Prompt{}} }

func (s *Store) Add(sessionID, text, chatID string, msg *types.FeishuMessageEvent) {
	s.mu.Lock()
	s.m[sessionID] = append(s.m[sessionID], Prompt{Text: text, ChatID: chatID, Msg: msg})
	s.mu.Unlock()
}

func (s *Store) Drain(sessionID string) []Prompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.m[sessionID]
	delete(s.m, sessionID)
	return items
}
