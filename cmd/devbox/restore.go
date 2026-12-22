package main

import (
	"fmt"

	"github.com/shoemoney/devbox/internal/config"
)

// findRestoreMount returns the first writable mount of share. A restore creates
// a new head, which a read-only mount must never do.
func findRestoreMount(mounts []config.Mount, share string) (config.Mount, error) {
	found := false
	for _, m := range mounts {
		if m.Share != share {
			continue
		}
		if !m.ReadOnly {
			return m, nil
		}
		found = true
	}
	if found {
		return config.Mount{}, fmt.Errorf("share %q is mounted read-only here, so nothing was changed. "+
			"Recommended: run the restore on a box with a writable mount. Or pin only this box to that version: devbox deploy %s <snapshot>", share, share)
	}
	return config.Mount{}, fmt.Errorf("no mount for share %q — mount it first: devbox mount %s <dir>", share, share)
}
