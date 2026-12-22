package syncer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
)

func (b *box) deploy(snapshot string) error {
	t := b.h.t
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	b.h.now++
	_, err = Deploy(b.c, b.root, "s", b.subpath, b.base, snapshot, b.name, b.h.now, ig, newGuard(t))
	return err
}

// A skipped path keeps its withheld mark even when the bytes happen to match,
// or this box's next push would delete it for everyone.
func TestRestoreKeepsMarkOfSkippedPathWithSameBytes(t *testing.T) {
	for _, only := range []string{"private.cfg", ""} {
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		blocking, err := secret.New([]string{"private.cfg"})
		if err != nil {
			t.Fatal(err)
		}
		alice.write("a.txt", "a-v1\n")
		alice.write("private.cfg", "same\n")
		alice.sync()
		v1 := alice.base
		bob.write("private.cfg", "same\n")
		bob.syncWith(blocking)
		alice.write("a.txt", "a-v2\n")
		alice.sync()

		if _, err := bob.tryRestore(v1, only, blocking); err != nil {
			t.Fatal(err)
		}
		bob.syncWith(blocking)
		alice.sync()
		bob.syncWith(blocking)
		for _, x := range []*box{alice, bob} {
			if got := tree(t, x.root)["private.cfg"]; got != "same\n" {
				t.Errorf("only=%q: %s private.cfg = %q", only, x.name, got)
			}
		}
		if got := h.files()["private.cfg"]; got != "same\n" {
			t.Errorf("only=%q: head private.cfg = %q", only, got)
		}
	}
}

// missingChunk publishes a snapshot with one file whose chunk was never
// uploaded, so applying it fails partway.
func missingChunk(t *testing.T, b *box, from string) string {
	t.Helper()
	m, err := fetchManifest(b.c, from)
	if err != nil {
		t.Fatal(err)
	}
	m.Entries = append(m.Entries[:0:0], m.Entries...)
	m.Entries = append(m.Entries, manifest.Entry{Path: "zz.bin", Mode: 0o644, Size: 3, Chunks: []string{strings.Repeat("0", 64)}})
	body, _ := m.Marshal()
	if err := b.c.PutBlob(m.ID(), body); err != nil {
		t.Fatal(err)
	}
	return m.ID()
}

func TestFailedDeployDeletesNothing(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "a\n")
	alice.sync()
	bad := missingChunk(t, alice, alice.base)
	alice.write("extra.txt", "committed\n")
	alice.sync()
	alice.write("draft.txt", "unsynced\n")

	if err := alice.deploy(bad); err == nil {
		t.Fatal("want the missing chunk to fail the deploy")
	}
	got := tree(t, alice.root)
	if got["extra.txt"] != "committed\n" || got["draft.txt"] != "unsynced\n" {
		t.Fatalf("local tree = %q", got)
	}
}

func TestDeployKeepsUncommittedBytes(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "a-v1\n")
	alice.write("x", "file\n")
	alice.sync()
	v1 := alice.base
	remove(t, alice.root, "x")
	alice.write("x/y", "newer\n")
	alice.write("old.txt", "committed\n")
	alice.sync()
	alice.write("a.txt", "a-edit\n")
	alice.write("draft.txt", "draft\n")
	alice.write("x/z", "blocking draft\n")

	if err := alice.deploy(v1); err != nil {
		t.Fatal(err)
	}
	got := tree(t, alice.root)
	if got["a.txt"] != "a-v1\n" || got["x"] != "file\n" || got["old.txt"] != "" {
		t.Errorf("local tree = %q", got)
	}
	if c := strings.Join(copies(t, alice.root), ""); c != "a-edit\nblocking draft\ndraft\n" {
		t.Errorf("copies = %q", c)
	}
}

// A retry must remember which folders the first try emptied.
func TestRestoreRetryRemembersEmptiedFolders(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("x", "file\n")
	alice.sync()
	v1 := alice.base
	remove(t, alice.root, "x")
	alice.write("x/y", "newer\n")
	alice.sync()
	// Fail the first try after its deletes: the write of x is what is retried.
	calls := 0
	beforeWrite = func() error {
		if calls++; calls == 1 {
			return fmt.Errorf("%w: x", manifest.ErrChanged)
		}
		return nil
	}
	defer func() { beforeWrite = func() error { return nil } }()

	if _, err := alice.tryRestore(v1, "", newGuard(t)); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, alice.root); got["x"] != "file\n" {
		t.Fatalf("local tree = %q", got)
	}
}

func TestRestoreSingleLinkOverEmptyFolderRefusesFirst(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "a\n")
	link(t, alice.root, "l", "a.txt")
	alice.sync()
	v1 := alice.base
	remove(t, alice.root, "l")
	alice.sync()
	alice.write("l/tmp", "t")
	remove(t, alice.root, "l/tmp") // l is now an empty folder
	head := h.head(alice.c)

	_, err := alice.tryRestore(v1, "l", newGuard(t))
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("err = %v", err)
	}
	if h.head(alice.c) != head {
		t.Error("head moved")
	}
}

// An unsynced conflict copy stays where it is, or each deploy would rename it
// to a longer copy of itself.
func TestDeployLeavesUnsyncedConflictCopies(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "a\n")
	alice.sync()
	v1 := alice.base
	alice.write("a.conflict-alice-1.txt", "lost edit\n")
	for i := 0; i < 2; i++ {
		if err := alice.deploy(v1); err != nil {
			t.Fatal(err)
		}
	}
	wantTree(t, tree(t, alice.root), map[string]string{"a.txt": "a\n", "a.conflict-alice-1.txt": "lost edit\n"})
}
