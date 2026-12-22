package syncer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

// linkRoot moves the box's folder aside and leaves a symlink to it.
func (b *box) linkRoot(t *testing.T) (real string) {
	t.Helper()
	real = filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	b.root = link
	return real
}

// A mount whose own folder is a symlink used to look empty: deletions never
// arrived, and every file was then deleted from the hub.
func TestMountFolderIsASymlink(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	real := b.linkRoot(t)
	a.write("d/keep", "keep")
	a.write("d/gone", "gone")
	a.sync()
	b.sync()
	b.sync() // used to push the deletion of everything
	a.sync()
	a.wantFile("d/keep", "keep")
	a.wantFile("d/gone", "gone")

	if err := os.Remove(filepath.Join(a.root, "d/gone")); err != nil {
		t.Fatal(err)
	}
	a.sync()
	b.sync()
	if _, err := os.Lstat(filepath.Join(real, "d/gone")); !os.IsNotExist(err) {
		t.Errorf("the deletion did not arrive: %v", err)
	}

	b.write("d/mine", "mine")
	if err := os.Remove(filepath.Join(real, "d/keep")); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	a.wantFile("d/mine", "mine")
	if _, err := os.Lstat(filepath.Join(a.root, "d/keep")); !os.IsNotExist(err) {
		t.Errorf("the linked box's deletion did not arrive: %v", err)
	}

	// Its target gone (an unmounted drive) is an error, not an empty mount.
	if err := os.RemoveAll(real); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manifest.Build(b.root, nil, nil); err == nil {
		t.Error("a dangling mount folder was read as an empty mount")
	}
}
