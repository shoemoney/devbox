package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestHiddenSubpaths(t *testing.T) {
	r := newRig(t, func(c *Config) { c.HideFileNames = true })
	r.run(5 * time.Minute)
	two := proto.HealthReport{Mounts: []proto.MountHealth{
		{Share: "work", Subpath: "secret-plan", Error: "x"},
		{Share: "work", Subpath: "secret-other", Error: "x"},
	}}
	r.reports(5, a, two)
	r.expect(EventAlert)
	if len(r.sent[0].Incidents) != 2 || r.sent[0].Incidents[0].ID == r.sent[0].Incidents[1].ID {
		t.Fatalf("subpaths must stay separate incidents: %+v", r.sent[0].Incidents)
	}
	title, body := Text(r.sent[0])
	sent, _ := json.Marshal(r.sent[0].Incidents)
	api, _ := json.Marshal(r.a.Snapshot())
	for _, out := range []string{title, body, string(sent), string(api)} {
		if strings.Contains(out, "secret") {
			t.Fatalf("subpath shown: %s", out)
		}
	}
}

func TestPausedReportEndsMountIncidentsButKeepsDisk(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	r.reports(5, a, bad)
	paused := bad // a real paused daemon still lists its mounts
	paused.Paused = true
	r.reports(1, a, paused)
	if s := r.a.Snapshot(); len(s.Current) != 0 {
		t.Fatalf("current %+v", s.Current)
	}
	r.expect(EventAlert)
	low := uint64(1)
	paused.FreeBytes = &low
	r.reports(3, a, paused)
	if s := r.a.Snapshot(); len(s.Current) != 1 || s.Current[0].Kind != KindDisk {
		t.Fatalf("current %+v", s.Current)
	}
}

// outage runs an alerter against a real notifier and a webhook that can be down.
func outage(t *testing.T) (r *rig, down *atomic.Bool, got func() []string) {
	t.Helper()
	down = &atomic.Bool{}
	var events = make(chan string, 100)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Event string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		hits.Add(1)
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		events <- m.Event
	}))
	t.Cleanup(srv.Close)
	hook, err := ParseWebhook(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	n := NewNotifier(ctx, []Webhook{hook}, nil, []time.Duration{time.Millisecond, time.Millisecond}, nil)
	var pending atomic.Int64
	r = newRig(t, func(c *Config) {
		c.Notify = func(m Message) {
			if done := m.Done; done != nil {
				pending.Add(1)
				m.Done = func(ok bool) { done(ok); pending.Add(-1) }
			}
			n.Notify(m)
			// Delivery is real; wait for it so the fake clock stays in step.
			for end := time.Now().Add(5 * time.Second); pending.Load() != 0 && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
		}
	})
	return r, down, func() []string {
		var out []string
		for {
			select {
			case e := <-events:
				out = append(out, e)
			default:
				return out
			}
		}
	}
}

func TestAlertSurvivesAWebhookOutage(t *testing.T) {
	r, down, got := outage(t)
	down.Store(true)
	r.hubFree = 1
	r.run(20 * time.Minute) // far longer than every retry of one send
	s := r.a.Snapshot()
	if len(s.Current) != 1 || s.Current[0].Notified {
		t.Fatalf("notified without delivery: %+v", s.Current)
	}
	down.Store(false)
	r.run(40 * time.Minute)
	if e := got(); strings.Join(e, ",") != "alert" {
		t.Fatalf("got %v, want one alert", e)
	}
	if !r.a.Snapshot().Current[0].Notified {
		t.Fatal("delivery not recorded")
	}
	r.hubFree = 100 << 30
	r.run(10 * time.Minute)
	var e []string // recoveries are not acknowledged, so give delivery a moment
	for end := time.Now().Add(5 * time.Second); len(e) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		e = got()
	}
	if strings.Join(e, ",") != "recovery" {
		t.Fatalf("got %v", e)
	}
}

func TestNoRecoveryForAnAlertNobodyReceived(t *testing.T) {
	r, down, got := outage(t)
	down.Store(true)
	r.hubFree = 1
	r.run(10 * time.Minute)
	r.hubFree = 100 << 30
	down.Store(false)
	r.run(time.Hour)
	if e := got(); len(e) != 0 {
		t.Fatalf("got %v", e)
	}
}

// An alert accepted only after the problem cleared still gets its recovery.
func TestLateDeliveryStillRecovers(t *testing.T) {
	var held []func(bool)
	var events []string
	r := newRig(t, func(c *Config) {
		c.Notify = func(m Message) {
			if m.Event != EventHeartbeat {
				events = append(events, m.Event)
			}
			if m.Done != nil {
				held = append(held, m.Done)
			}
		}
	})
	r.hubFree = 1
	r.run(10 * time.Minute)
	r.hubFree = 100 << 30
	r.run(5 * time.Minute)
	if len(held) != 1 || len(events) != 1 {
		t.Fatalf("re-sent while still sending: %v", events)
	}
	held[0](true)
	r.run(time.Minute)
	if strings.Join(events, ",") != "alert,recovery" {
		t.Fatalf("got %v", events)
	}
}

func TestOneAcceptingWebhookIsEnough(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ok.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	var hooks []Webhook
	for _, u := range []string{dead.URL, ok.URL} {
		w, err := ParseWebhook(u, "")
		if err != nil {
			t.Fatal(err)
		}
		hooks = append(hooks, w)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan bool, 4)
	n := NewNotifier(ctx, hooks, nil, []time.Duration{}, nil)
	n.Notify(Message{Event: EventAlert, Done: func(v bool) { results <- v }})
	select {
	case v := <-results:
		if !v {
			t.Fatal("reported undelivered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
	time.Sleep(100 * time.Millisecond)
	if len(results) != 0 {
		t.Fatal("answered twice")
	}
}
