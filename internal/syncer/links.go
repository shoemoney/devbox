package syncer

// Materialising symlink stubs (see manifest/links.go). Two rules hold
// everywhere: nothing is read, written or deleted through a symlinked directory,
// and a link devbox cannot represent is never overwritten or removed.

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
)

var (
	errLinkClash = errors.New("a symlink is in the way")
	errRefused   = errors.New("nothing was changed")
)

// symlink is swapped by tests to stand in for systems without link privilege.
var symlink = os.Symlink

// linkRules are this device's receive-side filters.
type linkRules struct {
	ig    *ignore.Matcher
	guard *secret.Guard
}

// ignored extends .devignore to stubs: a rule hiding "foo" hides the link "foo".
func ignored(ig *ignore.Matcher, p string) bool {
	if ig == nil {
		return false
	}
	q, ok := manifest.LinkPath(p)
	return ig.Match(p, false) || (ok && ig.Match(q, false))
}

func diskPath(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }

// ownLink reports whether the link at q is one devbox may replace or remove,
// because its content is fully captured by a stub entry.
func (r linkRules) ownLink(root, q string) bool {
	if !manifest.SymlinksEnabled() || !manifest.IsLink(root, q) || (r.guard != nil && r.guard.Blocked(q)) {
		return false
	}
	if r.ig != nil && r.ig.Match(q, false) {
		return false
	}
	_, why := manifest.ReadLink(root, q)
	return why == ""
}

// wanted returns the target if this stub content should become a link at q.
func (r linkRules) wanted(q string, content []byte) (string, bool) {
	target, ok := manifest.DecodeLink(content)
	if !ok || !manifest.SymlinksEnabled() || manifest.UnsafeLink(q, target) != "" {
		return "", false
	}
	if (r.guard != nil && r.guard.Blocked(q)) || (r.ig != nil && r.ig.Match(q, false)) {
		return "", false
	}
	return target, true
}

// placeLink creates or retargets the link at q. It reports false, changing
// nothing that holds data, when q is occupied or links cannot be created; the
// caller then keeps the stub as a plain file.
func (r linkRules) placeLink(root, q, target string) bool {
	if manifest.HasLinkParent(root, q) {
		return false
	}
	dst := diskPath(root, q)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false
	}
	target = filepath.FromSlash(target)
	info, err := os.Lstat(dst)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return false
	case info.IsDir():
		// An empty directory left behind by deletions holds nothing to lose.
		if !removeEmptyDirs(dst) {
			return false
		}
	case r.ownLink(root, q):
		tmp := filepath.Join(filepath.Dir(dst), fmt.Sprintf(".devbox-tmp-link-%x", rand.Uint64()))
		if symlink(target, tmp) != nil {
			return false
		}
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return false
		}
		return true
	default:
		return false
	}
	return symlink(target, dst) == nil // fails rather than replaces
}

func removeEmptyDirs(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || !removeEmptyDirs(filepath.Join(dir, e.Name())) {
			return false
		}
	}
	return os.Remove(dir) == nil
}

// writeLink materialises a stub entry. done is false when the entry should be
// written as an ordinary file instead.
func writeLink(c *transport.Client, root string, e manifest.Entry, r linkRules) (done, fsErr bool, err error) {
	q, ok := manifest.LinkPath(e.Path)
	if !ok || !manifest.SymlinksEnabled() || e.Size > manifest.MaxStubSize {
		return false, false, nil
	}
	var content []byte
	for _, h := range e.Chunks {
		b, err := c.GetChunk(h)
		if err == nil && (chunk.Hash(b) != h || int64(len(content)+len(b)) > e.Size) {
			err = fmt.Errorf("invalid chunk %s", h)
		}
		if err != nil {
			return true, false, err
		}
		content = append(content, b...)
	}
	if int64(len(content)) != e.Size {
		return true, false, fmt.Errorf("file size differs from manifest: %s", e.Path)
	}
	target, ok := r.wanted(q, content)
	if !ok || !r.placeLink(root, q, target) {
		return false, false, nil
	}
	// The link now represents the entry; a leftover plain stub would shadow it.
	p := diskPath(root, e.Path)
	if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
		if err := os.Remove(p); err != nil {
			return true, true, err
		}
	}
	return true, false, nil
}

// makeWay runs before a regular file is renamed onto rel. A link there would be
// lost, so a link devbox owns is first kept as its stub file (the same entry
// other boxes hold); any other link is a clash and stays.
func (r linkRules) makeWay(root, rel string) error {
	if !manifest.IsLink(root, rel) {
		return nil
	}
	if !r.ownLink(root, rel) {
		return errLinkClash
	}
	content, why := manifest.ReadLink(root, rel)
	if why != "" {
		return errLinkClash
	}
	stub := diskPath(root, rel+manifest.LinkSuffix)
	if old, err := os.ReadFile(stub); err == nil && bytes.Equal(old, content) {
		return nil
	}
	if _, err := os.Lstat(stub); !os.IsNotExist(err) {
		return errLinkClash
	}
	return atomicWrite(stub, content, 0o644)
}

// convertStubs turns plain stub files into links once nothing is in the way: a
// box upgrading from a release without symlink support, or a path that has been
// freed. The manifest entry is identical before and after.
func (r linkRules) convertStubs(root string, entries []manifest.Entry) {
	if !manifest.SymlinksEnabled() {
		return
	}
	for _, e := range entries {
		q, ok := manifest.LinkPath(e.Path)
		if !ok || e.Size > manifest.MaxStubSize || manifest.HasLinkParent(root, e.Path) || ignored(r.ig, e.Path) {
			continue
		}
		p := diskPath(root, e.Path)
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > manifest.MaxStubSize {
			continue
		}
		content, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		target, ok := r.wanted(q, content)
		if !ok {
			continue
		}
		if have, why := manifest.ReadLink(root, q); why == "" && bytes.Equal(have, content) {
			_ = os.Remove(p)
		} else if _, err := os.Lstat(diskPath(root, q)); os.IsNotExist(err) || (err == nil && !manifest.IsLink(root, q)) {
			if r.placeLink(root, q, target) {
				_ = os.Remove(p)
			}
		}
	}
}

// converted records mounts whose stubs have been checked since startup.
var converted sync.Map

// heldByLink reports whether the hub path p (mount-relative) is hidden from this
// box by a symlink, so its absence from the local manifest is not a deletion.
// behind is true when a parent directory is a link.
func heldByLink(root, p string, local map[string]bool) (held, behind bool) {
	if manifest.HasLinkParent(root, p) {
		return true, true
	}
	if local[p] {
		return false, false
	}
	// A link sits where the hub has a file, and is not being synced itself.
	if manifest.IsLink(root, p) && !local[p+manifest.LinkSuffix] {
		return true, false
	}
	q, ok := manifest.LinkPath(p)
	return ok && manifest.IsLink(root, q), false
}

// HiddenByLink is heldByLink for the delete guard in the daemon.
func HiddenByLink(root, p string, local map[string]bool) bool {
	held, _ := heldByLink(root, p, local)
	return held
}

// linkStub returns the stub bytes of the link behind virtual path rel.
func linkStub(root, rel string) ([]byte, bool) {
	q, ok := manifest.LinkPath(rel)
	if !ok || !manifest.SymlinksEnabled() || !manifest.IsLink(root, q) || manifest.HasLinkParent(root, rel) {
		return nil, false
	}
	content, why := manifest.ReadLink(root, q)
	return content, why == ""
}

// conflictBase splits a virtual path into the name a conflict copy is derived
// from and the suffix a plain stub file keeps.
func conflictBase(rel string) (name, suffix string) {
	if q, ok := manifest.LinkPath(rel); ok {
		return q, manifest.LinkSuffix
	}
	return rel, ""
}

// writeConflictLink restores a captured stub as a conflict link. It reports
// false if the copy should be written as a plain file.
func writeConflictLink(root, cp, suffix string, data []byte) bool {
	target, ok := manifest.DecodeLink(data)
	if suffix == "" || !ok || !manifest.SymlinksEnabled() || manifest.UnsafeLink(cp, target) != "" {
		return false
	}
	return symlink(filepath.FromSlash(target), diskPath(root, cp)) == nil
}

// flatName keeps a conflict copy at the mount root when its directory has since
// become a link, which devbox does not write through.
func flatName(root, rel string) string {
	if !manifest.HasLinkParent(root, rel) {
		return rel
	}
	return strings.ReplaceAll(path.Clean(rel), "/", "_")
}

// preflight fails a restore or deploy before it changes anything if a link that
// devbox will not touch is where the snapshot needs a file or directory.
func (r linkRules) preflight(root string, target map[string]manifest.Entry, only string) error {
	for p := range target {
		if only != "" && p != only {
			continue
		}
		inWay := ""
		parts := strings.Split(p, "/")
		for i := 1; i <= len(parts); i++ {
			at := strings.Join(parts[:i], "/")
			if !manifest.IsLink(root, at) {
				continue
			}
			_, kept := target[at+manifest.LinkSuffix]
			if only == "" && (r.ownLink(root, at) || kept) {
				break // removed first, or deliberately kept beside the files
			}
			if i == len(parts) && r.ownLink(root, at) {
				break // kept as a stub file before it is replaced
			}
			inWay = at
			break
		}
		if inWay != "" {
			return fmt.Errorf("symlink %q is in the way of %q, %w. Recommended: move the link aside and retry. Or add it to .devignore and restore a different file", inWay, p, errRefused)
		}
	}
	return nil
}
