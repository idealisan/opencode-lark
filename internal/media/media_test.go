package media

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

func TestUniqueFilename(t *testing.T) {
	a := uniqueFilename("photo.png")
	b := uniqueFilename("photo.png")
	if a == b {
		t.Fatalf("two attachments with the same name collided: %s", a)
	}
	if !strings.HasPrefix(a, "photo_") || filepath.Ext(a) != ".png" {
		t.Fatalf("unexpected filename: %s", a)
	}
}

func TestUniqueFilenameNoExtension(t *testing.T) {
	name := uniqueFilename("README")
	if !strings.HasPrefix(name, "README_") || filepath.Ext(name) != "" {
		t.Fatalf("unexpected filename: %s", name)
	}
}

func TestUniqueFilenameSanitizesAndCaps(t *testing.T) {
	got := uniqueFilename(strings.Repeat("a", 300) + "\x00/evil\\name.png")
	if len(got) > maxFilenameBytes {
		t.Fatalf("filename too long (%d bytes): %s", len(got), got)
	}
	if strings.ContainsAny(got, "/\\\x00") {
		t.Fatalf("filename still contains a path separator or control char: %q", got)
	}
	if filepath.Ext(got) != ".png" {
		t.Fatalf("extension not preserved: %s", got)
	}
}

func TestSniffImageExt(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, "jpg"},
		{"png", []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00}, "png"},
		{"gif", []byte("GIF89a0123456789"), "gif"},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), "webp"},
		{"unknown", []byte("not an image"), "bin"},
	}
	for _, tc := range cases {
		if got := sniffImageExt(tc.data); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestResolveMentionsPreservesFormatting(t *testing.T) {
	mentions := []types.FeishuMention{
		{Key: "@_user_1", Name: "Alice"},
		{Key: "@_bot_1", Name: "Bot", ID: types.FeishuMentionID{OpenID: "bot"}},
	}
	in := "  @_user_1\n\tcode  line\n| a | b |\n@_bot_1 hello"
	want := "  @Alice\n\tcode  line\n| a | b |\n hello"
	if got := ResolveMentions(in, mentions, "bot"); got != want {
		t.Fatalf("formatting changed:\n got %q\nwant %q", got, want)
	}
}
