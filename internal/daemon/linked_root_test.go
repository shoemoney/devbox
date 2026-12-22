package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/transport"
)

// The mass-delete check and the push see one folder, also when the mount symlink
// is pointed at an empty one in between.
func TestGuardMountSymlinkRetargeted(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	next := hub.NewServer(db, store).Handler()
	link, empty := filepath.Join(t.TempDir(), "link"), t.TempDir()
	var armed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.CompareAndSwap(true, false) {
			os.Remove(link)
			if err := os.Symlink(empty, link); err != nil {
				t.Error(err)
			}
		}
		next.ServeHTTP(w, r)
	}))
	defer srv.Close()
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	c := transport.New(srv.URL)
	c.SetBearer(join(t, db, srv.URL, "a"))
	if err := c.Publish("s"); err != nil {
		t.Fatal(err)
	}
	g, m := &Guard{Dir: t.TempDir(), Host: "a"}, config.Mount{Share: "s", Local: link, Hub: srv.URL}
	base, _, err := g.Sync(c, m, "", 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if got, _, err := g.Sync(c, m, base, 2, nil, nil); err != nil || got != base {
		t.Errorf("the hub moved from %s to %s: %v", base, got, err)
	}
	if armed.Load() {
		t.Error("the symlink was never retargeted")
	}
}

// Errors name the mount as configured, so that scrubbing still finds it.
func TestLinkedMountErrorNamesTheMount(t *testing.T) {
	real, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(filepath.Join(real, ".devbox"), nil, 0o644); err != nil { // no lock can be kept here
		t.Fatal(err)
	}
	m := config.Mount{Share: "s", Local: link, Hub: "http://127.0.0.1:1", ReadOnly: true}
	d, err := New(t.TempDir(), config.Daemon{Hub: m.Hub}, "a", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	d.syncMount(transport.New(m.Hub), m)
	d.mu.Lock()
	msg := d.lastErr[mountKey(m)]
	d.mu.Unlock()
	if !strings.Contains(msg, link) || strings.Contains(msg, real) {
		t.Errorf("error does not name the mount: %q", msg)
	}
}
