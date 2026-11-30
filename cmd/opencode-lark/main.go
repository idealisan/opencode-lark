// Command opencode-lark bridges Feishu/Lark chats to a local opencode server.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/idealisan/opencode-lark-go/internal/channel"
	"github.com/idealisan/opencode-lark-go/internal/cli"
	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/cron"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/handler"
	"github.com/idealisan/opencode-lark-go/internal/interactive"
	"github.com/idealisan/opencode-lark-go/internal/logging"
	"github.com/idealisan/opencode-lark-go/internal/opencode"
	"github.com/idealisan/opencode-lark-go/internal/session"
	"github.com/idealisan/opencode-lark-go/internal/supervisor"
	"github.com/idealisan/opencode-lark-go/internal/types"
	"github.com/idealisan/opencode-lark-go/internal/upgrade"
	"github.com/idealisan/opencode-lark-go/internal/webhook"
)

func main() {
	log := logging.New("opencode-lark")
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

func run(log *logging.Logger) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Phase 0: account selection and env loading.
	if account := channel.New().Pick(); account != nil {
		if err := loadEnvFile(account.FilePath); err != nil {
			log.Warn("load env %s: %v", account.FilePath, err)
		}
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	if cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "" {
		if term.IsTerminal(int(syscall.Stdin)) {
			if err := cli.RunWizard(ctx); err != nil {
				return err
			}
			if account := channel.New().Pick(); account != nil {
				_ = loadEnvFile(account.FilePath)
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

	serverURL := strings.ReplaceAll(cfg.Opencode.URL, "localhost", "127.0.0.1")
	gateway := opencode.NewGateway(serverURL, cfg.Opencode.Username, cfg.Opencode.Password, cfg.Opencode.CWD, log)

	// Phase 1: server supervisor (starts opencode on demand).
	sup := supervisor.New(supervisor.Config{
		Command:       cfg.Opencode.Server.Command,
		Args:          cfg.Opencode.Server.Args,
		PIDFile:       filepath.Join(cfg.DataDir, "opencode-server.pid"),
		StateFile:     filepath.Join(cfg.DataDir, "autostop.json"),
		IdleTimeoutMs: int64(cfg.Opencode.Server.IdleTimeoutMs),
		Gateway:       gateway, Log: log,
	})
	defer sup.Close()
	if !sup.EnsureRunning(ctx) {
		log.Warn("opencode server not reachable — will retry on demand")
	}

	// Phase 2: database.
	store, err := session.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	_ = store.ValidateAndCleanupStale(ctx, gateway)
	_ = store.Cleanup(30 * time.Minute)

	// Phase 3: Feishu client and bot identity.
	client := feishu.NewClient(cfg.Feishu.AppID, cfg.Feishu.AppSecret, cfg.Feishu.Domain, feishu.WithLogger(log))
	botID := ""
	if info, err := client.GetBotInfo(ctx); err == nil {
		botID = info.OpenID
		log.Info("bot identity: %s (%s)", info.AppName, info.OpenID)
	} else {
		log.Warn("get bot info: %v — group @mention filtering disabled", err)
	}

	// Restore cards left open by a previous process.
	registry := feishu.NewCardRegistry(cfg.DataDir)
	defer registry.Close()
	registry.Restore(ctx, client)
	upgrade.AnnounceRestart(ctx, cfg, client)

	// Phase 4: event streams.
	var lastEventID string
	events := gateway.SubscribeEvents(ctx, &lastEventID)
	go gateway.WarmModelLimits(ctx)

	// Card action callback: route to the form/question/permission handler.
	poller := interactive.New(gateway, client, "", log)
	// Route form/permission cards to the chat actually bound to the session,
	// not whichever chat happened to send the last message.
	poller.SetChatForSession(func(sessionID string) string {
		key, err := store.FindBySession(ctx, sessionID)
		if err != nil || key == "" {
			return ""
		}
		return strings.SplitN(key, ":", 2)[0]
	})
	go poller.Run(ctx)
	defer poller.Close()

	ws := feishu.NewWSClient(client)
	// Phase 5: bridge (declared before the card handler closure uses it).
	bridge := handler.New(cfg, gateway, client, ws, store, registry, log, botID)
	bridge.SetSupervisor(sup)
	bridge.SetPoller(poller)

	// Card button clicks can arrive over the WebSocket long connection rather
	// than the webhook. Route them to the same handler and let the WS ack carry
	// the response back to Feishu.
	ws.SetCardHandler(func(body map[string]any) map[string]any {
		actionMap, _ := body["action"].(map[string]any)
		operator, _ := body["operator"].(map[string]any)
		contextMap, _ := body["context"].(map[string]any)
		sv := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
		act := &types.FeishuCardAction{
			OpenMessageID: sv(contextMap, "open_message_id"),
			OpenChatID:    sv(contextMap, "open_chat_id"),
			EventID:       sv(body, "event_id"),
		}
		if act.OpenMessageID == "" {
			act.OpenMessageID = sv(body, "open_message_id")
		}
		if act.OpenChatID == "" {
			act.OpenChatID = sv(body, "open_chat_id")
		}
		act.Operator.OpenID = sv(operator, "open_id")
		if actionMap != nil {
			act.Action.Tag = sv(actionMap, "tag")
			if v, ok := actionMap["value"].(map[string]any); ok {
				act.Action.Value = map[string]string{}
				for k, val := range v {
					if s, ok := val.(string); ok {
						act.Action.Value[k] = s
					}
				}
			}
			if fv, ok := actionMap["form_value"].(map[string]any); ok {
				act.Action.FormValue = fv
			}
		}
		// Drop redelivered callbacks at the outermost layer, before Bridge or
		// Poller can act (a form/permission double-submit otherwise happens).
		if !bridge.DedupCardAction(act) {
			return map[string]any{}
		}
		// Run synchronously so the callback response can carry the updated
		// card — returning an empty response lets Feishu keep the stale card
		// and race with our PATCH. Card actions finish quickly (local calls).
		if result := bridge.HandleCardAction(ctx, act); result != nil {
			return result
		}
		if result := poller.HandleAction(ctx, act); result != nil {
			return result
		}
		return feishu.BuildInteractiveCallbackResponse(act)
	})
	go func() {
		if err := ws.Run(ctx); err != nil && ctx.Err() == nil {
			log.Error("feishu websocket: %v", err)
		}
	}()

	hook := webhook.New(cfg.Feishu.VerificationToken, cfg.Feishu.WebhookPort,
		func(c context.Context, ev *types.FeishuMessageEvent) {
			bridge.HandleWebhookMessage(c, ev)
		},
		func(c context.Context, a *types.FeishuCardAction) map[string]any {
			if !bridge.DedupCardAction(a) {
				return map[string]any{}
			}
			if result := bridge.HandleCardAction(c, a); result != nil {
				return result
			}
			if result := poller.HandleAction(c, a); result != nil {
				return result
			}
			return feishu.BuildInteractiveCallbackResponse(a)
		})
	go func() {
		if err := hook.Start(ctx); err != nil && ctx.Err() == nil {
			log.Warn("webhook server: %v", err)
		}
	}()

	// Cron + heartbeat.
	cronSvc := cron.New(cfg, gateway, client, log)
	cronSvc.SetExpectedDownCheck(sup.IsIdleStopped)
	cronSvc.Run(ctx)
	defer cronSvc.Close()

	// Session observer for TUI-initiated sessions.
	obs := session.NewObserver(gateway, log, func(id string) {
		log.Info("observed external session: %s", id)
		bridge.ForwardSession(context.Background(), id)
	})
	go obs.Run(ctx)
	defer obs.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Info("shutting down")
		cancel()
		ws.Close()
	}()

	log.Info("bridge running (webhook :%d)", cfg.Feishu.WebhookPort)
	return bridge.Run(ctx, events)
}

var _ = base64.StdEncoding
var _ = http.MethodGet
