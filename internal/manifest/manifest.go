// Package manifest builds and diffs the synced state of a tree: the set of
// regular files (filtered by .devignore and the secret guard) mapped to their
// content chunks. A manifest is content-addressed; its ID identifies a snapshot.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/secret"
)

// ErrChanged reports a file that was edited while a manifest was being built.
var ErrChanged = errors.New("file changed while hashing")

// Entry is one regular file in a manifest (or a symlink stub, see links.go). Path is forward-slash, relative to root.
type Entry struct {
	Path   string
	Mode   uint32
	Size   int64
	Chunks []string
	// Stub marks a locally read entry whose content is exactly a link stub. It
	// is never serialized: the manifest shape is shared with older releases.
	Stub bool `json:"-"`
}

// FileMode is the permissions to give a file written from this entry: the
// ordinary bits only, never set-id or sticky, whatever the hub says.
func (e Entry) FileMode() os.FileMode {
	if m := os.FileMode(e.Mode & 0o777); m != 0 {
		return m
	}
	return 0o644
}

// Manifest is the sorted set of files comprising a tree's synced state.
type Manifest struct {
	Entries []Entry
}

// Build walks root, skipping .devignore matches and (separately) secret-guard
// matches, chunks each remaining regular file, and returns the manifest plus the
// sorted list of secret paths that were blocked from sync. ig and guard may be nil.
func Build(root string, ig *ignore.Matcher, guard *secret.Guard) (Manifest, []string, error) {
	m, blocked, _, err := BuildWithSources(root, ig, guard)
	return m, blocked, err
}

// Source identifies a chunk without retaining its bytes. Offsets come from the
// same read that built the manifest, so upload can verify each bounded read.
type Source struct {
	Path         string
	Offset, Size int64
	Data         []byte // in-memory content (symlink stubs); Path is then informational
}
type cachedFile struct {
	info    os.FileInfo
	chunks  []chunk.Chunk
	scanned time.Time
}
type treeCache struct {
	mu    sync.Mutex
	files map[string]cachedFile
}

var caches = struct {
	sync.Mutex
	roots map[string]*treeCache
}{roots: map[string]*treeCache{}}

// RealRoot is the folder a mount stands for: absolute, and followed when the
// mount folder itself is a symlink. A walk does not enter a symlink, so without
// this such a mount looks empty and its files look deleted. A missing folder or
// a dangling link is an error, never an empty mount.
func RealRoot(root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

// Forget releases a mount's hash metadata when its daemon worker stops.
func Forget(root string) {
	gone := []string{}
	if real, err := RealRoot(root); err == nil {
		gone = append(gone, real)
	} else { // its folder is gone, so its real name is too: drop every folder that is
		caches.Lock()
		roots := slices.Collect(maps.Keys(caches.roots))
		caches.Unlock()
		for _, r := range roots {
			if _, err := os.Stat(r); err != nil {
				gone = append(gone, r)
			}
		}
	}
	caches.Lock()
	for _, r := range gone {
		delete(caches.roots, r)
	}
	caches.Unlock()
}

// BuildWithSources reuses hashes only for stable stat identities. Caches contain
// metadata, never file bytes; the root count is capped at sixteen.
func BuildWithSources(root string, ig *ignore.Matcher, guard *secret.Guard) (Manifest, []string, map[string]Source, error) {
	root, err := RealRoot(root)
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	caches.Lock()
	cache := caches.roots[root]
	if cache == nil {
		if len(caches.roots) >= 16 {
			for k := range caches.roots {
				delete(caches.roots, k)
				break
			}
		}
		cache = &treeCache{files: map[string]cachedFile{}}
		caches.roots[root] = cache
	}
	caches.Unlock()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	started := time.Now()
	next := make(map[string]cachedFile, len(cache.files))
	sources := map[string]Source{}
	ig.Refresh()
	var entries []Entry
	var blocked []string

	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		// Mount bookkeeping is private even when filtering is disabled.
		if rel == ".devbox" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			if ig != nil && ig.Match(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		isLink := d.Type()&fs.ModeSymlink != 0
		if !d.Type().IsRegular() && !isLink {
			return nil // specials are unsupported
		}
		if strings.HasPrefix(d.Name(), ".devbox-tmp-") {
			return nil // transient atomic-write temp file; never sync
		}
		if ig != nil && ig.Match(rel, false) {
			return nil
		}
		if guard != nil && guard.Blocked(rel) {
			blocked = append(blocked, rel)
			return nil
		}
		if isLink {
			content, why := SyncedLink(root, rel, ig, guard)
			virtual := rel + LinkSuffix
			if why != "" {
				return nil // listed by SkippedLinks
			}
			if _, err := os.Lstat(p + LinkSuffix); err == nil {
				return nil // the identical stub file is the entry
			}
			e, cs, err := linkEntry(virtual, content)
			if err != nil {
				return err
			}
			for _, c := range cs {
				if _, exists := sources[c.Hash]; !exists {
					sources[c.Hash] = Source{Path: p, Size: c.Size, Data: content[c.Offset : c.Offset+c.Size]}
				}
			}
			entries = append(entries, e)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		old, hit := cache.files[rel]
		cs := old.chunks
		// Like git's racy-index check, timestamps in the scan's clock tick are
		// not trusted. ctime/inode additionally detect restored mtimes and replacement.
		if !hit || !stableIdentity(old.info, info, old.scanned) {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			cs, err = chunk.SplitReader(f)
			after, serr := f.Stat()
			f.Close()
			if err != nil {
				return fmt.Errorf("chunk %s: %w", rel, err)
			}
			if serr != nil {
				return serr
			}
			if !sameIdentity(info, after) {
				return fmt.Errorf("%w: %s", ErrChanged, rel)
			}
		}
		next[rel] = cachedFile{info: info, chunks: cs, scanned: started}
		for _, c := range cs {
			if _, exists := sources[c.Hash]; !exists {
				sources[c.Hash] = Source{Path: p, Offset: c.Offset, Size: c.Size}
			}
		}
		var hashes []string
		for _, c := range cs {
			hashes = append(hashes, c.Hash)
		}
		entries = append(entries, Entry{
			Path:   rel,
			Mode:   uint32(info.Mode().Perm()),
			Size:   info.Size(),
			Chunks: hashes,
			Stub:   isStubFile(p, rel, info.Size()),
		})
		return nil
	})
	if err == nil {
		err = ig.Err()
	}
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	sort.Strings(blocked)
	cache.files = next
	return Manifest{Entries: entries}, blocked, sources, nil
}

// BuildFile re-stats and re-hashes a single file at root/relPath, the way Build
// would if it walked to just that path. Used to re-check one path against a
// previously snapshotted Entry without re-walking (and re-hashing) the whole
// tree. ok is false if the path is no longer a regular file — moved, deleted,
// or replaced by a directory — since callers that hold a snapshot from an
// earlier Build have no lock on the tree in between; that's not an error, just
// "nothing here to compare".
// A link entry is synthesised only for a link this device syncs (SyncedLink).
func BuildFile(root, relPath string, ig *ignore.Matcher, guard *secret.Guard) (Entry, bool, error) {
	if HasLinkParent(root, relPath) {
		return Entry{}, false, nil
	}
	p := filepath.Join(root, filepath.FromSlash(relPath))
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		if q, ok := LinkPath(relPath); ok && IsLink(root, q) {
			if content, why := SyncedLink(root, q, ig, guard); why == "" {
				e, _, err := linkEntry(relPath, content)
				return e, err == nil, err
			}
		}
	}
	if err != nil || !info.Mode().IsRegular() {
		return Entry{}, false, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return Entry{}, false, nil
	}
	cs, err := chunk.SplitReader(f)
	f.Close()
	if err != nil {
		return Entry{}, false, err
	}
	var hashes []string
	for _, c := range cs {
		hashes = append(hashes, c.Hash)
	}
	return Entry{Path: relPath, Mode: uint32(info.Mode().Perm()), Size: info.Size(), Chunks: hashes, Stub: isStubFile(p, relPath, info.Size())}, true, nil
}

// Marshal returns the manifest's canonical JSON bytes. Build sorts Entries, so
// this is deterministic and serves as the content-addressed manifest blob.
func (m Manifest) Marshal() ([]byte, error) {
	return json.Marshal(m)
}

// Unmarshal parses manifest bytes produced by Marshal.
func Unmarshal(b []byte) (Manifest, error) {
	var m Manifest
	err := json.Unmarshal(b, &m)
	return m, err
}

// ID is the content address of the manifest (BLAKE3 of its canonical bytes). It
// is the blob key the manifest is stored under and the id of the snapshot it
// represents.
func (m Manifest) ID() string {
	b, _ := m.Marshal() // json.Marshal of this struct cannot fail
	return chunk.Hash(b)
}

// Changes is the difference between two manifests.
type Changes struct {
	Added    []string
	Modified []string
	Deleted  []string
}

// Empty reports whether there are no changes.
func (c Changes) Empty() bool {
	return len(c.Added)+len(c.Modified)+len(c.Deleted) == 0
}

// Diff computes what changed from old to cur (by path; modified = different
// chunk list, size, or mode).
func Diff(old, cur Manifest) Changes {
	om := index(old)
	cm := index(cur)
	var ch Changes
	for path, ce := range cm {
		oe, ok := om[path]
		if !ok {
			ch.Added = append(ch.Added, path)
		} else if !SameContent(oe, ce) {
			ch.Modified = append(ch.Modified, path)
		}
	}
	for path := range om {
		if _, ok := cm[path]; !ok {
			ch.Deleted = append(ch.Deleted, path)
		}
	}
	sort.Strings(ch.Added)
	sort.Strings(ch.Modified)
	sort.Strings(ch.Deleted)
	return ch
}

func index(m Manifest) map[string]Entry {
	idx := make(map[string]Entry, len(m.Entries))
	for _, e := range m.Entries {
		idx[e.Path] = e
	}
	return idx
}

// SameContent reports whether two entries have identical size, mode, and chunk
// list (i.e. the same file content + permissions).
// A symlink has no mode, and boxes holding its stub as a plain file report
// whatever their filesystem gives, so mode is not compared when either side is
// known to be a stub (equal chunks then make the other one too). Two entries
// read from the hub compare mode as usual: rewriting a link for that is harmless.
func SameContent(a, b Entry) bool {
	if a.Size != b.Size || (!a.Stub && !b.Stub && a.Mode != b.Mode) || len(a.Chunks) != len(b.Chunks) {
		return false
	}
	for i := range a.Chunks {
		if a.Chunks[i] != b.Chunks[i] {
			return false
		}
	}
	return true
}
