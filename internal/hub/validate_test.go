package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/manifest"
)

func TestManifestLimitsApplyToNewEntriesOnly(t *testing.T) {
	long, deep := strings.Repeat("n", 4097), strings.Repeat("d/", 255)+"f"
	for _, p := range []string{long, deep} {
		m := manifest.Manifest{Entries: []manifest.Entry{{Path: p}}}
		if checkManifest(m, manifest.Manifest{}) == nil {
			t.Errorf("new path of %d bytes accepted", len(p))
		}
		if err := checkManifest(m, m); err != nil {
			t.Errorf("unchanged old path refused: %v", err)
		}
	}
}

// Checking is linear in the length of a path, however deep an old one is.
func TestManifestCheckIsLinear(t *testing.T) {
	m := manifest.Manifest{Entries: []manifest.Entry{{Path: strings.Repeat("a/", 200_000) + "f"}}}
	start := time.Now()
	if err := checkManifest(m, m); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v", took)
	}
}

// A file and a folder of one name cannot be assembled over two pushes, from
// either side.
func TestFileAndFolderCannotBeMergedByTwoPushes(t *testing.T) {
	file := manifest.Entry{Path: "x"}
	inside := manifest.Entry{Path: "x/y"}
	both := manifest.Manifest{Entries: []manifest.Entry{file, inside}}
	for _, first := range []manifest.Entry{file, inside} {
		if checkManifest(both, manifest.Manifest{Entries: []manifest.Entry{first}}) == nil {
			t.Errorf("accepted after %q", first.Path)
		}
	}
}
