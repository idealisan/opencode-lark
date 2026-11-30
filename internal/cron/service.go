// Package cron implements scheduled jobs and heartbeat checks.
package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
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

type scheduleKind string

const (
	scheduleInterval scheduleKind = "interval"
	scheduleDaily    scheduleKind = "daily"
)

type parsedSchedule struct {
	kind     scheduleKind
	interval time.Duration
	hour     int
	minute   int
}

var (
	everyScheduleRe = regexp.MustCompile(`^every\s+(\d+)\s*([mh])$`)
	dailyScheduleRe = regexp.MustCompile(`^daily\s+(\d{1,2}):(\d{2})$`)
)

// parseSchedule mirrors parseSchedule() in src/cron/cron-service.ts:
//
//	"every Nm"    -> an interval of N minutes
//	"every Nh"    -> an interval of N hours
//	"daily HH:MM" -> once per day at HH:MM (local time)
//
// It is case-insensitive and returns an error for anything else.
func parseSchedule(expr string) (parsedSchedule, error) {
	trimmed := strings.ToLower(strings.TrimSpace(expr))

	if m := everyScheduleRe.FindStringSubmatch(trimmed); m != nil {
		n, err := strconv.ParseInt(m[1], 10, 64)
		mult := time.Minute
		if m[2] == "h" {
			mult = time.Hour
		}
		if err != nil || n <= 0 || n > int64(time.Duration(1<<63-1)/mult) {
			return parsedSchedule{}, fmt.Errorf("invalid schedule %q: interval must be positive", expr)
		}
		return parsedSchedule{kind: scheduleInterval, interval: time.Duration(n) * mult}, nil
	}

	if m := dailyScheduleRe.FindStringSubmatch(trimmed); m != nil {
		hour, _ := strconv.Atoi(m[1])
		minute, _ := strconv.Atoi(m[2])
		if hour > 23 || minute > 59 {
			return parsedSchedule{}, fmt.Errorf("invalid schedule %q: invalid time (expected HH:MM with 0-23:0-59)", expr)
		}
		return parsedSchedule{kind: scheduleDaily, hour: hour, minute: minute}, nil
	}

	return parsedSchedule{}, fmt.Errorf(
		"invalid schedule format %q. Supported: \"every Nm\", \"every Nh\", \"daily HH:MM\"", expr)
}

// delay returns how long to wait from now until the next run.
func (s parsedSchedule) delay(now time.Time) time.Duration {
	if s.kind == scheduleDaily {
		next := time.Date(now.Year(), now.Month(), now.Day(), s.hour, s.minute, 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		return next.Sub(now)
	}
	return s.interval
}

type Service struct {
	cfg       *config.Config
	gateway   *opencode.Gateway
	client    *feishu.Client
	log       Logger
	stop      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup

	// IsExpectedDown suppresses heartbeat alerts when the opencode server was
	// stopped on purpose (idle auto-stop). Set with SetExpectedDownCheck.
	IsExpectedDown func() bool

	mu           sync.Mutex
	cronSessions map[string]string
}

func New(cfg *config.Config, gateway *opencode.Gateway, client *feishu.Client, log Logger) *Service {
	return &Service{
		cfg: cfg, gateway: gateway, client: client, log: log,
		stop:         make(chan struct{}),
		cronSessions: make(map[string]string),
	}
}

// SetExpectedDownCheck wires in the supervisor's idle-stop state so a
// deliberate shutdown is not reported as a heartbeat failure.
func (s *Service) SetExpectedDownCheck(fn func() bool) { s.IsExpectedDown = fn }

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
	s.closeOnce.Do(func() { close(s.stop) })
	s.wg.Wait()
}

func (s *Service) runJob(ctx context.Context, job config.CronJob) {
	defer s.wg.Done()
	sched, err := parseSchedule(job.Schedule)
	if err != nil {
		if s.log != nil {
			s.log.Warn("cron job %s: %v", job.Name, err)
		}
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-time.After(sched.delay(time.Now())):
		}
		s.executeJob(ctx, job)
	}
}

// executeJob runs a job in its own `cron:<name>` session and posts the reply
// to the configured chat, mirroring CronService.executeJob in the JS bridge.
func (s *Service) executeJob(ctx context.Context, job config.CronJob) {
	if s.log != nil {
		s.log.Info("cron job %s: executing", job.Name)
	}
	// The server may have been stopped while idle. Do not send prompts into a
	// void (or silently poll a stale session) when it is unreachable.
	if err := s.gateway.Ping(ctx); err != nil {
		if s.log != nil {
			s.log.Warn("cron job %s: opencode server unreachable, skipping: %v", job.Name, err)
		}
		return
	}
	sessionID, err := s.cronSession(ctx, job.Name)
	if err != nil {
		if s.log != nil {
			s.log.Error("cron job %s: session lookup failed: %v", job.Name, err)
		}
		return
	}
	if err := s.gateway.SendPrompt(ctx, sessionID, job.Prompt, nil); err != nil {
		if s.log != nil {
			s.log.Warn("cron job %s: %v", job.Name, err)
		}
		return
	}
	result := s.waitForResponse(ctx, sessionID)
	content, _ := json.Marshal(map[string]string{"text": result})
	if _, err := s.client.SendMessage(ctx, job.ChatID, "text", string(content)); err != nil {
		if s.log != nil {
			s.log.Warn("cron job %s: send result to %s: %v", job.Name, job.ChatID, err)
		}
		return
	}
	if s.log != nil {
		s.log.Info("cron job %s: completed", job.Name)
	}
}

// cronSession resolves or creates the dedicated session for a cron job.
func (s *Service) cronSession(ctx context.Context, name string) (string, error) {
	key := "cron:" + name
	s.mu.Lock()
	id := s.cronSessions[key]
	s.mu.Unlock()
	if id != "" {
		// A server restart can invalidate the cached ID.
		sess, err := s.gateway.GetSession(ctx, id)
		if err != nil {
			return "", err
		}
		if sess != nil {
			return id, nil
		}
	}

	sessions, err := s.gateway.ListSessions(ctx, "null")
	if err == nil && len(sessions) == 0 {
		sessions, err = s.gateway.ListAllSessions(ctx)
	}
	if err != nil {
		return "", err
	}
	for _, sess := range sessions {
		if strings.Contains(sess.Title, key) {
			s.mu.Lock()
			s.cronSessions[key] = sess.ID
			s.mu.Unlock()
			return sess.ID, nil
		}
	}
	sess, err := s.gateway.CreateSession(ctx, key)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.cronSessions[key] = sess.ID
	s.mu.Unlock()
	return sess.ID, nil
}

// waitForResponse polls until the session is idle, then returns the text of
// its last assistant message. Mirrors CronService.waitForResponse.
func (s *Service) waitForResponse(ctx context.Context, sessionID string) string {
	const (
		maxWait    = 5 * time.Minute
		pollEvery  = 2 * time.Second
		noResponse = "(failed to retrieve response)"
		timedOut   = "(timed out waiting for response)"
	)
	start := time.Now()
	for time.Since(start) < maxWait {
		select {
		case <-ctx.Done():
			return timedOut
		case <-s.stop:
			return timedOut
		case <-time.After(pollEvery):
		}
		active, err := s.gateway.ActiveStatuses(ctx)
		if err != nil {
			if s.log != nil {
				s.log.Warn("cron: active statuses: %v", err)
			}
			continue
		}
		if _, busy := active[sessionID]; busy {
			continue
		}
		messages, err := s.gateway.Messages(ctx, sessionID, 50, "desc")
		if err != nil {
			if s.log != nil {
				s.log.Warn("cron: fetch messages: %v", err)
			}
			continue
		}
		for _, raw := range messages {
			var m struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Text    string `json:"text"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			if m.Type != "assistant" && m.Role != "assistant" {
				continue
			}
			if m.Text != "" {
				return m.Text
			}
			var b strings.Builder
			for _, part := range m.Content {
				if part.Type == "text" {
					b.WriteString(part.Text)
				}
			}
			if b.Len() > 0 {
				return b.String()
			}
			return noResponse
		}
		return noResponse
	}
	return timedOut
}

// clampHeartbeatInterval keeps the configured millisecond interval in a safe
// range before it is converted to time.Duration. Multiplying a large int64 by
// time.Millisecond can overflow into a non-positive duration, which would make
// time.NewTicker panic; clamping in milliseconds first avoids that.
func clampHeartbeatInterval(ms int64) time.Duration {
	const (
		minMs = int64(1_000)      // 1s
		maxMs = int64(86_400_000) // 24h
	)
	if ms < minMs {
		ms = minMs
	} else if ms > maxMs {
		ms = maxMs
	}
	return time.Duration(ms) * time.Millisecond
}

func (s *Service) runHeartbeat(ctx context.Context) {
	defer s.wg.Done()
	interval := clampHeartbeatInterval(s.cfg.Heartbeat.IntervalMs)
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
				// The server may have been stopped on purpose for being idle.
				if s.IsExpectedDown != nil && s.IsExpectedDown() {
					if s.log != nil {
						s.log.Info("heartbeat: opencode server stopped (idle) — nothing to check")
					}
					continue
				}
				if s.log != nil {
					s.log.Warn("heartbeat: opencode server down: %v", err)
				}
				if s.cfg.Heartbeat.StatusChatID != "" {
					content, _ := json.Marshal(map[string]string{"text": "⚠️ opencode server 心跳失败"})
					_, _ = s.client.SendMessage(ctx, s.cfg.Heartbeat.StatusChatID, "text", string(content))
				}
			}
		}
	}
}
