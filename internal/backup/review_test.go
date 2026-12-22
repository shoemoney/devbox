package backup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func flip(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0xff
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Review item 1: same-length damage must be noticed and healed.
func TestSameSizeCorruptionHealed(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	dir := t.TempDir()
	d := open(t, dir, "")
	f.run(d, 0)
	for _, k := range blobs(t, d) {
		flip(t, filepath.Join(dir, k))
	}
	res := f.run(d, 0)
	if res.Repaired == 0 || res.Repaired != res.Checked || res.Copied != 0 {
		t.Fatalf("%+v", res)
	}
	allOK(t, d)
}

func TestScrubRotatesThroughEveryBlob(t *testing.T) {
	share, floor := scrubShare, scrubMin
	scrubShare, scrubMin = 3, 1
	defer func() { scrubShare, scrubMin = share, floor }()

	f := newFixture(t)
	for _, s := range []string{"one", "two", "three"} {
		f.push(s)
	}
	dir := t.TempDir()
	d := open(t, dir, "")
	f.run(d, 0)
	keys := blobs(t, d)
	for _, k := range keys {
		flip(t, filepath.Join(dir, k))
	}
	repaired := 0
	for range scrubShare {
		res := f.run(d, 0)
		if res.Checked != (len(keys)+2)/3 {
			t.Fatalf("checked %d of %d", res.Checked, len(keys))
		}
		repaired += res.Repaired
	}
	if repaired != len(keys) {
		t.Fatalf("repaired %d of %d", repaired, len(keys))
	}
	allOK(t, d)
}

func TestVerifyRepair(t *testing.T) {
	s3Env(t)
	srv := httptest.NewServer(&fakeS3{objects: map[string][]byte{}})
	defer srv.Close()
	f := newFixture(t)
	f.push("one")
	d := open(t, "s3://bucket/r", srv.URL)
	f.run(d, 0)
	keys := blobs(t, d)
	for i, k := range keys {
		good, _ := d.Get(bg, k)
		if i == 0 {
			if err := d.Delete(bg, k); err != nil {
				t.Fatal(err)
			}
			continue
		}
		good[0] ^= 0xff
		if err := d.Put(bg, k, good); err != nil {
			t.Fatal(err)
		}
	}
	if checks, err := Verify(bg, d, "", nil); err != nil || checks[0].OK {
		t.Fatalf("%v %+v", err, checks)
	}
	source, err := HubBlobs(f.data)
	if err != nil {
		t.Fatal(err)
	}
	checks, err := Verify(bg, d, "", source)
	if err != nil || !checks[0].OK || checks[0].Repaired != len(keys) {
		t.Fatalf("%v %+v", err, checks)
	}
	allOK(t, d)
}

// Review item 2: retention cannot run under a reader, nor a reader under it.
func TestReadersLockTheDestination(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	dir := t.TempDir()
	d := open(t, dir, "")
	f.run(d, 0)

	release, err := lockDir(dir, ".backup.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); !errors.Is(err, ErrBusy) {
		t.Errorf("restore: %v", err)
	}
	if _, err := Verify(bg, d, "", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("verify: %v", err)
	}
	release()

	reading, err := lockRead(dir, ".backup.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer reading()
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: 1}); !errors.Is(err, ErrBusy) {
		t.Errorf("backup under a reader: %v", err)
	}
	allOK(t, d) // two readers at once are fine
}

// Review item 3: the database never passes through the in-memory calls.
type noBufferedDB struct {
	Dest
	t *testing.T
}

func (n noBufferedDB) Get(ctx context.Context, key string) ([]byte, error) {
	if strings.HasSuffix(key, dbName) {
		n.t.Errorf("database read into memory: %s", key)
	}
	return n.Dest.Get(ctx, key)
}

func (n noBufferedDB) Put(ctx context.Context, key string, b []byte) error {
	if strings.HasSuffix(key, dbName) {
		n.t.Errorf("database written from memory: %s", key)
	}
	return n.Dest.Put(ctx, key, b)
}

func TestDatabaseIsStreamed(t *testing.T) {
	f := newFixture(t)
	d := noBufferedDB{open(t, t.TempDir(), ""), t}
	f.push("one")
	f.run(d, 1)
	f.push("two")
	f.run(d, 1)
	allOK(t, d)
	if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(f.data, tmpPattern)); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

// Review item 5: stored file names cannot leave the snapshot or the root.
func TestUnsafePathsRefused(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	ts := t.TempDir()
	if err := os.WriteFile(filepath.Join(ts, "state"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	d := open(t, dir, "")
	res, err := Run(bg, Options{DataDir: f.data, Dest: d, TailscaleDir: ts})
	if err != nil {
		t.Fatal(err)
	}
	key := snapKey(res.Snapshot, manifestName)
	raw, _ := d.Get(bg, key)
	for _, bad := range []string{".", "", "..", "../../../../etc/hosts", "a/../state", "/etc/hosts", `..\x`} {
		var m snapshotManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m.Tailscale[0].Path = bad
		b, _ := json.Marshal(m)
		if err := d.Put(bg, key, b); err != nil {
			t.Fatal(err)
		}
		checks, err := Verify(bg, d, "", nil)
		if err != nil || checks[0].OK || !strings.Contains(strings.Join(checks[0].Problems, " "), "unsafe") {
			t.Errorf("verify %q: %v %+v", bad, err, checks)
		}
		if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); err == nil {
			t.Errorf("restored %q", bad)
		}
	}
	for _, bad := range []string{"../x", "snapshots/../../x", ".", "/abs"} {
		if err := d.Put(bg, bad, []byte("x")); err == nil {
			t.Errorf("Put %q accepted", bad)
		}
		if _, err := d.Get(bg, bad); err == nil {
			t.Errorf("Get %q accepted", bad)
		}
		if err := d.Delete(bg, bad); err == nil {
			t.Errorf("Delete %q accepted", bad)
		}
	}
}

// Review item 6.
func TestSymlinkedDirectories(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	real := t.TempDir()
	if err := f.db.BackupTo(filepath.Join(real, dbName)); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(real, "blobs"), os.DirFS(filepath.Join(f.data, "blobs"))); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	d := open(t, link, "")
	snaps, err := List(bg, d)
	if err != nil || len(snaps) != 1 || snaps[0].Name != Legacy {
		t.Fatalf("legacy hidden behind a symlink: %v %+v", err, snaps)
	}
	// Retention must still count what only the legacy database references.
	old := blobs(t, d)
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d, AdoptLegacy: true}); err != nil {
		t.Fatal(err)
	}
	old = blobs(t, d)
	f.push("two")
	ids, err := f.db.DeletableSnapshots("s", 1)
	if err != nil || len(ids) == 0 {
		t.Fatal(ids, err)
	}
	for _, id := range ids { // as gc would: now only the legacy database needs them
		if err := f.db.DeleteSnapshot("s", id, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.run(d, 1)
	f.run(d, 1)
	now := strings.Join(blobs(t, d), " ")
	for _, k := range old {
		if !strings.Contains(now, k) {
			t.Fatalf("pruned a legacy blob %s", k)
		}
	}

	identity := t.TempDir()
	if err := os.WriteFile(filepath.Join(identity, "state"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	tsLink := filepath.Join(t.TempDir(), "ts")
	if err := os.Symlink(identity, tsLink); err != nil {
		t.Skip(err)
	}
	res, err := Run(bg, Options{DataDir: f.data, Dest: d, TailscaleDir: tsLink})
	if err != nil || !res.Tailscale {
		t.Fatalf("symlinked identity: %+v %v", res, err)
	}
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d, TailscaleDir: t.TempDir()}); err == nil {
		t.Fatal("empty identity directory accepted")
	}
}

// Review item 7.
func TestForeignSnapshotsStopRetention(t *testing.T) {
	a, b := newFixture(t), newFixture(t)
	d := open(t, t.TempDir(), "")
	a.push("from a")
	a.run(d, 1)
	b.push("from b")
	res := b.run(d, 1)
	if !strings.Contains(res.PruneSkipped, "different hub") || res.PrunedSnapshots+res.PrunedBlobs != 0 {
		t.Fatalf("%+v", res)
	}
	allOK(t, d)

	// An unfinished run of another hub counts too.
	c := newFixture(t)
	other := open(t, t.TempDir(), "")
	c.push("c")
	if _, err := Run(bg, Options{DataDir: c.data, Dest: failPut{other, manifestName}, Keep: 1}); err == nil {
		t.Fatal("no error")
	}
	a.push("again")
	if res := a.run(other, 1); res.PruneSkipped == "" {
		t.Fatalf("%+v", res)
	}

	// A restored hub gets a new id: it pauses retention until it adopts.
	target := filepath.Join(t.TempDir(), "restored")
	solo := open(t, t.TempDir(), "")
	a.run(solo, 1)
	if _, err := Restore(bg, solo, target, ""); err != nil {
		t.Fatal(err)
	}
	oldID, _ := hubIDs(a.data)
	newID, _ := hubIDs(target)
	if oldID[0] == newID[0] {
		t.Fatal("restore kept the hub id")
	}
	got, err := Run(bg, Options{DataDir: target, Dest: solo, Keep: 1})
	if err != nil || got.PruneSkipped == "" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = Run(bg, Options{DataDir: target, Dest: solo, Keep: 1, Adopt: true})
	if err != nil || got.PruneSkipped != "" || got.PrunedSnapshots != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

// Review items 8 and 10: endpoints.
func TestEndpointRules(t *testing.T) {
	for _, bad := range []string{"http://minio.example:9000", "https://h.example#x", "https://h.example?", "https://u:p@h.example", "ftp://h"} {
		if _, err := Open("s3://bucket", S3Options{Endpoint: bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	warned := ""
	o := S3Options{Endpoint: "http://minio.example:9000", AllowHTTP: true, Warn: func(s string) { warned = s }}
	if _, err := Open("s3://bucket", o); err != nil || !strings.Contains(warned, "unencrypted") {
		t.Errorf("%v %q", err, warned)
	}
	for _, ok := range []string{"http://127.0.0.1:9000", "http://[::1]:9000", "http://localhost:9000", "https://h.example"} {
		if _, err := Open("s3://bucket", S3Options{Endpoint: ok}); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// Review item 4: opening a destination never waits on credential discovery.
func TestOpenDoesNotTouchCredentials(t *testing.T) {
	s3Env(t)
	// The SDK keeps retrieving after the caller gives up, so release it by hand.
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer hang.Close()
	defer close(release)
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", hang.URL)
	start := time.Now()
	d := open(t, "s3://bucket", "https://h.example")
	if time.Since(start) > time.Second {
		t.Fatal("Open waited")
	}
	ctx, cancel := context.WithTimeout(bg, 100*time.Millisecond)
	defer cancel()
	if _, err := List(ctx, d); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("err = %v", err)
	}
}

// Review item 10.
func TestBadManifestAndEmptyDestination(t *testing.T) {
	d := open(t, t.TempDir(), "")
	if checks, err := Verify(bg, d, "", nil); err != nil || len(checks) != 0 {
		t.Fatalf("empty destination: %v %+v", err, checks)
	}
	for _, bad := range []string{`{"format":99}`, `not json`} {
		f, d := newFixture(t), open(t, t.TempDir(), "")
		f.push("one")
		first := f.run(d, 0)
		f.push("two")
		second := f.run(d, 0)
		if err := d.Put(bg, snapKey(second.Snapshot, manifestName), []byte(bad)); err != nil {
			t.Fatal(err)
		}
		snaps, err := List(bg, d)
		if err != nil || snaps[1].Complete || snaps[1].Problem == "" {
			t.Fatalf("%v %+v", err, snaps)
		}
		checks, err := Verify(bg, d, "", nil)
		if err != nil || len(checks) != 2 || !checks[0].OK || checks[1].OK {
			t.Fatalf("%v %+v", err, checks)
		}
		res, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), "")
		if err != nil || res.Snapshot != first.Snapshot {
			t.Fatalf("%+v %v", res, err)
		}
		if got := f.run(d, 1); !strings.Contains(got.PruneSkipped, "manifest") {
			t.Fatalf("%+v", got)
		}
	}
}
