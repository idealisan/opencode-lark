package feishu

import "encoding/json"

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

// BuildHelpCard mirrors command-handler.ts buildHelpCard with command buttons.
func BuildHelpCard() string {
	row1 := actions(
		button("🆕 新建会话", "primary", map[string]any{"action": "command_execute", "command": "/new"}),
		button("🔌 连接会话", "default", map[string]any{"action": "command_execute", "command": "/sessions"}),
		button("⏹ 打断当前任务", "danger", map[string]any{"action": "command_execute", "command": "/abort"}),
		button("🧠 模型菜单", "default", map[string]any{"action": "command_execute", "command": "/模型"}),
		button("🗜 压缩上下文", "default", map[string]any{"action": "command_execute", "command": "/compact"}),
		button("🔄 更新 opencode", "default", map[string]any{"action": "command_execute", "command": "/更新"}),
	)
	row2 := actions(
		button("📊 状态", "default", map[string]any{"action": "command_execute", "command": "/状态"}),
		button("🧩 模式", "default", map[string]any{"action": "command_execute", "command": "/模式"}),
		button("💭 回复", "default", map[string]any{"action": "command_execute", "command": "/回复"}),
		button("📁 项目", "default", map[string]any{"action": "command_execute", "command": "/项目"}),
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
