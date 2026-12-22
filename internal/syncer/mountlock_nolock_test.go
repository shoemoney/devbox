//go:build !windows

package syncer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A mount on a filesystem without locks (NFS with nolocks) syncs, and its
// processes still take turns.
func TestMountOnAFilesystemWithoutLocks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	everywhere := false
	tryLock = func(f *os.File) (bool, error) {
		if everywhere || strings.Contains(f.Name(), string(filepath.Separator)+".devbox"+string(filepath.Separator)) {
			return false, unix.ENOTSUP
		}
		return tryLockFile(f)
	}
	timeout := MountLockTimeout
	MountLockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { tryLock, MountLockTimeout = tryLockFile, timeout })

	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("f", "one")
	a.sync()
	b.sync()
	b.wantFile("f", "one")

	unlock, err := lockMount(a.root)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(a.root, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := lockMount(alias); err == nil {
		t.Error("two holders of one mount, reached by two names")
	}
	other, err := lockMount(b.root)
	if err != nil {
		t.Fatalf("another mount was blocked: %v", err)
	}
	other()
	unlock()
	if unlock, err = lockMount(a.root); err != nil {
		t.Fatalf("not released: %v", err)
	}
	unlock()

	// Without a place for the lock it refuses instead of going on unprotected.
	t.Setenv("XDG_CACHE_HOME", filepath.Join(a.root, "f"))
	t.Setenv("HOME", filepath.Join(a.root, "f"))
	if _, err := lockMount(a.root); err == nil {
		t.Error("went on without a lock")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	// Nothing can lock: syncing still works, as in 2.6.3.
	everywhere = true
	a.write("f", "two")
	a.sync()
	b.sync()
	b.wantFile("f", "two")
}
