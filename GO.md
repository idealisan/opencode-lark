# Go 实现（go 分支）

这是用 Go 重写的 opencode-lark 桥接器。目标是**单二进制部署**：不再依赖 bun / Node.js，也不依赖 CGO。

## 构建

```bash
make build          # 产出 ./opencode-lark（约 15 MB，静态链接）
make vet            # 静态检查
```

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
internal/config             配置加载（JSONC / env）
internal/logging            结构化日志（标准库）
internal/opencode           opencode HTTP 网关 + SSE 事件流
internal/feishu             Feishu REST、卡片、Markdown、WebSocket（protobuf pbbp2）
internal/streaming          SSE 事件 → Action
internal/handler            消息路由与流式卡片桥接
internal/session            SQLite 会话映射（modernc/sqlite，纯 Go）
```

## 与原版的协议一致性

- opencode v2 API 在 `/api` 下，Basic Auth，`sendPrompt` 用 `text` 字段（不是 `prompt`）
- SSE 事件负载取 `data ?? properties`；一轮结束信号是 `session.execution.succeeded`
- `session.tool.input.started` 的 `id → name` 会被缓存，供后续工具事件使用
- Feishu 卡片是 `schema: "2.0"` 的 interactive 消息，用 PATCH `/im/v1/messages/{id}` 原地更新
- 群聊必须 @机器人（`mentions[].id.open_id == botOpenId`），机器人自己的消息忽略
- SQLite 表 `feishu_sessions` 与旧版字段一致，含 `is_bound` 迁移兼容

## 状态

核心链路已实现：配置、网关、SSE、Feishu REST、WebSocket 长连接、消息去重、会话映射、流式卡片、优雅退出。

未移植的高级功能（保留在原 TypeScript 实现中，可按需逐步补齐）：命令处理器、表单/问答轮询、子代理卡片、升级重启、心跳与定时任务、Webhook 服务。
