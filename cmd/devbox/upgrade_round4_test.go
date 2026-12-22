package main

import (
	"context"
	"strings"
	"testing"
)

// Item 10: a daemon that does not say which build it runs is not verified.
func TestRestartWithoutBuildProofIsUnverified(t *testing.T) {
	const exe = "/usr/local/bin/devbox"
	h := newFakeHost(t, "linux", exe)
	note, err := h.s.restart(context.Background(), exe)
	if err != nil || !strings.Contains(note, "unverified") {
		t.Fatal(note, err)
	}
}

// Item 11: "=" belongs to the path; a disabled task is not running.
func TestEqualsInPathAndDisabledTask(t *testing.T) {
	const exe = "/opt/channel=stable/devbox"
	h := newFakeHost(t, "linux", exe)
	if svc, reason := h.s.find(exe); svc.name == "" {
		t.Error(reason)
	}
	if !unitRuns("ExecStart=/opt/a=b/devbox start\n", "/opt/a=b/devbox", "linux") {
		t.Error("unquoted")
	}
	w := newFakeHost(t, "windows", "")
	w.s.run = func(string, ...string) ([]byte, error) {
		return []byte("Disabled\r\nresult=1\r\nC:\\d\\devbox.exe\r\n"), nil
	}
	if svc, _ := w.s.find(`C:\d\devbox.exe`); svc.name != "" {
		t.Error("a disabled task counts as running")
	}
}

// Item 10: a daemon that reports the installed build is verified.
func TestRestartVerifiesTheRunningBuild(t *testing.T) {
	const exe = "/usr/local/bin/devbox"
	for build, verified := range map[string]bool{"v2.0.0": true, "v1.0.0": false} {
		h := newFakeHost(t, "linux", exe)
		h.build = build
		note, err := h.s.restart(context.Background(), exe)
		if err != nil || strings.Contains(note, "unverified") == verified {
			t.Fatal(build, note, err)
		}
	}
}
