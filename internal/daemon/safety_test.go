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
	if _, _, e := d.pushGuard().Sync(c, m, "", 1, nil, nil); e != nil {
		t.Fatal(e)
	}
	return d, m, c, local
}

func ignoreFor(m config.Mount) (*ignore.Matcher, error) { return ignore.Load(m.Local, nil) }

func TestMassDeleteGuard(t *testing.T) {
	d, m, c, local := seedShare(t, 120)
	head, _ := c.Head("s")
	g := d.pushGuard()
	// Moving most files into a subfolder is a move, not a loss.
	for i := 0; i < 100; i++ {
		os.MkdirAll(filepath.Join(local, "moved"), 0o755)
		os.Rename(filepath.Join(local, fmt.Sprintf("f%03d.txt", i)), filepath.Join(local, "moved", fmt.Sprintf("f%03d.txt", i)))
	}
	if _, _, err := g.Sync(c, m, head, 2, nil, nil); err != nil {
		t.Fatalf("mass move blocked: %v", err)
	}
	head, _ = c.Head("s")
	// Real loss: 100 of 120 contents gone.
	os.RemoveAll(filepath.Join(local, "moved"))
	_, _, err := g.Sync(c, m, head, 3, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "push blocked") {
		t.Fatalf("mass delete not blocked: %v", err)
	}
	if h, _ := c.Head("s"); h != head {
		t.Fatal("hub head advanced despite the guard")
	}
	os.WriteFile(filepath.Join(d.dir, allowMassDeleteFn), nil, 0600)
	if _, _, err = g.Sync(c, m, head, 4, nil, nil); err != nil {
		t.Fatalf("confirmed delete refused: %v", err)
	}
	if _, e := os.Stat(filepath.Join(d.dir, allowMassDeleteFn)); !os.IsNotExist(e) {
		t.Fatal("confirmation was not consumed")
	}
}

func TestSmallAndMediumDeletesPass(t *testing.T) {
	d, m, c, local := seedShare(t, 40)
	head, _ := c.Head("s")
	for i := 0; i < 30; i++ { // 75% of a small share, but under 50 files
		os.Remove(filepath.Join(local, fmt.Sprintf("f%03d.txt", i)))
	}
	if _, _, err := d.pushGuard().Sync(c, m, head, 2, nil, nil); err != nil {
		t.Fatalf("delete under the file floor blocked: %v", err)
	}
}

// With no base the push adds and changes but never deletes, and never stalls,
// even when a hub file cannot be placed locally.
func TestFreshBaseNeverDeletesAndNeverStalls(t *testing.T) {
	d, m, c, local := seedShare(t, 10)
	head, _ := c.Head("s")
	// An unwritable hub path: a directory squats where the file belongs.
	os.Remove(filepath.Join(local, "f001.txt"))
	os.Mkdir(filepath.Join(local, "f001.txt"), 0o755)
	os.Remove(filepath.Join(local, "f002.txt"))
	writeF(t, local, "new.txt", "added offline")
	nb, _, err := d.pushGuard().Sync(c, m, "", 5, nil, nil)
	if err != nil {
		t.Fatalf("fresh sync stalled: %v", err)
	}
	if nb == "" || nb == head {
		t.Fatalf("fresh sync pushed nothing (base %q head %q)", nb, head)
	}
	blob, _ := c.GetBlob(nb)
	man := string(blob)
	for _, want := range []string{"f001.txt", "f002.txt", "new.txt"} {
		if !strings.Contains(man, want) {
			t.Fatalf("%s missing from pushed manifest (deleted or not added)", want)
		}
	}
	if _, e := os.Stat(filepath.Join(local, "f002.txt")); e != nil {
		t.Fatal("pull did not restore the missing file")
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
		{Share: "s", Mode: "rw", PublishFrom: filepath.Dir(home)},                   // contains home
		{Share: "s", Mode: "rw", PublishFrom: "/home"},
		{Share: "s", Mode: "rw", PublishFrom: mk(filepath.Join(home, "Library", "LaunchAgents"))},
		{Share: "s", Mode: "rw", PublishFrom: mk(filepath.Join(home, "bin"))},
	} {
		if _, e := d.prepareManaged(a); e == nil {
			t.Errorf("accepted %+v", a)
		}
	}
	if _, e := d.prepareManaged(proto.Assignment{Share: "ok", Mode: "rw", Path: filepath.Join(home, "devbox", "ok")}); e != nil {
		t.Fatalf("managed root path refused: %v", e)
	}
	// A publish source outside ~/devbox is fine, and hub files never land in its dot-dirs.
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"head":""}`)) }))
	defer empty.Close()
	d2, _ := New(t.TempDir(), config.Daemon{Hub: empty.URL, Bearer: "b"}, "t", t.Logf)
	pm, e := d2.prepareManaged(proto.Assignment{Share: "pub", Mode: "rw", PublishFrom: mk(filepath.Join(home, "projects", "x"))})
	if e != nil {
		t.Fatalf("publish source outside ~/devbox refused: %v", e)
	}
	if len(pm.Exclude) != 1 || pm.Exclude[0] != ".*/" {
		t.Fatalf("publish mount may write into dot-folders: %+v", pm.Exclude)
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
	// A proxy 404 with another body does not switch reports off.
	d2, _ := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: "b"}, "t", t.Logf)
	if d2.noteStatusErr(fmt.Errorf("devbox: <html>bad gateway page</html> (status 404)")) {
		t.Fatal("foreign 404 treated as unsupported")
	}
	// The verdict expires.
	d.statusUnsupported.Store(time.Now().Add(-time.Second).UnixNano())
	if d.statusUnsupportedNow() {
		t.Fatal("unsupported verdict never expires")
	}
}

// A restart must keep every sync base: an offline delete stays deleted and an
// offline edit is pushed, with no resurrected file and no conflict copy.
func TestRestartKeepsBasesOfflineDeleteAndEdit(t *testing.T) {
	db, _ := meta.Open(":memory:")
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
	writeF(t, source, "keep.txt", "keep")
	writeF(t, source, "gone.txt", "gone")
	writeF(t, source, "edit.txt", "v1")
	da, _ := New(t.TempDir(), config.Daemon{Hub: srv.URL, Bearer: bearerA, ManagedRoot: filepath.Join(base, "a")}, "A", t.Logf)
	bdir := t.TempDir()
	cfgB := config.Daemon{Hub: srv.URL, Bearer: bearerB, ManagedRoot: filepath.Join(base, "b")}
	config.SaveDaemon(bdir, cfgB)
	startB := func() (*Daemon, func()) {
		cfg, _ := config.LoadDaemon(bdir)
		d, e := New(bdir, cfg, "B", t.Logf)
		if e != nil {
			t.Fatal(e)
		}
		return d, startDaemons(t, d)
	}
	stopA := startDaemons(t, da)
	defer stopA()
	_, stopB := startB()
	call := func(method, path, body string) {
		req, _ := http.NewRequest(method, api.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, e := http.DefaultClient.Do(req)
		if e != nil || resp.StatusCode != 200 {
			t.Fatalf("%s %s: %v %v", method, path, e, resp)
		}
		resp.Body.Close()
	}
	b, _ := json.Marshal(map[string]string{"name": "project", "from_device": ids["A"], "from_path": source})
	call("POST", "/api/shares", string(b))
	call("PUT", "/api/clients/"+ids["B"]+"/shares/project", `{"mode":"rw"}`)
	dest := filepath.Join(base, "b", "project")
	if !waitFor(filepath.Join(dest, "edit.txt"), "v1", 5*time.Second) || !waitFor(filepath.Join(dest, "gone.txt"), "gone", 5*time.Second) {
		t.Fatal("initial download failed")
	}
	time.Sleep(600 * time.Millisecond)
	stopB()
	// Offline changes on B.
	os.Remove(filepath.Join(dest, "gone.txt"))
	writeF(t, dest, "edit.txt", "v2 offline")
	_, stopB2 := startB()
	defer stopB2()
	if !waitFor(filepath.Join(source, "edit.txt"), "v2 offline", 6*time.Second) {
		t.Fatal("offline edit did not reach the source")
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := os.Stat(filepath.Join(source, "gone.txt")); os.IsNotExist(e) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, e := os.Stat(filepath.Join(source, "gone.txt")); !os.IsNotExist(e) {
		t.Fatal("offline delete was not propagated")
	}
	if _, e := os.Stat(filepath.Join(dest, "gone.txt")); !os.IsNotExist(e) {
		t.Fatal("deleted file was resurrected on restart")
	}
	for _, root := range []string{dest, source} {
		ents, _ := os.ReadDir(root)
		for _, e := range ents {
			if strings.Contains(e.Name(), "conflict") {
				t.Fatalf("conflict copy %s in %s", e.Name(), root)
			}
		}
	}
}

// Root's home is /root: folders inside it are normal project folders, not system
// directories. System folders outside home stay refused.
func TestPathPolicyRootHome(t *testing.T) {
	d, _ := New(t.TempDir(), config.Daemon{Hub: "http://example", ManagedRoot: t.TempDir()}, "t", t.Logf)
	if e := d.checkPathPolicy("/root/projects/myapp", "/root", true); e != nil {
		t.Fatalf("root's project folder refused: %v", e)
	}
	for _, p := range []string{"/etc/nginx", "/root/.ssh", "/root/bin"} {
		if d.checkPathPolicy(p, "/root", true) == nil {
			t.Errorf("%s accepted", p)
		}
	}
}
