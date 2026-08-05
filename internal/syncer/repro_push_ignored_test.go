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

// Repro for audit finding: device B's device-local exclude drops a shared file
// from the pushed head, and device A's next pull deletes it from disk.
func TestReproPushDropsLocallyExcludedFile(t *testing.T) {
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

	// A publishes data.bin + app.txt.
	writeFile(t, rootA, "data.bin", "precious\n")
	writeFile(t, rootA, "app.txt", "x\n")
	snapA, _, err := Sync(A, rootA, "s", "", "", "alice", 1, igEmpty, guard, nil)
	if err != nil {
		t.Fatalf("A sync: %v", err)
	}

	// B mounts the share with a device-local exclude for data.bin and syncs.
	rootB := t.TempDir()
	igB, err := LoadIgnoreWith(rootB, []string{"data.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Sync(B, rootB, "s", "", "", "bob", 2, igB, guard, nil); err != nil {
		t.Fatalf("B sync: %v", err)
	}

	// A pulls the new head. If push dropped data.bin from the head, A deletes it.
	pr, err := Pull(A, rootA, "s", "", snapA, "alice", 3, igEmpty, guard, nil)
	if err != nil {
		t.Fatalf("A pull: %v", err)
	}
	t.Logf("A pull result: written=%v deleted=%v conflicts=%v", pr.Written, pr.Deleted, pr.Conflicts)
	if _, err := os.Stat(filepath.Join(rootA, "data.bin")); os.IsNotExist(err) {
		t.Fatalf("CONFIRMED: A's data.bin was deleted by B's device-local exclude (deleted=%v)", pr.Deleted)
	}
}
