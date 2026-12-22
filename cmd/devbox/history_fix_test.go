package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

var fixtureStore blobstore.Store

func deleteFixtureBlob(t *testing.T, hash string) {
	t.Helper()
	if err := fixtureStore.Delete(hash); err != nil {
		t.Fatal(err)
	}
}

// historyFixture publishes src as share "proj" from a joined, mounted device and
// counts blob downloads.
func historyFixture(t *testing.T, files map[string]string) (dir, box string, gets *atomic.Int64) {
	t.Helper()
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixtureStore = store
	gets = new(atomic.Int64)
	handler := hub.NewServer(db, store).Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/blob/") {
			gets.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir = filepath.Join(cfg, "devbox")
	if err := db.CreateToken(hub.HashToken("fix-fixture"), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := joinHub(dir, srv.URL, "fix-fixture"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for name, body := range files {
		writeFixture(t, src, name, body)
	}
	mustRun(t, publishCmd(), src, "proj")
	box = t.TempDir()
	mustRun(t, mountCmd(), "proj", box)
	return dir, box, gets
}

func writeFixture(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func snapshotIDs(t *testing.T) []string {
	t.Helper()
	v, err := openHistory("proj")
	if err != nil {
		t.Fatal(err)
	}
	return v.ids()
}

func TestRestorePrefixNeedsWholeHistory(t *testing.T) {
	dir, box, _ := historyFixture(t, map[string]string{"n": "0\n"})
	for i := 1; i < hubLogCap; i++ {
		writeFixture(t, box, "n", strings.Repeat("x", i)+"\n")
		pushMount(t, dir, box)
	}
	ids := snapshotIDs(t)
	if len(ids) != hubLogCap {
		t.Fatal(len(ids))
	}
	_, err := runCmd(t, historyRestoreCmd(restoreCmd()), "proj", ids[3][:12], "n")
	if err == nil || !strings.Contains(err.Error(), "full 64") {
		t.Fatalf("prefix accepted over a truncated history: %v", err)
	}
	mustRun(t, historyRestoreCmd(restoreCmd()), "proj", ids[3], "n")
	// Reading is harmless, so prefixes still work there and say what was searched.
	mustRun(t, showCmd(), "proj", ids[3][:12])
	if _, err := runCmd(t, showCmd(), "proj", "0123456789ab"); err == nil || !strings.Contains(err.Error(), "newest 100") {
		t.Fatal(err)
	}
}

func TestContentDiffUnchangedAndTooComplex(t *testing.T) {
	a, b := strings.Repeat("a\n", 3000), strings.Repeat("b\n", 3000)
	dir, box, gets := historyFixture(t, map[string]string{"same.bin": "\x00\x01", "big": a})
	writeFixture(t, box, "big", b)
	pushMount(t, dir, box)
	ids := snapshotIDs(t)
	before := gets.Load()
	out := mustRun(t, diffCmd(), "proj", ids[1], ids[0], "--content", "same.bin")
	if !strings.Contains(out, "unchanged") || strings.Contains(out, "differs") {
		t.Fatal(out)
	}
	if n := gets.Load() - before; n != 2 {
		t.Fatalf("downloaded %d blobs, want only the two manifests", n)
	}
	out = mustRun(t, diffCmd(), "proj", ids[0], "--content", "big")
	if !strings.Contains(out, "changed region is too large to compare") || strings.Contains(out, "limit 1048576") {
		t.Fatal(out)
	}
}

func TestUnknownSnapshotAndSubpathWording(t *testing.T) {
	dir, _, _ := historyFixture(t, map[string]string{"docs/a": "a\n", "other/f": "f\n"})
	for _, c := range [][]string{{"show", strings.Repeat("0", 64)}, {"restore", strings.Repeat("0", 64)}} {
		cmd := showCmd()
		if c[0] == "restore" {
			cmd = historyRestoreCmd(restoreCmd())
		}
		_, err := runCmd(t, cmd, "proj", c[1])
		if err == nil || !strings.Contains(err.Error(), "not found on the hub") || !strings.Contains(err.Error(), "or the id is wrong") {
			t.Fatalf("%s: %v", c[0], err)
		}
	}
	if _, err := config.UpdateDaemon(dir, func(d *config.Daemon) { d.Mounts[0].Subpath = "docs" }); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, historyLogCmd(logCmd()), "proj/other", "--path", "f")
	if !strings.Contains(out, "devbox unmount proj") {
		t.Fatal(out)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("device full") }

func TestHistoryCommandsReportWriteErrors(t *testing.T) {
	_, _, _ = historyFixture(t, map[string]string{"a": "a\n"})
	id := snapshotIDs(t)[0]
	for name, c := range map[string]struct {
		args []string
		make func() *cobra.Command
	}{
		"diff":      {[]string{"proj", id}, diffCmd},
		"show":      {[]string{"proj", id}, showCmd},
		"log files": {[]string{"proj", "--files"}, func() *cobra.Command { return historyLogCmd(logCmd()) }},
		"log path":  {[]string{"proj", "--path", "a"}, func() *cobra.Command { return historyLogCmd(logCmd()) }},
		"unchanged": {[]string{"proj", id, id, "--content", "a"}, diffCmd},
	} {
		cmd := c.make()
		cmd.SetOut(brokenWriter{})
		cmd.SetErr(brokenWriter{})
		cmd.SetArgs(c.args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "device full") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
