package feishu

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	fenceRE      = regexp.MustCompile("^\\s*(```|~~~)")
	headingRE    = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	taskRE       = regexp.MustCompile(`^(\s*)[-*+]\s+\[([ xX])\]\s+`)
	quoteRE      = regexp.MustCompile(`^>\s?(.*)$`)
	ruleRE       = regexp.MustCompile(`^\s*(?:-\s*){3,}$|^\s*(?:\*\s*){3,}$|^\s*(?:_\s*){3,}$`)
	tableDelimRE = regexp.MustCompile(`^\s*\|?\s*:?-{1,}:?\s*(\|\s*:?-{1,}:?\s*)*\|?\s*$`)
	imageRE      = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]*)\)`)
	listItemRE   = regexp.MustCompile(`^(\s+)([-*+]\s+.*)$`)
)

// ToFeishuMarkdown adapts Markdown to the subset supported by Feishu cards.
// It mirrors src/feishu/markdown.ts: a line-based state machine keeps fenced
// code blocks untouched and rewrites the constructs Feishu cannot render.
func ToFeishuMarkdown(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inFence := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]

		if fenceRE.MatchString(line) {
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}

		// GFM table -> nested list.
		if isTableHeader(lines, i) {
			header := splitRow(line)
			rows := make([][]string, 0)
			j := i + 2
			for j < len(lines) && strings.Contains(lines[j], "|") && strings.TrimSpace(lines[j]) != "" {
				rows = append(rows, splitRow(lines[j]))
				j++
			}
			out = append(out, convertTable(header, rows)...)
			i = j - 1
			continue
		}

		// Headings -> bold.
		if m := headingRE.FindStringSubmatch(line); m != nil {
			out = append(out, "**"+strings.TrimSpace(m[2])+"**")
			continue
		}

		// Task lists -> checkbox glyphs.
		if m := taskRE.FindStringSubmatch(line); m != nil {
			box := "☐"
			if strings.EqualFold(m[2], "x") {
				box = "☑"
			}
			out = append(out, m[1]+"- "+box+" "+line[len(m[0]):])
			continue
		}

		// Quotes.
		if m := quoteRE.FindStringSubmatch(line); m != nil {
			if m[1] != "" {
				out = append(out, "▎ "+m[1])
			} else {
				out = append(out, "▎")
			}
			continue
		}

		// Horizontal rules (including "- - -", "* * *", "_ _ _").
		if ruleRE.MatchString(line) {
			out = append(out, "---")
			continue
		}

		// Normalise nested-list indentation: Feishu needs 4 spaces per level.
		if m := listItemRE.FindStringSubmatch(line); m != nil {
			level := len(m[1]) / 2
			if level < 1 {
				level = 1
			}
			out = append(out, strings.Repeat("    ", level)+m[2])
			continue
		}

		out = append(out, line)
	}

	return neutralizeImagesOutsideFences(strings.Join(out, "\n"))
}

// neutralizeImagesOutsideFences renders images as links or plain text, leaving
// anything inside a fenced code block alone. Feishu validates every image
// target as an image_key; agent text never carries one.
func neutralizeImagesOutsideFences(text string) string {
	lines := strings.Split(text, "\n")
	inFence := false
	for i, line := range lines {
		if fenceRE.MatchString(line) {
			inFence = !inFence
			continue
		}
		if !inFence {
			lines[i] = neutralizeImages(line)
		}
	}
	return strings.Join(lines, "\n")
}

func neutralizeImages(line string) string {
	return imageRE.ReplaceAllStringFunc(line, func(m string) string {
		g := imageRE.FindStringSubmatch(m)
		label := strings.TrimSpace(g[1])
		if label == "" {
			label = "图片"
		}
		target := ""
		if fields := strings.Fields(g[2]); len(fields) > 0 {
			target = fields[0]
		}
		if target == "" {
			return label
		}
		if strings.HasPrefix(strings.ToLower(target), "http://") || strings.HasPrefix(strings.ToLower(target), "https://") {
			return "[" + label + "](" + target + ")"
		}
		return label + "（" + target + "）"
	})
}

func splitRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isTableHeader(lines []string, i int) bool {
	if i+1 >= len(lines) || !strings.Contains(lines[i], "|") {
		return false
	}
	delim := lines[i+1]
	if !strings.Contains(delim, "-") || !tableDelimRE.MatchString(delim) {
		return false
	}
	return len(splitRow(delim)) >= 1 && len(splitRow(lines[i])) >= 1
}

// convertTable turns each data row into a bold first-column label followed by
// 4-space-indented "key：value" items. The header row itself is not emitted.
func convertTable(header []string, rows [][]string) []string {
	out := make([]string, 0, len(rows)*2)
	for _, row := range rows {
		cells := append([]string(nil), row...)
		first := ""
		if len(cells) > 0 {
			first = cells[0]
			cells = cells[1:]
		}
		label := first
		if label == "" && len(header) > 0 {
			label = header[0]
		}
		if label != "" {
			out = append(out, "- **"+label+"**")
		} else {
			out = append(out, "-")
		}
		for idx, value := range cells {
			if value == "" {
				continue
			}
			key := ""
			if idx+1 < len(header) {
				key = header[idx+1]
			}
			if key == "" {
				key = fmt.Sprintf("列%d", idx+2)
			}
			out = append(out, "    - "+key+"："+value)
		}
	}
	return out
}
