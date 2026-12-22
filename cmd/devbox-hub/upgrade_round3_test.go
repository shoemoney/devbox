//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

// unitFor installs a fake user unit and returns the binary it runs.
func unitFor(t *testing.T, h *hubUpgrade, flags string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, fakeHub("v1.0.0", meta.SchemaVersion()), 0o700)
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart="+exe+" serve --data "+h.data+" "+flags+"\n"), 0o600)
	return exe
}

func nowhere() string {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	return strings.TrimPrefix(s.URL, "http://")
}

// Item 1: one restart and then steady is steady.
func TestOneRestartThenSteadyIsAccepted(t *testing.T) {
	for name, flags := range map[string]string{"no endpoint": "--tailscale", "unreachable": "--listen " + nowhere()} {
		h, _ := newHubUpgrade(t)
		n := 0
		h.run = fakeSystemd("active", func() string {
			if n++; n <= 3 { // a whole stable window, then a new one
				return "42"
			}
			return "43"
		})
		exe := unitFor(t, h, flags)
		if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "unverified") {
			t.Error(name, note, err)
		}
	}
}

// Item 2: being refused entry says nothing about health.
func TestAccessDeniedIsUnverified(t *testing.T) {
	for _, status := range []int{401, 403} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		addr := strings.TrimPrefix(ts.URL, "http://")
		for _, flags := range []string{"--listen " + addr, "--tailscale --dashboard --dashboard-addr " + addr} {
			h, _ := newHubUpgrade(t)
			h.run = fakeSystemd("active", func() string { return "42" })
			exe := unitFor(t, h, flags)
			if note, err := h.restart(context.Background(), exe, "v2.0.0"); err != nil || !strings.Contains(note, "unverified") {
				t.Error(status, flags, note, err)
			}
		}
		ts.Close()
	}
	// Flags that stop trusting loopback: the dashboard is not even asked.
	for _, flags := range []string{"--dashboard-host box:8099", "--dashboard-public-url https://x", "--dashboard-trust-loopback=false", "--dashboard-addr 192.0.2.1:8099"} {
		u := hubUnit{exec: strings.Fields("devbox-hub serve --tailscale --dashboard " + flags)}
		if url, _ := probe(u); url != "" {
			t.Error(flags, url)
		}
	}
	u := hubUnit{exec: strings.Fields("devbox-hub serve --tailscale --dashboard --dashboard-host box:8099 --dashboard-trust-loopback")}
	if url, _ := probe(u); url == "" {
		t.Error("explicit trust is trusted")
	}
}

// Item 3: what can be refused without running the download is.
func TestRefusalsRunNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	bin := []byte("#!/bin/sh\ntouch '" + marker + "'\necho devbox-hub v2.0.0\n")
	for name, tc := range map[string]struct {
		asset   string
		guessed bool
		args    []string
	}{
		"guessed database": {"v2.0.0", true, []string{"--yes", "--version", "v2.0.0"}},
		"VERSION mismatch": {"v2.0.1", false, []string{"--yes", "--version", "v2.0.0"}},
		"development hub":  {"v2.0.0", false, []string{"--yes"}},
	} {
		h, _ := newHubUpgrade(t) // fresh: map order must not matter
		if tc.guessed {
			h.data, h.dataSet = filepath.Join(t.TempDir(), "guess"), false
		}
		app := h.app()
		app.Target = filepath.Join(t.TempDir(), "devbox-hub")
		os.WriteFile(app.Target, fakeHub("v1.0.0", 10), 0o700)
		if out, err := runUpgrade(app, append(tc.args, "--release-url", hubRelease(t, tc.asset, bin))...); err == nil {
			t.Error(name, out)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal(name, "ran the download before refusing")
		}
	}
}

// Item 6: the unit is wherever systemd says it is.
func TestUnitFoundByFragmentPath(t *testing.T) {
	h, data := newHubUpgrade(t)
	lib := t.TempDir()
	unit := filepath.Join(lib, "devbox-hub.service")
	os.WriteFile(unit, []byte("[Service]\nExecStart=/opt/devbox-hub serve --data /stale\n"), 0o600)
	dropin := filepath.Join(t.TempDir(), "override.conf")
	os.WriteFile(dropin, []byte("[Service]\nExecStart=\nExecStart=/opt/devbox-hub serve --data "+data+"\n"), 0o600)
	h.dataSet, h.data = false, "./devbox-hub-data"
	h.run = func(_ string, args ...string) ([]byte, error) {
		switch a := strings.Join(args, " "); {
		case strings.HasPrefix(a, "--user show"):
			return []byte("\n"), nil
		case strings.Contains(a, "FragmentPath"):
			return []byte(unit + "\n"), nil
		case strings.Contains(a, "DropInPaths"):
			return []byte(dropin + "\n"), nil
		}
		return []byte("inactive"), errors.New("exit 3")
	}
	got, err := h.database("/opt/devbox-hub")
	if err != nil || got != filepath.Join(data, "devbox-hub.db") {
		t.Fatal(got, err)
	}
}

// Items 7 and 8: what the user is told to do.
func TestAdviceUsesBackupAndRestore(t *testing.T) {
	h, _ := newHubUpgrade(t)
	exe := unitFor(t, h, "")
	if a := h.advice(exe); !strings.Contains(a, "devbox-hub backup") || !strings.Contains(a, "-backups\"") {
		t.Error("one incremental destination:", a)
	}
	err := h.schemaFits(exe, meta.SchemaVersion()-1)
	if err == nil || !strings.Contains(err.Error(), "devbox-hub restore") {
		t.Error(err)
	}
	note, err := h.restart(context.Background(), "/not/in/a/unit", "v2.0.0")
	if err != nil || !strings.Contains(note, "rebuild the image") || strings.Contains(note, "recreate the container") {
		t.Error(note, err)
	}
}

// Item 8: a restore keeps the backup's schema, or it is no way back.
func TestRestoreKeepsTheBackupsSchema(t *testing.T) {
	data, dest, out := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "restored")
	// The layout 2.6.3's `backup` wrote: a database and blobs.
	d, err := meta.Open(filepath.Join(data, "devbox-hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	makeV9(t, filepath.Join(data, "devbox-hub.db"))
	if err := meta.CopyDatabase(filepath.Join(data, "devbox-hub.db"), filepath.Join(dest, "devbox-hub.db")); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dest, "blobs"), 0o700)
	cmd := restoreCmd()
	cmd.SetArgs([]string{dest, "--data", out})
	cmd.SetOut(os.Stderr)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, err := meta.ReadSchemaVersion(filepath.Join(out, "devbox-hub.db")); err != nil || v != 9 {
		t.Fatal(v, err)
	}
}

// Found in the merge: stopping the new hub must not wait on our own data lock
// (scheduled backups take it, and shutdown waits for them).
func TestDataLockIsFreeWhileStopping(t *testing.T) {
	h, data := newHubUpgrade(t)
	held := 0
	base := fakeSystemd("active", func() string { return "42" })
	h.run = func(name string, args ...string) ([]byte, error) {
		if args[len(args)-2] == "stop" && !lockFree(data) {
			held++
		}
		return base(name, args...)
	}
	exe := unitFor(t, h, "--tailscale")
	c, err := h.begin(context.Background(), exe, previousBuild())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Revert(context.Background()); err != nil || held != 0 {
		t.Fatal(held, err)
	}
}

func lockFree(data string) bool {
	f, err := os.OpenFile(filepath.Join(data, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func previousBuild() upgrade.Previous {
	return upgrade.Previous{Version: "v1.0.0", Schema: meta.SchemaVersion()}
}
