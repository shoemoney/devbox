package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

// Mass-loss guard: refuse a push that deletes more than massDeleteMin files AND
// more than half of the share, after counting moved content as present. It exists
// for real mass loss (an emptied or wrong folder), not for branch switches or
// clean builds.
const (
	massDeleteMin     = 50
	allowMassDeleteFn = "allow-mass-delete"
)

// Guard syncs and pushes with delete protection. The daemon and the CLI share it.
type Guard struct {
	Dir    string // config dir (holds the one-shot allow-mass-delete file)
	Host   string
	Secret *secret.Guard
	Logf   func(string, ...any)
}

func (g *Guard) logf(f string, a ...any) {
	if g.Logf != nil {
		g.Logf(f, a...)
	}
}

// massDeleteAllowed reports an explicit confirmation: DEVBOX_ALLOW_MASS_DELETE=1,
// or a one-shot file in the config dir.
func (g *Guard) massDeleteAllowed() bool {
	if os.Getenv("DEVBOX_ALLOW_MASS_DELETE") == "1" {
		return true
	}
	f := filepath.Join(g.Dir, allowMassDeleteFn)
	if _, err := os.Stat(f); err == nil {
		os.Remove(f)
		return true
	}
	return false
}

func contentKey(e manifest.Entry) string { return fmt.Sprint(e.Size, ":", strings.Join(e.Chunks, ",")) }

// Scan compares the hub manifest at parent with the local tree. missing lists
// every hub path (local-relative) with no file at that path; lost is the subset
// whose content also exists nowhere locally (a move is not a loss). Skipped and
// secret-blocked paths, and paths the ignore rules hide, count as present.
func (g *Guard) Scan(c *transport.Client, m config.Mount, parent string, ig *ignore.Matcher, skipped []string) (missing, lost []string, total int, err error) {
	if parent == "" {
		return nil, nil, 0, nil
	}
	b, err := c.GetBlob(parent)
	if err != nil {
		return nil, nil, 0, err
	}
	head, err := manifest.Unmarshal(b)
	if err != nil {
		return nil, nil, 0, err
	}
	local, blocked, _, err := manifest.BuildWithSources(m.Local, ig, g.Secret)
	if err != nil {
		return nil, nil, 0, err
	}
	have := make(map[string]bool, len(local.Entries)+len(blocked)+len(skipped))
	content := make(map[string]bool, len(local.Entries))
	for _, e := range local.Entries {
		have[e.Path] = true
		content[contentKey(e)] = true
	}
	for _, p := range blocked {
		have[p] = true
	}
	for _, p := range skipped {
		have[p] = true
	}
	for _, e := range head.Entries {
		p := e.Path
		if m.Subpath != "" {
			if p != m.Subpath && !strings.HasPrefix(p, m.Subpath+"/") {
				continue
			}
			p = strings.TrimPrefix(p, m.Subpath+"/")
		}
		total++
		if have[p] || syncer.Ignored(ig, p) || (g.Secret != nil && g.Secret.Blocked(p)) || syncer.HiddenByLink(m.Local, p, have) {
			continue
		}
		missing = append(missing, p)
		if !content[contentKey(e)] {
			lost = append(lost, p)
		}
	}
	return missing, lost, total, nil
}

// Check returns a non-empty reason when pushing would be a mass loss.
func (g *Guard) Check(c *transport.Client, m config.Mount, parent string, ig *ignore.Matcher, skipped []string) (string, error) {
	_, lost, total, err := g.Scan(c, m, parent, ig, skipped)
	if err != nil || !(len(lost) > massDeleteMin && len(lost)*2 > total) {
		return "", err
	}
	if g.massDeleteAllowed() {
		g.logf("⚠️  %s: mass delete of %d/%d files confirmed", m.Share, len(lost), total)
		return "", nil
	}
	return fmt.Sprintf("push would delete %d of %d files; refusing. If intended, run with DEVBOX_ALLOW_MASS_DELETE=1 or create %s", len(lost), total, filepath.Join(g.Dir, allowMassDeleteFn)), nil
}

// protectPatterns turns paths into anchored ignore patterns. A path the matcher
// ignores is carried forward from the parent snapshot instead of being deleted.
func protectPatterns(paths []string) []string {
	r := strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`, "!", `\!`, "#", `\#`, " ", `\ `)
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = "/" + r.Replace(p)
	}
	return out
}

// Sync is syncer.Sync with delete protection between the pull and the push.
// With no base (fresh mount, restored state) the push adds and changes files but
// never deletes: whatever the pull could not place locally is carried forward.
// Otherwise only real mass loss is refused.
func (g *Guard) Sync(c *transport.Client, m config.Mount, base string, now int64, excludes []string, hk *hooks.Runner) (string, syncer.PullResult, error) {
	// The check and the push must see the same folder, also when the mount is a
	// symlink that is pointed elsewhere in between.
	real, err := manifest.RealRoot(m.Local)
	if err != nil {
		return base, syncer.PullResult{}, err
	}
	m.Local = real
	ig, err := syncer.LoadIgnoreWith(m.Local, excludes)
	if err != nil {
		return base, syncer.PullResult{}, err
	}
	fresh := base == ""
	saved := base // Pull needs the base actually saved, also on a retry
	for attempt := 0; attempt < syncer.MaxConflictRetries; attempt++ {
		pr, err := syncer.Pull(c, m.Local, m.Share, m.Subpath, saved, g.Host, now, ig, g.Secret, hk)
		if err != nil {
			return base, pr, err
		}
		if pr.Vetoed {
			return base, pr, nil
		}
		base = pr.Base
		pushIg := ig
		protect := append([]string{}, pr.Skipped...) // never delete what this box could not place
		if fresh {
			missing, _, _, err := g.Scan(c, m, base, ig, pr.Skipped)
			if err != nil {
				return base, pr, err
			}
			if len(missing) > 0 {
				g.logf("%s: %d hub files are not present locally; pushing without deleting them", m.Share, len(missing))
				protect = append(protect, missing...)
			}
		} else {
			reason, err := g.Check(c, m, base, ig, pr.Skipped)
			if err != nil {
				return base, pr, err
			}
			if reason != "" {
				g.logf("🛑 %s: %s", m.Share, reason)
				return base, pr, fmt.Errorf("push blocked: %s", reason)
			}
		}
		if len(protect) > 0 {
			if pushIg, err = syncer.LoadIgnoreWith(m.Local, append(append([]string{}, excludes...), protectPatterns(protect)...)); err != nil {
				return base, pr, err
			}
		}
		push, err := syncer.Push(c, m.Local, m.Share, m.Subpath, pushIg, g.Secret, base, hk)
		if err != nil {
			return base, pr, err
		}
		if push.Vetoed {
			return base, pr, nil
		}
		if push.Conflict {
			// Benign head race with another box: back off with jitter (no locks held).
			time.Sleep(syncer.ConflictBackoff(attempt))
			continue
		}
		return push.Snapshot, pr, nil
	}
	return base, syncer.PullResult{}, fmt.Errorf("sync: too many conflict retries")
}

func (d *Daemon) pushGuard() *Guard {
	return &Guard{Dir: d.dir, Host: d.host, Secret: d.guard, Logf: d.logf}
}
