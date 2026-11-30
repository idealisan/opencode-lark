// Package upgrade handles version checks and restart announcements.
package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
)

type Marker struct {
	ChatID    string `json:"chatId"`
	StartedAt int64  `json:"startedAt"`
}

// WriteMarker records a restart announcement before the process restarts.
func WriteMarker(cfg *config.Config, chatID string) error {
	path := filepath.Join(cfg.DataDir, "restart-pending.json")
	_ = os.MkdirAll(cfg.DataDir, 0o755)
	data, _ := json.Marshal(Marker{ChatID: chatID, StartedAt: time.Now().UnixMilli()})
	return os.WriteFile(path, data, 0o644)
}

// ConsumeMarker reads and removes a pending restart marker.
func ConsumeMarker(cfg *config.Config) (*Marker, error) {
	path := filepath.Join(cfg.DataDir, "restart-pending.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	_ = os.Remove(path)
	var m Marker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// AnnounceRestart posts a "restart done" message if a marker exists.
func AnnounceRestart(ctx context.Context, cfg *config.Config, client *feishu.Client) {
	m, err := ConsumeMarker(cfg)
	if err != nil || m == nil || m.ChatID == "" {
		return
	}
	seconds := 0
	if m.StartedAt > 0 {
		seconds = int(time.Since(time.UnixMilli(m.StartedAt)).Seconds())
	}
	content, _ := json.Marshal(map[string]string{
		"text": fmt.Sprintf("✅ 已重启完成（耗时 %d 秒）", seconds),
	})
	_, _ = client.SendMessage(ctx, m.ChatID, "text", string(content))
}
