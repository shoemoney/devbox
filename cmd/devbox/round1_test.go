package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/upgrade"
)

// Item 8: the old task never stops, so nothing new ever runs.
func TestWindowsRestartNeedsANewProcess(t *testing.T) {
	const exe = `C:\devbox\devbox.exe`
	h := newFakeHost(t, "windows", "")
	h.s.run = func(_ string, args ...string) ([]byte, error) {
		script := args[len(args)-1]
		switch {
		case strings.Contains(script, "Get-Process"):
			return []byte("10\r\n"), nil
		case strings.Contains(script, "Actions.Execute"):
			return []byte("Running\r\n" + exe + "\r\n"), nil
		}
		return []byte("Running\r\n"), nil
	}
	if note, err := h.s.restart(context.Background(), exe); err == nil {
		t.Fatal("reported success without a new process:", note)
	}
}

func TestWindowsRestart(t *testing.T) {
	const exe = `C:\devbox\devbox.exe`
	for _, listable := range []bool{true, false} {
		h := newFakeHost(t, "windows", "")
		pid, script := "10", ""
		h.s.run = func(_ string, args ...string) ([]byte, error) {
			c := args[len(args)-1]
			switch {
			case strings.Contains(c, "Get-Process"):
				if !listable {
					return nil, errors.New("denied")
				}
				return []byte(pid + "\r\n"), nil
			case strings.Contains(c, "Actions.Execute"):
				return []byte("Running\r\nc:\\DEVBOX\\devbox.exe\r\n"), nil
			case strings.Contains(c, "Stop-ScheduledTask"):
				script, pid = c, "11"
			}
			return []byte("Running\r\n"), nil
		}
		note, err := h.s.restart(context.Background(), exe)
		if err != nil || !strings.Contains(note, "unverified") || strings.Contains(note, "cannot be listed") == listable {
			t.Fatal(listable, note, err)
		}
		if stop, start := strings.Index(script, "-eq 'Running'"), strings.Index(script, "Start-ScheduledTask"); stop < 0 || start < stop || !strings.Contains(script, "$ErrorActionPreference='Stop'") {
			t.Fatal("start must wait for the stop:", script)
		}
	}
}

// Item 7: under sudo the user's service is named, never declared missing.
func TestUnderSudoNamesTheUsersService(t *testing.T) {
	for goos, want := range map[string]string{"linux": "systemctl --user restart", "darwin": "launchctl kickstart -k gui/1001/"} {
		h := newFakeHost(t, goos, "")
		home := t.TempDir()
		h.s.sudo = &upgrade.Invoker{Name: "ada", UID: "1001", Home: home}
		name := serviceName(filepath.Join(home, ".config", "devbox"))
		unit := filepath.Join(home, ".config", "systemd", "user", name+".service")
		if goos == "darwin" {
			unit = filepath.Join(home, "Library", "LaunchAgents", "ai.shoemoney."+name+".plist")
		}
		os.MkdirAll(filepath.Dir(unit), 0o700)
		os.WriteFile(unit, []byte("x"), 0o600)
		note, err := h.s.restart(context.Background(), "/usr/local/bin/devbox")
		if err != nil || !strings.Contains(note, want) || !strings.Contains(note, name) || !strings.Contains(note, "sudo -u ada") || len(h.calls) != 0 {
			t.Fatal(note, err, h.calls)
		}
		os.Remove(unit)
		if note, err = h.s.restart(context.Background(), "/usr/local/bin/devbox"); err != nil || strings.Contains(note, "No background service") || !strings.Contains(note, "ada") {
			t.Fatal(note, err)
		}
	}
}
