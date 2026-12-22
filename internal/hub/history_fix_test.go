package hub_test

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func (h *histHub) head() string {
	h.t.Helper()
	head, err := h.alice.Head("proj")
	if err != nil {
		h.t.Fatal(err)
	}
	return head
}

// Only the manifest blob is gone: its chunks are all still referenced, and the
// hub has the manifest cached.
func TestRestoreRefusesMissingManifestBlob(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "same\n"})
	v2 := h.push(map[string]any{"b.txt": "more\n"})
	if code := h.call("GET", "/api/shares/proj/history/"+v1, "", nil, nil); code != 200 {
		t.Fatal(code)
	}
	if err := h.store.Delete(v1); err != nil {
		t.Fatal(err)
	}
	if r, code := h.restore(v1, ""); code != 410 {
		t.Fatalf("restore of a manifest-less snapshot: %d %+v", code, r)
	}
	if h.head() != v2 {
		t.Fatal("head moved")
	}
}

// Restore checks and promotes under the same lock as GC, so a sweep that holds
// it finishes first and the restore sees the result.
func TestRestoreWaitsForDataLock(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "same\n"})
	v2 := h.push(map[string]any{"b.txt": "more\n"})
	var lock sync.Mutex
	h.srv.SetDataLock(func() (func(), error) { lock.Lock(); return lock.Unlock, nil })
	lock.Lock() // the sweep
	done := make(chan int, 1)
	go func() {
		_, code := h.restore(v1, "")
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatal("restore did not wait for the sweep", code)
	case <-time.After(300 * time.Millisecond):
	}
	if err := h.store.Delete(v1); err != nil {
		t.Fatal(err)
	}
	lock.Unlock()
	if code := <-done; code != 410 {
		t.Fatal(code)
	}
	if h.head() != v2 {
		t.Fatal("head moved")
	}
}

// during runs f once, after the restore has read its inputs and before it commits.
func (h *histHub) during(f func()) {
	var once sync.Once
	h.srv.SetDataLock(func() (func(), error) { once.Do(f); return func() {}, nil })
}

func (h *histHub) restoreEntries() int {
	h.t.Helper()
	var log struct{ Entries []struct{ ID int64 } }
	h.call("GET", "/api/log?type=restore", "", nil, &log)
	return len(log.Entries)
}

// A snapshot that left the share (re-created share, pruned row) is not promoted.
func TestRestoreRequiresSourceStillInShare(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n"})
	v2 := h.push(map[string]any{"a.txt": "new\n"})
	h.during(func() {
		if err := h.db.DeleteSnapshot("proj", v1, nil); err != nil {
			t.Error(err)
		}
	})
	if r, code := h.restore(v1, ""); code != 410 {
		t.Fatalf("%d %+v", code, r)
	}
	if h.head() != v2 || h.restoreEntries() != 0 {
		t.Fatal("restored a snapshot the share no longer has")
	}
}

// When a box publishes the same content first, the dashboard changed nothing.
func TestRestoreReplayIsNotAChange(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n"})
	h.push(map[string]any{"a.txt": "new\n"})
	h.during(func() { h.push(map[string]any{"a.txt": "old\n"}) })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	events, ready := make(chan string, 8), make(chan struct{})
	go h.alice.ManagedEvents(ctx, func(e proto.Event) {
		if e.Share == "proj" {
			events <- e.Snapshot
		}
	}, func() { close(ready) })
	<-ready
	defer func() {
		// Only the box's push was announced; the next push marks the end.
		sentinel := h.push(map[string]any{"end": "end\n"})
		var seen []string
		for id := ""; id != sentinel; seen = append(seen, id) {
			select {
			case id = <-events:
			case <-ctx.Done():
				t.Error("no sentinel event")
				return
			}
		}
		if len(seen) != 2 || seen[0] != v1 {
			t.Errorf("announced %v", seen)
		}
	}()
	r, code := h.restore(v1, "")
	if code != 200 || r.Changed || r.Head != v1 || r.FileCount != 0 || h.restoreEntries() != 0 {
		t.Fatalf("%d %+v", code, r)
	}
}

// The audit row commits with the head move, or neither does.
func TestRestoreWithoutAuditDoesNotMoveHead(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n"})
	v2 := h.push(map[string]any{"a.txt": "new\n"})
	raw, err := sql.Open("sqlite", h.dbPath+"?_pragma=busy_timeout(10000)") // the hub may be writing
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON dashboard_activity WHEN NEW.type='restore' BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if r, code := h.restore(v1, ""); code != 500 {
		t.Fatalf("%d %+v", code, r)
	}
	if h.head() != v2 {
		t.Fatal("head moved without an audit entry")
	}
}

func TestAmbiguousPrefixCountsEveryMatch(t *testing.T) {
	h := newHistHub(t)
	for i := range 8 {
		id := "aaaaaaaa" + strings.Repeat(strconv.Itoa(i), 56)
		if err := h.db.AddSnapshot(meta.Snapshot{ID: id, Share: "proj", ManifestHash: id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var r struct{ Error string }
	code := h.call("GET", "/api/shares/proj/history/aaaaaaaa", "", nil, &r)
	if code != 409 || !strings.Contains(r.Error, "matches 8 snapshots") || !strings.Contains(r.Error, "and 2 more") {
		t.Fatalf("%d %q", code, r.Error)
	}
}

func TestPathHistoryPageIsCappedAt100(t *testing.T) {
	h := newHistHub(t)
	for i := range 101 {
		h.push(map[string]any{"a": strings.Repeat("x", i+1)})
	}
	var page struct {
		Searched int
		Next     string `json:"next_cursor"`
	}
	h.call("GET", "/api/shares/proj/history?path=a&limit=500", "", nil, &page)
	if page.Searched != 100 || page.Next == "" {
		t.Fatalf("%+v", page)
	}
}
