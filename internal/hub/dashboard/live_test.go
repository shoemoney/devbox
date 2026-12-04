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
	if e := d.db.AddSnapshot(meta.Snapshot{ID: "old", Share: "work", ManifestHash: "old"}, nil); e != nil {
		t.Fatal(e)
	}
	d.Transfer("a", "work", "old", "", false, get)
	drain(d)
	if e := d.db.AddSnapshot(meta.Snapshot{ID: "new", Share: "work", ManifestHash: "new"}, nil); e != nil {
		t.Fatal(e)
	}
	d.RememberManifest("new")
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

func TestPullDoesNotInferBaseOrMoveBackwards(t *testing.T) {
	d := liveTest(t)
	if err := d.db.CreateShare("work", "", 0); err != nil {
		t.Fatal(err)
	}
	blobs := map[string][]byte{}
	for i, id := range []string{"base", "head", "next"} {
		m := manifest.Manifest{}
		for j := 0; j <= i; j++ {
			m.Entries = append(m.Entries, manifest.Entry{Path: fmt.Sprintf("%d.txt", j), Size: 1})
		}
		blobs[id], _ = m.Marshal()
		if err := d.db.AddSnapshot(meta.Snapshot{ID: id, Share: "work", ManifestHash: id, CreatedAt: 1}, nil); err != nil {
			t.Fatal(err)
		}
		d.RememberManifest(id)
	}
	get := func(id string) ([]byte, error) { return blobs[id], nil }
	if err := d.db.SetKnownSnapshot("puller", "work", "base"); err != nil {
		t.Fatal(err)
	}
	// Head fetch advances once; the base fetch used to generate a reverse diff.
	d.FetchedManifest("puller", "head", get)
	d.FetchedManifest("puller", "base", get)
	d.FetchedManifest("puller", "head", get)
	drain(d)
	rows, err := d.db.ActivityLog(meta.ActivityFilter{Device: "puller"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("downloads = %d, err %v", len(rows), err)
	}
	var a Activity
	if err := json.Unmarshal(rows[0].Payload, &a); err != nil {
		t.Fatal(err)
	}
	if !a.Inferred || a.Direction != "down" || len(a.Files) != 1 || a.Files[0].Path != "1.txt" || a.Files[0].Change != "added" {
		t.Fatalf("download %+v", a)
	}
	if got := d.db.KnownSnapshot("puller", "work"); got != "head" {
		t.Fatalf("pointer %s", got)
	}
	// Even a late upload job cannot move an observed pointer backwards.
	d.Transfer("puller", "work", "base", "", false, get)
	drain(d)
	if got := d.db.KnownSnapshot("puller", "work"); got != "head" {
		t.Fatalf("late upload moved pointer to %s", got)
	}
	// No baseline: an old fetched manifest is not download evidence.
	d.FetchedManifest("new-device", "base", get)
	drain(d)
	if got := d.db.KnownSnapshot("new-device", "work"); got != "" {
		t.Fatalf("old first fetch set pointer %s", got)
	}
	d.FetchedManifest("new-device", "next", get)
	drain(d)
	if got := d.db.KnownSnapshot("new-device", "work"); got != "next" {
		t.Fatalf("head first fetch pointer %s", got)
	}
}

func TestNonManifestFetchDoesNoWork(t *testing.T) {
	d := liveTest(t)
	// An unavailable DB and full job queue must have no effect on chunk fetches.
	d.Close()
	_ = d.db.Close()
	for len(d.live.jobs) < cap(d.live.jobs) {
		d.live.jobs <- func() {}
	}
	before := d.live.errors.Load()
	allocs := testing.AllocsPerRun(1000, func() { d.FetchedManifest("device", "chunk", nil) })
	if allocs != 0 || d.live.errors.Load() != before {
		t.Fatalf("chunk fetch: allocs=%v errors=%d", allocs, d.live.errors.Load()-before)
	}
}

func TestManifestCacheStartupAndBound(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.AddSnapshot(meta.Snapshot{ID: "saved", Share: "work", ManifestHash: "saved"}, nil); err != nil {
		t.Fatal(err)
	}
	d := New(db, "test")
	defer d.Close()
	if _, ok := d.live.manifests["saved"]; !ok {
		t.Fatal("startup missed manifest")
	}
	for i := 0; i < manifestCacheLimit; i++ {
		d.RememberManifest(fmt.Sprint(i))
	}
	if len(d.live.manifests) != manifestCacheLimit {
		t.Fatal("unbounded cache")
	}
	if _, ok := d.live.manifests["saved"]; ok {
		t.Fatal("old entry retained")
	}
}

func TestLogBusyReturnsJSON(t *testing.T) {
	d := liveTest(t)
	d.logMu.Lock()
	defer d.logMu.Unlock()
	r := httptest.NewRecorder()
	d.handleLog(r, httptest.NewRequest("GET", "/api/log?path=x", nil))
	var got map[string]string
	if r.Code != 429 || r.Header().Get("Content-Type") != "application/json" || json.Unmarshal(r.Body.Bytes(), &got) != nil || got["error"] == "" {
		t.Fatalf("busy response %d %s", r.Code, r.Body)
	}
}

func BenchmarkFetchedNonManifest(b *testing.B) {
	db, err := meta.Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	d := New(db, "bench")
	defer db.Close()
	defer d.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.FetchedManifest("device", "chunk", nil)
		if i%512 == 0 {
			drain(d)
		}
	}
	drain(d)
}
