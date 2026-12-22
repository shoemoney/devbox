package syncer

// A pull that stops partway must not leave changes that a later push takes for
// the user's own. The dangerous moment is the hub returning to the snapshot the
// box still records as its base.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/pkg/proto"
)

// revert makes an earlier snapshot the head again.
func (h *linkHub) revert(b *box, snapshot string) {
	t := h.t
	t.Helper()
	m, err := fetchManifest(b.c, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var refs []proto.ChunkRef
	seen := map[string]bool{}
	for _, e := range m.Entries {
		for _, c := range e.Chunks {
			if !seen[c] {
				seen[c] = true
				refs = append(refs, proto.ChunkRef{Hash: c})
			}
		}
	}
	res, err := b.c.Push(proto.PushRequest{Share: "s", Parent: h.head(b.c), ManifestHash: snapshot, Chunks: refs})
	if err != nil || res.Conflict {
		t.Fatal(res, err)
	}
}

func (b *box) pullFails() {
	t := b.h.t
	t.Helper()
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	if _, err := Pull(b.c, b.root, "s", "", b.base, b.name, 1, ig, guard, nil); err == nil {
		t.Fatal("the pull was meant to fail")
	}
}

// failChunks breaks every chunk download after the manifests were read.
func failChunks(h *linkHub, content string) {
	hash := manifestHash(content)
	h.fail = func(r *http.Request) bool { return strings.Contains(r.URL.Path, hash) }
}

func TestDeletionFromAFailedPullIsNotPushed(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("a-gone", "keep me")
	a.write("changed", "v1")
	a.sync()
	b.sync()
	old := b.base
	a.rm("a-gone")
	a.write("changed", "v2")
	a.write("z-new", "never arrives")
	a.sync()
	failChunks(h, "never arrives")
	b.pullFails()
	b.wantGone("a-gone") // the deletion was applied before the failure
	h.fail = nil
	h.revert(a, old)
	b.sync()
	if !b.headPaths()["a-gone"] {
		t.Fatal("the failed pull's deletion reached the hub")
	}
	b.wantFile("a-gone", "keep me")
	b.wantFile("changed", "v1")
}

func TestWritesFromAnUnrecordedPullAreNotPushed(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("changed", "v1")
	a.sync()
	b.sync()
	old := b.base
	a.write("changed", "v2")
	a.write("added", "from a")
	a.sync()
	b.sync()
	b.base = old // killed before the base was saved
	h.revert(a, old)
	head := h.head(a.c)
	b.sync()
	if h.head(a.c) != head {
		t.Fatalf("an applied pull was pushed as local edits: %v", b.headPaths())
	}
	b.wantGone("added")
	b.wantFile("changed", "v1")
}

// Edits the user makes after a failed pull are still theirs.
func TestEditsAfterAFailedPullAreKept(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("changed", "v1")
	a.write("a-gone", "old")
	a.sync()
	b.sync()
	a.write("changed", "v2")
	a.rm("a-gone")
	a.write("z-new", "never arrives")
	a.sync()
	failChunks(h, "never arrives")
	b.pullFails()
	h.fail = nil
	b.write("changed", "mine")
	b.write("a-gone", "recreated by the user")
	b.sync()
	a.sync()
	a.wantFile("a-gone", "recreated by the user")
	// Both changed it: the hub's stays, the local edit survives beside it.
	b.wantFile("changed", "v2")
	found := false
	for p := range b.headPaths() {
		if strings.HasPrefix(p, "changed.conflict-") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the edit was lost: %v", b.headPaths())
	}
}

func manifestHash(content string) string { return chunk.Hash([]byte(content)) }

// A withheld mark is state too: it may only go once the saved base moved on.
func TestWithheldMarkSurvivesAnUnrecordedPull(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("seed", "x")
	a.sync()
	b.syncGuard("private*")
	a.write("private.txt", "A secret")
	a.sync()
	b.syncGuard("private*")
	old := b.base
	a.rm("private.txt")
	a.sync()
	b.syncGuard("private*")
	b.base = old // killed before the base was saved
	h.revert(a, old)
	b.syncGuard("private*")
	if !b.headPaths()["private.txt"] {
		t.Fatal("a guarded file the box never had was deleted from the hub")
	}
}

// The unrecorded pull replaced a directory by a link: the files are now behind
// it, and their absence is still not the user's deletion.
func TestDirReplacedByAnUnrecordedPullIsNotDeleted(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("d/x", "keep me")
	a.write("e/seed", "e")
	a.sync()
	b.sync()
	old := b.base
	a.rm("d")
	a.sync()
	a.link("d", "e")
	a.sync()
	b.sync()
	b.wantLink("d", "e")
	b.base = old // killed before the base was saved
	h.revert(a, old)
	b.sync()
	if !b.headPaths()["d/x"] {
		t.Fatal("d/x was deleted from the hub")
	}
	b.wantFile("d/x", "keep me")
}
