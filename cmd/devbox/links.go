package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
)

// linkScan loads the settings and guard once for any number of mounts.
type linkScan struct {
	defaults bool
	guard    *secret.Guard
}

func newLinkScan(dir string) (linkScan, error) {
	guard, err := loadGuard(dir)
	if err != nil {
		return linkScan{}, err
	}
	settings, err := config.LoadSettings(dir)
	return linkScan{settings.Sync.IgnoreDefaults, guard}, err
}

// skipped lists the symlinks of one mount that are not synced, applying the
// same settings and filters as the daemon.
func (s linkScan) skipped(m config.Mount) ([]manifest.SkippedLink, error) {
	if _, err := os.Stat(m.Local); err != nil {
		return nil, err
	}
	excludes := append([]string{}, m.Exclude...)
	if s.defaults {
		excludes = append(excludes, ignore.Defaults...)
	}
	ig, err := syncer.LoadIgnoreWith(m.Local, excludes)
	if err != nil {
		return nil, err
	}
	return manifest.SkippedLinks(m.Local, ig, s.guard)
}

func countSkippedLinks(dir string, mounts []statusMount, cfg []config.Mount) {
	scan, scanErr := newLinkScan(dir)
	type key struct{ share, subpath, local string }
	byKey := make(map[key]config.Mount, len(cfg))
	for _, m := range cfg {
		byKey[key{m.Share, m.Subpath, m.Local}] = m
	}
	for i := range mounts {
		if m, ok := byKey[key{mounts[i].Share, mounts[i].Subpath, mounts[i].Local}]; ok {
			links, err := []manifest.SkippedLink(nil), scanErr
			if err == nil {
				links, err = scan.skipped(m)
			}
			if err != nil { // unknown, which is not the same as none
				mounts[i].SkippedLinks, mounts[i].SkippedLinksError = -1, err.Error()
				continue
			}
			mounts[i].SkippedLinks = len(links)
		}
	}
}

// printSkippedLinks adds nothing to status output unless a link is left out.
func printSkippedLinks(out io.Writer, dir string, mounts []config.Mount) {
	scan, err := newLinkScan(dir)
	if err != nil {
		fmt.Fprintf(out, "⚠️  symlinks not checked: %v\n", err)
		return
	}
	for _, m := range mounts {
		links, err := scan.skipped(m)
		if err != nil {
			fmt.Fprintf(out, "⚠️  %s: could not check symlinks in %s: %v — recommended: devbox doctor\n", m.Share, m.Local, err)
		} else if len(links) > 0 {
			fmt.Fprintf(out, "⚠️  %s: %d symlink(s) not synced in %s — recommended: devbox doctor (lists each one and why)\n", m.Share, len(links), m.Local)
		}
	}
}

// doctorListLimit keeps a tree full of absolute links readable.
const doctorListLimit = 20

func checkSkippedLinks(check func(ok, warn bool, name, detail string), dir string, mounts []config.Mount) {
	scan, err := newLinkScan(dir)
	if err != nil {
		check(false, true, "symlinks", "not checked: "+err.Error())
		return
	}
	for _, m := range mounts {
		name := "symlinks " + m.Share + " -> " + m.Local
		links, err := scan.skipped(m)
		if err != nil {
			check(false, true, name, "could not scan: "+err.Error()+"\n     next: fix the path above, then rerun devbox doctor")
			continue
		}
		if len(links) == 0 {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d not synced:", len(links))
		for i, l := range links {
			if i == doctorListLimit {
				fmt.Fprintf(&b, "\n     … and %d more", len(links)-i)
				break
			}
			fmt.Fprintf(&b, "\n     %s -> %s (%s)", l.Path, l.Target, l.Reason)
		}
		if manifest.SymlinksEnabled() {
			b.WriteString("\n     next (recommended): replace each with a relative link that stays inside the mount (ln -sfn ../target name)" +
				"\n     or add it to .devignore to stop this warning, or leave it: it stays local and untouched")
		} else {
			b.WriteString("\n     next (recommended): remove `symlinks = false` from [sync] in config.toml and restart the daemon" +
				"\n     or leave it off: links stay local, and other boxes' links are kept on the hub")
		}
		check(false, true, name, b.String())
	}
	if !canSymlink() {
		check(false, true, "symlink creation", "this system refuses to create symlinks; synced links arrive as small *.devboxlink files"+
			"\n     next (recommended): on Windows enable Developer Mode, then restart the daemon"+
			"\n     or keep the files: they round-trip to other boxes unchanged")
	}
}

func canSymlink() bool {
	tmp, err := os.MkdirTemp("", "devbox-doctor-link-")
	if err != nil {
		return true // the other checks report an unusable temp dir
	}
	defer os.RemoveAll(tmp)
	return os.Symlink("target", filepath.Join(tmp, "link")) == nil
}

// printUnwritten names what restore or deploy left beside a symlink.
func printUnwritten(out io.Writer, skipped []string) {
	for _, p := range skipped {
		fmt.Fprintf(out, "⚠️  not written (a symlink is there): %s\n", p)
	}
	if len(skipped) > 0 {
		fmt.Fprintln(out, "next (recommended): move that link aside and run the command again\nor leave it: the files stay on the hub")
	}
}
