package dashboard

import (
	"testing"

	"github.com/shoemoney/devbox/pkg/proto"
)

// Switching read-write to read-only from the dashboard sends back the folder the
// box reported (absolute). That must keep the assigned folder and source, not be
// re-checked as a new destination and refused.
func TestModeSwitchKeepsReportedFolderAndSource(t *testing.T) {
	d := liveTest(t)
	for _, id := range []string{"a", "b"} {
		if e := d.db.AddDevice(id, "box-"+id, []byte("k"+id), 1); e != nil {
			t.Fatal(e)
		}
	}
	d.ConfigureAdmin(AdminOptions{HubURLs: []HubURL{{URL: "http://hub:8080"}}})
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	call := func(method, path, body string) int {
		w := adminRequest(d, o, method, path, "127.0.0.1:10", "", "", "application/json", body)
		if w.Code != 200 {
			t.Logf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Code
	}
	if c := call("POST", "/api/shares", `{"name":"app","from_device":"a","from_path":"~/projects/app"}`); c != 200 {
		t.Fatal(c)
	}
	if c := call("PUT", "/api/clients/b/shares/app", `{"mode":"rw"}`); c != 200 {
		t.Fatal(c)
	}
	as, _ := d.db.Assignments("b")
	if _, e := d.db.ReportAssignment("b", proto.AssignmentStatus{Share: "app", Path: "/home/u/devbox/app", Mode: "rw", State: "syncing", Managed: true, Revision: as[0].Revision}); e != nil {
		t.Fatal(e)
	}
	if c := call("PUT", "/api/clients/b/shares/app", `{"mode":"ro","path":"/home/u/devbox/app"}`); c != 200 {
		t.Fatalf("mode switch with reported folder refused: %d", c)
	}
	as, _ = d.db.Assignments("b")
	if as[0].Mode != "ro" || as[0].Path != "" {
		t.Fatalf("assignment changed folder: %+v", as[0])
	}
	src, _ := d.db.Assignments("a")
	before := src[0].PublishFrom
	if c := call("PUT", "/api/clients/a/shares/app", `{"mode":"ro"}`); c != 200 {
		t.Fatal(c)
	}
	src, _ = d.db.Assignments("a")
	if before == "" || src[0].PublishFrom != before {
		t.Fatalf("source lost publish_from: %q -> %q", before, src[0].PublishFrom)
	}
}
