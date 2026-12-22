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
	"github.com/shoemoney/devbox/internal/syncer"
)

// skippedLinks lists the symlinks of one mount that are not synced, applying the
// same settings and filters as the daemon.
func skippedLinks(dir string, m config.Mount) ([]manifest.SkippedLink, error) {
	settings, err := config.LoadSettings(dir)
	if err != nil {
		return nil, err
	}
	guard, err := loadGuard(dir)
	if err != nil {
		return nil, err
	}
	excludes := append([]string{}, m.Exclude...)
	if settings.Sync.IgnoreDefaults {
		excludes = append(excludes, ignore.Defaults...)
	}
	ig, err := syncer.LoadIgnoreWith(m.Local, excludes)
	if err != nil {
		return nil, err
	}
	return manifest.SkippedLinks(m.Local, ig, guard)
}

func countSkippedLinks(dir string, mounts []statusMount, cfg []config.Mount) {
	for i := range mounts {
		for _, m := range cfg {
			if m.Share == mounts[i].Share && m.Subpath == mounts[i].Subpath && m.Local == mounts[i].Local {
				links, _ := skippedLinks(dir, m)
				mounts[i].SkippedLinks = len(links)
				break
			}
		}
	}
}

// printSkippedLinks adds nothing to status output unless a link is left out.
func printSkippedLinks(out io.Writer, dir string, mounts []config.Mount) {
	for _, m := range mounts {
		links, err := skippedLinks(dir, m)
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
	for _, m := range mounts {
		name := "symlinks " + m.Share + " -> " + m.Local
		links, err := skippedLinks(dir, m)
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
