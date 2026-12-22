// Package alert is the hub's in-memory alerter: it turns box connections and
// health reports into incidents and sends one message when an incident starts
// and one when it ends.
//
// Nothing is persisted. After a hub restart nothing is sent for Grace, then
// whatever still holds goes out as one message. A box that has not connected
// since the restart is not reported offline.
package alert

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/shoemoney/devbox/pkg/proto"
)

// Incident kinds.
const (
	KindOffline = "offline"
	KindMount   = "mount"
	KindDisk    = "disk"
	KindHubDisk = "hub-disk"
)

// Kinds lists every kind, for flag validation and help.
var Kinds = []string{KindOffline, KindMount, KindDisk, KindHubDisk}

// Message events.
const (
	EventAlert     = "alert"
	EventRecovery  = "recovery"
	EventHeartbeat = "heartbeat" // Uptime Kuma push monitors only
	EventTest      = "test"
)

const (
	failReports = 3 // a mount error must be in more than 2 consecutive reports
	okReports   = 2
	recentLimit = 50
	// recentPerBox stops one box filling the shared history.
	recentPerBox = 10
	heartbeat    = time.Minute
	// An undelivered alert is retried after 1m, 2m, 4m, up to this.
	maxRetryWait = 30 * time.Minute
	// minApply rate-limits reports per box; a faster one waits, newest wins.
	minApply = 2 * time.Second
	// mountTTL forgets a mount its box no longer reports.
	mountTTL = 3 * time.Minute
)

// Incident is one problem, current or resolved. Times are Unix milliseconds.
type Incident struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Device     string `json:"device"`
	DeviceName string `json:"device_name"`
	Share      string `json:"share"`
	Subpath    string `json:"subpath"`
	Message    string `json:"message"`
	Since      int64  `json:"since"`
	ResolvedAt int64  `json:"resolved_at"`
	// Recovered is false for a resolved incident that only stopped being
	// reported: the box went quiet or the mount was removed.
	Recovered bool `json:"recovered"`
	Muted     bool `json:"muted"`
	Notified  bool `json:"notified"`
}

// Message is one notification. Incidents are the ones that changed; Active is
// everything announced and still open.
type Message struct {
	Event     string
	Incidents []Incident
	Active    []Incident
	// Done is set on alerts and recoveries. The receiver calls it once: true as soon as any
	// webhook accepts the message, false when all have given up.
	Done func(delivered bool)
}

// Snapshot is the GET /api/alerts body.
type Snapshot struct {
	Enabled  bool       `json:"enabled"`
	Webhooks int        `json:"webhooks"`
	Current  []Incident `json:"current"`
	Recent   []Incident `json:"recent"`
}

// Device is what the alerter needs to know about an enrolled box.
type Device struct {
	ID, Name string
	Revoked  bool
}

// Config wires an Alerter. Zero durations take the defaults.
type Config struct {
	OfflineAfter  time.Duration // 10m
	Grace         time.Duration // 3m: silence after the hub starts
	Batch         time.Duration // 30s: changes this close together share a message
	RecoverAfter  time.Duration // 1m: a box must stay connected this long to count as back
	ReportSpacing time.Duration // 30s: reports closer than this count once
	DiskMin       uint64        // 1 GiB
	Webhooks      int
	IgnoreDevices []string // id, id prefix (8+ characters) or name
	IgnoreKinds   []string
	// Subpath returns the reported subpath if the share really holds it, else "".
	// It is asked only when an incident opens. Nil shows no subpaths.
	Subpath       func(share, subpath string) string
	HideFileNames bool // replace a mount's error text, which can name files, with its general reason

	Now       func() time.Time
	Devices   func() ([]Device, error)
	Connected func() []string // device ids with a live event stream
	HubFree   func() (uint64, bool)
	Notify    func(Message) // must not block
}

type box struct {
	hadStream      bool
	lastAlive      time.Time
	connectedSince time.Time
	mounts         map[string]*mount

	lastReport, lastApplied time.Time
	pending                 *proto.HealthReport // held by the rate limit
	diskOKs                 int
	diskCounted             time.Time
}

type mount struct {
	fails, oks    int
	counted, seen time.Time
}

type incident struct {
	Incident
	changed time.Time // when the pending alert or recovery was queued
	failed  int       // sends of the pending message that no webhook accepted
	retryAt time.Time
}

// Alerter tracks incidents. Create it with New.
type Alerter struct {
	cfg     Config
	started time.Time

	mu        sync.Mutex
	boxes     map[string]*box
	names     map[string]string
	salt      [16]byte             // hides subpaths in ids
	open      map[string]*incident // condition holds now
	resolved  map[string]*incident // announced, recovery not yet sent
	flying    map[string]*incident // its alert or recovery is with the notifier
	recent    []Incident
	heartbeat time.Time
}

// New builds an Alerter.
func New(cfg Config) *Alerter {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&cfg.OfflineAfter, 10*time.Minute)
	def(&cfg.Grace, 3*time.Minute)
	def(&cfg.Batch, 30*time.Second)
	def(&cfg.RecoverAfter, time.Minute)
	def(&cfg.ReportSpacing, 30*time.Second)
	if cfg.DiskMin == 0 {
		cfg.DiskMin = 1 << 30
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	a := &Alerter{cfg: cfg, started: cfg.Now(), boxes: map[string]*box{}, names: map[string]string{},
		open: map[string]*incident{}, resolved: map[string]*incident{}, flying: map[string]*incident{}}
	_, _ = rand.Read(a.salt[:]) // never fails
	return a
}

// Run ticks until ctx ends.
func (a *Alerter) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		a.Tick()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Report folds in one health report from an authenticated device. One arriving
// within minApply of the last is held, replacing any held before it, and applied
// by a later Tick; Report then returns false.
func (a *Alerter) Report(device string, r proto.HealthReport) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.cfg.Now()
	b := a.box(device)
	b.lastAlive, b.lastReport = now, now
	if !b.lastApplied.IsZero() && now.Sub(b.lastApplied) < minApply {
		b.pending = &r
		return false
	}
	a.apply(device, b, r, now)
	return true
}

func (a *Alerter) apply(device string, b *box, r proto.HealthReport, now time.Time) {
	b.lastApplied, b.pending = now, nil
	if r.FreeBytes != nil {
		a.applyDisk(device, b, *r.FreeBytes, now)
	}
	// Known mounts first, so that those gone for good make room for new ones.
	for _, mh := range r.Mounts {
		if m := b.mounts[mh.Share+"\x00"+mh.Subpath]; m != nil {
			m.seen = now
		}
	}
	for key, m := range b.mounts {
		if now.Sub(m.seen) >= mountTTL {
			share, sub, _ := strings.Cut(key, "\x00")
			a.end(a.mountID(device, share, sub), false)
			delete(b.mounts, key)
		}
	}
	if r.Paused { // an intentionally paused box is not failing; a full disk still is
		for key, m := range b.mounts {
			share, sub, _ := strings.Cut(key, "\x00")
			a.end(a.mountID(device, share, sub), false)
			m.fails, m.oks = 0, 0
		}
	}
	for _, mh := range r.Mounts {
		key := mh.Share + "\x00" + mh.Subpath
		m := b.mounts[key]
		if m == nil {
			if len(b.mounts) >= proto.MaxHealthMounts {
				continue
			}
			m = &mount{seen: now}
			b.mounts[key] = m
		}
		if r.Paused {
			continue
		}
		if !m.counted.IsZero() && now.Sub(m.counted) < a.cfg.ReportSpacing {
			// Too soon to count again, but a change of side restarts the streak.
			if mh.Error != "" {
				m.oks = 0
			} else if mh.LastSync > 0 {
				m.fails = 0
			}
			continue
		}
		id := a.mountID(device, mh.Share, mh.Subpath)
		switch {
		case mh.Error != "":
			m.fails, m.oks, m.counted = m.fails+1, 0, now
			if m.fails >= failReports {
				sub := a.shownSubpath(id, mh.Share, mh.Subpath)
				a.raise(Incident{ID: id, Kind: KindMount, Device: device, Share: mh.Share, Subpath: sub,
					Message: fmt.Sprintf("cannot sync %s: %s", label(mh.Share, sub), a.detail(mh.Error))})
			}
		case mh.LastSync > 0:
			m.fails, m.oks, m.counted = 0, m.oks+1, now
			if m.oks >= okReports {
				a.end(id, true)
			}
		}
	}
}

// reasons are the only error text shown when file names are hidden. Picking
// from a fixed list cannot leak a name, unlike trying to cut names out.
var reasons = []struct{ find, show string }{
	{"permission denied", "permission denied"},
	{"access is denied", "permission denied"},
	{"no space left", "no space left on device"},
	{"not enough space", "no space left on device"},
	{"read-only file system", "read-only file system"},
	{"name too long", "a name is too long"},
	{"too many open files", "too many open files"},
	{"no such file", "a file or folder is missing"},
	{"cannot find the", "a file or folder is missing"},
	{"connection refused", "the hub refused the connection"},
	{"timeout", "the hub did not answer in time"},
	{"deadline exceeded", "the hub did not answer in time"},
	{"(status 401)", "the hub rejected the box's login"},
	{"(status 403)", "the hub refused access"},
}

func (a *Alerter) detail(msg string) string {
	if !a.cfg.HideFileNames {
		return Clean(msg, proto.MaxHealthError)
	}
	lower := strings.ToLower(msg)
	for _, r := range reasons {
		if strings.Contains(lower, r.find) {
			return r.show + " (file names hidden)"
		}
	}
	return "sync error (file names hidden)"
}

// applyDisk raises at once and recovers, like a mount, after two good reports.
func (a *Alerter) applyDisk(device string, b *box, free uint64, now time.Time) {
	id := KindDisk + ":" + device
	switch {
	case free < a.cfg.DiskMin:
		b.diskOKs = 0
		a.raise(Incident{ID: id, Kind: KindDisk, Device: device,
			Message: fmt.Sprintf("is low on disk space (%s free)", size(free))})
	case free < a.cfg.DiskMin+a.cfg.DiskMin/10:
		b.diskOKs = 0
	case b.diskOKs == 0 || now.Sub(b.diskCounted) >= a.cfg.ReportSpacing:
		b.diskOKs, b.diskCounted = b.diskOKs+1, now
		if b.diskOKs >= okReports {
			a.end(id, true)
		}
	}
}

// quiet ends what was only known from a box's reports, without calling it
// recovered: the box is offline or has stopped reporting.
func (a *Alerter) quiet(device string, b *box) {
	for id, in := range a.open {
		if in.Device == device && (in.Kind == KindMount || in.Kind == KindDisk) {
			a.end(id, false)
		}
	}
	b.mounts, b.pending, b.diskOKs = map[string]*mount{}, nil, 0
}

// shownSubpath decides what of a box's claimed subpath may be shown: nothing
// that the share does not hold, so no free text reaches a webhook.
func (a *Alerter) shownSubpath(id, share, sub string) string {
	for _, known := range []*incident{a.open[id], a.resolved[id]} {
		if known != nil {
			return known.Subpath // decided when it opened
		}
	}
	if sub == "" || a.cfg.HideFileNames || a.cfg.Subpath == nil {
		return "" // hidden: a subpath is a folder or file name too
	}
	return a.cfg.Subpath(share, sub)
}

// mountID keeps each subpath its own incident. Ids are published, so it carries
// a keyed hash: neither free text nor a name a viewer could confirm by guessing.
func (a *Alerter) mountID(device, share, sub string) string {
	if sub != "" {
		h := hmac.New(sha256.New, a.salt[:])
		h.Write([]byte(sub))
		sub = hex.EncodeToString(h.Sum(nil)[:6])
	}
	return KindMount + ":" + device + ":" + share + ":" + sub
}

// Tick checks connections and the hub disk, forgets removed boxes and sends
// whatever is due.
func (a *Alerter) Tick() {
	// An unreadable device list keeps the last one: the hub disk, pending
	// messages and heartbeats must not wait for the database.
	var devices []Device
	listed := false
	if a.cfg.Devices != nil {
		var err error
		devices, err = a.cfg.Devices()
		listed = err == nil
	}
	var connected []string
	if a.cfg.Connected != nil {
		connected = a.cfg.Connected()
	}
	var hubFree uint64
	hubKnown := false
	if a.cfg.HubFree != nil {
		hubFree, hubKnown = a.cfg.HubFree()
	}

	var out []Message
	defer func() { // sent unlocked: Done takes the lock
		for _, m := range out {
			a.cfg.Notify(m)
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.cfg.Now()
	if listed {
		a.forgetExcept(devices)
	}
	live := map[string]bool{}
	for _, id := range connected {
		if a.cfg.Devices != nil && a.names[id] == "" {
			continue
		}
		live[id] = true
		b := a.box(id)
		b.hadStream, b.lastAlive = true, now
		if b.connectedSince.IsZero() {
			b.connectedSince = now
		}
	}
	for id, b := range a.boxes {
		key := KindOffline + ":" + id
		if b.pending != nil && now.Sub(b.lastApplied) >= minApply {
			a.apply(id, b, *b.pending, now)
		}
		if !b.lastReport.IsZero() && now.Sub(b.lastReport) > a.cfg.OfflineAfter {
			a.quiet(id, b)
			b.lastReport = time.Time{}
		}
		if live[id] {
			if now.Sub(b.connectedSince) >= a.cfg.RecoverAfter {
				a.end(key, true)
			}
			continue
		}
		b.connectedSince = time.Time{}
		if b.hadStream && now.Sub(b.lastAlive) > a.cfg.OfflineAfter {
			a.quiet(id, b) // the offline incident takes over
			a.raise(Incident{ID: key, Kind: KindOffline, Device: id,
				Message: fmt.Sprintf("has been offline for more than %s", short(a.cfg.OfflineAfter))})
		}
	}
	if hubKnown {
		switch {
		case hubFree < a.cfg.DiskMin:
			a.raise(Incident{ID: KindHubDisk, Kind: KindHubDisk,
				Message: fmt.Sprintf("the hub's data disk is low on space (%s free)", size(hubFree))})
		case hubFree >= a.cfg.DiskMin+a.cfg.DiskMin/10:
			a.end(KindHubDisk, true)
		}
	}
	// Names, which --alert-ignore-device may use, are only known after a tick.
	for _, in := range a.open {
		in.Muted = a.muted(in.Incident)
	}
	if a.cfg.Notify != nil {
		out = a.flush(now)
	}
}

// Snapshot returns current and recently resolved incidents.
func (a *Alerter) Snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Snapshot{Enabled: true, Webhooks: a.cfg.Webhooks, Current: []Incident{}, Recent: append([]Incident{}, a.recent...)}
	for _, in := range a.open {
		s.Current = append(s.Current, a.named(in.Incident))
	}
	for i := range s.Recent {
		s.Recent[i] = a.named(s.Recent[i])
	}
	sortIncidents(s.Current)
	return s
}

// ActiveCount is the number of current, unmuted incidents.
func (a *Alerter) ActiveCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, in := range a.open {
		if !in.Muted {
			n++
		}
	}
	return n
}

func (a *Alerter) box(id string) *box {
	b := a.boxes[id]
	if b == nil {
		b = &box{mounts: map[string]*mount{}}
		a.boxes[id] = b
	}
	return b
}

// forgetExcept drops everything about boxes that are revoked or gone.
func (a *Alerter) forgetExcept(devices []Device) {
	a.names = map[string]string{}
	for _, d := range devices {
		if !d.Revoked {
			name := Clean(d.Name, 80)
			if name == "" {
				name = d.ID
			}
			a.names[d.ID] = name
		}
	}
	gone := func(id string) bool { return id != "" && a.names[id] == "" }
	for id := range a.boxes {
		if gone(id) {
			delete(a.boxes, id)
		}
	}
	for _, set := range []map[string]*incident{a.open, a.resolved} {
		for k, in := range set {
			if gone(in.Device) {
				delete(set, k)
			}
		}
	}
	a.recent = slices.DeleteFunc(a.recent, func(in Incident) bool { return gone(in.Device) })
}

func (a *Alerter) raise(in Incident) {
	if old := a.open[in.ID]; old != nil {
		old.Message = in.Message
		return
	}
	now := a.cfg.Now()
	if old := a.resolved[in.ID]; old != nil { // back before the recovery went out: same incident
		delete(a.resolved, in.ID)
		a.recent = slices.DeleteFunc(a.recent, func(r Incident) bool { return r.ID == old.ID && r.Since == old.Since })
		old.ResolvedAt, old.Recovered = 0, false
		a.open[in.ID] = old
		return
	}
	in.Since = now.UnixMilli()
	in.Muted = a.muted(in)
	a.open[in.ID] = &incident{Incident: in, changed: now}
}

// end closes an incident. Only a real recovery of an announced one is sent.
func (a *Alerter) end(id string, recovered bool) {
	in := a.open[id]
	if in == nil {
		return
	}
	now := a.cfg.Now()
	delete(a.open, id)
	in.ResolvedAt, in.Recovered, in.changed = now.UnixMilli(), recovered, now
	// A blip nobody was told about must not push real history out.
	if in.Notified || now.UnixMilli()-in.Since >= a.cfg.Batch.Milliseconds() {
		a.remember(in.Incident)
	}
	if recovered && in.Notified {
		a.resolved[id] = in
	}
}

func (a *Alerter) remember(in Incident) {
	a.recent = append([]Incident{in}, a.recent...)
	n := 0
	a.recent = slices.DeleteFunc(a.recent, func(r Incident) bool {
		if r.Device != in.Device || in.Device == "" {
			return false
		}
		n++
		return n > recentPerBox
	})
	a.recent = a.recent[:min(len(a.recent), recentLimit)]
}

func (a *Alerter) muted(in Incident) bool {
	if slices.Contains(a.cfg.IgnoreKinds, in.Kind) {
		return true
	}
	if in.Device == "" {
		return false
	}
	for _, v := range a.cfg.IgnoreDevices {
		if v == in.Device || v == a.names[in.Device] || (len(v) >= 8 && strings.HasPrefix(in.Device, v)) {
			return true
		}
	}
	return false
}

func (a *Alerter) named(in Incident) Incident {
	if n := a.names[in.Device]; n != "" {
		in.DeviceName = n
	}
	return in
}

// flush returns the alerts and recoveries that are due, each as one message.
func (a *Alerter) flush(now time.Time) (out []Message) {
	if now.Sub(a.started) < a.cfg.Grace {
		return nil
	}
	// due picks what may be sent now. Anything with a message already on its way,
	// or waiting out a failed one's backoff, stays out; so does a box not in the
	// device list read so far, in case it is revoked.
	due := func(set map[string]*incident, want func(*incident) bool) []*incident {
		var list []*incident
		ready := false
		for id, in := range set {
			held := a.cfg.Devices != nil && in.Device != "" && a.names[in.Device] == ""
			if held || a.flying[id] != nil || now.Before(in.retryAt) || !want(in) {
				continue
			}
			list = append(list, in)
			ready = ready || now.Sub(in.changed) >= a.cfg.Batch
		}
		if !ready {
			return nil
		}
		return list
	}
	alerts := due(a.open, func(in *incident) bool { return !in.Notified && !in.Muted })
	recoveries := due(a.resolved, func(*incident) bool { return true })
	for _, in := range recoveries {
		delete(a.resolved, in.ID)
		a.flying[in.ID] = in
	}
	for _, in := range alerts {
		a.flying[in.ID] = in
	}

	// Active is what is wrong and has been, or is being, announced; delivered or
	// not, so a Kuma monitor reads down while its webhook is catching up.
	active := func() []Incident {
		var list []Incident
		for id, in := range a.open {
			if (in.Notified || a.flying[id] == in || in.failed > 0) && !in.Muted {
				list = append(list, a.named(in.Incident))
			}
		}
		sortIncidents(list)
		return list
	}
	message := func(event string, list []*incident) {
		m := Message{Event: event, Active: active()}
		for _, in := range list {
			sent := a.named(in.Incident)
			sent.Notified = true // true for whoever reads this message
			m.Incidents = append(m.Incidents, sent)
		}
		sortIncidents(m.Incidents)
		m.Done = func(ok bool) { a.delivered(event, list, ok) }
		a.heartbeat = now
		out = append(out, m)
	}
	if len(recoveries) > 0 {
		message(EventRecovery, recoveries)
	}
	if len(alerts) > 0 {
		message(EventAlert, alerts)
	}
	if now.Sub(a.heartbeat) >= heartbeat {
		a.heartbeat = now
		out = append(out, Message{Event: EventHeartbeat, Active: active()})
	}
	return out
}

// delivered records what became of an alert or recovery. Only an accepted alert
// counts as notified, so only it can be followed by a recovery.
func (a *Alerter) delivered(event string, list []*incident, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.cfg.Now()
	for _, in := range list {
		delete(a.flying, in.ID)
		if !ok {
			in.failed++
			in.retryAt = now.Add(min(time.Minute<<min(in.failed-1, 10), maxRetryWait))
		}
		known := in.Device == "" || a.cfg.Devices == nil || a.names[in.Device] != ""
		cur := a.open[in.ID]
		switch {
		case event == EventAlert && ok:
			in.Notified, in.failed, in.retryAt = true, 0, time.Time{}
			switch {
			case in.ResolvedAt == 0: // still open
			case cur != nil: // cleared and came back while the alert was on its way
				a.absorb(cur, in)
			default:
				for i := range a.recent {
					if a.recent[i].ID == in.ID && a.recent[i].Since == in.Since {
						a.recent[i].Notified = true
					}
				}
				if in.Recovered && known {
					in.changed = now
					a.resolved[in.ID] = in
				}
			}
		case event == EventRecovery && !ok:
			if cur != nil { // back again: the receiver still has it as open
				a.absorb(cur, in)
			} else if known {
				a.resolved[in.ID] = in
			}
		}
	}
}

// absorb treats cur as the continuation of an incident the receiver already
// has as open: nothing new is sent, and old does not count as history.
func (a *Alerter) absorb(cur, old *incident) {
	cur.Notified, cur.failed, cur.retryAt = true, 0, time.Time{}
	a.recent = slices.DeleteFunc(a.recent, func(r Incident) bool { return r.ID == old.ID && r.Since == old.Since })
}

func sortIncidents(in []Incident) {
	sort.Slice(in, func(i, j int) bool {
		if in[i].Since != in[j].Since {
			return in[i].Since < in[j].Since
		}
		return in[i].ID < in[j].ID
	})
}

// Clean makes untrusted text safe to show: one line, no control characters, at
// most max bytes.
func Clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "")
	}
	return s
}

func label(share, sub string) string {
	if sub == "" {
		return share
	}
	return share + "/" + sub
}

func size(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", n>>20)
}

func short(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
