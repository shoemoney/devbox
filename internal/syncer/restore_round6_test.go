package syncer

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

func unixPermissions(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs folder permissions that are enforced")
	}
}

// losePush drops the answer to the next push, after the hub committed it.
func (h *linkHub) losePush(then func()) {
	done := false
	h.lose = func(r *http.Request) (bool, func()) {
		if done || r.URL.Path != proto.PathPush {
			return false, nil
		}
		done = true
		return true, then
	}
}

func TestRestoreWithALostAnswerStillFinishes(t *testing.T) {
	for _, moved := range []bool{false, true} {
		_, alice, v1 := twoVersions(t)
		h := alice.h
		bob := h.box("bob")
		bob.sync()
		var after func()
		if moved { // somebody builds on the restored head before bob can ask
			after = func() {
				h.lose = nil
				alice.sync()
				alice.write("later", "later\n")
				alice.sync()
			}
		}
		h.losePush(after)
		if _, err := bob.tryRestore(v1, "", newGuard(t)); err != nil {
			t.Fatalf("moved=%v: %v", moved, err)
		}
		h.lose = nil
		wantTree(t, tree(t, bob.root), map[string]string{"a/f": "a1\n", "b": "b1\n"})
	}
}

// When the hub cannot be asked either, the restore says it does not know and
// keeps what protects this box's own files.
func TestRestoreThatCannotBeConfirmedSaysSo(t *testing.T) {
	_, alice, v1 := twoVersions(t)
	h := alice.h
	h.losePush(func() { h.fail = func(*http.Request) bool { return true } })
	writeFile(t, alice.root, ".devignore", "b\n")
	_, err := alice.tryRestore(v1, "", newGuard(t))
	h.lose, h.fail = nil, nil
	if err == nil || strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "not known") {
		t.Fatalf("err = %v", err)
	}
	w, werr := loadWithheld(alice.root, "s", "")
	if werr != nil || !w["b"] {
		t.Fatalf("the marks were dropped: %v %v", w, werr)
	}
}

func TestFailedRollbackOfADeployStaysPinned(t *testing.T) {
	unixPermissions(t)
	h, alice, v1 := twoVersions(t)
	head := h.head(alice.c)
	dir := diskPath(alice.root, "a")
	failSecondWrite(t, func() { os.Chmod(dir, 0o555) })
	err := alice.deploy(v1)
	os.Chmod(dir, 0o755)
	beforeWrite = func() error { return nil }
	if err == nil || !strings.Contains(err.Error(), "devbox mount") {
		t.Fatalf("err = %v", err)
	}
	if pr := alice.sync(); !pr.Vetoed || h.head(alice.c) != head {
		t.Fatalf("a half-applied deploy was synced: vetoed=%v", pr.Vetoed)
	}
}

// A retried capture that finds a version twice must not reuse a name that
// still holds another one.
func TestStagingNamesAreNeverReused(t *testing.T) {
	for range 40 { // stashEdits walks a map: every order has to hold
		root, staging := t.TempDir(), t.TempDir()
		into := map[string][]edit{}
		for _, v := range []string{"B1", "B2", "B3", "B4"} {
			writeFile(t, root, "a", "A1")
			writeFile(t, root, "b", v)
			if err := stashEdits(root, staging, map[string]bool{"a": true, "b": true}, into); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, v := range append(append([]edit{}, into["a"]...), into["b"]...) {
			data, err := os.ReadFile(v.file)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, string(data))
		}
		if !slices.Equal(got, []string{"A1", "B1", "B2", "B3", "B4"}) {
			t.Fatalf("kept %q", got)
		}
	}
}

// The mount's path is a name, not a pattern.
func TestRecoveryStaysInItsOwnMount(t *testing.T) {
	parent := t.TempDir()
	mine, other := filepath.Join(parent, "p[1]"), filepath.Join(parent, "p1")
	writeFile(t, mine, ".devbox/staging-1/old", "mine")
	writeFile(t, other, ".devbox/staging-2/old", "theirs")
	if err := recoverStaging(mine, "h", 1, newGuard(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, ".devbox", "staging-2", "old")); err != nil {
		t.Error("another mount's staging folder was removed")
	}
	if _, err := os.Stat(filepath.Join(mine, ".devbox", "staging-1")); err == nil {
		t.Error("its own was left")
	}
	if err := recoverStaging(filepath.Join(parent, "p["), "h", 1, newGuard(t)); err != nil {
		t.Error(err)
	}
}

func TestRollbackRemovesTheFoldersTheApplyMade(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("d/sub/f", "deep\n")
	alice.write("z", "z1\n")
	alice.sync()
	v1 := alice.base
	os.RemoveAll(diskPath(alice.root, "d"))
	alice.write("d", "a file\n")
	alice.write("z", "z2\n")
	alice.sync()
	failSecondWrite(t, func() {})
	err := alice.deploy(v1)
	if err == nil || strings.Contains(err.Error(), "putting the old files back failed") {
		t.Fatalf("err = %v", err)
	}
	wantTree(t, tree(t, alice.root), map[string]string{"d": "a file\n", "z": "z2\n"})
}

// A folder under another mount cannot be hard linked into staging or renamed back.
func TestRollbackAcrossFilesystems(t *testing.T) {
	root := t.TempDir()
	staging, err := os.MkdirTemp("/dev/shm", "devbox-test-*")
	if err != nil {
		t.Skip("no second filesystem")
	}
	defer os.RemoveAll(staging)
	writeFile(t, root, "f", "old")
	if err := os.Link(filepath.Join(root, "f"), filepath.Join(staging, "probe")); err == nil {
		t.Skip("same filesystem")
	}
	undo := &undoLog{root: root, staging: staging}
	if err := undo.keep("f"); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(root, "f"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := undo.rollback(); err != nil {
		t.Fatal(err)
	}
	wantTree(t, tree(t, root), map[string]string{"f": "old"})
}

func TestUnreadablePinStopsSync(t *testing.T) {
	_, alice, _ := twoVersions(t)
	if err := os.MkdirAll(pinPath(alice.root, "s", ""), 0o755); err != nil {
		t.Fatal(err)
	}
	alice.write("b", "edited\n")
	ig := mustIgnore(t, alice.root)
	if _, err := Pull(alice.c, alice.root, "s", "", alice.base, "alice", 1, ig, newGuard(t), nil); err == nil {
		t.Error("pull went on")
	}
	if res, err := Push(alice.c, alice.root, "s", "", ig, newGuard(t), alice.base, nil); err == nil {
		t.Errorf("push went on: %+v", res)
	}
}

func TestRestoreNeedsToBeAbleToWriteBeforeTheHubMoves(t *testing.T) {
	unixPermissions(t)
	for _, only := range []string{"", "a/f"} {
		h, alice, v1 := twoVersions(t)
		head := h.head(alice.c)
		dir := diskPath(alice.root, "a")
		os.Chmod(dir, 0o555)
		_, err := alice.tryRestore(v1, only, newGuard(t))
		os.Chmod(dir, 0o755)
		if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("only=%q: err = %v", only, err)
		}
		if h.head(alice.c) != head {
			t.Errorf("only=%q: the hub moved although this box cannot apply it", only)
		}
	}
}

func TestJournalComparesPermissions(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".devbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	at := func(mode uint32) map[string]manifest.Entry {
		return map[string]manifest.Entry{"x": {Path: "x", Mode: mode, Size: 1, Chunks: []string{"c"}}}
	}
	finish, _, err := beginApply(root, "s", "", "b", at(0o644), at(0o755))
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
	base := at(0o644)
	j.rebase(base, at(0o755), func(string) bool { return false })
	if base["x"].Mode != 0o755 {
		t.Fatalf("base mode = %o: the applied mode would be pushed as an edit", base["x"].Mode)
	}
}

func TestStubThatCannotBeRemovedStaysPending(t *testing.T) {
	unixPermissions(t)
	root := t.TempDir()
	content := manifest.EncodeLink("f")
	writeFile(t, root, "d/l"+manifest.LinkSuffix, string(content))
	dir := diskPath(root, "d")
	for _, linked := range []bool{true, false} {
		os.Remove(filepath.Join(dir, "l"))
		if linked {
			if err := os.Symlink("f", filepath.Join(dir, "l")); err != nil {
				t.Skip(err)
			}
		}
		e := manifest.Entry{Path: "d/l" + manifest.LinkSuffix, Size: int64(len(content)), Chunks: []string{chunk.Hash(content)}}
		if !linked {
			continue // the link could not be made in a read-only folder anyway
		}
		ig, _ := ignore.Load(root, nil)
		os.Chmod(dir, 0o555)
		waiting := newLinkRules(ig, newGuard(t)).convertStubs(root, []manifest.Entry{e})
		os.Chmod(dir, 0o755)
		if len(waiting) != 1 {
			t.Fatal("the stub is forgotten although it is still there")
		}
	}
}

// Link names go into commands people paste.
func TestPrintedCommandsQuoteNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell commands")
	}
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	name := "l'; touch OWNED; #"
	alice.write(name+"/inner", "i\n")
	alice.sync()
	bob.write("data/x", "x\n")
	bob.link(name, "data")
	d, err := PrepareDowngrade(bob.c, bob.root, "s", "", mustIgnore(t, bob.root), newGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(d.Failed, "\n")
	if strings.Contains(all, "rm "+name) || strings.Contains(all, "> '"+name) || !strings.Contains(all, "cd '"+bob.root+"' && ") || !strings.Contains(all, `rm -- 'l'\''; touch OWNED; #'`) {
		t.Fatalf("unquoted: %s", all)
	}
}

// A stub is only written from bytes that are what the manifest names.
func TestDowngradeStubsAreVerified(t *testing.T) {
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("f", "f\n")
	alice.sync()
	content := manifest.EncodeLink("f")
	if err := alice.c.PutBlob(chunk.Hash(content), content); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f", diskPath(alice.root, "l")); err != nil {
		t.Skip(err)
	}
	bad := manifest.Entry{Path: "l" + manifest.LinkSuffix, Size: int64(len(content)) + 1, Chunks: []string{chunk.Hash(content)}}
	want := map[string][]byte{}
	if err := stubsFrom(alice.c, alice.root, []manifest.Entry{bad}, nil, want); err == nil || len(want) != 0 {
		t.Fatalf("accepted a stub of the wrong size: %v %v", want, err)
	}
}

func TestWindowsSpellingsOfDevboxAreRefusedEverywhere(t *testing.T) {
	for _, p := range []string{"DEVBOX~1/hooks/post-pull", `.devbox\hooks\post-pull`, `a\..\..\x`, `sub\.DEVBOX.\x`} {
		if ignore.CheckPath(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
	for _, p := range []string{`a\b`, "devbox~notes", `..\`[:2] + "x"} {
		if err := ignore.CheckPath(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
}

// A link this box ignores is still one the old release writes through.
func TestDowngradeSeesIgnoredLinks(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("assets/logo", "l\n")
	alice.write("deep/dir/f", "f\n")
	alice.sync()
	bob.write(".devignore", "*.devboxlink\nhidden\n")
	bob.write("data/x", "x\n")
	bob.link("assets", "data")
	bob.write("deep/x", "x")
	os.RemoveAll(diskPath(bob.root, "deep"))
	if err := os.Symlink(t.TempDir(), diskPath(bob.root, "deep")); err != nil {
		t.Skip(err)
	}
	d, err := PrepareDowngrade(bob.c, bob.root, "s", "", mustIgnore(t, bob.root), newGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(d.Failed, "\n")
	if !strings.Contains(all, "assets:") || !strings.Contains(all, "deep:") {
		t.Fatalf("not refused: %+v", d)
	}
}

// The pre-push hook sees the head the restore is really built on.
func TestRestoreHookRunsAgainWhenTheHeadMoves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	_, alice, v1 := twoVersions(t)
	h := alice.h
	bob := h.box("bob")
	bob.sync()
	seen := filepath.Join(t.TempDir(), "seen")
	writeFile(t, bob.root, ".devbox/hooks/pre-push", "#!/bin/sh\necho \"$DEVBOX_SNAPSHOT\" >>"+seen+"\n")
	os.Chmod(diskPath(bob.root, ".devbox/hooks/pre-push"), 0o755)
	moved := false
	h.fail = func(r *http.Request) bool {
		// Someone pushes between the hook's approval and the restore.
		if !moved && r.URL.Path == proto.PathHead && fileExists(seen) {
			moved = true
			alice.write("new", "new\n")
			alice.sync()
		}
		return false
	}
	before := h.head(bob.c)
	_, err := Restore(bob.c, bob.root, "s", "", bob.base, v1, "", "bob", 9, mustIgnore(t, bob.root), newGuard(t), hooks.New(bob.root, "s", "bob", h.url))
	h.fail = nil
	if err != nil {
		t.Fatal(err)
	}
	ran := strings.Fields(string(mustRead(t, seen)))
	if !moved || len(ran) != 2 || ran[0] != before || ran[1] == before {
		t.Fatalf("moved=%v, hook saw %v", moved, ran)
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// What a restore publishes is hub content, even where this box already held it:
// when the hub later goes back, the box must follow and not republish it.
// (Found by the model test.)
func TestRestoreOfContentAlreadyHeldFollowsALaterRevert(t *testing.T) {
	for _, removed := range []bool{false, true} {
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		alice.write("g", "c1\n")
		alice.write("keep", "k\n")
		alice.sync()
		v1 := alice.base
		if removed {
			alice.rm("g")
		} else {
			alice.write("g", "b4\n")
		}
		alice.sync()
		bob.sync()
		if removed { // bob restores the snapshot without g, having removed it too
			v1 = alice.base
			alice.write("g", "b4\n")
			alice.sync()
			bob.sync()
			bob.rm("g")
		} else { // bob already holds what the snapshot holds
			bob.write("g", "c1\n")
		}
		v2 := h.head(alice.c)
		if removed {
			v2 = alice.base
		}
		bob.restore(v1, "")
		alice.restore(v2, "") // somebody takes it back
		bob.sync()
		want := map[string]string{"g": "b4\n", "keep": "k\n"}
		wantTree(t, tree(t, bob.root), want)
		wantTree(t, h.files(), want)
	}
}

// A deploy does not write the stub of a link this box ignores: the next build
// would publish that file as the user's own. And a stub file that is there is
// not listed a second time beside the hub's entry. (Found by the model test.)
func TestStubOfAnIgnoredLink(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a", "a\n")
	alice.link("e", "a")
	alice.sync()
	held := alice.base
	bob.plain = true
	bob.write(".devignore", "/e\n")
	bob.sync()
	manifest.SetSymlinks(false)
	defer manifest.SetSymlinks(true)
	if err := bob.deploy(held); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(diskPath(bob.root, "e"+manifest.LinkSuffix)); err == nil {
		t.Error("the stub of an ignored link was written")
	}
	bob.write("e"+manifest.LinkSuffix, stub("elsewhere"))
	Unpin(bob.root, "s", "")
	bob.sync()
	want := []string{".devignore", "a", "e" + manifest.LinkSuffix}
	if got := headPaths(t, alice); !slices.Equal(got, want) {
		t.Errorf("head = %q", got)
	}
}

// An old share can hold one name as a file and as a folder. A pull must not
// move the folder aside for the file: the next push would delete what the hub
// has inside it. (Found by the model test.)
func TestPullKeepsAFolderTheHubAlsoHoldsAsAFile(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("d", "file\n")
	alice.write("z", "inside\n")
	alice.sync()
	bob.sync()
	bob.rm("d")
	bob.write("d/y", "inside\n") // bob made it a folder
	inject(t, alice, func(es []manifest.Entry) []manifest.Entry {
		byName := map[string]manifest.Entry{}
		for _, e := range es {
			byName[e.Path] = e
		}
		d, y := byName["z"], byName["z"]
		d.Path, y.Path = "d", "d/y"
		return []manifest.Entry{d, y, byName["z"]}
	})
	bob.sync()
	bob.write("other", "o\n")
	bob.sync()
	if got := headPaths(t, bob); !slices.Equal(got, []string{"d", "d/y", "other", "z"}) {
		t.Errorf("head = %q", got)
	}
	bob.wantFile("d/y", "inside\n")
}
