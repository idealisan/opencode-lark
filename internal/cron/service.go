// Package cron implements scheduled jobs and heartbeat checks.
package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Logger interface {
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
}

type Service struct {
	cfg     *config.Config
	gateway *opencode.Gateway
	client  *feishu.Client
	log     Logger
	stop    chan struct{}
	wg      sync.WaitGroup
}

func New(cfg *config.Config, gateway *opencode.Gateway, client *feishu.Client, log Logger) *Service {
	return &Service{cfg: cfg, gateway: gateway, client: client, log: log, stop: make(chan struct{})}
}

// Run starts cron jobs and heartbeat until stopped.
func (s *Service) Run(ctx context.Context) {
	if s.cfg.Cron != nil {
		for _, job := range s.cfg.Cron.Jobs {
			s.wg.Add(1)
			go s.runJob(ctx, job)
		}
	}
	if s.cfg.Heartbeat != nil && s.cfg.Heartbeat.IntervalMs > 0 {
		s.wg.Add(1)
		go s.runHeartbeat(ctx)
	}
}

func (s *Service) Close() {
	close(s.stop)
	s.wg.Wait()
}

func nextRun(expr string, now time.Time) time.Duration {
	// Minimal 5-field cron: "* * * * *" -> every minute.
	fields := strings.Fields(expr)
	if len(fields) != 5 || fields[0] != "*" || fields[1] != "*" {
		return time.Hour
	}
	return time.Minute
}

func (s *Service) runJob(ctx context.Context, job config.CronJob) {
	defer s.wg.Done()
	for {
		d := nextRun(job.Schedule, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-time.After(d):
		}
		sessions, err := s.gateway.ListSessions(ctx, "null")
		if err != nil || len(sessions) == 0 {
			continue
		}
		if err := s.gateway.SendPrompt(ctx, sessions[0].ID, job.Prompt, nil); err != nil {
			if s.log != nil {
				s.log.Warn("cron job %s: %v", job.Name, err)
			}
		}
	}
}

func (s *Service) runHeartbeat(ctx context.Context) {
	defer s.wg.Done()
	interval := time.Duration(s.cfg.Heartbeat.IntervalMs) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-ticker.C:
			if err := s.gateway.Ping(ctx); err != nil {
				if s.log != nil {
					s.log.Warn("heartbeat: opencode server down: %v", err)
				}
				if s.cfg.Heartbeat.StatusChatID != "" {
					content, _ := jsonMarshal(map[string]string{"text": "⚠️ opencode server 心跳失败"})
					_, _ = s.client.SendMessage(ctx, s.cfg.Heartbeat.StatusChatID, "text", string(content))
				}
			}
		}
	}
}

func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

var _ = fmt.Sprintf
