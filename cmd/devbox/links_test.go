package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/manifest"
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
