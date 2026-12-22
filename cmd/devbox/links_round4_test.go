package main

import (
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/transport"
)

// An unreadable config.toml must stop publish and mount before they create
// anything: a share, a directory or a mount entry.
func TestPublishAndMountCreateNothingOnBadConfig(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	defer srv.Close()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "devbox")
	if err := db.CreateToken(hub.HashToken("tok"), time.Now().Unix()+600); err != nil {
		t.Fatal(err)
	}
	if _, err := joinHub(dir, srv.URL, "tok"); err != nil {
		t.Fatal(err)
	}
	d, err := config.LoadDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := transport.New(d.Hub)
	c.SetBearer(d.Bearer)
	if err := c.Publish("existing"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[sync\n"), 0o600)
	run := func(cmd *cobra.Command, args ...string) error {
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	src := t.TempDir()
	if err := run(publishCmd(), src, "fresh"); err == nil {
		t.Fatal("publish ignored the bad config")
	}
	if names, err := db.ShareNames(); err != nil || slices.Contains(names, "fresh") {
		t.Fatal("publish created the share before failing")
	}
	target := filepath.Join(t.TempDir(), "mnt")
	if err := run(mountCmd(), "existing", target); err == nil {
		t.Fatal("mount ignored the bad config")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("mount created the directory before failing")
	}
	if after, _ := config.LoadDaemon(dir); len(after.Mounts) != 0 {
		t.Fatalf("mount was registered: %+v", after.Mounts)
	}
}

func TestMissingStubIsReportedAsNotFullyPrepared(t *testing.T) {
	cfg, root := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "devbox")
	if err := os.Symlink("f", filepath.Join(root, "l")); err != nil {
		t.Skip(err)
	}
	m := config.Mount{Share: "s", Local: root, Pinned: true}
	if err := config.SaveDaemon(dir, config.Daemon{Mounts: []config.Mount{m}}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := linksCmd()
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	run("prepare-downgrade")
	if got := run(); strings.Contains(got, "not fully prepared") {
		t.Fatalf("fresh preparation:\n%s", got)
	}
	os.Remove(filepath.Join(root, "l.devboxlink"))
	got := run()
	if !strings.Contains(got, "not fully prepared") || !strings.Contains(got, "l.devboxlink") || !strings.Contains(got, "recommended") {
		t.Fatalf("links:\n%s", got)
	}
	if got := run("--json"); !strings.Contains(got, `"prepared_for_downgrade": false`) || !strings.Contains(got, `"missing_stubs"`) {
		t.Fatalf("json:\n%s", got)
	}
	var detail []string
	checkSkippedLinks(func(_, _ bool, _, d string) { detail = append(detail, d) }, dir, []config.Mount{m})
	if all := strings.Join(detail, "\n"); !strings.Contains(all, "not fully prepared") {
		t.Fatalf("doctor:\n%s", all)
	}
}

func TestDoctorPointsToTheFullList(t *testing.T) {
	root := t.TempDir()
	for i := range doctorListLimit + 5 {
		if err := os.Symlink("/etc", filepath.Join(root, fmt.Sprintf("l%02d", i))); err != nil {
			t.Skip(err)
		}
	}
	var detail []string
	checkSkippedLinks(func(_, _ bool, _, d string) { detail = append(detail, d) }, t.TempDir(), []config.Mount{{Share: "s", Local: root}})
	if all := strings.Join(detail, "\n"); !strings.Contains(all, "5 more: devbox links") {
		t.Fatalf("doctor:\n%s", all)
	}
}
