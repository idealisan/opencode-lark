package feishu

import (
	"regexp"
	"strings"
)

var (
	headingRE = regexp.MustCompile(`(?m)^(#{1,6})\s+(.*)$`)
	quoteRE   = regexp.MustCompile(`(?m)^>\s?(.*)$`)
	hrRE      = regexp.MustCompile(`(?m)^\s*(---+|\*\*\*+|___+)\s*$`)
	imgRE     = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]+)\)`)
	taskRE    = regexp.MustCompile(`(?m)^(\s*)- \[([ xX])\]\s+`)
)

// ToFeishuMarkdown adapts Markdown to the subset supported by Feishu cards.
func ToFeishuMarkdown(text string) string {
	if strings.TrimSpace(text) == "" {
		return " "
	}
	// Protect fenced code blocks.
	var codes []string
	text = regexp.MustCompile("(?s)```(.*?)```").ReplaceAllStringFunc(text, func(m string) string {
		codes = append(codes, m)
		return "\x00CODE" + string(rune('a'+len(codes)-1)) + "\x00"
	})

	// GFM tables -> nested lists.
	text = convertTables(text)

	// Headings -> bold.
	text = headingRE.ReplaceAllString(text, "**$2**")
	// Task lists.
	text = taskRE.ReplaceAllStringFunc(text, func(m string) string {
		groups := taskRE.FindStringSubmatch(m)
		mark := "☐"
		if strings.EqualFold(groups[2], "x") {
			mark = "☑"
		}
		return groups[1] + "- " + mark + " "
	})
	// Quotes.
	text = quoteRE.ReplaceAllString(text, "▎ $1")
	// Horizontal rules.
	text = hrRE.ReplaceAllString(text, "---")
	// Images: remote URLs become links, others become alt（url）.
	text = imgRE.ReplaceAllStringFunc(text, func(m string) string {
		g := imgRE.FindStringSubmatch(m)
		alt, u := g[1], g[2]
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			return "[" + alt + "](" + u + ")"
		}
		return alt + "（" + u + "）"
	})
	// Normalize nested list indentation: 2 spaces -> 4.
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		n := len(line) - len(trimmed)
		if n > 0 && n%2 == 0 {
			lines[i] = strings.Repeat(" ", n*2) + trimmed
		}
	}
	text = strings.Join(lines, "\n")

	// Restore code blocks.
	for i, code := range codes {
		marker := "\x00CODE" + string(rune('a'+i)) + "\x00"
		text = strings.ReplaceAll(text, marker, code)
	}
	return text
}

// convertTables turns simple GFM tables into nested bullet lists.
func convertTables(text string) string {
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "|") && strings.HasSuffix(line, "|") && strings.Contains(line, "|") && i+1 < len(lines) {
			sep := strings.TrimSpace(lines[i+1])
			if isSeparatorRow(sep) {
				header := splitRow(line)
				out = append(out, "- **"+header[0]+"**")
				for _, h := range header[1:] {
					out = append(out, "    - "+h+"：")
				}
				i += 2
				for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
					row := splitRow(strings.TrimSpace(lines[i]))
					if len(row) == 0 || isSeparatorRow(strings.TrimSpace(lines[i])) {
						i++
						continue
					}
					out = append(out, "    - **"+row[0]+"**")
					for j := 1; j < len(row) && j < len(header); j++ {
						out = append(out, "        - "+header[j]+"："+row[j])
					}
					i++
				}
				continue
			}
		}
		out = append(out, lines[i])
		i++
	}
	return strings.Join(out, "\n")
}

func splitRow(line string) []string {
	line = strings.Trim(line, "|")
	parts := strings.Split(line, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isSeparatorRow(line string) bool {
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
		return false
	}
	for _, c := range strings.ReplaceAll(line, "|", "") {
		if c != '-' && c != ':' && c != ' ' {
			return false
		}
	}
	return strings.Contains(line, "-")
}
