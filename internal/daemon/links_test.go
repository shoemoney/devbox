package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/syncer"
)

// A directory replaced by a link used to trip the mass-delete guard forever.
func TestDirReplacedByLinkDoesNotStallTheMount(t *testing.T) {
	d, m, c, local := seedShare(t, 1)
	g := d.pushGuard()
	for i := range 60 {
		writeF(t, local, fmt.Sprintf("big/f%d", i), fmt.Sprint("v", i))
	}
	base, _ := c.Head("s")
	base, _, err := g.Sync(c, m, base, 2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(local, "big")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(local, "big")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeF(t, local, "after", "still syncing")
	for now := range int64(3) {
		if base, _, err = g.Sync(c, m, base, 3+now, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	ig, _ := syncer.LoadIgnore(local)
	missing, lost, total, err := g.Scan(c, m, base, ig, nil)
	if err != nil || len(missing) != 0 || len(lost) != 0 || total < 62 {
		t.Fatalf("missing=%d lost=%d total=%d err=%v", len(missing), len(lost), total, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("wrote through the link")
	}
}
