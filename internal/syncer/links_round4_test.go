package syncer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

// A stub that goes missing on a prepared mount comes back on the next sync,
// even when nothing else changed.
func TestPreparedMountRepairsAMissingStub(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.link("synced", "x")
	a.link("hubonly", "x")
	a.sync()
	b.sync()
	b.link("hubonly", "/etc/hostname") // not synced from here
	b.sync()
	b.prepare(t)
	head := h.head(b.c)
	b.rm("synced" + sfx)
	b.rm("hubonly" + sfx)
	b.sync()
	b.wantFile("synced"+sfx, stub("x"))
	b.wantFile("hubonly"+sfx, stub("x"))
	if h.head(b.c) != head {
		t.Fatal("repair changed the head")
	}
}

// Whatever stops a hub entry being applied, the next push must keep it.
func TestRefusedConflictMoveKeepsTheHubEntry(t *testing.T) {
	for name, inside := range map[string]func(*box){
		"guarded file":  func(b *box) { b.write("cfg/key", "B secret") },
		"unsynced link": func(b *box) { b.link("cfg/bad", "/etc/hostname") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newLinkHub(t)
			a, b := h.box("a"), h.box("b")
			a.write("cfg", "v1")
			a.sync()
			b.syncGuard("cfg/key")
			b.rm("cfg")
			inside(b)
			a.write("cfg", "v2")
			a.sync()
			for range 3 {
				b.syncGuard("cfg/key")
			}
			if !b.headPaths()["cfg"] {
				t.Fatal("the hub lost cfg")
			}
			a.sync()
			a.wantFile("cfg", "v2")
		})
	}
}

// Skipped entries are recorded in one place, so none can miss being pending.
func TestOnlyOneHelperAppendsToSkipped(t *testing.T) {
	src, err := os.ReadFile("pull.go")
	if err != nil {
		t.Fatal(err)
	}
	pull := string(src)
	pull = pull[:strings.Index(pull, "// DeployResult summarizes")]
	if n := strings.Count(pull, ".Skipped = append("); n != 1 {
		t.Fatalf("%d places append to Skipped in Pull, want only res.skip", n)
	}
}

// A refused preparation changes nothing.
func TestRefusedPrepareDowngradeWritesNothing(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("docs/a.txt", "a")
	a.write("archive/keep", "k")
	a.link("other", "archive")
	a.sync()
	b.sync()
	b.rm("docs")
	b.link("docs", "archive")
	b.sync()
	if res := b.prepare(t); len(res.Failed) != 1 || len(res.Ready) != 0 {
		t.Fatalf("%+v", res)
	}
	b.wantGone("other" + sfx)
	b.wantGone("docs" + sfx)
	b.wantGone(keepStubs)
}

func TestConvertStubsStaysInsideTheMount(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "mnt")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, parent, "x"+sfx, stub("y"))
	entries := []manifest.Entry{{Path: "../x" + sfx, Size: int64(len(stub("y")))}}
	newLinkRules(nil, nil).convertStubs(root, entries)
	if got := read(t, parent, "x"+sfx); got != stub("y") {
		t.Fatalf("touched a file outside the mount: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(parent, "x")); !os.IsNotExist(err) {
		t.Fatal("linked outside the mount")
	}
}
