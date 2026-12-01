# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/).

## Unreleased (2026-12-01)

### Changed
- `main` 分支已完全移除 Bun / Node.js / TypeScript 代码与构建流程，仅保留 Go 实现；CI 与 Release workflow 不再构建 JS 制品。原 TypeScript/Bun 实现保留在 `legacy-js` 分支，不再开发。
- 项目文档（README 中英双语、AGENTS.md、CONTRIBUTING.md、GO.md）全部更新为 Go 版本。

## 0.6.14 (2026-11-30)

### Fixed
- **/状态输出**：重写为清晰结构（会话→状态→标题→模型→历史消息，其他运行会话单列），去掉原来"没有运行中会话"与"当前会话详情"和两次"会话空闲"自相矛盾的堆叠。
- **"已更新" toast**：移除回调响应里无意义的通用 toast。
- **会话绑定丢失**：空闲清理从 30 分钟改为 7 天——原来离开半小时后回来绑定就被清掉，导致 /状态、/abort 等拿不到会话。
- **/状态空结果**：无活跃会话/未绑定时给出明确提示，不再是空白的"会话状态："。

## 0.6.13 (2026-11-30)

### Fixed
- **help 菜单命令结果**：卡片按钮点击不再返回空 ack / 独立纯文本——命令结果作为卡片在回调响应中原地更新所点卡片，`/help` 不再双次更新。
- **卡片命令 SessionID**：`/状态`、`/abort`、`/compact` 等从 help 卡点击时，从 store 按会话键解析 SessionID 并传入命令上下文（原来缺失导致"当前没有会话"/空白结果）；群聊线程用 `last_active` 最新映射兜底。
- **/状态内容**：显示会话标题与模型、会话空闲状态，历史消息文案改为诚实表述（原来恒为"1 条"）。
- **/回复**：支持 5 个别名且结果卡与 store 写入一致（原来 `concise` 等别名会显示"简洁"但存成标准）；补 `/reply`、`/` 别名。
- **/compact**：改为"已提交压缩请求"而非立即假成功。

## 0.6.12 (2026-11-30)

### Fixed
- **Webhook 链路**：异步处理改用 `context.WithoutCancel`（原来 handler 返回后 ctx 立即取消，导致群消息/媒体/会话创建的 HTTP 调用全部失败）；token 校验兼容 body/header/query 三种位置并复原请求体（原来 challenge 与 v2 事件会 401/400）；过滤机器人自身消息防回环；类型断言加 comma-ok 防畸形事件 panic。
- **agent 切换**：`AgentInfo` 补 `id` 字段，`/模式` 与 `/agent` 列出 id 并按 id 切换（原来用 display name "Build" 调用 API 必失败），同时接受 name 输入。
- **群聊卡片按钮**：卡片回调用 `cardKey` 解析正确的 feishu key（`chatID:rootID`），原来群内点"连接会话/模型/思考"写入裸 chatID 导致按钮无效。
- **404 自愈**：重试前清理 `lastText`（原来旧答案残留造成拼接/重复），且只复用标题属于本聊天的 session（原来会接到别人的会话串话）。
- **群聊上下文**：新增 `GetMessage`，按 `parent_id` 把被引消息作为 `> 引用` 块前置到 prompt（原来回复"改一下这个"模型看不到被引内容）；新增 `GetUserInfo` 带 10 分钟缓存，`larkTag` 按 mentions→API→open_id 回退（原来群聊显示 `ou_xxx`）。
- **媒体链路**：下载改为读 max+1 字节正确检测 50MB 超限（原来静默截断落盘损坏文件）；图片按魔数嗅探扩展名（原来存成 .bin 模型看不到图）；文件名净化/限长；出站路径用 `EvalSymlinks` + 分隔符边界防逃逸，>20MB 跳过。
- **飞书限流**：识别 429/99991400，按 `Retry-After` 或指数退避重试（≤3 次），原来卡片 PATCH 遇限流直接停更。
- **会话连接结果卡**：`/connect` 成功后卡片原地更新为「🔗 会话已连接」并显示 session ID/标题/目录（原来是易错过的 toast，或无反馈）。
- **防抖/配置**：`progress.debounceMs` 现在控制 Typing 表情延迟（默认 800ms）；`messageDebounceMs` 默认 0（关闭，与 JS 一致）。
- **安装器 Go 化**：`install.sh` 不再依赖 Bun，改为从 GitHub Releases 下载静态二进制（校验 sha256、失败回退 `go build`），systemd `ExecStart` 指向二进制；默认 clone 的仓库改为 `idealisan/opencode-lark`。
- **端口/关闭/校验**：示例与 `restart-when-idle.sh` 的 5096 改为 4096，未配置 server.args 时从 URL 解析端口；优雅关闭先看活跃会话再决定是否停 server，第二次信号强退；补齐 env 覆盖与配置 Validate()；多账号非交互支持 `OPENCODE_LARK_ACCOUNT`。
- **文档/CI**：README 中英双语改 `releases/latest`、补命令别名与配置项；GO.md 修正过时描述；CI 新增 Go build/vet/test job。

### Note
- `defaultAgent`、`feishu.encryptKey`、`progress.maxDebounceMs` 仍是兼容字段，已解析但未消费；事件加密建议用长连接模式代替。

## 0.6.11 (2026-11-30)

### Fixed
- **原生命令修复**：`SendCommand` 的 body 字段名由 `{command, arguments}` 改为 v2.4.2 要求的 `{name, text}`，修复所有 `/review` 等 opencode 原生命令 400 失败。
- **首条斜杠命令**：欢迎卡不再把 `[Lark context]` 前缀塞进消息正文，修复新会话第一条 `/help` 被当普通 prompt 的问题。
- **多行文本保留**：`ResolveMentions` 只在剥离 bot @ 时按行压缩空格，用户换行/代码块/列表不再被压成一行。
- **排队/打断流程**：排队消息改为串行处理，避免多条回复并发共用一张卡导致串话/丢答案；"打断"先等旧轮真正停止再发新 prompt。
- **崩溃/竞态**：5 处 `Close()` 加 `sync.Once`（防 stop channel 二次关闭 panic）；WebSocket ping 与心跳间隔加 clamp（防 `NewTicker(0)` panic）；watchdog 与事件循环的共享变量加锁；404 重试前关闭旧卡释放 goroutine；debounce timer 竞态修复。
- **附件**：下载失败给出明确提示而非静默丢弃；同名附件生成唯一文件名避免互相覆盖；纯图片/文件补描述文本。
- **子任务卡**：消息解析适配 v2.4.2 的 `content[]`/顶层 `type` 字段，修复详情卡恒空。
- **命令别名**：补 `/帮助`、`/中断`、`/压缩`、`/models`；移除占位命令的假成功文案。
- **死代码清理**：删除无调用的占位函数与 `var _` 死变量。

## 0.6.10 (2026-11-30)

### Fixed
- **WebSocket 握手**：连接建立后立即发 ping 帧（官方 SDK 行为），修复此前最长 120 秒收不到任何飞书消息的问题。
- **卡片回调**：同步处理并把更新后的卡片放进回调响应原子返回，修复按钮点击后卡片状态错乱/看起来没反应；对 event_id 去重，避免飞书重发导致表单/权限重复提交。
- **命令交互**：`/模型`、`/思考`、`/sessions` 改为 JS 式两级/自更新卡片；补齐 `/connect`、`/项目`、`/更新`、`/自动关闭`、`/模式` 与 opencode 原生命令；修复帮助卡按钮命令错误。
- **卡片生命周期**：`StreamingCard.Close` 加 `sync.Once`，消除双 listener 共用卡片时的 `close of closed channel` 崩溃。
- **watchdog**：改为 120s + 依据 SSE 活动（含 502 重试事件）重置，避免上游重试时把仍在进行的任务误判为"已中断"。
- **消息外观**：markdown 转换按行状态机重写，支持 `~~~` 代码块、表格、带空格分割线、三种复选框、图片空 alt；外部 session 回复改用卡片而非纯文本，markdown 不再裸显。
- **tokens 统计**：按 JS `formatTokens` 做 k/M/B 单位换算，结束卡片保留 usage 行。
- **cron/心跳**：支持 `every Nm/Nh`、`daily HH:MM`；任务用独立 `cron:<name>` 会话并发到指定 chat；服务被空闲停掉时心跳不再误报。
- **消息防抖默认关闭**，消除每条消息固定 10 秒延迟；Typing reaction 竞态、表单/权限卡发错聊天、404 自愈无限重试等一并修复。

## 0.6.0 (2026-11-30)

### Added
- **Go 重写版**（现 `main` 分支）：单二进制、无 bun/Node.js/CGO 依赖。含完整初始化向导（平台选择 + 终端二维码扫码）、opencode 网关与 SSE、Feishu REST/ WebSocket（protobuf pbbp2）、流式卡片、斜杠命令、表单/权限/问答轮询、Webhook 回调、进程自动启停、附件处理、子代理追踪、Cron/心跳、多账号选择等，功能对标原 TypeScript 版。
- **多平台 Release**：`.github/workflows/release.yml` 在 push `v*` tag 时构建 7 个平台的 Go 二进制（Windows/macOS/Linux × amd64/arm64，另加 Linux armv7），并附带 sha256 校验文件。
- 平台选择加入初始化向导（Feishu / Lark），避免 Lark 用户被写成飞书配置。

### Fixed
- Windows 交叉编译失败：将 supervisor 的进程管理拆分为 Unix/Windows 平台实现。
- 流式卡片回复文本重复累加、最终卡片未发出的两个致命缺陷。

## 0.5.1 (2026-11-28)

### Fixed

- Log timestamps now use the machine's local timezone (with UTC offset) instead
  of a fixed UTC `Z` timestamp.

## 0.4.0 (2026-10-20)

### Features

- **opencode v2 support**: the bridge now targets opencode v2's `/api` namespace
  with Basic auth (`OPENCODE_SERVER_PASSWORD` / `OPENCODE_SERVER_USERNAME`).
  A new `OpencodeGateway` (`src/opencode/gateway.ts`) is the single access
  point to the server; every consumer takes it by injection.
- **Feishu QR onboarding**: `opencode-lark init` can now create the Feishu app
  for you — a terminal QR code is shown, scanning it with the Feishu mobile app
  yields the App ID / App Secret and writes them to the config.
- **Streaming reply on the card**: the agent's text now streams into the
  CardKit card (throttled) instead of being posted as a separate card at the end.
- **Per-tool-call status**: each tool invocation gets its own status line with
  a summary of what it ran, plus a grouped count summary (`shell ×3`).
- **Markdown adapted to Feishu**: agent output is rewritten before it reaches a
  card — tables become nested lists, headings become bold lines, task
  checkboxes and blockquotes are converted. Fenced code blocks are untouched.
- **Attachments reach the model**: images and files sent in Feishu are now
  attached to the opencode prompt as `files: [{uri, name}]` with a `file://`
  URI, so the model can actually look at them instead of only being told a
  path.
- **Visible failure messages**: when opencode cannot answer a question (no
  `/api/question` endpoint) or a permission action fails, the user is told
  instead of the click silently doing nothing.

### Bug Fixes

- **Auth failures are detected**: the SDK does not throw on 4xx, so a wrong
  password looked like a healthy server. `ping()` now reports it and the
  startup check fails fast with a pointer to `OPENCODE_SERVER_PASSWORD`.
- **Root-session discovery**: session discovery passes `parentID=null`, so
  sub-agent sessions are no longer bound to a Feishu thread.
- **Turn-end detection**: opencode v2 ends a turn with
  `session.execution.succeeded` and does not emit `session.idle`; the reply
  card is now closed correctly instead of buffering forever.
- **Tool events**: the v2 tool event payload keys (`data.id`, `data.name`) are
  read correctly, so tools are no longer collapsed into a single entry.
- **Bun resolution**: the npm scripts resolve bun from `~/.bun/bin` when it is
  not on `PATH`, so they work in non-interactive shells.

### Known limitations

- Question ("ask the user") cards are disabled on opencode v2.0.29 — it has no
  question endpoints and no question events. Permission cards still work, and
  clicking a question button now explains why nothing happened.

## 0.1.21 (2026-03-04)

### Improvements

- **No build step**: bin entry now imports TypeScript source directly via Bun, eliminating the need for `tsc` build before publish. No more stale dist issues.

## 0.1.20 (2026-03-04)

### Bug Fixes

- **Build**: Rebuild dist with all debounce fixes (v0.1.19 was published with stale dist)

## 0.1.19 (2026-03-04)

### Features

- **Message debounce/batching**: Smart batching of rapid multi-message inputs (e.g. image + text combos). Text/post messages trigger immediate flush; media messages buffer with a configurable 10s timer fallback. Configure via `messageDebounceMs` in config.
- **Graceful shutdown**: `dispose()` flushes all pending debounce buffers on process exit.

### Bug Fixes

- **Debounce key isolation**: Messages now keyed by `open_id:feishuKey` (includes root_id for thread replies), preventing cross-thread message merging.
- **Reaction cleanup**: "Typing" reaction is now correctly removed from the original reaction message, not the last message in a batch.
- **Init race condition**: Per-key initialization guard ensures the debounce timer cannot fire before thinking/reaction context is set, even under concurrent webhook delivery.
- **Text-during-init safety**: Text messages arriving while a debounce key is initializing are deferred until init completes, preventing premature flushes without context.
- **Error resilience**: `try/finally` guarantees init completion even if `sendThinking()` or `addReaction()` fails.

## [0.1.17] - 2026-03-04

### Fixed

- Outbound media: in the event-driven flow, `sendDetectedFiles()` is now called only when no `StreamingBridge` is active, preventing duplicate uploads/sends

## [0.1.16] - 2026-03-04

### Fixed

- Outbound media 文件路径正则扩展支持中文标点，修复含中文符号的路径无法被正确识别的问题

## [0.1.15] - 2026-03-04

### Changed

- Lark 上下文签名策略调整：每条飞书消息都携带签名标记，首条消息注入完整上下文说明，后续消息仅附加简短 `[Lark]` 前缀，减少 token 消耗

### Lark MCP Integration — 2026-03-04 (18/18 tools passed)

End-to-end validation of `lark-openapi-mcp` tool chain — all tools callable directly from opencode agent:

| Category | Tools | Status |
|----------|-------|--------|
| docx | import, markdownWrite, markdownRead, rawContent, search | ✅ 5/5 |
| drive | upload, download | ✅ 2/2 |
| bitable | create app, create table, list tables, list fields, create/search/update record | ✅ 6/6 |
| im | chat list, chat members | ✅ 2/2 |
| wiki | search, getNode | ✅ 2/2 |

## [0.1.14] - 2026-03-04

### Added

- Outbound media: agent responses containing file paths are detected, validated against an allowlist, and uploaded to Feishu as images/files
- Lark context signature: first message per session includes a `[Lark]` prefix with save-file instructions so the AI knows files go to a specific directory
- Bot identity resolution: `getBotInfo()` fetches bot's open_id at startup for accurate @mention filtering in group chats
- `/sessions` command: current active session pinned at top, sessions listed as interactive card buttons for quick connection
- `/sessions` command: sessions displayed as interactive cards (no relative timestamps)
- `sessionManager.getExisting()` method for retrieving current session without creating new one
- `getAttachmentsDir()` shared utility for consistent attachment directory paths (`src/utils/paths.ts`)
- AGENTS.md files in key src/ subdirectories for contributor orientation

### Fixed

- `getBotInfo()` response parsing: Feishu `/bot/v3/info` returns `bot` at top level (not under `data`), causing empty `botOpenId` and broken group @mention filtering
- TOCTOU race condition in outbound media: all filesystem operations now use resolved `realPath` consistently
- String prefix prefilter added to `sendDetectedFiles()` in `outbound-media.ts` — skips unnecessary filesystem calls for paths outside allowlist
- Lark signature Set bounded to 1001 entries (`> 1000` triggers clear) to prevent unbounded memory growth
- 3 failing tests fixed (mock `getExisting`, group @mention test, quoted message assertion)

### Changed

- `MAX_FILE_SIZE_BYTES` split into `MAX_DOWNLOAD_BYTES` (50MB) and `MAX_UPLOAD_BYTES` (20MB) for clarity
- Deleted orphaned `src/memory/` directory (functionality previously removed)
- 8 unused variables prefixed with `_`, removed unused `Statement` import and 3 unused class fields
- `expandTilde`, `extractFilePaths`, `isImageFile` un-exported (internal-only in outbound-media.ts)
- Removed duplicate `dedup:` key in smoke test
- 6 `console.log` calls replaced with no-op in test files
- Centralized 3 hardcoded attachment directory paths to use shared `getAttachmentsDir()`

### Security

- Outbound media allowlist enforces TOCTOU-safe path resolution
- String prefix prefilter in `sendDetectedFiles()` prevents unnecessary filesystem access for non-allowlist paths
- Signature injection bounded (Set clears after exceeding 1000 entries) to prevent memory exhaustion

### Docs

- Root AGENTS.md updated: removed deleted `memory/` module references from Data Flow and Startup Phases
- Sub-directory AGENTS.md files added for handler/, feishu/, streaming/, session/, channel/, utils/

## [0.1.3] - 2026-02-26

### Fixed

- Shebang changed from `#!/usr/bin/env node` to `#!/usr/bin/env bun` — project requires Bun runtime (`bun:sqlite`)

## [0.1.2] - 2026-02-26

### Added

- Interactive CLI setup wizard: first-run experience guides new users through credential entry, server validation, `.env` creation, and auto-start
- `opencode-lark init` command to re-run the setup wizard at any time
- Minimal `.env` file parser (`loadEnvFile`) — loads environment variables before config phase

### Changed

- Startup Phase 0 added: env file loading + setup wizard check before normal boot sequence
- `needsSetup()` only triggers when no config file exists, credentials are missing, AND stdin is a TTY

### Docs

- READMEs updated: setup wizard shown as primary Quick Start path
- Added `opencode-lark init` tip for re-running wizard

## [0.1.1] - 2026-02-26

### Added

- Interactive question cards: when the AI agent asks a question, Feishu users see a card with clickable answer buttons
- Interactive permission cards: file edit, bash, and webfetch approvals rendered as Feishu cards with Allow/Reject buttons
- Card action callbacks via WebSocket long connection (`card.action.trigger`)
- Toast feedback + card replacement on button click (buttons disabled after answering)
- Interactive poller fallback: polls `/question` and `/permission` endpoints every 3s in case SSE events are missed
- Chinese README (`README.zh-CN.md`)

### Fixed

- Card action callback timeout (error 200340): handler now returns immediately within Feishu's 3s requirement
- Interactive cards sent as direct JSON instead of CardKit v2 wrapper (fixes `content type illegal` error)
- Permission event type corrected from `permission.updated` to `permission.asked`
- POST timeout no longer kills SSE listener when session is blocked on a question

### Changed

- Removed dead code: `editMessage`, `appendText`, `SessionBusy`, `ReasoningDelta`

### Docs

- Added callback subscription setup guide (Step 8) — required for interactive cards
- Added `cardkit:card:write` permission to required permissions table
- Added error 200340 to troubleshooting table

## [0.1.0] - 2026-02-25

### Initial Open-Source Release

- Feishu/Lark ↔ opencode bidirectional messaging via WebSocket long connection
- Real-time streaming cards with tool progress indicators (CardKit v2)
- Sub-agent task tracking with expandable progress cards
- Channel abstraction layer (`ChannelPlugin` interface for extensibility)
- Session management with TUI session discovery and automatic binding
- Cron scheduling service with configurable jobs
- Heartbeat monitoring with Feishu status notifications
- SQLite-backed conversation memory with context injection
- Message deduplication to prevent duplicate processing
- Configurable via JSONC config file + environment variables
- TypeScript with strict mode, zero-error build
- 248 unit + integration tests (vitest)
