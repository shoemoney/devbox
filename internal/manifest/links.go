package manifest

// Symlinks travel as ordinary files. A link at "path/foo" is the manifest entry
// "path/foo.devboxlink" whose content is a two-line stub: magic, then target.
// The manifest JSON shape is deliberately unchanged: clients that predate
// symlink support see a small plain file and round-trip it byte-exact.

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/secret"
)

const (
	// LinkSuffix marks the manifest path that stands for a symlink.
	LinkSuffix = ".devboxlink"
	linkMagic  = "devbox-symlink v1\n"
	maxTarget  = 4096
	// MaxStubSize bounds a stub; anything larger is an ordinary file.
	MaxStubSize = int64(len(linkMagic) + maxTarget + 1)
	stubMode    = 0o644
)

var symlinksOff atomic.Bool

// SetSymlinks turns symlink sync on (the default) or off for this process
// ([sync] symlinks in config.toml).
func SetSymlinks(on bool) { symlinksOff.Store(!on) }

// SymlinksEnabled reports whether symlinks are synced.
func SymlinksEnabled() bool { return !symlinksOff.Load() }

// LinkPath returns the on-disk link path a stub entry stands for.
func LinkPath(rel string) (string, bool) {
	q, ok := strings.CutSuffix(rel, LinkSuffix)
	if !ok || q == "" || strings.HasSuffix(q, "/") {
		return "", false
	}
	return q, true
}

// EncodeLink returns the stub content for a slash-separated target.
func EncodeLink(target string) []byte { return []byte(linkMagic + target + "\n") }

// DecodeLink parses stub content. It does not judge whether the target is safe.
func DecodeLink(b []byte) (string, bool) {
	rest, ok := bytes.CutPrefix(b, []byte(linkMagic))
	if !ok || int64(len(b)) > MaxStubSize {
		return "", false
	}
	t, ok := bytes.CutSuffix(rest, []byte("\n"))
	if !ok || len(t) == 0 || bytes.ContainsAny(t, "\n\r\x00") {
		return "", false
	}
	return string(t), true
}

// UnsafeLink says why a link at q (slash path relative to the mount root) with
// this slash-separated target must not be synced; "" means it is safe. The check
// is lexical, and is applied on both send and receive. ".." is accepted only
// before the first name, so it is always resolved from the link's real parent
// directory (which HasLinkParent guarantees has no links in it).
func UnsafeLink(q, target string) string {
	if q == "" || q == "." || path.Clean(q) != q || !filepath.IsLocal(filepath.FromSlash(q)) || strings.Contains(q, `\`) {
		return "unsafe link path"
	}
	parts := strings.Split(q, "/")
	base := parts[len(parts)-1]
	// Any depth: nested mounts keep their hooks in their own .devbox.
	for _, c := range parts {
		if isPrivate(c) {
			return "inside .devbox"
		}
	}
	switch {
	case base == ".devignore":
		return "a .devignore must be a regular file"
	case strings.HasSuffix(base, LinkSuffix) || strings.HasPrefix(base, ".devbox-tmp-"):
		return "reserved name"
	case len(base)+len(LinkSuffix) > 255:
		return "name too long to sync"
	case target == "" || len(target) > maxTarget || strings.ContainsAny(target, "\n\r\x00"):
		return "invalid target"
	case strings.Contains(target, `\`):
		return "target contains a backslash"
	case strings.HasPrefix(target, "/"):
		return "absolute target"
	case len(target) > 1 && target[1] == ':':
		return "target names a drive"
	}
	dir := parts[:len(parts)-1]
	up := 0
	var names []string
	for _, c := range strings.Split(target, "/") {
		switch c {
		case "", ".":
		case "..":
			if len(names) > 0 {
				return `target has ".." after a name`
			}
			if up++; up > len(dir) {
				return "target points outside the mount"
			}
		default:
			names = append(names, c)
		}
	}
	resolved := append(append([]string{}, dir[:len(dir)-up]...), names...)
	// Any depth: a name that looks private could also be reached through a
	// link to the root, or be a nested mount's bookkeeping.
	for _, c := range resolved {
		if isPrivate(c) {
			return "target points into .devbox"
		}
	}
	return ""
}

// GuardedTarget reports a link whose in-mount target the secret guard blocks.
// The target must already have passed UnsafeLink.
func GuardedTarget(guard *secret.Guard, q, target string) bool {
	to := path.Join(path.Dir(q), target)
	return guard != nil && to != "." && guard.Blocked(to)
}

// isPrivate matches .devbox the way case-insensitive and Windows filesystems do.
func isPrivate(name string) bool { return strings.EqualFold(strings.TrimRight(name, ". "), ".devbox") }

// HasLinkParent reports whether any directory between root and rel is a symlink.
// devbox never reads, writes or deletes through one.
func HasLinkParent(root, rel string) bool {
	parts := strings.Split(rel, "/")
	p := root
	for _, c := range parts[:len(parts)-1] {
		p = filepath.Join(p, c)
		info, err := os.Lstat(p)
		if err != nil {
			return false
		}
		// Irregular covers Windows junctions, which the tree walk skips too.
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return true
		}
	}
	return false
}

// IsLink reports whether rel itself is a symlink on disk.
func IsLink(root, rel string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// ReadLink returns the stub for the link at q, or the reason it is not synced.
func ReadLink(root, q string) ([]byte, string) {
	target, err := os.Readlink(filepath.Join(root, filepath.FromSlash(q)))
	if err != nil {
		return nil, "unreadable link: " + err.Error()
	}
	target = filepath.ToSlash(target)
	if why := UnsafeLink(q, target); why != "" {
		return nil, why
	}
	return EncodeLink(target), ""
}

// linkEntry builds the virtual entry and source for a stub.
func linkEntry(rel string, content []byte) (Entry, []chunk.Chunk, error) {
	cs, err := chunk.SplitReader(bytes.NewReader(content))
	if err != nil {
		return Entry{}, nil, err
	}
	var hashes []string
	for _, c := range cs {
		hashes = append(hashes, c.Hash)
	}
	return Entry{Path: rel, Mode: stubMode, Size: int64(len(content)), Chunks: hashes, Stub: true}, cs, nil
}

// isStubFile reports a regular file that is exactly a stub.
func isStubFile(p, rel string, size int64) bool {
	q, ok := LinkPath(rel)
	if !ok || size > MaxStubSize {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	target, ok := DecodeLink(b)
	return ok && UnsafeLink(q, target) == ""
}

// SkippedLink is a symlink on disk that is not being synced.
type SkippedLink struct {
	Path   string `json:"path"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// SyncedPath is a link on disk that is being synced.
type SyncedPath struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

// StubFile is a regular file whose whole content is a link stub.
type StubFile struct {
	Path   string `json:"path"`
	Target string `json:"target"`
	// BecomesLink is set when the next sync will replace the file by a link.
	BecomesLink bool   `json:"becomes_link"`
	Reason      string `json:"reason,omitempty"` // why it stays a file
}

// LinkList is everything link-related under a mount.
type LinkList struct {
	Synced  []SyncedPath  `json:"synced"`
	Skipped []SkippedLink `json:"skipped"`
	Stubs   []StubFile    `json:"stub_files"`
}

// SkippedLinks lists the links under root that Build leaves out, without hashing
// anything. Links that .devignore hides are intentional and not listed.
func SkippedLinks(root string, ig *ignore.Matcher, guard *secret.Guard) ([]SkippedLink, error) {
	l, err := ListLinks(root, ig, guard)
	return l.Skipped, err
}

// ListLinks walks a mount for links and stub files. Only files named like a
// stub are read.
func ListLinks(root string, ig *ignore.Matcher, guard *secret.Guard) (LinkList, error) {
	out := LinkList{Synced: []SyncedPath{}, Skipped: []SkippedLink{}, Stubs: []StubFile{}}
	root, err := filepath.Abs(root)
	if err != nil {
		return out, err
	}
	ig.Refresh()
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == ".devbox" || (ig != nil && ig.Match(rel, true)) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".devbox-tmp-") || rel == ".devbox" {
			return nil
		}
		if d.Type().IsRegular() {
			if stub, ok := describeStub(root, rel, ig, guard); ok {
				out.Stubs = append(out.Stubs, stub)
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil // never open a FIFO or device
		}
		if ig != nil && (ig.Match(rel, false) || ig.Match(rel+LinkSuffix, false)) {
			return nil
		}
		target, _ := os.Readlink(p)
		if _, why := SyncedLink(root, rel, ig, guard); why != "" {
			out.Skipped = append(out.Skipped, SkippedLink{Path: rel, Target: filepath.ToSlash(target), Reason: why})
		} else {
			out.Synced = append(out.Synced, SyncedPath{Path: rel, Target: filepath.ToSlash(target)})
		}
		return nil
	})
	if err == nil {
		err = ig.Err()
	}
	return out, err
}

func describeStub(root, rel string, ig *ignore.Matcher, guard *secret.Guard) (StubFile, bool) {
	q, ok := LinkPath(rel)
	if !ok || (ig != nil && (ig.Match(rel, false) || ig.Match(q, false))) || (guard != nil && guard.Blocked(rel)) {
		return StubFile{}, false
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxStubSize {
		return StubFile{}, false
	}
	content, err := os.ReadFile(p)
	if err != nil {
		return StubFile{}, false
	}
	target, ok := DecodeLink(content)
	if !ok {
		return StubFile{}, false
	}
	s := StubFile{Path: rel, Target: target}
	switch at, err := os.Lstat(filepath.Join(root, filepath.FromSlash(q))); {
	case !SymlinksEnabled():
		s.Reason = "symlink sync is off"
	case UnsafeLink(q, target) != "":
		s.Reason = UnsafeLink(q, target)
	case guard != nil && (guard.Blocked(q) || GuardedTarget(guard, q, target)):
		s.Reason = "blocked by the secret guard"
	case os.IsNotExist(err):
		s.BecomesLink = true
	case err == nil && at.Mode()&os.ModeSymlink != 0:
		if have, why := ReadLink(root, q); why == "" && bytes.Equal(have, content) {
			return StubFile{}, false // the link itself is listed
		}
		s.Reason = "another link is at " + q
	default:
		s.Reason = q + " is taken"
	}
	return s, true
}

// SyncedLink is the one rule for "the link at q is synced". Build sends by it,
// and nothing replaces or removes a link on disk unless it holds: the stub it
// returns then captures the link completely. Otherwise it says why not.
func SyncedLink(root, q string, ig *ignore.Matcher, guard *secret.Guard) ([]byte, string) {
	switch {
	case !SymlinksEnabled():
		return nil, "symlink sync is off ([sync] symlinks = false)"
	case HasLinkParent(root, q):
		return nil, "behind a symlinked directory"
	case guard != nil && (guard.Blocked(q) || guard.Blocked(q+LinkSuffix)):
		return nil, "blocked by the secret guard"
	case ig != nil && (ig.Match(q, false) || ig.Match(q+LinkSuffix, false)):
		return nil, "hidden by .devignore"
	}
	content, why := ReadLink(root, q)
	if why != "" {
		return nil, why
	}
	if target, _ := DecodeLink(content); GuardedTarget(guard, q, target) {
		return nil, "the secret guard blocks its target"
	}
	// A leftover stub file holding exactly this link is the same entry.
	stub := filepath.Join(root, filepath.FromSlash(q+LinkSuffix))
	if info, err := os.Lstat(stub); !os.IsNotExist(err) {
		var have []byte
		if err == nil && info.Mode().IsRegular() && info.Size() <= MaxStubSize {
			have, err = os.ReadFile(stub)
		}
		if err != nil || !bytes.Equal(have, content) {
			return nil, "a file named " + path.Base(q) + LinkSuffix + " is in the way"
		}
	}
	return content, ""
}
