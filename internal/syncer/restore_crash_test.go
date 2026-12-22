package syncer

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

// killAt stops the apply at its nth step the way a kill would: the tree freezes
// there, .devbox included, and nothing after it happens.
func killAt(t *testing.T, root string, n int, run func()) {
	t.Helper()
	frozen := t.TempDir()
	calls, killed := 0, false
	ApplyStep = func() {
		if calls++; calls == n {
			killed = true
			if err := copyExact(root, frozen); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { ApplyStep = func() {} }()
	run()
	if !killed {
		t.Fatalf("the apply had only %d steps", calls)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		remove(t, root, e.Name())
	}
	if err := copyExact(frozen, root); err != nil {
		t.Fatal(err)
	}
}

// Killed anywhere in a restore, a box converges on the restored head, deletes
// nothing from it and keeps its unsynced bytes.
func TestKilledRestoreLosesNothing(t *testing.T) {
	for n := 1; n <= 4; n++ {
		h := newLinkHub(t)
		alice := h.box("alice")
		alice.write("a", "a1\n")
		alice.write("b", "b1\n")
		alice.write("x", "file\n")
		alice.sync()
		v1 := alice.base
		remove(t, alice.root, "x")
		alice.write("x/y", "y\n")
		alice.write("a", "a2\n")
		alice.write("b", "b2\n")
		alice.sync()
		alice.write("b", "unsynced\n")

		killAt(t, alice.root, n, func() { alice.restore(v1, "") })
		alice.sync()
		alice.sync()
		want := map[string]string{"a": "a1\n", "b": "b1\n", "x": "file\n"}
		got := h.files()
		for p, content := range want {
			if got[p] != content {
				t.Errorf("kill at %d: head %s = %q, want %q", n, p, got[p], content)
			}
		}
		if !holds(t, alice.root, "unsynced\n") {
			t.Errorf("kill at %d: the unsynced bytes are gone: %q", n, tree(t, alice.root))
		}
	}
}

// Killed anywhere in a deploy, the box stays pinned; re-mounting returns to the
// head without publishing the half-deployed tree.
func TestKilledDeployPublishesNothing(t *testing.T) {
	for n := 1; n <= 4; n++ {
		h := newLinkHub(t)
		alice := h.box("alice")
		alice.write("a", "a1\n")
		alice.write("b", "same\n")
		alice.write("x", "file\n")
		alice.sync()
		v1 := alice.base
		remove(t, alice.root, "x")
		alice.write("x/y", "y\n")
		alice.write("a", "a2\n")
		alice.write("c", "c\n")
		alice.sync()
		head := h.head(alice.c)

		killAt(t, alice.root, n, func() {
			if err := alice.deploy(v1); err != nil {
				t.Fatal(err)
			}
		})
		alice.sync() // the daemon, still with the old config
		if h.head(alice.c) != head {
			t.Fatalf("kill at %d: the daemon published: %q", n, h.paths(alice))
		}
		base, ok, _ := Unpin(alice.root, "s", "")
		if !ok {
			t.Fatalf("kill at %d: no pin", n)
		}
		alice.base = base
		alice.sync()
		alice.sync()
		if h.head(alice.c) != head {
			t.Errorf("kill at %d: re-mount moved the head: %q", n, h.paths(alice))
		}
		for p, content := range tree(t, alice.root) {
			if strings.Contains(p, ".conflict-") {
				t.Errorf("kill at %d: needless conflict copy %s = %q", n, p, content)
			}
		}
	}
}

// Deleting a restored file before the next sync is the user's deletion.
func TestDeleteAfterRestoreSyncs(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a", "v1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a", "v2\n")
	alice.sync()
	alice.restore(v1, "a")
	remove(t, alice.root, "a")
	alice.sync()
	if got := h.paths(alice); got != "" {
		t.Fatalf("head = %q", got)
	}
}

// copyExact copies a tree keeping file modes, as the disk would have held it.
func copyExact(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, info.Mode().Perm()); err != nil {
			return err
		}
		return os.Chmod(dst, info.Mode().Perm())
	})
}

// A daemon that pulled before the restore saves its base after it. The removals
// must still not read as deletions once another box brings the files back.
func TestRestoreRemovalSurvivesAStaleDaemonBase(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a", "a\n")
	alice.sync()
	without := alice.base
	bob.sync()
	old := bob.base
	alice.write("x", "x\n")
	alice.sync()
	with := alice.base
	bob.sync()
	pulled := bob.base

	bob.base = old // the CLI read the state before the daemon saved
	bob.restore(without, "")
	bob.base = pulled
	alice.sync()
	alice.restore(with, "")
	bob.sync()
	bob.sync()
	if got := h.paths(bob); got != "a x" {
		t.Fatalf("head = %q", got)
	}
}

// Only what an apply changes is recorded as its own: an older "removed" note on
// an untouched path must not come back to life. (Found by the model test.)
func TestApplyDoesNotReviveOldJournalEntries(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".devbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	entry := func(p string) manifest.Entry {
		return manifest.Entry{Path: p, Size: 1, Chunks: []string{p}}
	}
	old := map[string]manifest.Entry{"gone": entry("gone")}
	finish, _, err := beginApply(root, "s", "", "b", old, nil)
	if err == nil {
		err = finish()
	}
	if err != nil {
		t.Fatal(err)
	}
	j, err := loadJournal(root, "s", "", "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.reconciled(root, "s", ""); err != nil { // a pull brought "gone" back
		t.Fatal(err)
	}
	now := map[string]manifest.Entry{"gone": entry("gone"), "new": entry("new")}
	if finish, _, err = beginApply(root, "s", "", "b", old, now); err == nil {
		err = finish()
	}
	if err != nil {
		t.Fatal(err)
	}
	if j, err = loadJournal(root, "s", "", "b"); err != nil {
		t.Fatal(err)
	}
	base := map[string]manifest.Entry{"gone": entry("gone")}
	j.rebase(base, now, func(string) bool { return false })
	if _, ok := base["gone"]; !ok || j.Done["gone"] || j.Ours["gone"] {
		t.Fatalf("the old note on an untouched path was revived: base %v done %v", base, j.Done)
	}
}
