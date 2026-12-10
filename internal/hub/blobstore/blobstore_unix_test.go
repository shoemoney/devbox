//go:build unix

package blobstore

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestNewDirsArePrivate(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	root := filepath.Join(t.TempDir(), "blobs")
	d, err := NewDisk(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Put("abcd1234", []byte("x")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{root, d.shardDir("abcd1234")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %o is readable by group/other", p, fi.Mode().Perm())
		}
	}
}
