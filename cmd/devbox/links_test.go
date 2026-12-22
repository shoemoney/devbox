package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
)

func TestSkippedLinksAreListed(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	if err := os.Symlink("/etc", filepath.Join(root, "abs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	os.Symlink("x", filepath.Join(root, "fine"))
	m := config.Mount{Share: "s", Local: root}
	var detail []string
	check := func(ok, warn bool, name, d string) {
		if ok || !warn {
			t.Errorf("%s must be a warning", name)
		}
		detail = append(detail, d)
	}
	checkSkippedLinks(check, dir, []config.Mount{m})
	if len(detail) != 1 || !strings.Contains(detail[0], "abs -> /etc (absolute target)") || !strings.Contains(detail[0], "recommended") {
		t.Fatalf("detail = %q", detail)
	}
	s := []statusMount{{Share: "s", Local: root}}
	countSkippedLinks(dir, s, []config.Mount{m})
	if s[0].SkippedLinks != 1 {
		t.Fatalf("count = %d", s[0].SkippedLinks)
	}
	var out strings.Builder
	printSkippedLinks(&out, dir, []config.Mount{m})
	if !strings.Contains(out.String(), "1 symlink(s) not synced") {
		t.Fatalf("status = %q", out.String())
	}

	// [sync] symlinks = false leaves every link out and says how to undo it.
	defer manifest.SetSymlinks(true)
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[sync]\nsymlinks = false\n"), 0o600)
	detail = nil
	checkSkippedLinks(check, dir, []config.Mount{m})
	if len(detail) != 1 || !strings.Contains(detail[0], "2 not synced") || !strings.Contains(detail[0], "symlinks = false") {
		t.Fatalf("detail = %q", detail)
	}
}

// A config that cannot be read must not silently turn symlink sync back on.
func TestLoadGuardFailsOnBadConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[sync\nsymlinks = false\n"), 0o600)
	if _, err := loadGuard(dir); err == nil || !strings.Contains(err.Error(), "recommended") {
		t.Fatalf("err = %v", err)
	}
}

// A scan that fails must not read as "nothing skipped".
func TestStatusSurfacesLinkScanErrors(t *testing.T) {
	dir := t.TempDir()
	m := config.Mount{Share: "s", Local: filepath.Join(dir, "gone")}
	s := []statusMount{{Share: "s", Local: m.Local}}
	countSkippedLinks(dir, s, []config.Mount{m})
	if s[0].SkippedLinks != -1 || s[0].SkippedLinksError == "" {
		t.Fatalf("status = %+v", s[0])
	}
	var out strings.Builder
	printSkippedLinks(&out, dir, []config.Mount{m})
	if !strings.Contains(out.String(), "could not check symlinks") || !strings.Contains(out.String(), "recommended") {
		t.Fatalf("status = %q", out.String())
	}
}

func TestLinksCommandListsAndPreparesStubs(t *testing.T) {
	cfg, root := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "devbox")
	if err := os.Symlink("f", filepath.Join(root, "l")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	os.Symlink("/etc", filepath.Join(root, "abs"))
	os.WriteFile(filepath.Join(root, "mine"+manifest.LinkSuffix), manifest.EncodeLink("f"), 0o644)
	// Pinned: no hub is contacted.
	if err := config.SaveDaemon(dir, config.Daemon{Mounts: []config.Mount{{Share: "s", Local: root, Pinned: true}}}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := linksCmd()
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("links %v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	got := run()
	for _, want := range []string{"synced      l -> f", "not synced  abs -> /etc", "mine.devboxlink will be treated as a link"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	stub := filepath.Join(root, "l"+manifest.LinkSuffix)
	for range 2 { // idempotent
		if got = run("prepare-downgrade"); !strings.Contains(got, "1 link(s) ready") || !strings.Contains(got, "every box") {
			t.Fatalf("prepare:\n%s", got)
		}
		if b, err := os.ReadFile(stub); err != nil || string(b) != string(manifest.EncodeLink("f")) {
			t.Fatalf("stub = %q %v", b, err)
		}
	}
	run("prepare-downgrade", "--undo")
	if _, err := os.Lstat(stub); !os.IsNotExist(err) {
		t.Fatal("--undo left the stub")
	}
}

func TestPrintUnwrittenSaysWhy(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("x", filepath.Join(root, "d")); err != nil {
		t.Skip(err)
	}
	guard, _ := secret.New(nil)
	var out strings.Builder
	printUnwritten(&out, root, guard, []string{".env", "d/f"})
	got := out.String()
	if !strings.Contains(got, "secret guard protects it): .env") || !strings.Contains(got, "symlink is there): d/f") {
		t.Fatalf("output:\n%s", got)
	}
}
