package syncer

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/secret"
)

func TestSyncConflictRetryMergesAdvancedHead(t *testing.T) {
	for _, samePath := range []bool{false, true} {
		name := "disjoint-files"
		if samePath {
			name = "same-path-conflicting-edits"
		}
		t.Run(name, func(t *testing.T) {
			db, err := meta.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			store, err := blobstore.NewDisk(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			handler := hub.NewServer(db, store).Handler()
			clean := httptest.NewServer(handler)
			defer clean.Close()
			bob := joinDevice(t, db, clean.URL, "bob")
			rootA, rootB := t.TempDir(), t.TempDir()
			ig, err := LoadIgnore(rootA)
			if err != nil {
				t.Fatal(err)
			}
			guard, err := secret.New(nil)
			if err != nil {
				t.Fatal(err)
			}

			// Advance the hub immediately before Alice's push reaches it. Setup
			// uses the clean server, so exactly the first raced push is intercepted.
			var armed atomic.Bool
			var pushes atomic.Int32
			var interleave func() error
			interleaved := make(chan error, 1)
			wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/push" {
					pushes.Add(1)
					if armed.CompareAndSwap(true, false) {
						interleaved <- interleave()
					}
				}
				handler.ServeHTTP(w, r)
			}))
			defer wrapped.Close()
			alice := joinDevice(t, db, wrapped.URL, "alice")
			if err := bob.Publish("s"); err != nil {
				t.Fatal(err)
			}
			writeFile(t, rootB, "shared.txt", "baseline\n")
			initial, _, err := Sync(bob, rootB, "s", "", "", "bob", 1, ig, guard, nil)
			if err != nil {
				t.Fatal(err)
			}
			pr, err := Pull(alice, rootA, "s", "", "", "alice", 2, ig, guard, nil)
			if err != nil || pr.Base != initial {
				t.Fatalf("initial pull: base=%s err=%v", pr.Base, err)
			}
			writeFile(t, rootA, "a.txt", "Alice addition\n")
			writeFile(t, rootB, "b.txt", "Bob addition\n")
			if samePath {
				writeFile(t, rootA, "shared.txt", "Alice edit\n")
				writeFile(t, rootB, "shared.txt", "Bob edit\n")
			}
			var advanced string
			interleave = func() error {
				result, err := Push(bob, rootB, "s", "", ig, guard, initial, nil)
				advanced = result.Snapshot
				return err
			}

			// Hook output must identify the head actually merged on the retry.
			var hookOutput bytes.Buffer
			hk := hooks.New(rootA, "s", "alice", wrapped.URL)
			hk.Stdout = &hookOutput
			for _, event := range []string{hooks.PrePull, hooks.PostPull, hooks.OnConflict} {
				path := filepath.Join(hooks.Dir(rootA), event)
				writeFile(t, rootA, filepath.ToSlash(filepath.Join(".devbox", "hooks", event)), "#!/usr/bin/env bash\necho \"$DEVBOX_EVENT $DEVBOX_SNAPSHOT\"\ncat \"$DEVBOX_CHANGED_FILES\"\n")
				if err := os.Chmod(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			armed.Store(true)
			base, result, err := Sync(alice, rootA, "s", "", initial, "alice", 3, ig, guard, hk)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-interleaved:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("concurrent push was not exercised")
			}
			if pushes.Load() != 2 {
				t.Errorf("push attempts = %d, want rejected push then retry", pushes.Load())
			}
			if advanced == "" || advanced == initial || result.Base != advanced {
				t.Errorf("pull base = %s, want advanced head %s (initial %s)", result.Base, advanced, initial)
			}
			head, err := alice.Head("s")
			if err != nil || base != head || base == advanced {
				t.Errorf("final base=%s head=%s advanced=%s err=%v", base, head, advanced, err)
			}
			for _, event := range []string{hooks.PrePull, hooks.PostPull} {
				if !strings.Contains(hookOutput.String(), event+" "+advanced+"\n") {
					t.Errorf("missing retry %s hook for merged head; output=%q", event, hookOutput.String())
				}
			}
			if !exists(rootA, "b.txt") {
				t.Error("retry failed to apply Bob's committed file to Alice")
			}
			if samePath {
				if got := read(t, rootA, "shared.txt"); got != "Bob edit\n" {
					t.Errorf("canonical content = %q, want Bob edit", got)
				}
				if len(result.Conflicts) != 1 {
					t.Errorf("conflicts = %v, want Alice's preserved edit", result.Conflicts)
				} else if got := read(t, rootA, result.Conflicts[0]); got != "Alice edit\n" {
					t.Errorf("conflict content = %q, want Alice edit", got)
				}
				if !strings.Contains(hookOutput.String(), hooks.OnConflict+" "+advanced+"\n") {
					t.Error("missing conflict hook for merged head")
				}
			} else if len(result.Conflicts) != 0 {
				t.Errorf("disjoint edits produced conflicts: %v", result.Conflicts)
			}

			// Bob's next sync must retain his committed files and receive Alice's
			// addition and conflict copy, proving the final hub snapshot is safe.
			baseB, resultB, err := Sync(bob, rootB, "s", "", advanced, "bob", 4, ig, guard, nil)
			if err != nil {
				t.Fatal(err)
			}
			if baseB != base || len(resultB.Deleted) != 0 {
				t.Errorf("Bob convergence: base=%s want=%s deleted=%v", baseB, base, resultB.Deleted)
			}
			for _, file := range []string{"a.txt", "b.txt", "shared.txt"} {
				if !exists(rootB, file) {
					t.Errorf("Bob lost %s after retry", file)
				} else if exists(rootA, file) && read(t, rootA, file) != read(t, rootB, file) {
					t.Errorf("devices disagree on %s", file)
				}
			}
			for _, file := range result.Conflicts {
				if got := read(t, rootB, file); got != "Alice edit\n" {
					t.Errorf("propagated conflict = %q, want Alice edit", got)
				}
			}
		})
	}
}

func TestConflictBackoffBounded(t *testing.T) {
	for a := 0; a < 40; a++ {
		for i := 0; i < 50; i++ {
			if d := ConflictBackoff(a); d <= 0 || d > 500*time.Millisecond {
				t.Fatalf("attempt %d: backoff %v out of (0, 500ms]", a, d)
			}
		}
	}
}
