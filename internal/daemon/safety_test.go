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
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

// Reproduces the wipe: assign, remove, delete the local folder, assign again.
// The stale sync base used to make every missing file look like a local delete,
// which was pushed and deleted the files on the source box too.
func TestReassignAfterRemovalKeepsSourceFiles(t *testing.T) {
	db, e := meta.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	store, _ := blobstore.NewDisk(t.TempDir())
	dash := dashboard.New(db, "test")
	defer dash.Close()
	srv := httptest.NewServer(hub.NewServer(db, store).WithDashboard(dash).Handler())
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
	for i := 0; i < 5; i++ {
		writeF(t, source, fmt.Sprintf("f%d.txt", i), fmt.Sprintf("content %d", i))
	}
	da, _ := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearerA, ManagedRoot: filepath.Join(base, "a")}, "A", t.Logf)
	dbb, _ := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearerB, ManagedRoot: filepath.Join(base, "b")}, "B", t.Logf)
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
	waitState := func(device, share, state string, after int64) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			as, _ := db.Assignments(device)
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
	body, _ := json.Marshal(map[string]string{"name": "project", "from_device": ids["A"], "from_path": source})
	request("POST", "/api/shares", string(body))
	waitState(ids["A"], "project", "syncing", 0)
	request("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"rw"}`)
	dest := filepath.Join(base, "b", "project")
	if !waitFor(filepath.Join(dest, "f4.txt"), "content 4", 5*time.Second) {
		t.Fatal("first assignment did not download")
	}
	waitState(ids["B"], "project", "syncing", 0)
	request("DELETE", "/api/clients/"+ids["B"]+"/shares/project", "")
	waitState(ids["B"], "project", "removed", 0)
	if e := os.RemoveAll(dest); e != nil {
		t.Fatal(e)
	}
	request("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"rw"}`)
	if !waitFor(filepath.Join(dest, "f4.txt"), "content 4", 5*time.Second) {
		t.Fatal("reassignment did not restore files from the hub")
	}
	time.Sleep(700 * time.Millisecond) // let any wrongly pushed delete reach the source
	for i := 0; i < 5; i++ {
		if !waitFor(filepath.Join(source, fmt.Sprintf("f%d.txt", i)), fmt.Sprintf("content %d", i), time.Second) {
			t.Fatalf("source box lost f%d.txt after reassign", i)
		}
	}
}

// seedShare builds a hub with one share holding n files, and a daemon+mount for it.
func seedShare(t *testing.T, n int) (*Daemon, config.Mount, *transport.Client, string) {
	t.Helper()
	db, _ := meta.Open(":memory:")
	t.Cleanup(func() { db.Close() })
	store, _ := blobstore.NewDisk(t.TempDir())
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	t.Cleanup(srv.Close)
	bearer := join(t, db, srv.URL, "A")
	devs, _ := db.Devices()
	db.CreateShare("s", devs[0].ID, 1)
	local := t.TempDir()
	for i := 0; i < n; i++ {
		writeF(t, local, fmt.Sprintf("f%03d.txt", i), fmt.Sprintf("c%d", i))
	}
	d, e := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearer}, "A", t.Logf)
	if e != nil {
		t.Fatal(e)
	}
	m := config.Mount{Share: "s", Local: local, Hub: srv.URL}
	c := transport.New(srv.URL)
	c.SetBearer(bearer)
	ig, _ := ignoreFor(m)
	if _, _, e := d.guardedSync(c, m, "", 1, ig, nil); e != nil {
		t.Fatal(e)
	}
	return d, m, c, local
}

func ignoreFor(m config.Mount) (*ignore.Matcher, error) { return ignore.Load(m.Local, nil) }

func TestDeleteGuardBlocksMassDeleteAndAllowsConfirmed(t *testing.T) {
	d, m, c, local := seedShare(t, 40)
	head, _ := c.Head("s")
	for i := 0; i < 30; i++ {
		os.Remove(filepath.Join(local, fmt.Sprintf("f%03d.txt", i)))
	}
	ig, _ := ignoreFor(m)
	_, _, err := d.guardedSync(c, m, head, 2, ig, nil)
	if err == nil || !strings.Contains(err.Error(), "push blocked") {
		t.Fatalf("mass delete not blocked: %v", err)
	}
	if h, _ := c.Head("s"); h != head {
		t.Fatal("hub head advanced despite the guard")
	}
	// Confirmation file is one-shot and lets the delete through.
	os.WriteFile(filepath.Join(d.dir, allowMassDeleteFn), nil, 0600)
	if _, _, err = d.guardedSync(c, m, head, 3, ig, nil); err != nil {
		t.Fatalf("confirmed delete refused: %v", err)
	}
	if _, e := os.Stat(filepath.Join(d.dir, allowMassDeleteFn)); !os.IsNotExist(e) {
		t.Fatal("confirmation was not consumed")
	}
}

func TestDeleteGuardSmallDeletesPassAndFreshNeverDeletes(t *testing.T) {
	d, m, c, local := seedShare(t, 40)
	head, _ := c.Head("s")
	ig, _ := ignoreFor(m)
	os.Remove(filepath.Join(local, "f000.txt")) // ordinary delete: 1 of 40
	if _, _, err := d.guardedSync(c, m, head, 2, ig, nil); err != nil {
		t.Fatalf("small delete blocked: %v", err)
	}
	// No base: a missing file must be restored by the pull, never pushed as a delete.
	head, _ = c.Head("s")
	os.Remove(filepath.Join(local, "f001.txt"))
	if _, _, err := d.guardedSync(c, m, "", 3, ig, nil); err != nil {
		t.Fatal(err)
	}
	if h, _ := c.Head("s"); h != head {
		t.Fatal("no-base sync changed the hub head")
	}
	if _, e := os.Stat(filepath.Join(local, "f001.txt")); e != nil {
		t.Fatal("pull did not restore the missing file")
	}
	// Direct check of the fresh rule when pull cannot restore (file withheld locally).
	reason, err := d.deleteGuard(c, m, head, true, ig)
	if err != nil || reason != "" {
		t.Fatalf("restored tree should pass: %q %v", reason, err)
	}
	os.Remove(filepath.Join(local, "f002.txt"))
	if reason, _ = d.deleteGuard(c, m, head, true, ig); reason == "" {
		t.Fatal("fresh mount allowed a delete")
	}
}

func TestSaveManagedKeepsCLIEdits(t *testing.T) {
	dir := t.TempDir()
	managed := config.Mount{Share: "dash", Local: "/x/dash", Hub: "h", Managed: true, Revision: 2}
	d, _ := New(dir, config.Daemon{Hub: "h", Bearer: "b", Mounts: []config.Mount{managed}}, "h", t.Logf)
	// The CLI mounts a new folder and changes the hub after the daemon started.
	if _, e := config.UpdateDaemon(dir, func(c *config.Daemon) {
		c.Hub, c.Bearer = "h", "b"
		c.Mounts = []config.Mount{{Share: "cli", Local: "/x/cli", Hub: "h"}, managed}
	}); e != nil {
		t.Fatal(e)
	}
	d.cfg.Mounts = append(d.cfg.Mounts, config.Mount{Share: "dash2", Local: "/x/dash2", Hub: "h", Managed: true})
	if e := d.saveManaged(); e != nil {
		t.Fatal(e)
	}
	got, _ := config.LoadDaemon(dir)
	names := map[string]bool{}
	for _, m := range got.Mounts {
		names[m.Share] = true
	}
	if !names["cli"] || !names["dash"] || !names["dash2"] || len(got.Mounts) != 3 {
		t.Fatalf("lost an edit: %+v", got.Mounts)
	}
}

func TestPathPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d, _ := New(t.TempDir(), config.Daemon{Hub: "http://example"}, "t", t.Logf)
	mk := func(p string) string { os.MkdirAll(p, 0700); return p }
	for _, a := range []proto.Assignment{
		{Share: "s", Mode: "rw", Path: filepath.Join(home, ".config", "autostart")}, // outside root
		{Share: "s", Mode: "rw", Path: filepath.Join(home, "elsewhere")},            // outside root
		{Share: "s", Mode: "rw", PublishFrom: mk(filepath.Join(home, ".ssh"))},      // dot-folder
		{Share: "s", Mode: "rw", PublishFrom: "/etc"},                               // system dir
	} {
		if _, e := d.prepareManaged(a); e == nil {
			t.Errorf("accepted %+v", a)
		}
	}
	if _, e := d.prepareManaged(proto.Assignment{Share: "ok", Mode: "rw", Path: filepath.Join(home, "devbox", "ok")}); e != nil {
		t.Fatalf("managed root path refused: %v", e)
	}
	// Local opt-in lifts containment but not the dot-folder rule.
	d.cfg.AllowAnyPath = true
	if _, e := d.prepareManaged(proto.Assignment{Share: "o", Mode: "rw", Path: filepath.Join(home, "elsewhere")}); e != nil {
		t.Fatalf("opt-in refused: %v", e)
	}
	if _, e := d.prepareManaged(proto.Assignment{Share: "o", Mode: "rw", Path: filepath.Join(home, ".config", "autostart")}); e == nil {
		t.Fatal("opt-in allowed a dot-folder")
	}
}

func TestStatusUnsupportedCachedAndRemovalNotRepeated(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == proto.PathAssignmentStatus {
			posts.Add(1)
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	d, _ := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: "b"}, "t", t.Logf)
	m := config.Mount{Share: "s", Local: t.TempDir(), Hub: srv.URL}
	d.recordSync(m)
	d.recordErr(m, fmt.Errorf("x"))
	d.recordSync(m)
	if n := posts.Load(); n != 1 {
		t.Fatalf("posted %d times after a 404, want 1", n)
	}
}
