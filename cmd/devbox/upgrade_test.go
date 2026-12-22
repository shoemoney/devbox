package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/upgrade"
)

// fakeHost is a systemd or launchd box whose service and daemon are pretend.
type fakeHost struct {
	s         clientService
	calls     []string
	pid       int
	comesBack bool
	active    bool
	build     string // what the daemon reports
}

func newFakeHost(t *testing.T, goos, exe string) *fakeHost {
	t.Helper()
	home := t.TempDir()
	h := &fakeHost{pid: 10, comesBack: true, active: true}
	h.s = clientService{goos: goos, home: home, dir: filepath.Join(home, ".config", "devbox"), uid: "501",
		daemonPid: func() int { return h.pid }, answers: func() (string, bool) { return h.build, h.pid > 0 },
		wait: 300 * time.Millisecond, settle: time.Millisecond,
		run: func(name string, args ...string) ([]byte, error) {
			call := name + " " + strings.Join(args, " ")
			h.calls = append(h.calls, call)
			if strings.Contains(call, "restart") || strings.Contains(call, "kickstart") {
				h.pid = 0
				if h.comesBack {
					h.pid = 11
				}
			}
			if !h.active && (strings.Contains(call, "is-active") || strings.Contains(call, "print")) {
				return nil, os.ErrProcessDone
			}
			return []byte("state = running"), nil
		}}
	if exe != "" {
		p, err := planService(goos, home, h.s.dir, exe, "u", "501", true)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(p.path), 0o700)
		if err := os.WriteFile(p.path, []byte(p.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// restart is Begin followed by Start, without a swap.
func (s clientService) restart(ctx context.Context, exe string) (string, error) {
	c, err := clientApp(func() (clientService, error) { return s, nil }).Begin(ctx, exe, upgrade.Previous{})
	if err != nil {
		return "", err
	}
	return c.Start(ctx, "v2.0.0")
}

func TestServiceRestart(t *testing.T) {
	const exe = "/opt/my tools/100%$/devbox"
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			h := newFakeHost(t, goos, exe)
			h.build = "v2.0.0"
			note, err := h.s.restart(context.Background(), exe)
			if err != nil || !strings.Contains(note, "restarted and answering") {
				t.Fatal(note, err, h.calls)
			}
			h = newFakeHost(t, goos, exe)
			h.comesBack = false
			if _, err := h.s.restart(context.Background(), exe); err == nil {
				t.Fatal("silent daemon accepted")
			}
			h = newFakeHost(t, goos, "/elsewhere/devbox")
			if note, err := h.s.restart(context.Background(), exe); err != nil || !strings.Contains(note, "different binary") || h.pid != 10 {
				t.Fatal(note, err)
			}
			h = newFakeHost(t, goos, exe)
			h.active = false
			if note, err := h.s.restart(context.Background(), exe); err != nil || !strings.Contains(note, "not running") || h.pid != 10 {
				t.Fatal(note, err)
			}
			h = newFakeHost(t, goos, "")
			if note, err := h.s.restart(context.Background(), exe); err != nil || !strings.Contains(note, "devbox stop") || !strings.Contains(note, "still uses the old version") {
				t.Fatal(note, err)
			}
		})
	}
}

func TestInstallScriptServiceIsFound(t *testing.T) {
	h := newFakeHost(t, "linux", "")
	unit := filepath.Join(filepath.Dir(h.s.dir), "systemd", "user", "devbox.service")
	os.MkdirAll(filepath.Dir(unit), 0o700)
	os.WriteFile(unit, []byte("[Service]\nExecStart=\"/usr/local/bin/devbox\" start\n"), 0o600)
	if note, err := h.s.restart(context.Background(), "/usr/local/bin/devbox"); err != nil || !strings.Contains(note, "devbox restarted") {
		t.Fatal(note, err)
	}
}

func TestDoctorUpdateCheck(t *testing.T) {
	latest := "v2.0.0"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if latest == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(latest + "\n"))
	}))
	defer ts.Close()
	t.Setenv("DEVBOX_RELEASE_URL", ts.URL)
	old := version
	t.Cleanup(func() { version = old })
	dir := t.TempDir()
	run := func() (got []string) {
		checkUpdate(context.Background(), dir, func(ok, warn bool, name, detail string) {
			if !ok && !warn {
				t.Fatal("update check failed doctor")
			}
			got = append(got, detail)
		})
		return got
	}
	version = "v1.0.0"
	if got := run(); len(got) != 1 || !strings.Contains(got[0], "devbox upgrade") {
		t.Fatal(got)
	}
	latest = "garbage"
	if got := run(); got != nil {
		t.Fatal("invalid VERSION reported:", got)
	}
	latest = ""
	if got := run(); got != nil {
		t.Fatal(got)
	}
	latest = "v2.0.0"
	version = "0.0.0-dev"
	if got := run(); got != nil {
		t.Fatal(got)
	}
	version = "v1.0.0"
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[update]\ndisable_check = true\n"), 0o600)
	if s, err := config.LoadSettings(dir); err != nil || !s.Update.DisableCheck {
		t.Fatal(s, err)
	}
	if got := run(); got != nil {
		t.Fatal(got)
	}
}
