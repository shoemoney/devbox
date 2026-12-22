package syncer

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
)

// tryRestore runs a restore from b with its own guard and returns the outcome.
func (b *box) tryRestore(snapshot, only string, guard *secret.Guard) (Result, error) {
	t := b.h.t
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	b.h.now++
	return Restore(b.c, b.root, "s", b.subpath, b.base, snapshot, only, b.name, b.h.now, ig, guard, nil)
}

func (b *box) syncWith(guard *secret.Guard) {
	t := b.h.t
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	b.h.now++
	base, _, err := Sync(b.c, b.root, "s", b.subpath, b.base, b.name, b.h.now, ig, guard, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.base = base
}

// paths lists the head's entry paths.
func (h *linkHub) paths(b *box) string {
	h.t.Helper()
	m, err := fetchManifest(b.c, h.head(b.c))
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range m.Entries {
		out = append(out, e.Path)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.RemoveAll(diskPath(root, rel)); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, root, rel, target string) {
	t.Helper()
	if err := os.Symlink(target, diskPath(root, rel)); err != nil {
		t.Skip("no symlinks here:", err)
	}
}

// holds reports whether any file under root has exactly this content.
func holds(t *testing.T, root, content string) bool {
	t.Helper()
	for _, c := range tree(t, root) {
		if c == content {
			return true
		}
	}
	return false
}

func copies(t *testing.T, root string) (out []string) {
	t.Helper()
	for p, c := range tree(t, root) {
		if strings.Contains(p, ".conflict-") {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// The snapshot's older .devignore must not expose ignored files to deletion.
func TestRestoreOlderDevignoreKeepsIgnoredFiles(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write(".devignore", "*.tmp\n")
	alice.write("local.cfg", "cfg-v1\n")
	alice.write("a.txt", "a-v1\n")
	alice.sync()
	v1 := alice.base
	alice.write(".devignore", "*.tmp\n*.cfg\n")
	alice.write("a.txt", "a-v2\n")
	alice.sync()
	bob.sync()
	bob.write("local.cfg", "bob-own\n")
	bob.write("notes.cfg", "bob-notes\n")

	bob.restore(v1, "")
	got := tree(t, bob.root)
	if got["local.cfg"] != "bob-own\n" || got["notes.cfg"] != "bob-notes\n" || got["a.txt"] != "a-v1\n" {
		t.Fatalf("local tree = %q", got)
	}
}

func TestRestoreWithMismatchedGuardsKeepsLocalFile(t *testing.T) {
	for _, only := range []string{"private.cfg", ""} {
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		blocking, err := secret.New([]string{"private.cfg"})
		if err != nil {
			t.Fatal(err)
		}
		alice.write("a.txt", "a\n")
		alice.sync()
		bob.syncWith(blocking)
		alice.write("private.cfg", "alice-private\n")
		alice.sync()
		v1 := alice.base
		bob.write("private.cfg", "bob-private\n")

		if _, err := bob.tryRestore(v1, only, blocking); err != nil {
			t.Fatal(err)
		}
		bob.syncWith(blocking)
		if got := readFile(t, bob.root, "private.cfg"); got != "bob-private\n" {
			t.Errorf("only=%q: bob's secret = %q after sync (copies %q)", only, got, copies(t, bob.root))
		}
		if got := h.files()["private.cfg"]; got != "alice-private\n" {
			t.Errorf("only=%q: head private.cfg = %q", only, got)
		}
	}
}

func TestRestoreRemovesLinksTheSnapshotLacks(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "a\n")
	alice.write("was-file", "f\n")
	alice.sync()
	v1 := alice.base
	link(t, alice.root, "l", "a.txt")
	remove(t, alice.root, "was-file")
	link(t, alice.root, "was-file", "a.txt")
	alice.sync()
	bob.sync()

	bob.restore(v1, "")
	if got := h.paths(bob); got != "a.txt was-file" {
		t.Fatalf("head = %q", got)
	}
}

func TestRestoreLinkDirectoryLinkHasNoStub(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("e/f", "e\n")
	link(t, alice.root, "x", "e")
	alice.sync()
	remove(t, alice.root, "x")
	alice.write("x/y", "y\n")
	alice.sync()
	v2 := alice.base
	remove(t, alice.root, "x")
	link(t, alice.root, "x", "e")
	alice.sync()
	bob.sync()

	bob.restore(v2, "")
	if got := h.paths(bob); got != "e/f x/y" {
		t.Fatalf("head = %q", got)
	}
}

func TestRestoreAbortsOnIgnoreError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "a\n")
	alice.sync()
	v1 := alice.base
	alice.write("sub/x.log", "log\n")
	alice.sync()
	bob.sync()
	head := h.head(bob.c)
	bob.write("sub/.devignore", "*.log\n")
	if err := os.Chmod(diskPath(bob.root, "sub/.devignore"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.tryRestore(v1, "", newGuard(t)); err == nil {
		t.Error("want the unreadable .devignore to abort the restore")
	}
	if h.head(bob.c) != head {
		t.Error("head moved although the ignore rules could not be read")
	}
}

// What cannot be applied here must be refused before the head moves.
func TestRestoreWholeShareRefusesBeforeMovingTheHead(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("x", "file\n")
	alice.sync()
	v1 := alice.base
	remove(t, alice.root, "x")
	alice.write("x/y", "newer\n")
	alice.sync()
	bob.sync()
	bob.write(".devignore", "*.log\n")
	bob.write("x/keep.log", "ignored\n")
	head := h.head(bob.c)
	_, err := bob.tryRestore(v1, "", newGuard(t))
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("err = %v", err)
	}
	if h.head(bob.c) != head {
		t.Error("head moved on a restore this box cannot apply")
	}
	if got := tree(t, bob.root); got["x/y"] != "newer\n" || len(copies(t, bob.root)) != 0 {
		t.Errorf("local tree changed: %q", got)
	}
}

// File and folder swaps the restore itself resolves must simply work.
func TestRestoreWholeShareSwapsFilesAndFolders(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("d/f", "in-dir\n")
	alice.write("x", "file\n")
	alice.sync()
	v1 := alice.base
	remove(t, alice.root, "d")
	remove(t, alice.root, "x")
	alice.write("x/y", "newer\n")
	alice.sync()
	bob.sync()
	bob.write("d", "unsynced file\n")

	if _, err := bob.tryRestore(v1, "", newGuard(t)); err != nil {
		t.Fatal(err)
	}
	got := tree(t, bob.root)
	if got["d/f"] != "in-dir\n" || got["x"] != "file\n" || !holds(t, bob.root, "unsynced file\n") {
		t.Fatalf("local tree = %q", got)
	}
}

// An unsafe path in a snapshot is left out and reported; the rest is restored.
func TestRestoreLeavesOutUnsafeSnapshotPaths(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "a\n")
	alice.sync()
	good := h.head(alice.c)
	m, err := fetchManifest(alice.c, good)
	if err != nil {
		t.Fatal(err)
	}
	evil := m.Entries[0]
	evil.Path = "../evil"
	m.Entries = append(m.Entries, evil)
	body, _ := m.Marshal()
	if err := alice.c.PutBlob(m.ID(), body); err != nil {
		t.Fatal(err)
	}
	ig, _ := LoadIgnore(alice.root)
	res, err := Restore(alice.c, alice.root, "s", "", good, m.ID(), "", "a", 1, ig, newGuard(t), nil)
	if err != nil || !slices.Contains(res.Skipped, "../evil") {
		t.Fatal(res.Skipped, err)
	}
	if h.head(alice.c) != good {
		t.Error("the unsafe path reached the head")
	}
	wantTree(t, tree(t, alice.root), map[string]string{"a.txt": "a\n"})
}

// A retry of the local apply must not drop the newer bytes of an edit.
func TestRestoreRetryKeepsNewestEdit(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a.txt", "v2\n")
	alice.sync()
	alice.write("a.txt", "edit-1\n")
	calls := 0
	beforeApply = func() error {
		if calls++; calls == 1 {
			alice.write("a.txt", "edit-2\n")
			return fmt.Errorf("%w: a.txt", manifest.ErrChanged)
		}
		return nil
	}
	defer func() { beforeApply = func() error { return nil } }()

	alice.restore(v1, "a.txt")
	if got := copies(t, alice.root); strings.Join(got, "") != "edit-1\nedit-2\n" {
		t.Fatalf("copies = %q", got)
	}
}

func TestRestoreRefusedApplyLeavesNoCopies(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a.txt", "v2\n")
	alice.sync()
	alice.write("a.txt", "unsynced\n")
	beforeApply = func() error { return fmt.Errorf("a link appeared, %w", errRefused) }
	defer func() { beforeApply = func() error { return nil } }()

	if _, err := alice.tryRestore(v1, "a.txt", newGuard(t)); err == nil {
		t.Fatal("want the refusal")
	}
	if got := copies(t, alice.root); len(got) != 0 {
		t.Fatalf("copies = %q for files that were never touched", got)
	}
}

func TestRestoreReportsTheOnDiskName(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "a\n")
	link(t, alice.root, "l", "a.txt")
	alice.sync()
	v1 := alice.base
	bob.write(".devignore", "/l\n")
	bob.sync()
	res, err := bob.tryRestore(v1, "l", newGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Kept, ",") != "l" {
		t.Fatalf("kept = %q, want the on-disk name", res.Kept)
	}
}

func TestOldBoxPullsARestoredHead(t *testing.T) {
	h := newLinkHub(t)
	alice, old := h.box("alice"), h.box("old")
	old.plain = true
	alice.write("a.txt", "v1\n")
	link(t, alice.root, "l", "a.txt")
	alice.sync()
	v1 := alice.base
	alice.write("a.txt", "v2\n")
	alice.write("extra", "e\n")
	alice.sync()
	old.sync()
	alice.restore(v1, "")
	head := h.head(alice.c)
	old.sync()
	old.sync()
	wantTree(t, tree(t, old.root), map[string]string{"a.txt": "v1\n", "l.devboxlink": "devbox-symlink v1\na.txt\n"})
	if h.head(alice.c) != head {
		t.Error("the old box changed the restored head")
	}
}
