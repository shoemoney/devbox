package syncer

import (
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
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

// The mount symlink is pointed at another folder during a sync, at each request
// in turn. The other folder is not touched, and nothing is lost on the hub.
func TestMountSymlinkRetargetedDuringSync(t *testing.T) {
	for n := int32(1); ; n++ {
		h := newLinkHub(t)
		a, b := h.box("a"), h.box("b")
		b.linkRoot(t)
		a.write("d/gone", "gone")
		a.write("d/keep", "keep")
		a.sync()
		b.sync()
		a.write("d/added", "added")
		if err := os.Remove(filepath.Join(a.root, "d/gone")); err != nil {
			t.Fatal(err)
		}
		a.sync()

		other := t.TempDir()
		writeFile(t, other, "d/gone", "precious")
		var seen atomic.Int32
		h.fail = func(*http.Request) bool {
			if seen.Add(1) == n {
				os.Remove(b.root)
				if err := os.Symlink(other, b.root); err != nil {
					t.Error(err)
				}
			}
			return false
		}
		b.sync()
		h.fail = nil
		if got, err := os.ReadFile(filepath.Join(other, "d/gone")); string(got) != "precious" {
			t.Errorf("request %d: the other folder's file was changed: %q %v", n, got, err)
		}
		if _, err := os.Lstat(filepath.Join(other, "d/added")); err == nil {
			t.Errorf("request %d: the pull wrote into the other folder", n)
		}
		a.sync()
		a.wantFile("d/keep", "keep")
		a.wantFile("d/added", "added")
		if seen.Load() < n { // past the last request
			if n < 4 {
				t.Fatalf("only %d requests seen", seen.Load())
			}
			return
		}
	}
}
