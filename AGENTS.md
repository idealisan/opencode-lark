# AGENTS.md — opencode-lark (Go)

Architecture guide for contributors. Covers module layout, key abstractions, data flow, and how to extend the system.

## What This Project Does

`opencode-lark` is a **single-binary bridge** between Feishu/Lark group chats and
a local [opencode](https://github.com/opencode-ai/opencode) server. Messages sent
in a chat flow into opencode as prompts; the agent's reply streams back into one
Feishu interactive card that is updated in place. There is no Bun / Node.js /
CGO dependency — just one static executable.

```
Feishu client
    ↕  WebSocket long connection (or webhook)
Feishu Open Platform
    ↕  WebSocket / Webhook
opencode-lark  (this project, one Go binary)
    ↕  HTTP API + SSE
opencode server  (localhost:4096, optionally supervised)
    ↕  stdio
opencode TUI
```

The Go implementation lives on `main`. The original TypeScript/Bun
implementation is preserved on the `legacy-js` branch and is no longer
developed here.

---

## Module Map

```
cmd/opencode-lark/main.go    entry point: account/env, config, wiring, shutdown

agent side
  internal/opencode          HTTP gateway + SSE + form/question/permission/command
  internal/command           slash commands
  internal/interactive       form/permission/question polling + card actions
  internal/subagent          sub-task tracking
  internal/supervisor        opencode process lifecycle (Unix/Windows split)
  internal/cron              scheduled jobs and heartbeat

chat side
  internal/feishu            REST, cards, Markdown, WebSocket (protobuf pbbp2), card registry
  internal/webhook           HTTP callback server
  internal/channel           multi-account selection
  internal/media             attachment download and upload
  internal/progress          "thinking" reaction

shared
  internal/handler           message routing, streaming cards, 404 self-healing, queue
  internal/streaming         SSE event → action
  internal/session           SQLite mapping, stale validation, observer
  internal/config, logging, types, utils
  internal/replymode, pending, welcome, debounce, upgrade
```

---

## Key Abstractions

### `handler.Bridge` (`internal/handler/bridge.go`)

The central coordinator. Owns inbound message handling (`HandleWebhookMessage`,
`HandleWSMessage`), card actions (`HandleCardAction`), outbound event processing
(`Run`) and the reply queue. It is the only place that wires the agent side to
the chat side; new features are usually attached here via `SetSupervisor`,
`SetPoller`, etc.

### `opencode.Gateway` (`internal/opencode/gateway.go`)

The **only** place in the codebase that talks to the opencode server. Every
consumer takes a `*Gateway` by injection and never builds a URL or issues a raw
HTTP call. opencode v2 serves its API under `/api` and uses Basic auth.

Protocol gotchas — the SDK's own types do not match the server:

- The real prompt body field is `text`, not the SDK's declared `prompt`.
- SSE payloads are read from `data ?? properties`.
- The SDK does **not** throw on 4xx; a wrong password looks like "no data"
  unless the response error is checked.
- Path parameters are passed flat and undeclared params need the `$body_*` /
  `$query_*` escape hatches when using the SDK wrapper.

### `streaming.Processor` (`internal/streaming/processor.go`)

Consumes the raw SSE stream from opencode and turns events into actions that
update a `StreamingCard`: text deltas, tool state changes, and the turn-end
signal. A turn ends on `session.execution.succeeded` — the server does **not**
emit `session.idle`, and `session.usage.updated` fires per step (it is not a
turn boundary).

Tool call ids live in `data.id`, the tool name only in `data.name` on
`session.tool.input.started`; the `id → name` mapping is cached for later tool
events.

### `session.Store` (`internal/session/store.go`)

SQLite-backed (via `modernc.org/sqlite`, pure Go) mapping from a Feishu chat key
(`chatID:rootID`) to an opencode session ID, so bindings survive restarts.
`ValidateAndCleanupStale` drops dead sessions; `Cleanup` uses a 7-day idle TTL
(shorter TTLs wiped legitimate long-lived bindings).

### `feishu.Client` and `feishu.CardRegistry` (`internal/feishu/`)

`Client` wraps Feishu REST + the official `oapi-sdk-go/v3` for QR onboarding and
the WebSocket long connection. `CardRegistry` persists open streaming cards and
restores them as **interrupted** on the next start — there is no in-memory card
to close on shutdown.

Because the official Go SDK's `ws.Client` only dispatches `type=event` frames and
silently drops card callbacks, the bridge owns the raw WebSocket connection
(using the SDK's exported `pbbp2.Frame` codec). Event frames go to the SDK
`EventDispatcher`; card frames go to `HandleCardAction` / `Poller.HandleAction`.

### `interactive.Poller` (`internal/interactive/poller.go`)

Polls for form/question/permission requests and drives the corresponding cards.
Since opencode 2.1, questions are **forms** (`/api/form`), so there are no
question endpoints or events to subscribe to.

### `supervisor.Supervisor` (`internal/supervisor/supervisor.go`)

Starts/stops the opencode process on demand with an idle watchdog. Platform
code is split into `process_unix.go` (`!windows`) and `process_windows.go`.
On shutdown, the server is stopped only when `ActiveStatuses` is empty.

---

## Data Flow

### Inbound (Feishu → opencode)

```
Feishu WebSocket / webhook
  → Bridge.HandleWebhookMessage / WS handler
    1. Dedup (event_id 60s, message_id 24h)
    2. Resolve or discover session via session.Store
    3. Inject [Lark context] on the first message (chat, sender, attachments)
    4. gateway.SendPrompt(sessionID, { text, files })
    5. Register SSE listener + show "thinking" reaction
    6. Queue serial processing so concurrent replies share one card safely
```

### Outbound (opencode → Feishu)

```
gateway.SubscribeEvents (SSE /api/event)
  → streaming.Processor: raw event → action
    → Bridge.Run
       TextDelta        → accumulate text, throttled in-place card PATCH
       ToolStateChange  → per-call status line + grouped count
       turn end         → close the card WITH the final text
```

Cards are `schema: "2.0"` interactive messages patched in place at
`/im/v1/messages/{id}`. Feishu card markdown cannot render tables or `#`
headings — `internal/feishu/markdown.go` rewrites agent output before it goes on
a card. The card is capped at 180 elements; overflow seals the old card and
continues in a new one.

---

## Startup Phases (`cmd/opencode-lark/main.go`)

`init` as the first argument runs the setup wizard and exits; otherwise `run()`:

0. **Account & env** — pick a config file (`OPENCODE_LARK_ACCOUNT` or interactive), load its `.env`, then `config.Load`. Missing/invalid credentials open the wizard when a terminal is available.
1. **Supervisor** — construct the opencode process supervisor and `EnsureRunning` (retries on demand).
2. **Database** — `session.Open`, validate stale sessions, clean bindings older than 7 days.
3. **Feishu client & bot identity** — resolve `GetBotInfo` for group @mention filtering, restore open cards via `CardRegistry`, announce a restart.
4. **Event streams** — `gateway.SubscribeEvents`, warm model limits, start the interactive poller.
5. **Bridge & WebSocket** — construct `handler.Bridge`, wire the card-action handler, start the Feishu WebSocket.
6. **Webhook** — start the HTTP callback server (`/health`, `/feishu/webhook`, `/feishu/card/action`).
7. **Cron/heartbeat & observer** — start scheduled jobs and the external-session observer.
8. **Signals** — on first SIGINT/SIGTERM, stop the server only if no sessions are active and cancel; a second signal forces an immediate exit.

---

## Gotchas

- **The opencode event names are not what the SDK claims.** v2 emits
  `session.text.delta`, `session.tool.input.started`, `session.tool.called`,
  `session.tool.success/failed`, `session.execution.succeeded/failed/interrupted`.
  The SDK's `session.next.*` names do not occur in the server binary, and there
  is no `session.idle`.
- **`session.usage.updated` fires per step.** Closing the card on it truncates
  the reply after the first tool call; close on `session.execution.succeeded`.
- **Tool names are only on `session.tool.input.started`** (`data.name`); later
  tool events carry only `data.id`.
- **Card callbacks can arrive over the WebSocket long connection, not just the
  webhook.** Both paths must dedup and route through `Bridge.HandleCardAction`
  then `Poller.HandleAction` so the ack can carry the updated card.
- **32-bit `linux/arm` needs an upstream patch.** The release workflow runs
  `go mod vendor`, replaces `math.MaxInt64` with `int(^uint(0) >> 1)` in
  `vendor/github.com/larksuite/oapi-sdk-go/v3/service/drive/v1/api_ext.go`,
  drops the unused `math` import, then builds. A standalone
  `scripts/patch-sdk-arm.sh` exists for local use but is not in the release path.
- **No separate card-close on shutdown.** Open cards are persisted and restored
  as "interrupted" on the next start. `systemd`'s `KillMode=process` lets the
  detached opencode server survive a bridge restart.
- **Parsed but not consumed** (kept for config compatibility): `defaultAgent`,
  `feishu.encryptKey`, `progress.maxDebounceMs`. Use `/agent` and long-connection
  mode instead. `progress.debounceMs` (default 800 ms) delays the "Typing"
  reaction.
- **Runtime verification:** the bridge has only been statically compiled and
  vetted in development; run an end-to-end check in a safe environment before
  relying on it in production.

---

## Extension Points

### Adding a slash command

1. Open `internal/command/handler.go`.
2. Register the command and aliases in the command table.
3. If it needs opencode APIs, add the method to `internal/opencode/gateway.go`.
4. If it renders a card, use the builders in `internal/feishu/cards.go` and
   register the callback action in the card registry.

### Adding a card button / action

1. Add the action tag and value handling in `internal/handler/bridge.go`
   (`HandleCardAction`) or `internal/interactive/poller.go` (`HandleAction`).
2. Build the card with `internal/feishu/cards.go`; make sure the callback
   response carries the updated card (an empty ack leaves a stale card).
3. Keep dedup at the outermost layer to avoid double-submits.

### Adding a cron job

1. Open `internal/cron/service.go`.
2. Add the job definition to the config schema in `internal/config/config.go`.
3. Register it in `CronService.Run` with a schedule and handler.
4. Enable it in `opencode-lark.jsonc` under the `cron` key.

### Adding OS-specific behavior

Keep the split in `internal/supervisor/process_unix.go` /
`process_windows.go`, then verify all seven release targets compile:
`windows/amd64`, `windows/arm64`, `darwin/amd64`, `darwin/arm64`,
`linux/amd64`, `linux/arm64`, `linux/arm` (`GOARM=7`).

### Adding a config key

Add it to `internal/config/config.go` (with a default), document it in both
READMEs, and make sure environment variables override config-file values.

---

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `FEISHU_APP_ID` | — | Feishu/Lark app ID |
| `FEISHU_APP_SECRET` | — | App secret |
| `FEISHU_DOMAIN` | `feishu` | `lark` / `international` selects Lark endpoints |
| `FEISHU_VERIFICATION_TOKEN` | empty | Webhook token verification |
| `FEISHU_ENCRYPT_KEY` | empty | Optional encrypt key (parsed, not consumed) |
| `OPENCODE_SERVER_URL` | `http://127.0.0.1:4096` | opencode server base URL |
| `OPENCODE_SERVER_USERNAME` | `opencode` | Basic-auth username |
| `OPENCODE_SERVER_PASSWORD` | empty | Basic-auth password (required for opencode v2) |
| `OPENCODE_CWD` | process cwd | Directory used for session discovery |
| `OPENCODE_LARK_CONFIG_DIR` | `~/.config/opencode-lark` | Config directory override |
| `OPENCODE_LARK_ACCOUNT` | — | Pick one app ID when several `.env.*` files exist |
| `OPENCODE_FEISHU_PORT` | `3000` | Webhook port alias |
| `FEISHU_WEBHOOK_PORT` | `3000` | Webhook port (overrides the alias) |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `LOG_FORMAT` | text | `json` for structured logs |

See `.env.example` and `opencode-lark.example.jsonc` for full reference.
