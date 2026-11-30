package feishu

import (
	"encoding/json"
	"fmt"
	"strings"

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

// BuildFinalResponseCard mirrors buildFinalResponseCard: a plain markdown
// card (no header) for forwarding a TUI-originated reply. Crucially it runs
// toFeishuMarkdown so headings/lists/code render instead of showing literal
// "##" and backticks as a plain-text message would.
func BuildFinalResponseCard(text string) string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"elements": []map[string]any{{"tag": "markdown", "content": ToFeishuMarkdown(text)}},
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

// CardCallbackResponse wraps a card JSON string as the `card` field of a
// card.action.trigger response, so Feishu updates the card atomically with the
// callback instead of racing a separate PATCH (which leaves stale state).
func CardCallbackResponse(cardJSON string) map[string]any {
	// The updated card itself is the feedback — a generic "已更新" toast is
	// confusing noise (users asked what it meant). No toast here.
	return map[string]any{
		"card": map[string]any{"type": "raw", "data": rawCard(cardJSON)},
	}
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
		cmd("🛌 定时关闭", "default", "/定时关闭"),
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
			// Mirrors the "打字命令" hint line in command-handler.ts. The
			// dynamic opencode command list is intentionally omitted: this
			// builder has no gateway access and its signature is fixed.
			markdown("_打字命令：`/状态` · `/模式 [build|plan]` · `/思考 [default|low|high|max]` · `/回复 [简洁|标准]` · `/clear` · `/bind <会话ID>` · `/connect <会话ID>` · `/模型 [provider] [页码]` · `/定时关闭 [不关闭|15|30|60|马上]`_"),
		},
	})
}

// BuildReplyModeCard mirrors buildReplyModeCard in command-handler.ts. The
// buttons carry an explicit mode so clicking one writes a valid value to the
// store; wire no-arg /回复 (and the help card's 💬 回复 button) to this card
// instead of the plain usage text.
func BuildReplyModeCard(concise bool, menuID, notice string) string {
	current := "标准"
	if concise {
		current = "简洁"
	}
	intro := "**当前：" + current + "**\n选一种："
	if notice != "" {
		intro = notice + "\n**当前：" + current + "**"
	}
	makeBtn := func(mode, label string) map[string]any {
		typ := "default"
		if (mode == "简洁") == concise {
			typ = "primary"
			label = "✅ " + label
		}
		return button(label, typ, map[string]any{
			"action": "command_execute", "menu": menuID, "command": "/回复 " + mode,
		})
	}
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("💬 回复详细程度", "blue"),
		"elements": []map[string]any{
			markdown(intro),
			actions(makeBtn("简洁", "简洁"), makeBtn("标准", "标准")),
			markdown("_简洁：只显示回答正文，不显示工具面板和状态行。\n标准：正文 + 工具面板 + 状态行。_"),
		},
	})
}

// ---------------------------------------------------------------------------
// Status card — ported from command-handler.ts buildStatusCard (/状态).
// This builder is standalone on purpose: cmdStatus still answers in plain
// text; the bridge can opt into the card without changing the handler.
// ---------------------------------------------------------------------------

// StatusCardModel is the model in use on the session.
type StatusCardModel struct {
	ProviderID string
	ID         string
	Variant    string
}

// StatusCardTokens is the session's cumulative usage.
type StatusCardTokens struct {
	Input     int64
	Output    int64
	CacheRead int64
}

// StatusCardData is everything BuildStatusCard needs. It is decoupled from
// opencode.Session so callers can build it from partial data.
type StatusCardData struct {
	SessionID string
	Title     string
	Directory string
	Model     StatusCardModel
	Agent     string
	Running   bool
	Context   int64
	Limit     int64
	Tokens    *StatusCardTokens
}

// formatCardTokens mirrors src/streaming/usage.ts formatTokens.
func formatCardTokens(n int64) string {
	abs := n
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 999_950_000:
		return fmt.Sprintf("%.2fB", float64(n)/1_000_000_000)
	case abs >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case abs >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// BuildStatusCard shows where the session lives, what it runs, whether a
// task is active and how full the context window is.
func BuildStatusCard(data StatusCardData, menuID string) string {
	lines := []string{}
	if data.Directory != "" {
		lines = append(lines, "**工作区**：`"+data.Directory+"`")
	}
	session := "`" + data.SessionID + "`"
	if title := strings.TrimSpace(data.Title); title != "" {
		session = title + " · " + session
	}
	lines = append(lines, "**会话**："+session)
	if data.Model.ProviderID != "" && data.Model.ID != "" {
		variant := data.Model.Variant
		if variant == "" {
			variant = "default"
		}
		lines = append(lines, fmt.Sprintf("**模型**：`%s/%s` · 思考 `%s`", data.Model.ProviderID, data.Model.ID, variant))
	} else {
		lines = append(lines, "**模型**：未知（先发一条消息或到 /模型 选一个）")
	}
	agent := data.Agent
	if agent == "" {
		agent = "build"
	}
	lines = append(lines, "**模式**："+agent)
	task := "⚪ 空闲"
	if data.Running {
		task = "🟢 运行中"
	}
	lines = append(lines, "**任务**："+task)
	if data.Context > 0 {
		ctx := formatCardTokens(data.Context)
		if data.Limit > 0 {
			ctx += fmt.Sprintf(" / %s（%.2f%%）", formatCardTokens(data.Limit), float64(data.Context)/float64(data.Limit)*100)
		}
		lines = append(lines, "**上下文**："+ctx)
	}
	if data.Tokens != nil {
		lines = append(lines, fmt.Sprintf("**累计**：input %s · output %s · 缓存读 %s",
			formatCardTokens(data.Tokens.Input), formatCardTokens(data.Tokens.Output), formatCardTokens(data.Tokens.CacheRead)))
	}
	cmd := func(label, command string) map[string]any {
		return button(label, "default", map[string]any{"action": "command_execute", "menu": menuID, "command": command})
	}
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("📊 状态", "blue"),
		"elements": []map[string]any{
			markdown(strings.Join(lines, "\n")),
			actions(
				cmd("🔄 刷新", "/状态"),
				cmd("🧠 模型", "/模型"),
				cmd("🧩 模式", "/模式"),
				cmd("💭 思考", "/思考"),
				cmd("💬 回复", "/回复"),
			),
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

// ---------------------------------------------------------------------------
// Model menu — ported from command-handler.ts buildProviderCard / buildModelCard
// / buildModelSelectedCard. The model menu is a two-level, self-updating card:
// level 1 lists providers, level 2 lists a provider's models (12/page, free
// first). Every button carries the menu id so navigation patches in place.
// ---------------------------------------------------------------------------

// ModelOption is the minimal model reference the cards need.
type ModelOption struct {
	ProviderID string
	ID         string
	Name       string
	Free       bool
}

func modelMenuValue(menuID, command string) map[string]any {
	return map[string]any{"action": "model_menu", "menu": menuID, "command": command}
}

// BuildModelProviderCard is level 1: one button per provider (3 per row).
func BuildModelProviderCard(providers []string, models []ModelOption, currentProvider, currentName, menuID, notice string) string {
	head := "**第 1 步：选择 provider**"
	if currentName != "" {
		head = "**当前模型：** " + currentName + "\n" + head
	}
	if notice != "" {
		head = notice + "\n" + head
	}
	elements := []map[string]any{markdown(head)}
	for i := 0; i < len(providers); i += 3 {
		chunk := providers[i:min(i+3, len(providers))]
		bs := make([]map[string]any, 0, len(chunk))
		for _, p := range chunk {
			count := 0
			free := 0
			for _, m := range models {
				if m.ProviderID == p {
					count++
					if m.Free {
						free++
					}
				}
			}
			label := p
			if free > 0 && free < count {
				label = fmt.Sprintf("%s (%d, 免费 %d)", p, count, free)
			} else {
				label = fmt.Sprintf("%s (%d)", p, count)
			}
			typ := "default"
			if p == currentProvider {
				typ = "primary"
				label = "✅ " + label
			}
			bs = append(bs, button(label, typ, modelMenuValue(menuID, "/模型 "+p)))
		}
		elements = append(elements, actions(bs...))
	}
	elements = append(elements,
		actions(button("← 返回命令菜单", "default", map[string]any{"action": "command_execute", "menu": menuID, "command": "/help"})),
		markdown("_点一个 provider 进去看它的模型；也可以 `/模型 <关键词>` 直接搜_"),
	)
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("🧠 模型菜单", "blue"),
		"elements": elements,
	})
}

// BuildModelCard is level 2: one button per model (4 per row), paged.
func BuildModelCard(models []ModelOption, title string, total, page, pages int, provider, current, menuID, notice string) string {
	head := fmt.Sprintf("**第 2 步：%s**（共 %d 个，第 %d/%d 页）\n**当前模型：** %s", title, total, page, pages, current)
	if notice != "" {
		head = notice + "\n" + head
	}
	elements := []map[string]any{markdown(head)}
	for i := 0; i < len(models); i += 4 {
		chunk := models[i:min(i+4, len(models))]
		bs := make([]map[string]any, 0, len(chunk))
		for _, m := range chunk {
			label := m.Name
			if len(label) > 40 {
				label = label[:39] + "…"
			}
			typ := "default"
			if current != "" && m.ProviderID+"/"+m.ID == current {
				typ = "primary"
				label = "✅ " + label
			}
			bs = append(bs, button(label, typ, modelMenuValue(menuID, "/模型 "+m.ProviderID+"|"+m.ID)))
		}
		elements = append(elements, actions(bs...))
	}

	back := button("← 返回 provider 列表", "default", modelMenuValue(menuID, "/模型"))
	if pages > 1 && provider != "" {
		nav := []map[string]any{back}
		if page > 1 {
			nav = append(nav, button(fmt.Sprintf("← 上一页 (%d)", page-1), "default", modelMenuValue(menuID, fmt.Sprintf("/模型 %s %d", provider, page-1))))
		}
		if page < pages {
			nav = append(nav, button(fmt.Sprintf("下一页 (%d) →", page+1), "primary", modelMenuValue(menuID, fmt.Sprintf("/模型 %s %d", provider, page+1))))
		}
		elements = append(elements, actions(nav...))
	} else {
		elements = append(elements, actions(back))
	}
	elements = append(elements, markdown("_点模型即切换_"))

	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("🧠 模型菜单", "blue"),
		"elements": elements,
	})
}

// BuildModelSelectedCard shows the result of a switch instead of another list.
func BuildModelSelectedCard(notice, current, currentName, menuID string) string {
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("🧠 模型已切换", "green"),
		"elements": []map[string]any{
			markdown(fmt.Sprintf("%s\n**当前模型：** %s\n**显示名：** %s", notice, current, currentName)),
			actions(button("🔄 重新选择", "default", modelMenuValue(menuID, "/模型"))),
		},
	})
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// BuildThinkingCard mirrors command-handler.ts buildThinkingCard: one button
// per reasoning variant, with "default" first and the current one highlighted.
func BuildThinkingCard(variants []string, current, menuID, notice string) string {
	all := append([]string{"default"}, variants...)
	seen := map[string]bool{"default": true}
	uniq := []string{"default"}
	for _, v := range variants {
		if v != "default" && !seen[v] {
			seen[v] = true
			uniq = append(uniq, v)
		}
	}
	_ = all
	bs := make([]map[string]any, 0, len(uniq))
	for _, v := range uniq {
		typ := "default"
		label := v
		if v == current {
			typ = "primary"
			label = "✅ " + label
		}
		bs = append(bs, button(label, typ,
			map[string]any{"action": "command_execute", "menu": menuID, "command": "/思考 " + v}))
	}
	head := fmt.Sprintf("**当前：%s**\n思考级别（推理强度）：", current)
	if notice != "" {
		head = notice + "\n**当前：" + current + "**"
	} else if len(uniq) <= 1 {
		head = "**当前模型没有可选的思考级别。**"
	}
	elements := []map[string]any{markdown(head)}
	if len(uniq) > 1 {
		elements = append(elements, actions(bs...), markdown("_default 表示用模型自己的默认值_"))
	} else {
		elements = append(elements, actions(button("🧠 换个模型", "default",
			map[string]any{"action": "model_menu", "menu": menuID, "command": "/模型"})))
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("💭 思考级别", "blue"),
		"elements": elements,
	})
}

// BuildSubAgentCard shows the transcript of a child (sub-agent) session.
// Like the JS builder it prefixes the supplied description with a 🔍 badge.
// BuildSessionConnectedCard is the result shown in-place on the session picker
// after /connect, so the bound session is unmistakable (a toast is too easy to
// miss).
func BuildSessionConnectedCard(sessionID, title, directory string) string {
	elements := []map[string]any{
		markdown(fmt.Sprintf("✅ 已连接会话：`%s`", sessionID)),
	}
	if title != "" {
		elements = append(elements, markdown("**标题：** "+title))
	}
	if directory != "" {
		elements = append(elements, markdown("**目录：** `"+directory+"`"))
	}
	elements = append(elements, actions(button("🔄 重新选择", "default",
		map[string]any{"action": "session_connect", "menu": "help", "command": "/sessions"})))
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("🔗 会话已连接", "green"),
		"elements": elements,
	})
}

func BuildSubAgentCard(title, content string) string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("🔍 "+title, "blue"),
		"elements": []map[string]any{markdown(content)},
	})
}

// BuildUpgradeRestartResultCard is the card posted after opencode_restart.
func BuildUpgradeRestartResultCard(outcome, version string) string {
	title, template, body := "🔄 opencode 服务已重启", "green", "新版本已生效。"
	switch outcome {
	case "later":
		title, template, body = "⏳ 稍后重启", "blue", "新版本会在下一条消息时启动。"
	case "failed":
		title, template, body = "❌ 服务没有启动", "red", "请手动检查 opencode 服务。"
	}
	if version != "" {
		body = "版本 " + version + "。" + body
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header(title, template),
		"elements": []map[string]any{markdown(body)},
	})
}

func BuildUpgradeProgressCard(notice string) string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("⬆️ 更新 opencode", "blue"),
		"elements": []map[string]any{markdown(notice)},
	})
}

func BuildUpgradeNoopCard(version string) string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("✅ opencode 已是最新版本", "green"),
		"elements": []map[string]any{markdown("当前版本 " + version + "，无需更新。")},
	})
}

func BuildUpgradeFailedCard(message string) string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("❌ 更新失败", "red"),
		"elements": []map[string]any{markdown(message)},
	})
}

// BuildUpgradeRestartCard offers "立即重启 / 稍后" after a successful upgrade.
func BuildUpgradeRestartCard(version string, elapsedSeconds int) string {
	return cardJSON(map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": header("✅ opencode 已更新", "green"),
		"elements": []map[string]any{
			markdown(fmt.Sprintf("**已更新到 %s**（用时 %ds）。\n旧服务已停止，新版本要重启服务后才生效。", version, elapsedSeconds)),
			actions(
				button("🔄 立即重启", "primary", map[string]any{"action": "opencode_restart", "choice": "now", "version": version}),
				button("⏳ 稍后", "default", map[string]any{"action": "opencode_restart", "choice": "later", "version": version}),
			),
		},
	})
}

// SessionOption is the minimal session reference the connect cards need.
type SessionOption struct {
	ID        string
	Title     string
	Directory string
	Updated   int64
}

func sessionConnectValue(menuID, command string) map[string]any {
	return map[string]any{"action": "session_connect", "menu": menuID, "command": command}
}

// BuildProjectsCard is level 1 of /sessions: one button per project directory.
func BuildProjectsCard(projects []string, counts map[string]int, menuID string) string {
	elements := []map[string]any{markdown("**第 1 步：选择项目**\n点一个项目，再选它的会话。")}
	for i := 0; i < len(projects); i += 2 {
		chunk := projects[i:min(i+2, len(projects))]
		bs := make([]map[string]any, 0, len(chunk))
		for _, d := range chunk {
			name := d
			if idx := strings.LastIndex(d, "/"); idx >= 0 {
				name = d[idx+1:]
			}
			if name == "" {
				name = "（未知项目）"
			}
			label := fmt.Sprintf("📁 %s (%d)", name, counts[d])
			bs = append(bs, button(label, "default",
				sessionConnectValue(menuID, "/sessions "+d)))
		}
		elements = append(elements, actions(bs...))
	}
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("📂 选择项目", "blue"),
		"elements": elements,
	})
}

// BuildSessionsCard is level 2: one button per session in a project.
func BuildSessionsCard(sessions []SessionOption, menuID, directory string) string {
	title := "📋 选择会话"
	head := "**点击连接到对应会话：**"
	if directory != "" {
		name := directory
		if idx := strings.LastIndex(directory, "/"); idx >= 0 {
			name = directory[idx+1:]
		}
		title = "📋 " + name + " 的会话"
		head = fmt.Sprintf("**第 2 步：%s 的会话**（共 %d 个）", name, len(sessions))
	}
	elements := []map[string]any{markdown(head)}
	if len(sessions) > 20 {
		sessions = sessions[:20]
	}
	for _, s := range sessions {
		label := s.Title
		if label == "" {
			label = "未命名会话"
		}
		if len([]rune(label)) > 30 {
			label = string([]rune(label)[:30]) + "…"
		}
		elements = append(elements, actions(button(label, "default",
			sessionConnectValue(menuID, "/connect "+s.ID))))
	}
	elements = append(elements, actions(button("← 返回项目列表", "default",
		sessionConnectValue(menuID, "/sessions"))))
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header(title, "blue"),
		"elements": elements,
	})
}
