//go:build unix

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
)

// Round 2 item 6: a bad backup flag stops serve before anything is created.
func TestBadBackupFlagsCreateNothing(t *testing.T) {
	for name, args := range map[string][]string{
		"no destination": {"--backup-every", "24h"},
		"inside data":    {"--backup-every", "24h", "--backup-to", "DATA/backups"},
		"no identity":    {"--backup-every", "24h", "--backup-to", "s3://bucket", "--backup-include-tailscale"},
	} {
		data := filepath.Join(t.TempDir(), "data")
		for i, a := range args {
			if a == "DATA/backups" {
				args[i] = filepath.Join(data, "backups")
			}
		}
		cmd := serveCmd()
		cmd.SetOut(io.Discard)
		cmd.SetArgs(append(args, "--data", data, "--listen", "127.0.0.1:0"))
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := cmd.ExecuteContext(ctx); err == nil {
			t.Errorf("%s: no error", name)
		}
		cancel()
		if _, err := os.Stat(filepath.Join(data, "devbox-hub.db")); err == nil {
			t.Errorf("%s: database created before the flags were checked", name)
		}
	}
}

// Round 2 item 7: another hub's snapshots do not postpone this hub's first run.
func TestFirstWaitIgnoresOtherHubs(t *testing.T) {
	other, data, dest := t.TempDir(), t.TempDir(), t.TempDir()
	h := newTestHub(t)
	h.serve(other)
	h.serve(data)
	backupJSON(t, dest, "--data", other)
	b := addServeBackupFlags(&cobra.Command{})
	b.every = time.Hour
	d, err := backup.Open(dest, backup.S3Options{})
	if err != nil {
		t.Fatal(err)
	}
	if wait := b.firstWait(context.Background(), d, data); wait != b.firstDelay {
		t.Errorf("first wait = %s", wait)
	}
}

// Round 2 item 2, serve's side.
func TestServeRefusesWhileRestoring(t *testing.T) {
	data := t.TempDir()
	f, err := os.OpenFile(filepath.Join(data, ".serve.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	cmd := serveCmd()
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"--data", data, "--listen", "127.0.0.1:0"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cmd.ExecuteContext(ctx); err == nil || !strings.Contains(err.Error(), "restore") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "devbox-hub.db")); err == nil {
		t.Fatal("database opened under a restore")
	}
}

// Round 2 item 4: blocked retention shows in ls and the metrics.
func TestBlockedRetentionIsVisible(t *testing.T) {
	data, dest := t.TempDir(), t.TempDir()
	h := newTestHub(t)
	h.serve(data)
	res := backupJSON(t, dest, "--data", data)
	if err := os.WriteFile(filepath.Join(dest, "snapshots", res.Snapshot, "manifest.json"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := addServeBackupFlags(&cobra.Command{})
	d, err := backup.Open(dest, backup.S3Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !b.run(context.Background(), backupOptions(data, "", false, d, 1)) {
		t.Fatal("backup failed")
	}
	var m bytes.Buffer
	b.writeMetrics(&m)
	if !strings.Contains(m.String(), "devbox_backup_retention_blocked 1") {
		t.Errorf("metrics:\n%s", m.String())
	}
	if out, err := runCLI(t, backupCmd(), "ls", dest); err != nil || !strings.Contains(out, "retention is blocked") {
		t.Errorf("ls: %v\n%s", err, out)
	}
}

// A backup cut short by shutdown is not a failed backup.
func TestShutdownIsNotAFailedBackup(t *testing.T) {
	data, dest := t.TempDir(), t.TempDir()
	h := newTestHub(t)
	h.serve(data)
	a := &box{t: t, c: h.join(data, "a"), root: t.TempDir(), share: "docs"}
	if err := a.c.Publish("docs"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, a.root, "f.txt", "content\n")
	a.sync() // the cancel is noticed between blobs, so there must be some
	d, err := backup.Open(dest, backup.S3Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := addServeBackupFlags(&cobra.Command{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.run(ctx, backupOptions(data, "", false, d, 1))
	var m bytes.Buffer
	b.writeMetrics(&m)
	for _, want := range []string{"devbox_backup_last_failed 0", "devbox_backup_errors_total 0"} {
		if !strings.Contains(m.String(), want) {
			t.Errorf("want %q in:\n%s", want, m.String())
		}
	}
}
