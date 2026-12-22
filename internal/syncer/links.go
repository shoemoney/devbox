package syncer

// Materialising symlink stubs (see manifest/links.go). Two rules hold
// everywhere: nothing is read, written or deleted through a symlinked directory,
// and a link devbox cannot represent is never overwritten or removed.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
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
	errGuarded   = errors.New("the secret guard protects a file there")
)

// symlink is swapped by tests to stand in for systems without link privilege.
var symlink = os.Symlink

// linkRules are this device's receive-side filters.
type linkRules struct {
	ig    *ignore.Matcher
	guard *secret.Guard
	// emptied holds the directories this operation deleted files from. Only
	// those may be pruned to make room for a link.
	emptied map[string]bool
	// staged holds content already fetched and verified, by entry path.
	staged map[string]string
}

func newLinkRules(ig *ignore.Matcher, guard *secret.Guard) linkRules {
	return linkRules{ig: ig, guard: guard, emptied: map[string]bool{}}
}

// Ignored extends .devignore to stubs: a rule hiding "foo" hides the link "foo".
func Ignored(ig *ignore.Matcher, p string) bool {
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
	if !manifest.IsLink(root, q) {
		return false
	}
	_, why := manifest.SyncedLink(root, q, r.ig, r.guard)
	return why == ""
}

// holdsUnsynced reports a stub file with a link beside it that the file keeps
// from syncing. Moving or replacing the file would expose the link.
func (r linkRules) holdsUnsynced(root, p string) bool {
	q, ok := manifest.LinkPath(p)
	if !ok || !manifest.IsLink(root, q) || r.ownLink(root, q) {
		return false
	}
	info, err := os.Lstat(diskPath(root, p))
	return err == nil && info.Mode().IsRegular()
}

// guardedOnDisk reports a path the secret guard blocks that exists here.
func (r linkRules) guardedOnDisk(root, p string) bool {
	if r.guard == nil || !r.guard.Blocked(p) {
		return false
	}
	_, err := os.Lstat(diskPath(root, p))
	return err == nil
}

// movable reports whether the thing at src may be renamed to a conflict name:
// nothing guarded in it, and any link in question one devbox syncs.
func (r linkRules) movable(root, src string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if r.guard != nil && r.guard.Blocked(rel) {
			return errGuarded
		}
		if d.Type()&fs.ModeSymlink != 0 && !r.ownLink(root, rel) {
			return errLinkClash
		}
		return nil
	})
}

// wanted returns the target if this stub content should become a link at q.
func (r linkRules) wanted(q string, content []byte) (string, bool) {
	target, ok := manifest.DecodeLink(content)
	if !ok || !manifest.SymlinksEnabled() || manifest.UnsafeLink(q, target) != "" {
		return "", false
	}
	if (r.guard != nil && (r.guard.Blocked(q) || r.guard.Blocked(q+manifest.LinkSuffix))) || manifest.GuardedTarget(r.guard, q, target) || (r.ig != nil && r.ig.Match(q, false)) {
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
		if !r.pruneEmptied(root, q) {
			return false
		}
	case r.ownLink(root, q):
		tmp := filepath.Join(filepath.Dir(dst), fmt.Sprintf(".devbox-tmp-link-%x", rand.Uint64()))
		if symlink(target, tmp) != nil {
			return false
		}
		// Narrow the window: something may have been saved here meanwhile.
		err := errLinkClash
		if r.ownLink(root, q) {
			err = os.Rename(tmp, dst)
		}
		if err != nil {
			os.Remove(tmp)
			return false
		}
		return true
	default:
		return false
	}
	return symlink(target, dst) == nil // fails rather than replaces
}

// pruneEmptied removes the directory tree at q if it holds no files and every
// directory in it was emptied by this operation: a directory being replaced by a
// link. Any other empty directory is local state and stays.
func (r linkRules) pruneEmptied(root, q string) bool {
	var dirs []string
	err := filepath.WalkDir(diskPath(root, q), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || !d.IsDir() || !r.emptied[filepath.ToSlash(rel)] {
			return errLinkClash
		}
		dirs = append(dirs, p)
		return nil
	})
	if err != nil {
		return false
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if os.Remove(dirs[i]) != nil {
			return false
		}
	}
	return true
}

// emptyTree reports a directory holding nothing but directories.
func emptyTree(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	return filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return errLinkClash
		}
		return nil
	}) == nil
}

// writeLink materialises a stub entry. done is false when the entry should be
// written as an ordinary file instead.
func writeLink(c *transport.Client, root string, e manifest.Entry, r linkRules) (done, fsErr bool, err error) {
	q, ok := manifest.LinkPath(e.Path)
	if !ok || !manifest.SymlinksEnabled() || e.Size > manifest.MaxStubSize {
		return false, false, nil
	}
	var content []byte
	chunks := e.Chunks
	if file, ok := r.staged[e.Path]; ok {
		if content, err = os.ReadFile(file); err != nil {
			return true, true, err
		}
		chunks = nil
	}
	for _, h := range chunks {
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
	// A guarded stub path means this box takes no part in the link: nothing is
	// written or removed, and the entry is carried on the hub.
	if r.guard != nil && r.guard.Blocked(e.Path) {
		return true, true, errGuarded
	}
	// A leftover that is not a stub is not ours to remove.
	if info, serr := os.Lstat(diskPath(root, e.Path)); serr == nil && !stubFile(diskPath(root, e.Path), info) {
		return false, false, nil
	}
	// A local link this box does not sync stays, and the entry stays pending
	// (unless a stub file is already here to be updated beside it).
	if _, serr := os.Lstat(diskPath(root, e.Path)); os.IsNotExist(serr) && manifest.IsLink(root, q) && !r.ownLink(root, q) {
		return true, true, errLinkClash
	}
	target, ok := r.wanted(q, content)
	if !ok {
		return false, false, nil
	}
	if !r.placeLink(root, q, target) {
		// An empty local directory is neither removed nor shadowed: the entry
		// stays pending until the user clears it.
		if emptyTree(diskPath(root, q)) {
			return true, true, errLinkClash
		}
		return false, false, nil
	}
	// The link now represents the entry; a leftover plain stub would shadow it.
	// On a mount prepared for downgrade the pair is written and kept instead.
	p := diskPath(root, e.Path)
	if KeepsStubs(root) {
		if err := writeKeptStub(root, e.Path, content); err != nil {
			return true, true, err
		}
		return true, false, nil
	}
	if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
		if err := os.Remove(p); err != nil {
			return true, true, err
		}
	}
	return true, false, nil
}

// stubFile reports a regular file whose whole content is a stub.
func stubFile(p string, info os.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Size() > manifest.MaxStubSize {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	_, ok := manifest.DecodeLink(b)
	return ok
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
	// ownLink has already refused any stub path that is not absent or an
	// identical regular file, without following it.
	stub := diskPath(root, rel+manifest.LinkSuffix)
	if _, err := os.Lstat(stub); !os.IsNotExist(err) {
		return err
	}
	return atomicWrite(stub, content, 0o644)
}

// convertStubs turns plain stub files into links once nothing is in the way: a
// box upgrading from a release without symlink support, or a path that has been
// freed. The manifest entry is identical before and after. It returns the
// entries whose stub still waits for its path, to be retried on the next pull.
func (r linkRules) convertStubs(root string, entries []manifest.Entry) (waiting []manifest.Entry) {
	if !manifest.SymlinksEnabled() {
		return nil
	}
	for _, e := range entries {
		q, ok := manifest.LinkPath(e.Path)
		if !ok || !filepath.IsLocal(filepath.FromSlash(e.Path)) || e.Size > manifest.MaxStubSize || manifest.HasLinkParent(root, e.Path) || Ignored(r.ig, e.Path) {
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
			if !KeepsStubs(root) && os.Remove(p) != nil {
				waiting = append(waiting, e)
			}
		} else if _, err := os.Lstat(diskPath(root, q)); os.IsNotExist(err) || (err == nil && !manifest.IsLink(root, q)) {
			if r.placeLink(root, q, target) {
				if !KeepsStubs(root) && os.Remove(p) != nil {
					waiting = append(waiting, e)
				}
				continue
			}
			waiting = append(waiting, e)
		} else {
			waiting = append(waiting, e) // another link is there
		}
	}
	return waiting
}

// converted maps a mount checked since startup to the stub entries still
// waiting for their path ([]manifest.Entry).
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
	// A link sits where the hub has a file, and is not being synced itself. A
	// stub entry in the manifest is not enough: it may be a plain file from the
	// hub lying beside a link this box does not sync.
	if manifest.IsLink(root, p) {
		_, why := manifest.SyncedLink(root, p, nil, nil)
		return why != "" || !local[p+manifest.LinkSuffix], false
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
func writeConflictLink(root, cp, suffix string, data []byte, guard *secret.Guard) bool {
	target, ok := manifest.DecodeLink(data)
	if suffix == "" || !ok || !manifest.SymlinksEnabled() || manifest.UnsafeLink(cp, target) != "" {
		return false
	}
	if guard != nil && (guard.Blocked(cp) || guard.Blocked(cp+suffix) || manifest.GuardedTarget(guard, cp, target)) {
		return false
	}
	return symlink(filepath.FromSlash(target), diskPath(root, cp)) == nil
}

// flatName keeps a conflict copy at the mount root when its directory has since
// become a link (devbox does not write through one) or a file.
func flatName(root, rel string) string {
	blocked := manifest.HasLinkParent(root, rel)
	for d := path.Dir(rel); !blocked && d != "." && d != "/"; d = path.Dir(d) {
		info, err := os.Lstat(diskPath(root, d))
		blocked = err == nil && !info.IsDir()
	}
	if !blocked {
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
			if only == "" && (r.ownLink(root, at) || (kept && i < len(parts))) {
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
