package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatcherDoesNotFollowLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "before")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	w, err := New(root, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	signalled := func() bool {
		select {
		case <-w.Events():
			return true
		case <-time.After(400 * time.Millisecond):
			return false
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "after")); err != nil {
		t.Fatal(err)
	}
	if !signalled() {
		t.Fatal("a new link must signal")
	}
	if err := os.WriteFile(filepath.Join(outside, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if signalled() {
		t.Fatal("the watcher followed a link out of the tree")
	}
}
