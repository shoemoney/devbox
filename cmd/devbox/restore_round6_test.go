package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/config"
)

// A vetoed publish is not a publish.
func TestPublishOfADeployedFolderFails(t *testing.T) {
	joinedConfig(t)
	src := t.TempDir()
	put(t, filepath.Join(src, "a.txt"), "v1\n")
	put(t, filepath.Join(src, ".devbox", "pinned-"+chunk.Hash([]byte("proj\x00"))), "x\n")
	cmd := publishCmd()
	cmd.SetArgs([]string{src, "proj"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage = true
	if err := cmd.Execute(); err == nil || strings.Contains(out.String(), "pushed") {
		t.Fatalf("err = %v, output %q", err, out.String())
	}
}

// Preparing once is not enough: the hub may since hold files under a link.
func TestDowngradeChecksTheHubAsItIsNow(t *testing.T) {
	joinedConfig(t)
	src, box, other := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "data", "f"), "f\n")
	if err := os.Symlink("data", filepath.Join(src, "assets")); err != nil {
		t.Skip(err)
	}
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	mustRun(t, linksCmd(), "prepare-downgrade")
	gate := linksGate(noServices)
	ctx := context.Background()
	if err := gate.Refuse(ctx, "/x/devbox", "v2.6.3"); err != nil {
		t.Fatal("prepared:", err)
	}
	mustRun(t, mountCmd(), "proj", other)
	if err := os.Remove(filepath.Join(other, "assets")); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(other, "assets.devboxlink"))
	put(t, filepath.Join(other, "assets", "logo"), "logo\n")
	mustRun(t, mountCmd(), "proj", other)
	// Only the first box is asked about.
	dir, _ := config.Dir()
	d, err := config.LoadDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Mounts = d.Mounts[:0:0]
	d2, _ := config.LoadDaemon(dir)
	for _, m := range d2.Mounts {
		if m.Local == box {
			d.Mounts = append(d.Mounts, m)
		}
	}
	if err := config.SaveDaemon(dir, d); err != nil {
		t.Fatal(err)
	}
	if err := gate.Refuse(ctx, "/x/devbox", "v2.6.3"); err == nil || !strings.Contains(err.Error(), "assets") {
		t.Fatalf("err = %v", err)
	}
}

// The binary may serve several configurations; each must be prepared.
func TestDowngradeChecksEveryConfigurationOfTheBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("linux service fixture")
	}
	joinedConfig(t)
	const exe = "/usr/local/bin/devbox"
	h := newFakeHost(t, "linux", exe)
	otherXDG := filepath.Join(t.TempDir(), "other $x")
	otherDir := filepath.Join(otherXDG, "devbox")
	mount := t.TempDir()
	if err := config.SaveDaemon(otherDir, config.Daemon{Mounts: []config.Mount{{Share: "s", Local: mount}}}); err != nil {
		t.Fatal(err)
	}
	p, err := planService("linux", h.s.home, otherDir, exe, "u", "501", true)
	if err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(h.s.home, ".config", "systemd", "user", filepath.Base(p.path))
	put(t, unit, p.content)
	gate := linksGate(func() (clientService, error) { return h.s, nil })
	err = gate.Refuse(context.Background(), exe, "v2.6.3")
	if err == nil || !strings.Contains(err.Error(), mount) || !strings.Contains(err.Error(), "XDG_CONFIG_HOME=") {
		t.Fatalf("err = %v", err)
	}
	if err := gate.Refuse(context.Background(), "/elsewhere/devbox", "v2.6.3"); err != nil {
		t.Fatal("another binary's configuration counted:", err)
	}
	put(t, unit, "[Service]\nExecStart=\""+exe+"\" something else\n")
	if err := gate.Refuse(context.Background(), exe, "v2.6.3"); err == nil {
		t.Fatal("a service with an unknown configuration was ignored")
	}
}

func noServices() (clientService, error) {
	return clientService{goos: "plan9", home: os.TempDir()}, nil
}

// Asking whether a downgrade is safe changes nothing.
func TestDowngradeGateWritesNothing(t *testing.T) {
	joinedConfig(t)
	src, box := t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "f"), "f\n")
	if err := os.Symlink("f", filepath.Join(src, "l")); err != nil {
		t.Skip(err)
	}
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	mustRun(t, linksCmd(), "prepare-downgrade")
	stub := filepath.Join(box, "l.devboxlink")
	if err := os.Remove(stub); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(box, ".devbox", "keep-stubs")
	before, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := linksGate(noServices).Refuse(context.Background(), "/x/devbox", "v2.6.3"); err == nil {
		t.Error("passed with a stub missing")
	}
	if _, err := os.Lstat(stub); err == nil {
		t.Error("the check wrote the stub")
	}
	if after, _ := os.Stat(marker); !after.ModTime().Equal(before.ModTime()) {
		t.Error("the check rewrote the marker")
	}
}

// Not knowing which services exist is not the same as there being none.
func TestDowngradeGateRefusesWhenServicesCannotBeListed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("linux service fixture")
	}
	joinedConfig(t)
	ctx := context.Background()
	broken := func() (clientService, error) { return clientService{}, os.ErrPermission }
	if err := linksGate(broken).Refuse(ctx, "/x/devbox", "v2.6.3"); err == nil {
		t.Error("no host: passed")
	}
	h := newFakeHost(t, "linux", "/x/devbox")
	units := filepath.Join(h.s.home, ".config", "systemd", "user")
	if err := os.MkdirAll(filepath.Join(units, "devbox-dir.service"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linksGate(func() (clientService, error) { return h.s, nil }).Refuse(ctx, "/x/devbox", "v2.6.3"); err == nil {
		t.Error("unreadable unit: passed")
	}
	w := newFakeHost(t, "windows", "")
	w.s.run = func(string, ...string) ([]byte, error) { return nil, os.ErrDeadlineExceeded }
	if err := linksGate(func() (clientService, error) { return w.s, nil }).Refuse(ctx, `C:\x\devbox.exe`, "v2.6.3"); err == nil {
		t.Error("powershell failed: passed")
	}
}

// Unmount removes no deploy mark unless it can read all of them.
func TestUnmountReadsEveryMarkFirst(t *testing.T) {
	joinedConfig(t)
	src, one, two := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "a"), "a\n")
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", one)
	mustRun(t, mountCmd(), "proj", two)
	name := "pinned-" + chunk.Hash([]byte("proj\x00"))
	put(t, filepath.Join(one, ".devbox", name), "x\n")
	if err := os.MkdirAll(filepath.Join(two, ".devbox", name), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := unmountCmd()
	cmd.SetArgs([]string{"proj"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage = true
	if err := cmd.Execute(); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(filepath.Join(one, ".devbox", name)); err != nil {
		t.Error("the first mount lost its mark although nothing was unmounted")
	}
}
