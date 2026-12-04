package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestAssignmentStatusEmitsOnlyChanges(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.AddDevice("box", "laptop", []byte("key"), 1); err != nil {
		t.Fatal(err)
	}
	if err = db.CreateManagedShare("project", "box", "/project"); err != nil {
		t.Fatal(err)
	}
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dash := dashboard.New(db, "test")
	defer dash.Close()
	server := NewServer(db, store).WithDashboard(dash)
	api := httptest.NewServer(dash.Handler())
	defer api.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", api.URL+"/api/events", nil)
	feed, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Body.Close()
	send := func(s proto.AssignmentStatus) {
		t.Helper()
		rr := httptest.NewRecorder()
		server.handleAssignmentStatus(rr, httptest.NewRequest("POST", proto.PathAssignmentStatus, strings.NewReader(string(mustJSON(t, s)))), "box")
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"ok":true`) {
			t.Fatalf("status: %d %s", rr.Code, rr.Body.String())
		}
	}
	s := proto.AssignmentStatus{Share: "project", Mode: "rw", Managed: true, Revision: 1, State: "syncing", Path: "/project"}
	send(s)
	send(s)
	s.Path = "/renamed"
	send(s) // still persist metadata without a duplicate activity
	if path, err := db.AssignmentActualPath("box", "project"); err != nil || path != s.Path {
		t.Fatalf("path: %q %v", path, err)
	}
	s.State, s.Error = "error", "offline"
	send(s)
	send(s)
	s.Error = "retrying"
	send(s)
	s.State, s.Error = "syncing", ""
	send(s)
	if _, err := db.DeleteManagedShare("project", nil); err != nil {
		t.Fatal(err)
	}
	s.State, s.Revision = "removed", 2
	send(s)
	send(s)
	// A sentinel makes the absence of duplicate events deterministic without sleeps.
	dash.Emit(dashboard.Event{Type: "sentinel"})
	scan := bufio.NewScanner(feed.Body)
	var got []dashboard.Event
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev dashboard.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == "sentinel" {
			break
		}
		if ev.Type == "assignment" {
			got = append(got, ev)
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("got %d assignment events, want syncing/error/new-error/recovered/removed: %+v", len(got), got)
	}
	for i, want := range []string{"syncing", "error", "error", "syncing", "removed"} {
		if got[i].State != want {
			t.Fatalf("event %d: %+v", i, got[i])
		}
	}
}
