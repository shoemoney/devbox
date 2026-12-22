package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
)

// Review items 4 and 9: bad flags stop startup; a bad destination does not.
func TestScheduledBackupStartup(t *testing.T) {
	data := t.TempDir()
	h := newTestHub(t)
	srv := h.serve(data)
	start := func(set func(*serveBackup)) (func(), error) {
		b := addServeBackupFlags(&cobra.Command{})
		b.every, b.to = time.Hour, t.TempDir()
		set(b)
		return b.start(context.Background(), srv, data, "", io.Discard)
	}
	for name, set := range map[string]func(*serveBackup){
		"destination inside data": func(b *serveBackup) { b.to = filepath.Join(data, "backups") },
		"data inside destination": func(b *serveBackup) { b.to = filepath.Dir(data) },
		"identity without a dir":  func(b *serveBackup) { b.includeTS = true },
		"plain http":              func(b *serveBackup) { b.to, b.s3.Endpoint = "s3://bucket", "http://s3.example" },
		"bad bucket spec":         func(b *serveBackup) { b.to = "s3://" },
	} {
		if stop, err := start(set); err == nil {
			stop()
			t.Errorf("%s: started", name)
		}
	}

	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_PROFILE", "no-such-profile")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{"s3://bucket", filepath.Join(file, "sub")} {
		b := addServeBackupFlags(&cobra.Command{})
		b.every, b.to, b.firstDelay, b.retry = time.Hour, dest, time.Millisecond, time.Millisecond
		stop, err := b.start(context.Background(), srv, data, "", io.Discard)
		if err != nil {
			t.Fatalf("%s: startup failed: %v", dest, err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			var m bytes.Buffer
			b.writeMetrics(&m)
			b.mu.Lock()
			failures := b.errors
			b.mu.Unlock()
			// Two failures: it retried well before the hourly interval.
			if failures >= 2 && strings.Contains(m.String(), "devbox_backup_last_failed 1") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no retries:\n%s", dest, m.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
		stop()
	}
}

// Review item 10.
func TestRestoreFromHubDataDirRefused(t *testing.T) {
	data := t.TempDir()
	h := newTestHub(t)
	h.serve(data) // an open database leaves a -wal file
	_, err := runCLI(t, restoreCmd(), data, "--data", filepath.Join(t.TempDir(), "x"))
	if err == nil || !strings.Contains(err.Error(), "data directory of a hub") {
		t.Fatalf("err = %v", err)
	}
}

func TestVerifyCLI(t *testing.T) {
	dest := t.TempDir()
	out, err := runCLI(t, backupCmd(), "verify", dest)
	if err != nil || !strings.Contains(out, "nothing to verify") {
		t.Fatalf("%v %s", err, out)
	}
	data := t.TempDir()
	h := newTestHub(t)
	h.serve(data)
	res := backupJSON(t, dest, "--data", data)
	out, err = runCLI(t, backupCmd(), "verify", dest, "--repair", "--data", data)
	if err != nil || !strings.Contains(out, res.Snapshot) {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := backup.HubBlobs(t.TempDir()); err == nil {
		t.Fatal("repair from a directory without a hub")
	}
}
