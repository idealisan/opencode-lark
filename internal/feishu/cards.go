package feishu

import (
	"encoding/json"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

// This file ports the JS card builders (card-builder.ts, form-card.ts,
// pending-prompt-card.ts, interactive-card-response.ts, subagent-card.ts)
// so the Go bridge produces the same interactive cards and button callbacks.

func text(content string) map[string]any {
	return map[string]any{"tag": "plain_text", "content": content}
}

func larkMd(content string) map[string]any {
	return map[string]any{"tag": "lark_md", "content": content}
}

func markdown(content string) map[string]any {
	return map[string]any{"tag": "markdown", "content": content}
}

func button(label, typ string, value map[string]any) map[string]any {
	return map[string]any{
		"tag":   "button",
		"text":  text(label),
		"type":  typ,
		"value": value,
	}
}

func actions(items ...map[string]any) map[string]any {
	return map[string]any{"tag": "action", "actions": items}
}

func header(title, template string) map[string]any {
	return map[string]any{
		"title":    text(title),
		"template": template,
	}
}

func cardJSON(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// BuildThinkingCard mirrors card-builder.ts buildThinkingCard.
func BuildThinkingCard() string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("🤔 思考中...", "blue"),
		"elements": []map[string]any{{"tag": "div", "text": larkMd("正在处理你的消息，请稍候...")}},
	})
}

// BuildResponseCard mirrors buildResponseCard (28KB limit, 4000 char truncate).
func BuildResponseCard(msg string) string {
	if len([]rune(msg)) > 4000 {
		r := []rune(msg)
		msg = string(r[:4000]) + "\n\n...(内容过长，已截断)"
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("✅ 回复", "green"),
		"elements": []map[string]any{{"tag": "div", "text": larkMd(msg)}},
	})
}

// BuildErrorCard mirrors buildErrorCard.
func BuildErrorCard(msg string) string {
	if msg == "" {
		msg = "处理请求时发生错误，请稍后重试。"
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("❌ 出错了", "red"),
		"elements": []map[string]any{{"tag": "div", "text": larkMd(msg)}},
	})
}

// BuildPendingPromptCard mirrors pending-prompt-card.ts with three buttons.
func BuildPendingPromptCard(id, preview, sessionID string) string {
	// quote each line like the JS version
	quoted := ""
	for i, line := range splitLines(preview) {
		if i > 0 {
			quoted += "\n"
		}
		quoted += "> " + line
	}
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("⏳ 上一条还在执行", "orange"),
		"elements": []map[string]any{
			markdown("**新消息**\n" + quoted),
			markdown("这条消息怎么处理？"),
			actions(
				button("⏳ 本轮结束后发送", "primary", map[string]any{"action": "pending_prompt", "pendingId": id, "sessionID": sessionID, "choice": "queue"}),
				button("⚡ 强制中断并发送", "default", map[string]any{"action": "pending_prompt", "pendingId": id, "sessionID": sessionID, "choice": "interrupt"}),
				button("✖ 取消", "danger", map[string]any{"action": "pending_prompt", "pendingId": id, "sessionID": sessionID, "choice": "cancel"}),
			),
		},
	})
}

// BuildPendingResolvedCard mirrors pending-prompt-card.ts result card.
func BuildPendingResolvedCard(choice string) string {
	textByChoice := map[string]string{
		"queue":     "已排队，等这一轮结束后发送。",
		"interrupt": "已打断这一轮，正在发送新消息。",
		"cancel":    "已取消这条消息。",
	}
	tmpl := "green"
	if choice == "cancel" {
		tmpl = "grey"
	}
	title := "✅ 已处理"
	if choice == "cancel" {
		title = "✖ 已取消"
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header(title, tmpl),
		"elements": []map[string]any{{"tag": "markdown", "content": textByChoice[choice]}},
	})
}

// BuildInteractiveCallbackResponse returns the immediate acknowledgement sent
// to Feishu while the actual action is processed in the background.
func BuildInteractiveCallbackResponse(action *types.FeishuCardAction) map[string]any {
	value := action.Action.Value
	switch value["action"] {
	case "pending_prompt":
		choice := value["choice"]
		if choice == "" || choice == "steer" {
			choice = "queue"
		}
		label := map[string]string{
			"queue": "已排队…", "interrupt": "已打断，正在发送…", "cancel": "已取消",
		}[choice]
		typ := "success"
		if choice == "cancel" {
			typ = "info"
		}
		return map[string]any{
			"toast": map[string]any{"type": typ, "content": label},
			"card":  map[string]any{"type": "raw", "data": rawCard(BuildPendingResolvedCard(choice))},
		}
	case "form_submit":
		return map[string]any{"toast": map[string]any{"type": "info", "content": "正在提交选择…"}}
	case "permission_reply":
		reply := value["reply"]
		label := map[string]string{
			"once": "Allowed (once)", "always": "Always allowed", "reject": "Rejected",
		}[reply]
		if label == "" {
			label = reply
		}
		typ, icon := "success", "✅"
		if reply == "reject" {
			typ, icon = "warning", "❌"
		}
		return map[string]any{
			"toast": map[string]any{"type": typ, "content": icon + " " + label},
			"card":  map[string]any{"type": "raw", "data": rawCard(buildPermissionResultCard(reply))},
		}
	case "opencode_restart":
		content := "正在重启 opencode 服务…"
		if value["choice"] == "later" {
			content = "好的，下一条消息时启动新版本"
		}
		return map[string]any{"toast": map[string]any{"type": "info", "content": content}}
	}
	return map[string]any{}
}

func rawCard(card string) map[string]any {
	var out map[string]any
	_ = json.Unmarshal([]byte(card), &out)
	return out
}

func buildPermissionResultCard(reply string) string {
	labels := map[string]string{"once": "Allowed (once)", "always": "Always allowed", "reject": "Rejected"}
	label := labels[reply]
	rejected := reply == "reject"
	title, template := "✅ Permission Request Resolved", "green"
	if label != "" {
		if rejected {
			title, template = "❌ Permission: "+label, "red"
		} else {
			title = "✅ Permission: " + label
		}
	}
	content := "**Status:** Already handled in opencode TUI."
	if label != "" {
		content = "**Decision:** " + label
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header(title, template),
		"elements": []map[string]any{{"tag": "div", "text": larkMd(content)}},
	})
}

// BuildHelpCard mirrors command-handler.ts buildHelpCard with command buttons.
func BuildHelpCard() string {
	menuID := "help"
	cmd := func(label, typ, command string) map[string]any {
		return button(label, typ, map[string]any{"action": "command_execute", "menu": menuID, "command": command})
	}
	row1 := actions(
		cmd("🆕 新建会话", "primary", "/new"),
		cmd("🔌 连接会话", "default", "/sessions"),
		cmd("⏹ 打断当前任务", "danger", "/abort"),
		cmd("🧠 模型菜单", "default", "/模型"),
		cmd("🛌 定时关闭", "default", "/自动关闭"),
		cmd("🗜 压缩上下文", "default", "/compact"),
		cmd("🔄 更新 opencode", "default", "/更新"),
	)
	row2 := actions(
		cmd("📊 状态", "default", "/状态"),
		cmd("🧩 模式", "default", "/模式"),
		cmd("💭 思考", "default", "/思考"),
		cmd("💬 回复", "default", "/回复"),
		cmd("📁 项目", "default", "/项目"),
	)
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("⚡ 命令菜单", "blue"),
		"elements": []map[string]any{
			markdown("**选择要执行的命令：**"),
			row1, row2,
		},
	})
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
		} else {
			cur += string(r)
		}
	}
	out = append(out, cur)
	return out
}
