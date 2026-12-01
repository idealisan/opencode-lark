# opencode-lark（Go 版）

**单二进制桥接器**：把飞书 / Lark 群聊与本地 [opencode](https://github.com/opencode-ai/opencode) 服务连起来。群里发的消息作为 prompt 送进 opencode，agent 的回复流式更新到同一张飞书交互卡片里。

本项目不依赖 Bun / Node.js / CGO，只有一个静态可执行文件。原 TypeScript/Bun 实现保留在 [`legacy-js`](https://github.com/idealisan/opencode-lark/tree/legacy-js) 分支，不再继续开发。

## 功能

- 双向消息：飞书/Lark ⇄ opencode 会话，thread 与 session 的映射持久化在 SQLite。
- **流式卡片**：文本增量、工具调用面板、状态行合并到一张卡片，节流并串行更新，避免触发飞书限频。
- **交互式初始化向导**：平台选择（飞书 / Lark）、二维码扫码创建应用、掩码密码输入、服务端连通性检查。
- **斜杠命令**、表单/问答/权限卡片、Webhook 卡片按钮回调。
- **进程托管**：按需启动/停止 opencode，带空闲看门狗。
- 附件处理、agent 产出文件上传、子代理追踪、定时任务、心跳、多账号选择。

## 下载

从 [最新 Release](https://github.com/idealisan/opencode-lark/releases/latest) 获取预编译二进制：

| 系统 | amd64 | arm64 | armv7 |
|------|-------|-------|-------|
| Windows | ✅ `.exe` | ✅ `.exe` | — |
| macOS | ✅ | ✅ | — |
| Linux | ✅ | ✅ | ✅ |

每个二进制都有 `.sha256` 校验文件。

## 一键安装（Linux / macOS）

```bash
curl -fsSL https://raw.githubusercontent.com/idealisan/opencode-lark/main/install.sh | bash
```

安装脚本会从 GitHub Releases 下载对应平台的静态二进制、运行 `opencode-lark init`，并安装 systemd **用户**服务。桥接本身不需要 Bun / Node.js。常用变量：

| 变量 | 用途 |
|------|------|
| `OPENCODE_LARK_VERSION` | Release 版本（默认 `v0.6.11`；`latest` 通过 GitHub API 解析） |
| `OPENCODE_LARK_NO_SERVICE=1` | 不安装 systemd 服务（手动运行二进制） |
| `FEISHU_APP_ID` / `FEISHU_APP_SECRET` / `OPENCODE_SERVER_PASSWORD` | 非交互式配置 |

后续更新：`bash ~/opencode-lark/install.sh update`。

## 从源码构建

需要 **Go 1.27+**。

```bash
git clone https://github.com/idealisan/opencode-lark.git
cd opencode-lark
make build          # → ./opencode-lark（静态链接，约 11–12 MB）
make vet            # 静态检查
```

也可以直接：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o opencode-lark ./cmd/opencode-lark
```

交叉编译示例（Linux armv7）：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o opencode-lark-linux-armv7 ./cmd/opencode-lark
```

## 快速开始

```bash
./opencode-lark init     # 4 步向导，不启动桥接
./opencode-lark          # 启动桥接
```

向导依次询问：

1. **平台**：`1` 飞书（中国版）或 `2` Lark（国际版）。默认值从 `FEISHU_DOMAIN` 推断。
2. **凭据**：`1` 扫码自动创建应用（推荐）或 `2` 手动输入 App ID / App Secret。密码为掩码输入。
3. **opencode server**：URL、Basic auth 密码，随后做连通性检查（HTTP 401 会提示重输）。
4. **保存**：写入 `~/.config/opencode-lark/.env.<appId>`，权限 `0600`。

若缺少凭据且 stdin 是终端，直接启动也会自动进入同一个向导。

## 配置

配置文件按以下顺序在当前目录查找：

```
opencode-lark.jsonc
opencode-lark.json
opencode-feishu.jsonc
opencode-feishu.json
```

支持 JSONC 注释与 `${ENV_VAR}` 插值。会先加载 `~/.config/opencode-lark/.env.<appId>`，但不会覆盖已有的环境变量。

没有配置文件时完全使用环境变量；**有**配置文件时，凭据与 server 相关的环境变量仍然优先。

| 变量 | 默认值 | 说明 |
|------|--------|------|
| `FEISHU_APP_ID` | — | 飞书/Lark 应用 ID |
| `FEISHU_APP_SECRET` | — | 应用密钥 |
| `FEISHU_DOMAIN` | `feishu` | `lark` 或 `international` 切换到 Lark 端点 |
| `FEISHU_VERIFICATION_TOKEN` | 空 | Webhook token 校验 |
| `FEISHU_ENCRYPT_KEY` | 空 | 可选加密 key |
| `OPENCODE_SERVER_URL` | `http://127.0.0.1:4096` | opencode 服务地址 |
| `OPENCODE_SERVER_USERNAME` | `opencode` | Basic auth 用户名 |
| `OPENCODE_SERVER_PASSWORD` | 空 | Basic auth 密码（opencode v2 必需） |
| `OPENCODE_CWD` | 当前目录 | 会话发现目录 |
| `OPENCODE_LARK_CONFIG_DIR` | `~/.config/opencode-lark` | 配置目录覆盖 |
| `OPENCODE_LARK_ACCOUNT` | — | 多个 `.env.*` 时按 app ID 指定账号 |
| `OPENCODE_FEISHU_PORT` | `3000` | Webhook 端口别名 |
| `FEISHU_WEBHOOK_PORT` | `3000` | Webhook 端口（覆盖上面的别名） |
| `messageDebounceMs`（配置文件） | `0` | 在该窗口内合并连续消息；`0` 表示关闭防抖 |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `LOG_FORMAT` | text | `json` 输出结构化日志 |

存在多个 `.env.*` 时，会弹出交互式的账号选择列表。

## 斜杠命令

| 命令 | 作用 |
|------|------|
| `/help` / `/帮助` | 帮助，并列出 `/api/command` 里的 opencode 命令 |
| `/new` | 新建会话 |
| `/abort` / `/中断` | 中断当前执行 |
| `/compact` / `/压缩` | 压缩上下文 |
| `/状态` / `/status` | 会话状态与历史消息数 |
| `/模型` / `/model` / `/models` | 列出/切换模型 |
| `/agent` | 列出/切换 agent |
| `/回复` | 切换简洁/完整回复模式 |
| `/项目` | 显示项目目录 |
| `/sessions` | 列出会话 |
| `/connect` | 连接已有会话 |
| `/更新` | 升级信息 |
| `/自动关闭` | 设置空闲自动关闭 |

## Webhook 端点

| 路径 | 用途 |
|------|------|
| `/health` | 存活检查 |
| `/feishu/webhook` | 飞书事件回调 |
| `/feishu/card/action` | 卡片按钮回调（3 秒内应答） |

卡片按钮需要把飞书应用的回调订阅设为长连接模式，并订阅 `card.action.trigger`。

## 数据文件

数据目录（默认 `./data`）下有：`sessions.db`（会话映射）、`open-card.json`（流式卡片状态，重启后按“已中断”关闭）、`reply-mode.json`、`welcome.json`、`restart-pending.json` 和 `attachments/`。

## 架构

```
cmd/opencode-lark/main.go    启动与组装

agent 侧
  internal/opencode          HTTP 网关 + SSE + form/question/permission/command
  internal/command           斜杠命令
  internal/interactive       form/权限/问答轮询
  internal/subagent          子任务追踪
  internal/supervisor        opencode 进程生命周期（Unix/Windows 分平台）
  internal/cron              定时任务与心跳

聊天侧
  internal/feishu            REST、卡片、Markdown、WebSocket（protobuf pbbp2）、卡片状态注册
  internal/webhook           HTTP 回调服务
  internal/channel           多账号选择
  internal/media             附件下载与上传
  internal/progress          思考中 reaction

通用
  internal/handler           消息路由、流式卡片、404 自愈、排队
  internal/streaming         SSE 事件 → Action
  internal/session           SQLite 映射、stale 校验、Observer
  internal/config、logging、types、utils
  internal/replymode、pending、welcome、debounce、upgrade
```

协议要点：opencode v2 的 API 在 `/api` 下并使用 Basic auth；`sendPrompt` 发送 `text` 字段（不是 `prompt`）；SSE 负载取 `data ?? properties`；一轮结束信号是 `session.execution.succeeded`，`session.usage.updated` 是每一步都会发。飞书卡片是 `schema: "2.0"` 的交互消息，通过 PATCH `/im/v1/messages/{id}` 原地更新。

完整架构见 [AGENTS.md](AGENTS.md)，实现细节见 [GO.md](GO.md)。

## 开发

```bash
make vet                      # go vet ./...
go build ./...                # 编译所有包（不运行）
```

推送 `v*` tag 时，release 工作流（`.github/workflows/release.yml`）会自动构建全部制品。

## 说明

- 桥接器需要可访问的 opencode 服务；配置后 `supervisor` 可以帮你拉起。
- 群消息只有在 @机器人时才会处理。
- 卡片上限 180 个元素，超长回复会自动续到新卡片。
- `defaultAgent`、`feishu.encryptKey` 仅解析未消费（兼容旧配置）：切换 agent 请用 `/agent`；事件加密尚未实现，建议用长连接模式。`progress.debounceMs`（默认 800 毫秒）控制 "Typing" 表情出现的延迟；`maxDebounceMs` 未使用。
- 关闭时只有在没有活跃会话的情况下才会停止 opencode server；未关闭的卡片会保存，下次启动标记为“已中断”。第二次 `SIGINT` / `SIGTERM` 强制立即退出。
- 原 TypeScript/Bun 实现保留在 `legacy-js` 分支；`main` 为 Go 版。
