package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	gate := linksGate(func() (clientService, error) { return clientService{}, os.ErrNotExist })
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
