package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

func newHubUpgrade(t *testing.T) (*hubUpgrade, string) {
	t.Helper()
	data := t.TempDir()
	db, err := meta.Open(filepath.Join(data, "devbox-hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	return &hubUpgrade{data: data, dataSet: true, goos: "linux", systemDir: t.TempDir(), userDir: t.TempDir(),
		wait: 300 * time.Millisecond, settle: time.Millisecond}, data
}

func TestHubRollbackRefusesNewerSchema(t *testing.T) {
	h, _ := newHubUpgrade(t)
	if err := h.allowPrevious(upgrade.Previous{Schema: meta.SchemaVersion()}); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []int{0, meta.SchemaVersion() - 1} {
		err := h.allowPrevious(upgrade.Previous{Schema: schema})
		if err == nil || !strings.Contains(err.Error(), "Options:") || !strings.Contains(err.Error(), "restore the backup") {
			t.Fatal(schema, err)
		}
	}
	h.data = t.TempDir() // wrong --data must not wave a rollback through
	if err := h.allowPrevious(upgrade.Previous{Schema: meta.SchemaVersion()}); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Fatal(err)
	}
}

func TestHubDataComesFromUnit(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.data, h.dataSet = "./devbox-hub-data", false
	os.WriteFile(filepath.Join(h.systemDir, "devbox-hub.service"), []byte("[Service]\nWorkingDirectory=/srv\nExecStart=/srv/devbox-hub serve --data \\\n  hubdata --listen 0.0.0.0:8088\n"), 0o600)
	if got := h.database(); got != filepath.Join("/srv", "hubdata", "devbox-hub.db") {
		t.Fatal(got)
	}
	if !strings.Contains(h.advice(), "devbox-hub backup") {
		t.Fatal(h.advice())
	}
}

func TestHubRestart(t *testing.T) {
	reply := "ok v2.0.0\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(reply)) }))
	defer ts.Close()
	h, _ := newHubUpgrade(t)
	var calls []string
	h.run = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, nil, 0o700)
	unit := "[Service]\nExecStart=\"" + exe + "\" serve --listen " + strings.TrimPrefix(ts.URL, "http://") + "\n"
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte(unit), 0o600)

	if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "healthy") {
		t.Fatal(note, err, calls)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "systemctl --user restart devbox-hub.service") {
		t.Fatal(calls)
	}
	reply = "ok v1.0.0\n" // the old process still answering
	if _, err := h.restart(context.Background(), exe, "v2.0.0"); err == nil {
		t.Fatal("wrong version accepted")
	}
	if note, err := h.restart(context.Background(), "/other/devbox-hub", "v2.0.0"); err != nil || !strings.Contains(note, "Restart the hub") {
		t.Fatal(note, err)
	}
	// A system unit without root: tell, do not try.
	os.Remove(filepath.Join(h.userDir, "devbox-hub.service"))
	os.WriteFile(filepath.Join(h.systemDir, "devbox-hub.service"), []byte(unit), 0o600)
	calls = nil
	if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "sudo systemctl restart") || len(calls) != 1 {
		t.Fatal(note, err, calls)
	}
}

func TestDeviceLsShowsClientBuild(t *testing.T) {
	old := version
	version = "v2.7.0"
	t.Cleanup(func() { version = old })
	data := t.TempDir()
	db, err := meta.Open(filepath.Join(data, "devbox-hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.AddDevice("aaaa", "box", []byte("pub"), 1)
	db.SetDeviceClient("aaaa", "v2.6.3", "darwin", "arm64")
	db.Close()
	for _, args := range [][]string{{"ls", "--data", data}, {"ls", "--data", data, "--json"}} {
		var out bytes.Buffer
		cmd := deviceCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		want := "v2.6.3 darwin/arm64 (update available)"
		if len(args) == 4 {
			want = `"client_version": "v2.6.3"`
		}
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
}
