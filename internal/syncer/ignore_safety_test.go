package syncer

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/transport"
)

func safetyHub(t *testing.T) []*transport.Client {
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
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	t.Cleanup(srv.Close)
	clients := []*transport.Client{joinDevice(t, db, srv.URL, "a"), joinDevice(t, db, srv.URL, "b"), joinDevice(t, db, srv.URL, "c")}
	if err := clients[0].Publish("s"); err != nil {
		t.Fatal(err)
	}
	return clients
}

// Actual HTTP hub, three independent mounts, fresh matchers on every operation
// (as after a daemon restart). B has no copy; C retains old ignored bytes.
func TestIgnoreVisibilitySafety(t *testing.T) {
	for _, rule := range []string{"sub/.devignore", ".devignore"} {
		t.Run(rule, func(t *testing.T) {
			cs := safetyHub(t)
			roots := []string{t.TempDir(), t.TempDir(), t.TempDir()}
			bases := make([]string, 3)
			push := func(i int, filtered bool) {
				t.Helper()
				ig, err := LoadIgnore(roots[i])
				if err != nil {
					t.Fatal(err)
				}
				if !filtered {
					ig = nil
				}
				r, err := Push(cs[i], roots[i], "s", "", ig, nil, bases[i], nil)
				if err != nil || r.Conflict {
					t.Fatalf("push %d: %+v %v", i, r, err)
				}
				bases[i] = r.Snapshot
			}
			pull := func(i int) {
				t.Helper()
				ig, err := LoadIgnore(roots[i])
				if err != nil {
					t.Fatal(err)
				}
				r, err := Pull(cs[i], roots[i], "s", "", bases[i], "device", 42, ig, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				bases[i] = r.Base
			}
			writeFile(t, roots[0], "sub/notes.txt", "v1")
			push(0, true)
			pull(2) // C already has old bytes.
			writeFile(t, roots[0], rule, "*.txt\n")
			push(0, true)
			pull(1)
			pull(2)
			if _, err := os.Stat(filepath.Join(roots[1], "sub/notes.txt")); !os.IsNotExist(err) {
				t.Fatalf("ignored addition: %v", err)
			}
			// Rule editing races with a peer publishing newer content. Filtering differs
			// between devices, which is supported by local excludes/settings.
			writeFile(t, roots[0], "sub/notes.txt", "v2")
			editor := t.TempDir()
			writeFile(t, editor, "sub/notes.txt", "v2")
			writeFile(t, editor, rule, "*.txt\n")
			edit, err := Push(cs[0], editor, "s", "", nil, nil, bases[0], nil)
			if err != nil || edit.Conflict {
				t.Fatalf("concurrent edit: %+v %v", edit, err)
			}
			bases[0] = edit.Snapshot
			pull(1)
			pull(2)
			// Removing the rule must rehydrate B and replace C's stale canonical copy.
			if err := os.Remove(filepath.Join(roots[0], rule)); err != nil {
				t.Fatal(err)
			}
			push(0, true)
			for _, i := range []int{1, 2} {
				pull(i)
				if got := read(t, roots[i], "sub/notes.txt"); got != "v2" {
					t.Fatalf("device %d=%q", i, got)
				}
				push(i, true)
			}
			// A stale copy is retained as a conflict, never allowed over the newer hub.
			matches, _ := filepath.Glob(filepath.Join(roots[2], "sub/notes.conflict-*.txt"))
			if len(matches) != 1 {
				t.Fatalf("old bytes not preserved: %v", matches)
			}
			if got, err := os.ReadFile(matches[0]); err != nil || string(got) != "v1" {
				t.Fatalf("conflict=%q %v", got, err)
			}
			pull(0)
			if got := read(t, roots[0], "sub/notes.txt"); got != "v2" {
				t.Fatal(got)
			}
		})
	}
}

func TestWithheldPushBeforeRehydration(t *testing.T) {
	cs := safetyHub(t)
	ra, rb := t.TempDir(), t.TempDir()
	writeFile(t, ra, "sub/notes.txt", "current")
	writeFile(t, ra, "sub/.devignore", "*.txt\n")
	p, err := Push(cs[0], ra, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ig, _ := LoadIgnore(rb)
	pr, err := Pull(cs[1], rb, "s", "", "", "b", 1, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(rb, "sub/.devignore")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, rb, "sub/notes.txt", "stale")
	ig, _ = LoadIgnore(rb)
	r, err := Push(cs[1], rb, "s", "", ig, nil, pr.Base, nil)
	if err != nil || r.Conflict {
		t.Fatalf("push: %+v %v", r, err)
	}
	m, err := fetchManifest(cs[0], r.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	original, err := fetchManifest(cs[0], p.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range m.Entries {
		if strings.HasPrefix(e.Path, ".devbox/") {
			t.Fatalf("private metadata uploaded: %s", e.Path)
		}
	}
	if !manifest.SameContent(indexEntries(m)["sub/notes.txt"], indexEntries(original)["sub/notes.txt"]) {
		t.Fatal("unreconciled push changed hub file")
	}
	// No head advancement is needed to reconcile a locally removed rule.
	pr, err = Pull(cs[1], rb, "s", "", r.Snapshot, "b", 2, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, rb, "sub/notes.txt"); got != "current" {
		t.Fatal(got)
	}
}

func TestPullFileDirectoryClashContinues(t *testing.T) {
	cs := safetyHub(t)
	ra, rb := t.TempDir(), t.TempDir()
	writeFile(t, ra, "build/out.txt", "output")
	writeFile(t, ra, "z-last.txt", "arrives")
	p, err := Push(cs[0], ra, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, rb, "build", "local regular file")
	ig, _ := LoadIgnore(rb)
	pr, err := Pull(cs[1], rb, "s", "", "", "b", 1, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Base != p.Snapshot || len(pr.Skipped) != 1 || pr.Skipped[0] != "build/out.txt" {
		t.Fatalf("pull=%+v", pr)
	}
	if got := read(t, rb, "z-last.txt"); got != "arrives" {
		t.Fatal(got)
	}
	if got := read(t, rb, "build"); got != "local regular file" {
		t.Fatal(got)
	}
}

func TestNestedNegationVisibility(t *testing.T) {
	cs := safetyHub(t)
	source, local := t.TempDir(), t.TempDir()
	base := ""
	head := ""
	publish := func(content, rule string) {
		t.Helper()
		writeFile(t, source, ".devignore", "*.txt\n")
		writeFile(t, source, "sub/.devignore", rule)
		writeFile(t, source, "sub/notes.txt", content)
		r, err := Push(cs[0], source, "s", "", nil, nil, head, nil)
		if err != nil || r.Conflict {
			t.Fatalf("publish %+v %v", r, err)
		}
		head = r.Snapshot
	}
	pull := func() {
		t.Helper()
		ig, err := LoadIgnore(local)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Pull(cs[1], local, "s", "", base, "b", 3, ig, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		base = r.Base
	}
	publish("v1", "# hidden\n")
	pull()
	publish("v1", "!notes.txt\n")
	pull()
	if got := read(t, local, "sub/notes.txt"); got != "v1" {
		t.Fatal(got)
	}
	publish("v2", "# negation removed\n")
	pull()
	if got := read(t, local, "sub/notes.txt"); got != "v1" {
		t.Fatal("ignored file changed", got)
	}
	publish("v2", "!notes.txt\n")
	pull()
	if got := read(t, local, "sub/notes.txt"); got != "v2" {
		t.Fatal(got)
	}
	ig, _ := LoadIgnore(local)
	r, err := Push(cs[1], local, "s", "", ig, nil, base, nil)
	if err != nil || r.Conflict {
		t.Fatalf("push %+v %v", r, err)
	}
	remote := t.TempDir()
	ig, _ = LoadIgnore(remote)
	_, err = Pull(cs[2], remote, "s", "", "", "c", 4, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, remote, "sub/notes.txt"); got != "v2" {
		t.Fatal(got)
	}
}

// This same test is also run against origin/main: a root rule round trip must
// leave the same canonical bytes and must not turn a missing copy into deletion.
func TestRootOnlyRuleRoundTripCompatibility(t *testing.T) { ruleRoundTrip(t, ".devignore") }
func TestNestedRuleRoundTrip(t *testing.T)                { ruleRoundTrip(t, "sub/.devignore") }
func ruleRoundTrip(t *testing.T, rule string) {
	cs := safetyHub(t)
	a, b := t.TempDir(), t.TempDir()
	writeFile(t, a, "sub/notes.txt", "original")
	first, err := Push(cs[0], a, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, a, rule, "*.txt\n")
	ig, _ := LoadIgnore(a)
	hidden, err := Push(cs[0], a, "s", "", ig, nil, first.Snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	ig, _ = LoadIgnore(b)
	pr, err := Pull(cs[1], b, "s", "", "", "b", 1, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(a, rule)); err != nil {
		t.Fatal(err)
	}
	ig, _ = LoadIgnore(a)
	visible, err := Push(cs[0], a, "s", "", ig, nil, hidden.Snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	ig, _ = LoadIgnore(b)
	pr, err = Pull(cs[1], b, "s", "", pr.Base, "b", 2, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Deleted) != 1 || pr.Deleted[0] != rule {
		t.Fatalf("unexpected deletions: %v", pr.Deleted)
	}
	if got := read(t, b, "sub/notes.txt"); got != "original" {
		t.Fatal(got)
	}
	ig, _ = LoadIgnore(b)
	p, err := Push(cs[1], b, "s", "", ig, nil, pr.Base, nil)
	if err != nil || p.Conflict {
		t.Fatalf("push %+v %v", p, err)
	}
	ig, _ = LoadIgnore(a)
	pr, err = Pull(cs[0], a, "s", "", visible.Snapshot, "a", 3, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Deleted) != 0 || read(t, a, "sub/notes.txt") != "original" {
		t.Fatalf("data lost: %+v", pr)
	}
}
