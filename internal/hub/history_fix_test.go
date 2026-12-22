package hub_test

import (
	"database/sql"
	"sync"
	"testing"
	"time"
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
	raw, err := sql.Open("sqlite", h.dbPath)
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
