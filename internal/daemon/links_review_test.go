package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/syncer"
)

// Links hidden by a rule on their own name are ignored, not mass-deleted.
func TestScanIgnoresLinksByTheirOwnName(t *testing.T) {
	d, m, c, local := seedShare(t, 1)
	g := d.pushGuard()
	for i := range 60 {
		if err := os.Symlink("f000.txt", filepath.Join(local, fmt.Sprintf("a%d.local", i))); err != nil {
			t.Skip(err)
		}
	}
	head, _ := c.Head("s")
	head, _, err := g.Sync(c, m, head, 2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		os.Remove(filepath.Join(local, fmt.Sprintf("a%d.local", i)))
	}
	writeF(t, local, ".devignore", "*.local\n")
	ig, _ := syncer.LoadIgnore(local)
	_, lost, total, err := g.Scan(c, m, head, ig, nil)
	if err != nil || len(lost) != 0 || total != 61 {
		t.Fatalf("lost=%d total=%d err=%v", len(lost), total, err)
	}
}
