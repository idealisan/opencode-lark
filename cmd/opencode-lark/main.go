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

// pickAccount selects a config file. It mirrors channel.Manager.Pick but never
// silently picks the first account in a non-interactive environment: either
// OPENCODE_LARK_ACCOUNT selects an app ID, or the fallback is logged.
func pickAccount(log *logging.Logger) *channel.Account {
	mgr := channel.New()
	accounts := mgr.List()
	if len(accounts) == 0 {
		return nil
	}
	if len(accounts) == 1 {
		return &accounts[0]
	}
	if wanted := strings.TrimSpace(os.Getenv("OPENCODE_LARK_ACCOUNT")); wanted != "" {
		for i := range accounts {
			if accounts[i].AppID == wanted {
				return &accounts[i]
			}
		}
		log.Warn("OPENCODE_LARK_ACCOUNT=%s 不匹配任何账号，改用第一个 (%s)", wanted, accounts[0].AppID)
		return &accounts[0]
	}
	if !term.IsTerminal(int(syscall.Stdin)) {
		log.Warn("检测到 %d 个账号且无终端：默认选择第一个 (%s)；请用 OPENCODE_LARK_ACCOUNT 指定",
			len(accounts), accounts[0].AppID)
		return &accounts[0]
	}
	return mgr.Pick()
}

func run(log *logging.Logger) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Phase 0: account selection and env loading.
	if account := pickAccount(log); account != nil {
		if err := loadEnvFile(account.FilePath); err != nil {
			log.Warn("load env %s: %v", account.FilePath, err)
		}
	}
	cfg, err := config.Load("")
	if err != nil || cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "" {
		// Missing credentials (and other validation errors) are recoverable
		// through the wizard, but only when there is a terminal to drive it.
		if term.IsTerminal(int(syscall.Stdin)) {
			if err != nil {
				log.Warn("配置无效：%v，进入初始化向导", err)
			}
			if werr := cli.RunWizard(ctx); werr != nil {
				return werr
			}
			if account := pickAccount(log); account != nil {
				_ = loadEnvFile(account.FilePath)
			}
			cfg, err = config.Load("")
		}
	}
	if err != nil {
		return err
	}
	if cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "" {
		return fmt.Errorf("Feishu credentials missing: set FEISHU_APP_ID / FEISHU_APP_SECRET or run init")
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
	// Stop the idle watchdog on exit. Terminating the server itself is decided
	// by the shutdown handler below, based on whether sessions are still active.
	defer sup.CloseGraceful()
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
	// A chat→session binding is a long-lived resource: users come back after
	// hours. 30 minutes of inactivity wiped bindings and left /状态 empty;
	// stale sessions are already handled by ValidateAndCleanupStale above.
	_ = store.Cleanup(7 * 24 * time.Hour)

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
		// The JS bridge closes all streaming cards first. In the Go version
		// open cards are persisted by the registry and restored as
		// "interrupted" on the next start, so there is no in-memory card to
		// close here. Do check for active sessions before killing the server:
		// stopping it mid-turn would abort the reply. systemd's
		// KillMode=process lets the detached server survive our teardown.
		if statuses, aerr := gateway.ActiveStatuses(context.Background()); aerr != nil {
			log.Warn("check active sessions: %v — leaving opencode server running", aerr)
		} else if len(statuses) == 0 {
			sup.Stop()
		} else {
			log.Info("%d active session(s) — leaving opencode server running", len(statuses))
		}
		cancel()
		ws.Close()

		// A second SIGINT/SIGTERM forces an immediate exit, e.g. when a
		// session is stuck and the operator does not want to wait.
		<-sigCh
		log.Warn("second signal — forcing exit")
		os.Exit(1)
	}()

	log.Info("bridge running (webhook :%d)", cfg.Feishu.WebhookPort)
	if err := bridge.Run(ctx, events); err != nil {
		sup.Stop()
		return err
	}
	return nil
}
