package syncer

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/secret"
)

// Companion to the locally-excluded-file preserve case: a path that's genuinely
// gone from disk (no .devignore rule hides it — the user just deleted it) must
// still delete on push. The carry-forward fix for excluded paths must not make
// real deletes un-deletable.
func TestPushRealDeletePropagates(t *testing.T) {
	db, _ := meta.Open(":memory:")
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	defer srv.Close()
	guard, _ := secret.New(nil)
	igEmpty, _ := LoadIgnore(t.TempDir())

	A := joinDevice(t, db, srv.URL, "alice")
	B := joinDevice(t, db, srv.URL, "bob")
	if err := A.Publish("s"); err != nil {
		t.Fatal(err)
	}

	rootA := t.TempDir()
	writeFile(t, rootA, "data.bin", "precious\n")
	writeFile(t, rootA, "app.txt", "x\n")
	snapA, _, err := Sync(A, rootA, "s", "", "", "alice", 1, igEmpty, guard, nil)
	if err != nil {
		t.Fatalf("A sync: %v", err)
	}

	// B mounts the whole share (no exclude), then genuinely deletes data.bin.
	rootB := t.TempDir()
	baseB, _, err := Sync(B, rootB, "s", "", "", "bob", 2, igEmpty, guard, nil)
	if err != nil {
		t.Fatalf("B initial sync: %v", err)
	}
	if err := os.Remove(filepath.Join(rootB, "data.bin")); err != nil {
		t.Fatalf("B delete: %v", err)
	}
	if _, _, err := Sync(B, rootB, "s", "", baseB, "bob", 3, igEmpty, guard, nil); err != nil {
		t.Fatalf("B sync after delete: %v", err)
	}

	// A pulls: the real delete must land, unlike the excluded-file case.
	pr, err := Pull(A, rootA, "s", "", snapA, "alice", 4, igEmpty, guard, nil)
	if err != nil {
		t.Fatalf("A pull: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootA, "data.bin")); !os.IsNotExist(err) {
		t.Fatalf("B's genuine delete did not propagate to A: deleted=%v", pr.Deleted)
	}
}
