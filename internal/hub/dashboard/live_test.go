package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
)

func liveTest(t *testing.T) *Dashboard {
	t.Helper()
	db, e := meta.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	d := New(db, "test")
	t.Cleanup(func() { d.Close(); db.Close() })
	return d
}
func drain(d *Dashboard) { done := make(chan struct{}); d.enqueue(func() { close(done) }); <-done }
func TestLiveBytesConnectionsAndNil(t *testing.T) {
	d := liveTest(t)
	if e := d.db.AddDevice("a", "Alice", []byte("key"), 0); e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, d.Reader("a", strings.NewReader("hello")))
	_, _ = d.Writer("a", io.Discard).Write([]byte("world!!"))
	d.tick()
	off1 := d.Connection("a", "one:1")
	off2 := d.Connection("a", "two:2")
	off1()
	off1()
	drain(d)
	r := httptest.NewRecorder()
	d.handleClients(r, httptest.NewRequest("GET", "/api/clients", nil))
	var cs []Client
	if e := json.Unmarshal(r.Body.Bytes(), &cs); e != nil {
		t.Fatal(e)
	}
	if len(cs) != 1 || !cs[0].Connected || cs[0].StreamCount != 1 || cs[0].RemoteAddress != "two:2" || cs[0].BytesUp != 5 || cs[0].BytesDown != 7 || cs[0].UpBPS != 5 {
		t.Fatalf("clients %s", r.Body)
	}
	off2()
	drain(d)
	if len(d.counter("a").streams) != 0 {
		t.Fatal("stream remained")
	}
	var nilDash *Dashboard
	nilDash.Connection("", "")()
	nilDash.Transfer("", "", "", "", false, nil)
	nilDash.FetchedManifest("", "", nil)
	nilDash.Close()
}
func TestDiffCapPrivacyAndInference(t *testing.T) {
	old := manifest.Manifest{Entries: []manifest.Entry{{Path: "edit", Size: 2}, {Path: "gone", Size: 3}}}
	cur := manifest.Manifest{Entries: []manifest.Entry{{Path: "edit", Size: 4}, {Path: "added", Size: 5}}}
	a := DiffActivity(old, cur, true)
	if a.FileCount != 3 || a.Bytes != 9 || len(a.Files) != 3 || a.Files[2].Change != "deleted" {
		t.Fatalf("diff %+v", a)
	}
	for i := 0; i < 500; i++ {
		cur.Entries = append(cur.Entries, manifest.Entry{Path: fmt.Sprintf("large/%03d", i), Size: 1})
	}
	a = DiffActivity(old, cur, true)
	if a.FileCount != 503 || len(a.Files) != FileLimit {
		t.Fatalf("cap %+v", a)
	}
	a = DiffActivity(old, cur, false)
	if len(a.Files) != 0 || a.FileCount != 503 || a.Bytes != 509 || a.RepresentativePath != "" {
		t.Fatalf("privacy %+v", a)
	}
	d := liveTest(t)
	blobs := map[string][]byte{}
	blobs["old"], _ = old.Marshal()
	blobs["new"], _ = cur.Marshal()
	get := func(id string) ([]byte, error) {
		b, ok := blobs[id]
		if !ok {
			return nil, fmt.Errorf("missing")
		}
		return b, nil
	}
	d.Transfer("a", "work", "old", "", false, get)
	drain(d)
	if e := d.db.AddSnapshot(meta.Snapshot{ID: "new", Share: "work", ManifestHash: "new"}, nil); e != nil {
		t.Fatal(e)
	}
	d.FetchedManifest("a", "new", get)
	drain(d)
	d.FetchedManifest("a", "new", get)
	drain(d)
	rows, e := d.db.ActivityLog(meta.ActivityFilter{Device: "a", Limit: 10})
	if e != nil || len(rows) != 2 {
		t.Fatalf("rows %v %v", rows, e)
	}
	var got Activity
	_ = json.Unmarshal(rows[0].Payload, &got)
	if !got.Inferred || got.Direction != "down" || got.FileCount != 503 {
		t.Fatalf("inferred %+v", got)
	}
	d.Configure(time.Hour, 100, false)
	d.Transfer("b", "work", "new", "old", false, get)
	drain(d)
	rows, _ = d.db.ActivityLog(meta.ActivityFilter{Device: "b"})
	_ = json.Unmarshal(rows[0].Payload, &got)
	if len(got.Files) != 0 || got.FileCount != 503 {
		t.Fatalf("privacy record %+v", got)
	}
}
func TestLogPaginationFiltersRetentionAndErrors(t *testing.T) {
	d := liveTest(t)
	for i := 0; i < 5; i++ {
		d.activity(Activity{Type: "transfer", Device: "a", Share: "work", Files: []File{{Path: fmt.Sprintf("docs/%d.md", i)}}})
	}
	d.activity(Activity{Type: "connect", Device: "b"})
	drain(d)
	r := httptest.NewRecorder()
	d.handleLog(r, httptest.NewRequest("GET", "/api/log?limit=2&device=a&share=work&type=transfer&path=DOCS/", nil))
	var page struct {
		Entries []Activity `json:"entries"`
		Next    string     `json:"next_cursor"`
	}
	if e := json.Unmarshal(r.Body.Bytes(), &page); e != nil {
		t.Fatal(e)
	}
	if len(page.Entries) != 2 || page.Next == "" {
		t.Fatalf("page %s", r.Body)
	}
	first := page.Entries[1].ID
	r = httptest.NewRecorder()
	d.handleLog(r, httptest.NewRequest("GET", "/api/log?limit=2&cursor="+page.Next+"&device=a", nil))
	_ = json.Unmarshal(r.Body.Bytes(), &page)
	if len(page.Entries) != 2 || page.Entries[0].ID >= first {
		t.Fatalf("cursor %s", r.Body)
	}
	d.activity(Activity{TS: 1, Type: "connect", Device: "ancient"})
	drain(d)
	d.Configure(time.Hour, 3, true)
	d.prune()
	rows, e := d.db.ActivityLog(meta.ActivityFilter{Limit: 20})
	if e != nil || len(rows) != 2 {
		t.Fatalf("pruned %d %v", len(rows), e)
	} // old row occupied one of newest 3 ids
	d.Close()
	_ = d.db.Close()
	d.storeActivity(Activity{Type: "transfer", Device: "a"})
	if d.live.errors.Load() == 0 {
		t.Fatal("write error not counted")
	}
}
