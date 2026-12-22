package alert

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

func flood(round int) proto.HealthReport {
	var rep proto.HealthReport
	for i := range proto.MaxHealthMounts {
		rep.Mounts = append(rep.Mounts, proto.MountHealth{Share: "s", Subpath: fmt.Sprintf("%d-%d", round, i), Error: "x"})
	}
	return rep
}

func TestMountsPerDeviceAreBounded(t *testing.T) {
	r := newRig(t)
	for round := range 200 {
		r.a.Report(a, flood(round%50))
		r.now = r.now.Add(5 * time.Second)
		r.a.Tick()
	}
	if n := len(r.a.boxes[a].mounts); n > proto.MaxHealthMounts {
		t.Fatalf("%d mounts tracked", n)
	}
	if n := len(r.a.Snapshot().Current); n > proto.MaxHealthMounts {
		t.Fatalf("%d incidents", n)
	}
}

func TestFastReportsAreCoalesced(t *testing.T) {
	r := newRig(t)
	full, empty := uint64(100<<30), uint64(1)
	r.a.Report(a, proto.HealthReport{FreeBytes: &full})
	r.a.Report(a, proto.HealthReport{FreeBytes: &empty})
	if n := len(r.a.Snapshot().Current); n != 0 {
		t.Fatal("a report within the rate limit was applied at once")
	}
	r.run(10 * time.Second) // the latest one is applied, not lost
	if n := len(r.a.Snapshot().Current); n != 1 {
		t.Fatalf("coalesced report lost: %d", n)
	}
}

// An incident must end without a "recovered" message when its evidence stops.
func TestReportIncidentsEndWhenReportsStop(t *testing.T) {
	low := uint64(1)
	both := bad
	both.FreeBytes = &low
	t.Run("box off", func(t *testing.T) {
		r := newRig(t)
		r.connected = []string{a}
		r.run(5 * time.Minute)
		r.reports(5, a, both)
		r.connected = nil
		r.run(time.Hour)
		s := r.a.Snapshot()
		if len(s.Current) != 1 || s.Current[0].Kind != KindOffline {
			t.Fatalf("current %+v", s.Current)
		}
		for _, m := range r.sent {
			if m.Event == EventRecovery {
				t.Fatalf("false recovery: %+v", m)
			}
		}
	})
	t.Run("no stream, reports stop", func(t *testing.T) {
		r := newRig(t)
		r.run(5 * time.Minute)
		r.reports(5, a, both)
		r.run(time.Hour)
		if s := r.a.Snapshot(); len(s.Current) != 0 {
			t.Fatalf("current %+v", s.Current)
		}
		r.expect(EventAlert, EventAlert) // disk, then mount; no recovery
	})
	t.Run("mount removed while paused", func(t *testing.T) {
		r := newRig(t)
		r.run(5 * time.Minute)
		r.reports(5, a, bad)
		r.reports(5, a, proto.HealthReport{Paused: true})
		if s := r.a.Snapshot(); len(s.Current) != 0 {
			t.Fatalf("current %+v", s.Current)
		}
		r.expect(EventAlert)
	})
}

func TestUnreadableDeviceListStillServesTheRest(t *testing.T) {
	var beats int
	var r *rig
	r = newRig(t, func(c *Config) {
		c.Notify = func(m Message) {
			if m.Event == EventHeartbeat {
				beats++
				return
			}
			r.sent = append(r.sent, m)
			if m.Done != nil {
				m.Done(true)
			}
		}
	})
	r.connected = []string{a}
	r.run(5 * time.Minute)
	r.devErr = errors.New("database is locked")
	beats = 0
	r.hubFree = 1
	r.connected = nil
	r.run(30 * time.Minute)
	if beats == 0 {
		t.Fatal("no heartbeats")
	}
	kinds := map[string]bool{}
	for _, m := range r.sent {
		for _, in := range m.Incidents {
			kinds[in.Kind] = true
		}
	}
	if !kinds[KindHubDisk] || !kinds[KindOffline] {
		t.Fatalf("sent %v", kinds)
	}
}

func TestFlappingDiskDoesNotEvictHistory(t *testing.T) {
	r := newRig(t)
	r.hubFree = 1
	r.run(5 * time.Minute)
	r.hubFree = 100 << 30
	r.run(5 * time.Minute)
	low, full := uint64(1), uint64(100<<30)
	for range 100 {
		for _, n := range []*uint64{&low, &full} {
			r.now = r.now.Add(3 * time.Second)
			r.a.Report(a, proto.HealthReport{FreeBytes: n})
		}
	}
	s := r.a.Snapshot()
	if len(s.Recent) != 1 || s.Recent[0].Kind != KindHubDisk {
		t.Fatalf("recent holds %d entries", len(s.Recent))
	}
}

func TestHiddenFileNames(t *testing.T) {
	for in, want := range map[string]string{
		"open <mount>/secret-plan.txt: permission denied":    "permission denied",
		"read secret-plan/notes.md: no space left on device": "no space left on device",
		"secret-plan.txt vanished":                           "sync error",
	} {
		r := newRig(t, func(c *Config) { c.HideFileNames = true })
		r.run(5 * time.Minute)
		r.reports(5, a, proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work", Error: in}}})
		r.expect(EventAlert)
		title, body := Text(r.sent[0])
		api, _ := json.Marshal(r.a.Snapshot())
		for _, out := range []string{title, body, string(api)} {
			if strings.Contains(out, "secret-plan") {
				t.Fatalf("file name shown: %s", out)
			}
		}
		if got := r.sent[0].Incidents[0].Message; got != "cannot sync work: "+want+" (file names hidden)" {
			t.Fatalf("%q -> %q", in, got)
		}
	}
}
