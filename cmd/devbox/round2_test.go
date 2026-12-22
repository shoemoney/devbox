package main

import (
	"context"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/upgrade"
)

// Item 1: after a crash the service is no longer "active", but the rollback
// still has to restart and verify the one found before the swap.
func TestRestartAfterCrash(t *testing.T) {
	const exe = "/usr/local/bin/devbox"
	for _, goos := range []string{"linux", "darwin"} {
		h := newFakeHost(t, goos, exe)
		change, err := clientApp(func() (clientService, error) { return h.s, nil }).Begin(context.Background(), exe, upgrade.Previous{})
		if err != nil {
			t.Fatal(err)
		}
		h.comesBack = false
		if _, err := change.Start(context.Background(), "v2.0.0"); err == nil {
			t.Fatal("silent daemon accepted")
		}
		h.active, h.comesBack, h.calls, h.build = false, true, nil, "v1.0.0"
		note, err := change.Start(context.Background(), "v1.0.0")
		if err != nil || h.pid != 11 || !strings.Contains(note, "restarted and answering") {
			t.Fatal(goos, note, err, h.calls)
		}
	}
}

func TestCrashLoopingServiceCountsAsPresent(t *testing.T) {
	const exe = "/usr/local/bin/devbox"
	h := newFakeHost(t, "linux", exe)
	run := h.s.run
	h.s.run = func(name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "is-active") {
			return []byte("activating\n"), context.Canceled
		}
		return run(name, args...)
	}
	if svc, reason := h.s.find(exe); svc.name == "" {
		t.Fatal(reason)
	}
	if !crashedTask("Ready\r\nresult=1\r\n") || crashedTask("Ready\r\nresult=267014\r\n") {
		t.Fatal("task result")
	}
}

func TestDowngradeBelowSymlinkSyncWarns(t *testing.T) {
	for to, warn := range map[string]bool{"v2.6.3": true, "v2.7.0": false, "v2.8.0": false, "": false} {
		if got := linksCaution(to); (got != "") != warn || warn && !strings.Contains(got, "devbox links prepare-downgrade") {
			t.Errorf("%q: %q", to, got)
		}
	}
}
