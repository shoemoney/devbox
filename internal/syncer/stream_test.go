package syncer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/transport"
)

func TestPullConcurrentAdditions(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := hub.NewServer(db, store).Handler()
	var active, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/v1/blob/") {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	src, dst := t.TempDir(), t.TempDir()
	for i := 0; i < 24; i++ {
		writeFile(t, src, fmt.Sprintf("file%02d", i), fmt.Sprintf("content %d", i))
	}
	if _, err := Push(c, src, "s", "", nil, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	res, err := Pull(c, dst, "s", "", "", "receiver", 1, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Written) != 24 {
		t.Fatalf("written %d", len(res.Written))
	}
	if peak.Load() < 2 || peak.Load() > downloadConcurrency {
		t.Fatalf("GET concurrency %d", peak.Load())
	}
	for i := 0; i < 24; i++ {
		b, err := os.ReadFile(filepath.Join(dst, fmt.Sprintf("file%02d", i)))
		if err != nil || string(b) != fmt.Sprintf("content %d", i) {
			t.Fatalf("wrong file %d: %q %v", i, b, err)
		}
	}
}

func TestConcurrentStreamFailureKeepsGoodFiles(t *testing.T) {
	root := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < downloadConcurrency; i++ {
		dst := filepath.Join(root, fmt.Sprint(i))
		if err := atomicWrite(dst, []byte("good"), 0644); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := atomicWriteStream(dst, 0644, func(w io.Writer) error {
				_, _ = w.Write(bytes.Repeat([]byte("partial"), 10000))
				return errors.New("download interrupted")
			})
			if err == nil {
				t.Error("expected interruption")
			}
			b, err := os.ReadFile(dst)
			if err != nil || string(b) != "good" {
				t.Errorf("good file lost: %q %v", b, err)
			}
		}()
	}
	wg.Wait()
	temps, _ := filepath.Glob(filepath.Join(root, ".devbox-tmp-*"))
	if len(temps) != 0 {
		t.Fatalf("leaked temps %v", temps)
	}
}

// Kill a real process while all concurrent writes have partial data in private
// temps. Every published destination must still contain the prior good bytes.
func TestConcurrentStreamCrash(t *testing.T) {
	if root := os.Getenv("DEVBOX_STREAM_CRASH_ROOT"); root != "" {
		var wg sync.WaitGroup
		for i := 0; i < downloadConcurrency; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_ = atomicWriteStream(filepath.Join(root, fmt.Sprint(i)), 0644, func(w io.Writer) error {
					_, _ = w.Write(bytes.Repeat([]byte("partial"), 10000))
					_ = os.WriteFile(filepath.Join(root, fmt.Sprintf("ready%d", i)), nil, 0600)
					select {}
				})
			}(i)
		}
		wg.Wait()
		return
	}
	root := t.TempDir()
	for i := 0; i < downloadConcurrency; i++ {
		if err := atomicWrite(filepath.Join(root, fmt.Sprint(i)), []byte("good"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrentStreamCrash$")
	cmd.Env = append(os.Environ(), "DEVBOX_STREAM_CRASH_ROOT="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ready, _ := filepath.Glob(filepath.Join(root, "ready*"))
		if len(ready) == downloadConcurrency {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child writers did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	for i := 0; i < downloadConcurrency; i++ {
		b, err := os.ReadFile(filepath.Join(root, fmt.Sprint(i)))
		if err != nil || string(b) != "good" {
			t.Fatalf("crash damaged destination %d: %q %v", i, b, err)
		}
	}
}

func TestConcurrentAdditionDoesNotClobberNewLocalFile(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "file")
	err := atomicWriteStreamMode(dst, 0644, true, func(w io.Writer) error {
		if err := os.WriteFile(dst, []byte("local edit during download"), 0644); err != nil {
			return err
		}
		_, err := w.Write([]byte("hub bytes"))
		return err
	})
	if !os.IsExist(err) {
		t.Fatalf("expected existing destination, got %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "local edit during download" {
		t.Fatalf("local edit clobbered: %q %v", b, err)
	}
}

func TestUnchangedPushSkipsInventoryAndDetectsAdvancedHead(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := hub.NewServer(db, store).Handler()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFile(t, root, "file", "first")
	first, err := Push(c, root, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	posts.Store(0)
	second, err := Push(c, root, "s", "", nil, nil, first.Snapshot, nil)
	if err != nil || second.Snapshot != first.Snapshot || second.Conflict {
		t.Fatalf("no-op push: %+v %v", second, err)
	}
	if posts.Load() != 0 {
		t.Fatalf("unchanged push made %d inventory/commit POSTs", posts.Load())
	}
	newer := t.TempDir()
	writeFile(t, newer, "file", "newer")
	advanced, err := Push(c, newer, "s", "", nil, nil, first.Snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := Push(c, root, "s", "", nil, nil, first.Snapshot, nil)
	if err != nil || !stale.Conflict || stale.Head != advanced.Snapshot {
		t.Fatalf("raced head not detected: %+v %v", stale, err)
	}
}

// A new destination can become unwritable while its download is in flight.
// Keep the hub entry until a later pull can apply it; a skipped addition must
// never become a deletion when Sync immediately pushes the partial local tree.
func TestConcurrentSkippedAdditionPreservesHubEntry(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := hub.NewServer(db, store).Handler()
	dst := t.TempDir()
	var clash atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, chunk.Hash([]byte("hub value"))) && clash.CompareAndSwap(true, false) {
			if err := os.Mkdir(filepath.Join(dst, "file.txt"), 0755); err != nil {
				t.Error(err)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, src, "file.txt", "hub value")
	pushed, err := Push(c, src, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	clash.Store(true)
	base, result, err := Sync(c, dst, "s", "", "", "receiver", 1, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skipped) != 1 {
		t.Fatalf("skips = %v", result.Skipped)
	}
	if base != pushed.Snapshot {
		t.Fatalf("skipped addition changed hub head: got %s, want %s", base, pushed.Snapshot)
	}
	head, err := c.Head("s")
	if err != nil {
		t.Fatal(err)
	}
	mf, err := fetchManifest(c, head)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.Entries) != 1 || mf.Entries[0].Path != "file.txt" {
		t.Fatalf("hub file disappeared: %+v", mf)
	}
	if err := os.Remove(filepath.Join(dst, "file.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Sync(c, dst, "s", "", base, "receiver", 2, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "file.txt"))
	if err != nil || string(data) != "hub value" {
		t.Fatalf("retry did not restore file: %q %v", data, err)
	}
}

// The serial write path must keep a skipped hub addition pending too: a
// directory already sitting at the destination is a clash, not a deletion.
func TestSerialSkippedAdditionPreservesHubEntry(t *testing.T) {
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
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, src, "file.txt", "hub value")
	pushed, err := Push(c, src, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := os.Mkdir(filepath.Join(dst, "file.txt"), 0755); err != nil {
		t.Fatal(err)
	}
	base, result, err := Sync(c, dst, "s", "", "", "receiver", 1, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skipped) != 1 {
		t.Fatalf("skips = %v", result.Skipped)
	}
	if base != pushed.Snapshot {
		t.Fatalf("skipped addition changed hub head: got %s, want %s", base, pushed.Snapshot)
	}
	if err := os.Remove(filepath.Join(dst, "file.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Sync(c, dst, "s", "", base, "receiver", 2, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "file.txt"))
	if err != nil || string(data) != "hub value" {
		t.Fatalf("retry did not restore file: %q %v", data, err)
	}
}

// A withheld hub file and a local directory of the same name must not both
// land in one manifest: the local files under it stay on disk, unpushed.
func TestWithheldFileExcludesLocalDescendants(t *testing.T) {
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
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, src, "file.txt", "hub value")
	if _, err := Push(c, src, "s", "", nil, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	writeFile(t, dst, "file.txt/local.txt", "local value")
	if _, _, err := Sync(c, dst, "s", "", "", "receiver", 1, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	head, err := c.Head("s")
	if err != nil {
		t.Fatal(err)
	}
	mf, err := fetchManifest(c, head)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.Entries) != 1 || mf.Entries[0].Path != "file.txt" {
		t.Fatalf("manifest = %+v", mf.Entries)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "file.txt", "local.txt")); err != nil || string(data) != "local value" {
		t.Fatalf("local file lost: %q %v", data, err)
	}
}

// Restoring a path that is still pending publishes the restored bytes.
func TestRestoreClearsPendingForRestoredPath(t *testing.T) {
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
	c := joinDevice(t, db, srv.URL, "source")
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, src, "file.txt", "v0")
	s0, err := Push(c, src, "s", "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, src, "file.txt", "v1")
	if _, err := Push(c, src, "s", "", nil, nil, s0.Snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if err := (withheld{"file.txt": true}).save(src, "s", ""); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(c, src, "s", "", "", s0.Snapshot, "", "source", 1, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mf, err := fetchManifest(c, res.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.Entries) != 1 || !manifest.SameContent(mf.Entries[0], s0Entry(t, c, s0.Snapshot)) {
		t.Fatalf("restore did not publish v0: %+v", mf.Entries)
	}
}

func s0Entry(t *testing.T, c *transport.Client, snap string) manifest.Entry {
	t.Helper()
	mf, err := fetchManifest(c, snap)
	if err != nil || len(mf.Entries) != 1 {
		t.Fatalf("snapshot %s: %+v %v", snap, mf.Entries, err)
	}
	return mf.Entries[0]
}
