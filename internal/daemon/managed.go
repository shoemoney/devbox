package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	report := func(s proto.AssignmentStatus) {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if e := c.ReportAssignment(rctx, s); e != nil && ctx.Err() == nil {
			d.logf("assignment status: %v", e)
		}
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
				if e := config.SaveDaemon(d.dir, d.cfg); e != nil {
					d.logf("save retired assignments: %v", e)
				}
			}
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
					if current != nil {
						status.Path = current.Local
						d.forgetManaged(a.Share)
					}
					if e := config.SaveDaemon(d.dir, d.cfg); e != nil {
						status.State = "error"
						status.Error = e.Error()
					} else {
						status.State = "removed"
					}
					report(status)
					continue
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
				d.cfg.Mounts = append(d.cfg.Mounts, m)
				if e = config.SaveDaemon(d.dir, d.cfg); e != nil {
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
		if len(entries) > 0 && !owned && a.PublishFrom == "" {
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
	return config.Mount{Share: a.Share, Local: root, Hub: d.cfg.Hub, ReadOnly: a.Mode == "ro", Managed: true, Revision: a.Revision}, nil
}

func (d *Daemon) reportMount(m config.Mount, state, message string) {
	if d.cfg.Hub == "" || m.Hub != d.cfg.Hub {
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
		d.logf("assignment status: %v", e)
		return
	}
	d.mu.Lock()
	d.reported[key] = status
	d.mu.Unlock()
}
