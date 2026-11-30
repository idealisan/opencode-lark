package feishu

import (
	"fmt"
	"strings"
	"testing"
)

func TestToFeishuMarkdownFences(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "tilde fence keeps headings and images verbatim",
			input: "~~~bash\n# heading\n![alt](pic.png)\n~~~",
			want:  "~~~bash\n# heading\n![alt](pic.png)\n~~~",
		},
		{
			name:  "backtick fence keeps tables and rules verbatim",
			input: "```md\n| a | b |\n| --- | --- |\n- - -\n```",
			want:  "```md\n| a | b |\n| --- | --- |\n- - -\n```",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToFeishuMarkdown(tt.input); got != tt.want {
				t.Errorf("ToFeishuMarkdown() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestToFeishuMarkdownManyFences(t *testing.T) {
	// The old placeholder scheme overflowed after 26 code blocks.
	blocks := make([]string, 30)
	for i := range blocks {
		blocks[i] = fmt.Sprintf("~~~go\n![keep](k%d.png)\n~~~", i)
	}
	input := strings.Join(blocks, "\n")
	if got := ToFeishuMarkdown(input); got != input {
		t.Errorf("fenced blocks were rewritten:\ngot  %q\nwant %q", got, input)
	}
}

func TestToFeishuMarkdownTable(t *testing.T) {
	input := "| 名称 | 值 |\n| --- | --- |\n| 模型 | opus |\n| 空值 |  |"
	want := "- **模型**\n    - 值：opus\n- **空值**"
	if got := ToFeishuMarkdown(input); got != want {
		t.Errorf("ToFeishuMarkdown() = %q, want %q", got, want)
	}
}

func TestToFeishuMarkdownRules(t *testing.T) {
	input := "- - -\n* * *\n_ _ _\n---\n***\n___"
	want := "---\n---\n---\n---\n---\n---"
	if got := ToFeishuMarkdown(input); got != want {
		t.Errorf("ToFeishuMarkdown() = %q, want %q", got, want)
	}
}

func TestToFeishuMarkdownTasks(t *testing.T) {
	input := "- [x] 完成\n* [ ] 待办\n+ [X] 大写\n- [ ]   多空格"
	want := "- ☑ 完成\n- ☐ 待办\n- ☑ 大写\n- ☐ 多空格"
	if got := ToFeishuMarkdown(input); got != want {
		t.Errorf("ToFeishuMarkdown() = %q, want %q", got, want)
	}
}

func TestToFeishuMarkdownEmpty(t *testing.T) {
	if got := ToFeishuMarkdown(""); got != "" {
		t.Errorf("ToFeishuMarkdown(\"\") = %q, want empty string", got)
	}
}

func TestToFeishuMarkdownImages(t *testing.T) {
	input := "![](https://x/y.png)\n![hello](pic.png)\n![alt]()\n![  ](  )\n![title](https://a.png \"caption\")"
	want := "[图片](https://x/y.png)\nhello（pic.png）\nalt\n图片\n[title](https://a.png)"
	if got := ToFeishuMarkdown(input); got != want {
		t.Errorf("ToFeishuMarkdown() = %q, want %q", got, want)
	}
}
