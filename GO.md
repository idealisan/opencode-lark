# Go 实现（go 分支）

这是用 Go 重写的 opencode-lark 桥接器。目标是**单二进制部署**：不再依赖 bun / Node.js，也不依赖 CGO。

## 构建

```bash
make build          # 产出 ./opencode-lark（约 11–12 MB，静态链接）
make vet            # 静态检查
```

预编译二进制可从 [v0.6.0 Release](https://github.com/idealisan/opencode-lark/releases/tag/v0.6.0) 下载，包含 **7 个平台**：

| OS | 架构 |
|----|------|
| Windows | amd64、arm64（`.exe`） |
| macOS | amd64、arm64 |
| Linux | amd64、arm64、**armv7** |

每个二进制都附带 `.sha256` 校验文件。JS/Bun 版源码包（`.tar.gz` / `.zip`）也在同一 Release 中。发布由 `.github/workflows/release.yml` 在 push `v*` tag 时自动构建。

也可以直接：
```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o opencode-lark ./cmd/opencode-lark
```

## 运行

配置和原版完全兼容：

- 从 `~/.config/opencode-lark/.env.<appId>` 加载环境变量（不覆盖已有环境变量）
- 从当前目录的 `opencode-lark.jsonc` / `opencode-lark.json` / `opencode-feishu.jsonc` / `opencode-feishu.json` 加载配置
- 支持 `${ENV_VAR}` 插值和 JSONC 注释
- `FEISHU_DOMAIN=lark`（或 `international`）切换到 Lark 端点

```bash
./opencode-lark
```

## 架构

```
cmd/opencode-lark/main.go   启动流程（配置 → 网关 → 数据库 → WS/SSE → 桥接）

agent 侧：
internal/opencode           HTTP 网关 + SSE 事件流 + form/question/permission/command
internal/command            斜杠命令处理器
internal/interactive        form/permission/question 轮询与回调
internal/subagent           子任务追踪
internal/supervisor         opencode 进程启停（含 Windows 平台拆分）
internal/cron               定时任务与心跳

聊天侧：
internal/feishu             REST、卡片、Markdown、WebSocket（protobuf pbbp2）、状态注册表
internal/webhook            HTTP 事件/卡片回调服务
internal/channel            多账号 .env.* 选择
internal/media              附件下载与出站上传
internal/progress           思考中 reaction

通用：
internal/handler            总桥接（消息路由、流式卡片、404 自愈、排队、命令分发）
internal/streaming          SSE 事件 → Action
internal/session            SQLite 映射、stale 校验、Observer
internal/config / logging / types / utils
internal/replymode / pending / welcome / debounce / upgrade
```

## 与原版的协议一致性

- opencode v2 API 在 `/api` 下，Basic Auth，`sendPrompt` 用 `text` 字段（不是 `prompt`）
- SSE 事件负载取 `data ?? properties`；一轮结束信号是 `session.execution.succeeded`
- `session.tool.input.started` 的 `id → name` 会被缓存，供后续工具事件使用
- Feishu 卡片是 `schema: "2.0"` 的 interactive 消息，用 PATCH `/im/v1/messages/{id}` 原地更新
- 群聊必须 @机器人（`mentions[].id.open_id == botOpenId`），机器人自己的消息忽略
- SQLite 表 `feishu_sessions` 与旧版字段一致，含 `is_bound` 迁移兼容

## 初始化与启动交互（已完整复刻）

- `opencode-lark init` → 4 步向导，**不启动桥接进程**。
- 直接启动时若缺少凭据且 attached to TTY，也会自动进入同一个向导。
- Step 1 平台选择：Feishu（飞书 · 中国版）/ Lark（国际版），默认值从 `FEISHU_DOMAIN` 推断。
- Step 2 凭据：`1` 扫码自动创建应用（推荐）/ `2` 手动输入。
  - 扫码走完整 device-code 流程：`init` → `begin` → **终端渲染真实二维码**（`skip2/go-qrcode`）→ 轮询 `poll`；返回 `client_id` / `client_secret`，并按 `tenant_brand` 自动切换到 Lark。
  - 手动输入用 `x/term` 做掩码密码输入。
- Step 3 opencode server：URL（可用 `OPENCODE_SERVER_URL`）、Basic auth 密码掩码输入、连通性检查（401 提示重输，其他失败可重试）。
- Step 4 保存：写入 `~/.config/opencode-lark/.env.<appId>`（权限 0600），字段与 TS 版一致。

## 状态

核心链路已实现：配置、网关、SSE、Feishu REST、WebSocket 长连接、消息去重、会话映射、流式卡片、优雅退出、初始化向导与二维码。

## 已移植的高级功能

- `internal/command`：斜杠命令（/new /abort /compact /状态 /模型 /agent /回复 /项目 /sessions /connect /更新 /自动关闭 /help）
- `internal/interactive`：form / permission / question 轮询 + Feishu 表单卡片 + 按钮回调回写
- `internal/webhook`：`/feishu/webhook`、`/feishu/card/action`、`/health`，token 校验、3 秒应答
- `internal/supervisor`：opencode 进程自动启停、pid 文件、空闲看门狗
- `internal/media`：图片/文件消息下载、`file://` 附件、出站图片/文件上传
- `internal/subagent`、`internal/cron`（定时任务+心跳）、`internal/upgrade`（重启标记）
- `internal/replymode` / `internal/pending` / `internal/welcome` / `internal/debounce` / `internal/progress`
- `internal/channel`：多账号 `.env.*` 交互式选择
- 流式卡片：180 元素预算、封卡换卡、内容去重、`open-card.json` 状态与重启恢复
- 会话：启动时 stale 校验、定时清理、404 自愈重建；模型上下文预热、SessionObserver
