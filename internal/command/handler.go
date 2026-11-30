// Package command implements Feishu slash commands.
package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

type Logger interface {
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
}

type Context struct {
	Ctx       context.Context
	ChatID    string
	SessionID string
	Text      string
	Args      []string
	Gateway   *opencode.Gateway
	Log       Logger
}

type Handler struct {
	cmds map[string]func(*Context) (string, bool)
	log  Logger
}

func New(log Logger) *Handler {
	h := &Handler{cmds: map[string]func(*Context) (string, bool){}, log: log}
	h.register()
	return h
}

func (h *Handler) register() {
	h.cmds["/help"] = cmdHelp
	h.cmds["/帮助"] = cmdHelp
	h.cmds["/new"] = cmdNew
	h.cmds["/abort"] = cmdAbort
	h.cmds["/中断"] = cmdAbort
	h.cmds["/compact"] = cmdCompact
	h.cmds["/压缩"] = cmdCompact
	h.cmds["/状态"] = cmdStatus
	h.cmds["/status"] = cmdStatus
	h.cmds["/模型"] = cmdModel
	h.cmds["/model"] = cmdModel
	h.cmds["/models"] = cmdModel
	h.cmds["/agent"] = cmdAgent
	h.cmds["/模式"] = cmdMode
	h.cmds["/回复"] = cmdReply
	h.cmds["/reply"] = cmdReply
	h.cmds["/项目"] = cmdProject
	h.cmds["/sessions"] = cmdSessions
	h.cmds["/connect"] = cmdConnect
	h.cmds["/更新"] = cmdUpdate
	h.cmds["/自动关闭"] = cmdAutoClose
}

// Has reports whether name is a bridge command (with or without the slash).
func (h *Handler) Has(name string) bool {
	_, ok := h.cmds[strings.TrimSpace(name)]
	if !ok {
		_, ok = h.cmds["/"+strings.TrimLeft(name, "/")]
	}
	return ok
}

func (h *Handler) Names() []string {
	out := make([]string, 0, len(h.cmds))
	for k := range h.cmds {
		out = append(out, k)
	}
	return out
}

// Handle processes a command, returning the reply text and whether it was handled.
func (h *Handler) Handle(c *Context) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(c.Text))
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", false
	}
	fn, ok := h.cmds[fields[0]]
	if !ok {
		return fmt.Sprintf("未知命令：%s（发送 /help 查看可用命令）", fields[0]), true
	}
	c.Args = fields[1:]
	return fn(c)
}

func cmdHelp(c *Context) (string, bool) {
	var b strings.Builder
	b.WriteString("可用命令：\n/new 新建会话\n/abort 中断当前执行\n/compact 压缩上下文\n/状态 查看会话状态\n/模型 切换模型\n/agent 切换 agent\n/回复 简洁回复模式\n/项目 切换项目目录\n/sessions 列出会话\n/connect 连接已有会话\n/更新 升级 opencode\n/自动关闭 设置空闲自动关闭\n/help 本帮助")
	if cmds, err := c.Gateway.Commands(c.Ctx); err == nil && len(cmds) > 0 {
		b.WriteString("\n\nopencode 命令：\n")
		for _, cmd := range cmds {
			fmt.Fprintf(&b, "- %s %s\n", cmd.Name, cmd.Description)
		}
	}
	return b.String(), true
}

func cmdNew(c *Context) (string, bool) {
	s, err := c.Gateway.CreateSession(c.Ctx, "Feishu new session")
	if err != nil {
		return "新建会话失败：" + err.Error(), true
	}
	return "已新建会话：" + s.ID, true
}

func cmdAbort(c *Context) (string, bool) {
	if c.SessionID == "" {
		return "当前没有会话", true
	}
	if err := c.Gateway.Abort(c.Ctx, c.SessionID); err != nil {
		return "中断失败：" + err.Error(), true
	}
	return "已中断当前执行", true
}

func cmdCompact(c *Context) (string, bool) {
	if c.SessionID == "" {
		return "当前没有会话", true
	}
	if err := c.Gateway.CompactSession(c.Ctx, c.SessionID); err != nil {
		return "压缩失败：" + err.Error(), true
	}
	// The API only queues the compaction — it returns before the summary
	// exists. Do not claim the context is already compacted.
	return "已提交压缩请求，完成后上下文会更新", true
}

func cmdStatus(c *Context) (string, bool) {
	statuses, err := c.Gateway.ActiveStatuses(c.Ctx)
	if err != nil {
		return "读取状态失败：" + err.Error(), true
	}
	var b strings.Builder
	b.WriteString("📊 会话状态\n\n")
	if c.SessionID == "" {
		if len(statuses) == 0 {
			b.WriteString("当前没有运行中的会话。\n")
		} else {
			b.WriteString("运行中的会话：\n")
			for id, st := range statuses {
				fmt.Fprintf(&b, "- %s：%s\n", id, st.Type)
			}
		}
		b.WriteString("本聊天尚未绑定 opencode 会话——发一条消息或点「新建会话」即可绑定。")
		return b.String(), true
	}

	// The bound session is the subject. Show its state once, from the status
	// map (busy/type) or "空闲" when it is not running — never both.
	state := "空闲"
	if st, ok := statuses[c.SessionID]; ok {
		state = st.Type
	}
	fmt.Fprintf(&b, "当前会话：%s\n状态：%s\n", c.SessionID, state)

	// GetSession returns (nil, nil) on 404 — a bound session may have been
	// deleted on the server without the bridge noticing.
	if session, err := c.Gateway.GetSession(c.Ctx, c.SessionID); err == nil && session != nil {
		if session.Title != "" {
			fmt.Fprintf(&b, "标题：%s\n", session.Title)
		}
		if session.Model.ProviderID != "" && session.Model.ID != "" {
			model := session.Model.ProviderID + "/" + session.Model.ID
			if session.Model.Variant != "" && session.Model.Variant != "default" {
				model += " (" + session.Model.Variant + ")"
			}
			fmt.Fprintf(&b, "模型：%s\n", model)
		}
	}

	// limit<=0 makes Gateway omit the limit query param, so this is the real
	// total rather than the 5 messages the JS status card reads for tokens.
	if msgs, err := c.Gateway.Messages(c.Ctx, c.SessionID, 0, ""); err == nil {
		fmt.Fprintf(&b, "历史消息：%d 条\n", len(msgs))
	}

	// Other running sessions (not the bound one), if any.
	var others []string
	for id, st := range statuses {
		if id != c.SessionID {
			others = append(others, fmt.Sprintf("- %s：%s", id, st.Type))
		}
	}
	if len(others) > 0 {
		b.WriteString("\n其他运行中的会话：\n")
		b.WriteString(strings.Join(others, "\n"))
	}
	return b.String(), true
}

func cmdModel(c *Context) (string, bool) {
	if len(c.Args) == 0 {
		models, err := c.Gateway.ListModels(c.Ctx)
		if err != nil {
			return "读取模型失败：" + err.Error(), true
		}
		var b strings.Builder
		b.WriteString("可用模型（发送 /模型 <id> 切换）：\n")
		for _, m := range models {
			fmt.Fprintf(&b, "- %s / %s\n", m.ProviderID, m.ID)
		}
		return b.String(), true
	}
	if c.SessionID == "" {
		return "当前没有会话", true
	}
	// The real /模型 menu encodes the choice as "provider|id" (see
	// bridge.cmdModelMenu). Do not guess a provider when the separator is
	// missing — that silently switched to a model the user never asked for.
	arg := strings.TrimSpace(strings.Join(c.Args, " "))
	sep := strings.Index(arg, "|")
	if sep <= 0 || sep == len(arg)-1 {
		return "用法：/模型 <provider>|<model>，或 /模型 查看列表", true
	}
	providerID, modelID := arg[:sep], arg[sep+1:]
	if err := c.Gateway.SwitchModel(c.Ctx, c.SessionID, modelID, providerID, ""); err != nil {
		return "切换模型失败：" + err.Error(), true
	}
	return "已切换模型：" + modelID, true
}

func cmdAgent(c *Context) (string, bool) {
	if len(c.Args) == 0 {
		agents, err := c.Gateway.ListAgents(c.Ctx)
		if err != nil {
			return "读取 agent 失败：" + err.Error(), true
		}
		var b strings.Builder
		b.WriteString("可用 agent：\n")
		for _, a := range agents {
			fmt.Fprintf(&b, "- %s %s\n", a.Name, a.Description)
		}
		return b.String(), true
	}
	if c.SessionID == "" {
		return "当前没有会话", true
	}
	if err := c.Gateway.SwitchAgent(c.Ctx, c.SessionID, c.Args[0]); err != nil {
		return "切换 agent 失败：" + err.Error(), true
	}
	return "已切换 agent：" + c.Args[0], true
}

// The commands below are shadow placeholders: the real implementations live
// in bridge.go and are dispatched before this handler. Returning ("", false)
// lets the caller fall through instead of showing a false success if one of
// them is ever reached here.
func cmdMode(c *Context) (string, bool) {
	return "", false
}

// ParseReplyMode mirrors src/handler/command-handler.ts parseReplyMode. It is
// exported so the bridge validates the exact same argument before writing the
// reply-mode store — otherwise an alias could be reported as one mode and
// persisted as another.
func ParseReplyMode(arg string) (concise bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "简洁", "简短", "concise", "simple", "short":
		return true, true
	case "标准", "详细", "standard", "normal":
		return false, true
	default:
		return false, false
	}
}

func cmdReply(c *Context) (string, bool) {
	if len(c.Args) == 0 {
		return "用法：/回复 简洁|标准", true
	}
	concise, ok := ParseReplyMode(strings.Join(c.Args, " "))
	if !ok {
		return "用法：/回复 简洁|标准（也支持 简短/concise/simple/short、标准/详细/standard/normal）", true
	}
	mode := "标准"
	if concise {
		mode = "简洁"
	}
	return "回复模式已设为：" + mode, true
}

func cmdProject(c *Context) (string, bool) {
	return "", false
}

func cmdSessions(c *Context) (string, bool) {
	sessions, err := c.Gateway.ListSessions(c.Ctx, "null")
	if err != nil {
		return "读取会话失败：" + err.Error(), true
	}
	var b strings.Builder
	b.WriteString("会话列表：\n")
	for _, s := range sessions {
		fmt.Fprintf(&b, "- %s %s\n", s.ID, s.Title)
	}
	return b.String(), true
}

func cmdConnect(c *Context) (string, bool) {
	return "", false
}

func cmdUpdate(c *Context) (string, bool) {
	return "", false
}

func cmdAutoClose(c *Context) (string, bool) {
	return "", false
}
