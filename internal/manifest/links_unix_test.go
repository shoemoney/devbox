//go:build unix

package manifest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/ignore"
)

func TestListLinksNeverReadsASpecialFile(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"+LinkSuffix), 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		ig, _ := ignore.Load(root, nil)
		_, err := ListLinks(root, ig, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ListLinks hung on a FIFO")
	}
}

func TestListLinksReportsUnreadableIgnoreRules(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "d"), 0o755)
	os.WriteFile(filepath.Join(root, "d", "f"), []byte("f"), 0o644)
	os.WriteFile(filepath.Join(root, "d", ".devignore"), []byte("*\n"), 0)
	os.Symlink("f", filepath.Join(root, "d", "l"))
	ig, _ := ignore.Load(root, nil)
	if _, err := ListLinks(root, ig, nil); err == nil {
		t.Fatal("unreadable rules were silently ignored")
	}
}

// A stub-shaped file that can never become a link keeps its mode.
func TestUnsafeStubFileKeepsItsMode(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a"+LinkSuffix), EncodeLink("/etc/x"), 0o755)
	m, _, err := Build(root, nil, nil)
	if err != nil || len(m.Entries) != 1 || m.Entries[0].Stub {
		t.Fatalf("%+v %v", m.Entries, err)
	}
}
