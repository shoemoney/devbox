package syncer

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

func TestPullIncomingNestedRulesProtectLocalData(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	defer srv.Close()
	a, b := joinDevice(t, db, srv.URL, "a"), joinDevice(t, db, srv.URL, "b")
	if err := a.Publish("s"); err != nil {
		t.Fatal(err)
	}
	ra, rb := t.TempDir(), t.TempDir()
	writeFile(t, ra, "sub/precious.txt", "original")
	writeFile(t, ra, "sub/gone.txt", "original")
	p, err := Push(a, ra, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ig, err := LoadIgnore(rb)
	if err != nil {
		t.Fatal(err)
	}
	pr, err := Pull(b, rb, "s", "", "", "b", 1, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The peer sends rules, a conflicting edit, a new ignored file and a
	// deletion together. Pull must apply the rules before any of the data.
	writeFile(t, rb, "sub/precious.txt", "local bytes")
	writeFile(t, ra, "sub/.devignore", "*.txt\n")
	writeFile(t, ra, "sub/precious.txt", "remote edit")
	writeFile(t, ra, "sub/new.txt", "remote new")
	if err := os.Remove(filepath.Join(ra, "sub/gone.txt")); err != nil {
		t.Fatal(err)
	}
	// nil matcher deliberately models a peer with different filtering settings.
	if _, err = Push(a, ra, "s", "", nil, nil, p.Snapshot, nil); err != nil {
		t.Fatal(err)
	}
	pr, err = Pull(b, rb, "s", "", pr.Base, "b", 2, ig, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"sub/precious.txt": "local bytes", "sub/gone.txt": "original"} {
		if got := read(t, rb, name); got != want {
			t.Fatalf("%s=%q want %q", name, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(rb, "sub/new.txt")); !os.IsNotExist(err) {
		t.Fatalf("ignored remote file written: %v", err)
	}
	if len(pr.Conflicts) != 0 || len(pr.Deleted) != 0 {
		t.Fatalf("ignored data modified: %+v", pr)
	}
}
