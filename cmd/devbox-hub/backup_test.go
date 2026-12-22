package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

// testHub is a hub over an on-disk data directory behind a fixed URL whose
// handler can be swapped, standing in for a restart at the same address.
type testHub struct {
	t       *testing.T
	url     string
	handler atomic.Pointer[http.Handler]
}

func newTestHub(t *testing.T) *testHub {
	h := &testHub{t: t}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*h.handler.Load()).ServeHTTP(w, r) }))
	t.Cleanup(s.Close)
	h.url = s.URL
	return h
}

func (h *testHub) serve(data string) *hub.Server {
	h.t.Helper()
	db, err := openDB(data)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { db.Close() })
	store, err := blobstore.NewDisk(filepath.Join(data, "blobs"))
	if err != nil {
		h.t.Fatal(err)
	}
	srv := hub.NewServer(db, store)
	handler := srv.Handler()
	h.handler.Store(&handler)
	return srv
}

func (h *testHub) join(data, name string) *transport.Client {
	h.t.Helper()
	db, err := openDB(data)
	if err != nil {
		h.t.Fatal(err)
	}
	defer db.Close()
	if err := db.CreateToken(hub.HashToken(name), time.Now().Unix()+3600); err != nil {
		h.t.Fatal(err)
	}
	c := transport.New(h.url)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := c.Join(name, name, pub, priv); err != nil {
		h.t.Fatal(err)
	}
	return c
}

type box struct {
	t                 *testing.T
	c                 *transport.Client
	root, share, base string
}

func (b *box) sync() {
	b.t.Helper()
	ig, _ := syncer.LoadIgnore(b.root)
	guard, _ := secret.New(nil)
	base, _, err := syncer.Sync(b.c, b.root, b.share, "", b.base, "box", 1000, ig, guard, nil)
	if err != nil {
		b.t.Fatalf("sync: %v", err)
	}
	b.base = base
}

func runCLI(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func backupJSON(t *testing.T, args ...string) backup.Result {
	t.Helper()
	out, err := runCLI(t, backupCmd(), append(args, "--json")...)
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	var r backup.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return r
}

// Hub with shares, backup, new writes, incremental backup, restore into a fresh
// directory, and existing clients carrying on with their old bearers.
func TestBackupRestoreOldBearerSyncsEndToEnd(t *testing.T) {
	data, dest := t.TempDir(), filepath.Join(t.TempDir(), "backups")
	h := newTestHub(t)
	h.serve(data)
	a := &box{t: t, c: h.join(data, "a"), root: t.TempDir(), share: "docs"}
	b := &box{t: t, c: h.join(data, "b"), root: t.TempDir(), share: "docs"}
	other := &box{t: t, c: h.join(data, "c"), root: t.TempDir(), share: "code"}
	for _, share := range []string{"docs", "code"} {
		if err := a.c.Publish(share); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, a.root, "one.txt", "first\n")
	writeFile(t, other.root, "main.go", "package main\n")
	a.sync()
	b.sync()
	other.sync()

	first := backupJSON(t, dest, "--data", data)
	if first.Copied == 0 || first.Copied != first.Blobs {
		t.Fatalf("first backup: %+v", first)
	}
	writeFile(t, a.root, "two.txt", "second\n")
	a.sync()
	second := backupJSON(t, dest, "--data", data)
	// Only the new file's chunk and the new manifest.
	if second.Copied != 2 || second.Blobs != first.Blobs+2 {
		t.Fatalf("second backup not incremental: first=%+v second=%+v", first, second)
	}
	if out, err := runCLI(t, backupCmd(), "verify", dest); err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	if out, err := runCLI(t, backupCmd(), "ls", dest); err != nil || !strings.Contains(out, second.Snapshot) {
		t.Fatalf("ls: %v\n%s", err, out)
	}

	restored := filepath.Join(t.TempDir(), "restored")
	out, err := runCLI(t, restoreCmd(), dest, "--data", restored)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	for _, want := range []string{"fsck", "join the tailnet", "next:"} {
		if !strings.Contains(out, want) {
			t.Errorf("restore output lacks %q:\n%s", want, out)
		}
	}
	if fi, err := os.Stat(restored); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("restored dir mode: %v %v", fi.Mode(), err)
	}

	h.serve(restored)
	writeFile(t, a.root, "three.txt", "after restore\n")
	a.sync()
	b.sync()
	for name, want := range map[string]string{"one.txt": "first\n", "two.txt": "second\n", "three.txt": "after restore\n"} {
		got, err := os.ReadFile(filepath.Join(b.root, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}

	// --at picks the earlier snapshot.
	older := filepath.Join(t.TempDir(), "older")
	if out, err := runCLI(t, restoreCmd(), dest, "--data", older, "--at", first.Snapshot); err != nil {
		t.Fatalf("restore --at: %v\n%s", err, out)
	}
	if out, err := runCLI(t, restoreCmd(), dest, "--data", older); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("restore into non-empty dir: %v\n%s", err, out)
	}
}

func TestRestoreRefusesRunningHub(t *testing.T) {
	data := t.TempDir()
	release, err := serveLock(data)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = runCLI(t, restoreCmd(), t.TempDir(), "--data", data)
	if err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("err = %v", err)
	}
}

// Backups taken while clients push and gc sweeps must all be restorable.
func TestBackupDuringPushAndGC(t *testing.T) {
	data, dest := t.TempDir(), t.TempDir()
	h := newTestHub(t)
	h.serve(data)
	a := &box{t: t, c: h.join(data, "a"), root: t.TempDir(), share: "docs"}
	if err := a.c.Publish("docs"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, a.root, "f.txt", "0\n")
	a.sync()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		db, err := openDB(data)
		if err != nil {
			t.Error(err)
			return
		}
		defer db.Close()
		store, _ := blobstore.NewDisk(filepath.Join(data, "blobs"))
		for {
			select {
			case <-stop:
				return
			default:
			}
			release, err := dataLock(data)
			if err != nil {
				t.Error(err)
				return
			}
			_, _, err = runGC(db, store, 1, 0, false)
			release()
			if err != nil {
				t.Errorf("gc: %v", err)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 8; i++ {
			backupJSON(t, dest, "--data", data, "--keep", "3")
		}
	}()
	for i := 1; i <= 25; i++ {
		writeFile(t, a.root, "f.txt", fmt.Sprintf("%d\n", i))
		a.sync()
	}
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
	if out, err := runCLI(t, backupCmd(), "verify", dest); err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
}

func TestScheduledBackup(t *testing.T) {
	data, dest := t.TempDir(), filepath.Join(t.TempDir(), "dest")
	h := newTestHub(t)
	srv := h.serve(data)

	b := addServeBackupFlags(&cobra.Command{})
	b.every, b.to, b.firstDelay = time.Hour, dest, time.Millisecond
	stop, err := b.start(context.Background(), srv, data, "", &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	h.handler.Store(&handler)
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(h.url + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		body.ReadFrom(resp.Body)
		resp.Body.Close()
		if strings.Contains(body.String(), "devbox_backup_success_total 1") {
			if strings.Contains(body.String(), "devbox_backup_last_success_timestamp_seconds 0\n") {
				t.Fatal("no success time")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no scheduled backup:\n%s", body.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()

	// A recent good backup postpones the first run after a restart.
	d, err := backup.Open(dest, backup.S3Options{})
	if err != nil {
		t.Fatal(err)
	}
	if wait := b.firstWait(context.Background(), d, data); wait < 55*time.Minute {
		t.Errorf("first wait after a fresh backup = %s", wait)
	}
	b.every = time.Nanosecond
	if wait := b.firstWait(context.Background(), d, data); wait != b.firstDelay {
		t.Errorf("overdue first wait = %s", wait)
	}

	bad := addServeBackupFlags(&cobra.Command{})
	bad.every = time.Hour
	if _, err := bad.start(context.Background(), srv, data, "", &bytes.Buffer{}); err == nil {
		t.Error("--backup-every without --backup-to must be refused")
	}
}
