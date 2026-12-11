package manifest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestHashCacheUnchangedDoesNotOpenFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	// ctime cannot be backdated: advance only the cache's scan boundary after a
	// real first read, so this test need not sleep through the racy clock tick.
	first, _, err := Build(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	caches.Lock()
	cache := caches.roots[root]
	caches.Unlock()
	cache.mu.Lock()
	v := cache.files["file"]
	v.scanned = time.Now().Add(3 * time.Second)
	cache.files["file"] = v
	cache.mu.Unlock()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	second, _, err := Build(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID() != second.ID() {
		t.Fatal("unchanged manifest differs")
	}
	var buf [4096]byte
	if n, err := syscall.Read(fd, buf[:]); n > 0 || err != syscall.EAGAIN {
		t.Fatalf("unchanged file was opened: n=%d err=%v", n, err)
	}
}

func TestHashCacheSameSizeRestoredMtime(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	before, _, err := Build(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	caches.Lock()
	cache := caches.roots[root]
	caches.Unlock()
	cache.mu.Lock()
	cached := cache.files["file"]
	cached.scanned = time.Now().Add(3 * time.Second)
	cache.files["file"] = cached
	cache.mu.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Rewrite until ctime actually advances: a coarse stat clock can leave the
	// edit in the same tick, which would test nothing.
	oldCtime := info.Sys().(*syscall.Stat_t).Ctim
	for deadline := time.Now().Add(5 * time.Second); ; {
		if err := os.WriteFile(path, []byte("modified"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		cur, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Sys().(*syscall.Stat_t).Ctim != oldCtime {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ctime never advanced")
		}
		time.Sleep(5 * time.Millisecond)
	}
	after, _, err := Build(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if before.ID() == after.ID() {
		t.Fatal("same-size edit with restored mtime was missed")
	}
}

func TestHashCacheRacyTimestamp(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Build(root, nil, nil); err != nil {
		t.Fatal(err)
	}
	caches.Lock()
	cache := caches.roots[root]
	caches.Unlock()
	cache.mu.Lock()
	v := cache.files["file"]
	cache.mu.Unlock()
	if stableIdentity(v.info, v.info, v.info.ModTime()) {
		t.Fatal("racy timestamp trusted")
	}
}
