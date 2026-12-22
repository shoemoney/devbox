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

// checkManifest refuses what a new push may not add: a path no box may write, a
// path listed twice, a file that is also a folder, mode bits beyond the ordinary
// permissions, or an absurdly long path. What the parent snapshot already holds
// unchanged passes, or a share holding such an entry could never be pushed to
// again. It holds one flat sorted list, however deep the paths are.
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
	paths := make([]string, 0, len(next.Entries))
	fresh, count := map[string]bool{}, map[string]int{}
	for _, e := range next.Entries {
		isNew := !unchanged(e)
		if isNew {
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
		if count[e.Path] == 1 {
			paths = append(paths, e.Path)
		}
		fresh[e.Path] = fresh[e.Path] || isNew
	}
	// A file is a folder too if some path starts with its name and a slash.
	// In sorted order those are one run, ending before name+"0" ('/'+1).
	slices.Sort(paths)
	news := make([]int, len(paths)+1) // new entries before each position
	for i, p := range paths {
		news[i+1] = news[i]
		if fresh[p] {
			news[i+1]++
		}
	}
	for _, p := range paths {
		lo, _ := slices.BinarySearch(paths, p+"/")
		hi, _ := slices.BinarySearch(paths, p+"0")
		if hi > lo && (fresh[p] || news[hi] > news[lo]) {
			return fmt.Errorf("%.200q would be both a file and a folder", p)
		}
	}
	return nil
}
