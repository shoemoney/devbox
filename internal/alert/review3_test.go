package alert

import (
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// manual is a rig whose deliveries the test settles by hand.
type manual struct {
	*rig
	msgs []Message
}

func newManual(t *testing.T) *manual {
	m := &manual{}
	m.rig = newRig(t, func(c *Config) {
		c.Notify = func(msg Message) {
			if msg.Event != EventHeartbeat {
				m.msgs = append(m.msgs, msg)
			}
		}
	})
	return m
}

func (m *manual) events() string {
	var out []string
	for _, msg := range m.msgs {
		var ids []string
		for _, in := range msg.Incidents {
			ids = append(ids, in.ID)
		}
		out = append(out, msg.Event+":"+strings.Join(ids, "+"))
	}
	return strings.Join(out, " ")
}

func (m *manual) settle(i int, ok bool) {
	m.t.Helper()
	if m.msgs[i].Done == nil {
		m.t.Fatalf("message %d (%s) is not tracked", i, m.msgs[i].Event)
	}
	m.msgs[i].Done(ok)
}

func (m *manual) disk(low bool) {
	m.hubFree = 100 << 30
	if low {
		m.hubFree = 1
	}
}

func (m *manual) want(events string) {
	m.t.Helper()
	if got := m.events(); got != events {
		m.t.Fatalf("got %q, want %q", got, events)
	}
}

func TestFailedRecoveryIsRetried(t *testing.T) {
	m := newManual(t)
	m.disk(true)
	m.run(5 * time.Minute)
	m.settle(0, true)
	m.disk(false)
	m.run(5 * time.Minute)
	m.want("alert:hub-disk recovery:hub-disk")
	m.settle(1, false)
	m.run(30 * time.Second)
	m.want("alert:hub-disk recovery:hub-disk") // waiting out the backoff
	m.run(2 * time.Minute)
	m.want("alert:hub-disk recovery:hub-disk recovery:hub-disk")
	m.settle(2, true)
	m.run(2 * time.Hour)
	m.want("alert:hub-disk recovery:hub-disk recovery:hub-disk")
}

// The problem returns while its recovery is failing: the receiver still thinks
// it is open, so nothing new is sent.
func TestReturnDuringFailedRecovery(t *testing.T) {
	m := newManual(t)
	m.disk(true)
	m.run(5 * time.Minute)
	m.settle(0, true)
	m.disk(false)
	m.run(5 * time.Minute)
	m.disk(true)
	m.run(5 * time.Minute)
	m.settle(1, false)
	m.run(2 * time.Hour)
	m.want("alert:hub-disk recovery:hub-disk")
	if s := m.a.Snapshot(); len(s.Current) != 1 || !s.Current[0].Notified || len(s.Recent) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestFlapWhileAlertInFlight(t *testing.T) {
	m := newManual(t)
	m.disk(true)
	m.run(5 * time.Minute)
	m.disk(false)
	m.run(time.Minute)
	m.disk(true)
	m.run(5 * time.Minute)
	m.want("alert:hub-disk") // no second alert while the first is on its way
	m.settle(0, true)
	m.run(5 * time.Minute)
	m.want("alert:hub-disk")
	if s := m.a.Snapshot(); len(s.Current) != 1 || !s.Current[0].Notified || len(s.Recent) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestNewIncidentLeavesBackoffAlone(t *testing.T) {
	m := newManual(t)
	m.disk(true)
	m.run(5 * time.Minute)
	for i := range 3 { // next retry is now 4 minutes away
		m.settle(i, false)
		if i < 2 {
			m.run(time.Duration(1<<i)*time.Minute + 10*time.Second)
		}
	}
	m.msgs = nil
	n := uint64(1)
	m.a.Report(a, proto.HealthReport{FreeBytes: &n})
	m.run(time.Minute)
	m.want("alert:disk:" + a)
}

func TestScrubBareColonSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"token: thequickbrownfoxjumps":              "token: <redacted>",
		"key: abcdefghij":                           "key: <redacted>",
		"apikey: abcdefghijklmnop":                  "apikey: <redacted>",
		"x api-key: abcdefgh refused":               "x api-key: <redacted> refused",
		"Session: abcdefgh":                         "Session: <redacted>",
		"Cookie: sessionid=abcdefghijklmnop":        "Cookie: <redacted>",
		"sessionid=abcdefgh":                        "sessionid=<redacted>",
		"monkey: banana":                            "monkey: banana",
		"devbox: missing bearer token (status 401)": "devbox: missing bearer token (status 401)",
	} {
		got := Scrub(in)
		if got != want || Scrub(got) != got {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
