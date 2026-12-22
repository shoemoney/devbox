package backup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

var bg = context.Background()

type fixture struct {
	t          *testing.T
	data, root string
	db         *meta.DB
	c          *transport.Client
	head       string
}

// newFixture is a real on-disk hub with one share that a client pushes to.
func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, data: t.TempDir(), root: t.TempDir()}
	db, err := meta.Open(filepath.Join(f.data, dbName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	store, err := blobstore.NewDisk(filepath.Join(f.data, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	t.Cleanup(srv.Close)
	if err := db.CreateToken(hub.HashToken("tok"), time.Now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	f.c = transport.New(srv.URL)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := f.c.Join("tok", "dev", pub, priv); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) push(content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, "f.txt"), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	ig, _ := syncer.LoadIgnore(f.root)
	guard, _ := secret.New(nil)
	res, err := syncer.Push(f.c, f.root, "s", "", ig, guard, f.head, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.head = res.Head
}

func (f *fixture) run(d Dest, keep int) Result {
	f.t.Helper()
	res, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: keep})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func open(t *testing.T, spec, endpoint string) Dest {
	t.Helper()
	d, err := Open(spec, S3Options{Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func blobs(t *testing.T, d Dest) []string {
	t.Helper()
	m, err := d.List(bg, "blobs/")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func allOK(t *testing.T, d Dest) []Check {
	t.Helper()
	checks, err := Verify(bg, d, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		if !c.OK {
			t.Fatalf("verify %s: %v", c.Name, c.Problems)
		}
	}
	return checks
}

type failPut struct {
	Dest
	match string
}

func (f failPut) PutFile(ctx context.Context, key, src string) error {
	if strings.Contains(key, f.match) {
		return errors.New("interrupted")
	}
	return f.Dest.PutFile(ctx, key, src)
}

func (f failPut) Put(ctx context.Context, key string, b []byte) error {
	if strings.Contains(key, f.match) {
		return errors.New("interrupted")
	}
	return f.Dest.Put(ctx, key, b)
}

func TestInterruptedBackupNeverLooksComplete(t *testing.T) {
	for _, at := range []string{"blobs/", dbName, manifestName} {
		f := newFixture(t)
		f.push("one")
		d := open(t, t.TempDir(), "")
		if _, err := Run(bg, Options{DataDir: f.data, Dest: failPut{d, at}, Keep: 7}); err == nil {
			t.Fatalf("%s: no error", at)
		}
		snaps, err := List(bg, d)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range snaps {
			if s.Complete {
				t.Fatalf("%s: complete snapshot after interruption", at)
			}
		}
		if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), ""); err == nil {
			t.Fatalf("%s: restored an incomplete backup", at)
		}
		f.run(d, 7)
		allOK(t, d)
	}
}

func TestCorruptBlobs(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	d := open(t, t.TempDir(), "")
	f.run(d, 7)

	key := blobs(t, d)[0]
	good, _ := d.Get(bg, key)
	bad := append([]byte{}, good...)
	bad[0] ^= 0xff
	if err := d.Put(bg, key, bad); err != nil {
		t.Fatal(err)
	}
	checks, err := Verify(bg, d, "", nil)
	if err != nil || checks[0].OK {
		t.Fatalf("verify missed corruption: %v %+v", err, checks)
	}
	target := filepath.Join(t.TempDir(), "x")
	if _, err := Restore(bg, d, target, ""); err == nil {
		t.Fatal("restored a corrupt blob")
	}
	if left, _ := os.ReadDir(target); len(left) != 1 || left[0].Name() != serveLockName {
		t.Fatalf("failed restore left %v", left)
	}
	// A torn file (wrong size) at the destination is copied again.
	if err := d.Put(bg, key, good[:len(good)/2]); err != nil {
		t.Fatal(err)
	}
	f.run(d, 7)
	allOK(t, d)

	// A corrupt source blob fails the backup.
	f.push("three")
	src := filepath.Join(f.data, "blobs", f.head[:2], f.head)
	if err := os.WriteFile(src, []byte("rot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: 7}); err == nil || !strings.Contains(err.Error(), "fsck") {
		t.Fatalf("err = %v", err)
	}
}

func TestPruneSkippedWhenKeptDatabaseUnreadable(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	f.push("one")
	first := f.run(d, 0)
	f.push("two")
	second := f.run(d, 0)
	if err := d.Put(bg, snapKey(second.Snapshot, dbName), []byte("junk")); err != nil {
		t.Fatal(err)
	}
	f.push("three")
	res := f.run(d, 2)
	if res.PruneSkipped == "" || res.PrunedSnapshots != 0 || res.PrunedBlobs != 0 {
		t.Fatalf("%+v", res)
	}
	if _, err := d.Get(bg, snapKey(first.Snapshot, manifestName)); err != nil {
		t.Fatalf("oldest snapshot gone: %v", err)
	}
}

func TestRetention(t *testing.T) {
	f := newFixture(t)
	d := open(t, t.TempDir(), "")
	f.push("one")
	f.run(d, 2)
	// gc on the hub drops history, so the older blobs exist only in old snapshots.
	for _, s := range []string{"two", "three"} {
		f.push(s)
		f.run(d, 2)
	}
	before := len(blobs(t, d))
	ids, err := f.db.DeletableSnapshots("s", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := f.db.DeleteSnapshot("s", id, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.run(d, 2)
	f.run(d, 2)
	snaps, _ := List(bg, d)
	if len(snaps) != 2 {
		t.Fatalf("snapshots = %d", len(snaps))
	}
	if after := len(blobs(t, d)); after >= before {
		t.Fatalf("unreferenced blobs kept: %d -> %d", before, after)
	}
	allOK(t, d)
}

// The old `backup <dir>` wrote devbox-hub.db next to blobs/.
func TestLegacyBackupDirectory(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	dir := t.TempDir()
	if err := f.db.BackupTo(filepath.Join(dir, dbName)); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(dir, "blobs"), os.DirFS(filepath.Join(f.data, "blobs"))); err != nil {
		t.Fatal(err)
	}
	d := open(t, dir, "")
	allOK(t, d)
	target := filepath.Join(t.TempDir(), "x")
	res, err := Restore(bg, d, target, "")
	if err != nil || res.Snapshot != Legacy || res.Blobs == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	// A new run into the same directory reuses its blobs and keeps it restorable.
	f.push("two")
	if _, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: 1}); err == nil || !strings.Contains(err.Error(), "--adopt-legacy") {
		t.Fatalf("unmarked legacy directory accepted: %v", err)
	}
	got, err := Run(bg, Options{DataDir: f.data, Dest: d, Keep: 1, AdoptLegacy: true})
	if err != nil || got.Copied != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	f.run(d, 1)
	if _, err := Restore(bg, d, filepath.Join(t.TempDir(), "y"), Legacy); err != nil {
		t.Fatal(err)
	}
}

func TestTailscaleIsOptIn(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	ts := filepath.Join(f.data, "tailscale")
	if err := os.MkdirAll(ts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ts, "state"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := open(t, t.TempDir(), "")
	if res := f.run(d, 7); res.Tailscale {
		t.Fatal("included by default")
	}
	if keys, _ := d.List(bg, "snapshots/"); len(keys) != 3 {
		t.Fatalf("keys %v", keys)
	}
	res, err := Run(bg, Options{DataDir: f.data, Dest: d, TailscaleDir: ts})
	if err != nil || !res.Tailscale {
		t.Fatalf("%+v %v", res, err)
	}
	target := filepath.Join(t.TempDir(), "x")
	got, err := Restore(bg, d, target, "")
	if err != nil || !got.Tailscale {
		t.Fatalf("%+v %v", got, err)
	}
	for p, mode := range map[string]os.FileMode{"": 0o700, "tailscale": 0o700, "tailscale/state": 0o600, dbName: 0o600} {
		fi, err := os.Stat(filepath.Join(target, p))
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%q: %v %v", p, fi, err)
		}
	}
}

func TestRefusesUnsafeSources(t *testing.T) {
	f := newFixture(t)
	for _, dest := range []string{f.data, filepath.Join(f.data, "backups"), filepath.Dir(f.data)} {
		if _, err := Run(bg, Options{DataDir: f.data, Dest: open(t, dest, "")}); err == nil {
			t.Errorf("destination %s accepted", dest)
		}
	}
	if _, err := Run(bg, Options{DataDir: t.TempDir(), Dest: open(t, t.TempDir(), "")}); err == nil {
		t.Error("backed up a directory with no database")
	}
}

// fakeS3 implements the calls s3Dest makes, two keys per list page.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	times   map[string]time.Time // LastModified
}

// put stores an object as though it was written at when.
func (s *fakeS3) put(key string, b []byte, when time.Time) {
	if s.times == nil {
		s.times = map[string]time.Time{}
	}
	s.objects[key], s.times[key] = b, when
}

func (s *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=test-id/") || r.Header.Get("X-Amz-Content-Sha256") == "" {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != "bucket" {
		http.Error(w, "<Error><Code>NoSuchBucket</Code></Error>", http.StatusNotFound)
		return
	}
	switch {
	case r.Method == http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		if sha(b) != r.Header.Get("X-Amz-Content-Sha256") {
			http.Error(w, "bad digest", http.StatusBadRequest)
			return
		}
		s.put(key, b, time.Now())
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case key == "":
		var keys []string
		for k := range s.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		from, _ := strconv.Atoi(r.URL.Query().Get("continuation-token"))
		to := min(from+2, len(keys))
		type obj struct {
			Key          string
			Size         int
			LastModified string
		}
		page := struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Contents              []obj
			IsTruncated           bool
			NextContinuationToken string
		}{IsTruncated: to < len(keys), NextContinuationToken: strconv.Itoa(to)}
		for _, k := range keys[from:to] {
			page.Contents = append(page.Contents, obj{k, len(s.objects[k]), s.times[k].UTC().Format(time.RFC3339)})
		}
		xml.NewEncoder(w).Encode(page)
	default:
		b, ok := s.objects[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		w.Write(b)
	}
}

func s3Env(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none")
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "test-id", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "",
		"AWS_REGION": "us-east-1", "AWS_PROFILE": "", "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none,
		"AWS_EC2_METADATA_DISABLED": "true",
	} {
		t.Setenv(k, v)
	}
}

func TestS3BackupRestore(t *testing.T) {
	s3Env(t)
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	f := newFixture(t)
	d := open(t, "s3://bucket/hub/nightly", srv.URL)
	f.push("one")
	first := f.run(d, 1)
	f.push("two")
	second := f.run(d, 1)
	if second.Copied != 2 || second.PrunedSnapshots != 1 {
		t.Fatalf("first %+v second %+v", first, second)
	}
	for k := range fake.objects {
		if !strings.HasPrefix(k, "hub/nightly/") {
			t.Errorf("object outside the prefix: %s", k)
		}
	}
	allOK(t, d)
	res, err := Restore(bg, d, filepath.Join(t.TempDir(), "x"), "")
	if err != nil || res.Blobs != second.Blobs {
		t.Fatalf("%+v %v", res, err)
	}

	_, err = List(bg, open(t, "s3://missing", srv.URL))
	if err == nil || !strings.Contains(err.Error(), "NoSuchBucket") || strings.Contains(err.Error(), "test-secret") {
		t.Errorf("err = %v", err)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	if _, err := List(bg, open(t, "s3://bucket", srv.URL)); err == nil {
		t.Error("opened without credentials")
	}
}
