// Package session stores the thread -> opencode session mapping in SQLite.
package session

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
	"github.com/idealisan/opencode-lark-go/internal/types"
)

type Store struct {
	db *sql.DB
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "sessions.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		return nil, err
	}
	schema := []string{
		`CREATE TABLE IF NOT EXISTS feishu_sessions (
			feishu_key  TEXT PRIMARY KEY,
			session_id  TEXT NOT NULL,
			agent       TEXT NOT NULL,
			created_at  INTEGER NOT NULL,
			last_active INTEGER NOT NULL,
			is_bound    INTEGER DEFAULT 0
		)`,
	}
	for _, q := range schema {
		if _, err := db.Exec(q); err != nil {
			return nil, err
		}
	}
	// Best-effort migration for older databases.
	_, _ = db.Exec("ALTER TABLE feishu_sessions ADD COLUMN is_bound INTEGER DEFAULT 0")
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Get(key string) (*types.SessionMapping, error) {
	row := s.db.QueryRow(`SELECT feishu_key, session_id, agent, created_at, last_active, is_bound
		FROM feishu_sessions WHERE feishu_key = ?`, key)
	var m types.SessionMapping
	var bound int
	if err := row.Scan(&m.FeishuKey, &m.SessionID, &m.Agent, &m.CreatedAt, &m.LastActive, &bound); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	m.IsBound = bound != 0
	return &m, nil
}

func (s *Store) Upsert(m types.SessionMapping) error {
	bound := 0
	if m.IsBound {
		bound = 1
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO feishu_sessions
		(feishu_key, session_id, agent, created_at, last_active, is_bound)
		VALUES (?, ?, ?, ?, ?, ?)`,
		m.FeishuKey, m.SessionID, m.Agent, m.CreatedAt, m.LastActive, bound)
	return err
}

func (s *Store) Touch(key string) error {
	_, err := s.db.Exec(`UPDATE feishu_sessions SET last_active = ? WHERE feishu_key = ?`, time.Now().UnixMilli(), key)
	return err
}

func (s *Store) Delete(key string) error {
	_, err := s.db.Exec(`DELETE FROM feishu_sessions WHERE feishu_key = ?`, key)
	return err
}

func (s *Store) Cleanup(maxAge time.Duration) error {
	cutoff := time.Now().Add(-maxAge).UnixMilli()
	_, err := s.db.Exec(`DELETE FROM feishu_sessions WHERE last_active < ?`, cutoff)
	return err
}

// List returns all mappings, for startup validation.
func (s *Store) List(ctx context.Context) ([]types.SessionMapping, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT feishu_key, session_id, agent, created_at, last_active, is_bound
		FROM feishu_sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []types.SessionMapping
	for rows.Next() {
		var m types.SessionMapping
		var bound int
		if err := rows.Scan(&m.FeishuKey, &m.SessionID, &m.Agent, &m.CreatedAt, &m.LastActive, &bound); err != nil {
			return nil, err
		}
		m.IsBound = bound != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// FindBySession returns the chat mapping for a session started outside the bridge.
func (s *Store) FindBySession(ctx context.Context, sessionID string) (string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT feishu_key FROM feishu_sessions WHERE session_id = ?`, sessionID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if rows.Next() {
		var key string
		if err := rows.Scan(&key); err == nil {
			return key, nil
		}
	}
	return "", rows.Err()
}

// ValidateAndCleanupStale deletes mappings whose opencode session no longer exists.
func (s *Store) ValidateAndCleanupStale(ctx context.Context, gateway interface {
	GetSession(context.Context, string) (*opencode.Session, error)
}) error {
	mappings, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range mappings {
		session, err := gateway.GetSession(ctx, m.SessionID)
		if err != nil {
			// Network errors: keep the mapping conservatively.
			continue
		}
		if session == nil {
			_ = s.Delete(m.FeishuKey)
		}
	}
	return nil
}

var _ = fmt.Sprintf
