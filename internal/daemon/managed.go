package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/pkg/proto"
)

type mountWorker struct {
	m      config.Mount
	cancel context.CancelFunc
	done   chan struct{}
}

// runManaged owns mount lifetimes. A replacement is joined before it starts,
// so mode/path/removal changes cannot race an old mount's sync operation.
func (d *Daemon) runManaged(ctx context.Context) {
	workers := map[string]*mountWorker{}
	start := func(m config.Mount) {
		cctx, cancel := context.WithCancel(ctx)
		w := &mountWorker{m: m, cancel: cancel, done: make(chan struct{})}
		workers[mountKey(m)] = w
		go func() { defer close(w.done); d.runMount(cctx, m) }()
	}
	stop := func(k string) { w := workers[k]; w.cancel(); <-w.done; delete(workers, k) }
	for _, m := range d.cfg.Mounts {
		if !m.Managed {
			start(m)
		}
	}
	defer func() {
		for k := range workers {
			stop(k)
		}
	}()
	if d.cfg.Hub == "" || d.cfg.Bearer == "" {
		<-ctx.Done()
		return
	}
	c := d.management
	report := func(s proto.AssignmentStatus) bool {
		if d.statusUnsupportedNow() {
			return true // older hub without the status endpoint; nothing to retry
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if e := c.ReportAssignment(rctx, s); e != nil {
			if d.noteStatusErr(e) {
				return true
			}
			if ctx.Err() == nil {
				d.logf("assignment status: %v", e)
			}
			return false
		}
		return true
	}
	for _, m := range d.cfg.Mounts {
		if !m.Managed {
			d.reportMount(m, "manual", "")
		}
	}

	triggers := make(chan struct{}, 1)
	nudge := func() {
		select {
		case triggers <- struct{}{}:
		default:
		}
	}
	var events sync.WaitGroup
	events.Add(1)
	defer events.Wait()
	// Child event context must be cancelled before waiting, including early exits.
	ectx, ecancel := context.WithCancel(ctx)
	defer ecancel()
	go func() {
		defer events.Done()
		backoff := time.Duration(0)
		for ectx.Err() == nil {
			e := c.ManagedEvents(ectx, func(ev proto.Event) {
				if ev.Kind == "assignments" {
					nudge()
					d.nudgeShare("")
					return
				}
				d.nudgeShare(ev.Share)
			}, func() {
				d.mu.Lock()
				d.reported = map[string]proto.AssignmentStatus{}
				d.mu.Unlock()
				nudge()
				d.nudgeShare("")
			})
			if ectx.Err() != nil {
				return
			}
			d.logf("hub events reconnect: %v", e)
			backoff = nextBackoff(backoff)
			select {
			case <-ectx.Done():
				return
			case <-time.After(jittered(backoff)):
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-triggers:
			rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			assignments, e := c.Assignments(rctx)
			cancel()
			if e != nil {
				d.logf("assignments: %v", e)
				continue
			}
			desired := map[string]bool{}
			for _, a := range assignments {
				desired[a.Share] = true
			}
			// A full desired-state response also retires mounts whose records
			// disappeared (for example after restoring an older hub backup).
			stale := []string{}
			for _, m := range d.cfg.Mounts {
				if m.Managed && !desired[m.Share] {
					d.clearBase(m)
					stale = append(stale, m.Share)
					if workers[mountKey(m)] != nil {
						stop(mountKey(m))
					}
				}
			}
			for _, share := range stale {
				d.forgetManaged(share)
			}
			if len(stale) > 0 {
				if e := d.saveManaged(); e != nil {
					d.logf("save retired assignments: %v", e)
				}
			}
			// Retire removed workers before reusing their folders, regardless of share name order.
			sort.SliceStable(assignments, func(i, j int) bool { return assignments[i].Desired == "removed" && assignments[j].Desired != "removed" })
			for _, a := range assignments {
				if ctx.Err() != nil {
					return
				}
				var current *config.Mount
				for _, m := range d.cfg.Mounts {
					if m.Managed && m.Share == a.Share {
						v := m
						current = &v
						break
					}
				}
				if current != nil && current.Revision == a.Revision && workers[mountKey(*current)] != nil {
					continue
				}
				// Stop first; even an invalid replacement must not keep an obsolete rw worker.
				if current != nil {
					if workers[mountKey(*current)] != nil {
						stop(mountKey(*current))
					}
				}
				status := proto.AssignmentStatus{Share: a.Share, Mode: a.Mode, Managed: true, Revision: a.Revision, Path: a.Path}
				if a.Desired == "removed" {
					if rev, ok := d.removedAcked[a.Share]; current == nil && ok && rev == a.Revision {
						continue // already reported; do not repeat on every event/reconnect
					}
					if current != nil {
						status.Path = current.Local
						// Drop the sync base with the mount: a later re-assignment of
						// the same path must start from the hub, not from this base.
						d.clearBase(*current)
						d.forgetManaged(a.Share)
					}
					if e := d.saveManaged(); e != nil {
						status.State = "error"
						status.Error = e.Error()
					} else {
						status.State = "removed"
					}
					if report(status) && status.State == "removed" {
						d.removedAcked[a.Share] = a.Revision
					}
					continue
				}
				// A restart starts with no workers, so a known mount arrives here too.
				// Its base must survive when the same folder (still carrying our
				// ownership marker) is being resumed; anything else is a new mount.
				resumed := false
				if current != nil {
					if _, e := os.Stat(filepath.Join(current.Local, ".devbox", "managed.json")); e == nil {
						resumed = true
					}
				}
				m, e := d.prepareManaged(a)
				if e != nil {
					status.State = "error"
					status.Error = e.Error()
					report(status)
					continue
				}
				status.Path = m.Local
				d.forgetManaged(a.Share)
				delete(d.removedAcked, a.Share)
				// A new mount never inherits a base left by an earlier mount of the
				// same path (older versions kept it forever): an empty base makes the
				// first sync a pull, and missing local files can never read as deletes.
				if !(resumed && current.Local == m.Local) {
					d.clearBase(m)
					if current != nil {
						d.clearBase(*current)
					}
				}
				d.cfg.Mounts = append(d.cfg.Mounts, m)
				if e = d.saveManaged(); e != nil {
					status.State = "error"
					status.Error = e.Error()
					report(status)
					continue
				}
				start(m)
			}
		}
	}
}

// saveManaged persists the managed mounts only. daemon.toml is re-read under a
// lock so CLI edits (mount, unmount, deploy, join) made since startup survive.
func (d *Daemon) saveManaged() error {
	merged, e := config.MergeManaged(d.dir, d.cfg.Mounts)
	if e != nil {
		return e
	}
	// Adopt manual-mount changes made by the CLI for later saves; the running
	// workers are untouched until restart.
	manual := []config.Mount{}
	for _, m := range merged.Mounts {
		if !m.Managed {
			manual = append(manual, m)
		}
	}
	managed := []config.Mount{}
	for _, m := range d.cfg.Mounts {
		if m.Managed {
			managed = append(managed, m)
		}
	}
	d.cfg.Mounts = append(manual, managed...)
	return nil
}

// clearBase forgets a mount's last-applied snapshot.
func (d *Daemon) clearBase(m config.Mount) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.state[mountKey(m)]; ok {
		delete(d.state, mountKey(m))
		if err := config.SaveState(d.dir, d.state); err != nil {
			d.logf("save state: %v", err)
		}
	}
}

const statusUnsupportedFor = 10 * time.Minute

func (d *Daemon) statusUnsupportedNow() bool {
	until := d.statusUnsupported.Load()
	if until == 0 {
		return false
	}
	if time.Now().UnixNano() > until {
		d.statusUnsupported.Store(0)
		return false
	}
	return true
}

// noteStatusErr remembers that the hub has no status endpoint (404), so the
// daemon stops posting a doomed request after every sync.
func (d *Daemon) noteStatusErr(e error) bool {
	// Only the router's own "404 page not found" counts; a proxy hiccup with some
	// other 404 body must not switch reports off, and the verdict expires.
	if e != nil && strings.Contains(e.Error(), "404 page not found (status 404)") {
		if d.statusUnsupported.Swap(time.Now().Add(statusUnsupportedFor).UnixNano()) == 0 {
			d.logf("hub does not support assignment status reports; pausing them for %s", statusUnsupportedFor)
		}
		return true
	}
	return false
}

func (d *Daemon) forgetManaged(share string) {
	kept := d.cfg.Mounts[:0]
	for _, m := range d.cfg.Mounts {
		if !m.Managed || m.Share != share {
			kept = append(kept, m)
		}
	}
	d.cfg.Mounts = kept
}
func (d *Daemon) nudgeShare(share string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, m := range d.mounts {
		if m.Hub == d.cfg.Hub && (share == "" || share == m.Share) {
			d.nudges[k]()
		}
	}
}

// canonicalPath resolves symlinked ancestors even when the final path is absent.
func canonicalPath(p string) (string, error) {
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		h, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		p = filepath.Join(h, p[2:])
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("use an absolute path or ~/path")
	}
	p = filepath.Clean(p)
	v, e := filepath.EvalSymlinks(p)
	if e == nil {
		return v, nil
	}
	if !os.IsNotExist(e) {
		return "", e
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	v, e = canonicalPath(parent)
	if e != nil {
		return "", e
	}
	return filepath.Join(v, filepath.Base(p)), nil
}

// checkPathPolicy keeps hub-assigned folders on this box harmless. A destination
// must sit inside the managed root unless the box opted in locally
// (allow_any_path in daemon.toml); a publish source may be anywhere except
// dot-folders under home (~/.ssh, ~/.config/autostart) and system directories.
func (d *Daemon) checkPathPolicy(root, home string, publish bool) error {
	managedRoot := d.cfg.ManagedRoot
	if managedRoot == "" {
		managedRoot = filepath.Join(home, "devbox")
	}
	mr, e := canonicalPath(managedRoot)
	if e != nil {
		return e
	}
	inside := overlaps(mr, root) && root != mr
	if !publish && !inside && !d.cfg.AllowAnyPath {
		return fmt.Errorf("path %s is outside the managed folder %s; this box only accepts assignments there unless allow_any_path = true is set in daemon.toml", root, mr)
	}
	if inside && !publish {
		return nil
	}
	// Never a folder that contains the home directory (/, /home, /Users,
	// C:\Users, the parent of home), whatever the mode.
	if overlaps(root, home) {
		return fmt.Errorf("refusing %s: it contains the home directory; choose a project folder", root)
	}
	for _, u := range userRoots {
		if strings.EqualFold(root, u) {
			return fmt.Errorf("refusing %s: it holds every user's home", root)
		}
	}
	underHome := false
	if r, e := filepath.Rel(home, root); e == nil && r != "." && !strings.HasPrefix(r, "..") {
		underHome = true
		parts := strings.Split(filepath.ToSlash(r), "/")
		for _, part := range parts {
			if strings.HasPrefix(part, ".") {
				return fmt.Errorf("refusing %s: dot-folders under the home directory hold credentials and startup files", root)
			}
		}
		for _, danger := range []string{"Library", "bin", "AppData"} {
			if strings.EqualFold(parts[0], danger) {
				return fmt.Errorf("refusing %s: ~/%s holds startup items and executables", root, danger)
			}
		}
	}
	// A folder inside this user's own home is never a system directory, even when
	// home itself lives under one (root's /root, service users under /var/lib).
	if !underHome && systemDir(root) {
		return fmt.Errorf("refusing system directory %s", root)
	}
	return nil
}

var userRoots = []string{"/home", "/Users", "/root", `C:\Users`}

var systemDirs = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev", "/proc", "/sys", "/root", "/var/lib", "/var/log", "/var/spool",
	"/System", "/Library", "/private/etc", "/private/var/db", "/Applications", `C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`, `C:\ProgramData`}

func systemDir(p string) bool {
	for _, s := range systemDirs {
		if strings.EqualFold(p, s) || strings.HasPrefix(strings.ToLower(p), strings.ToLower(s)+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func overlaps(a, b string) bool {
	r, e := filepath.Rel(a, b)
	return e == nil && (r == "." || (r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))))
}
func (d *Daemon) prepareManaged(a proto.Assignment) (config.Mount, error) {
	var m config.Mount
	if a.Mode != "rw" && a.Mode != "ro" {
		return m, fmt.Errorf("invalid assignment mode")
	}
	path := a.Path
	if a.PublishFrom != "" {
		path = a.PublishFrom
	}
	if path == "" {
		root := d.cfg.ManagedRoot
		if root == "" {
			h, e := os.UserHomeDir()
			if e != nil {
				return m, e
			}
			root = filepath.Join(h, "devbox")
		}
		path = filepath.Join(root, a.Share)
	}
	root, e := canonicalPath(path)
	if e != nil {
		return m, e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return m, e
	}
	home, e = canonicalPath(home)
	if e != nil {
		return m, e
	}
	if filepath.Dir(root) == root || root == home {
		return m, fmt.Errorf("refusing filesystem root or home directory; choose a project folder")
	}
	if e = d.checkPathPolicy(root, home, a.PublishFrom != ""); e != nil {
		return m, e
	}
	for _, other := range d.cfg.Mounts {
		if other.Managed && other.Share == a.Share && other.Local == root {
			continue
		}
		p, e := canonicalPath(other.Local)
		if e != nil {
			return m, e
		}
		if overlaps(p, root) || overlaps(root, p) {
			return m, fmt.Errorf("directory overlaps mount %s; choose a separate folder", other.Share)
		}
	}
	marker := filepath.Join(root, ".devbox", "managed.json")
	identity, _ := json.Marshal(struct{ Hub, Share string }{d.cfg.Hub, a.Share})
	b, _ := os.ReadFile(marker)
	owned := string(b) == string(identity)
	// Only a valid marker from this hub with no remaining managed assignment
	// may be retired. Unknown or foreign ownership remains a conflict.
	var previous struct{ Hub, Share string }
	retire := false
	if !owned && json.Unmarshal(b, &previous) == nil && previous.Hub == d.cfg.Hub && previous.Share != "" {
		retire = true
		for _, other := range d.cfg.Mounts {
			if other.Managed && other.Hub == previous.Hub && other.Share == previous.Share {
				retire = false
			}
		}
	}
	info, e := os.Stat(root)
	if a.PublishFrom != "" {
		if e != nil {
			return m, fmt.Errorf("publish_from must be an existing directory: %w", e)
		}
		if !info.IsDir() {
			return m, fmt.Errorf("publish_from must be a directory")
		}
	}
	if e == nil {
		if !info.IsDir() {
			return m, fmt.Errorf("mount path must be a directory")
		}
		entries, e := os.ReadDir(root)
		if e != nil {
			return m, e
		}
		if len(entries) > 0 && !owned && !retire && a.PublishFrom == "" {
			return m, fmt.Errorf("directory is non-empty and does not belong to this share; choose an empty folder (files were left untouched)")
		}
	} else if !os.IsNotExist(e) {
		return m, e
	}
	// An initial source must not be merged into an already populated share.
	if a.PublishFrom != "" && !owned {
		c := d.management
		head, e := c.Head(a.Share)
		if e != nil {
			return m, e
		}
		if head != "" {
			return m, fmt.Errorf("publish_from requires an empty share; source files were left untouched")
		}
	}
	if e = os.MkdirAll(filepath.Dir(marker), 0700); e != nil {
		return m, e
	}
	// Never follow a pre-existing metadata symlink when writing our marker.
	md, e := os.Lstat(filepath.Dir(marker))
	if e != nil {
		return m, e
	}
	if md.Mode()&os.ModeSymlink != 0 {
		return m, fmt.Errorf(".devbox must not be a symlink")
	}
	if retire {
		mi, err := os.Lstat(marker)
		if err != nil || !mi.Mode().IsRegular() {
			return m, fmt.Errorf("cannot retire managed folder ownership: marker must be a regular file")
		}
		var retired string
		for stamp := time.Now().Unix(); ; stamp++ {
			retired = fmt.Sprintf("%s.retired-%d", marker, stamp)
			if _, err := os.Lstat(retired); os.IsNotExist(err) {
				break
			} else if err != nil {
				return m, err
			}
		}
		if e = os.Rename(marker, retired); e != nil {
			return m, fmt.Errorf("cannot retire managed folder ownership: %w", e)
		}
		d.logf("retired managed folder ownership for %s to %s; every file retained", previous.Share, retired)
	}
	f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e == nil {
		_, e = f.Write(identity)
		ce := f.Close()
		if e == nil {
			e = ce
		}
	} else if owned {
		e = nil
	}
	if e != nil {
		return m, fmt.Errorf("cannot record managed folder ownership: %w", e)
	}
	mount := config.Mount{Share: a.Share, Local: root, Hub: d.cfg.Hub, ReadOnly: a.Mode == "ro", Managed: true, Revision: a.Revision}
	if a.PublishFrom != "" {
		// The source is an existing project folder: hub content must never be
		// written into its dot-directories (.git/hooks, .ssh, .vscode tasks).
		mount.Exclude = []string{".*/"}
	}
	return mount, nil
}

func (d *Daemon) reportMount(m config.Mount, state, message string) {
	if d.cfg.Hub == "" || m.Hub != d.cfg.Hub || d.statusUnsupportedNow() {
		return
	}
	if !m.Managed {
		state = "manual"
	}
	mode := "rw"
	if m.ReadOnly {
		mode = "ro"
	}
	c := d.management
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status := proto.AssignmentStatus{Share: m.Share, Path: m.Local, Mode: mode, State: state, Error: message, Managed: m.Managed, Revision: m.Revision}
	// No-op rescans must not add idle traffic. Every new revision and status
	// transition is still reported, including recovery from an error.
	key := mountKey(m)
	d.mu.Lock()
	previous, ok := d.reported[key]
	d.mu.Unlock()
	if ok && previous == status {
		return
	}
	if e := c.ReportAssignment(ctx, status); e != nil {
		if !d.noteStatusErr(e) {
			d.logf("assignment status: %v", e)
		}
		return
	}
	d.mu.Lock()
	d.reported[key] = status
	d.mu.Unlock()
}
