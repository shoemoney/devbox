package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShareAdminContractAndAudit(t *testing.T) {
	d := liveTest(t)
	if e := d.db.AddDevice("box", "Laptop", []byte("public"), 1); e != nil {
		t.Fatal(e)
	}
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	req := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := adminRequest(d, o, method, path, "127.0.0.1:10", "", "", "application/json", body)
		if w.Code != 200 {
			t.Fatalf("%s %s %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	notify := ""
	d.SetAssignmentNotifier(func(id string) { notify = id })
	req("POST", "/api/shares", `{"name":"project","from_device":"box","from_path":"/work/project"}`)
	if notify != "box" {
		t.Fatal("no notification")
	}
	req("PUT", "/api/clients/box/shares/project", `{"mode":"ro","path":"~/devbox/project"}`)
	body := req("GET", "/api/shares", "").Body.String()
	for _, part := range []string{`"name":"project"`, `"boxes":[`, `"device_id":"box"`, `"mode":"ro"`, `"state":"pending"`, `"files":0`, `"bytes":0`} {
		if !strings.Contains(body, part) {
			t.Fatalf("missing %s in %s", part, body)
		}
	}
	body = req("GET", "/api/clients", "").Body.String()
	for _, part := range []string{`"managed":true`, `"path":"~/devbox/project"`, `"error":""`} {
		if !strings.Contains(body, part) {
			t.Fatalf("missing %s in %s", part, body)
		}
	}
	body = req("DELETE", "/api/clients/box/shares/project", "").Body.String()
	if !strings.Contains(body, "Every file stays") {
		t.Fatal(body)
	}
	log := req("GET", "/api/log", "").Body.String()
	for _, part := range []string{`"type":"share_create"`, `"type":"share_access"`, `"mode":"ro"`, `"type":"share_unassign"`, `"actor":"loopback"`} {
		if !strings.Contains(log, part) {
			t.Fatalf("missing %s in %s", part, log)
		}
	}
	var values any
	if e := json.Unmarshal([]byte(body), &values); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{`{"name":"../bad"}`, `{"name":"PROJECT"}`, `{"name":"new","from_device":"missing","from_path":"/tmp"}`, `{"name":"new","from_path":"/tmp"}`} {
		w := adminRequest(d, o, "POST", "/api/shares", "127.0.0.1:10", "", "", "application/json", bad)
		if w.Code != 400 {
			t.Fatalf("accepted %s: %d", bad, w.Code)
		}
	}
	// Same middleware and CSRF boundary as enrollment and revocation.
	for _, path := range []string{"/api/shares", "/api/clients/box/shares/project"} {
		method := "POST"
		if path != "/api/shares" {
			method = "PUT"
		}
		w := adminRequest(d, o, method, path, "127.0.0.1:10", "", "http://evil.test", "application/json", `{}`)
		if w.Code != 403 {
			t.Fatal("cross origin accepted")
		}
	}

}

func TestDeleteShare(t *testing.T) {
	d := liveTest(t)
	if e := d.db.AddDevice("box", "Laptop", []byte("public"), 1); e != nil {
		t.Fatal(e)
	}
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	req := func(remote, method, path, body string) *httptest.ResponseRecorder {
		return adminRequest(d, o, method, path, remote, "", "", "application/json", body)
	}
	local := func(method, path, body string, want int) string {
		t.Helper()
		w := req("127.0.0.1:10", method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	local("POST", "/api/shares", `{"name":"gone","from_device":"box","from_path":"/work/gone"}`, 200)
	if w := req("203.0.113.9:10", "DELETE", "/api/shares/gone", `{"confirm":"gone"}`); w.Code != 401 && w.Code != 403 {
		t.Fatalf("non-admin got %d", w.Code)
	}
	if out := local("DELETE", "/api/shares/gone", `{"confirm":"gon"}`, 400); !strings.Contains(out, "exactly") {
		t.Fatal(out)
	}
	local("DELETE", "/api/shares/gone", `{}`, 400)
	if out := local("GET", "/api/shares", "", 200); !strings.Contains(out, `"gone"`) {
		t.Fatal(out)
	}
	notified := ""
	d.SetAssignmentNotifier(func(id string) { notified = id })
	out := local("DELETE", "/api/shares/gone", `{"confirm":"gone"}`, 200)
	for _, part := range []string{`"ok":true`, `"removed_from":1`, `Deleted gone. 1 box(es) stopped syncing it and kept every file.`} {
		if !strings.Contains(out, part) {
			t.Fatalf("missing %s in %s", part, out)
		}
	}
	if notified != "box" {
		t.Fatal("box not nudged")
	}
	if out := local("GET", "/api/shares", "", 200); strings.Contains(out, `"gone"`) {
		t.Fatal(out)
	}
	as, _ := d.db.Assignments("box")
	if len(as) != 1 || as[0].Desired != "removed" || as[0].Revision < 2 {
		t.Fatalf("%+v", as)
	}
	local("DELETE", "/api/shares/gone", `{"confirm":"gone"}`, 404)
	if log := local("GET", "/api/log", "", 200); !strings.Contains(log, `"type":"share_delete"`) {
		t.Fatal(log)
	}
	// Explicit re-create clears the tombstone.
	local("POST", "/api/shares", `{"name":"gone"}`, 200)
	if out := local("GET", "/api/shares", "", 200); !strings.Contains(out, `"gone"`) {
		t.Fatal(out)
	}
	if gone, _ := d.db.ShareDeleted("gone"); gone {
		t.Fatal("tombstone not cleared")
	}
}

func TestShareAuditDistinguishesGrantAndAccessChanges(t *testing.T) {
	d := liveTest(t)
	if e := d.db.AddDevice("receiver", "Desktop", []byte("public"), 1); e != nil {
		t.Fatal(e)
	}
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := adminRequest(d, o, method, path, "127.0.0.1:10", "", "", "application/json", body)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	request("POST", "/api/shares", `{"name":"audit"}`)
	for _, mode := range []string{"rw", "ro", "rw"} {
		request("PUT", "/api/clients/receiver/shares/audit", `{"mode":"`+mode+`"}`)
	}
	var log struct {
		Entries []Activity `json:"entries"`
	}
	if e := json.Unmarshal(request("GET", "/api/log", "").Body.Bytes(), &log); e != nil {
		t.Fatal(e)
	}
	grants, modes := 0, map[string]int{}
	for _, a := range log.Entries {
		if a.Type == "share_assign" {
			grants++
		}
		if a.Type == "share_access" {
			modes[a.Mode]++
		}
	}
	if grants != 1 || modes["ro"] != 1 || modes["rw"] != 1 {
		t.Fatalf("grants=%d modes=%v", grants, modes)
	}
}
