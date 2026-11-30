// Package welcome tracks which chats received the first-run menu.
package welcome

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/idealisan/opencode-lark-go/internal/config"
)

type Store struct {
	path string
	mu   sync.Mutex
	seen map[string]bool
}

func New(cfg *config.Config) *Store {
	s := &Store{path: filepath.Join(cfg.DataDir, "welcome.json"), seen: map[string]bool{}}
	if data, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(data, &s.seen)
	}
	return s
}

func (s *Store) ShouldGreet(chatID, appID string) bool {
	key := chatID + ":" + appID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[key] {
		return false
	}
	s.seen[key] = true
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	data, _ := json.Marshal(s.seen)
	_ = os.WriteFile(s.path, data, 0o644)
	return true
}
