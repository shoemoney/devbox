package syncer

import "testing"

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
