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
	"syscall"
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
	cfg  Config
	mu   sync.Mutex
	cmd  *exec.Cmd
	last time.Time
	stop chan struct{}
}

func New(cfg Config) *Supervisor {
	s := &Supervisor{cfg: cfg, stop: make(chan struct{})}
	go s.idleWatch()
	return s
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
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	return true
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
		return true
	}
	cmd := exec.CommandContext(context.Background(), s.cfg.Command, s.cfg.Args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	if s.cfg.IdleTimeoutMs <= 0 {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.mu.Lock()
			idle := time.Since(s.last) >= time.Duration(s.cfg.IdleTimeoutMs)*time.Millisecond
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
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	_ = os.Remove(s.cfg.PIDFile)
	if s.cfg.Log != nil {
		s.cfg.Log.Info("opencode server stopped (idle)")
	}
}

func (s *Supervisor) Close() {
	close(s.stop)
	s.Stop()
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
