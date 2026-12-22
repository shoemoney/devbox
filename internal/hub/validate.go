package hub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
)

// Limits on what a push may add.
const (
	maxPathBytes = 4096
	maxPathDepth = 255
)

// pathNode is one name in the tree a manifest describes.
type pathNode struct {
	children map[string]*pathNode
	file     bool
	fresh    bool // a new or changed entry is here or below
	newFile  bool // the entry here is new or changed
}

// checkManifest refuses what a new push may not add: a path no box may write, a
// path listed twice, a file that is also a folder, mode bits beyond the ordinary
// permissions, or an absurdly long path. What the parent snapshot already holds
// unchanged passes, or a share holding such an entry could never be pushed to
// again. The work is linear in the length of the paths.
func checkManifest(next, parent manifest.Manifest) error {
	old := map[string][]manifest.Entry{}
	for _, e := range parent.Entries {
		old[e.Path] = append(old[e.Path], e)
	}
	unchanged := func(e manifest.Entry) bool {
		return slices.ContainsFunc(old[e.Path], func(o manifest.Entry) bool {
			return o.Mode == e.Mode && o.Size == e.Size && slices.Equal(o.Chunks, e.Chunks)
		})
	}
	root, count := &pathNode{}, map[string]int{}
	clash := func(p string) error { return fmt.Errorf("%.200q would be both a file and a folder", p) }
	for _, e := range next.Entries {
		fresh := !unchanged(e)
		if fresh {
			if len(e.Path) > maxPathBytes || strings.Count(e.Path, "/") >= maxPathDepth {
				return fmt.Errorf("path %.200q is longer than %d bytes or deeper than %d folders", e.Path, maxPathBytes, maxPathDepth)
			}
			if err := ignore.CheckPath(e.Path); err != nil {
				return err
			}
			if e.Mode&^0o777 != 0 {
				return fmt.Errorf("unsafe mode %o on %q: only permission bits are synced", e.Mode, e.Path)
			}
		}
		if count[e.Path]++; count[e.Path] > max(1, len(old[e.Path])) {
			return fmt.Errorf("path %q is listed twice", e.Path)
		}
		n := root
		for rest, more := e.Path, true; more; {
			var name string
			name, rest, more = strings.Cut(rest, "/")
			child := n.children[name]
			if child == nil {
				child = &pathNode{}
				if n.children == nil {
					n.children = map[string]*pathNode{}
				}
				n.children[name] = child
			}
			n = child
			if more {
				if n.file && (n.newFile || fresh) {
					return clash(e.Path)
				}
				n.fresh = n.fresh || fresh
			}
		}
		if len(n.children) > 0 && (fresh || n.fresh) {
			return clash(e.Path)
		}
		n.file, n.newFile = true, n.newFile || fresh
	}
	return nil
}
