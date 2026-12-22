package syncer

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
)

// publish stores a hand-made snapshot holding the head's entries changed by edit.
func publish(t *testing.T, b *box, edit func([]manifest.Entry) []manifest.Entry) string {
	t.Helper()
	m, err := fetchManifest(b.c, b.base)
	if err != nil {
		t.Fatal(err)
	}
	m.Entries = edit(append([]manifest.Entry{}, m.Entries...))
	body, _ := m.Marshal()
	if err := b.c.PutBlob(m.ID(), body); err != nil {
		t.Fatal(err)
	}
	return m.ID()
}

// A missing chunk must be found out before a blocking folder is removed.
func TestFailedDeployKeepsBlockingFiles(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("x/y", "committed\n")
	alice.sync()
	bad := publish(t, alice, func([]manifest.Entry) []manifest.Entry {
		m, err := fetchManifest(alice.c, alice.base)
		if err != nil {
			t.Fatal(err)
		}
		x := m.Entries[0]
		x.Path = "x"
		return []manifest.Entry{x, {Path: "zz.bin", Mode: 0o644, Size: 3, Chunks: []string{strings.Repeat("0", 64)}}}
	})
	if err := alice.deploy(bad); err == nil {
		t.Fatal("want the deploy to fail")
	}
	wantTree(t, tree(t, alice.root), map[string]string{"x/y": "committed\n"})
}

// Unchanged files are neither read into memory nor rewritten.
func TestRestoreLeavesUnchangedFilesAlone(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("same", "same\n")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a.txt", "v2\n")
	alice.sync()
	before, err := os.Stat(diskPath(alice.root, "same"))
	if err != nil {
		t.Fatal(err)
	}
	alice.restore(v1, "")
	after, err := os.Stat(diskPath(alice.root, "same"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unchanged file was rewritten (%v)", err)
	}
}

// Refused before the head moves: a link over an empty folder or over a link
// this box does not sync, in a whole-share restore too.
func TestRestoreRefusesUnplaceableLinkFirst(t *testing.T) {
	for _, kind := range []string{"empty folder", "foreign link"} {
		for _, only := range []string{"", "l"} {
			h := newLinkHub(t)
			alice := h.box("alice")
			alice.write("a.txt", "a\n")
			link(t, alice.root, "l", "a.txt")
			alice.sync()
			v1 := alice.base
			remove(t, alice.root, "l")
			alice.write("new", "n\n")
			alice.sync()
			if kind == "empty folder" {
				if err := os.Mkdir(diskPath(alice.root, "l"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				link(t, alice.root, "l", "/outside")
			}
			head := h.head(alice.c)
			_, err := alice.tryRestore(v1, only, newGuard(t))
			if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Errorf("%s only=%q: err = %v", kind, only, err)
			}
			if h.head(alice.c) != head {
				t.Errorf("%s only=%q: head moved", kind, only)
			}
		}
	}
}

func TestRestoreRefusesContradictorySnapshot(t *testing.T) {
	for _, pair := range [][2]string{{"x", "x/y"}, {"X", "x/y"}, {"d.devboxlink", "D.devboxlink/y"}} {
		h := newLinkHub(t)
		alice := h.box("alice")
		alice.write("a.txt", "a\n")
		alice.sync()
		bad := publish(t, alice, func(es []manifest.Entry) []manifest.Entry {
			one, two := es[0], es[0]
			one.Path, two.Path = pair[0], pair[1]
			return []manifest.Entry{one, two}
		})
		head := h.head(alice.c)
		_, err := alice.tryRestore(bad, "", newGuard(t))
		if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("%v: err = %v", pair, err)
		}
		if h.head(alice.c) != head {
			t.Errorf("%v: head moved", pair)
		}
	}
}

// Hooks may run devbox themselves, so none runs while the mount is locked.
func TestHooksRunWithTheMountUnlocked(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs flock(1)")
	}
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	bob.sync()
	for _, event := range hooks.AllEvents() {
		rel := ".devbox/hooks/" + event
		bob.write(rel, "#!/bin/sh\necho "+event+" >>.devbox/ran\n[ -e .devbox/lock ] || exit 0\nflock -n .devbox/lock true || echo "+event+" >>.devbox/held\n")
		if err := os.Chmod(diskPath(bob.root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hk := hooks.New(bob.root, "s", "bob", h.url)
	ig, _ := LoadIgnore(bob.root)
	alice.write("a.txt", "v2\n")
	alice.sync()
	bob.write("mine", "m\n")
	base, _, err := Sync(bob.c, bob.root, "s", "", bob.base, "bob", 1, ig, newGuard(t), hk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bob.c, bob.root, "s", "", base, v1, "a.txt", "bob", 2, ig, newGuard(t), hk); err != nil {
		t.Fatal(err)
	}
	ran, _ := os.ReadFile(diskPath(bob.root, ".devbox/ran"))
	for _, event := range []string{hooks.PrePull, hooks.PostPull, hooks.PrePush, hooks.PostPush} {
		if !strings.Contains(string(ran), event) {
			t.Errorf("%s never ran", event)
		}
	}
	if b, err := os.ReadFile(diskPath(bob.root, ".devbox/held")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("hooks ran with the mount locked:\n%s", b)
	}
}

// A deploy must not materialise a path this box guards: its next push would
// scrub it from the hub for every box. (Found by the three-box model.)
func TestDeployLeavesGuardedPathsOnTheHub(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	blocking, err := secret.New([]string{"private.cfg"})
	if err != nil {
		t.Fatal(err)
	}
	alice.write("a.txt", "v1\n")
	alice.write("private.cfg", "alice\n")
	alice.sync()
	snap := alice.base

	ig, _ := LoadIgnore(bob.root)
	res, err := Deploy(bob.c, bob.root, "s", "", "", snap, "bob", 1, ig, blocking)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tree(t, bob.root)["private.cfg"]; ok || strings.Join(res.Skipped, ",") != "private.cfg" {
		t.Errorf("skipped %q, tree %q", res.Skipped, tree(t, bob.root))
	}
	bob.base = snap // re-mounted
	alice.write("a.txt", "v2\n")
	alice.sync()
	bob.syncWith(blocking)
	bob.syncWith(blocking)
	if got := h.files()["private.cfg"]; got != "alice\n" {
		t.Fatalf("head private.cfg = %q", got)
	}
}
