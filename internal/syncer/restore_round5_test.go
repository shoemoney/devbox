package syncer

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// inject makes a hand-made snapshot the head, past the hub's own checks, as a
// share written before those checks (or a broken hub) can hold it.
func inject(t *testing.T, b *box, edit func([]manifest.Entry) []manifest.Entry) string {
	t.Helper()
	id := publish(t, b, edit)
	m, err := fetchManifest(b.c, id)
	if err != nil {
		t.Fatal(err)
	}
	var chunks []meta.ChunkRef
	for _, e := range m.Entries {
		for _, c := range e.Chunks {
			chunks = append(chunks, meta.ChunkRef{Hash: c})
		}
	}
	res, err := b.h.db.AcceptSnapshot(meta.Snapshot{ID: id, Share: "s", ParentID: b.base, ManifestHash: id, DeviceID: "evil", CreatedAt: 1}, chunks)
	if err != nil || res.Conflict {
		t.Fatal(err, res.Conflict)
	}
	return id
}

var hostile = []string{
	".devbox/hooks/post-pull", "a/.DevBox./x", ".DEVBOX/hooks/post-push", "a/.devbox /y",
	"../escape", "/abs", "a//b", "./c", "", ".devbox.devboxlink", ".devbox-tmp-1",
}

// plant adds every hostile path (and one good one) beside what b holds.
func plant(t *testing.T, b *box) string {
	return inject(t, b, func(es []manifest.Entry) []manifest.Entry {
		x := es[0]
		for _, p := range append([]string{"good"}, hostile...) {
			x.Path, x.Mode = p, 0o755
			es = append(es, x)
		}
		return es
	})
}

func headPaths(t *testing.T, b *box) []string {
	t.Helper()
	m, err := fetchManifest(b.c, b.h.head(b.c))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range m.Entries {
		out = append(out, e.Path)
	}
	sort.Strings(out)
	return out
}

func wantNoHostile(t *testing.T, root string) {
	t.Helper()
	for _, p := range []string{".devbox/hooks/post-pull", "a/.DevBox./x", ".DEVBOX", "a/.devbox ", "a/b", "c", ".devbox.devboxlink", ".devbox-tmp-1", "../escape"} {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
			t.Errorf("hostile path %q was written", p)
		}
	}
}

func wantAllHostile(t *testing.T, b *box) {
	t.Helper()
	have := headPaths(t, b)
	for _, p := range hostile {
		if !slices.Contains(have, p) {
			t.Errorf("%q was deleted from the hub", p)
		}
	}
}

// A share holding paths no box may write keeps syncing everything else, never
// turns them into deletions, and says which they are.
func TestHostilePathsAreSkippedNotWrittenNotDeleted(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "v1\n")
	alice.sync()
	bob.sync()
	plant(t, alice)
	pr := bob.sync()
	wantNoHostile(t, bob.root)
	bob.wantFile("good", "v1\n")
	for _, p := range hostile {
		if !slices.Contains(pr.Skipped, p) {
			t.Errorf("%q not reported, skipped = %q", p, pr.Skipped)
		}
	}
	bob.write("bob.txt", "b\n")
	bob.sync()
	wantAllHostile(t, bob)
}

func TestHostilePathsAreSkippedByDeployAndRestore(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	bad := plant(t, alice)
	bob := h.box("bob")
	bob.sync()
	for name, run := range map[string]func() ([]string, error){
		"deploy": func() ([]string, error) {
			c := h.box("carol")
			res, err := Deploy(c.c, c.root, "s", "", "", bad, "carol", 5, mustIgnore(t, c.root), newGuard(t))
			wantNoHostile(t, c.root)
			return res.Skipped, err
		},
		"restore": func() ([]string, error) {
			res, err := Restore(bob.c, bob.root, "s", "", bob.base, bad, "", "bob", 6, mustIgnore(t, bob.root), newGuard(t), nil)
			wantNoHostile(t, bob.root)
			return res.Skipped, err
		},
	} {
		skipped, err := run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Contains(skipped, ".devbox/hooks/post-pull") || !slices.Contains(skipped, "../escape") {
			t.Errorf("%s: skipped = %q", name, skipped)
		}
	}
	wantAllHostile(t, bob)
}

// The hub refuses new bad entries, and only new ones.
func TestHubRefusesNewBadEntries(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	push := func(edit func(manifest.Entry) []manifest.Entry) error {
		t.Helper()
		head := h.head(alice.c)
		alice.base = head
		id := publish(t, alice, func(es []manifest.Entry) []manifest.Entry {
			x := es[0]
			x.Path = "tmp"
			return append(es, edit(x)...)
		})
		m, _ := fetchManifest(alice.c, id)
		var refs []proto.ChunkRef
		for _, e := range m.Entries {
			for _, c := range e.Chunks {
				refs = append(refs, proto.ChunkRef{Hash: c})
			}
		}
		_, err := alice.c.Push(proto.PushRequest{Share: "s", Parent: head, ManifestHash: id, Chunks: refs})
		return err
	}
	named := func(paths ...string) func(manifest.Entry) []manifest.Entry {
		return func(x manifest.Entry) (out []manifest.Entry) {
			for _, p := range paths {
				x.Path = p
				out = append(out, x)
			}
			return out
		}
	}
	for _, p := range hostile {
		if push(named(p)) == nil {
			t.Errorf("new path %q accepted", p)
		}
	}
	if push(named("dup", "dup")) == nil {
		t.Error("duplicate path accepted")
	}
	if push(named("x", "x/y")) == nil || push(named("a.txt/y")) == nil {
		t.Error("file and folder of one name accepted")
	}
	for _, mode := range []uint32{0o4755, uint32(os.ModeSetuid) | 0o755, uint32(os.ModeSetgid) | 0o755, uint32(os.ModeSticky) | 0o755} {
		if push(func(x manifest.Entry) []manifest.Entry { x.Mode = mode; return []manifest.Entry{x} }) == nil {
			t.Errorf("mode %o accepted", mode)
		}
	}
	for _, ok := range [][]string{{`a\b`, "con", "trailing. ", "q?*"}, {"N", "n"}, {"l.devboxlink", "l/y"}} {
		if err := push(named(ok...)); err != nil {
			t.Errorf("legal names %q refused: %v", ok, err)
		}
	}
	// What the share already holds does not block later pushes.
	alice.base = h.head(alice.c)
	plant(t, alice)
	if err := push(named("after")); err != nil {
		t.Errorf("push on an old share refused: %v", err)
	}
}

func TestManifestModesKeepOnlyPermissionBits(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "v1\n")
	alice.sync()
	bob.sync()
	bad := inject(t, alice, func(es []manifest.Entry) []manifest.Entry {
		x := es[0]
		x.Path, x.Mode = "suid", uint32(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)|0o755
		return append(es, x)
	})
	bob.sync()
	carol := h.box("carol")
	if err := carol.deploy(bad); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*box{bob, carol} {
		info, err := os.Lstat(filepath.Join(b.root, "suid"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s: mode = %v", b.name, info.Mode())
		}
	}
}

// A folder the apply replaced comes back as a folder, and nothing is written
// through the link or over the file that took its place.
func TestRollbackRestoresAReplacedFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	for _, kind := range []string{"link", "file"} {
		h := newLinkHub(t)
		alice := h.box("alice")
		alice.write("other/a.txt", "other\n")
		alice.write("ro/keep", "k\n")
		if kind == "link" {
			alice.link("dir", "other")
		} else {
			alice.write("dir", "a file\n")
		}
		alice.sync()
		v1 := alice.base
		os.Remove(diskPath(alice.root, "dir"))
		alice.write("dir/a.txt", "mine\n")
		alice.write("ro/old", "old\n")
		alice.sync()
		ro := diskPath(alice.root, "ro")
		os.Chmod(ro, 0o555) // the last removal fails
		err := alice.deploy(v1)
		os.Chmod(ro, 0o755)
		if err == nil || strings.Contains(err.Error(), "putting the old files back failed") {
			t.Fatalf("%s: err = %v", kind, err)
		}
		if info, err := os.Lstat(diskPath(alice.root, "dir")); err != nil || !info.IsDir() {
			t.Fatalf("%s: dir is %v, %v", kind, info, err)
		}
		wantTree(t, tree(t, alice.root), map[string]string{"dir/a.txt": "mine\n", "other/a.txt": "other\n", "ro/keep": "k\n", "ro/old": "old\n"})
	}
}

// failSecondWrite makes the apply fail after it has written one file.
func failSecondWrite(t *testing.T, then func()) {
	n := 0
	beforeWrite = func() error {
		if n++; n < 2 {
			return nil
		}
		then()
		return os.ErrPermission
	}
	t.Cleanup(func() { beforeWrite = func() error { return nil } })
}

func twoVersions(t *testing.T) (*linkHub, *box, string) {
	t.Helper()
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a/f", "a1\n")
	alice.write("b", "b1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a/f", "a2\n")
	alice.write("b", "b2\n")
	alice.sync()
	return h, alice, v1
}

func TestCleanRollbackLeavesNoConflictCopies(t *testing.T) {
	_, alice, v1 := twoVersions(t)
	alice.write("b", "unsynced\n")
	failSecondWrite(t, func() {})
	if err := alice.deploy(v1); err == nil {
		t.Fatal("want failure")
	}
	wantTree(t, tree(t, alice.root), map[string]string{"a/f": "a2\n", "b": "unsynced\n"})
}

func TestFailedRollbackKeepsItsStagingFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	_, alice, v1 := twoVersions(t)
	dir := diskPath(alice.root, "a")
	failSecondWrite(t, func() { os.Chmod(dir, 0o555) })
	err := alice.deploy(v1)
	os.Chmod(dir, 0o755)
	if err == nil || !strings.Contains(err.Error(), "putting the old files back failed") {
		t.Fatalf("err = %v", err)
	}
	holds := func() string {
		found, _ := filepath.Glob(filepath.Join(alice.root, ".devbox", "*", "undo-*"))
		for _, f := range found {
			if b, _ := os.ReadFile(f); string(b) == "a2\n" && strings.Contains(err.Error(), filepath.Dir(f)) {
				return f
			}
		}
		return ""
	}
	if holds() == "" {
		t.Fatalf("the folder the error names does not hold the old file: %v", err)
	}
	beforeWrite = func() error { return nil }
	if err2 := alice.deploy(v1); err2 != nil {
		t.Fatal(err2)
	}
	if holds() == "" {
		t.Fatal("the next run removed the only other copy")
	}
}

// What a restore applied is taken into account before the next pull records its
// own changes, or an edit back to the old content is silently overwritten.
func TestPullAfterRestoreKeepsAnEditBackToTheBase(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "v0\n")
	alice.sync()
	v0 := alice.base
	alice.write("a.txt", "v1\n")
	alice.sync()
	bob.sync()
	bob.restore(v0, "") // bob's saved base stays at v1
	bob.write("a.txt", "v1\n")
	alice.sync()
	alice.write("a.txt", "v2\n")
	alice.sync()
	bob.sync()
	if !inHistory(t, bob, "v1\n") && !slices.Contains(values(tree(t, bob.root)), "v1\n") {
		t.Fatalf("bob's edit is gone: %v", tree(t, bob.root))
	}
	found := false
	for p, c := range tree(t, bob.root) {
		found = found || (strings.Contains(p, ".conflict-") && c == "v1\n")
	}
	if !found {
		t.Fatalf("no conflict copy of bob's edit: %v", tree(t, bob.root))
	}
}

func values(m map[string]string) (out []string) {
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func mustIgnore(t *testing.T, root string) *ignore.Matcher {
	t.Helper()
	ig, err := LoadIgnore(root)
	if err != nil {
		t.Fatal(err)
	}
	return ig
}

// A file and a folder of one name already on the hub cannot both be placed here.
// Neither may be dropped by this box's next push.
func TestClashAlreadyOnTheHubIsNotTurnedIntoADeletion(t *testing.T) {
	for _, order := range []string{"file first", "folder first"} {
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		alice.write("x", "file\n")
		alice.write("d/y", "inside\n")
		alice.sync()
		bob.sync()
		inject(t, alice, func(es []manifest.Entry) []manifest.Entry {
			e := es[0]
			if order == "file first" {
				e.Path = "x/inner"
			} else {
				e.Path = "d"
			}
			return append(es, e)
		})
		want := headPaths(t, bob)
		bob.sync()
		bob.write("other", "o\n")
		bob.sync()
		have := headPaths(t, bob)
		for _, p := range want {
			if !slices.Contains(have, p) {
				t.Errorf("%s: %q was deleted from the hub: %q", order, p, have)
			}
		}
		if !slices.Contains(have, "other") {
			t.Errorf("%s: the rest stopped syncing", order)
		}
	}
}

// Only devbox's own conflict copies stay through a deploy, not any file that
// happens to have ".conflict-" in its name. Unchanged files are not "written".
func TestDeployConflictNamesAndCounts(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	mine := "notes.conflict-review.txt"
	alice.write(mine, "not a copy\n")
	res, err := Deploy(alice.c, alice.root, "s", "", v1, v1, "alice", 7, mustIgnore(t, alice.root), newGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	if res.Written != 0 {
		t.Errorf("written = %d for an unchanged tree", res.Written)
	}
	if _, err := os.Lstat(filepath.Join(alice.root, mine)); err == nil {
		t.Errorf("%s was left in place as if devbox had made it", mine)
	}
	if !slices.Contains(values(tree(t, alice.root)), "not a copy\n") {
		t.Errorf("its bytes are gone: %v", tree(t, alice.root))
	}
}
