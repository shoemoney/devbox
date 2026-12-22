package hub_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/daemon"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

type histHub struct {
	t         *testing.T
	db        *meta.DB
	dbPath    string
	srv       *hub.Server
	store     *raceStore
	dash      *dashboard.Dashboard
	api, ui   *httptest.Server
	alice     *transport.Client
	aliceRoot string

	trafficMu sync.Mutex
	running   map[string]int       // bearer header -> requests in progress
	lastDone  map[string]time.Time // bearer header -> last request finished
}

// track records each device's sync requests; the event stream stays open and is
// not one.
func (h *histHub) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != proto.PathEvents {
			who := r.Header.Get(proto.AuthHeader)
			h.trafficMu.Lock()
			h.running[who]++
			h.trafficMu.Unlock()
			defer func() {
				h.trafficMu.Lock()
				h.running[who]--
				h.lastDone[who] = time.Now()
				h.trafficMu.Unlock()
			}()
		}
		next.ServeHTTP(w, r)
	})
}

// quiet reports that a device has no sync under way. Pause lets a running sync
// finish, so an edit is only safely unsynced after this.
func (h *histHub) quiet(c *transport.Client) bool {
	who := "Bearer " + c.Bearer()
	h.trafficMu.Lock()
	defer h.trafficMu.Unlock()
	return h.running[who] == 0 && time.Since(h.lastDone[who]) > time.Second
}

// raceStore runs hook once, on the first read of the watched blob.
type raceStore struct {
	blobstore.Store
	mu    sync.Mutex
	watch string
	hook  func()
}

func (s *raceStore) Get(hash string) ([]byte, error) {
	s.mu.Lock()
	hook := s.hook
	if hash == s.watch {
		s.hook, s.watch = nil, ""
	} else {
		hook = nil
	}
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return s.Store.Get(hash)
}

func newHistHub(t *testing.T) *histHub {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db, err := meta.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	disk, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &histHub{t: t, running: map[string]int{}, lastDone: map[string]time.Time{}, db: db, dbPath: dbPath, store: &raceStore{Store: disk}, dash: dashboard.New(db, "test")}
	t.Cleanup(h.dash.Close)
	srv := hub.NewServer(db, h.store).WithDashboard(h.dash)
	h.srv = srv
	h.api = httptest.NewServer(h.track(srv.Handler()))
	t.Cleanup(h.api.Close)
	t.Cleanup(srv.CloseEventStreams)
	h.ui = httptest.NewServer(h.dash.Handler())
	t.Cleanup(h.ui.Close)
	h.alice = h.join("alice")
	if err := h.alice.Publish("proj"); err != nil {
		t.Fatal(err)
	}
	h.aliceRoot = t.TempDir()
	return h
}

func (h *histHub) join(name string) *transport.Client {
	h.t.Helper()
	if err := h.db.CreateToken(hub.HashToken(name+"-tok"), time.Now().Unix()+3600); err != nil {
		h.t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	c := transport.New(h.api.URL)
	if _, err := c.Join(name+"-tok", name, pub, priv); err != nil {
		h.t.Fatal(err)
	}
	return c
}

func put(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// push writes files (nil body deletes) and pushes alice's tree.
func (h *histHub) push(files map[string]any) string {
	h.t.Helper()
	for name, body := range files {
		if body == nil {
			if err := os.Remove(filepath.Join(h.aliceRoot, filepath.FromSlash(name))); err != nil {
				h.t.Fatal(err)
			}
			continue
		}
		put(h.t, h.aliceRoot, name, body.(string))
	}
	head, err := h.alice.Head("proj")
	if err != nil {
		h.t.Fatal(err)
	}
	ig, err := syncer.LoadIgnore(h.aliceRoot)
	if err != nil {
		h.t.Fatal(err)
	}
	guard, err := secret.New(nil)
	if err != nil {
		h.t.Fatal(err)
	}
	res, err := syncer.Push(h.alice, h.aliceRoot, "proj", "", ig, guard, head, nil)
	if err != nil || res.Conflict {
		h.t.Fatal(res, err)
	}
	return res.Snapshot
}

func (h *histHub) call(method, path, body string, header map[string]string, out any) int {
	h.t.Helper()
	req, err := http.NewRequest(method, h.ui.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			h.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
		}
	}
	return resp.StatusCode
}

type restoreReply struct {
	OK        bool   `json:"ok"`
	Changed   bool   `json:"changed"`
	Head      string `json:"head"`
	Previous  string `json:"previous_head"`
	FileCount int    `json:"file_count"`
	Error     string `json:"error"`
}

func (h *histHub) restore(snapshot, path string) (restoreReply, int) {
	h.t.Helper()
	b, _ := json.Marshal(map[string]string{"snapshot": snapshot, "path": path})
	var r restoreReply
	code := h.call("POST", "/api/shares/proj/restore", string(b), nil, &r)
	return r, code
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func is(root, name, want string) func() bool {
	return func() bool {
		b, err := os.ReadFile(filepath.Join(root, name))
		return err == nil && string(b) == want
	}
}

// Two running daemons receive a dashboard restore; the box that was holding an
// unsynced edit keeps it as a conflict copy.
func TestDashboardRestoreReachesLiveBoxesAndKeepsUnsyncedEdits(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"notes.txt": "v1\n", "keep.txt": "keep\n"})

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	start := func(c *transport.Client, name string) (*daemon.Daemon, string) {
		root, dir := t.TempDir(), t.TempDir()
		d, err := daemon.New(dir, config.Daemon{Hub: h.api.URL, Bearer: c.Bearer(),
			Mounts: []config.Mount{{Share: "proj", Local: root, Hub: h.api.URL}}}, name, func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.Run(ctx); err != nil {
				t.Error(err)
			}
		}()
		return d, root
	}
	defer func() { cancel(); wg.Wait() }()
	_, a := start(h.join("boxa"), "boxa")
	boxb := h.join("boxb")
	db, b := start(boxb, "boxb")
	eventually(t, "initial sync", func() bool { return is(a, "notes.txt", "v1\n")() && is(b, "keep.txt", "keep\n")() })

	put(t, a, "notes.txt", "v2\n")
	if err := os.Remove(filepath.Join(a, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "v2 on box b", func() bool {
		_, err := os.Stat(filepath.Join(b, "keep.txt"))
		return os.IsNotExist(err) && is(b, "notes.txt", "v2\n")()
	})

	db.Pause()
	eventually(t, "box b to finish syncing", func() bool { return h.quiet(boxb) })
	put(t, b, "notes.txt", "unsynced on b\n")

	got, code := h.restore(v1[:10], "keep.txt")
	if code != 200 || !got.Changed || got.FileCount != 1 || got.Head == got.Previous {
		t.Fatalf("file restore %d %+v", code, got)
	}
	eventually(t, "deleted file back on box a", is(a, "keep.txt", "keep\n"))
	if got, code = h.restore(v1, ""); code != 200 || !got.Changed || got.Head != v1 {
		t.Fatalf("share restore %d %+v", code, got)
	}
	eventually(t, "old content on box a", is(a, "notes.txt", "v1\n"))
	if !is(b, "notes.txt", "unsynced on b\n")() {
		t.Fatal("paused box was touched")
	}

	db.Resume()
	conflict := func(root string) bool {
		m, _ := filepath.Glob(filepath.Join(root, "notes.conflict-*.txt"))
		return len(m) == 1 && is(root, filepath.Base(m[0]), "unsynced on b\n")()
	}
	eventually(t, "conflict copy on both boxes", func() bool {
		return conflict(b) && conflict(a) && is(b, "notes.txt", "v1\n")() && is(b, "keep.txt", "keep\n")()
	})
}

func TestDashboardHistoryAPI(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"notes.txt": "one\n", "dir/gone.txt": "bye\n"})
	v2 := h.push(map[string]any{"notes.txt": "two two\n"})
	v3 := h.push(map[string]any{"dir/gone.txt": nil, "new.txt": "n\n"})

	type snap struct {
		ID, Parent, Device, Change string
		DeviceName                 string `json:"device_name"`
		Current, Pruned            bool
		Added, Modified, Deleted   int
		Bytes, Size                int64
		Restore                    struct{ Snapshot, Path string }
	}
	var list struct {
		Head    string
		Entries []snap
		Next    string `json:"next_cursor"`
	}
	if code := h.call("GET", "/api/shares/proj/history?limit=2", "", nil, &list); code != 200 {
		t.Fatal(code)
	}
	if list.Head != v3 || len(list.Entries) != 2 || list.Next == "" || !list.Entries[0].Current || list.Entries[0].DeviceName != "alice" ||
		list.Entries[0].Added != 1 || list.Entries[0].Deleted != 1 || list.Entries[1].Modified != 1 || list.Entries[1].Bytes != 8 {
		t.Fatalf("page 1 %+v", list)
	}
	h.call("GET", "/api/shares/proj/history?limit=2&cursor="+list.Next, "", nil, &list)
	if len(list.Entries) != 1 || list.Entries[0].ID != v1 || list.Next != "" || list.Entries[0].Added != 2 {
		t.Fatalf("page 2 %+v", list)
	}

	var detail struct {
		Snapshot  snap
		Files     []struct{ Path, Change string }
		FileCount int  `json:"file_count"`
		Hidden    bool `json:"names_hidden"`
	}
	h.call("GET", "/api/shares/proj/history/"+v3[:8], "", nil, &detail)
	if detail.Snapshot.ID != v3 || detail.Snapshot.Parent != v2 || detail.FileCount != 2 || detail.Files[0].Path != "dir/gone.txt" || detail.Files[0].Change != "deleted" {
		t.Fatalf("detail %+v", detail)
	}

	var file struct {
		Exists  bool
		Events  []snap
		Restore *struct{ Snapshot, Path string }
	}
	h.call("GET", "/api/shares/proj/history?path=dir/gone.txt", "", nil, &file)
	if file.Exists || len(file.Events) != 2 || file.Events[0].Change != "deleted" || file.Restore == nil || file.Restore.Snapshot != v2 {
		t.Fatalf("path %+v", file)
	}

	// Refused restores change nothing.
	body := `{"snapshot":"` + v1 + `"}`
	for name, c := range map[string]struct {
		body   string
		header map[string]string
		want   int
	}{
		"cross origin": {body, map[string]string{"Origin": "http://evil.example"}, 403},
		"cross site":   {body, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		"bad host":     {body, map[string]string{"Host": "evil.example"}, 403},
		"form post":    {body, map[string]string{"Content-Type": "text/plain"}, 415},
		"bad json":     {`{"snapshot":"` + v1 + `","x":1}`, nil, 400},
		"short id":     {`{"snapshot":"ab"}`, nil, 400},
		"unknown id":   {`{"snapshot":"` + strings.Repeat("0", 64) + `"}`, nil, 404},
		"not there":    {`{"snapshot":"` + v1 + `","path":"new.txt"}`, nil, 404},
	} {
		if code := h.call("POST", "/api/shares/proj/restore", c.body, c.header, nil); code != c.want {
			t.Fatalf("%s: %d want %d", name, code, c.want)
		}
	}
	if code := h.call("POST", "/api/shares/nosuch/restore", body, nil, nil); code != 404 {
		t.Fatal(code)
	}
	h.dash.ConfigureAdmin(dashboard.AdminOptions{Disabled: true})
	if _, code := h.restore(v1, ""); code != 403 {
		t.Fatal("view-only dashboard restored", code)
	}
	h.dash.ConfigureAdmin(dashboard.AdminOptions{})
	if head, _ := h.alice.Head("proj"); head != v3 {
		t.Fatal("head moved")
	}

	// A device learns about the restore exactly as it does about a push.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	events, ready := make(chan string, 4), make(chan struct{})
	go h.alice.ManagedEvents(ctx, func(e proto.Event) {
		if e.Share == "proj" {
			events <- e.Snapshot
		}
	}, func() { close(ready) })
	<-ready

	got, code := h.restore(file.Restore.Snapshot, file.Restore.Path)
	if code != 200 || !got.Changed || got.Previous != v3 {
		t.Fatalf("restore %d %+v", code, got)
	}
	select {
	case id := <-events:
		if id != got.Head {
			t.Fatal("notified", id)
		}
	case <-ctx.Done():
		t.Fatal("no notification")
	}
	rows, err := h.db.SnapshotPage("proj", 0, 0, 10)
	if err != nil || len(rows) != 4 || rows[0].ID != got.Head || rows[0].Parent != v3 || rows[0].Device != "dashboard" {
		t.Fatalf("history rewritten: %+v %v", rows, err)
	}
	again, code := h.restore(file.Restore.Snapshot, file.Restore.Path)
	if code != 200 || again.Changed {
		t.Fatalf("second restore %d %+v", code, again)
	}

	var log struct {
		Entries []dashboard.Activity
	}
	h.call("GET", "/api/log?type=restore", "", nil, &log)
	if len(log.Entries) != 1 || log.Entries[0].Actor != "loopback" || log.Entries[0].RestoredFrom != v2 ||
		log.Entries[0].FileCount != 1 || log.Entries[0].Files[0].Path != "dir/gone.txt" {
		t.Fatalf("activity %+v", log.Entries)
	}

	// Filename privacy hides paths everywhere here, counts stay.
	h.dash.Configure(time.Hour, 100, false)
	h.call("GET", "/api/shares/proj/history/"+v3, "", nil, &detail)
	if !detail.Hidden || len(detail.Files) != 0 || detail.FileCount != 2 {
		t.Fatalf("privacy %+v", detail)
	}
	if code := h.call("GET", "/api/shares/proj/history?path=new.txt", "", nil, nil); code != 403 {
		t.Fatal(code)
	}
	if r, code := h.restore(v3, ""); code != 200 || !r.Changed {
		t.Fatal(code)
	}
	h.call("GET", "/api/log?type=restore", "", nil, &log)
	if len(log.Entries) != 2 || len(log.Entries[0].Files) != 0 || log.Entries[0].FileCount != 1 {
		t.Fatalf("privacy activity %+v", log.Entries)
	}
}

func TestDashboardRestoreRaceRefcountsClashAndPruned(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "aaa\n", "gone.txt": "gone\n", "d": "file\n"})
	h.push(map[string]any{"gone.txt": nil, "d": nil})
	h.push(map[string]any{"d/inside.txt": "x\n"})

	// A push lands while the restore is being computed: it must survive.
	h.store.mu.Lock()
	h.store.watch = v1
	var raced string
	h.store.hook = func() { raced = h.push(map[string]any{"late.txt": "late\n"}) }
	h.store.mu.Unlock()
	got, code := h.restore(v1, "gone.txt")
	if code != 200 || raced == "" || got.Previous != raced {
		t.Fatalf("race %d %+v (racing push %s)", code, got, raced)
	}
	if r, code := h.restore(v1, "d"); code != 409 || !strings.Contains(r.Error, "collides") {
		t.Fatalf("clash %d %+v", code, r)
	}

	var detail struct {
		FileCount int `json:"file_count"`
	}
	h.call("GET", "/api/shares/proj/history/"+got.Head, "", nil, &detail)
	if detail.FileCount != 1 {
		t.Fatalf("restore dropped the racing push: %+v", detail)
	}

	// Every snapshot row holds one reference to each of its distinct chunks.
	rows, err := h.db.SnapshotPage("proj", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{}
	for _, row := range rows {
		b, err := h.store.Get(row.ID)
		if err != nil {
			t.Fatal(err)
		}
		m, err := manifest.Unmarshal(b)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, e := range m.Entries {
			for _, c := range e.Chunks {
				if !seen[c] {
					seen[c], want[c] = true, want[c]+1
				}
			}
		}
	}
	for c, n := range want {
		if rc, err := h.db.ChunkRefcount(c); err != nil || rc != n {
			t.Fatalf("refcount %s = %d, want %d (%v)", c[:8], rc, n, err)
		}
	}

	if err := h.store.Delete(v1); err != nil {
		t.Fatal(err)
	}
	// The hub cached v1 while restoring from it, so prune a chunk as well.
	if err := h.store.Delete(chunk.Hash([]byte("file\n"))); err != nil {
		t.Fatal(err)
	}
	if r, code := h.restore(v1, ""); code != 410 {
		t.Fatalf("pruned %d %+v", code, r)
	}
}
