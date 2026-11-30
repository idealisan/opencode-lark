// Package media handles Feishu file/image attachments.
package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/types"
)

const maxAttachmentBytes = 50 * 1024 * 1024

// AttachmentsDir returns the canonical attachment directory.
func AttachmentsDir(cfg *config.Config) string {
	return filepath.Join(cfg.DataDir, "attachments")
}

// ResolveMentions mirrors JS resolveMentionPlaceholders: replace @_user_N
// placeholders with the mentioned user's name, and strip the bot's own mention.
// Only placeholders are replaced — whitespace (newlines, indentation, table
// columns) is left untouched so agent-visible formatting survives.
func ResolveMentions(text string, mentions []types.FeishuMention, botID string) string {
	for _, m := range mentions {
		if m.Key == "" {
			continue
		}
		replacement := "@" + m.Name
		if m.ID.OpenID == botID {
			replacement = "" // strip the bot's own @ so the model doesn't see it
		}
		text = strings.ReplaceAll(text, m.Key, replacement)
	}
	return text
}

// Prepare converts a Feishu message into prompt text and file:// attachments.
func Prepare(ctx context.Context, cfg *config.Config, client *feishu.Client,
	messageID string, msg types.FeishuMessage) (string, []map[string]string, error) {
	var obj struct {
		Text string `json:"text"`
	}
	if err := jsonUnmarshal([]byte(msg.Content), &obj); err == nil && obj.Text != "" &&
		msg.MessageType != "image" && msg.MessageType != "file" {
		return obj.Text, nil, nil
	}
	switch msg.MessageType {
	case "image", "file":
		var meta struct {
			ImageKey string `json:"image_key"`
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		if err := jsonUnmarshal([]byte(msg.Content), &meta); err != nil {
			return "", nil, err
		}
		key, typ := meta.FileKey, "file"
		if meta.ImageKey != "" {
			key, typ = meta.ImageKey, "image"
		}
		if key == "" {
			return "", nil, fmt.Errorf("no attachment key")
		}
		data, filename, err := client.DownloadResource(ctx, messageID, key, typ)
		if err != nil {
			return "", nil, err
		}
		if len(data) > maxAttachmentBytes {
			return "", nil, fmt.Errorf("attachment too large: %d bytes", len(data))
		}
		dir := AttachmentsDir(cfg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", nil, err
		}
		if filename == "" {
			ext := "bin"
			if typ == "image" {
				ext = sniffImageExt(data)
			}
			filename = key + "." + ext
		}
		displayName := filepath.Base(filename)
		filename = uniqueFilename(displayName)
		path := filepath.Join(dir, filename)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return "", nil, err
		}
		abs, _ := filepath.Abs(path)
		uri := "file://" + abs
		files := []map[string]string{{"uri": uri, "name": filename}}
		label := "文件"
		if typ == "image" {
			label = "图片"
		}
		desc := fmt.Sprintf("[用户发送了%s: %s]", label, displayName)
		if obj.Text != "" {
			return obj.Text + "\n" + desc, files, nil
		}
		return desc, files, nil
	case "post":
		text, files, err := parsePost(ctx, cfg, client, messageID, msg.Content)
		return text, files, err
	}
	return msg.Content, nil, nil
}

// parsePost extracts readable text and embedded images from a Feishu post.
func parsePost(ctx context.Context, cfg *config.Config, client *feishu.Client, messageID, content string) (string, []map[string]string, error) {
	var post map[string]struct {
		Title   string `json:"title"`
		Content [][]struct {
			Tag      string `json:"tag"`
			Text     string `json:"text"`
			Href     string `json:"href"`
			ImageKey string `json:"image_key"`
		} `json:"content"`
	}
	if err := jsonUnmarshal([]byte(content), &post); err != nil {
		return content, nil, nil
	}
	var lines []string
	var files []map[string]string
	for _, locale := range []string{"zh_cn", "en_us"} {
		body, ok := post[locale]
		if !ok {
			continue
		}
		if body.Title != "" {
			lines = append(lines, "**"+body.Title+"**")
		}
		for _, para := range body.Content {
			var line strings.Builder
			for _, elem := range para {
				switch elem.Tag {
				case "text":
					line.WriteString(elem.Text)
				case "a":
					if elem.Href != "" {
						line.WriteString("[" + elem.Text + "](" + elem.Href + ")")
					} else {
						line.WriteString(elem.Text)
					}
				case "img":
					if elem.ImageKey == "" {
						continue
					}
					data, filename, err := client.DownloadResource(ctx, messageID, elem.ImageKey, "image")
					if err != nil || len(data) > maxAttachmentBytes {
						continue
					}
					dir := AttachmentsDir(cfg)
					_ = os.MkdirAll(dir, 0o755)
					if filename == "" {
						filename = elem.ImageKey + "." + sniffImageExt(data)
					}
					filename = uniqueFilename(filepath.Base(filename))
					path := filepath.Join(dir, filename)
					if err := os.WriteFile(path, data, 0o644); err == nil {
						abs, _ := filepath.Abs(path)
						files = append(files, map[string]string{"uri": "file://" + abs, "name": filename})
						line.WriteString("[图片]")
					}
				}
			}
			if line.Len() > 0 {
				lines = append(lines, line.String())
			}
		}
		break
	}
	if len(lines) == 0 && len(files) == 0 {
		return content, nil, nil
	}
	return strings.Join(lines, "\n"), files, nil
}

func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

const maxFilenameBytes = 150

// uniqueFilename keeps the original extension/name but prefixes a timestamp
// and random suffix so two attachments with the same name don't overwrite
// each other on disk. The name comes from Feishu, so it is sanitized (no
// control characters or path separators) and capped in length before writing.
func uniqueFilename(name string) string {
	name = cleanFilenamePart(name)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	ext = truncateToBytes(ext, 32)

	var suffix string
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is extremely rare; UnixNano still avoids collisions.
		suffix = fmt.Sprintf("_%d", time.Now().UnixNano())
	} else {
		suffix = fmt.Sprintf("_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
	}
	stem = truncateToBytes(stem, maxFilenameBytes-len(ext)-len(suffix))
	if stem == "" {
		stem = "attachment"
	}
	return stem + suffix + ext
}

func cleanFilenamePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '/' || r == '\\':
			b.WriteByte('_')
		case unicode.IsControl(r):
			// Drop control characters — they make files unreadable/unwritable.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// truncateToBytes cuts s to at most limit bytes without splitting a rune.
func truncateToBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// ExtractPaths finds local file paths mentioned in agent output.
func ExtractPaths(text string) []string {
	re := regexp.MustCompile(`(?:file://)?(/[^\s"'` + "`" + `]+\.(?:png|jpe?g|gif|webp|pdf|zip|mp4|txt|md|json))`)
	matches := re.FindAllString(text, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, strings.TrimPrefix(m, "file://"))
	}
	return out
}

const maxOutboundBytes = 20 * 1024 * 1024

// SendOutbound uploads agent-produced files and posts them as Feishu messages.
func SendOutbound(ctx context.Context, cfg *config.Config, client *feishu.Client, chatID string, paths []string) error {
	dir, err := filepath.Abs(AttachmentsDir(cfg))
	if err != nil {
		return err
	}
	// Resolve symlinks once: comparing raw paths lets /attachments-evil/...
	// through, and a symlink inside the dir could point anywhere on disk.
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil // no attachment directory means nothing valid to send
	}
	prefix := resolvedDir + string(os.PathSeparator)
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil || (resolved != resolvedDir && !strings.HasPrefix(resolved, prefix)) {
			continue // path traversal / symlink escape guard
		}
		st, err := os.Stat(resolved)
		if err != nil || !st.Mode().IsRegular() || st.Size() > maxOutboundBytes {
			continue
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			continue
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		name := filepath.Base(resolved)
		if isImage(ext) {
			key, err := client.UploadImage(ctx, name, data, "message")
			if err != nil {
				continue
			}
			content, _ := json.Marshal(map[string]any{"image_key": key})
			_, _ = client.SendMessage(ctx, chatID, "image", string(content))
		} else {
			key, err := client.UploadFile(ctx, name, data, "stream")
			if err != nil {
				continue
			}
			content, _ := json.Marshal(map[string]any{"file_key": key, "file_name": name})
			_, _ = client.SendMessage(ctx, chatID, "file", string(content))
		}
	}
	return nil
}

func isImage(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

// sniffImageExt detects common image formats from magic bytes. Feishu does not
// always send a Content-Disposition filename, and opencode decides how to show
// an attachment from its extension, so a .bin would hide the image from the
// model even though the bytes are valid.
func sniffImageExt(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "jpg"
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) {
		return "png"
	}
	if len(data) >= 3 && data[0] == 'G' && data[1] == 'I' && data[2] == 'F' {
		return "gif"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "webp"
	}
	return "bin"
}
