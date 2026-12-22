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
	goneReports = 3
	recentLimit = 50
	heartbeat   = time.Minute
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
	Muted      bool   `json:"muted"`
	Notified   bool   `json:"notified"`
}

// Message is one notification. Incidents are the ones that changed; Active is
// everything announced and still open.
type Message struct {
	Event     string
	Incidents []Incident
	Active    []Incident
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
}

type mount struct {
	fails, oks, gone int
	counted          time.Time
}

type incident struct {
	Incident
	changed time.Time // when the pending alert or recovery was queued
}

// Alerter tracks incidents. Create it with New.
type Alerter struct {
	cfg     Config
	started time.Time

	mu        sync.Mutex
	boxes     map[string]*box
	names     map[string]string
	open      map[string]*incident // condition holds now
	resolved  map[string]*incident // announced, recovery not yet sent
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
	return &Alerter{cfg: cfg, started: cfg.Now(), boxes: map[string]*box{}, names: map[string]string{},
		open: map[string]*incident{}, resolved: map[string]*incident{}}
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

// Report folds in one health report from an authenticated device.
func (a *Alerter) Report(device string, r proto.HealthReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.cfg.Now()
	b := a.box(device)
	b.lastAlive = now
	if r.FreeBytes != nil {
		id := KindDisk + ":" + device
		switch free := *r.FreeBytes; {
		case free < a.cfg.DiskMin:
			a.raise(Incident{ID: id, Kind: KindDisk, Device: device,
				Message: fmt.Sprintf("is low on disk space (%s free)", size(free))})
		case free >= a.cfg.DiskMin+a.cfg.DiskMin/10:
			a.resolve(id)
		}
	}
	if r.Paused { // an intentionally paused box is not failing
		for _, m := range b.mounts {
			m.fails, m.oks = 0, 0
		}
		return
	}
	seen := map[string]bool{}
	for _, mh := range r.Mounts {
		key := mh.Share + "\x00" + mh.Subpath
		seen[key] = true
		m := b.mounts[key]
		if m == nil {
			m = &mount{}
			b.mounts[key] = m
		}
		m.gone = 0
		if !m.counted.IsZero() && now.Sub(m.counted) < a.cfg.ReportSpacing {
			// Too soon to count again, but a change of side restarts the streak.
			if mh.Error != "" {
				m.oks = 0
			} else if mh.LastSync > 0 {
				m.fails = 0
			}
			continue
		}
		id := KindMount + ":" + device + ":" + mh.Share + ":" + mh.Subpath
		switch {
		case mh.Error != "":
			m.fails, m.oks, m.counted = m.fails+1, 0, now
			if m.fails >= failReports {
				a.raise(Incident{ID: id, Kind: KindMount, Device: device, Share: mh.Share, Subpath: mh.Subpath,
					Message: fmt.Sprintf("cannot sync %s: %s", label(mh.Share, mh.Subpath), Clean(mh.Error, proto.MaxHealthError))})
			}
		case mh.LastSync > 0:
			m.fails, m.oks, m.counted = 0, m.oks+1, now
			if m.oks >= okReports {
				a.resolve(id)
			}
		}
	}
	for key, m := range b.mounts {
		if seen[key] || (!m.counted.IsZero() && now.Sub(m.counted) < a.cfg.ReportSpacing) {
			continue
		}
		m.gone, m.counted = m.gone+1, now
		if m.gone >= goneReports {
			share, sub, _ := strings.Cut(key, "\x00")
			a.resolve(KindMount + ":" + device + ":" + share + ":" + sub)
			delete(b.mounts, key)
		}
	}
}

// Tick checks connections and the hub disk, forgets removed boxes and sends
// whatever is due.
func (a *Alerter) Tick() {
	var devices []Device
	if a.cfg.Devices != nil {
		var err error
		if devices, err = a.cfg.Devices(); err != nil {
			return // without the device list a revoked box could be alerted on
		}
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

	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.cfg.Now()
	if a.cfg.Devices != nil {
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
		if live[id] {
			if now.Sub(b.connectedSince) >= a.cfg.RecoverAfter {
				a.resolve(key)
			}
			continue
		}
		b.connectedSince = time.Time{}
		if b.hadStream && now.Sub(b.lastAlive) > a.cfg.OfflineAfter {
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
			a.resolve(KindHubDisk)
		}
	}
	// Names, which --alert-ignore-device may use, are only known after a tick.
	for _, in := range a.open {
		in.Muted = a.muted(in.Incident)
	}
	a.flush(now)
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
		old.ResolvedAt = 0
		a.open[in.ID] = old
		return
	}
	in.Since = now.UnixMilli()
	in.Muted = a.muted(in)
	a.open[in.ID] = &incident{Incident: in, changed: now}
}

func (a *Alerter) resolve(id string) {
	in := a.open[id]
	if in == nil {
		return
	}
	now := a.cfg.Now()
	delete(a.open, id)
	in.ResolvedAt, in.changed = now.UnixMilli(), now
	a.recent = append([]Incident{in.Incident}, a.recent...)
	if len(a.recent) > recentLimit {
		a.recent = a.recent[:recentLimit]
	}
	if in.Notified {
		a.resolved[id] = in
	}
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

// flush sends due alerts and recoveries, each as one message.
func (a *Alerter) flush(now time.Time) {
	if now.Sub(a.started) < a.cfg.Grace {
		return
	}
	due := func(set map[string]*incident, pending func(*incident) bool) []*incident {
		var out []*incident
		ready := false
		for _, in := range set {
			if pending(in) {
				out = append(out, in)
				ready = ready || now.Sub(in.changed) >= a.cfg.Batch
			}
		}
		if !ready {
			return nil
		}
		return out
	}
	alerts := due(a.open, func(in *incident) bool { return !in.Notified && !in.Muted })
	recoveries := due(a.resolved, func(*incident) bool { return true })

	active := func() []Incident {
		var out []Incident
		for _, in := range a.open {
			if in.Notified && !in.Muted {
				out = append(out, a.named(in.Incident))
			}
		}
		sortIncidents(out)
		return out
	}
	send := func(event string, list []*incident) {
		if len(list) == 0 || a.cfg.Notify == nil {
			return
		}
		var out []Incident
		for _, in := range list {
			out = append(out, a.named(in.Incident))
		}
		sortIncidents(out)
		a.cfg.Notify(Message{Event: event, Incidents: out, Active: active()})
		a.heartbeat = now
	}
	for _, in := range alerts {
		in.Notified = a.cfg.Notify != nil
	}
	for _, in := range recoveries {
		delete(a.resolved, in.ID)
	}
	send(EventRecovery, recoveries)
	send(EventAlert, alerts)
	if a.cfg.Notify != nil && now.Sub(a.heartbeat) >= heartbeat {
		a.heartbeat = now
		a.cfg.Notify(Message{Event: EventHeartbeat, Active: active()})
	}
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
