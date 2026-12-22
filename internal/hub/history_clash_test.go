package hub

import (
	"testing"

	"github.com/shoemoney/devbox/internal/manifest"
)

func TestWithFileCaseClashes(t *testing.T) {
	for _, c := range []struct {
		have, restore string
		clash         bool
	}{
		{"Docs/readme.md", "docs", true},
		{"docs", "Docs/readme.md", true},
		{"Dir", "dir/file.txt", true},
		{"a/B", "A/b", true},
		{"Docs/a", "docs/b", true}, // one directory on macOS and Windows
		{"a.txt", "A.txt", true},
		{"docs/a", "docs/b", false},
		{"docs/a", "docsx", false},
		{"docs/a", "docs/a", false},
	} {
		current := manifest.Manifest{Entries: []manifest.Entry{{Path: c.have}}}
		target := manifest.Manifest{Entries: []manifest.Entry{{Path: c.restore}}}
		if _, err := withFile(current, target, c.restore); (err != nil) != c.clash {
			t.Errorf("have %q, restore %q: %v", c.have, c.restore, err)
		}
	}
}
