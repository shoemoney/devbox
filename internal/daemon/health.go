package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/alert"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

const (
	healthEvery       = time.Minute
	healthPoll        = time.Second
	healthMinGap      = 5 * time.Second // bounds posts while a mount flaps
	healthUnsupported = time.Hour
	healthOddNotFound = 5 * time.Minute // a 404 that is not the hub router's own
)

// scrubError removes local paths and secrets from a sync error and caps its
// length. The mount's own folder stays readable as <mount>/file.
func scrubError(msg, mount, home string) string {
	for _, p := range []struct{ path, as string }{{mount, "<mount>"}, {home, "~"}} {
		if len(p.path) > 1 {
			msg = replacePath(msg, p.path, p.as)
		}
	}
	return alert.Clean(alert.Scrub(msg), proto.MaxHealthError)
}

// replacePath replaces path only where it stands as a whole path or the start
// of one: /home/user must not match inside /home/user2 or /backup/home/user.
// Anything left over is for alert.Scrub to redact.
func replacePath(msg, path, as string) string {
	const before, after = " \t\n\"'=([:", "\t\n\"':)],/\\"
	var out strings.Builder
	for {
		i := strings.Index(msg, path)
		if i < 0 {
			return out.String() + msg
		}
		end := i + len(path)
		starts := i == 0 && out.Len() == 0 || i > 0 && strings.IndexByte(before, msg[i-1]) >= 0
		// Not a space: it may continue a folder name ("/srv/work 2").
		ends := end == len(msg) || strings.IndexByte(after, msg[end]) >= 0
		if starts && ends {
			out.WriteString(msg[:i] + as)
		} else {
			out.WriteString(msg[:end])
		}
		msg = msg[end:]
	}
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
		if m.Hub != d.cfg.Hub {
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
	sort.Slice(r.Mounts, func(i, j int) bool { // failing first: they are what a cap must keep
		a, b := r.Mounts[i], r.Mounts[j]
		if (a.Error != "") != (b.Error != "") {
			return a.Error != ""
		}
		return a.Share+"\x00"+a.Subpath < b.Share+"\x00"+b.Subpath
	})
	r.Mounts = r.Mounts[:min(len(r.Mounts), proto.MaxHealthMounts)] // after sorting, so the same ones each time
	for _, l := range locals {
		if free, ok := alert.FreeBytes(l); ok && (r.FreeBytes == nil || free < *r.FreeBytes) {
			r.FreeBytes = &free
		}
	}
	// Long names and errors can exceed the byte cap below the count cap, and the
	// hub refuses the whole report then.
	for len(r.Mounts) > 0 {
		if b, err := json.Marshal(r); err != nil || len(b) <= proto.MaxHealthBytes {
			break
		}
		r.Mounts = r.Mounts[:len(r.Mounts)-1]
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

// healthBackoff says how long to stop posting after err, and why; zero keeps
// the normal pace.
func healthBackoff(err error) (time.Duration, string) {
	var status *transport.StatusError
	if !errors.As(err, &status) {
		return 0, ""
	}
	switch status.Code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return healthUnsupported, "the hub rejected this box's login; if it was removed, join it again"
	case http.StatusNotFound:
		if strings.Contains(status.Error(), "404 page not found") {
			return healthUnsupported, "hub does not support health reports"
		}
		return healthOddNotFound, "health reports answered 404"
	case http.StatusRequestEntityTooLarge:
		return healthOddNotFound, "the hub found the health report too large"
	}
	return 0, ""
}

// runHealth posts every `every`, and soon after the state changes.
func (d *Daemon) runHealth(ctx context.Context, poll, every time.Duration) {
	t := time.NewTicker(poll)
	defer t.Stop()
	var sent, blockedUntil time.Time
	last, blocked := "", ""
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
		if err == nil {
			blocked = ""
			continue
		}
		if ctx.Err() != nil {
			continue
		}
		wait, why := healthBackoff(err)
		if wait == 0 {
			d.logf("health report: %v", err)
			continue
		}
		blockedUntil = now.Add(wait)
		if why != blocked { // once, not at every retry
			blocked = why
			d.logf("%s; trying again in %s", why, wait)
		}
	}
}
