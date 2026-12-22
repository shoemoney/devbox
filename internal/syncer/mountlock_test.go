package syncer

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
)

// TestHelperRestoreProcess is the second process of the lock test: a `devbox
// restore` beside a running daemon. It does nothing when run normally.
func TestHelperRestoreProcess(t *testing.T) {
	url := os.Getenv("DEVBOX_TEST_HUB")
	if url == "" {
		t.Skip("helper process")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := transport.New(url)
	if _, err := c.Join(os.Getenv("DEVBOX_TEST_TOKEN"), "cli", pub, priv); err != nil {
		t.Fatal(err)
	}
	root := os.Getenv("DEVBOX_TEST_ROOT")
	ig, err := LoadIgnore(root)
	if err != nil {
		t.Fatal(err)
	}
	guard, _ := secret.New([]string{"private.cfg"})
	if _, err := Restore(c, root, "s", "", os.Getenv("DEVBOX_TEST_BASE"), os.Getenv("DEVBOX_TEST_SNAP"), "private.cfg", "cli", 1, ig, guard, nil); err != nil {
		t.Fatal(err)
	}
}

// A daemon pull that is under way must not save its withheld list over the
// marker a restore in another process adds.
func TestRestoreProcessWaitsForTheDaemonsPull(t *testing.T) {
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
	var gate atomic.Pointer[string]
	held, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g := gate.Load(); g != nil && strings.HasSuffix(r.URL.Path, *g) && r.Method == http.MethodGet {
			gate.Store(nil)
			close(held)
			<-release
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h := &linkHub{t: t, db: db, url: srv.URL, now: 1000}

	alice, bob := h.box("alice"), h.box("bob")
	alice.write("a.txt", "0\n")
	alice.write("private.cfg", "alice\n")
	alice.sync()
	withFile := alice.base
	remove(t, alice.root, "private.cfg")
	alice.sync()
	bob.sync()
	bob.write("private.cfg", "bob\n")
	alice.write("a.txt", "1\n")
	alice.sync()
	m, err := fetchManifest(alice.c, alice.base)
	if err != nil {
		t.Fatal(err)
	}
	gate.Store(&m.Entries[0].Chunks[0])

	guard, _ := secret.New([]string{"private.cfg"})
	pulled := make(chan error, 1)
	go func() {
		ig, _ := LoadIgnore(bob.root)
		_, err := Pull(bob.c, bob.root, "s", "", bob.base, "bob", 5000, ig, guard, nil)
		pulled <- err
	}()
	<-held

	tok := "cli-tok"
	if err := db.CreateToken(hub.HashToken(tok), time.Now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	cli := exec.Command(os.Args[0], "-test.run=^TestHelperRestoreProcess$", "-test.v")
	cli.Env = append(os.Environ(), "DEVBOX_TEST_HUB="+srv.URL, "DEVBOX_TEST_TOKEN="+tok,
		"DEVBOX_TEST_ROOT="+bob.root, "DEVBOX_TEST_BASE="+bob.base, "DEVBOX_TEST_SNAP="+withFile)
	out, err := cli.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cli.Stderr = cli.Stdout
	if err := cli.Start(); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	var log strings.Builder
	read := make(chan struct{})
	go func() {
		defer close(read)
		told := false
		for s := bufio.NewScanner(out); s.Scan(); {
			log.WriteString(s.Text() + "\n")
			if !told && strings.Contains(s.Text(), "waiting for another devbox process") {
				told = true
				close(waiting)
			}
		}
	}()
	select {
	case <-waiting:
	case <-read: // it did not wait
	case <-time.After(30 * time.Second):
		t.Error("the restore neither waited nor finished")
	}
	close(release)
	if err := <-pulled; err != nil {
		t.Fatal(err)
	}
	<-read
	if err := cli.Wait(); err != nil {
		t.Fatalf("restore process: %v\n%s", err, log.String())
	}
	w, err := loadWithheld(bob.root, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	if !w["private.cfg"] {
		t.Fatalf("the daemon's pull overwrote the restore's marker: %v\n%s", w, log.String())
	}
}

// TestHelperHoldLock holds a mount's lock until it is killed.
func TestHelperHoldLock(t *testing.T) {
	root := os.Getenv("DEVBOX_TEST_LOCK")
	if root == "" {
		t.Skip("helper process")
	}
	if _, err := lockMount(root); err != nil {
		t.Fatal(err)
	}
	fmt.Println("locked")
	time.Sleep(time.Minute)
}

// The wait is bounded and says what to do; a holder that dies frees the lock.
func TestMountLockTimesOutAndSurvivesADeadHolder(t *testing.T) {
	root := t.TempDir()
	holder := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	holder.Env = append(os.Environ(), "DEVBOX_TEST_LOCK="+root)
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("holder said %q, %v", line, err)
	}

	old, oldWaiting := MountLockTimeout, MountLockWaiting
	defer func() { MountLockTimeout, MountLockWaiting = old, oldWaiting }()
	told := false
	MountLockTimeout, MountLockWaiting = 200*time.Millisecond, func(string) { told = true }
	if _, err := lockMount(root); err == nil || !strings.Contains(err.Error(), "Recommended") || !told {
		t.Fatalf("err = %v, told the user = %v", err, told)
	}

	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	MountLockTimeout = 10 * time.Second
	unlock, err := lockMount(root)
	if err != nil {
		t.Fatalf("the dead holder's lock was not freed: %v", err)
	}
	unlock()
	if _, err := lockMount(filepath.Join(root, "missing")); err == nil {
		t.Fatal("a missing mount folder must not be created")
	}
}
