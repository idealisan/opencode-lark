# Go implementation — technical notes

User-facing documentation lives in [README.md](README.md) (English) and [README.zh-CN.md](README.zh-CN.md). This file records implementation-level details that are useful when maintaining the Go code. Architecture and extension points are in [AGENTS.md](AGENTS.md).

## Build

```bash
make build          # CGO_ENABLED=0, -trimpath, -ldflags="-s -w" → ./opencode-lark
make vet            # go vet ./...
gofmt -w cmd/ internal/
```

## Release matrix

`.github/workflows/release.yml` runs on `v*` tags and produces:

| OS | GOARCH | Extra |
|----|--------|-------|
| windows | amd64, arm64 | `.exe` suffix |
| darwin | amd64, arm64 | — |
| linux | amd64, arm64, arm | `GOARM=7` for arm |

All builds are static (`CGO_ENABLED=0`). `internal/supervisor` is split into `process_unix.go` (`!windows`) and `process_windows.go` so process management compiles on every target.

## Interactive cards

The Go bridge produces interactive cards equivalent to the original TypeScript version:

- **Help / welcome card** (`BuildHelpCard`) with command buttons (`command_execute` callbacks)
- **Pending-prompt card** (`BuildPendingPromptCard`) with queue / interrupt / cancel buttons
- **Form card** (`BuildFormCard`) with single-choice button rows, `select_static` / `multi_select_static` / `input` + submit, matching the original field names (`action: form_submit`, `sessionId`, `formId`, `field`, `choice`)
- **Permission card** with once / always / reject buttons (`permission_reply`)
- **Callback responses**: toast + updated card
- **Answered / resolved cards** for forms, permissions and pending prompts

Card callbacks arrive over the WebSocket long connection (`OnP2CardActionTrigger`) and are routed to `Bridge.HandleCardAction` then `Poller.HandleAction`.

## WebSocket transport

The bridge owns the raw WebSocket connection (using the SDK's exported
`pbbp2.Frame` codec) so it can handle `type=card` frames. The official Go SDK's
`ws.Client` only dispatches `type=event` and silently drops card callbacks,
which made every interactive button appear dead. Event frames are handed to
the SDK `EventDispatcher`; card frames go to `HandleCardAction` / `Poller` and
their `toast` + `card` response is sent back in the pbbp2 ack.

## Message handling

- Debounced messages carry the **parsed** text and attachments (not raw JSON).
- @_user_N placeholders are resolved to names; the bot's own mention is stripped.
- Post (rich text) messages are parsed into readable text and embedded images are downloaded.
- First message in a chat injects `[Lark context]` (chat, sender, attachments dir).
- Dedup TTLs: event_id 60s, message_id 24h; card callbacks use a separate 5-minute event_id map.
- Turn watchdog is 5 minutes (was 120s).

## Official Feishu/Lark SDK

QR onboarding and the WebSocket long connection now use the official
[`github.com/larksuite/oapi-sdk-go/v3`](https://github.com/larksuite/oapi-sdk-go)
(`registration.RegisterApp` and `ws.Client` + `event/dispatcher`). This removes
the hand-written protobuf frame codec (`internal/feishu/pb.go`, deleted) and the
manual device-code polling loop — the SDK handles framing, ping, reconnect and
event flattening. REST message/card calls and state stores remain in-house.

The 32-bit `linux/arm` build needs an upstream `math.MaxInt64` overflow in
`service/drive/v1` patched. `.github/workflows/release.yml` does this inline:
it runs `go mod vendor`, replaces the constant in
`vendor/github.com/larksuite/oapi-sdk-go/v3/service/drive/v1/api_ext.go`
with `int(^uint(0) >> 1)`, drops the now-unused `math` import, then builds.
The standalone `scripts/patch-sdk-arm.sh` is for local use only and is not part
of the release path.

## Protocol compatibility

- opencode v2 API lives under `/api` and uses Basic auth (`OPENCODE_SERVER_USERNAME` / `OPENCODE_SERVER_PASSWORD`).
- The real prompt body field is `text`, not the SDK's declared `prompt`.
- SSE payloads are read from `data ?? properties`.
- A turn ends on `session.execution.succeeded`; `session.usage.updated` fires per step and must not close the card.
- `session.tool.input.started` carries the tool name; later tool events only carry an id, so the `id → name` mapping is cached.
- Feishu cards are `schema: "2.0"` interactive messages patched in place at `/im/v1/messages/{id}`.
- The card is capped at 180 elements; overflow seals the old card and continues in a new one.
- SQLite uses `modernc.org/sqlite` (pure Go). Table `feishu_sessions` preserves the original schema (including the `is_bound` migration) for compatibility.

## Module layout

```
cmd/opencode-lark/main.go    startup and wiring

agent side
  internal/opencode          HTTP gateway, SSE, form/question/permission/command
  internal/command           slash commands
  internal/interactive       polling and card callbacks
  internal/subagent          sub-task tracking
  internal/supervisor        process lifecycle (platform split)
  internal/cron              jobs and heartbeat

chat side
  internal/feishu            REST, cards, Markdown, WebSocket (protobuf pbbp2), registry
  internal/webhook           HTTP callbacks
  internal/channel           multi-account selection
  internal/media             attachments
  internal/progress          thinking indicator

shared
  internal/handler           routing, streaming cards, queue, 404 self-healing
  internal/streaming         SSE event → action
  internal/session           SQLite mapping, stale validation, observer
  internal/config, logging, types, utils
  internal/replymode, pending, welcome, debounce, upgrade
```

## State files

Under the data directory (default `./data`): `sessions.db`, `open-card.json`, `reply-mode.json`, `welcome.json`, `restart-pending.json`, `attachments/`.

## Configuration & shutdown

- `internal/config.Load` validates required values at the end: app ID / secret, webhook port (1–65535), `messageDebounceMs >= 0`. With a terminal available, a validation error opens the setup wizard instead of failing outright.
- All environment variables override config-file values, including `OPENCODE_SERVER_USERNAME`, `FEISHU_VERIFICATION_TOKEN`, `FEISHU_ENCRYPT_KEY`, `FEISHU_WEBHOOK_PORT` and `FEISHU_DOMAIN` (an explicit `feishu` switches a file that says `lark` back).
- When `opencode.server.args` is unset, the supervisor's `--port` is derived from `opencode.url` (fallback 4096), so the example config and the spawned server can never disagree.
- On shutdown the idle watchdog always stops; the opencode server is terminated only when `ActiveStatuses` is empty. Open cards are restored as "interrupted" on the next start, and a second signal forces an immediate exit.
- Parsed but not consumed (kept for compatibility): `defaultAgent`, `feishu.encryptKey`, `progress.maxDebounceMs`. `progress.debounceMs` (default 800 ms) sets the delay before the "Typing" reaction.

## Known differences from the original TypeScript version (`legacy-js`)

- Deduplication uses two in-memory maps (event_id 60s, message_id 24h, 60s / 24h TTLs) rather than SQLite; card callbacks use a separate 5-minute `event_id` map. State is lost on restart.
- Environment variables override config-file values; the original TS version only used env when no config file existed.
- Logging uses `LOG_LEVEL` / `LOG_FORMAT=json` instead of `OHMYOPENCLAW_LOG_LEVEL`.
- Markdown conversion covers the main rules but not every edge case of the original adapter.
- `ReplyQuestion` and `GetForm` gateway methods exist but are not called; questions are handled through form polling.

## Runtime verification

The bridge has not been run on the development machine used to produce this code — only static compilation and `go vet` were performed. Run an end-to-end check in a safe environment before relying on it in production.
