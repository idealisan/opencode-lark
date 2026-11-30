package feishu

import (
	"fmt"
	"strings"

	"github.com/idealisan/opencode-lark-go/internal/opencode"
)

func formText(content string) map[string]any { return text(content) }

func optionsOf(opts []opencode.FormOption) []map[string]any {
	out := make([]map[string]any, 0, len(opts))
	for _, o := range opts {
		out = append(out, map[string]any{"text": formText(o.Label), "value": o.Value})
	}
	return out
}

func controlFor(f opencode.FormField) map[string]any {
	opts := f.Options
	switch {
	case f.Type == "multiselect" && len(opts) > 0:
		return map[string]any{
			"tag": "multi_select_static", "name": f.Key,
			"placeholder": formText("可多选，提交前可反复调整"),
			"options":     optionsOf(opts),
		}
	case len(opts) > 0:
		return map[string]any{
			"tag": "select_static", "name": f.Key,
			"placeholder": formText("选择一项"),
			"options":     optionsOf(opts),
		}
	case f.Type == "boolean":
		return map[string]any{
			"tag": "select_static", "name": f.Key,
			"placeholder": formText("选择"),
			"options": []map[string]any{
				{"text": formText("是"), "value": "true"},
				{"text": formText("否"), "value": "false"},
			},
		}
	default:
		ph := "输入答案"
		if f.Type == "number" || f.Type == "integer" {
			ph = "输入数字"
		}
		return map[string]any{"tag": "input", "name": f.Key, "placeholder": formText(ph)}
	}
}

func questionMarkdown(f opencode.FormField) map[string]any {
	heading := strings.TrimSpace(f.Title)
	desc := strings.TrimSpace(f.Description)
	if heading == "" && desc == "" {
		return nil
	}
	var lines []string
	if heading != "" {
		lines = append(lines, "**"+heading+"**")
	}
	if desc != "" {
		lines = append(lines, desc)
	}
	var explained []string
	for _, o := range f.Options {
		if d := strings.TrimSpace(o.Description); d != "" {
			explained = append(explained, fmt.Sprintf("- **%s** — %s", o.Label, d))
		}
	}
	if len(explained) > 0 {
		lines = append(lines, "")
		lines = append(lines, explained...)
	}
	return markdown(strings.Join(lines, "\n"))
}

// BuildFormCard mirrors form-card.ts buildFormCard.
func BuildFormCard(form *opencode.FormInfo) string {
	title := strings.TrimSpace(form.Title)
	hTitle := "❓ 需要你选择"
	if title != "" && title != "Questions" {
		hTitle = "❓ " + title
	}

	var elements []map[string]any
	// Single-choice question: one row of buttons answers in one click.
	if len(form.Fields) == 1 {
		only := form.Fields[0]
		if only.Type == "string" && len(only.Options) > 0 {
			if md := questionMarkdown(only); md != nil {
				elements = append(elements, md)
			}
			btns := make([]map[string]any, 0, len(only.Options))
			for i, o := range only.Options {
				typ := "default"
				if i == 0 {
					typ = "primary"
				}
				btns = append(btns, button(o.Label, typ, map[string]any{
					"action": "form_submit", "sessionId": form.SessionID, "formId": form.ID,
					"field": only.Key, "choice": o.Value,
				}))
			}
			elements = append(elements, actions(btns...))
			if only.Custom {
				elements = append(elements, map[string]any{
					"tag": "form", "name": "form_" + form.ID,
					"elements": []map[string]any{
						{"tag": "input", "name": only.Key + "__other", "placeholder": formText("其他答案（填写后点「提交其他答案」）")},
						{"tag": "button", "name": "submit", "text": formText("提交其他答案"), "type": "default",
							"action_type": "form_submit",
							"value":       map[string]any{"action": "form_submit", "sessionId": form.SessionID, "formId": form.ID}},
					},
				})
			}
			return cardJSON(map[string]any{
				"config":   map[string]any{"wide_screen_mode": true},
				"header":   header(hTitle, "orange"),
				"elements": elements,
			})
		}
	}

	// Multiple questions / multi-select: one form with all controls.
	controls := make([]map[string]any, 0, len(form.Fields)*2+1)
	for _, f := range form.Fields {
		if md := questionMarkdown(f); md != nil {
			elements = append(elements, md)
		}
		controls = append(controls, controlFor(f))
		if f.Custom {
			ph := "其他答案（可选）"
			if f.Type == "multiselect" {
				ph = "其他答案（多个用逗号分隔，可选）"
			}
			controls = append(controls, map[string]any{
				"tag": "input", "name": f.Key + "__other", "placeholder": formText(ph),
			})
		}
	}
	controls = append(controls, map[string]any{
		"tag": "button", "name": "submit", "text": formText("提交"), "type": "primary",
		"action_type": "form_submit",
		"value":       map[string]any{"action": "form_submit", "sessionId": form.SessionID, "formId": form.ID},
	})
	elements = append(elements, map[string]any{
		"tag": "form", "name": "form_" + form.ID, "elements": controls,
	})
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header(hTitle, "orange"),
		"elements": elements,
	})
}

// BuildAnsweredFormCard mirrors buildAnsweredFormCard.
func BuildAnsweredFormCard() string {
	return cardJSON(map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"header":   header("✅ 已回答", "green"),
		"elements": []map[string]any{markdown("问题已在飞书回答，opencode 继续执行。")},
	})
}

// FormAnswer mirrors formAnswer.ts: turn submitted form values into the
// answer map the server expects.
func FormAnswer(form *opencode.FormInfo, values map[string]any) map[string]any {
	answer := map[string]any{}
	for _, f := range form.Fields {
		raw := values[f.Key]
		other, _ := values[f.Key+"__other"].(string)
		custom := strings.TrimSpace(other)
		if f.Type == "multiselect" {
			var picked []string
			if arr, ok := raw.([]any); ok {
				for _, v := range arr {
					if s, ok := v.(string); ok && s != "" {
						picked = append(picked, s)
					}
				}
			}
			if custom != "" {
				for _, s := range strings.Split(strings.ReplaceAll(custom, "，", ","), ",") {
					if t := strings.TrimSpace(s); t != "" {
						picked = append(picked, t)
					}
				}
			}
			if len(picked) > 0 {
				answer[f.Key] = picked
			}
			continue
		}
		if custom != "" {
			answer[f.Key] = custom
			continue
		}
		if b, ok := raw.(bool); ok {
			answer[f.Key] = fmt.Sprint(b)
			continue
		}
		if raw == nil {
			continue
		}
		if arr, ok := raw.([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok && s != "" {
					answer[f.Key] = s
					break
				}
			}
			continue
		}
		s := fmt.Sprint(raw)
		if s != "" {
			answer[f.Key] = s
		}
	}
	return answer
}
