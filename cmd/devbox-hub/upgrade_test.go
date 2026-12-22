package main

import (
	"bytes"
	"context"
	"errors"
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
		run:  func(string, ...string) ([]byte, error) { return []byte("inactive\n"), errors.New("exit 3") },
		wait: 300 * time.Millisecond, settle: time.Millisecond}, data
}

// restart runs the service part of an upgrade without a binary swap.
func (h *hubUpgrade) restart(ctx context.Context, target, want string) (string, error) {
	c, err := h.begin(ctx, target, upgrade.Previous{Version: "v1.0.0", Schema: meta.SchemaVersion()})
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.Start(ctx, want)
}

func TestHubRollbackRefusesNewerSchema(t *testing.T) {
	h, _ := newHubUpgrade(t)
	if err := h.schemaFits("/x/devbox-hub", meta.SchemaVersion()); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []int{0, meta.SchemaVersion() - 1} {
		err := h.schemaFits("/x/devbox-hub", schema)
		if err == nil || !strings.Contains(err.Error(), "Options:") || strings.Contains(err.Error(), "pre-upgrade") != (schema != 0) {
			t.Fatal(schema, err)
		}
	}
	// A hub that never started has no database: rollback is allowed.
	h.data = t.TempDir()
	if err := h.schemaFits("/x/devbox-hub", meta.SchemaVersion()); err != nil {
		t.Fatal(err)
	}
	// A guessed location does not wave anything through.
	h.data, h.dataSet = filepath.Join(t.TempDir(), "absent"), false
	if _, err := h.restart(context.Background(), "/x/devbox-hub", "v2.0.0"); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Fatal(err)
	}
	if err := h.schemaFits("/x/devbox-hub", meta.SchemaVersion()); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Fatal(err)
	}
}

func TestHubDataComesFromUnit(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.data, h.dataSet = "./devbox-hub-data", false
	unit := filepath.Join(h.systemDir, "devbox-hub.service")
	os.WriteFile(unit, []byte("[Service]\nWorkingDirectory=/srv\nExecStart=@/srv/devbox-hub hub serve --data \\\n  hubdata --listen 0.0.0.0:8088\n"), 0o600)
	got, err := h.database("/srv/devbox-hub")
	if err != nil || got != filepath.Join("/srv", "hubdata", "devbox-hub.db") {
		t.Fatal(got, err)
	}
	if !strings.Contains(h.advice("/srv/devbox-hub"), "no backup will be made") {
		t.Fatal(h.advice("/srv/devbox-hub"))
	}
	// Drop-ins override the unit.
	os.MkdirAll(unit+".d", 0o700)
	os.WriteFile(filepath.Join(unit+".d", "x.conf"), []byte("[Service]\nExecStart=\nExecStart=/srv/devbox-hub serve --data=/var/hub\n"), 0o600)
	if got, err := h.database("/srv/devbox-hub"); err != nil || got != filepath.Join("/var/hub", "devbox-hub.db") {
		t.Fatal(got, err)
	}
	// Two inactive candidates that disagree are refused.
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart=/srv/devbox-hub serve --data /other\n"), 0o600)
	if _, err := h.database("/srv/devbox-hub"); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatal(err)
	}
	// The running one wins over a leftover, and --data may not contradict it.
	h.run = func(_ string, args ...string) ([]byte, error) {
		if args[0] == "--user" {
			return []byte("inactive"), errors.New("exit 3")
		}
		return []byte("active"), nil
	}
	if got, err := h.database("/srv/devbox-hub"); err != nil || got != filepath.Join("/var/hub", "devbox-hub.db") {
		t.Fatal(got, err)
	}
	h.data, h.dataSet = "/other", true
	if _, err := h.database("/srv/devbox-hub"); err == nil || !strings.Contains(err.Error(), "installed service") {
		t.Fatal(err)
	}
	// Specifiers only systemd can expand are not guessed at.
	h.dataSet = false
	os.WriteFile(filepath.Join(unit+".d", "x.conf"), []byte("[Service]\nExecStart=\nExecStart=/srv/devbox-hub serve --data %h/hub\n"), 0o600)
	if _, err := h.database("/srv/devbox-hub"); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Fatal(err)
	}
}

func TestHubRestart(t *testing.T) {
	reply := "ok v2.0.0\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(reply)) }))
	defer ts.Close()
	h, data := newHubUpgrade(t)
	var calls []string
	h.run = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if strings.Contains(strings.Join(args, " "), "MainPID") {
			return []byte("42\n"), nil
		}
		return []byte("active\n"), nil
	}
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, nil, 0o700)
	unit := "[Service]\nExecStart=\"" + exe + "\" serve --data " + data + " --listen " + strings.TrimPrefix(ts.URL, "http://") + "\n"
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte(unit), 0o600)

	if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "healthy") {
		t.Fatal(note, err, calls)
	}
	all := strings.Join(calls, "\n")
	if !strings.Contains(all, "systemctl --user stop devbox-hub.service") || !strings.Contains(all, "systemctl --user start devbox-hub.service") {
		t.Fatal(calls)
	}
	reply = "ok v1.0.0\n" // the old process still answering
	if _, err := h.restart(context.Background(), exe, "v2.0.0"); err == nil {
		t.Fatal("wrong version accepted")
	}
	if note, err := h.restart(context.Background(), "/other/devbox-hub", "v2.0.0"); err != nil || !strings.Contains(note, "Restart the hub") {
		t.Fatal(note, err)
	}
	// Tailnet only, with a local dashboard: that is a real endpoint.
	dash := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"hub":{"version":"v2.0.0"}}`)) }))
	defer dash.Close()
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart="+exe+" serve --data "+data+" --tailscale --dashboard --dashboard-addr "+strings.TrimPrefix(dash.URL, "http://")+"\n"), 0o600)
	if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "healthy") {
		t.Fatal(note, err)
	}
	// A system unit without root: tell, do not try.
	os.Remove(filepath.Join(h.userDir, "devbox-hub.service"))
	os.WriteFile(filepath.Join(h.systemDir, "devbox-hub.service"), []byte(unit), 0o600)
	calls = nil
	note, err := h.restart(context.Background(), exe, "v2.0.0")
	if err != nil || !strings.Contains(note, "sudo systemctl restart") {
		t.Fatal(note, err)
	}
	for _, c := range calls {
		if strings.Contains(c, " stop ") || strings.Contains(c, " start ") {
			t.Fatal(calls)
		}
	}
}

func TestHubUnderSudoNamesTheUsersService(t *testing.T) {
	h, data := newHubUpgrade(t)
	home := t.TempDir()
	h.root, h.sudo = true, &upgrade.Invoker{Name: "ada", UID: "1001", Home: home}
	dir := filepath.Join(home, ".config", "systemd", "user")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "devbox-hub.service"), []byte("[Service]\nExecStart=/opt/devbox-hub serve --data "+data+"\n"), 0o600)
	note, err := h.restart(context.Background(), "/opt/devbox-hub", "v2.0.0")
	if err != nil || !strings.Contains(note, "sudo -u ada XDG_RUNTIME_DIR=/run/user/1001 systemctl --user restart devbox-hub.service") || !strings.Contains(note, "unverified") {
		t.Fatal(note, err)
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
