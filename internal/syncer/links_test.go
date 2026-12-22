package syncer

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
)

type linkHub struct {
	t     *testing.T
	db    *meta.DB
	url   string
	now   int64
	boxes int
	fail  func(*http.Request) bool // injected request failures
	// lose makes the hub do a request and never answer; then runs in between.
	lose func(*http.Request) (lost bool, then func())
}

// box is one device. plain runs this code with symlinks = false, so stubs stay
// ordinary files: it shows what the manifest format does, not how an older
// release behaves (cmd/devbox/interop_test.go runs a real one).
type box struct {
	h             *linkHub
	c             *transport.Client
	root, subpath string
	name, base    string
	plain         bool
}

func newLinkHub(t *testing.T) *linkHub {
	t.Helper()
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &linkHub{t: t, db: db, now: 1000}
	next := hub.NewServer(db, store).Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.fail != nil && h.fail(r) {
			http.Error(w, "injected failure", http.StatusForbidden)
			return
		}
		if h.lose != nil {
			if lost, then := h.lose(r); lost {
				next.ServeHTTP(httptest.NewRecorder(), r)
				if then != nil {
					then()
				}
				panic(http.ErrAbortHandler)
			}
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

func (h *linkHub) box(name string) *box {
	c := joinDevice(h.t, h.db, h.url, name)
	if h.boxes++; h.boxes == 1 {
		if err := c.Publish("s"); err != nil {
			h.t.Fatal(err)
		}
	}
	return &box{h: h, c: c, root: h.t.TempDir(), name: name}
}

func (h *linkHub) head(c *transport.Client) string {
	id, err := c.Head("s")
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (b *box) sync() PullResult {
	t := b.h.t
	t.Helper()
	manifest.SetSymlinks(!b.plain)
	defer manifest.SetSymlinks(true)
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	guard, _ := secret.New(nil)
	b.h.now++
	base, pr, err := Sync(b.c, b.root, "s", b.subpath, b.base, b.name, b.h.now, ig, guard, nil)
	if err != nil {
		t.Fatalf("%s sync: %v", b.name, err)
	}
	b.base = base
	return pr
}

func (b *box) write(rel, content string) { writeFile(b.h.t, b.root, rel, content) }

func (b *box) link(rel, target string) {
	t := b.h.t
	t.Helper()
	p := diskPath(b.root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.Remove(p)
	if err := os.Symlink(target, p); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func (b *box) rm(rel string) {
	if err := os.RemoveAll(diskPath(b.root, rel)); err != nil {
		b.h.t.Fatal(err)
	}
}

func (b *box) wantLink(rel, target string) {
	t := b.h.t
	t.Helper()
	got, err := os.Readlink(diskPath(b.root, rel))
	if err != nil || filepath.ToSlash(got) != target {
		t.Fatalf("%s: %s should link to %q, got %q (%v)", b.name, rel, target, got, err)
	}
}

func (b *box) wantFile(rel, content string) {
	t := b.h.t
	t.Helper()
	info, err := os.Lstat(diskPath(b.root, rel))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s: %s should be a regular file: %v %v", b.name, rel, info, err)
	}
	if got := read(t, b.root, rel); got != content {
		t.Fatalf("%s: %s = %q, want %q", b.name, rel, got, content)
	}
}

func (b *box) wantGone(rel string) {
	t := b.h.t
	t.Helper()
	if _, err := os.Lstat(diskPath(b.root, rel)); !os.IsNotExist(err) {
		t.Fatalf("%s: %s should be absent (%v)", b.name, rel, err)
	}
}

const sfx = manifest.LinkSuffix

func stub(target string) string { return string(manifest.EncodeLink(target)) }

// stable proves no ping-pong: further rounds leave the head alone.
func stable(h *linkHub, boxes ...*box) {
	h.t.Helper()
	for range 2 {
		for _, b := range boxes {
			b.sync()
		}
	}
	head := h.head(boxes[0].c)
	for range 3 {
		for _, b := range boxes {
			pr := b.sync()
			if len(pr.Written)+len(pr.Deleted)+len(pr.Conflicts) > 0 {
				h.t.Fatalf("%s still changing: %+v", b.name, pr)
			}
			if got := h.head(b.c); got != head {
				h.t.Fatalf("head ping-pong after %s", b.name)
			}
		}
	}
}

func TestLinkRoundTrip(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("d/f", "data")
	a.write("g", "other")
	a.link("tofile", "d/f")
	a.link("todir", "d")
	a.link("dangling", "nothing/here")
	a.link("deep/er/up", "../../g")
	a.link("cycle", ".")
	a.sync()
	b.sync()
	b.wantLink("tofile", "d/f")
	b.wantLink("todir", "d")
	b.wantLink("dangling", "nothing/here")
	b.wantLink("deep/er/up", "../../g")
	b.wantLink("cycle", ".")
	b.wantGone("tofile" + sfx)
	stable(h, a, b)

	// Retarget.
	b.link("tofile", "g")
	b.sync()
	a.sync()
	a.wantLink("tofile", "g")
	a.wantFile("d/f", "data")

	// Removing a link removes the link, never its target.
	a.rm("todir")
	a.sync()
	b.sync()
	b.wantGone("todir")
	b.wantFile("d/f", "data")

	// Replace a file by a link, and back.
	a.rm("g")
	a.link("g", "d/f")
	a.sync()
	b.sync()
	b.wantLink("g", "d/f")
	b.wantFile("d/f", "data")
	a.rm("g")
	a.write("g", "file again")
	a.sync()
	b.sync()
	b.wantFile("g", "file again")
	b.wantGone("g" + sfx)
	stable(h, a, b)

	// Replace a directory by a link, and back.
	a.write("e/one", "1")
	a.sync()
	b.sync()
	a.rm("e")
	a.sync()
	a.link("e", "d")
	a.sync()
	b.sync()
	b.wantLink("e", "d")
	a.rm("e")
	a.write("e/two", "2")
	a.sync()
	b.sync()
	b.wantFile("e/two", "2")
	b.wantFile("d/f", "data")
	b.wantGone("d/two")
	stable(h, a, b)
}

func TestLinkAsPlainFileRoundTripsAndNeverPingPongs(t *testing.T) {
	h := newLinkHub(t)
	a, old := h.box("a"), h.box("plain")
	old.plain = true
	a.write("d/f", "data")
	a.link("l", "d/f")
	a.link("dl", "d")
	a.sync()
	old.sync()
	old.wantFile("l"+sfx, stub("d/f"))
	old.wantFile("dl"+sfx, stub("d"))
	stable(h, a, old)
	a.wantLink("l", "d/f")
	a.wantLink("dl", "d")

	old.write("unrelated", "x")
	old.sync()
	a.sync()
	a.wantFile("unrelated", "x")
	a.wantLink("l", "d/f")
	old.wantFile("l"+sfx, stub("d/f"))

	// A fresh old box must not strip anything either.
	old2 := h.box("old2")
	old2.plain = true
	old2.sync()
	stable(h, a, old, old2)

	// The new box retargets; the old one just sees the file change.
	a.link("l", "unrelated")
	a.sync()
	old.sync()
	old.wantFile("l"+sfx, stub("unrelated"))
	// The old box deletes the stub: the link goes, the target stays.
	old.rm("l" + sfx)
	old.sync()
	a.sync()
	a.wantGone("l")
	a.wantFile("unrelated", "x")
}

func TestLinkUpgradeConvertsStubs(t *testing.T) {
	h := newLinkHub(t)
	a, b, ro := h.box("a"), h.box("b"), h.box("ro")
	b.plain, ro.plain = true, true
	a.write("f", "data")
	a.link("l", "f")
	a.sync()
	b.sync()
	ro.sync()
	head := h.head(a.c)

	// The same checkout on another box often has the identical link already.
	ro.link("l", "f")

	// Upgrade in place: same base, unchanged head.
	b.plain = false
	b.sync()
	b.wantLink("l", "f")
	b.wantGone("l" + sfx)

	ig, _ := LoadIgnore(ro.root)
	guard, _ := secret.New(nil)
	if _, err := Pull(ro.c, ro.root, "s", "", ro.base, "ro", 1, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	ro.wantLink("l", "f")
	ro.wantGone("l" + sfx)
	if h.head(a.c) != head {
		t.Fatal("converting stubs must not change the snapshot")
	}
	ro.plain = false
	stable(h, a, b, ro)
}

func TestLinkAndFileAtOnePathLoseNeither(t *testing.T) {
	for _, linkFirst := range []bool{true, false} {
		h := newLinkHub(t)
		a, b := h.box("a"), h.box("b")
		a.write("t", "target")
		a.sync()
		b.sync()
		a.link("foo", "t")
		b.write("foo", "B bytes")
		if linkFirst {
			a.sync()
			b.sync()
		} else {
			b.sync()
			a.sync()
		}
		c := h.box("c")
		stable(h, a, b, c)
		for _, x := range []*box{a, b, c} {
			x.wantFile("foo", "B bytes")
			x.wantFile("foo"+sfx, stub("t"))
			x.wantFile("t", "target")
		}
	}
}

func TestLinkAndDirectoryAtOnePathLoseNeither(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("t", "target")
	a.link("foo", "t")
	a.sync()
	b.write("foo/inside", "B")
	b.sync()
	a.sync()
	a.wantLink("foo", "t")
	b.wantFile("foo/inside", "B")
	b.wantFile("foo"+sfx, stub("t"))
	a.wantFile("t", "target") // foo/inside must not be written through the link
	c := h.box("c")
	stable(h, a, b, c)
	c.wantFile("foo/inside", "B")
}

func TestLinkConflictsKeepBoth(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.write("y", "y")
	a.write("z", "z")
	a.link("l", "x")
	a.sync()
	b.sync()

	a.link("l", "y")
	b.link("l", "z")
	a.sync()
	pr := b.sync()
	b.wantLink("l", "y")
	if len(pr.Conflicts) != 1 || !strings.HasPrefix(pr.Conflicts[0], "l.conflict-b-") {
		t.Fatalf("conflicts = %v", pr.Conflicts)
	}
	b.wantLink(pr.Conflicts[0], "z")
	a.sync()
	a.wantLink(pr.Conflicts[0], "z")

	// Edit beats delete.
	a.rm("l")
	a.sync()
	b.link("l", "x")
	b.sync()
	a.sync()
	a.wantLink("l", "x")
	stable(h, a, b)
}

// Stubs from the hub are untrusted: here an "old" box authors them by hand.
func TestMaliciousStubsStayPlainFiles(t *testing.T) {
	h := newLinkHub(t)
	evil, b := h.box("evil"), h.box("b")
	evil.plain = true
	bad := map[string]string{
		"abs": "/etc/passwd", "win": `C:\Windows`, "up": "../outside", "sneaky": "d/../..",
		"meta": ".devbox/hooks", "ignored": "d",
	}
	for name, target := range bad {
		evil.write(name+sfx, stub(target))
	}
	evil.write("junk"+sfx, "not a stub")
	evil.write("big"+sfx, stub(strings.Repeat("a", 5000)))
	evil.write(".devbox-like/x"+sfx, stub("../.."))
	// chain: a safe dir link, then a link that would escape through it
	evil.write("here"+sfx, stub("."))
	evil.write("chain"+sfx, stub("here/../.."))
	evil.sync()
	b.write(".devignore", "ignored\n")
	b.sync()
	for name, target := range bad {
		b.wantGone(name)
		if name != "ignored" { // .devignore keeps the whole entry away
			b.wantFile(name+sfx, stub(target))
		}
	}
	b.wantFile("junk"+sfx, "not a stub")
	b.wantGone("chain")
	b.wantGone("big")
	b.wantGone(".devbox-like/x")
	b.wantLink("here", ".")
	stable(h, evil, b)
}

func TestNothingIsWrittenThroughAHubSuppliedLink(t *testing.T) {
	h := newLinkHub(t)
	evil, b := h.box("evil"), h.box("b")
	evil.plain = true
	evil.write("keep/a", "a")
	evil.write("d"+sfx, stub("keep"))
	evil.sync()
	b.sync()
	b.wantLink("d", "keep")
	evil.write("d/x", "through?")
	evil.sync()
	pr := b.sync()
	b.wantGone("keep/x")
	if len(pr.Skipped) == 0 {
		t.Fatal("the clash must be reported")
	}
	b.sync()
	evil.sync()
	evil.wantFile("d/x", "through?") // still on the hub
	evil.rm("d/x")
	evil.sync()
	b.sync()
	b.wantGone("keep/x")
	b.wantFile("keep/a", "a")
}

func TestLocalDirLinkOverHubFilesDoesNotStallOrEscape(t *testing.T) {
	for _, target := range []string{"outside", "d", "nowhere", "inside"} {
		t.Run(target, func(t *testing.T) {
			h := newLinkHub(t)
			a, b := h.box("a"), h.box("b")
			a.write("d/x", "hub x")
			a.write("inside/keep", "k")
			a.sync()
			b.sync()
			outside := t.TempDir()
			writeFile(t, outside, "x", "precious")
			b.rm("d")
			to := map[string]string{"outside": outside, "d": "d", "nowhere": "nowhere", "inside": "inside"}[target]
			b.link("d", to)
			b.sync()
			a.write("d/x", "hub x2")
			a.write("d/y", "hub y")
			a.write("later", "arrives")
			a.sync()
			b.sync()
			b.sync()
			b.wantFile("later", "arrives")
			b.write("mine", "pushed")
			b.sync()
			a.sync()
			a.wantFile("mine", "pushed")
			a.wantFile("d/x", "hub x2")
			a.wantFile("d/y", "hub y")
			b.wantLink("d", filepath.ToSlash(to))
			b.wantGone("inside/x")
			if got := read(t, outside, "x"); got != "precious" {
				t.Fatalf("wrote through the link: %q", got)
			}
			if _, err := os.Lstat(filepath.Join(outside, "y")); !os.IsNotExist(err) {
				t.Fatal("created a file through the link")
			}
			// Removing the link brings the pending files back, deleting nothing.
			b.rm("d")
			b.sync()
			b.wantFile("d/x", "hub x2")
			a.sync()
			a.wantFile("d/y", "hub y")
		})
	}
}

func TestUnsafeLinkNeverDeletesOrIsOverwritten(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("f", "file")
	a.write("g", "g")
	a.link("l", "g")
	a.sync()
	b.sync()
	outside := t.TempDir()
	writeFile(t, outside, "o", "precious")
	abs := filepath.ToSlash(filepath.Join(outside, "o"))
	b.link("f", abs) // over a synced file
	b.link("l", abs) // a synced link retargeted out of bounds
	b.sync()
	a.sync()
	a.wantFile("f", "file")
	a.wantLink("l", "g")

	a.write("f", "file v2")
	a.sync()
	pr := b.sync()
	b.wantLink("f", abs)
	if len(pr.Skipped) != 1 || pr.Skipped[0] != "f" {
		t.Fatalf("skipped = %v", pr.Skipped)
	}
	if got := read(t, outside, "o"); got != "precious" {
		t.Fatalf("followed an absolute link: %q", got)
	}
	a.sync()
	a.wantFile("f", "file v2")
}

func TestOptOutKeepsOthersLinks(t *testing.T) {
	h := newLinkHub(t)
	a, off := h.box("a"), h.box("off")
	a.write("f", "data")
	a.link("l", "f")
	a.sync()
	off.sync() // on: has a real link
	off.wantLink("l", "f")
	off.plain = true // then symlinks = false
	off.link("mine", "f")
	off.sync()
	off.write("more", "m")
	off.sync()
	a.sync()
	a.wantLink("l", "f")
	a.wantGone("mine")
	a.wantGone("mine" + sfx)
	off.wantLink("l", "f")
}

func TestLinkSubpathMount(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("sub/f", "data")
	a.write("top", "top")
	a.link("sub/l", "f")
	a.link("sub/out", "../top") // fine for the whole share, not for the subpath
	a.sync()
	b.subpath = "sub"
	b.sync()
	b.wantLink("l", "f")
	b.wantFile("out"+sfx, stub("../top"))
	b.link("new", "f")
	b.sync()
	a.sync()
	a.wantLink("sub/new", "f")
	a.wantLink("sub/out", "../top")
	stable(h, a, b)
}

func TestNoLinkPrivilegeKeepsStub(t *testing.T) {
	h := newLinkHub(t)
	a, w := h.box("a"), h.box("win")
	a.write("f", "data")
	a.link("l", "f")
	a.sync()
	symlink = func(string, string) error { return errors.New("privilege not held") }
	defer func() { symlink = os.Symlink }()
	w.sync()
	w.wantFile("l"+sfx, stub("f"))
	w.write("g", "g")
	w.sync()
	symlink = os.Symlink
	a.sync()
	a.wantLink("l", "f")
	a.wantGone("l" + sfx)
}

func TestLinkRestoreAndDeploy(t *testing.T) {
	h := newLinkHub(t)
	a := h.box("a")
	a.write("f", "one")
	a.write("d/x", "x")
	a.link("l", "f")
	a.sync()
	v1 := a.base
	a.rm("l")
	a.write("l", "now a file")
	a.rm("d")
	a.sync()
	a.link("d", "f")
	a.sync()
	v2 := a.base
	ig, _ := LoadIgnore(a.root)
	guard, _ := secret.New(nil)

	// An uncommitted retarget survives a restore as a conflict link.
	if _, err := Restore(a.c, a.root, "s", "", "", v1, "", "a", 7, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	a.wantLink("l", "f")
	a.wantFile("d/x", "x")

	if _, err := Deploy(a.c, a.root, "s", "", "", v2, "h", 1, ig, guard); err != nil {
		t.Fatal(err)
	}
	a.wantLink("d", "f")
	a.wantFile("l", "now a file")
	a.wantFile("f", "one")

	if _, err := Deploy(a.c, a.root, "s", "", "", v1, "h", 1, ig, guard); err != nil {
		t.Fatal(err)
	}
	a.link("l", "d/x") // not committed
	if _, err := Restore(a.c, a.root, "s", "", "", v1, "l", "a", 8, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	a.wantLink("l", "f")
	a.wantLink("l.conflict-a-8", "d/x")

	// An unsyncable link in the way stops the restore before anything changes.
	outside := t.TempDir()
	a.rm("d")
	a.link("d", filepath.ToSlash(outside))
	a.write("f", "uncommitted")
	if _, err := Deploy(a.c, a.root, "s", "", "", v1, "h", 1, ig, guard); err == nil || !strings.Contains(err.Error(), "Recommended") {
		t.Fatalf("err = %v", err)
	}
	a.wantFile("f", "uncommitted")
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("restore wrote through a link")
	}
}

// The secret guard applies to the link's own path on send and on receive.
func TestGuardedLinkPathIsNeitherSentNorCreated(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("f", "data")
	a.link("private", "f")
	a.link("id_rsa", "f")
	a.sync()
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New([]string{"private"})
	if _, err := Pull(b.c, b.root, "s", "", "", "b", 1, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
	b.wantGone("private")
	b.wantFile("private"+sfx, stub("f"))
	b.wantGone("id_rsa")
	b.wantGone("id_rsa" + sfx) // never left box a
}

// A box without link privilege on Windows reports another mode for the stub
// than a box holding the link computes. Neither side may churn over it.
func TestStubModeDoesNotPingPong(t *testing.T) {
	h := newLinkHub(t)
	a, win := h.box("a"), h.box("win")
	win.plain = true
	a.write("f", "data")
	a.write("g", "g")
	a.sync()
	win.sync()
	// The stub reaches the hub with mode 0666 first.
	win.write("l"+sfx, stub("f"))
	if err := os.Chmod(diskPath(win.root, "l"+sfx), 0o666); err != nil {
		t.Fatal(err)
	}
	win.sync()
	hubMode := func() uint32 {
		m, err := fetchManifest(a.c, h.head(a.c))
		if err != nil {
			t.Fatal(err)
		}
		return indexEntries(m)["l"+sfx].Mode
	}
	if got := hubMode(); got != 0o666 {
		t.Fatalf("hub mode = %o, the case under test needs 666", got)
	}
	stable(h, a, win)
	a.wantLink("l", "f")
	if got := hubMode(); got != 0o666 {
		t.Fatalf("hub mode churned to %o", got)
	}
	a.link("l", "g")
	if pr := a.sync(); len(pr.Conflicts) != 0 {
		t.Fatalf("mode difference made a conflict: %v", pr.Conflicts)
	}
	win.sync()
	win.wantFile("l"+sfx, stub("g"))
}
