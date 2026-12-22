package main

import (
	"strings"
	"testing"
)

// Item 4: PowerShell process names never end in .exe, whatever its case.
func TestWindowsProcessNameDropsExeInAnyCase(t *testing.T) {
	h := newFakeHost(t, "windows", "")
	var script string
	h.s.run = func(_ string, args ...string) ([]byte, error) {
		script = args[len(args)-1]
		return nil, nil
	}
	h.s.windowsProcesses(`C:\d\DEVBOX.EXE`)
	if !strings.Contains(script, "-Name 'DEVBOX' ") {
		t.Fatal(script)
	}
}
