package ignore

import (
	"fmt"
	"path/filepath"
	"strings"
)

// IsPrivate matches devbox's own folder the way case-insensitive and Windows
// filesystems do.
func IsPrivate(name string) bool {
	name = strings.TrimRight(name, ". ")
	// Its Windows 8.3 short name. Refused everywhere: a Linux hub serves
	// Windows boxes.
	if n, ok := strings.CutPrefix(strings.ToLower(name), "devbox~"); ok && n != "" && strings.Trim(n, "0123456789") == "" {
		return true
	}
	return strings.EqualFold(name, ".devbox")
}

// CheckPath refuses a manifest path that no box may write or publish: one that
// could leave the mount or reach devbox's own files. It is the one validator for
// every path a manifest holds, stubs included.
func CheckPath(p string) error {
	bad := func(why string) error { return fmt.Errorf("unsafe path %q: %s", p, why) }
	local := filepath.FromSlash(p)
	if p == "" || strings.HasPrefix(p, "/") || !filepath.IsLocal(local) {
		return bad("not a path inside the share")
	}
	parts := strings.Split(filepath.ToSlash(local), "/")
	for _, c := range parts {
		if c == "" || c == "." || c == ".." {
			return bad("not a path inside the share")
		}
		// A backslash is an ordinary character here and a separator on
		// Windows: the parts it makes must be as harmless.
		for _, w := range strings.Split(c, `\`) {
			if w == ".." {
				return bad("not a path inside the share")
			}
			if IsPrivate(w) {
				return bad("reaches into .devbox")
			}
		}
	}
	last := parts[len(parts)-1]
	// A stub names the link beside it.
	if q, ok := strings.CutSuffix(last, ".devboxlink"); ok && IsPrivate(q) {
		return bad("links over .devbox")
	}
	if strings.HasPrefix(last, ".devbox-tmp-") {
		return bad("a name devbox uses for temporary files")
	}
	return nil
}
