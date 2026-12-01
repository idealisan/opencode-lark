# opencode-lark (Go)

A **single-binary bridge** between Feishu/Lark group chats and a local [opencode](https://github.com/opencode-ai/opencode) server. Messages from a chat are sent to opencode as prompts; the agent's reply streams back into one Feishu interactive card that is updated in place.

This project has no Bun / Node.js / CGO dependency — just one static executable. The original TypeScript/Bun implementation is preserved on the [`legacy-js`](https://github.com/idealisan/opencode-lark/tree/legacy-js) branch and is no longer developed.

## Features

- Two-way messaging: Feishu/Lark ⇄ opencode sessions, with per-chat session binding persisted in SQLite.
- **Streaming cards**: text deltas, tool-call panels and status lines are merged into a single card, throttled and serialized to respect Feishu rate limits.
- **Interactive setup wizard**: platform selection (Feishu or Lark), QR-code app registration, masked password entry and server connectivity check.
- **Slash commands**, form/question/permission cards, card-button callbacks via webhook.
- **Server supervision**: starts/stops the opencode process on demand, with an idle watchdog.
- Attachments, agent-produced media upload, sub-agent tracking, cron jobs, heartbeat, multi-account selection.

## Downloads

Prebuilt binaries from the [latest release](https://github.com/idealisan/opencode-lark/releases/latest):

| OS | amd64 | arm64 | armv7 |
|----|-------|-------|-------|
| Windows | ✅ `.exe` | ✅ `.exe` | — |
| macOS | ✅ | ✅ | — |
| Linux | ✅ | ✅ | ✅ |

Each binary has a `.sha256` sidecar.

## One-line install (Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/idealisan/opencode-lark/main/install.sh | bash
```

The installer downloads the matching static binary from GitHub Releases, runs
`opencode-lark init`, and installs a systemd **user** service. No Bun / Node.js
is installed for the bridge itself. Useful knobs:

| Variable | Purpose |
|----------|---------|
| `OPENCODE_LARK_VERSION` | Release tag (default `v0.6.11`; `latest` resolves via the GitHub API) |
| `OPENCODE_LARK_NO_SERVICE=1` | Skip the systemd unit (run the binary manually) |
| `FEISHU_APP_ID` / `FEISHU_APP_SECRET` / `OPENCODE_SERVER_PASSWORD` | Non-interactive setup |

Update later with `bash ~/opencode-lark/install.sh update`.

## Install from source

Requires **Go 1.27+**.

```bash
git clone https://github.com/idealisan/opencode-lark.git
cd opencode-lark
make build          # → ./opencode-lark (statically linked, ~11–12 MB)
make vet            # static checks
```

Or directly:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o opencode-lark ./cmd/opencode-lark
```

Cross-compilation example (Linux armv7):

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o opencode-lark-linux-armv7 ./cmd/opencode-lark
```

## Quick start

```bash
./opencode-lark init     # 4-step wizard, does not start the bridge
./opencode-lark          # run the bridge
```

The wizard asks:

1. **Platform** — `1` Feishu (China) or `2` Lark (international). Default is inferred from `FEISHU_DOMAIN`.
2. **Credentials** — `1` scan a QR code to create the app automatically (recommended), or `2` enter App ID / App Secret manually. Passwords are entered with masked input.
3. **opencode server** — URL, Basic-auth password, then a live connectivity check (HTTP 401 prompts to re-enter).
4. **Save** — writes `~/.config/opencode-lark/.env.<appId>` with mode `0600`.

If credentials are missing and stdin is a terminal, starting the bridge runs the same wizard automatically.

## Configuration

Config files are searched in this order in the current directory:

```
opencode-lark.jsonc
opencode-lark.json
opencode-feishu.jsonc
opencode-feishu.json
```

JSONC comments and `${ENV_VAR}` interpolation are supported. Environment files `~/.config/opencode-lark/.env.<appId>` are loaded first; existing environment variables are never overwritten.

When no config file exists, the bridge falls back to environment variables. When a config file **does** exist, environment values for credentials/server still take precedence.

| Variable | Default | Description |
|----------|---------|-------------|
| `FEISHU_APP_ID` | — | Feishu/Lark app ID |
| `FEISHU_APP_SECRET` | — | App secret |
| `FEISHU_DOMAIN` | `feishu` | `lark` or `international` selects Lark endpoints |
| `FEISHU_VERIFICATION_TOKEN` | empty | Webhook token verification |
| `FEISHU_ENCRYPT_KEY` | empty | Optional encrypt key |
| `OPENCODE_SERVER_URL` | `http://127.0.0.1:4096` | opencode server base URL |
| `OPENCODE_SERVER_USERNAME` | `opencode` | Basic-auth username |
| `OPENCODE_SERVER_PASSWORD` | empty | Basic-auth password (required for opencode v2) |
| `OPENCODE_CWD` | process cwd | Directory used for session discovery |
| `OPENCODE_LARK_CONFIG_DIR` | `~/.config/opencode-lark` | Config directory override |
| `OPENCODE_LARK_ACCOUNT` | — | Pick one app ID when several `.env.*` files exist |
| `OPENCODE_FEISHU_PORT` | `3000` | Webhook port alias |
| `FEISHU_WEBHOOK_PORT` | `3000` | Webhook port (overrides the alias) |
| `messageDebounceMs` (config file) | `0` | Merge rapid messages within this window; `0` disables debounce |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `LOG_FORMAT` | text | `json` for structured logs |

When multiple `.env.*` files exist, the bridge offers an interactive account picker.

## Slash commands

| Command | Action |
|---------|--------|
| `/help` / `/帮助` | Help, plus opencode commands from `/api/command` |
| `/new` | Create a new session |
| `/abort` / `/中断` | Interrupt the current execution |
| `/compact` / `/压缩` | Compact the context |
| `/状态` / `/status` | Session status and history size |
| `/模型` / `/model` / `/models` | List or switch models |
| `/agent` | List or switch agents |
| `/回复` | Switch concise/full reply mode |
| `/项目` | Show the project directory |
| `/sessions` | List sessions |
| `/connect` | Connect to an existing session |
| `/更新` | Upgrade information |
| `/自动关闭` | Configure idle auto-shutdown |

## Webhook endpoints

| Path | Purpose |
|------|---------|
| `/health` | Liveness check |
| `/feishu/webhook` | Feishu event callbacks |
| `/feishu/card/action` | Card button callbacks (responds within 3 s) |

For card buttons, configure the Feishu app's callback subscription to long-connection mode and subscribe to `card.action.trigger`.

## Data files

Under the configured data directory (default `./data`): `sessions.db` (session bindings), `open-card.json` (streaming card state, restored as "interrupted" after a restart), `reply-mode.json`, `welcome.json`, `restart-pending.json`, and `attachments/`.

## Architecture

```
cmd/opencode-lark/main.go    startup and wiring

Agent side
  internal/opencode          HTTP gateway + SSE + form/question/permission/command
  internal/command           slash commands
  internal/interactive       form/permission/question polling
  internal/subagent          sub-task tracking
  internal/supervisor        opencode process lifecycle (Unix/Windows split)
  internal/cron              scheduled jobs and heartbeat

Chat side
  internal/feishu            REST, cards, Markdown, WebSocket (protobuf pbbp2), card registry
  internal/webhook           HTTP callback server
  internal/channel           multi-account selection
  internal/media             attachment download and upload
  internal/progress          "thinking" reaction

Shared
  internal/handler           message routing, streaming cards, 404 self-healing, queue
  internal/streaming         SSE event → action
  internal/session           SQLite mapping, stale validation, observer
  internal/config, logging, types, utils
  internal/replymode, pending, welcome, debounce, upgrade
```

Protocol notes: opencode v2 serves `/api` with Basic auth; `sendPrompt` posts the `text` field (not `prompt`); SSE payloads are read from `data ?? properties`; a turn ends on `session.execution.succeeded`, while `session.usage.updated` fires per step. Feishu cards are `schema: "2.0"` interactive messages patched at `/im/v1/messages/{id}`.

See [AGENTS.md](AGENTS.md) for the full architecture guide and [GO.md](GO.md) for implementation notes.

## Development

```bash
make vet                      # go vet ./...
go build ./...                # compile all packages (no execution)
```

The release workflow (`.github/workflows/release.yml`) builds all artifacts when a `v*` tag is pushed.

## Notes

- The bridge requires a reachable opencode server; `supervisor` can start one for you if configured.
- Group messages are processed only when the bot is @mentioned.
- Cards are capped at 180 elements; longer replies spill into a new card.
- `defaultAgent` and `feishu.encryptKey` are parsed for compatibility but not consumed. Use `/agent` to switch agents and long-connection mode instead of event encryption. `progress.debounceMs` (default 800 ms) controls the delay before the "Typing" reaction appears; `maxDebounceMs` is not used.
- On shutdown the bridge stops the opencode server only when no session is active; open cards are persisted and restored as "interrupted" on the next start. A second `SIGINT` / `SIGTERM` forces an immediate exit.
- The original TypeScript/Bun implementation is preserved on the `legacy-js` branch; `main` is the Go version.
