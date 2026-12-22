package alert

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestReportedSubpathIsNotTrusted(t *testing.T) {
	r := newRig(t)
	r.run(5 * time.Minute)
	r.reports(5, a, proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work", Subpath: "URGENT call 555-0100", Error: "x"}}})
	r.expect(EventAlert)
	_, body := Text(r.sent[0])
	sent, _ := json.Marshal(r.sent[0].Incidents)
	api, _ := json.Marshal(r.a.Snapshot())
	for _, out := range []string{body, string(sent), string(api)} {
		if strings.Contains(out, "URGENT") {
			t.Fatalf("free text passed through: %s", out)
		}
	}
}

func TestKnownSubpathIsShownAndLookedUpOnce(t *testing.T) {
	asked := 0
	r := newRig(t, func(c *Config) {
		c.Subpath = func(share, sub string) string {
			asked++
			return sub
		}
	})
	r.run(5 * time.Minute)
	rep := proto.HealthReport{Mounts: []proto.MountHealth{{Share: "work", Subpath: "docs", Error: "x"}}}
	r.reports(10, a, rep)
	r.expect(EventAlert)
	in := r.sent[0].Incidents[0]
	if asked != 1 || in.Subpath != "docs" || !strings.Contains(in.Message, "work/docs") || strings.Contains(in.ID, "docs") {
		t.Fatalf("asked %d: %+v", asked, in)
	}
}
