//go:build unix

package backup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hooked runs fn before reads and counts them.
type hooked struct {
	Dest
	gets map[string]int
	fn   func(key string)
}

func (h hooked) Get(ctx context.Context, key string) ([]byte, error) {
	h.gets[key]++
	if h.fn != nil {
		h.fn(key)
	}
	return h.Dest.Get(ctx, key)
}

func (h hooked) GetFile(ctx context.Context, key, dst string) error {
	if h.fn != nil {
		h.fn(key)
	}
	return h.Dest.GetFile(ctx, key, dst)
}

func hubFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "blobs", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Round 2 item 1: another hub's data directory, quiet (no lock files or WAL, as
// a stopped v2.6.3 hub leaves it) and running.
func TestOtherHubDataDirectoryIsNeverPruned(t *testing.T) {
	for _, running := range []bool{false, true} {
		mine, victim := newFixture(t), newFixture(t)
		victim.push("victim one")
		// A blob a push has uploaded but not yet committed.
		orphan := strings.Repeat("ab", 32)
		p := filepath.Join(victim.data, "blobs", "ab", orphan)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !running {
			victim.db.Close()
		}
		before := hubFiles(t, victim.data)
		d := open(t, victim.data, "")
		for _, s := range []string{"a", "b", "c"} {
			mine.push(s)
			// Even the legacy confirmation cannot open a hub that shows itself.
			if _, err := Run(bg, Options{DataDir: mine.data, Dest: d, Keep: 1, AdoptLegacy: running}); err == nil {
				t.Errorf("running=%v: another hub's data directory accepted", running)
			}
		}
		for _, f := range before {
			if _, err := os.Stat(f); err != nil {
				t.Errorf("running=%v: victim hub lost %s", running, filepath.Base(f)[:8])
			}
		}
	}
}

// Round 2 item 2: nothing may start a hub on the target while it is restored.
func TestRestoreHoldsTheTargetLock(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	d := open(t, t.TempDir(), "")
	f.run(d, 0)
	target := filepath.Join(t.TempDir(), "x")
	checked := false
	h := hooked{Dest: d, gets: map[string]int{}, fn: func(key string) {
		if !strings.HasSuffix(key, dbName) {
			return
		}
		checked = true
		lf, err := os.OpenFile(filepath.Join(target, ".serve.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Errorf("no lock file during restore: %v", err)
			return
		}
		defer lf.Close()
		if syscall.Flock(int(lf.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
			t.Error("a hub could start on the target mid-restore")
		}
	}}
	if _, err := Restore(bg, h, target, ""); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("hook never ran")
	}
}

// Round 2 item 3: retention must not run under an S3 restore.
func TestS3RetentionWaitsForRestore(t *testing.T) {
	s3Env(t)
	srv := httptest.NewServer(&fakeS3{objects: map[string][]byte{}})
	defer srv.Close()
	f := newFixture(t)
	d := open(t, "s3://bucket/r", srv.URL)
	f.push("one")
	f.run(d, 0)
	f.push("two")
	var during Result
	ran := false
	h := hooked{Dest: d, gets: map[string]int{}, fn: func(key string) {
		if strings.HasSuffix(key, dbName) && !ran {
			ran = true
			during = f.run(d, 1)
		}
	}}
	if _, err := Restore(bg, h, filepath.Join(t.TempDir(), "x"), ""); err != nil {
		t.Fatal(err)
	}
	if during.PrunedSnapshots != 0 || during.PruneSkipped == "" {
		t.Fatalf("pruned under a restore: %+v", during)
	}
}

// Round 2 item 5.
func TestVerifyFetchesSharedBlobsOnce(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	for _, s := range []string{"one", "two", "three"} {
		f.push(s)
		f.run(d, 0)
	}
	h := hooked{Dest: d, gets: map[string]int{}}
	if _, err := Verify(bg, h, "", nil); err != nil {
		t.Fatal(err)
	}
	for k, n := range h.gets {
		if strings.HasPrefix(k, "blobs/") && n != 1 {
			t.Errorf("%s fetched %d times", k, n)
		}
	}
}

func TestVerifyAtAmbiguityIncludesBrokenSnapshots(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	f.push("one")
	first := f.run(d, 0)
	f.push("two")
	second := f.run(d, 0)
	if err := d.Put(bg, snapKey(second.Snapshot, manifestName), []byte("junk")); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bg, d, first.Snapshot[:4], nil); err == nil || !strings.Contains(err.Error(), "matches 2") {
		t.Fatalf("ambiguous --at: %v", err)
	}
}

// Round 2 item 8.
func TestDotBucketsRefused(t *testing.T) {
	for _, spec := range []string{"s3://.", "s3://..", "s3://../x", "s3://./x"} {
		if _, err := Open(spec, S3Options{}); err == nil {
			t.Errorf("%s accepted", spec)
		}
	}
}

func TestForeignContentIsNotAdopted(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	for _, name := range []string{"blobs/aa/x", "snapshots/x/y", "devbox-hub.db-wal", "tailscale/state", ".backup-hub-id"} {
		dir := t.TempDir()
		d := open(t, dir, "")
		if err := d.Put(bg, name, []byte("x")); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(bg, Options{DataDir: f.data, Dest: d, AdoptLegacy: true}); err == nil {
			t.Errorf("destination holding %s accepted", name)
		}
	}
	// Unrelated files (a fresh disk's lost+found) do not matter, and the marker
	// makes later runs free of questions.
	d := open(t, t.TempDir(), "")
	if err := d.Put(bg, "lost+found/a", []byte("x")); err != nil {
		t.Fatal(err)
	}
	f.run(d, 1)
	f.run(d, 1)
}

func TestLeases(t *testing.T) {
	s3Env(t)
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	f := newFixture(t)
	d := open(t, "s3://bucket/r", srv.URL)
	f.push("one")
	f.run(d, 0)

	release, err := takeLease(bg, d, pruneLease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("restore during retention: %v", err)
	}
	release()

	// A lease whose owner died expires and is cleared.
	stale := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if err := d.Put(bg, "leases/read-dead", []byte(stale)); err != nil {
		t.Fatal(err)
	}
	f.push("two")
	if res := f.run(d, 1); res.PrunedSnapshots != 1 || res.PruneSkipped != "" {
		t.Fatalf("%+v", res)
	}
	if left, _ := d.List(bg, "leases/"); len(left) != 0 {
		t.Fatalf("leases left: %v", left)
	}

	// Read-only credentials restore and verify, with a warning.
	ro := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer ro.Close()
	warned := ""
	rod, err := Open("s3://bucket/r", S3Options{Endpoint: ro.URL, Warn: func(s string) { warned = s }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, rod, filepath.Join(t.TempDir(), "x"), ""); err != nil || !strings.Contains(warned, "read-only") {
		t.Fatalf("%v %q", err, warned)
	}
	allOK(t, rod)
}

func TestProblemSnapshotIsMarkedAsBlocking(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	f.push("one")
	first := f.run(d, 0)
	if err := d.Put(bg, snapKey(first.Snapshot, manifestName), []byte("junk")); err != nil {
		t.Fatal(err)
	}
	snaps, err := List(bg, d)
	if err != nil || !snaps[0].BlocksRetention {
		t.Fatalf("%v %+v", err, snaps)
	}
}

// A hub too old to know the restore lock starts on the target mid-restore:
// neither a failed nor a finishing restore may delete or replace its files.
func TestRestoreNeverTouchesFilesItDidNotCreate(t *testing.T) {
	for _, fail := range []bool{true, false} {
		f := newFixture(t)
		f.push("one")
		d := open(t, t.TempDir(), "")
		f.run(d, 0)
		target := filepath.Join(t.TempDir(), "x")
		theirs := map[string]string{dbName: "their database", "blobs/zz/theirs": "their blob", hubIDFile: "their id"}
		h := hooked{Dest: d, gets: map[string]int{}}
		h.fn = func(key string) {
			// The chunk is the last object read before the database is placed.
			if !strings.HasSuffix(key, f.head) && strings.HasPrefix(key, "blobs/") {
				for name, body := range theirs {
					if err := writeAtomic(filepath.Join(target, name), strings.NewReader(body)); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		var dest Dest = h
		if fail {
			dest = failGet{h, f.head}
		}
		if _, err := Restore(bg, dest, target, ""); err == nil {
			t.Errorf("fail=%v: restore reported success over another hub's files", fail)
		}
		for name, body := range theirs {
			if got, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(got) != body {
				t.Errorf("fail=%v: %s = %q, %v", fail, name, got, err)
			}
		}
	}
}

// failGet fails the chunk read, after the hook has run for it.
type failGet struct {
	hooked
	manifest string
}

func (f failGet) Get(ctx context.Context, key string) ([]byte, error) {
	b, err := f.hooked.Get(ctx, key)
	if strings.HasPrefix(key, "blobs/") && !strings.HasSuffix(key, f.manifest) {
		return nil, errors.New("read failed")
	}
	return b, err
}
