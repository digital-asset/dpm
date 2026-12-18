package cacheindex

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetain_RejectsSymlinkedIndex(t *testing.T) {
	dir := t.TempDir()
	external := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(external, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "index.json")
	if err := os.Symlink(external, link); err != nil {
		t.Skip("symlinks unsupported")
	}
	c := &CacheIndex{AbsolutePath: link}
	if err := c.Retain(func(string, CacheIndexComponent) bool { return false }); err == nil {
		t.Fatal("expected error for symlinked index")
	}
	if b, _ := os.ReadFile(external); string(b) != "precious" {
		t.Fatalf("external file modified: %q", b)
	}
}
