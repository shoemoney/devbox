package syncer

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/secret"
)

// Item 1: Deploy/Restore must refuse, not claim success, when a link they will
// not remove is where the snapshot needs a directory.
func TestRestoreRefusesLinkThatBuildDoesNotSync(t *testing.T) {
	for name, setup := range map[string]func(*box){
		"stub file in the way": func(a *box) { a.write("dir"+sfx, "my own file") },
		"stub name ignored":    func(a *box) { a.write(".devignore", "*"+sfx+"\n") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newLinkHub(t)
			a := h.box("a")
			a.write("dir/file", "precious")
			a.write("t/keep", "k")
			a.sync()
			v1, head := a.base, h.head(a.c)
			a.rm("dir")
			a.link("dir", "t")
			setup(a)
			ig, _ := LoadIgnore(a.root)
			guard, _ := secret.New(nil)
			res, err := Deploy(a.c, a.root, "s", "", "", v1, "h", 1, ig, guard)
			if err == nil {
				t.Fatalf("Deploy claimed success (written %d) without dir/file", res.Written)
			}
			if _, err := Restore(a.c, a.root, "s", "", "", v1, "", "a", 9, ig, guard, nil); err == nil {
				t.Fatal("Restore claimed success without dir/file")
			}
			if h.head(a.c) != head {
				t.Fatal("a refused restore pushed a head")
			}
			a.wantLink("dir", "t")
		})
	}
}

// Item 1: entries deliberately left beside a link are not counted as written.
func TestDeployDoesNotCountUnwrittenEntries(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("t", "t")
	a.link("foo", "t")
	a.sync()
	b.write("foo/inside", "B")
	b.sync()
	a.sync()
	ig, _ := LoadIgnore(a.root)
	guard, _ := secret.New(nil)
	res, err := Deploy(a.c, a.root, "s", "", "", a.base, "h", 1, ig, guard)
	if err != nil {
		t.Fatal(err)
	}
	if res.Written+res.Unchanged != 2 || len(res.Skipped) != 1 || res.Skipped[0] != "foo/inside" {
		t.Fatalf("written=%d skipped=%v", res.Written, res.Skipped)
	}
}

// Item 2.
func TestLinkMadeDuringPullBecomesConflictCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.sync()
	b.sync()
	a.link("l", "x")
	a.sync()
	writeExecHook(t, b.root, "pre-pull", "ln -s local-target \"$PWD/l\" 2>/dev/null || ln -s local-target "+filepath.Join(b.root, "l"))
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	pr, err := Pull(b.c, b.root, "s", "", b.base, "b", 5, ig, guard, hooks.New(b.root, "s", "b", h.url))
	if err != nil {
		t.Fatal(err)
	}
	b.wantLink("l", "x")
	if len(pr.Conflicts) != 1 {
		t.Fatalf("the local link was lost: %+v", pr)
	}
	b.wantLink(pr.Conflicts[0], "local-target")
}

// Item 3: a link that is unsynced because another stub file is in the way must
// survive the hub changing that stub.
func TestUnsyncedLinkBesideStubFileIsKept(t *testing.T) {
	for _, edited := range []bool{false, true} {
		h := newLinkHub(t)
		a, b := h.box("a"), h.box("b")
		a.write("x", "x")
		a.write("foo"+sfx, "plain data")
		a.sync()
		b.sync()
		b.link("foo", "local-only")
		if edited {
			b.write("foo"+sfx, "plain data, edited on b")
		}
		a.rm("foo" + sfx)
		a.link("foo", "x")
		a.sync()
		b.sync()
		b.wantLink("foo", "local-only")
	}
}

// Item 7: a hub link must not erase a local empty directory tree.
func TestIncomingLinkKeepsLocalEmptyDirectory(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.sync()
	b.sync()
	if err := os.MkdirAll(diskPath(b.root, "scaffold/sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.link("scaffold", "x")
	a.sync()
	pr := b.sync()
	if info, err := os.Lstat(diskPath(b.root, "scaffold/sub")); err != nil || !info.IsDir() {
		t.Fatalf("empty directory removed: %v", err)
	}
	if len(pr.Skipped) != 1 || pr.Skipped[0] != "scaffold"+sfx {
		t.Fatalf("skipped = %v", pr.Skipped)
	}
	b.wantGone("scaffold" + sfx)
	a.sync()
	a.wantLink("scaffold", "x") // still on the hub
	b.rm("scaffold")
	b.sync()
	b.wantLink("scaffold", "x")
}

// Item 8.
func TestMakeWayDoesNotReadThroughALink(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "real-stub", stub("x"))
	for name, target := range map[string]string{"foo": "x", "foo" + sfx: "real-stub"} {
		if err := os.Symlink(target, diskPath(root, name)); err != nil {
			t.Skip(err)
		}
	}
	if err := (linkRules{}).makeWay(root, "foo"); err == nil {
		t.Fatal("makeWay read through foo.devboxlink and let foo be overwritten")
	}
}

// Item 5: one failed conflict copy must not abandon the others.
func TestRestoreAttemptsEveryConflictCopy(t *testing.T) {
	h := newLinkHub(t)
	a := h.box("a")
	names := []string{strings.Repeat("n", 250), "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8"}
	for _, n := range names {
		a.write(n, "committed")
	}
	a.sync()
	v1 := a.base
	for _, n := range names {
		a.write(n, "uncommitted "+n)
	}
	ig, _ := LoadIgnore(a.root)
	guard, _ := secret.New(nil)
	if _, err := Restore(a.c, a.root, "s", "", "", v1, "", "a", 3, ig, guard, nil); err == nil {
		t.Fatal("want the failed copy reported")
	}
	for _, n := range names[1:] {
		a.wantFile(n+".conflict-a-3", "uncommitted "+n)
	}
}

// The secret guard covers what a link points at, on send and on receive.
func TestGuardAppliesToLinkTarget(t *testing.T) {
	h := newLinkHub(t)
	a, b, evil := h.box("a"), h.box("b"), h.box("evil")
	evil.plain = true
	a.write("ok", "ok")
	a.link("alias", ".env")
	a.link("sub/alias2", "../secrets/token")
	a.sync()
	b.sync()
	b.wantGone("alias")
	b.wantGone("alias" + sfx)
	b.wantGone("sub/alias2")
	a.wantLink("alias", ".env")
	// A hand-made stub from a peer is kept as a file, not turned into a link.
	evil.sync()
	evil.write("probe"+sfx, stub(".env"))
	evil.sync()
	b.sync()
	b.wantGone("probe")
	b.wantFile("probe"+sfx, stub(".env"))
}

// Only real stubs have no mode: a user's file with the suffix keeps mode sync.
func TestModeStillSyncsForNonStubFilesWithTheSuffix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix modes")
	}
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("data"+sfx, "not a stub")
	a.sync()
	b.sync()
	if err := os.Chmod(diskPath(a.root, "data"+sfx), 0o755); err != nil {
		t.Fatal(err)
	}
	a.sync()
	b.sync()
	info, err := os.Stat(diskPath(b.root, "data"+sfx))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode not synced: %v %v", info.Mode(), err)
	}
}

// Anything short of an exact stub is user data and is never touched.
func TestNearStubFilesAreNeverTouched(t *testing.T) {
	near := []string{
		"devbox-symlink v1\nx", "devbox-symlink v1\nx\nmore\n", "devbox-symlink v1\r\nx\r\n",
		"devbox-symlink v1\nx\r\n", " devbox-symlink v1\nx\n", "devbox-symlink v2\nx\n",
		"devbox-symlink v1\n\n", "devbox-symlink v1\nx\n\n", "Devbox-Symlink v1\nx\n",
	}
	h := newLinkHub(t)
	a, b, late := h.box("a"), h.box("b"), h.box("late")
	late.plain = true
	name := func(i int) string { return "n" + string(rune('a'+i)) + sfx }
	for i, c := range near {
		a.write(name(i), c)
	}
	a.sync()
	b.sync()
	late.sync()
	late.plain = false // the upgrade path
	stable(h, a, b, late)
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	if _, err := Restore(b.c, b.root, "s", "", "", b.base, "", "b", 4, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*box{a, b, late} {
		for i, c := range near {
			x.wantFile(name(i), c)
			x.wantGone("n" + string(rune('a'+i)))
		}
	}
}
