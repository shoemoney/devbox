package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

type sink struct {
	device string
	report proto.HealthReport
}

func (s *sink) Report(d string, r proto.HealthReport) bool {
	s.device, s.report = d, r
	return true
}
func (s *sink) ActiveCount() int { return 3 }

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
	if err := db.CreateShare("s", "dev1", 1); err != nil {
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

type endless struct{ read int }

func (e *endless) Read(p []byte) (int, error) {
	if e.read > 4*proto.MaxHealthBytes {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = ' '
	}
	e.read += len(p)
	return len(p), nil
}

func TestHealthBodyIsBoundedAndScrubbed(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got := &sink{}
	s := NewServer(db, nil).SetHealthSink(got)
	if err := db.AddDevice("dev1", "laptop", []byte("k"), 0); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateShare("s", "dev1", 1); err != nil {
		t.Fatal(err)
	}
	trailing := &endless{}
	body := `{"mounts":[{"share":"s","error":"Get \"https://sam:hunter2@h/x?k=hunter2\": open /home/sam/f: no"}]}`
	s.handleHealth(httptest.NewRecorder(), httptest.NewRequest("POST", proto.PathHealth, io.MultiReader(strings.NewReader(body), trailing)), "dev1")
	if trailing.read > 2*proto.MaxHealthBytes {
		t.Fatalf("read %d trailing bytes", trailing.read)
	}
	s.handleHealth(httptest.NewRecorder(), httptest.NewRequest("POST", proto.PathHealth, strings.NewReader(body)), "dev1")
	if e := got.report.Mounts[0].Error; strings.Contains(e, "hunter2") || strings.Contains(e, "/home/") {
		t.Fatalf("hub kept %q", e)
	}
}

func TestHealthDropsSharesTheDeviceMayNotRead(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	add := func(id string) {
		t.Helper()
		if err := db.AddDevice(id, id, []byte("k"), 0); err != nil {
			t.Fatal(err)
		}
	}
	add("dev2")
	for _, share := range []string{"legacy", "theirs", "mine", "empty-legacy"} {
		if err := db.CreateShare(share, "dev2", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AssignShare("dev2", "theirs", "", "rw", ""); err != nil {
		t.Fatal(err)
	}
	add("dev1") // enrolled after "theirs" was assigned, so never adopted into it
	if err := db.AssignShare("dev1", "mine", "", "rw", ""); err != nil {
		t.Fatal(err)
	}
	got := &sink{}
	s := NewServer(db, nil).SetHealthSink(got)
	body := `{"mounts":[{"share":"legacy"},{"share":"theirs"},{"share":"nosuch"},{"share":"mine"},{"share":"empty-legacy"}]}`
	w := httptest.NewRecorder()
	s.handleHealth(w, httptest.NewRequest("POST", proto.PathHealth, strings.NewReader(body)), "dev1")
	var names []string
	for _, m := range got.report.Mounts {
		names = append(names, m.Share)
	}
	if w.Code != http.StatusNoContent || strings.Join(names, ",") != "legacy,mine,empty-legacy" {
		t.Fatal(w.Code, names)
	}
}

func TestAlertSubpathMustBeInTheShareHead(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(manifest.Manifest{Entries: []manifest.Entry{{Path: "docs/a/x.txt"}, {Path: "token=abcdefgh/x"}}})
	if err != nil {
		t.Fatal(err)
	}
	head := chunk.Hash(body)
	if err := store.Put(head, body); err != nil {
		t.Fatal(err)
	}
	for _, share := range []string{"work", "empty"} {
		if err := db.CreateShare(share, "d", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddSnapshot(meta.Snapshot{ID: head, Share: "work", DeviceID: "d", CreatedAt: 1, ManifestHash: head}, nil); err != nil {
		t.Fatal(err)
	}
	s := NewServer(db, store)
	for in, want := range map[string]string{
		"docs": "docs", "docs/": "docs", "docs/a": "docs/a",
		"doc": "", "URGENT call 555-0100": "", "/docs": "", "docs/../docs": "", "..": "", ".": "",
		"token=abcdefgh": "token=<redacted>",
	} {
		if got := s.AlertSubpath("work", in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	if got := s.AlertSubpath("empty", "docs"); got != "" {
		t.Error("share without a head:", got)
	}
}

// A box posting fast must not cost the database a lookup per post.
func TestFastHealthPostsSkipTheDatabase(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddDevice("dev1", "laptop", []byte("k"), 0); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateShare("s", "dev1", 1); err != nil {
		t.Fatal(err)
	}
	got := &sink{}
	s := NewServer(db, nil).SetHealthSink(got)
	post := func() int {
		w := httptest.NewRecorder()
		s.handleHealth(w, httptest.NewRequest("POST", proto.PathHealth, strings.NewReader(`{"mounts":[{"share":"s"},{"share":"nosuch"}]}`)), "dev1")
		return w.Code
	}
	if code := post(); code != http.StatusNoContent {
		t.Fatal(code)
	}
	db.Close() // any lookup now fails
	got.report = proto.HealthReport{}
	if code := post(); code != http.StatusNoContent || len(got.report.Mounts) != 1 {
		t.Fatal(code, got.report.Mounts)
	}
}
