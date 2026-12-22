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

// An old share's deep paths cost no allocation per folder.
func TestManifestCheckIsCompact(t *testing.T) {
	m := manifest.Manifest{Entries: []manifest.Entry{{Path: strings.Repeat("a/", 100_000) + "f"}, {Path: "b"}}}
	if n := testing.AllocsPerRun(1, func() {
		if err := checkManifest(m, m); err != nil {
			t.Fatal(err)
		}
	}); n > 100 {
		t.Fatalf("%.0f allocations for two entries", n)
	}
}

func TestManifestClashesAmongManyNames(t *testing.T) {
	entry := func(p string) manifest.Entry { return manifest.Entry{Path: p} }
	list := func(paths ...string) (m manifest.Manifest) {
		for _, p := range paths {
			m.Entries = append(m.Entries, entry(p))
		}
		return m
	}
	// Neighbours in byte order that are not inside "x".
	if err := checkManifest(list("x", "x-y", "x.devboxlink", "x0", "xy/z", "x.d/e"), manifest.Manifest{}); err != nil {
		t.Error(err)
	}
	for _, m := range []manifest.Manifest{list("x", "x-y", "x/z"), list("x/a/b", "x-y", "x"), list("q/x", "q/x/y/z")} {
		if checkManifest(m, manifest.Manifest{}) == nil {
			t.Errorf("accepted %v", m.Entries)
		}
		if err := checkManifest(m, m); err != nil {
			t.Errorf("unchanged clash refused: %v", err)
		}
	}
}
