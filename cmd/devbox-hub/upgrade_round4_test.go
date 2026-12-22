//go:build unix

package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

// migratingUpgrade is a v9 hub upgraded to a release that migrates and then
// fails its health check. accept is what the new hub does before failing.
func migratingUpgrade(t *testing.T, accept ...string) (db, target string, old []byte, calls *[]string, out string, err error) {
	t.Helper()
	was := version
	version = "v1.0.0"
	t.Cleanup(func() { version = was })
	h, data := newHubUpgrade(t)
	db = filepath.Join(data, "devbox-hub.db")
	makeV9(t, db)
	target = filepath.Join(t.TempDir(), "devbox-hub")
	old = fakeHub("v1.0.0", 9)
	os.WriteFile(target, old, 0o700)
	target, _ = filepath.EvalSymlinks(target)
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if b, _ := os.ReadFile(target); !bytes.Equal(b, old) {
			http.Error(w, "broken", 500)
			return
		}
		fmt.Fprintln(w, "ok v1.0.0")
	}))
	t.Cleanup(health.Close)
	unit := "[Service]\nExecStart=" + target + " serve --data " + data + " --listen " + strings.TrimPrefix(health.URL, "http://") + "\n"
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte(unit), 0o600)
	calls = new([]string)
	sys := fakeSystemd("active", func() string { return "42" })
	h.run = func(name string, args ...string) ([]byte, error) {
		verb := args[len(args)-2]
		*calls = append(*calls, verb)
		if b, _ := os.ReadFile(target); verb == "start" && !bytes.Equal(b, old) {
			d, err := meta.Open(db)
			if err != nil {
				return nil, err
			}
			d.Close()
			if len(accept) > 0 {
				sqlExec(t, db, accept...)
			}
		}
		return sys(name, args...)
	}
	app := h.app()
	app.Current, app.Schema, app.Target = "v1.0.0", 9, target
	out, err = runUpgrade(app, "--yes", "--release-url", hubRelease(t, "v2.0.0", fakeHub("v2.0.0", meta.SchemaVersion())))
	return db, target, old, calls, out, err
}

// Item 1: anything the new hub acknowledged stops the automatic revert.
func TestAcceptedWorkIsNotReverted(t *testing.T) {
	for name, q := range map[string]string{
		"snapshot":   `INSERT INTO snapshots(share,id,device_id,created_at,manifest_hash) VALUES('s','1','keep',1,'h')`,
		"device":     `INSERT INTO devices(id,name,pubkey) VALUES('new','x',X'02')`,
		"revocation": `UPDATE devices SET revoked=1 WHERE id='keep'`,
		"invite":     `INSERT INTO invites(token_hash,principal_id,share,role) VALUES('t','p','s',10)`,
		"member":     `INSERT INTO members(share,principal_id,role) VALUES('s','p',10)`,
	} {
		db, target, old, calls, out, err := migratingUpgrade(t, q)
		if err == nil || !strings.Contains(err.Error(), "Not rolled back") || !strings.Contains(err.Error(), "[1 recommended]") {
			t.Fatal(name, out, err)
		}
		if b, _ := os.ReadFile(target); bytes.Equal(b, old) {
			t.Fatal(name, "binary reverted")
		}
		if v, _ := meta.ReadSchemaVersion(db); v != meta.SchemaVersion() {
			t.Fatal(name, "database reverted to", v)
		}
		if n := strings.Count(strings.Join(*calls, " "), "stop"); n != 1 {
			t.Fatal(name, "the running hub was stopped again:", *calls)
		}
	}
	// What a box merely reports is not acknowledged work.
	db, _, _, _, out, err := migratingUpgrade(t, `UPDATE devices SET last_seen=99, client_version='v2.0.0'`)
	if v, _ := meta.ReadSchemaVersion(db); v != 9 {
		t.Fatal(out, err, v)
	}
}

// Item 2: a database somebody else owns is not touched.
func TestOwnedDatabaseIsRefused(t *testing.T) {
	h, data := newHubUpgrade(t)
	release, err := serveLock(data) // a hub nobody told us about
	if err != nil {
		t.Fatal(err)
	}
	exe := unitFor(t, h, "")
	os.Remove(filepath.Join(h.userDir, "devbox-hub.service"))
	if _, err := h.restart(context.Background(), exe, "v2.0.0"); err == nil || !strings.Contains(err.Error(), "Options:") {
		t.Fatal(err)
	}
	release()
	// A hub from before the serve lock only shows in SQLite itself.
	db := filepath.Join(data, "devbox-hub.db")
	other, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec(`INSERT INTO principals(id,name,created_at) VALUES('z','z',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.restart(context.Background(), exe, "v2.0.0"); err == nil {
		t.Fatal("went ahead with the database open elsewhere")
	}
	if err := meta.CopyDatabase(db, db+".bak"); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreDatabase(db, db+".bak"); err == nil {
		t.Fatal("replaced a database that is open")
	}
	if _, err := os.Stat(db + "-wal"); err != nil {
		t.Fatal("sidecar removed:", err)
	}
}

type lockWatcher struct {
	data     string
	unlocked []string
}

func (w *lockWatcher) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "fsck") && !hubRunning(w.data) {
		w.unlocked = append(w.unlocked, string(p))
	}
	return len(p), nil
}

// Item 3: the restore lock is held through the check.
func TestRestoreChecksUnderItsLock(t *testing.T) {
	data, dest, out := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "restored")
	d, err := meta.Open(filepath.Join(data, "devbox-hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	meta.CopyDatabase(filepath.Join(data, "devbox-hub.db"), filepath.Join(dest, "devbox-hub.db"))
	os.MkdirAll(filepath.Join(dest, "blobs"), 0o700)
	w := &lockWatcher{data: out}
	cmd := restoreCmd()
	cmd.SetArgs([]string{dest, "--data", out})
	cmd.SetOut(w)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.unlocked != nil {
		t.Fatal("checked without the lock:", w.unlocked)
	}
	if left, _ := filepath.Glob(filepath.Join(out, "devbox-hub.db?*")); left != nil {
		t.Fatal("restored database was opened:", left)
	}
}

// Item 4: a database that appears while the service stops is still saved.
func TestDatabaseCreatedDuringStopIsBackedUp(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.data = t.TempDir()
	db := filepath.Join(h.data, "devbox-hub.db")
	sys := fakeSystemd("active", func() string { return "42" })
	h.run = func(name string, args ...string) ([]byte, error) {
		if args[len(args)-2] == "stop" {
			d, err := meta.Open(db)
			if err != nil {
				return nil, err
			}
			d.Close()
		}
		return sys(name, args...)
	}
	exe := unitFor(t, h, "--tailscale")
	c, err := h.begin(context.Background(), exe, previousBuild())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got, _ := filepath.Glob(db + ".pre-upgrade-*"); len(got) != 1 {
		t.Fatal("no backup:", got)
	}
}

// Item 5: the last flag wins, as in serve.
func TestRepeatedFlagsLastWins(t *testing.T) {
	u := hubUnit{exec: strings.Fields("devbox-hub serve --data /stale --listen :1 --data=/real --listen=:2")}
	if d, _ := u.flag("--data"); d != "/real" {
		t.Error(d)
	}
	if url, _ := probe(u); url != "http://127.0.0.1:2/healthz" {
		t.Error(url)
	}
}

// Item 7: root never follows a link the service account planted.
func TestLocksDoNotFollowSymlinks(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("x"), 0o600)
	for name, lock := range map[string]func(string) (func(), error){".lock": dataLock, ".serve.lock": serveLock} {
		data := t.TempDir()
		os.Symlink(victim, filepath.Join(data, name))
		if release, err := lock(data); err == nil {
			release()
			t.Error(name, "followed a symlink")
		}
	}
}
