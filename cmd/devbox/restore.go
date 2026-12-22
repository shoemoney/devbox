package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/config"
)

// findRestoreMount picks which mount of share a restore acts on: the one named
// by --mount, else the only one, else the one containing cwd. It never guesses.
// A restore creates a new head, which a read-only mount must never do.
func findRestoreMount(mounts []config.Mount, share, named, cwd string) (config.Mount, error) {
	var ours []config.Mount
	for _, m := range mounts {
		if m.Share == share {
			ours = append(ours, m)
		}
	}
	if len(ours) == 0 {
		return config.Mount{}, fmt.Errorf("no mount for share %q — mount it first: devbox mount %s <dir>", share, share)
	}
	var found []config.Mount // more than one is ambiguous, never guessed
	switch {
	case named != "":
		want := realPath(named)
		for _, m := range ours {
			if realPath(m.Local) == want {
				found = append(found, m)
			}
		}
	case len(ours) == 1:
		found = ours
	default:
		here, depth := realPath(cwd), -1
		for _, m := range ours {
			local := realPath(m.Local)
			if rel, err := filepath.Rel(local, here); err != nil || !filepath.IsLocal(rel) || len(local) < depth {
				continue
			}
			if len(local) > depth {
				found, depth = nil, len(local)
			}
			found = append(found, m)
		}
	}
	if len(found) > 1 {
		var list strings.Builder
		for _, m := range found {
			fmt.Fprintf(&list, "\n  %s  (share path /%s)", m.Local, m.Subpath)
		}
		return config.Mount{}, fmt.Errorf("share %q is mounted more than once in that folder, so nothing was changed. "+
			"Recommended: keep one of these mounts (devbox unmount %s, then mount the one you want):%s", share, share, list.String())
	}
	var chosen *config.Mount
	if len(found) == 1 {
		chosen = &found[0]
	}
	if chosen == nil {
		var list strings.Builder
		for _, writable := range []bool{true, false} {
			for _, m := range ours {
				if m.ReadOnly == writable {
					continue
				}
				if writable {
					fmt.Fprintf(&list, "\n  --mount %s  (share path /%s)", shellArg(m.Local), m.Subpath)
				} else {
					fmt.Fprintf(&list, "\n  %s  (read-only, cannot restore)", m.Local)
				}
			}
		}
		return config.Mount{}, fmt.Errorf("share %q has no single mount to restore into here, so nothing was changed. "+
			"Recommended: add --mount with the folder you mean, or run the command inside it:%s", share, list.String())
	}
	if chosen.ReadOnly {
		return config.Mount{}, fmt.Errorf("%s is mounted read-only, so nothing was changed. "+
			"Recommended: restore from a writable mount (--mount <dir>) or another box. Or pin only this box to that version: devbox deploy %s <snapshot>", chosen.Local, share)
	}
	return *chosen, nil
}

// realPath is dir made absolute with its symlinks resolved, as far as it exists.
func realPath(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	if parent := filepath.Dir(dir); parent != dir {
		return filepath.Join(realPath(parent), filepath.Base(dir))
	}
	return dir
}
