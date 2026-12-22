//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

// fakeSystemd answers the systemctl calls a verify makes.
func fakeSystemd(state string, pid func() string) func(string, ...string) ([]byte, error) {
	return func(_ string, args ...string) ([]byte, error) {
		switch {
		case strings.Contains(strings.Join(args, " "), "MainPID"):
			return []byte(pid() + "\n"), nil
		case args[len(args)-2] == "is-active" && state != "active":
			return []byte(state + "\n"), errors.New("exit 3")
		}
		return []byte(state + "\n"), nil
	}
}

// tailnetRestart runs the restart of a tailnet-only hub with nothing to probe.
func tailnetRestart(t *testing.T, h *hubUpgrade) (string, error) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, nil, 0o700)
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart="+exe+" serve --data "+h.data+" --tailscale\n"), 0o600)
	return h.restart(context.Background(), exe, "v2.0.0")
}

// Item 2: a crash loop is not health.
func TestCrashLoopIsNotHealthy(t *testing.T) {
	for name, run := range map[string]func(string, ...string) ([]byte, error){
		"activating": fakeSystemd("activating", func() string { return "0" }),
		"new pid every look": func() func(string, ...string) ([]byte, error) {
			n := 100
			return fakeSystemd("active", func() string { n++; return strings.Repeat("1", 1+n%5) })
		}(),
	} {
		h, _ := newHubUpgrade(t)
		h.run = run
		if note, err := tailnetRestart(t, h); err == nil {
			t.Errorf("%s: accepted: %s", name, note)
		}
	}
	h, _ := newHubUpgrade(t)
	h.run = fakeSystemd("active", func() string { return "42" })
	h.wait = 20 * time.Second
	start := time.Now()
	note, err := tailnetRestart(t, h)
	if err != nil || !strings.Contains(note, "unverified") || time.Since(start) > 5*time.Second {
		t.Fatal(note, err, time.Since(start))
	}
}

// Item 3: releases that cannot say which schema they open are still known.
func TestOldReleasesHaveKnownSchemas(t *testing.T) {
	for v, ok := range map[string]bool{"v2.6.3": true, "v2.4.0": true, "v2.3.0": false, "v9.9.9": false} {
		h, data := newHubUpgrade(t)
		makeV9(t, filepath.Join(data, "devbox-hub.db"))
		target := filepath.Join(t.TempDir(), "devbox-hub")
		os.WriteFile(target, fakeHub("v3.0.0", meta.SchemaVersion()), 0o700)
		app := h.app()
		app.Target = target
		// Like 2.6.3, this binary does not know --schema.
		old := []byte("#!/bin/sh\n[ -n \"$2\" ] && exit 1\necho 'devbox-hub " + v + "'\n")
		out, err := runUpgrade(app, "--yes", "--version", v, "--release-url", hubRelease(t, v, old))
		if (err == nil) != ok {
			t.Errorf("%s over a v9 database: %v\n%s", v, err, out)
		}
		if err != nil && v == "v9.9.9" && strings.Contains(err.Error(), "restore") {
			t.Errorf("recovery text loops for a binary that cannot say: %v", err)
		}
	}
}

// Item 4: the live path is never left without a database.
func TestFailedRestoreKeepsADatabase(t *testing.T) {
	_, data := newHubUpgrade(t)
	db := filepath.Join(data, "devbox-hub.db")
	if err := meta.CopyDatabase(db, db+".bak"); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(db+"-shm", "x"), 0o700) // cannot be removed
	if _, err := restoreDatabase(db, db+".bak"); err == nil {
		t.Fatal("expected a failure")
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatal("no database left:", err)
	}
}

// Item 5: a guessed database is not good enough, and no backup is claimed.
func TestGuessedDatabaseIsRefused(t *testing.T) {
	for _, stale := range []bool{false, true} {
		h, _ := newHubUpgrade(t)
		dir := t.TempDir()
		if stale {
			d, err := meta.Open(filepath.Join(dir, "devbox-hub.db"))
			if err != nil {
				t.Fatal(err)
			}
			d.Close()
		}
		h.data, h.dataSet = dir, false
		target := filepath.Join(t.TempDir(), "devbox-hub")
		os.WriteFile(target, fakeHub("v1.0.0", meta.SchemaVersion()), 0o700)
		was := version
		version = "v1.0.0"
		app := h.app()
		app.Target = target
		out, err := runUpgrade(app, "--yes", "--release-url", hubRelease(t, "v2.0.0", fakeHub("v2.0.0", meta.SchemaVersion())))
		version = was
		if err == nil || !strings.Contains(err.Error(), "--data") || strings.Contains(out, "is saved beside it") {
			t.Fatal(stale, out, err)
		}
	}
	// Given --data with no database, nothing claims a backup.
	h, _ := newHubUpgrade(t)
	h.data = t.TempDir()
	if a := h.advice("/x/devbox-hub"); strings.Contains(a, "is saved beside it") {
		t.Fatal(a)
	}
}

// kimi: HTTP_PROXY must not turn a serving hub into a rollback.
func TestProbeIgnoresProxy(t *testing.T) {
	if tr, ok := probeClient.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatal("the health probe can be sent to a proxy")
	}
}

// A serving hub that merely cannot be probed is never rolled back: that would
// revert a live database. A unit that keeps restarting still fails.
func TestUnreachableButStableHubIsUnverified(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	addr := strings.TrimPrefix(closed.URL, "http://")
	closed.Close()
	n := 0
	for name, tc := range map[string]struct {
		pid func() string
		ok  bool
	}{
		"stable":     {func() string { return "42" }, true},
		"restarting": {func() string { n++; return strconv.Itoa(100 + n/2) }, false},
	} {
		h, data := newHubUpgrade(t)
		h.run = fakeSystemd("active", tc.pid)
		exe := filepath.Join(t.TempDir(), "devbox-hub")
		os.WriteFile(exe, nil, 0o700)
		os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nExecStart="+exe+" serve --data "+data+" --listen "+addr+"\n"), 0o600)
		note, err := h.restart(context.Background(), exe, "v2.0.0")
		if (err == nil) != tc.ok || tc.ok && !strings.Contains(note, "unverified") {
			t.Error(name, note, err)
		}
	}
}
