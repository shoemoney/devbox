package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestManagedAssignmentsLive(t *testing.T) {
	db, e := meta.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	dash := dashboard.New(db, "test")
	defer dash.Close()
	h := hub.NewServer(db, store).WithDashboard(dash)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	api := httptest.NewServer(dash.Handler())
	defer api.Close()
	bearerA := join(t, db, srv.URL, "A")
	bearerB := join(t, db, srv.URL, "B")
	devs, _ := db.Devices()
	ids := map[string]string{}
	for _, v := range devs {
		ids[v.Name] = v.ID
	}
	base := t.TempDir()
	source := filepath.Join(base, "source")
	os.Mkdir(source, 0700)
	writeF(t, source, "hello.txt", "from A")
	manual := filepath.Join(base, "manual")
	os.Mkdir(manual, 0700)
	writeF(t, manual, "keep.txt", "manual")
	db.CreateShare("manual", ids["B"], 1)
	cfgA := config.Daemon{Hub: srv.URL, Bearer: bearerA, ManagedRoot: filepath.Join(base, "a")}
	cfgB := config.Daemon{AllowAnyPath: true, Hub: srv.URL, Bearer: bearerB, ManagedRoot: filepath.Join(base, "b"), Mounts: []config.Mount{{Hub: srv.URL, Share: "manual", Local: manual}}}
	da, e := New(t.TempDir(), cfgA, "A", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	dbb, e := New(t.TempDir(), cfgB, "B", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	if e = config.SaveDaemon(dbb.dir, cfgB); e != nil { // as `devbox join`/`mount` would have
		t.Fatal(e)
	}
	stop := startDaemons(t, da, dbb)
	defer stop()
	request := func(method, path, body string) {
		t.Helper()
		req, _ := http.NewRequest(method, api.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			var out any
			json.NewDecoder(resp.Body).Decode(&out)
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, out)
		}
	}
	body, _ := json.Marshal(map[string]string{"name": "project", "from_device": ids["A"], "from_path": source})
	request("POST", "/api/shares", string(body))
	waitState := func(device, share, state string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			as, e := db.Assignments(device)
			if e != nil {
				t.Fatal(e)
			}
			for _, a := range as {
				if a.Share == share && a.State == state {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		as, _ := db.Assignments(device)
		t.Fatalf("state %s: %+v", state, as)
	}
	waitState(ids["A"], "project", "syncing")
	start := time.Now()
	request("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"rw"}`)
	dest := filepath.Join(base, "b", "project")
	if !waitFor(filepath.Join(dest, "hello.txt"), "from A", 3*time.Second) {
		t.Fatal("assignment did not download within 3s")
	}
	t.Logf("assignment reaction %s", time.Since(start))
	waitState(ids["B"], "project", "syncing")
	writeF(t, dest, "hello.txt", "from B")
	if !waitFor(filepath.Join(source, "hello.txt"), "from B", 5*time.Second) {
		t.Fatal("B edit did not reach A")
	}
	request("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"ro"}`)
	waitState(ids["B"], "project", "syncing")
	if w, _ := db.AssignmentWritable(ids["B"], "project"); w {
		t.Fatal("read-only writes permitted")
	}
	writeF(t, source, "later.txt", "read only receives")
	if !waitFor(filepath.Join(dest, "later.txt"), "read only receives", 5*time.Second) {
		t.Fatal("ro did not receive")
	}
	request("DELETE", "/api/clients/"+ids["B"]+"/shares/project", "")
	waitState(ids["B"], "project", "removed")
	if !waitFor(filepath.Join(dest, "hello.txt"), "from B", time.Second) {
		t.Fatal("unassign deleted files")
	}
	writeF(t, source, "after.txt", "stay absent")
	time.Sleep(500 * time.Millisecond)
	if _, e := os.Stat(filepath.Join(dest, "after.txt")); !os.IsNotExist(e) {
		t.Fatal("removed mount still syncing")
	}
	// Refuse an unrelated nonempty target and preserve its contents.
	db.CreateShare("refuse", ids["A"], 1)
	body, _ = json.Marshal(map[string]any{"mode": "rw", "path": manual, "allow_outside": true})
	request("PUT", "/api/clients/"+ids["B"]+"/shares/refuse", string(body))
	waitState(ids["B"], "refuse", "error")
	if !waitFor(filepath.Join(manual, "keep.txt"), "manual", time.Second) {
		t.Fatal("manual mount damaged")
	}
	cfg, e := config.LoadDaemon(dbb.dir)
	if e != nil {
		t.Fatal(e)
	}
	if len(cfg.Mounts) != 1 || cfg.Mounts[0].Managed {
		t.Fatalf("manual config %+v", cfg)
	}
	// A report from the previous revision cannot turn a removed assignment healthy.
	ok, e := db.ReportAssignment(ids["B"], proto.AssignmentStatus{Share: "project", Managed: true, Revision: 1, State: "syncing"})
	if e != nil || ok {
		t.Fatal("stale status accepted")
	}
}
func TestManagedPathSafety(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d, e := New(t.TempDir(), config.Daemon{Hub: "http://example"}, "test", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	nonempty := filepath.Join(home, "other")
	os.Mkdir(nonempty, 0700)
	writeF(t, nonempty, "data", "keep")
	for _, path := range []string{home, string(filepath.Separator), nonempty, "relative"} {
		if _, e = d.prepareManaged(proto.Assignment{Share: "s", Path: path, Mode: "rw"}); e == nil {
			t.Errorf("accepted %s", path)
		}
	}
	link := filepath.Join(home, "alias")
	if e = os.Symlink(home, link); e == nil {
		if _, e = d.prepareManaged(proto.Assignment{Share: "s", Path: link, Mode: "rw"}); e == nil {
			t.Fatal("symlink home accepted")
		}
	}
}

// A reconnect must refetch after subscribing even when no assignment event was
// received. No timer/polling is involved: the fake hub closes the first stream.
func TestManagedRefetchOnReconnect(t *testing.T) {
	nonempty := t.TempDir()
	writeF(t, nonempty, "keep", "do not overwrite")
	closeFirst := make(chan struct{})
	firstFetch := make(chan struct{}, 1)
	reported := make(chan proto.AssignmentStatus, 4)
	var connections atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case proto.PathEvents:
			n := connections.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			if n == 1 {
				select {
				case <-closeFirst:
				case <-r.Context().Done():
				}
			} else {
				<-r.Context().Done()
			}
		case proto.PathAssignments:
			if connections.Load() == 1 {
				json.NewEncoder(w).Encode([]proto.Assignment{})
				select {
				case firstFetch <- struct{}{}:
				default:
				}
			} else {
				json.NewEncoder(w).Encode([]proto.Assignment{{Share: "s", Path: nonempty, Mode: "rw", Desired: "present", Revision: 1}})
			}
		case proto.PathAssignmentStatus:
			var s proto.AssignmentStatus
			json.NewDecoder(r.Body).Decode(&s)
			reported <- s
			w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	d, e := New(t.TempDir(), config.Daemon{AllowAnyPath: true, Hub: srv.URL, Bearer: "test"}, "test", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	stop := startDaemons(t, d)
	defer stop()
	select {
	case <-firstFetch:
	case <-time.After(3 * time.Second):
		t.Fatal("initial fetch missing")
	}
	close(closeFirst)
	select {
	case s := <-reported:
		if s.State != "error" || !strings.Contains(s.Error, "non-empty") {
			t.Fatalf("%+v", s)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("assignment not refetched on reconnect")
	}
	if !waitFor(filepath.Join(nonempty, "keep"), "do not overwrite", time.Second) {
		t.Fatal("refetch overwrote files")
	}
}

func TestUnchangedStatusDoesNotAddIdleRequests(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.Write([]byte(`{"ok":true}`)) }))
	defer srv.Close()
	d, e := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: "test"}, "test", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	m := config.Mount{Share: "s", Local: t.TempDir(), Hub: srv.URL, Managed: true, Revision: 1}
	d.recordSync(m)
	d.recordSync(m)
	d.recordErr(m, fmt.Errorf("offline"))
	d.recordErr(m, fmt.Errorf("offline"))
	d.recordSync(m)
	if n := requests.Load(); n != 3 {
		t.Fatalf("got %d status requests, want initial/error/recovery only", n)
	}
	m.Revision = 2
	d.recordSync(m)
	if n := requests.Load(); n != 4 {
		t.Fatalf("new revision was not reported: %d", n)
	}
}

// Deleting a share from the dashboard makes every box stop syncing it while it
// keeps every file; the share is gone from the hub.
func TestDeleteShareBoxesKeepFiles(t *testing.T) {
	db, e := meta.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	dash := dashboard.New(db, "test")
	defer dash.Close()
	h := hub.NewServer(db, store).WithDashboard(dash)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	api := httptest.NewServer(dash.Handler())
	defer api.Close()
	bearerA := join(t, db, srv.URL, "A")
	bearerB := join(t, db, srv.URL, "B")
	devs, _ := db.Devices()
	ids := map[string]string{}
	for _, v := range devs {
		ids[v.Name] = v.ID
	}
	base := t.TempDir()
	source := filepath.Join(base, "source")
	os.Mkdir(source, 0700)
	writeF(t, source, "hello.txt", "from A")
	da, e := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearerA, ManagedRoot: filepath.Join(base, "a")}, "A", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	dbb, e := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearerB, ManagedRoot: filepath.Join(base, "b")}, "B", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	stop := startDaemons(t, da, dbb)
	defer stop()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, api.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 4096)
		for {
			n, e := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if e != nil {
				break
			}
		}
		return resp.StatusCode, sb.String()
	}
	body, _ := json.Marshal(map[string]string{"name": "project", "from_device": ids["A"], "from_path": source})
	if st, out := call("POST", "/api/shares", string(body)); st != 200 {
		t.Fatal(st, out)
	}
	if st, out := call("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"rw"}`); st != 200 {
		t.Fatal(st, out)
	}
	dest := filepath.Join(base, "b", "project")
	if !waitFor(filepath.Join(dest, "hello.txt"), "from A", 5*time.Second) {
		t.Fatal("B did not receive the share")
	}
	if st, out := call("DELETE", "/api/shares/project", `{"confirm":"project"}`); st != 200 || !strings.Contains(out, `"removed_from":2`) {
		t.Fatal(st, out)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		as, _ := db.Assignments(ids["B"])
		if len(as) == 1 && as[0].Desired == "removed" && as[0].State == "removed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("B never reported removed: %+v", as)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !waitFor(filepath.Join(dest, "hello.txt"), "from A", time.Second) {
		t.Fatal("deleting the share removed files from the box")
	}
	if !waitFor(filepath.Join(source, "hello.txt"), "from A", time.Second) {
		t.Fatal("deleting the share removed files from the publisher")
	}
	writeF(t, source, "after.txt", "must not sync")
	time.Sleep(500 * time.Millisecond)
	if _, e := os.Stat(filepath.Join(dest, "after.txt")); !os.IsNotExist(e) {
		t.Fatal("box still syncing a deleted share")
	}
	if _, out := call("GET", "/api/shares", ""); strings.Contains(out, `"project"`) {
		t.Fatal("deleted share still listed: " + out)
	}
	// Reuse the deleted publisher's source for a new share via the dashboard.
	body, _ = json.Marshal(map[string]string{"name": "replacement", "from_device": ids["A"], "from_path": source})
	if st, out := call("POST", "/api/shares", string(body)); st != 200 {
		t.Fatal(st, out)
	}
	deadline = time.Now().Add(8 * time.Second)
	for {
		as, _ := db.Assignments(ids["A"])
		ready := false
		for _, a := range as {
			if a.Share == "replacement" {
				if a.State == "error" {
					t.Fatalf("replacement publisher failed: %s", a.Error)
				}
				ready = a.State == "syncing"
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement never synced: %+v", as)
		}
		time.Sleep(20 * time.Millisecond)
	}
	retired, _ := filepath.Glob(filepath.Join(source, ".devbox", "managed.json.retired-*"))
	if len(retired) != 1 {
		t.Fatalf("retired markers: %v", retired)
	}
	old, err := os.ReadFile(retired[0])
	if err != nil || !strings.Contains(string(old), `"Share":"project"`) {
		t.Fatalf("old marker: %s %v", old, err)
	}
	if !waitFor(filepath.Join(source, "hello.txt"), "from A", time.Second) || !waitFor(filepath.Join(source, "after.txt"), "must not sync", time.Second) {
		t.Fatal("source files changed during reuse")
	}

}

func TestManagedMarkerReuseSafety(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		active bool
		wantOK bool
	}{
		{"retired", `{"Hub":"http://hub","Share":"old"}`, false, true},
		{"active", `{"Hub":"http://hub","Share":"old"}`, true, false},
		{"foreign", `{"Hub":"http://other-hub","Share":"old"}`, false, false},
		{"unmarked", "", false, false},
		{"invalid", "garbage", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeF(t, root, "keep.txt", "original")
			if tc.marker != "" {
				if err := os.Mkdir(filepath.Join(root, ".devbox"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".devbox", "managed.json"), []byte(tc.marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.Daemon{Hub: "http://hub", AllowAnyPath: true}
			// A marker's share remains active even if its mount now uses a different folder.
			if tc.active {
				cfg.Mounts = []config.Mount{{Hub: cfg.Hub, Share: "old", Managed: true, Local: t.TempDir()}}
			}
			d, err := New(t.TempDir(), cfg, "test", t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.prepareManaged(proto.Assignment{Share: "new", Path: root, Mode: "rw", Revision: 1})
			if (err == nil) != tc.wantOK {
				t.Fatalf("prepareManaged error: %v, wantOK=%v", err, tc.wantOK)
			}
			if b, err := os.ReadFile(filepath.Join(root, "keep.txt")); err != nil || string(b) != "original" {
				t.Fatalf("file changed: %q %v", b, err)
			}
			if !tc.wantOK && tc.marker != "" {
				b, err := os.ReadFile(filepath.Join(root, ".devbox", "managed.json"))
				if err != nil || string(b) != tc.marker {
					t.Fatalf("marker changed: %q %v", b, err)
				}
			}
		})
	}
}
