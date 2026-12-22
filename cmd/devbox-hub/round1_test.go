//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

func fakeHub(version string, schema int) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$2\" = --schema ]; then echo %d; else echo 'devbox-hub %s'; fi\n", schema, version))
}

func hubRelease(t *testing.T, version string, bin []byte) string {
	t.Helper()
	asset := upgrade.NewSource("", "devbox-hub").Asset()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "VERSION":
			fmt.Fprintln(w, version)
		case "SHA256SUMS":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(bin), asset)
		case asset:
			w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func sqlExec(t *testing.T, db string, q ...string) {
	t.Helper()
	c, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, s := range q {
		if _, err := c.Exec(s); err != nil {
			t.Fatal(s, err)
		}
	}
}

func queryInt(t *testing.T, db, q string) (n int) {
	t.Helper()
	c, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// makeV9 turns a current database into the one 2.6.3 wrote.
func makeV9(t *testing.T, db string) {
	t.Helper()
	sqlExec(t, db,
		`INSERT INTO devices(id,name,pubkey) VALUES('keep','box',X'01')`,
		`ALTER TABLE devices DROP COLUMN client_version`,
		`ALTER TABLE devices DROP COLUMN client_os`,
		`ALTER TABLE devices DROP COLUMN client_arch`,
		`PRAGMA user_version=9`)
}

func runUpgrade(app upgrade.App, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := upgrade.Command(app)
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

// Item 1: the new hub migrates the database, then turns out unhealthy.
func TestFailedUpgradeRestoresBinaryAndDatabase(t *testing.T) {
	was := version
	version = "v1.0.0"
	t.Cleanup(func() { version = was })
	h, data := newHubUpgrade(t)
	db := filepath.Join(data, "devbox-hub.db")
	makeV9(t, db)
	target := filepath.Join(t.TempDir(), "devbox-hub")
	old := fakeHub("v1.0.0", 9)
	if err := os.WriteFile(target, old, 0o700); err != nil {
		t.Fatal(err)
	}
	target, _ = filepath.EvalSymlinks(target)
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		b, _ := os.ReadFile(target)
		if !bytes.Equal(b, old) {
			http.Error(w, "broken", 500)
			return
		}
		fmt.Fprintln(w, "ok v1.0.0")
	}))
	defer health.Close()
	unit := "[Service]\nExecStart=" + target + " serve --data " + data + " --listen " + strings.TrimPrefix(health.URL, "http://") + "\n"
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte(unit), 0o600)
	h.run = func(_ string, args ...string) ([]byte, error) {
		verb := args[len(args)-2]
		if verb == "start" || verb == "restart" {
			if b, _ := os.ReadFile(target); !bytes.Equal(b, old) {
				d, err := meta.Open(db) // what the new hub does on start
				if err != nil {
					t.Error(err)
					return nil, err
				}
				d.Close()
			}
		}
		if strings.Contains(strings.Join(args, " "), "MainPID") {
			return []byte("42\n"), nil
		}
		return []byte("active\n"), nil
	}
	app := h.app()
	app.Current, app.Schema, app.Target = "v1.0.0", 9, target
	out, err := runUpgrade(app, "--yes", "--release-url", hubRelease(t, "v2.0.0", fakeHub("v2.0.0", meta.SchemaVersion())))
	if err == nil || !strings.Contains(err.Error(), "rolled back to v1.0.0") {
		t.Fatal(out, err)
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, old) {
		t.Fatal("old binary not restored")
	}
	if v, err := meta.ReadSchemaVersion(db); err != nil || v != 9 {
		t.Fatal("database not restored to v9:", v, err)
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM devices WHERE id='keep'`); n != 1 {
		t.Fatal("devices kept:", n)
	}
	newer, _ := filepath.Glob(db + ".newer-*")
	if len(newer) == 0 || !strings.Contains(err.Error(), ".newer-") {
		t.Fatal("the migrated database must be kept and named:", newer, err)
	}
	backups, _ := filepath.Glob(db + ".pre-upgrade-*")
	if len(backups) != 1 {
		t.Fatal(backups)
	}
	if st, _ := os.Stat(backups[0]); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

// Items 3 and 6: the schema probe decides, whatever the versions or JSON say.
func TestSchemaProbeDecides(t *testing.T) {
	h, _ := newHubUpgrade(t)
	target := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(target, fakeHub("0.0.0-dev", meta.SchemaVersion()), 0o700)
	app := h.app()
	app.Current, app.Target = "0.0.0-dev", target
	// "newer" than a dev build by number, but it cannot open this database.
	url := hubRelease(t, "v2.6.3", fakeHub("v2.6.3", 9))
	if out, err := runUpgrade(app, "--yes", "--version", "v2.6.3", "--release-url", url); err == nil {
		t.Fatal("installed a hub that cannot open the database:", out)
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, fakeHub("0.0.0-dev", meta.SchemaVersion())) {
		t.Fatal("replaced")
	}
	// A dev hub is only replaced by a release chosen by name.
	url = hubRelease(t, "v3.0.0", fakeHub("v3.0.0", meta.SchemaVersion()))
	if _, err := runUpgrade(app, "--yes", "--release-url", url); err == nil || !strings.Contains(err.Error(), "--version") {
		t.Fatal(err)
	}
	// The JSON beside .previous claims more than the binary can do.
	app.Current = "v3.0.0"
	os.WriteFile(upgrade.PreviousPath(target), fakeHub("v2.0.0", 9), 0o700)
	os.WriteFile(upgrade.PreviousPath(target)+".json", []byte(`{"version":"v2.0.0","schema":99}`), 0o600)
	if out, err := runUpgrade(app, "--rollback", "--yes"); err == nil {
		t.Fatal("rolled back on the JSON's word:", out)
	}
}

// Item 4: only the unit running this binary counts.
func TestDatabaseFollowsTheRunningUnit(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.data, h.dataSet = "./devbox-hub-data", false
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart=/elsewhere/devbox-hub serve --data /stale\n"), 0o600)
	os.WriteFile(filepath.Join(h.systemDir, "devbox-hub.service"), []byte("[Service]\nExecStart=/bin/false\nExecStart=\nExecStart = -/opt/devbox-hub serve --data /real\n"), 0o600)
	got, err := h.database("/opt/devbox-hub")
	if err != nil || got != filepath.Join("/real", "devbox-hub.db") {
		t.Fatal(got, err)
	}
}

// Item 9: a tailnet-only hub that cannot be probed is not called healthy.
func TestTailnetHubIsUnverified(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.run = fakeSystemd("active", func() string { return "42" })
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, nil, 0o700)
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart="+exe+" serve --data "+h.data+" --tailscale\n"), 0o600)
	note, err := h.restart(context.Background(), exe, "v2.0.0")
	if err != nil || strings.Contains(note, "healthy") || !strings.Contains(note, "unverified") {
		t.Fatal(note, err)
	}
}
