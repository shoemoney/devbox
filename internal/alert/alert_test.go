package alert

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

type rig struct {
	t         *testing.T
	a         *Alerter
	cfg       Config
	now       time.Time
	devices   []Device
	devErr    error
	connected []string
	hubFree   uint64
	sent      []Message
}

func newRig(t *testing.T, tweak ...func(*Config)) *rig {
	r := &rig{t: t, now: time.Unix(1_700_000_000, 0), hubFree: 100 << 30,
		devices: []Device{{ID: "aaaaaaaaaaaa", Name: "laptop"}, {ID: "bbbbbbbbbbbb", Name: "server"}}}
	r.cfg = Config{
		OfflineAfter: 10 * time.Minute,
		Now:          func() time.Time { return r.now },
		Devices:      func() ([]Device, error) { return r.devices, r.devErr },
		Connected:    func() []string { return r.connected },
		HubFree:      func() (uint64, bool) { return r.hubFree, true },
		Notify: func(m Message) {
			if m.Event != EventHeartbeat {
				r.sent = append(r.sent, m)
			}
			if m.Done != nil {
				m.Done(true)
			}
		},
	}
	for _, f := range tweak {
		f(&r.cfg)
	}
	r.a = New(r.cfg)
	return r
}

// run advances the clock in 10s ticks.
func (r *rig) run(d time.Duration) {
	for end := r.now.Add(d); r.now.Before(end); {
		r.now = r.now.Add(10 * time.Second)
		r.a.Tick()
	}
}

// reports posts the same report once a minute, n times.
func (r *rig) reports(n int, device string, rep proto.HealthReport) {
	for range n {
		r.a.Report(device, rep)
		r.run(time.Minute)
	}
}

func (r *rig) expect(events ...string) {
	r.t.Helper()
	var got []string
	for _, m := range r.sent {
		got = append(got, m.Event)
	}
	if strings.Join(got, ",") != strings.Join(events, ",") {
		r.t.Fatalf("sent %v, want %v: %+v", got, events, r.sent)
	}
}

var (
	bad  = proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work", Error: "permission denied"}}}
	good = proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work", LastSync: 1}}}
)

const a, b = "aaaaaaaaaaaa", "bbbbbbbbbbbb"

func TestOfflineAlertsOnceAndRecovers(t *testing.T) {
	r := newRig(t)
	r.connected = []string{a}
	r.run(5 * time.Minute)
	r.connected = nil
	r.run(9 * time.Minute)
	r.expect()
	r.run(time.Hour)
	r.expect(EventAlert) // once, not per tick
	in := r.sent[0].Incidents[0]
	if in.Kind != KindOffline || in.DeviceName != "laptop" {
		t.Fatalf("incident %+v", in)
	}
	r.connected = []string{a}
	r.run(30 * time.Second)
	r.expect(EventAlert) // not back long enough
	r.run(2 * time.Minute)
	r.expect(EventAlert, EventRecovery)
	r.run(time.Hour)
	r.expect(EventAlert, EventRecovery)
	if s := r.a.Snapshot(); len(s.Current) != 0 || len(s.Recent) != 1 || s.Recent[0].ResolvedAt == 0 {
		t.Fatalf("snapshot %+v", s)
	}
}

func TestNeverConnectedIsNotOffline(t *testing.T) {
	r := newRig(t)
	r.run(time.Hour)
	r.expect()
}

func TestFlappingDoesNotStorm(t *testing.T) {
	r := newRig(t)
	for range 20 { // short drops never cross the threshold
		r.connected = []string{a}
		r.run(time.Minute)
		r.connected = nil
		r.run(5 * time.Minute)
	}
	r.expect()
	r.run(20 * time.Minute)
	r.expect(EventAlert)
	for range 20 { // brief reconnects do not count as recovery
		r.connected = []string{a}
		r.run(20 * time.Second)
		r.connected = nil
		r.run(15 * time.Minute)
	}
	r.expect(EventAlert)

	m := newRig(t)
	m.run(5 * time.Minute)
	for range 20 {
		m.reports(2, a, bad)
		m.reports(1, a, good)
	}
	m.expect()
	m.reports(4, a, bad)
	m.expect(EventAlert)
	for range 20 {
		m.reports(1, a, good)
		m.reports(1, a, bad)
	}
	m.expect(EventAlert)
}

func TestMountNeedsThreeReportsThenRecovers(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	for range 10 { // a burst of state-change posts counts once
		r.a.Report(a, bad)
		r.now = r.now.Add(time.Second)
	}
	r.run(time.Minute)
	r.expect()
	r.reports(3, a, bad)
	r.expect(EventAlert)
	if m := r.sent[0].Incidents[0].Message; !strings.Contains(m, "work") || !strings.Contains(m, "permission denied") {
		t.Fatal(m)
	}
	r.reports(1, a, proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work"}}}) // daemon restart: unknown
	r.expect(EventAlert)
	r.reports(3, a, good)
	r.expect(EventAlert, EventRecovery)
}

func TestPausedIsNotFailing(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	paused := bad
	paused.Paused = true
	r.reports(10, a, paused)
	r.expect()
}

func TestUnmountedMountEndsSilently(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	r.reports(5, a, bad)
	r.reports(5, a, proto.HealthReport{})
	r.expect(EventAlert) // gone, not recovered
	if s := r.a.Snapshot(); len(s.Current) != 0 || len(s.Recent) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestDisk(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	free := func(n uint64) proto.HealthReport { return proto.HealthReport{FreeBytes: &n} }
	r.reports(3, a, free(100<<20))
	r.expect(EventAlert)
	r.reports(3, a, free(1<<30+1)) // above the line but inside the margin
	r.expect(EventAlert)
	r.reports(3, a, free(5<<30))
	r.expect(EventAlert, EventRecovery)
	r.hubFree = 1 << 20
	r.run(2 * time.Minute)
	r.hubFree = 50 << 30
	r.run(2 * time.Minute)
	r.expect(EventAlert, EventRecovery, EventAlert, EventRecovery)
	if k := r.sent[2].Incidents[0].Kind; k != KindHubDisk {
		t.Fatal(k)
	}
}

func TestSimultaneousBoxesShareOneMessage(t *testing.T) {
	r := newRig(t)
	r.connected = []string{a, b}
	r.run(5 * time.Minute)
	r.connected = []string{b}
	r.run(20 * time.Second)
	r.connected = nil
	r.run(20 * time.Minute)
	r.expect(EventAlert)
	if len(r.sent[0].Incidents) != 2 {
		t.Fatalf("%+v", r.sent[0])
	}
}

func TestHubRestart(t *testing.T) {
	r := newRig(t)
	r.connected = []string{a, b}
	r.run(5 * time.Minute)
	r.connected = []string{b}
	r.run(20 * time.Minute)
	r.expect(EventAlert)

	r.a, r.sent = New(r.cfg), nil // restart: a is still asleep
	r.connected = nil
	r.run(time.Minute)
	r.connected = []string{b}
	r.run(time.Hour)
	r.expect()

	// Problems that still hold wait for the grace period and arrive together.
	r.a, r.hubFree = New(r.cfg), 1<<20
	n := uint64(1)
	r.a.Report(b, proto.HealthReport{FreeBytes: &n})
	r.run(2 * time.Minute)
	r.expect()
	r.run(5 * time.Minute)
	r.expect(EventAlert)
	if len(r.sent[0].Incidents) != 2 {
		t.Fatalf("%+v", r.sent[0])
	}
}

func TestRevokedAndRemovedNeverAlert(t *testing.T) {
	r := newRig(t)
	r.connected = []string{a, b}
	r.run(5 * time.Minute)
	r.connected = nil
	r.devices = []Device{{ID: a, Name: "laptop", Revoked: true}} // b removed
	r.run(time.Hour)
	r.expect()

	// Revoked after the alert: no recovery either, and it leaves the lists.
	r = newRig(t)
	r.connected = []string{a}
	r.run(5 * time.Minute)
	r.connected = nil
	r.run(20 * time.Minute)
	r.devices[0].Revoked = true
	r.run(20 * time.Minute)
	r.expect(EventAlert)
	if s := r.a.Snapshot(); len(s.Current)+len(s.Recent) != 0 {
		t.Fatalf("%+v", s)
	}
	// With the device list never read, no box is alerted on.
	r = newRig(t)
	r.devErr = errors.New("locked")
	low := uint64(1)
	r.reports(10, a, proto.HealthReport{FreeBytes: &low})
	r.expect()
}

func TestMuting(t *testing.T) {
	for name, tweak := range map[string]func(*Config){
		"name":   func(c *Config) { c.IgnoreDevices = []string{"laptop"} },
		"id":     func(c *Config) { c.IgnoreDevices = []string{a} },
		"prefix": func(c *Config) { c.IgnoreDevices = []string{a[:8]} },
		"kind":   func(c *Config) { c.IgnoreKinds = []string{KindOffline} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, tweak)
			r.connected = []string{a}
			r.run(5 * time.Minute)
			r.connected = nil
			r.run(20 * time.Minute)
			if s := r.a.Snapshot(); len(s.Current) != 1 || !s.Current[0].Muted || r.a.ActiveCount() != 0 {
				t.Fatalf("%+v", s)
			}
			r.connected = []string{a}
			r.run(20 * time.Minute)
			r.expect()
		})
	}
}

func TestKumaHeartbeat(t *testing.T) {
	var beats []Message
	r := newRig(t, func(c *Config) { c.Notify = func(m Message) { beats = append(beats, m) } })
	r.run(2 * time.Minute)
	if len(beats) != 0 {
		t.Fatal("heartbeat during grace would report recovery")
	}
	r.run(5 * time.Minute)
	if len(beats) < 4 || beats[0].Event != EventHeartbeat || len(beats[0].Active) != 0 {
		t.Fatalf("%+v", beats)
	}
}

func TestSnapshotJSON(t *testing.T) {
	b, _ := json.Marshal(newRig(t).a.Snapshot())
	if string(b) != `{"enabled":true,"webhooks":0,"current":[],"recent":[]}` {
		t.Fatal(string(b))
	}
}
