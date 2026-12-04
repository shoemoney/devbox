package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

// Mass-delete guard thresholds: a push that would delete more than massDeleteMin
// files AND more than a quarter of the share is refused until confirmed.
const (
	massDeleteMin     = 20
	massDeleteNum     = 1
	massDeleteDen     = 4
	allowMassDeleteFn = "allow-mass-delete"
)

// massDeleteAllowed reports whether the user explicitly confirmed a large
// delete: DEVBOX_ALLOW_MASS_DELETE=1, or a one-shot file in the config dir
// (touch ~/.config/devbox/allow-mass-delete).
func (d *Daemon) massDeleteAllowed() bool {
	if os.Getenv("DEVBOX_ALLOW_MASS_DELETE") == "1" {
		return true
	}
	f := filepath.Join(d.dir, allowMassDeleteFn)
	if _, err := os.Stat(f); err == nil {
		os.Remove(f)
		return true
	}
	return false
}

// deleteGuard returns a non-empty reason when pushing the local tree on top of
// parent would delete too much. fresh means this mount had no sync base when the
// cycle started: then no delete at all is pushed, because a missing local file
// there says nothing about intent.
func (d *Daemon) deleteGuard(c *transport.Client, m config.Mount, parent string, fresh bool, ig *ignore.Matcher) (string, error) {
	if parent == "" {
		return "", nil
	}
	b, err := c.GetBlob(parent)
	if err != nil {
		return "", err
	}
	head, err := manifest.Unmarshal(b)
	if err != nil {
		return "", err
	}
	local, blocked, _, err := manifest.BuildWithSources(m.Local, ig, d.guard)
	if err != nil {
		return "", err
	}
	have := make(map[string]bool, len(local.Entries)+len(blocked))
	for _, e := range local.Entries {
		have[e.Path] = true
	}
	for _, p := range blocked {
		have[p] = true
	}
	total, deleted := 0, 0
	for _, e := range head.Entries {
		p := e.Path
		if m.Subpath != "" {
			if p != m.Subpath && !strings.HasPrefix(p, m.Subpath+"/") {
				continue
			}
			p = strings.TrimPrefix(p, m.Subpath+"/")
		}
		total++
		if !have[p] && !ig.Match(p, false) {
			deleted++
		}
	}
	switch {
	case deleted == 0:
		return "", nil
	case fresh:
		return fmt.Sprintf("%d of %d files from the hub are missing locally on a mount with no sync base; refusing to push deletes", deleted, total), nil
	case deleted > massDeleteMin && deleted*massDeleteDen > total*massDeleteNum:
		if d.massDeleteAllowed() {
			d.logf("⚠️  %s: mass delete of %d/%d files confirmed", m.Share, deleted, total)
			return "", nil
		}
		return fmt.Sprintf("push would delete %d of %d files; refusing. If intended, run with DEVBOX_ALLOW_MASS_DELETE=1 or create %s", deleted, total, filepath.Join(d.dir, allowMassDeleteFn)), nil
	}
	return "", nil
}

// guardedSync is syncer.Sync with a delete guard between the pull and the push,
// enforced here so no hub (old or new) can be sent a destructive snapshot.
func (d *Daemon) guardedSync(c *transport.Client, m config.Mount, base string, now int64, ig *ignore.Matcher, hk *hooks.Runner) (string, syncer.PullResult, error) {
	fresh := base == ""
	start := base
	for attempt := 0; attempt < 5; attempt++ {
		pr, err := syncer.Pull(c, m.Local, m.Share, m.Subpath, base, d.host, now, ig, d.guard, hk)
		if err != nil {
			return base, pr, err
		}
		if pr.Vetoed {
			return base, pr, nil
		}
		base = pr.Base
		reason, err := d.deleteGuard(c, m, base, fresh, ig)
		if err != nil {
			return base, pr, err
		}
		if reason != "" {
			d.logf("🛑 %s: %s", m.Share, reason)
			if fresh {
				base = start // keep "no base" so the next cycle is a pull again
			}
			return base, pr, fmt.Errorf("push blocked: %s", reason)
		}
		push, err := syncer.Push(c, m.Local, m.Share, m.Subpath, ig, d.guard, base, hk)
		if err != nil {
			return base, pr, err
		}
		if push.Vetoed {
			return base, pr, nil
		}
		if push.Conflict {
			continue
		}
		return push.Snapshot, pr, nil
	}
	return base, syncer.PullResult{}, fmt.Errorf("sync: too many conflict retries")
}
