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
	for _, part := range []string{`"type":"share_create"`, `"type":"share_assign"`, `"type":"share_unassign"`, `"actor":"loopback"`} {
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
