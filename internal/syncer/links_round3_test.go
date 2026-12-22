package syncer

import (
	"os"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
)

// A box that guards *.devboxlink must not lose a file there, gain a link it can
// never sync, or scrub the entry from the hub.
func TestGuardedStubPathIsLeftAlone(t *testing.T) {
	for _, local := range []string{"my own file", ""} {
		h := newLinkHub(t)
		a, b := h.box("a"), h.box("b")
		a.write("x", "x")
		a.sync()
		b.syncGuard("*" + sfx)
		if local != "" {
			b.write("foo"+sfx, local)
		}
		a.link("foo", "x")
		a.sync()
		for range 3 {
			b.syncGuard("*" + sfx)
		}
		b.wantGone("foo")
		if local != "" {
			b.wantFile("foo"+sfx, local)
		}
		a.sync()
		a.wantLink("foo", "x")
	}
}

// Placing a link removes only a stub file, never some other file in its spot.
func TestPlacingALinkKeepsANonStubLeftover(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.write("foo"+sfx, "plain data")
	a.sync()
	b.sync()
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	a.rm("foo" + sfx)
	a.link("foo", "x")
	a.sync()
	m, err := fetchManifest(b.c, h.head(b.c))
	if err != nil {
		t.Fatal(err)
	}
	// Apply the entry directly, as restore does, over the differing file.
	if _, err := writeEntry(b.c, b.root, indexEntries(m)["foo"+sfx], newLinkRules(ig, guard)); err != nil {
		t.Fatal(err)
	}
	b.wantGone("foo")
}

func (b *box) prepare(t *testing.T) Downgrade {
	t.Helper()
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	res, err := PrepareDowngrade(b.c, b.root, "s", "", ig, guard)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Links that appear after preparation get their stub file too, and it stays.
func TestPreparedMountKeepsStubsForLaterLinks(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.link("early", "x")
	a.sync()
	b.sync()
	b.prepare(t)
	a.link("late", "x")
	a.sync()
	b.sync()
	b.wantLink("late", "x")
	b.wantFile("late"+sfx, stub("x"))
	b.link("local", "x") // made here
	b.sync()
	b.wantFile("local"+sfx, stub("x"))
	b.rm("early") // the link vanishes; recreating it must keep the stub
	converted.Delete(b.root + "\x00s\x00")
	b.sync()
	b.wantFile("early"+sfx, stub("x"))
}

// --undo also removes what preparation wrote beside a link retargeted since.
func TestUndoDowngradeAfterRetarget(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.write("y", "y")
	a.link("l", "x")
	a.sync()
	b.sync()
	b.prepare(t)
	b.link("l", "y")
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	if _, _, err := UndoDowngrade(b.root, ig, guard); err != nil {
		t.Fatal(err)
	}
	b.wantGone("l" + sfx)
	b.sync()
	a.sync()
	a.wantLink("l", "y")
}

// An old release writes through links: preparation must not call that safe.
func TestPrepareDowngradeRefusesLinksOverHubFiles(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("docs/a.txt", "a")
	a.write("archive/keep", "k")
	a.sync()
	b.sync()
	b.rm("docs")
	b.link("docs", "archive")
	b.sync()
	res := b.prepare(t)
	if len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "docs") || !strings.Contains(res.Failed[0], "next") {
		t.Fatalf("failed = %v", res.Failed)
	}
	b.rm("docs") // as advised: keep the link as its stub file
	b.write("docs"+sfx, stub("archive"))
	if res := b.prepare(t); len(res.Failed) != 0 {
		t.Fatalf("still failing: %v", res.Failed)
	}
	b.wantFile("docs"+sfx, stub("archive"))
}

// A restored edit of a guarded stub stays a file, never a link.
func TestConflictCopyOfAGuardedStubStaysAFile(t *testing.T) {
	h := newLinkHub(t)
	a := h.box("a")
	a.write("seed", "x")
	a.sync()
	v1 := a.base
	a.write("probe"+sfx, stub(".env"))
	a.write("key.pem"+sfx, stub("seed"))
	ig, _ := LoadIgnore(a.root)
	guard, _ := secret.New(nil)
	if _, err := Restore(a.c, a.root, "s", "", "", v1, "", "a", 5, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	a.wantFile("probe.conflict-a-5"+sfx, stub(".env"))
	a.wantFile("key.conflict-a-5.pem"+sfx, stub("seed"))
}

func TestHubStubsBoundsWhatItReads(t *testing.T) {
	h := newLinkHub(t)
	a := h.box("a")
	a.write("x", "x")
	a.sync()
	pushStubs(t, a, "x", "l")
	m, err := fetchManifest(a.c, h.head(a.c))
	if err != nil {
		t.Fatal(err)
	}
	a.link("l", "/elsewhere")
	chunkHash := indexEntries(m)["l"+sfx].Chunks[0]
	for i := range m.Entries {
		if m.Entries[i].Path == "l"+sfx {
			m.Entries[i].Size = 1
			m.Entries[i].Chunks = []string{chunkHash}
		}
	}
	want := map[string][]byte{}
	if err := stubsFrom(a.c, a.root, []manifest.Entry{indexEntries(m)["l"+sfx]}, nil, want); err == nil || len(want) != 0 {
		t.Fatalf("an oversized stub was accepted: %v %v", err, want)
	}
}

// A file that appears while a link is being retargeted is not overwritten.
func TestRetargetRechecksBeforeRename(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("x", diskPath(root, "l")); err != nil {
		t.Skip(err)
	}
	symlink = func(target, name string) error {
		os.Remove(diskPath(root, "l"))
		writeFile(t, root, "l", "saved by an editor")
		return os.Symlink(target, name)
	}
	defer func() { symlink = os.Symlink }()
	if (linkRules{}).placeLink(root, "l", "y") {
		t.Fatal("placed a link over a file")
	}
	if got := read(t, root, "l"); got != "saved by an editor" {
		t.Fatalf("l = %q", got)
	}
}
