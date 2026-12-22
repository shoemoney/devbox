package syncer

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

// staleBoxes sets up alice and bob on one share, bob synced to v1, then alice
// edits, adds and deletes so that bob is behind.
func staleBoxes(t *testing.T) (h *linkHub, alice, bob *box, v1 string) {
	t.Helper()
	h = newLinkHub(t)
	alice, bob = h.box("alice"), h.box("bob")
	alice.write("a.txt", "a-v1\n")
	alice.write("b.txt", "b-v1\n")
	alice.write("gone.txt", "gone\n")
	alice.write("mine.txt", "mine-v1\n")
	alice.sync()
	v1 = alice.base
	alice.write("a.txt", "a-v2\n")
	alice.sync()
	bob.sync()
	alice.write("b.txt", "b-alice\n")
	alice.write("new.txt", "new-alice\n")
	if err := os.Remove(diskPath(alice.root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	alice.sync()
	return h, alice, bob, v1
}

func (b *box) restore(snapshot, only string) {
	t := b.h.t
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	b.h.now++
	if _, err := Restore(b.c, b.root, "s", b.subpath, b.base, snapshot, only, b.name, b.h.now, ig, newGuard(t), nil); err != nil {
		t.Fatalf("%s restore: %v", b.name, err)
	}
}

// files maps the head's paths to their content as a brand new box sees them.
func (h *linkHub) files() map[string]string {
	h.boxes++
	h.t.Helper()
	probe := h.box("probe" + string(rune('a'+h.boxes)))
	probe.sync()
	return tree(h.t, probe.root)
}

func TestRestoreOnStaleBoxChangesOnlyThatPath(t *testing.T) {
	h, _, bob, v1 := staleBoxes(t)
	bob.write("mine.txt", "mine-unsynced\n")
	bob.restore(v1, "a.txt")

	wantTree(t, h.files(), map[string]string{
		"a.txt": "a-v1\n", "b.txt": "b-alice\n", "new.txt": "new-alice\n", "mine.txt": "mine-v1\n",
	})
	// bob's own unsynced edit is still there, and reaches the hub on its next sync.
	bob.sync()
	wantTree(t, h.files(), map[string]string{
		"a.txt": "a-v1\n", "b.txt": "b-alice\n", "new.txt": "new-alice\n", "mine.txt": "mine-unsynced\n",
	})
	wantTree(t, tree(t, bob.root), h.files())
}

func TestRestoreOnStaleBoxWholeShare(t *testing.T) {
	h, _, bob, v1 := staleBoxes(t)
	bob.write("mine.txt", "mine-unsynced\n")
	bob.write("draft.txt", "draft\n")
	bob.restore(v1, "")

	want := map[string]string{"a.txt": "a-v1\n", "b.txt": "b-v1\n", "gone.txt": "gone\n", "mine.txt": "mine-v1\n"}
	wantTree(t, h.files(), want)
	// Only the bytes that exist nowhere in history become conflict copies: bob's
	// stale a.txt was committed, so it gets none.
	var copies []string
	for p, content := range tree(t, bob.root) {
		if strings.Contains(p, ".conflict-") {
			copies = append(copies, content)
		} else if want[p] != content {
			t.Errorf("local %s = %q, want %q", p, content, want[p])
		}
	}
	sort.Strings(copies)
	if !reflect.DeepEqual(copies, []string{"draft\n", "mine-unsynced\n"}) {
		t.Errorf("conflict copies = %q", copies)
	}
	bob.sync()
	wantTree(t, tree(t, bob.root), h.files())
}

func TestRestoreKeepsUnsyncedEditOfRestoredPath(t *testing.T) {
	_, _, bob, v1 := staleBoxes(t)
	bob.write("a.txt", "a-unsynced\n")
	bob.restore(v1, "a.txt")
	bob.sync()
	found := false
	for p, content := range tree(t, bob.root) {
		found = found || (strings.Contains(p, ".conflict-") && content == "a-unsynced\n")
	}
	if got := readFile(t, bob.root, "a.txt"); got != "a-v1\n" || !found {
		t.Fatalf("a.txt = %q, unsynced copy found = %v", got, found)
	}
}

// Another box pushes between the restore reading the head and committing.
func TestRestoreRetriesWhenAPushRaces(t *testing.T) {
	for _, only := range []string{"a.txt", ""} {
		var race atomic.Pointer[func()]
		h := newRaceHub(t, &race)
		alice, bob := h.box("alice"), h.box("bob")
		alice.write("a.txt", "a-v1\n")
		alice.sync()
		v1 := alice.base
		alice.write("a.txt", "a-v2\n")
		alice.sync()
		bob.sync()
		fired := 0
		fn := func() {
			race.Store(nil)
			fired++
			alice.write("racing.txt", "racing\n")
			alice.sync()
		}
		race.Store(&fn)
		bob.restore(v1, only)
		if fired != 1 {
			t.Fatalf("race fired %d times", fired)
		}
		want := map[string]string{"a.txt": "a-v1\n"}
		if only != "" {
			want["racing.txt"] = "racing\n"
		}
		wantTree(t, h.files(), want)
		wantTree(t, tree(t, bob.root), map[string]string{"a.txt": "a-v1\n"})
		bob.sync()
		alice.sync()
		wantTree(t, tree(t, bob.root), h.files())
		wantTree(t, tree(t, alice.root), h.files())
	}
}

func newRaceHub(t *testing.T, race *atomic.Pointer[func()]) *linkHub {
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
	next := hub.NewServer(db, store).Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn := race.Load(); fn != nil && r.URL.Path == proto.PathPush {
			(*fn)()
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &linkHub{t: t, db: db, url: srv.URL, now: 1000}
}

// Head entries this box ignores, or holds back, survive both kinds of restore,
// and its own file at an ignored path is never touched.
func TestRestoreLeavesIgnoredFilesAlone(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "a-v1\n")
	alice.write("local.cfg", "cfg-v1\n")
	alice.sync()
	v1 := alice.base
	bob.write(".devignore", "*.cfg\n*.log\n")
	bob.write("local.cfg", "bob-own-cfg\n")
	bob.sync()
	alice.sync()
	alice.write("a.txt", "a-v2\n")
	alice.write("local.cfg", "cfg-v2\n")
	// alice ignores nothing for logs: write it from a box without the rule.
	if err := os.Remove(diskPath(alice.root, ".devignore")); err != nil {
		t.Fatal(err)
	}
	alice.write("app.log", "log\n")
	alice.sync()

	bob.restore(v1, "local.cfg")
	if got := h.files()["local.cfg"]; got != "cfg-v1\n" {
		t.Errorf("head local.cfg = %q, want cfg-v1", got)
	}
	bob.restore(v1, "")
	files := h.files()
	if files["app.log"] != "log\n" || files["a.txt"] != "a-v1\n" || files["local.cfg"] != "cfg-v1\n" {
		t.Errorf("head = %q", files)
	}
	if got := readFile(t, bob.root, "local.cfg"); got != "bob-own-cfg\n" {
		t.Errorf("bob's ignored file = %q, want it untouched", got)
	}
}

func TestRestoreOnStaleSubpathMount(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	bob.subpath = "sub"
	alice.write("top.txt", "top-v1\n")
	alice.write("sub/a.txt", "a-v1\n")
	alice.sync()
	v1 := alice.base
	bob.sync()
	alice.write("top.txt", "top-v2\n")
	alice.write("sub/a.txt", "a-v2\n")
	alice.write("sub/new.txt", "new\n")
	alice.sync()

	bob.restore(v1, "a.txt")
	wantTree(t, h.files(), map[string]string{"top.txt": "top-v2\n", "sub/a.txt": "a-v1\n", "sub/new.txt": "new\n"})
	bob.restore(v1, "")
	wantTree(t, h.files(), map[string]string{"top.txt": "top-v2\n", "sub/a.txt": "a-v1\n"})
	wantTree(t, tree(t, bob.root), map[string]string{"a.txt": "a-v1\n"})
}

func TestRestoreRefusesFileOverNewerFolder(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("x", "file\n")
	alice.sync()
	v1 := alice.base
	bob.sync()
	if err := os.Remove(diskPath(alice.root, "x")); err != nil {
		t.Fatal(err)
	}
	alice.write("x/y", "newer\n")
	alice.sync()
	head := h.head(alice.c)

	ig, err := LoadIgnore(bob.root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Restore(bob.c, bob.root, "s", "", bob.base, v1, "x", "bob", 1, ig, newGuard(t), nil)
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v", err)
	}
	if h.head(alice.c) != head {
		t.Fatal("head moved on a refused restore")
	}
}

func TestRestoreLinkOnStaleBox(t *testing.T) {
	h := newLinkHub(t)
	alice, bob := h.box("alice"), h.box("bob")
	alice.write("one", "1\n")
	if err := os.Symlink("one", diskPath(alice.root, "l")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	alice.sync()
	v1 := alice.base
	bob.sync()
	if err := os.Remove(diskPath(alice.root, "l")); err != nil {
		t.Fatal(err)
	}
	alice.write("newer", "n\n")
	alice.sync()

	bob.restore(v1, "l") // named as on disk; bob has not pulled the removal
	if got, err := os.Readlink(diskPath(bob.root, "l")); err != nil || got != "one" {
		t.Fatalf("bob link = %q, %v", got, err)
	}
	bob.sync()
	alice.sync()
	if got, err := os.Readlink(diskPath(alice.root, "l")); err != nil || got != "one" {
		t.Fatalf("alice link = %q, %v", got, err)
	}
	wantTree(t, tree(t, alice.root), map[string]string{"one": "1\n", "newer": "n\n"})
	wantTree(t, tree(t, bob.root), map[string]string{"one": "1\n", "newer": "n\n"})
}

// A running daemon syncs the same mount while the restore commits and applies.
func TestRestoreWhileTheMountIsSyncing(t *testing.T) {
	for round := 0; round < 8; round++ {
		only := ""
		if round%2 == 0 {
			only = "f00"
		}
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		for i := 0; i < 20; i++ {
			alice.write(fmt.Sprintf("f%02d", i), "v1\n")
		}
		alice.sync()
		v1 := alice.base
		bob.sync()
		for i := 0; i < 20; i++ {
			alice.write(fmt.Sprintf("f%02d", i), "v2\n")
		}
		alice.write("extra", "e\n")
		alice.sync()

		ig, err := LoadIgnore(bob.root)
		if err != nil {
			t.Fatal(err)
		}
		guard := newGuard(t)
		base := bob.base
		// Bytes that exist only on this box, on a path the restore rewrites or deletes.
		bob.write("draft", "unsynced\n")
		done := make(chan error, 1)
		go func() {
			var err error
			for i := 0; i < 3 && err == nil; i++ {
				var next string
				next, _, err = Sync(bob.c, bob.root, "s", "", base, "bobd", int64(5000+i), ig, guard, nil)
				if movedUnderfoot(err) {
					err = nil // the restore changed a file mid-walk; a daemon retries
				} else if err == nil {
					base = next
				}
			}
			done <- err
		}()
		bob.restore(v1, only)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		// A whole-share restore may move it to a conflict copy, or remove it once
		// the daemon has committed it; a single-path restore must leave it alone.
		if only == "" && !holds(t, bob.root, "unsynced\n") && !inHistory(t, bob, "unsynced\n") {
			t.Fatalf("round %d: the unsynced edit is gone right after the restore", round)
		}
		if only != "" && readFile(t, bob.root, "draft") != "unsynced\n" {
			t.Fatalf("round %d: an edit outside the restored path moved or changed", round)
		}
		if got := readFile(t, bob.root, "f00"); got != "v1\n" {
			t.Fatalf("round %d: local f00 = %q right after the restore", round, got)
		}
		bob.base = base
		bob.sync()
		bob.sync()
		got := h.files()
		if got["f00"] != "v1\n" {
			t.Fatalf("round %d: f00 = %q, want the restored v1", round, got["f00"])
		}
		if only != "" && (got["draft"] != "unsynced\n" || got["f01"] != "v2\n" || got["extra"] != "e\n") {
			t.Fatalf("round %d: other paths changed: %q", round, got)
		}
		if only == "" && got["f18"] != "v1\n" {
			t.Fatalf("round %d: f18 = %q", round, got["f18"])
		}
		wantTree(t, tree(t, bob.root), got)
	}
}

// inHistory reports whether any snapshot of the share holds a file with content.
func inHistory(t *testing.T, b *box, content string) bool {
	t.Helper()
	snaps, err := b.c.Log("s")
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range snaps {
		m, err := fetchManifest(b.c, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range m.Entries {
			if len(e.Chunks) == 1 && e.Chunks[0] == chunk.Hash([]byte(content)) {
				return true
			}
		}
	}
	return false
}
