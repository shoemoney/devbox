package syncer

import (
	"os"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

// pair asserts the link at rel and the stub file beside it, as a mount prepared
// for downgrade must keep them.
func pair(t *testing.T, root, rel, target string) {
	t.Helper()
	got, err := os.Readlink(diskPath(root, rel))
	if err != nil || got != target {
		t.Errorf("link %s = %q, %v; want %q", rel, got, err, target)
	}
	stub, err := os.ReadFile(diskPath(root, rel+manifest.LinkSuffix))
	if want := "devbox-symlink v1\n" + target + "\n"; string(stub) != want {
		t.Errorf("stub %s = %q, %v; want %q", rel, stub, err, want)
	}
}

func prepare(t *testing.T, b *box) {
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := PrepareDowngrade(b.c, b.root, "s", "", ig, newGuard(t)); err != nil || len(d.Failed) != 0 {
		t.Fatalf("prepare: %+v, %v", d, err)
	}
}

// A restore on a prepared mount leaves every link it brings with its stub file.
func TestRestoreKeepsDowngradePairs(t *testing.T) {
	for _, only := range []string{"", "back", "turned"} {
		h := newLinkHub(t)
		alice := h.box("alice")
		alice.write("one", "1\n")
		alice.write("two", "2\n")
		link(t, alice.root, "back", "one")
		link(t, alice.root, "turned", "one")
		alice.sync()
		v1 := alice.base
		remove(t, alice.root, "back")
		remove(t, alice.root, "turned")
		link(t, alice.root, "turned", "two")
		alice.sync()
		prepare(t, alice)

		alice.restore(v1, only)
		if only != "turned" {
			pair(t, alice.root, "back", "one")
		}
		if only != "back" {
			pair(t, alice.root, "turned", "one")
		}
		if !KeepsStubs(alice.root) {
			t.Error("the marker is gone")
		}
		alice.sync()
		if got := h.paths(alice); got == "" || (only == "" && got != "back.devboxlink one turned.devboxlink two") {
			t.Errorf("only=%q: head = %q", only, got)
		}
	}
}

// A link retargeted while prepared does not sync. A restore that drops its path
// must not take the stub file that still protects it.
func TestRestoreKeepsStubOfARetargetedLink(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("one", "1\n")
	alice.write("two", "2\n")
	alice.sync()
	v1 := alice.base
	link(t, alice.root, "l", "one")
	alice.sync()
	prepare(t, alice)
	remove(t, alice.root, "l")
	link(t, alice.root, "l", "two")

	alice.restore(v1, "")
	if got, err := os.Readlink(diskPath(alice.root, "l")); err != nil || got != "two" {
		t.Errorf("link = %q, %v", got, err)
	}
	if got := tree(t, alice.root)["l.devboxlink"]; got != "devbox-symlink v1\none\n" {
		t.Errorf("stub = %q, want it kept", got)
	}
	if got := h.paths(alice); got != "l.devboxlink one two" {
		t.Errorf("head = %q", got)
	}
}
