package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

type sink struct {
	device string
	report proto.HealthReport
}

func (s *sink) Report(d string, r proto.HealthReport) { s.device, s.report = d, r }
func (s *sink) ActiveCount() int                      { return 3 }

func TestHealthEndpoint(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	got := &sink{}
	dash := dashboard.New(db, "test")
	defer dash.Close()
	srv := httptest.NewServer(NewServer(db, store).WithDashboard(dash).SetHealthSink(got).Handler())
	defer srv.Close()
	if err := db.AddDevice("dev1", "laptop", []byte("k"), 0); err != nil {
		t.Fatal(err)
	}
	if err := db.IssueBearer("dev1", hashBearer("tok")); err != nil {
		t.Fatal(err)
	}
	post := func(bearer, body string) int {
		status, _ := do(t, "POST", srv.URL+proto.PathHealth, bearer, []byte(body))
		return status
	}
	body := `{"device":"someone-else","mounts":[{"share":"s","error":"a\nb` + strings.Repeat("x", 500) + `"}]}`
	if s := post("tok", body); s != http.StatusNoContent {
		t.Fatal(s)
	}
	if e := got.report.Mounts[0].Error; got.device != "dev1" || len(e) != proto.MaxHealthError || strings.Contains(e, "\n") {
		t.Fatal(got.device, len(e))
	}
	if s := post("", body); s != 401 {
		t.Fatal(s)
	}
	if s := post("tok", `{"mounts":[],"x":"`+strings.Repeat("x", proto.MaxHealthBytes)+`"}`); s != 413 {
		t.Fatal(s)
	}
	many, _ := json.Marshal(proto.HealthReport{Mounts: make([]proto.MountHealth, proto.MaxHealthMounts+1)})
	if s := post("tok", string(many)); s != 400 {
		t.Fatal(s)
	}
	resp, err := http.Get(srv.URL + proto.PathMetrics)
	if err != nil {
		t.Fatal(err)
	}
	metrics, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"devbox_alerts_active 3\n", "devbox_devices_connected 0\n"} {
		if !strings.Contains(string(metrics), want) {
			t.Fatal(want, string(metrics))
		}
	}
	if err := db.Revoke("dev1"); err != nil {
		t.Fatal(err)
	}
	got.device = ""
	if s := post("tok", body); s != 401 || got.device != "" {
		t.Fatal(s, got.device)
	}
}
