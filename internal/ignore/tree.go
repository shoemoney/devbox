package ignore

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// A tree loads only the ancestor directories of queried paths. It never opens
// rules below an excluded directory. Each directory is probed once per scan;
// unchanged files reuse compiled rules across scans and matcher instances.
type tree struct {
	mu     sync.Mutex
	root   string
	cache  *fileCache
	extra  *Matcher
	scopes map[string]*Matcher
	err    error
}

type cachedFile struct {
	info    os.FileInfo
	matcher *Matcher
}

type fileCache struct {
	sync.Mutex
	entries map[string]cachedFile
}

// Keep caches for the most recently used mounts. An active matcher retains its
// cache even when its registry entry is evicted. There is no per-tree file cap:
// a large active tree must not thrash and recompile unchanged rules every scan.
var mounts = struct {
	sync.Mutex
	caches map[string]*fileCache
	order  []string
}{caches: make(map[string]*fileCache)}

func cacheFor(root string) *fileCache {
	mounts.Lock()
	defer mounts.Unlock()
	c := mounts.caches[root]
	if c != nil {
		for i, p := range mounts.order {
			if p == root {
				mounts.order = append(mounts.order[:i], mounts.order[i+1:]...)
				break
			}
		}
	} else {
		c = &fileCache{entries: make(map[string]cachedFile)}
		if len(mounts.order) == 64 {
			delete(mounts.caches, mounts.order[0])
			mounts.order = mounts.order[1:]
		}
		mounts.caches[root] = c
	}
	mounts.order = append(mounts.order, root)
	return c
}

// Load creates a per-directory matcher. Device-local patterns have final
// precedence over every shared file, and are always relative to the mount root.
func Load(root string, extra []string) (*Matcher, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	x, err := Compile(extra)
	if err != nil {
		return nil, err
	}
	t := &tree{root: abs, cache: cacheFor(abs), extra: x, scopes: make(map[string]*Matcher)}
	t.load("")
	return &Matcher{tree: t}, t.err
}

func (t *tree) load(dir string) *Matcher {
	if m, ok := t.scopes[dir]; ok {
		return m
	}
	m := &Matcher{}
	defer func() { t.scopes[dir] = m }()
	// Rules are never read through a symlinked directory: its target is not part
	// of this tree, and a looping or unreadable one must not stall the mount.
	for d := dir; d != "" && d != "."; d = path.Dir(d) {
		if info, err := os.Lstat(filepath.Join(t.root, filepath.FromSlash(d))); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return m
		}
	}
	name := filepath.Join(t.root, filepath.FromSlash(dir), ".devignore")
	info, err := os.Lstat(name)
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		t.cache.Lock()
		delete(t.cache.entries, name)
		t.cache.Unlock()
		return m
	}
	if err != nil {
		t.err = err
		return m
	}
	// Like git, do not follow symbolic links to ignore files.
	if !info.Mode().IsRegular() {
		return m
	}
	t.cache.Lock()
	defer t.cache.Unlock()
	if c, ok := t.cache.entries[name]; ok && os.SameFile(info, c.info) && info.ModTime() == c.info.ModTime() && info.Size() == c.info.Size() && info.Mode() == c.info.Mode() {
		m = c.matcher
		return m
	}
	b, err := os.ReadFile(name)
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		delete(t.cache.entries, name)
		return m
	}
	if err != nil {
		t.err = err
		return m
	}
	m, err = Compile(strings.Split(string(b), "\n"))
	if err != nil {
		t.err = err
		m = &Matcher{}
		return m
	}
	t.cache.entries[name] = cachedFile{info, m}
	return m
}

func (t *tree) match(p string, isDir bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Paths no box may publish are ignored too, so a hub entry there is carried
	// on, never read as deleted.
	if p != "." && CheckPath(p) != nil {
		return true
	}
	// Evaluate ancestors first: no negation or nested ignore file can reopen one.
	dir := ""
	for start := 0; ; {
		end := strings.IndexByte(p[start:], '/')
		last := end < 0
		candidate := p
		if !last {
			candidate = p[:start+end]
		}
		ignored := false
		t.load(dir)
		for scope := ""; ; {
			if m := t.scopes[scope]; m != nil {
				rel := candidate
				if scope != "" {
					rel = strings.TrimPrefix(candidate, scope+"/")
				}
				ignored = m.apply(rel, !last || isDir, ignored)
			}
			if scope == dir {
				break
			}
			offset := len(scope)
			if offset > 0 {
				offset++
			}
			next := strings.IndexByte(dir[offset:], '/')
			if next < 0 {
				scope = dir
			} else {
				scope = dir[:offset+next]
			}
		}
		ignored = t.extra.apply(candidate, !last || isDir, ignored)
		if ignored {
			return true
		}
		if last {
			return false
		}
		dir = candidate
		start += end + 1
	}
}

// Refresh starts a new filesystem scan. Compiled file contents remain cached.
// A matcher is a scan snapshot; Match itself performs no repeated filesystem IO.
func (m *Matcher) Refresh() {
	if m == nil || m.tree == nil {
		return
	}
	t := m.tree
	t.mu.Lock()
	defer t.mu.Unlock()
	t.scopes = make(map[string]*Matcher)
	t.err = nil
}

// Err reports a nested rules file that could not be read. Callers must abort
// before publishing a manifest rather than silently syncing excluded data.
func (m *Matcher) Err() error {
	if m == nil || m.tree == nil {
		return nil
	}
	m.tree.mu.Lock()
	defer m.tree.mu.Unlock()
	return m.tree.err
}

// IsFile reports whether p is an ignore file, including a nested one.
func IsFile(p string) bool { return path.Base(p) == ".devignore" }

func (m *Matcher) apply(p string, isDir, ignored bool) bool {
	for _, r := range m.rules {
		if (!r.dirOnly || isDir) && r.re.MatchString(byteString(p)) {
			ignored = !r.negate
		}
	}
	return ignored
}
