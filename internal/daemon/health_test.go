package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestScrubError(t *testing.T) {
	const mount, home = "/srv/people/sam/My Work", "/srv/people/sam"
	for in, want := range map[string]string{
		"open " + mount + "/a.txt: permission denied":        "open <mount>/a.txt: permission denied",
		"stat " + home + "/.ssh/id: no such file":            "stat <path>: no such file",
		"open /etc/some dir/x: denied":                       "open <path>: denied",
		`open C:\Users\Sam Doe\f.txt: Access is denied.`:     "open <path>: Access is denied.",
		"read ~/notes/x: denied":                             "read <path>: denied",
		`Get "http://hub.example:8080/v1/head": i/o timeout`: `Get "http://hub.example:8080/v1/head": i/o timeout`,
		"devbox: stale parent (status 409)":                  "devbox: stale parent (status 409)",
	} {
		got := scrubError(in, mount, home)
		if got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	if n := len(scrubError(strings.Repeat("é", 1000), "", "")); n > proto.MaxHealthError {
		t.Error("not capped:", n)
	}
}

type healthSink struct {
	mu      sync.Mutex
	reports []proto.HealthReport
}

func (s *healthSink) Report(_ string, r proto.HealthReport) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, r)
	return true
}
func (s *healthSink) ActiveCount() int { return 0 }
func (s *healthSink) last() (int, proto.HealthReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reports) == 0 {
		return 0, proto.HealthReport{}
	}
	return len(s.reports), s.reports[len(s.reports)-1]
}

func TestHealthReportsStateChanges(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	got := &healthSink{}
	srv := httptest.NewServer(hub.NewServer(db, store).SetHealthSink(got).Handler())
	defer srv.Close()
	bearer := join(t, db, srv.URL, "alice")
	d, err := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearer}, "alice", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	m := config.Mount{Share: "s", Local: root, Hub: srv.URL}
	d.register(m, func() {})
	d.register(config.Mount{Share: "elsewhere", Local: root, Hub: "http://other.invalid"}, func() {})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.runHealth(ctx, 5*time.Millisecond, 50*time.Millisecond) }()
	defer func() { cancel(); <-done }()
	until := func(what string, ok func(int, proto.HealthReport) bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(got.last()); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("timed out: " + what)
			}
		}
	}
	until("periodic reports", func(n int, r proto.HealthReport) bool {
		return n >= 2 && len(r.Mounts) == 1 && r.Mounts[0].Error == "" && r.FreeBytes != nil
	})
	d.mu.Lock()
	d.lastErr[mountKey(m)] = "open " + root + "/x: denied"
	d.mu.Unlock()
	until("error", func(_ int, r proto.HealthReport) bool {
		return len(r.Mounts) == 1 && r.Mounts[0].Error != "" && !strings.Contains(r.Mounts[0].Error, root)
	})
	d.Pause()
	until("paused", func(_ int, r proto.HealthReport) bool { return r.Paused })
}

func TestHealthOldHubBacksOff(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound) // a proxy or older hub with its own wording
		_, _ = w.Write([]byte(`{"error":"no such route"}`))
	}))
	defer srv.Close()
	d, err := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: "b"}, "h", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	d.runHealth(ctx, 5*time.Millisecond, 10*time.Millisecond)
	if n := hits.Load(); n != 1 {
		t.Fatalf("%d posts to an old hub, want 1", n)
	}
}

func TestScrubErrorStripsURLSecrets(t *testing.T) {
	for in, want := range map[string]string{
		`Get "https://sam:hunter2@hub.example/v1/head?share=s&token=hunter2": EOF`: `Get "https://hub.example/v1/head": EOF`,
		`Get "http://sam@hub.example/v1/head#hunter2": EOF`:                        `Get "http://hub.example/v1/head": EOF`,
		"proxyconnect sam:hunter2@proxy.example:3128 refused":                      "proxyconnect <redacted>@proxy.example:3128 refused",
		"open file:///srv/people/sam/x: denied":                                    "open <url>: denied",
	} {
		if got := scrubError(in, "", ""); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestHealthReportsSortedBeforeCap(t *testing.T) {
	d, err := New(t.TempDir(), config.Daemon{Hub: "http://hub.invalid", Bearer: "b"}, "h", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for i := range proto.MaxHealthMounts * 2 {
		d.register(config.Mount{Share: fmt.Sprintf("s%03d", i), Local: root, Hub: "http://hub.invalid"}, func() {})
	}
	for range 5 {
		r := d.healthReport()
		if len(r.Mounts) != proto.MaxHealthMounts || r.Mounts[0].Share != "s000" || r.Mounts[len(r.Mounts)-1].Share != fmt.Sprintf("s%03d", proto.MaxHealthMounts-1) {
			t.Fatalf("got %d mounts, %s..", len(r.Mounts), r.Mounts[0].Share)
		}
	}
}
