// Command opencode-lark bridges Feishu/Lark chats to a local opencode server.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/idealisan/opencode-lark-go/internal/cli"
	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/handler"
	"github.com/idealisan/opencode-lark-go/internal/logging"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
	"github.com/idealisan/opencode-lark-go/internal/session"
)

func main() {
	log := logging.New("opencode-lark")
	// `init` only configures; it never starts the bridge.
	for _, arg := range os.Args[1:] {
		if arg == "init" {
			if err := cli.RunWizard(context.Background()); err != nil {
				log.Error("init failed: %v", err)
				os.Exit(1)
			}
			fmt.Println("\n配置完成。启动服务：systemctl --user start opencode-lark")
			return
		}
	}
	if err := run(log); err != nil {
		log.Error("fatal: %v", err)
		os.Exit(1)
	}
}

// loadEnvFile reads KEY=VALUE lines without overriding existing env vars.
func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' ||
			value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
	return scanner.Err()
}

// pickEnv returns the most recent ~/.config/opencode-lark/.env.* file.
func pickEnv() string {
	dir := config.ConfigDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var chosen string
	var latest time.Time
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, ".env.") || len(name) <= 5 {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if chosen == "" || info.ModTime().After(latest) {
			chosen = filepath.Join(dir, name)
			latest = info.ModTime()
		}
	}
	return chosen
}

func run(log *logging.Logger) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Phase 0: environment and config.
	if p := pickEnv(); p != "" {
		if err := loadEnvFile(p); err != nil {
			log.Warn("load env %s: %v", p, err)
		}
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	if cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "" {
		// First run: prompt interactively when attached to a terminal.
		if term.IsTerminal(int(syscall.Stdin)) {
			if err := cli.RunWizard(ctx); err != nil {
				return err
			}
			if p := pickEnv(); p != "" {
				_ = loadEnvFile(p)
			}
			cfg, err = config.Load("")
			if err != nil {
				return err
			}
		}
		if cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "" {
			return fmt.Errorf("Feishu credentials missing: set FEISHU_APP_ID / FEISHU_APP_SECRET or run init")
		}
	}
	log.Info("platform: %s", cfg.Feishu.Domain)

	// Phase 1: opencode gateway.
	serverURL := strings.ReplaceAll(cfg.Opencode.URL, "localhost", "127.0.0.1")
	gateway := opencode.NewGateway(serverURL, cfg.Opencode.Username, cfg.Opencode.Password, cfg.Opencode.CWD)
	if err := gateway.Ping(ctx); err != nil {
		return fmt.Errorf("cannot reach opencode server at %s: %w (check OPENCODE_SERVER_PASSWORD)", serverURL, err)
	}
	log.Info("connected to opencode server at %s", serverURL)

	// Phase 2: database.
	store, err := session.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Close()

	// Phase 3: Feishu client.
	client := feishu.NewClient(cfg.Feishu.AppID, cfg.Feishu.AppSecret, cfg.Feishu.Domain, feishu.WithLogger(log))
	botID := ""
	if info, err := client.GetBotInfo(ctx); err == nil {
		botID = info.OpenID
		log.Info("bot identity: %s (%s)", info.AppName, info.OpenID)
	} else {
		log.Warn("get bot info: %v — group @mention filtering disabled", err)
	}

	// Phase 4: SSE event stream.
	var lastEventID string
	events := gateway.SubscribeEvents(ctx, &lastEventID)

	// Phase 5: Feishu WebSocket long connection.
	ws := feishu.NewWSClient(client)
	go func() {
		if err := ws.Run(ctx); err != nil && ctx.Err() == nil {
			log.Error("feishu websocket: %v", err)
		}
	}()

	// Phase 6: bridge.
	bridge := handler.New(cfg, gateway, client, ws, store, log, botID)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Info("shutting down")
		cancel()
		ws.Close()
	}()

	log.Info("bridge running")
	return bridge.Run(ctx, events)
}
