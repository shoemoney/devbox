package dashboard

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

func TestShareAPIPathRefusalsAdoptionAndPlainErrors(t *testing.T) {
	d := liveTest(t)
	for _, id := range []string{"a", "b"} {
		if e := d.db.AddDevice(id, "box-"+id, []byte("k"+id), 1); e != nil {
			t.Fatal(e)
		}
	}
	d.ConfigureAdmin(AdminOptions{HubURLs: []HubURL{{URL: "http://hub:8080"}}})
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		return adminRequest(d, o, method, path, "127.0.0.1:10", "", "", "application/json", body)
	}
	if e := d.db.CreateShare("old", "b", 1); e != nil {
		t.Fatal(e)
	}
	// Hub-side path refusals, with options in the message.
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/shares", `{"name":"x","from_device":"a","from_path":"~/.ssh"}`},
		{"POST", "/api/shares", `{"name":"x","from_device":"a","from_path":"/etc/nginx"}`},
		{"PUT", "/api/clients/a/shares/old", `{"mode":"rw","path":"/home/me/.config/autostart"}`},
		{"PUT", "/api/clients/a/shares/old", `{"mode":"rw","path":"C:\\Windows\\System32"}`},
		{"POST", "/api/enroll", `{"hub_url":"http://hub:8080","share":"old","path":"/usr/local/x"}`},
	} {
		w := call(c.method, c.path, c.body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Options") {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	// Unknown share is a plain message, not a database error.
	w := call("PUT", "/api/clients/a/shares/nothere", `{"mode":"rw","path":"~/devbox/n"}`)
	if w.Code != 400 || strings.Contains(w.Body.String(), "sql") || !strings.Contains(w.Body.String(), "share not found") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// A database failure never reaches the response.
	var u meta.UserError
	if errors.As(errors.New("SQL logic error: no such table"), &u) {
		t.Fatal("raw error treated as plain")
	}
	rec := httptest.NewRecorder()
	shareFailure(rec, errors.New("SQL logic error: database is locked (5)"), "Could not assign the share.")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "SQL") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	// Legacy share: box b already pushed to it, so assigning a adopts b.
	if _, e := d.db.AcceptSnapshot(meta.Snapshot{ID: "m1", Share: "old", DeviceID: "b", ManifestHash: "m1", CreatedAt: 2}, nil); e != nil {
		t.Fatal(e)
	}
	w = call("PUT", "/api/clients/a/shares/old", `{"mode":"rw","path":"~/devbox/old"}`)
	var out struct {
		OK      bool   `json:"ok"`
		Adopted int    `json:"adopted"`
		Message string `json:"message"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil || w.Code != 200 || !out.OK || out.Adopted != 1 || out.Message == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if may, _ := d.db.DeviceMayRead("b", "old"); !may {
		t.Fatal("adopted box lost access")
	}
	if ww, _ := d.db.AssignmentWritable("b", "old"); !ww {
		t.Fatal("adopted legacy box lost rw")
	}
	// A box with no history is not adopted and has no access.
	if may, _ := d.db.DeviceMayRead("c", "old"); may {
		t.Fatal("unknown box has access")
	}
	// The mint records the share, so the join can assign it.
	w = call("POST", "/api/enroll", `{"hub_url":"http://hub:8080","share":"old","path":"~/devbox/old"}`)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	// Outside ~/devbox is refused unless acknowledged; the refusal never suggests ~/projects.
	w2 := call("PUT", "/api/clients/a/shares/old", `{"mode":"rw","path":"~/projects/old"}`)
	if w2.Code != 400 || strings.Contains(w2.Body.String(), "~/projects/<") || !strings.Contains(w2.Body.String(), "allow_outside") {
		t.Fatalf("%d %s", w2.Code, w2.Body)
	}
	if w2 = call("PUT", "/api/clients/a/shares/old", `{"mode":"rw","path":"~/projects/old","allow_outside":true}`); w2.Code != 200 {
		t.Fatalf("%d %s", w2.Code, w2.Body)
	}
	if strings.Contains(w.Body.String(), "mount") {
		t.Fatalf("line still mounts by hand: %s", w.Body)
	}
}

func TestSharesListSkipsBadManifestAndCaches(t *testing.T) {
	d := liveTest(t)
	if e := d.db.AddDevice("a", "A", []byte("k"), 1); e != nil {
		t.Fatal(e)
	}
	for _, n := range []string{"good", "bad"} {
		if e := d.db.CreateShare(n, "a", 1); e != nil {
			t.Fatal(e)
		}
	}
	for n, h := range map[string]string{"good": "mg", "bad": "mb"} {
		if _, e := d.db.AcceptSnapshot(meta.Snapshot{ID: h, Share: n, DeviceID: "a", ManifestHash: h, CreatedAt: 2}, nil); e != nil {
			t.Fatal(e)
		}
	}
	reads := 0
	d.SetShareManifestReader(func(h string) ([]byte, error) {
		reads++
		if h == "mb" {
			return []byte("{not json"), nil
		}
		return []byte(`{"Entries":[{"Path":"a","Size":5},{"Path":"b","Size":7}]}`), nil
	})
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	for i := 0; i < 3; i++ {
		w := adminRequest(d, o, "GET", "/api/shares", "127.0.0.1:10", "", "", "", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"files":2,"bytes":12`) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if reads > 4 { // good is decoded once; the bad list is retried but never fatal
		t.Fatalf("manifests re-read on every request: %d", reads)
	}
}
