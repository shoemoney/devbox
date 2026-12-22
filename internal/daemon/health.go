package daemon

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/alert"
	"github.com/shoemoney/devbox/pkg/proto"
)

const (
	healthEvery       = time.Minute
	healthPoll        = time.Second
	healthMinGap      = 5 * time.Second // bounds posts while a mount flaps
	healthUnsupported = time.Hour
)

// Absolute and home-relative paths, unix and Windows. A match runs to the next
// quote or ": " so a path with spaces goes whole. URLs do not match: their
// slashes follow a colon.
var localPath = regexp.MustCompile(`(^|[\s"'=(\[])((?:~|[A-Za-z]:)?[/\\](?:[^"'\n:]|:[^ \n"'])*)`)

// scrubError removes local paths from a sync error and caps its length.
func scrubError(msg, mount, home string) string {
	for _, p := range []struct{ path, as string }{{mount, "<mount>"}, {home, "~"}} {
		if len(p.path) > 1 {
			msg = strings.ReplaceAll(msg, p.path, p.as)
		}
	}
	msg = localPath.ReplaceAllString(msg, "${1}<path>")
	return alert.Clean(msg, proto.MaxHealthError)
}

// healthSignature changes when the paused flag or a mount's failing state does.
// It is read on every poll, so it touches memory only.
func (d *Daemon) healthSignature() (paused bool, signature string) {
	d.mu.Lock()
	var mounts []string
	for k, m := range d.mounts {
		if m.Hub == d.cfg.Hub {
			mounts = append(mounts, fmt.Sprintf("%s/%s=%t", m.Share, m.Subpath, d.lastErr[k] != ""))
		}
	}
	d.mu.Unlock()
	sort.Strings(mounts)
	paused = d.paused.Load()
	return paused, fmt.Sprint(paused, mounts)
}

// healthReport builds the report for mounts on the enrolled hub.
func (d *Daemon) healthReport() (r proto.HealthReport) {
	home, _ := os.UserHomeDir()
	r.Mounts = []proto.MountHealth{}
	var locals []string
	d.mu.Lock()
	for k, m := range d.mounts {
		if m.Hub != d.cfg.Hub || len(r.Mounts) >= proto.MaxHealthMounts {
			continue
		}
		locals = append(locals, m.Local)
		msg := d.lastErr[k]
		if msg != "" {
			msg = scrubError(msg, m.Local, home)
		}
		r.Mounts = append(r.Mounts, proto.MountHealth{Share: m.Share, Subpath: m.Subpath, Error: msg, LastSync: d.lastSync[k]})
	}
	d.mu.Unlock()
	r.Paused = d.paused.Load()
	sort.Slice(r.Mounts, func(i, j int) bool {
		return r.Mounts[i].Share+"\x00"+r.Mounts[i].Subpath < r.Mounts[j].Share+"\x00"+r.Mounts[j].Subpath
	})
	for _, l := range locals {
		if free, ok := alert.FreeBytes(l); ok && (r.FreeBytes == nil || free < *r.FreeBytes) {
			r.FreeBytes = &free
		}
	}
	return r
}

// startHealth reports health to the enrolled hub until ctx ends. The returned
// func waits for the reporter to stop.
func (d *Daemon) startHealth(ctx context.Context) (wait func()) {
	done := make(chan struct{})
	if d.cfg.Hub == "" || d.cfg.Bearer == "" {
		close(done)
	} else {
		go func() {
			defer close(done)
			d.runHealth(ctx, healthPoll, healthEvery)
		}()
	}
	return func() { <-done }
}

// runHealth posts every `every`, and soon after the state changes.
func (d *Daemon) runHealth(ctx context.Context, poll, every time.Duration) {
	t := time.NewTicker(poll)
	defer t.Stop()
	var sent, blockedUntil time.Time
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		if now.Before(blockedUntil) {
			continue
		}
		_, sig := d.healthSignature()
		if !sent.IsZero() && now.Sub(sent) < every && (sig == last || now.Sub(sent) < min(healthMinGap, every)) {
			continue
		}
		r := d.healthReport()
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := d.management.ReportHealth(rctx, r)
		cancel()
		sent, last = now, sig
		switch {
		case err == nil || ctx.Err() != nil:
		case strings.Contains(err.Error(), "404 page not found (status 404)"):
			blockedUntil = now.Add(healthUnsupported)
			d.logf("hub does not support health reports; trying again in %s", healthUnsupported)
		default:
			d.logf("health report: %v", err)
		}
	}
}
