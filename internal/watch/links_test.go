package watch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWatcherTreatsALinkAsAFileAndNeverSubscribesThroughIt(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "before")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// A directory-only rule does not match a link, so the link must signal.
	if err := os.WriteFile(filepath.Join(root, ".devignore"), []byte("after/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := New(root, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := os.Symlink(outside, filepath.Join(root, "after")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Events():
	case <-time.After(2 * time.Second):
		t.Fatal("a new link to a directory must signal: it is a file to devbox")
	}
	if got := w.fsw.WatchList(); !slices.Equal(got, []string{root}) {
		t.Fatalf("watching %v, want only %s: a link was followed", got, root)
	}
}
