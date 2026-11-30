// Package supervisor manages the opencode server process lifecycle.
package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Logger interface {
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
}

type Config struct {
	Command       string
	Args          []string
	PIDFile       string
	StateFile     string
	IdleTimeoutMs int64
	Gateway       *opencode.Gateway
	Log           Logger
}

type Supervisor struct {
	cfg         Config
	mu          sync.Mutex
	cmd         *exec.Cmd
	last        time.Time
	stop        chan struct{}
	closeOnce   sync.Once
	idleStopped bool
}

func New(cfg Config) *Supervisor {
	// Persist the idle timeout chosen with /自动关闭 across restarts.
	if cfg.StateFile != "" {
		if data, err := os.ReadFile(cfg.StateFile); err == nil {
			var state map[string]any
			if json.Unmarshal(data, &state) == nil {
				if v, ok := state["idleTimeoutMs"].(float64); ok && v > 0 {
					cfg.IdleTimeoutMs = int64(v)
				}
			}
		}
	}
	s := &Supervisor{cfg: cfg, stop: make(chan struct{})}
	go s.idleWatch()
	return s
}

// SetIdleTimeout changes the idle auto-stop delay in minutes. 0 disables it.
func (s *Supervisor) SetIdleTimeout(minutes int) {
	if minutes < 0 {
		minutes = 0
	}
	s.mu.Lock()
	s.cfg.IdleTimeoutMs = int64(minutes) * 60_000
	s.last = time.Now() // give the new setting a full window
	s.mu.Unlock()
	if s.cfg.StateFile != "" {
		_ = s.WriteState(map[string]any{"idleTimeoutMs": s.cfg.IdleTimeoutMs})
	}
}

func (s *Supervisor) IdleTimeoutMinutes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int(s.cfg.IdleTimeoutMs / 60_000)
}

func (s *Supervisor) IsIdleWatchEnabled() bool { return s.IdleTimeoutMinutes() > 0 }

// IsIdleStopped reports whether the server is down because we stopped it for
// being idle. The heartbeat service uses this to avoid false alerts.
func (s *Supervisor) IsIdleStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idleStopped && s.cmd == nil
}

func (s *Supervisor) isRunningPID() bool {
	data, err := os.ReadFile(s.cfg.PIDFile)
	if err != nil {
		return false
	}
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil || pid <= 0 {
		return false
	}
	return processAlive(pid)
}

// IsRunning reports whether the server process or a reachable endpoint exists.
func (s *Supervisor) IsRunning(ctx context.Context) bool {
	if s.isRunningPID() {
		return true
	}
	return s.cfg.Gateway.Ping(ctx) == nil
}

// EnsureRunning starts the server if it is not reachable.
func (s *Supervisor) EnsureRunning(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Gateway.Ping(ctx) == nil {
		s.touchLocked()
		s.idleStopped = false
		return true
	}
	cmd := exec.CommandContext(context.Background(), s.cfg.Command, s.cfg.Args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	prepareCmd(cmd)
	if err := cmd.Start(); err != nil {
		if s.cfg.Log != nil {
			s.cfg.Log.Error("start opencode server: %v", err)
		}
		return false
	}
	s.cmd = cmd
	_ = os.MkdirAll(filepath.Dir(s.cfg.PIDFile), 0o755)
	_ = os.WriteFile(s.cfg.PIDFile, []byte(fmt.Sprint(cmd.Process.Pid)), 0o644)
	go func() { _ = cmd.Wait() }()
	for i := 0; i < 50; i++ {
		if s.cfg.Gateway.Ping(ctx) == nil {
			s.touchLocked()
			s.idleStopped = false
			if s.cfg.Log != nil {
				s.cfg.Log.Info("opencode server ready (pid %d)", cmd.Process.Pid)
			}
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func (s *Supervisor) touchLocked() {
	s.last = time.Now()
}

// Touch marks activity, delaying idle shutdown.
func (s *Supervisor) Touch() {
	s.mu.Lock()
	s.touchLocked()
	s.mu.Unlock()
}

func (s *Supervisor) idleWatch() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.mu.Lock()
			timeout := s.cfg.IdleTimeoutMs
			idle := timeout > 0 && time.Since(s.last) >= time.Duration(timeout)*time.Millisecond
			s.mu.Unlock()
			if idle {
				s.Stop()
			}
		}
	}
}

// Stop terminates the server process we started.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	cmd := s.cmd
	s.cmd = nil
	if cmd != nil && cmd.Process != nil {
		s.idleStopped = true
	}
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = terminateProcess(cmd)
	_ = os.Remove(s.cfg.PIDFile)
	if s.cfg.Log != nil {
		s.cfg.Log.Info("opencode server stopped (idle)")
	}
}

func (s *Supervisor) Close() {
	s.closeOnce.Do(func() { close(s.stop) })
	s.Stop()
}

// CloseGraceful stops the idle watchdog but leaves the opencode server
// process running. Use it on shutdown while sessions are still active: the
// systemd unit uses KillMode=process, so a detached server survives the
// bridge's cgroup teardown and can finish the turn.
func (s *Supervisor) CloseGraceful() {
	s.closeOnce.Do(func() { close(s.stop) })
}

// ReadState / WriteState persist the auto-stop marker.
func (s *Supervisor) WriteState(state map[string]any) error {
	if s.cfg.StateFile == "" {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(s.cfg.StateFile), 0o755)
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return os.WriteFile(s.cfg.StateFile, data, 0o644)
}
