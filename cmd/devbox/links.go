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

// ignore loads a mount's rules the way the daemon layers them.
func (s linkScan) ignore(m config.Mount) (*ignore.Matcher, error) {
	if _, err := os.Stat(m.Local); err != nil {
		return nil, err
	}
	return syncer.LoadIgnoreWith(m.Local, ignore.WithDefaults(m.Exclude, s.defaults))
}

// list applies the same settings and filters as the daemon.
func (s linkScan) list(m config.Mount) (manifest.LinkList, error) {
	ig, err := s.ignore(m)
	if err != nil {
		return manifest.LinkList{}, err
	}
	return manifest.ListLinks(m.Local, ig, s.guard)
}

func (s linkScan) missingStubs(m config.Mount) ([]string, error) {
	ig, err := s.ignore(m)
	if err != nil {
		return nil, err
	}
	return syncer.MissingStubs(m.Local, ig, s.guard)
}

func notFullyPrepared(missing []string, pinned bool) string {
	orSync := "\n     or let the next sync repair them"
	if pinned {
		orSync = "" // a pinned mount never syncs
	}
	return fmt.Sprintf("not fully prepared for downgrade: %d stub file(s) missing (%s)"+
		"\n     next (recommended): devbox stop, then devbox links prepare-downgrade%s",
		len(missing), strings.Join(missing[:min(len(missing), doctorListLimit)], ", "), orSync)
}

// skipped lists the symlinks of one mount that are not synced.
func (s linkScan) skipped(m config.Mount) ([]manifest.SkippedLink, error) {
	l, err := s.list(m)
	return l.Skipped, err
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
		} else {
			mounts[i].SkippedLinks, mounts[i].SkippedLinksError = -1, "not in daemon.toml; not scanned"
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
		if syncer.KeepsStubs(m.Local) {
			fmt.Fprintf(out, "📦 %s: prepared for downgrade — staying on this version? devbox links prepare-downgrade --undo\n", m.Share)
		}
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
		list, err := scan.list(m)
		if err != nil {
			check(false, true, name, "could not scan: "+err.Error()+"\n     next: fix the path above, then rerun devbox doctor")
			continue
		}
		var pending []string
		for _, s := range list.Stubs {
			if s.BecomesLink {
				pending = append(pending, s.Path+" -> "+s.Target)
			}
		}
		if len(pending) > 0 {
			check(false, true, "stub files "+m.Share, fmt.Sprintf("%d will be treated as a link: %s"+
				"\n     next (recommended): leave them if they are links from another box\n     or, if one is your own file, change its content or rename it before the next sync",
				len(pending), strings.Join(pending[:min(len(pending), doctorListLimit)], ", ")))
		}
		if syncer.KeepsStubs(m.Local) {
			detail := "stub files are kept beside links\n     next (recommended): install the old release, if prepare-downgrade ended with ✅\n     or: devbox links prepare-downgrade --undo"
			if missing, err := scan.missingStubs(m); err != nil {
				detail = "not fully prepared: could not check: " + err.Error() + "\n     next (recommended): fix that, then devbox links prepare-downgrade"
			} else if len(missing) > 0 {
				detail = notFullyPrepared(missing, m.Pinned)
			}
			check(false, true, "downgrade "+m.Share, detail)
		}
		links := list.Skipped
		if len(links) == 0 {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d not synced:", len(links))
		for i, l := range links {
			if i == doctorListLimit {
				fmt.Fprintf(&b, "\n     … and %d more: devbox links lists them all", len(links)-i)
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

// printUnwritten names what restore or deploy left alone, and why.
func printUnwritten(out io.Writer, root string, guard *secret.Guard, skipped []string) {
	for _, p := range skipped {
		q, stub := manifest.LinkPath(p)
		switch {
		case ignore.CheckPath(p) != nil:
			fmt.Fprintf(out, "⚠️  not written (%v)\n     next (recommended): rename or remove it on the box that added it\n     or leave it: it stays on the hub and no box writes it\n", ignore.CheckPath(p))
		case guard != nil && (guard.Blocked(p) || (stub && guard.Blocked(q))):
			fmt.Fprintf(out, "⚠️  not written (the secret guard protects it): %s\n     next (recommended): leave your file as it is; it stays on this box only\n     or move it aside and run the command again\n", p)
		case manifest.HasLinkParent(root, p) || manifest.IsLink(root, p) || (stub && manifest.IsLink(root, q)):
			fmt.Fprintf(out, "⚠️  not written (a symlink is there): %s\n     next (recommended): move that link aside and run the command again\n     or leave it: the entry stays on the hub\n", p)
		default:
			fmt.Fprintf(out, "⚠️  not written (something else is there): %s\n     next (recommended): move it aside and run the command again\n     or leave it: the entry stays on the hub\n", p)
		}
	}
}
