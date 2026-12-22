package hub

import (
	"fmt"
	"path"
	"slices"

	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
)

// checkManifest refuses what a new push may not add: a path no box may write, a
// path listed twice, a file that is also a folder, or mode bits beyond the
// ordinary permissions. What the parent snapshot already holds unchanged passes,
// or a share holding such an entry could never be pushed to again.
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
	// files holds, per path, whether its entry is new or changed.
	files, count := map[string]bool{}, map[string]int{}
	for _, e := range next.Entries {
		fresh := !unchanged(e)
		if fresh {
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
		files[e.Path] = fresh
	}
	for _, e := range next.Entries {
		for d := path.Dir(e.Path); d != "." && d != "/"; d = path.Dir(d) {
			if fresh, ok := files[d]; ok && (fresh || files[e.Path]) {
				return fmt.Errorf("%q would be both a file and a folder (%q)", d, e.Path)
			}
		}
	}
	return nil
}
