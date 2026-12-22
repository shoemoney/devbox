package daemon

// Faults for the model test: a box loses the network at some request, is killed
// there (its disk freezes at that moment), or dies before saving its base. Right
// after, the hub may return to the head that box still believes it is on, which
// is what turns a half-applied pull into apparent local edits.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

type fault struct {
	mu      sync.Mutex
	bearer  string // the box it hits; "" when disarmed
	left    int    // requests still served
	tripped bool
	onTrip  func()
}

func (f *fault) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if f.bearer != "" && r.Header.Get("Authorization") == "Bearer "+f.bearer {
			if f.left <= 0 {
				if !f.tripped && f.onTrip != nil {
					f.onTrip()
				}
				f.tripped = true
				f.mu.Unlock()
				http.Error(w, "injected failure", http.StatusForbidden) // not retried: fast
				return
			}
			f.left--
		}
		f.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (f *fault) arm(bearer string, left int, onTrip func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bearer, f.left, f.tripped, f.onTrip = bearer, left, false, onTrip
}

func (f *fault) disarm() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bearer = ""
	return f.tripped
}

// copyTree copies files, links and directories; temp files may vanish mid-copy.
func copyTree(from, to string) {
	_ = filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			_ = os.MkdirAll(dst, 0o755)
		case d.Type()&os.ModeSymlink != 0:
			if target, err := os.Readlink(p); err == nil {
				_ = os.Symlink(target, dst)
			}
		default:
			in, err := os.Open(p)
			if err != nil {
				return nil
			}
			defer in.Close()
			info, err := in.Stat()
			if err != nil {
				return nil
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
			if err != nil {
				return nil
			}
			defer out.Close()
			_, _ = io.Copy(out, in)
		}
		return nil
	})
}

func emptyDir(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// freezeTree takes a copy of one instant. The client keeps working while the
// copy runs, so it repeats until the tree held still around it.
func freezeTree(from, to string) {
	for {
		before := fingerprint(from)
		emptyDir(to)
		copyTree(from, to)
		time.Sleep(2 * time.Millisecond)
		if fingerprint(from) == before && fingerprint(to) == before {
			return
		}
	}
}

func fingerprint(dir string) string {
	var out strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		data := ""
		if d.Type()&os.ModeSymlink != 0 {
			data, _ = os.Readlink(p)
		} else if !d.IsDir() {
			b, _ := os.ReadFile(p)
			data = string(b)
		}
		fmt.Fprintf(&out, "%q %v %q\n", rel, d.Type(), data)
		return nil
	})
	return out.String()
}

// faultySync syncs b under one fault, then maybe reverts the hub under it.
func (m *model) faultySync(b *modelBox) {
	kind := m.rnd.Intn(3)
	after := m.rnd.Intn(10)
	before := b.base
	frozen := m.t.TempDir()
	m.log = append(m.log, b.name+" syncs with fault: "+[]string{"network lost after request ", "killed at request ", "base never saved "}[kind]+string(rune('0'+after)))
	m.check(b, false, func() {
		if kind < 2 {
			var freeze func()
			if kind == 1 {
				freeze = func() { freezeTree(b.mount.Local, frozen) }
			}
			m.fault.arm(b.bearer, after, freeze)
		}
		m.now++
		base, pr, err := b.g.Sync(b.c, b.mount, b.base, m.now, b.excludes, nil)
		tripped := m.fault.disarm()
		m.noteSkipped(b, pr)
		switch {
		case kind == 1 && tripped: // nothing after that moment happened
			emptyDir(b.mount.Local)
			copyTree(frozen, b.mount.Local)
		case kind == 2: // the base is lost
		case err == nil:
			b.base = base
		}
	})
	if before != "" && m.rnd.Intn(4) > 0 {
		m.revert(before)
		m.log = append(m.log, b.name+" syncs")
		if _, err := m.sync(b, ""); err != nil {
			m.failf("sync of %s after a fault: %v", b.name, err)
		}
	}
}

// revert makes an earlier snapshot the head again, as someone else might.
func (m *model) revert(snapshot string) {
	c := m.boxes[0].c
	head, err := c.Head("s")
	if err != nil {
		m.failf("head: %v", err)
	}
	if head == snapshot {
		return
	}
	blob, err := c.GetBlob(snapshot)
	if err != nil {
		m.failf("blob: %v", err)
	}
	man, err := manifest.Unmarshal(blob)
	if err != nil {
		m.failf("manifest: %v", err)
	}
	seen := map[string]bool{}
	var refs []proto.ChunkRef
	for _, e := range man.Entries {
		for _, h := range e.Chunks {
			if !seen[h] {
				seen[h] = true
				refs = append(refs, proto.ChunkRef{Hash: h})
			}
		}
	}
	if _, err := c.Push(proto.PushRequest{Share: "s", Parent: head, ManifestHash: snapshot, Chunks: refs}); err != nil {
		m.failf("revert: %v", err)
	}
	m.log = append(m.log, "  the hub returns to an earlier head")
	m.head()
}
