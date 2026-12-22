//go:build unix

package backup

import (
	"context"
	"errors"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
)

func newS3(t *testing.T) (*fakeS3, Dest) {
	t.Helper()
	s3Env(t)
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return fake, open(t, "s3://bucket/r", srv.URL)
}

// onList runs fn before the nth listing of prefix.
type onList struct {
	Dest
	prefix string
	n      *int
	fn     func()
}

func (o onList) List(ctx context.Context, prefix string) (map[string]int64, error) {
	if prefix == o.prefix {
		if *o.n--; *o.n == 0 {
			o.fn()
		}
	}
	return o.Dest.List(ctx, prefix)
}

func (o onList) ListTimes(ctx context.Context, prefix string) (map[string]time.Time, error) {
	if prefix == o.prefix {
		if *o.n--; *o.n == 0 {
			o.fn()
		}
	}
	return o.Dest.(interface {
		ListTimes(context.Context, string) (map[string]time.Time, error)
	}).ListTimes(ctx, prefix)
}

// Item 1: another hub's backup arrives after retention's ownership check.
func TestForeignBackupArrivingDuringPrune(t *testing.T) {
	fake, d := newS3(t)
	f := newFixture(t)
	f.push("one")
	f.run(d, 0)
	f.push("two")
	chunkData := []byte("theirs")
	h := chunk.Hash(chunkData)
	owner := "r/snapshots/" + time.Now().UTC().Format(nameLayout) + "/hub"
	old := time.Now().Add(-time.Hour)
	n := 2 // the first blob listing is the copy, the second is retention's
	hooked := onList{d, "blobs/", &n, func() {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.put(owner, []byte("another-hub"), old)
		fake.put("r/"+blobKey(h), chunkData, old)
	}}
	res := f.run(hooked, 1)
	if n > 0 {
		t.Fatal("hook never ran")
	}
	if _, ok := fake.objects["r/"+blobKey(h)]; !ok {
		t.Fatal("retention deleted another hub's blob")
	}
	if res.PruneSkipped == "" || res.PrunedSnapshots+res.PrunedBlobs != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestSecondWriterIsRefused(t *testing.T) {
	_, d := newS3(t)
	f := newFixture(t)
	f.push("one")
	release, err := takeLease(bg, d, "write")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	release()
	f.run(d, 0)
	if left, _ := d.List(bg, "leases/"); len(left) != 0 {
		t.Fatalf("leases left: %v", left)
	}
}

func TestYoungBlobsSurvive(t *testing.T) {
	fake, d := newS3(t)
	f := newFixture(t)
	f.push("one")
	f.run(d, 0)
	young, old := chunk.Hash([]byte("young")), chunk.Hash([]byte("old"))
	fake.put("r/"+blobKey(young), []byte("young"), time.Now())
	fake.put("r/"+blobKey(old), []byte("old"), time.Now().Add(-time.Hour))
	f.push("two")
	if res := f.run(d, 1); res.PrunedSnapshots != 1 || res.PrunedBlobs != 1 {
		t.Fatalf("%+v", res)
	}
	if _, ok := fake.objects["r/"+blobKey(young)]; !ok {
		t.Fatal("deleted a blob younger than a lease")
	}
}

// An unfinished, recent snapshot may still be completed: its blobs are live.
func TestInterruptedSnapshotBlobsSurvive(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	f.push("one")
	f.run(d, 0)
	f.push("two")
	if _, err := Run(bg, Options{DataDir: f.data, Dest: failPut{d, manifestName}}); err == nil {
		t.Fatal("no error")
	}
	// The interrupted snapshot's manifest blob is now only in it.
	only := blobKey(f.head)
	f.push("three")
	ids, err := f.db.DeletableSnapshots("s", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids { // as gc would
		if err := f.db.DeleteSnapshot("s", id, nil); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: 1, Adopt: true})
	if err != nil || res.PrunedSnapshots == 0 || res.PruneSkipped != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if !slices.Contains(blobs(t, d), only) {
		t.Fatal("deleted a blob of an unfinished snapshot")
	}
}

// Item 2.
func TestIdentityLinksMayNotLeaveTheRoot(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "id_secret"), []byte("not yours"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"file": filepath.Join(outside, "id_secret"), "dir": outside} {
		ts := t.TempDir()
		if err := os.WriteFile(filepath.Join(ts, "state"), []byte("s"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(ts, "link")); err != nil {
			t.Fatal(err)
		}
		d := open(t, t.TempDir(), "")
		_, err := Run(bg, Options{DataDir: f.data, Dest: d, TailscaleDir: ts})
		if err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("%s link: %v", name, err)
		}
		keys, _ := d.List(bg, "snapshots/")
		for k := range keys {
			if strings.Contains(k, "/tailscale/link") {
				t.Errorf("%s link copied: %s", name, k)
			}
		}
	}
	// A link that stays inside is fine.
	ts := t.TempDir()
	if err := os.WriteFile(filepath.Join(ts, "state"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("state", filepath.Join(ts, "alias")); err != nil {
		t.Fatal(err)
	}
	if res, err := Run(bg, Options{DataDir: f.data, Dest: open(t, t.TempDir(), ""), TailscaleDir: ts}); err != nil || !res.Tailscale {
		t.Fatalf("%+v %v", res, err)
	}
}

// Item 3: an uncleaned --data must not let cleanup climb out of the target.
func TestCleanupStopsAtTheTarget(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "a", "b")
	target := filepath.Join(parent, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{target + "/", parent + "//./target"} {
		c := &created{root: root}
		if err := c.add("blobs/aa/x", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		c.remove()
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("%q: cleanup removed the target or its parents: %v", root, err)
		}
	}
}

func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// Item 4.
func TestRefusedDirectoriesAreLeftUntouched(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	source, err := HubBlobs(f.data)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"hub": "tailscale/state", "legacy": dbName, "foreign": "blobs/aa/x", "other": "notes.txt"} {
		dir := t.TempDir()
		if err := writeAtomic(filepath.Join(dir, content), strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		before := tree(t, dir)
		d := open(t, dir, "")
		if name != "other" { // unrelated files do not make a destination unusable
			if _, err := Run(bg, Options{DataDir: f.data, Dest: d}); err == nil {
				t.Errorf("%s: backup accepted", name)
			}
		}
		if name != "legacy" {
			if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); err == nil {
				t.Errorf("%s: restore accepted", name)
			}
			_, _ = Verify(bg, d, "", nil)
			_, _ = Verify(bg, d, "", source)
		}
		if after := tree(t, dir); !slices.Equal(before, after) {
			t.Errorf("%s: changed to %v", name, after)
		}
	}
}

// Item 5.
func TestKilledRestoreCanBeRetried(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	d := open(t, t.TempDir(), "")
	f.run(d, 0)
	target := t.TempDir()
	for _, name := range []string{".serve.lock", ".restore-in-progress", "blobs/ab/.tmp-restore-123", "blobs/cd/cdcd", "tailscale/state", ".backup-hub-id", ".backup-tmp-1/load-devbox-hub.db"} {
		if err := writeAtomic(filepath.Join(target, name), strings.NewReader("partial")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Restore(bg, d, target, ""); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{".restore-in-progress", "blobs/cd/cdcd", "tailscale/state", ".backup-tmp-1"} {
		if _, err := os.Stat(filepath.Join(target, gone)); err == nil {
			t.Errorf("debris left: %s", gone)
		}
	}
	// Without the mark, the same files are someone's and stay put.
	other := t.TempDir()
	if err := writeAtomic(filepath.Join(other, "blobs/cd/cdcd"), strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, d, other, ""); err == nil {
		t.Fatal("restored over files")
	}
}

// Item 6: no scratch space in /tmp.
func TestVerifyDoesNotUseSystemTemp(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	d := open(t, t.TempDir(), "")
	f.run(d, 0)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	allOK(t, d)
}
