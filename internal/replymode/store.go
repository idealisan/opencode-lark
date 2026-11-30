// Package replymode persists per-chat concise/full reply mode.
package replymode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/config"
)

type Store struct {
	cfg  *config.Config
	mu   sync.Mutex
	data map[string]bool
}

func New(cfg *config.Config) *Store {
	s := &Store{cfg: cfg, data: map[string]bool{}}
	path := s.path()
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &s.data)
	}
	return s
}

func (s *Store) path() string {
	return filepath.Join(s.cfg.DataDir, "reply-mode.json")
}

func (s *Store) Get(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[key]
}

func (s *Store) Set(key string, concise bool) {
	s.mu.Lock()
	s.data[key] = concise
	s.mu.Unlock()
	_ = os.MkdirAll(s.cfg.DataDir, 0o755)
	data, _ := json.Marshal(s.data)
	_ = os.WriteFile(s.path(), data, 0o644)
}
