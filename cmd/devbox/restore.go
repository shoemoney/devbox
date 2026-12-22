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
	var chosen *config.Mount
	switch {
	case named != "":
		want := realPath(named)
		for i := range ours {
			if realPath(ours[i].Local) == want {
				chosen = &ours[i]
			}
		}
	case len(ours) == 1:
		chosen = &ours[0]
	default:
		here, depth := realPath(cwd), -1
		for i := range ours {
			local := realPath(ours[i].Local)
			rel, err := filepath.Rel(local, here)
			if err == nil && filepath.IsLocal(rel) && len(local) > depth {
				chosen, depth = &ours[i], len(local)
			}
		}
	}
	if chosen == nil {
		var list strings.Builder
		for _, writable := range []bool{true, false} {
			for _, m := range ours {
				if m.ReadOnly == writable {
					continue
				}
				if writable {
					fmt.Fprintf(&list, "\n  --mount %s  (share path /%s)", m.Local, m.Subpath)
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
