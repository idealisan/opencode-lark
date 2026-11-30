// Package media handles Feishu file/image attachments.
package media

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
	// Collapse spaces left by stripped mentions.
	text = strings.Join(strings.Fields(text), " ")
	return text
}

// Prepare converts a Feishu message into prompt text and file:// attachments.
func Prepare(ctx context.Context, cfg *config.Config, client *feishu.Client,
	messageID string, msg types.FeishuMessage) (string, []map[string]string, error) {
	var obj struct {
		Text string `json:"text"`
	}
	if err := jsonUnmarshal([]byte(msg.Content), &obj); err == nil && obj.Text != "" {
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
			filename = key + ".bin"
		}
		filename = filepath.Base(filename)
		path := filepath.Join(dir, filename)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return "", nil, err
		}
		abs, _ := filepath.Abs(path)
		uri := "file://" + abs
		files := []map[string]string{{"uri": uri, "name": filename}}
		if typ == "image" {
			return "", files, nil
		}
		return "", files, nil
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
						filename = elem.ImageKey + ".png"
					}
					filename = filepath.Base(filename)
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

// SendOutbound uploads agent-produced files and posts them as Feishu messages.
func SendOutbound(ctx context.Context, cfg *config.Config, client *feishu.Client, chatID string, paths []string) error {
	dir, err := filepath.Abs(AttachmentsDir(cfg))
	if err != nil {
		return err
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil || !strings.HasPrefix(abs, dir) {
			continue // path traversal guard
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		ext := strings.ToLower(filepath.Ext(abs))
		name := filepath.Base(abs)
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
