package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

func runCmd(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	err := cmd.Execute()
	return out.String(), err
}

func mustRun(t *testing.T, cmd *cobra.Command, args ...string) string {
	t.Helper()
	out, err := runCmd(t, cmd, args...)
	if err != nil {
		t.Fatalf("%s %v: %v", cmd.Name(), args, err)
	}
	return out
}

func TestHistoryCommandsFindAndRestoreDeletedFile(t *testing.T) {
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
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "devbox")
	if err := db.CreateToken(hub.HashToken("history-fixture"), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := joinHub(dir, srv.URL, "history-fixture"); err != nil {
		t.Fatal(err)
	}

	src := t.TempDir()
	write := func(root, name, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(src, "docs/a note.txt", "one\ntwo\n")
	write(src, "docs/bin", "\x00\x01")
	write(src, "top.txt", "top\n")
	mustRun(t, publishCmd(), src, "proj")
	box := t.TempDir()
	mustRun(t, mountCmd(), "proj", box)
	log := func() (ids []string) {
		var snaps []struct{ ID string }
		if err := json.Unmarshal([]byte(mustRun(t, historyLogCmd(logCmd()), "proj", "--json")), &snaps); err != nil {
			t.Fatal(err)
		}
		for _, s := range snaps {
			ids = append(ids, s.ID)
		}
		return ids
	}
	sync := func() {
		t.Helper()
		mustRun(t, mountCmd(), "proj", box)
	}
	write(box, "docs/a note.txt", "one\n2\n")
	sync()
	if err := os.Remove(filepath.Join(box, "docs", "a note.txt")); err != nil {
		t.Fatal(err)
	}
	write(box, "docs/bin", "\x00\x02")
	// A plain re-mount would pull the file back, so push the deletion explicitly.
	pushMount(t, dir, box)
	ids := log()
	if len(ids) != 3 {
		t.Fatalf("snapshots: %d", len(ids))
	}
	last, mid, first := ids[0], ids[1], ids[2]

	out := mustRun(t, diffCmd(), "proj", last[:8])
	if !strings.Contains(out, "deleted   docs/a note.txt") || !strings.Contains(out, "modified  docs/bin") || !strings.Contains(out, "0 added, 1 modified, 1 deleted") {
		t.Fatal(out)
	}
	out = mustRun(t, diffCmd(), "proj", first, mid, "--content", "docs/a note.txt")
	if !strings.Contains(out, "-two\n+2\n") {
		t.Fatal(out)
	}
	if out = mustRun(t, diffCmd(), "proj", last, "--content", "docs/bin"); !strings.Contains(out, "binary file") {
		t.Fatal(out)
	}
	if out = mustRun(t, showCmd(), "proj", first[:10], "docs/a note.txt"); out != "one\ntwo\n" {
		t.Fatalf("show: %q", out)
	}
	if out = mustRun(t, showCmd(), "proj", last); strings.Contains(out, "a note") || !strings.Contains(out, "2 file(s)") {
		t.Fatal(out)
	}
	out = mustRun(t, historyLogCmd(logCmd()), "proj", "--files")
	if !strings.Contains(out, "+0 ~1 -1  (current)") || !strings.Contains(out, "+3 ~0 -0") {
		t.Fatal(out)
	}

	out = mustRun(t, historyLogCmd(logCmd()), "proj", "--path", "docs/a note.txt")
	want := "devbox restore proj " + mid + " 'docs/a note.txt'  (recommended)"
	if !strings.Contains(out, "(deleted)") || !strings.Contains(out, "1. "+want) || !strings.Contains(out, "added") {
		t.Fatal(out)
	}

	// A sub-path mount sees paths relative to itself.
	if _, err := config.UpdateDaemon(dir, func(d *config.Daemon) { d.Mounts[0].Subpath = "docs" }); err != nil {
		t.Fatal(err)
	}
	out = mustRun(t, historyLogCmd(logCmd()), "proj", "--path", "a note.txt", "--json")
	if !strings.Contains(out, `"recommended": "devbox restore proj `+mid+` 'a note.txt'"`) {
		t.Fatal(out)
	}
	if _, err := config.UpdateDaemon(dir, func(d *config.Daemon) { d.Mounts[0].Subpath = "" }); err != nil {
		t.Fatal(err)
	}

	mustRun(t, historyRestoreCmd(restoreCmd()), "proj", mid[:8], "docs/a note.txt")
	if b, err := os.ReadFile(filepath.Join(box, "docs", "a note.txt")); err != nil || string(b) != "one\n2\n" {
		t.Fatalf("restored %q %v", b, err)
	}
	if got := log(); len(got) != 4 {
		t.Fatalf("restore must add a snapshot: %d", len(got))
	}

	for _, c := range []struct {
		cmd  *cobra.Command
		args []string
		want string
	}{
		{diffCmd(), []string{"proj", "abc"}, "devbox log proj"},
		{diffCmd(), []string{"proj", "00000000"}, "no snapshot matches"},
		{showCmd(), []string{"proj", first, "nope"}, "(recommended)"},
		{showCmd(), []string{"nosuch", first}, "has no history"},
		{historyRestoreCmd(restoreCmd()), []string{"proj", first, "nope"}, "(recommended)"},
		{historyRestoreCmd(restoreCmd()), []string{"proj", strings.Repeat("0", 64)}, "(recommended)"},
	} {
		if _, err := runCmd(t, c.cmd, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: want %q, got %v", c.args, c.want, err)
		}
	}

	// A garbage-collected file list is explained.
	if err := store.Delete(first); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, showCmd(), "proj", first); err == nil || !strings.Contains(err.Error(), "garbage collection") {
		t.Fatal(err)
	}
	if out = mustRun(t, historyLogCmd(logCmd()), "proj", "--files"); !strings.Contains(out, "file list pruned") {
		t.Fatal(out)
	}
	mustRun(t, historyLogCmd(logCmd()), "proj", "--path", "top.txt")
}

func pushMount(t *testing.T, cfg, root string) {
	t.Helper()
	d, err := config.LoadDaemon(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := transport.New(d.Hub)
	c.SetBearer(d.Bearer)
	head, err := c.Head("proj")
	if err != nil {
		t.Fatal(err)
	}
	ig, err := syncer.LoadIgnoreWith(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := secret.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.Push(c, root, "proj", "", ig, guard, head, nil); err != nil {
		t.Fatal(err)
	}
}
