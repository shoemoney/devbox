package daemon

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/transport"
)

// TestLiveTwoWaySyncViaSSE runs two daemons against one hub and proves a change
// on one machine reaches the other automatically (push -> SSE event -> pull).
func TestLiveNestedIgnoreSync(t *testing.T) {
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

	bearerA := join(t, db, srv.URL, "alice")
	bearerB := join(t, db, srv.URL, "bob")

	ca := transport.New(srv.URL)
	ca.SetBearer(bearerA)
	if err := ca.Publish("s"); err != nil {
		t.Fatal(err)
	}

	rootA, rootB := t.TempDir(), t.TempDir()
	mount := func(hubURL, bearer, root string) (string, config.Daemon) {
		return t.TempDir(), config.Daemon{
			Hub: hubURL, Bearer: bearer,
			Mounts: []config.Mount{{Share: "s", Local: root, Hub: hubURL}},
		}
	}
	dirA, cfgA := mount(srv.URL, bearerA, rootA)
	dirB, cfgB := mount(srv.URL, bearerB, rootB)

	dA, err := New(dirA, cfgA, "alice", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	dB, err := New(dirB, cfgB, "bob", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	stop := startDaemons(t, dA, dB)
	defer stop()
	time.Sleep(200 * time.Millisecond) // let both subscribe before the first edit

	// Rules and data start on Alice; both long-running clients remain alive
	// while the nested rules file is edited, removed, and added again.
	writeF(t, rootA, ".devignore", "*.log\n")
	writeF(t, rootA, "pkg/.devignore", "!keep.log\n")
	writeF(t, rootA, "pkg/keep.log", "included\n")
	writeF(t, rootA, "pkg/drop.log", "excluded\n")
	if !waitFor(filepath.Join(rootB, "pkg/keep.log"), "included\n", 10*time.Second) {
		t.Fatal("nested negation did not sync")
	}
	if _, err := os.Stat(filepath.Join(rootB, "pkg/drop.log")); !os.IsNotExist(err) {
		t.Fatalf("ignored file reached Bob: %v", err)
	}
	writeF(t, rootA, "pkg/.devignore", "!*.log\n")
	if !waitFor(filepath.Join(rootB, "pkg/drop.log"), "excluded\n", 10*time.Second) {
		t.Fatal("live rule edit did not sync newly included file")
	}
	writeF(t, rootA, "pkg/.devignore", "*.log\n")
	if !waitFor(filepath.Join(rootB, "pkg/.devignore"), "*.log\n", 10*time.Second) {
		t.Fatal("rule edit did not travel")
	}
	// The newly ignored files survive on both devices, while existing hub
	// entries are retained, just as for root/device-local exclusions.
	for _, root := range []string{rootA, rootB} {
		if data, err := os.ReadFile(filepath.Join(root, "pkg/keep.log")); err != nil || string(data) != "included\n" {
			t.Fatalf("newly ignored file changed: %q %v", data, err)
		}
	}
	if err := os.Remove(filepath.Join(rootA, "pkg/.devignore")); err != nil {
		t.Fatal(err)
	}
	// A separate marker proves the deletion has completed a sync cycle.
	writeF(t, rootA, "marker.txt", "removed\n")
	if !waitFor(filepath.Join(rootB, "marker.txt"), "removed\n", 10*time.Second) {
		t.Fatal("removal did not sync")
	}
	writeF(t, rootA, "pkg/.devignore", "!again.log\n")
	writeF(t, rootA, "pkg/again.log", "again\n")
	if !waitFor(filepath.Join(rootB, "pkg/again.log"), "again\n", 10*time.Second) {
		t.Fatal("added rule did not take effect")
	}
}
