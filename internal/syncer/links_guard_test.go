package syncer

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/pkg/proto"
)

// syncGuard is sync with this box's own secret patterns.
func (b *box) syncGuard(extra ...string) PullResult {
	t := b.h.t
	t.Helper()
	ig, err := LoadIgnore(b.root)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := secret.New(extra)
	if err != nil {
		t.Fatal(err)
	}
	b.h.now++
	base, pr, err := Sync(b.c, b.root, "s", b.subpath, b.base, b.name, b.h.now, ig, guard, nil)
	if err != nil {
		t.Fatalf("%s sync: %v", b.name, err)
	}
	b.base = base
	return pr
}

func (b *box) headPaths() map[string]bool {
	t := b.h.t
	t.Helper()
	m, err := fetchManifest(b.c, b.h.head(b.c))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for p := range indexEntries(m) {
		out[p] = true
	}
	return out
}

func noConflictCopies(t *testing.T, b *box) {
	t.Helper()
	for p := range b.headPaths() {
		if strings.Contains(p, ".conflict-") {
			t.Fatalf("a conflict copy reached the hub: %s", p)
		}
	}
	entries, err := os.ReadDir(b.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".conflict-") {
			t.Fatalf("conflict copy on %s: %s", b.name, e.Name())
		}
	}
}

// A peer must not be able to move aside a local link this box never synced.
func TestPeerCannotMoveAsideALocalGuardedLink(t *testing.T) {
	links := map[string]string{
		"alias":   ".env",          // guarded target
		".envrc":  "local_secrets", // guarded name
		"private": "local_secrets", // guarded by this box's own pattern
	}
	h := newLinkHub(t)
	evil, b := h.box("evil"), h.box("b")
	evil.plain = true
	evil.write("seed", "x")
	evil.sync()
	b.syncGuard("private")
	for name, target := range links {
		b.link(name, target)
	}
	pushStubs(t, evil, "attacker.conf", "alias", ".envrc", "private")
	for range 3 {
		b.syncGuard("private")
	}
	for name, target := range links {
		b.wantLink(name, target)
	}
	noConflictCopies(t, b)
	for name := range links {
		if !b.headPaths()[name+sfx] {
			t.Fatalf("the peer's %s entry must stay pending on the hub", name)
		}
	}
}

// A guard-blocked file already on disk is never overwritten, moved or uploaded.
func TestPullNeverOverwritesAGuardedFile(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		h := newLinkHub(t)
		a, b := h.box("a"), h.box("b")
		a.write("seed", "x")
		a.sync()
		if !fresh {
			b.syncGuard("private*", "cfg/key")
		}
		for _, p := range []string{"private.txt", "cfg/key"} {
			a.write(p, "A secret")
			b.write(p, "B secret")
		}
		a.sync()
		for range 3 {
			b.syncGuard("private*", "cfg/key")
		}
		b.wantFile("private.txt", "B secret")
		b.wantFile("cfg/key", "B secret")
		noConflictCopies(t, b)
		a.sync()
		a.wantFile("private.txt", "A secret") // and b did not scrub a's copy
		a.wantFile("cfg/key", "A secret")

		// Restore and deploy leave it alone too.
		ig, _ := LoadIgnore(b.root)
		guard, _ := secret.New([]string{"private*", "cfg/key"})
		if _, err := Deploy(b.c, b.root, "s", "", "", a.base, "h", 1, ig, guard); err != nil {
			t.Fatal(err)
		}
		b.wantFile("private.txt", "B secret")
	}
}

// A directory holding a guarded path must not be renamed to a conflict name the
// guard no longer matches.
func TestDirectoryWithGuardedFileIsNotMovedAside(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("cfg", "v1")
	a.sync()
	b.syncGuard("cfg/key")
	b.rm("cfg")
	b.write("cfg/key", "B secret")
	a.write("cfg", "v2")
	a.sync()
	b.syncGuard("cfg/key")
	b.wantFile("cfg/key", "B secret")
	noConflictCopies(t, b)
}

// pushStubs commits link entries directly, as a hostile client would: no client
// side rule applies to what a peer uploads.
func pushStubs(t *testing.T, b *box, target string, names ...string) {
	t.Helper()
	m, err := fetchManifest(b.c, b.h.head(b.c))
	if err != nil {
		t.Fatal(err)
	}
	content := []byte(stub(target))
	hash := chunk.Hash(content)
	for _, n := range names {
		m.Entries = append(m.Entries, manifest.Entry{Path: n + sfx, Mode: 0o644, Size: int64(len(content)), Chunks: []string{hash}})
	}
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
	body, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for h, data := range map[string][]byte{hash: content, m.ID(): body} {
		if err := b.c.PutBlob(h, data); err != nil {
			t.Fatal(err)
		}
	}
	var refs []proto.ChunkRef
	seen := map[string]bool{}
	for _, e := range m.Entries {
		for _, h := range e.Chunks {
			if !seen[h] {
				seen[h] = true
				refs = append(refs, proto.ChunkRef{Hash: h})
			}
		}
	}
	resp, err := b.c.Push(proto.PushRequest{Share: "s", Parent: b.h.head(b.c), ManifestHash: m.ID(), Chunks: refs})
	if err != nil || resp.Conflict {
		t.Fatal(resp, err)
	}
}

// Freeing the path a stub waits for converts it without restarting.
func TestFreedPathConvertsStubWithoutRestart(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.sync()
	b.sync()
	a.link("foo", "x")
	a.sync()
	b.write("foo", "a local file in the way")
	b.sync()
	b.wantFile("foo"+sfx, stub("x"))
	b.sync()
	b.rm("foo")
	b.sync()
	b.sync()
	b.wantLink("foo", "x")
	b.wantGone("foo" + sfx)
}

// A prepared mount keeps its pairs if this version runs again, and a link only
// the hub knows as synced (retargeted to an unsyncable target here) gets a stub.
func TestPrepareDowngradeSurvivesAnotherSyncAndCoversHubOnlyLinks(t *testing.T) {
	h := newLinkHub(t)
	a, b := h.box("a"), h.box("b")
	a.write("x", "x")
	a.write("y", "y")
	a.link("l", "x")
	a.link("unsynced-here", "x")
	a.sync()
	b.sync()
	b.link("unsynced-here", "/etc/hostname")
	b.sync()
	ig, _ := LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	res, err := PrepareDowngrade(b.c, b.root, "s", "", ig, guard)
	if err != nil || len(res.Failed) != 0 || len(res.Ready) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	b.wantFile("unsynced-here"+sfx, stub("x"))
	converted.Delete(b.root + "\x00s\x00") // as after a restart
	b.sync()
	b.wantFile("l"+sfx, stub("x"))
	a.link("l", "y")
	a.sync()
	b.sync()
	b.wantLink("l", "y")
	b.wantFile("l"+sfx, stub("y")) // the pair stays in step
	if _, _, err := UndoDowngrade(b.root, ig, guard); err != nil {
		t.Fatal(err)
	}
	b.wantGone("l" + sfx)
	b.wantLink("l", "y")
}
