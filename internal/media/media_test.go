package media

import (
	"path/filepath"
	"strings"
	"testing"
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
