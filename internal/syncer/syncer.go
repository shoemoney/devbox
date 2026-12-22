// Package syncer drives the device-side push: build a content-addressed manifest
// of a tree (filtered by .devignore and the secret guard), upload only the blobs
// the hub is missing, and commit a snapshot.
package syncer

import (
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"sync"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

// Result summarizes a push.
type Result struct {
	Snapshot string
	Head     string
	Blocked  []string // secret files refused upload
	Uploaded int      // blobs actually uploaded (the hub lacked)
	Files    int      // files in the manifest
	Conflict bool     // hub rejected the push: device is behind head (pull + reconcile)
	Vetoed   bool     // a pre-push hook aborted the push
	Kept     []string // restore only: changed on the hub, local copy left alone (ignored or secret here)
	Skipped  []string // restore only: entries left unwritten beside a symlink
}

// Push builds a manifest of root (filtered by ig + guard), uploads any blobs the
// hub is missing (chunks + the manifest blob), then commits a snapshot on share.
// For a sub-path mount (subpath != "") root maps to share/subpath/: the local
// subtree is spliced into the share head (entries outside subpath are preserved)
// so a partial mount can push without dropping the rest of the share.
// parent is the device's last-known head ("" if none).
func Push(c *transport.Client, root, share, subpath string, ig *ignore.Matcher, guard *secret.Guard, parent string, hk *hooks.Runner) (Result, error) {
	// One real folder for the whole call: a mount symlink pointed elsewhere
	// halfway must not have one folder read and another one changed.
	root, err := manifest.RealRoot(root)
	if err != nil {
		return Result{}, err
	}
	// Read the tree while no other process is rewriting it.
	unlock, err := lockMount(root)
	if err != nil {
		return Result{}, err
	}
	if _, ok, err := pinned(root, share, subpath); ok || err != nil {
		unlock()
		return Result{Vetoed: ok}, err
	}
	localM, blocked, sources, err := manifest.BuildWithSources(root, ig, guard)
	unlock()
	if err != nil {
		return Result{}, err
	}

	paths := make([]string, len(localM.Entries))
	for i, e := range localM.Entries {
		paths[i] = e.Path
	}
	if err := hk.Run(hooks.PrePush, paths, parent); err != nil {
		return Result{Vetoed: true}, nil // pre-push hook vetoed; skip this push
	}

	// Splice the local subtree into the full share manifest, carrying forward any
	// parent-head entry this device can't see because of its own ignore rules (a
	// device-local exclude must never delete a path from the shared head).
	if unlock, err = lockMount(root); err != nil {
		return Result{}, err
	}
	if _, ok, err := pinned(root, share, subpath); ok || err != nil {
		unlock()
		return Result{Vetoed: ok}, err // deployed while we were reading
	}
	w, err := loadWithheld(root, share, subpath)
	if err != nil {
		unlock()
		return Result{}, err
	}
	fullM, err := splice(c, root, localM, subpath, parent, ig, blocked, w)
	if err == nil {
		err = w.save(root, share, subpath)
	}
	if err == nil && KeepsStubs(root) {
		// A mount prepared for downgrade needs a stub beside every link, whether
		// or not anything changed.
		repairStubs(c, root, filterStrip(fullM, subpath).Entries, newLinkRules(ig, guard))
	}
	unlock()
	if err != nil {
		return Result{}, err
	}
	manBytes, err := fullM.Marshal()
	if err != nil {
		return Result{}, err
	}
	manHash := fullM.ID()

	// An unchanged snapshot needs no chunk inventory or refcount transaction.
	// Recheck the head so Sync still retries an advance that raced with Pull.
	if manHash == parent {
		head, err := c.Head(share)
		if err != nil {
			return Result{}, err
		}
		if head != parent {
			return Result{Head: head, Conflict: true, Files: len(localM.Entries), Blocked: blocked}, nil
		}
		_ = hk.Run(hooks.PostPush, paths, parent)
		return Result{Snapshot: parent, Head: parent, Files: len(localM.Entries), Blocked: blocked}, nil
	}

	// Upload only what the hub lacks.
	all := make([]string, 0, len(sources)+1)
	for h := range sources {
		all = append(all, h)
	}
	all = append(all, manHash)
	missing, err := c.Have(all)
	if err != nil {
		return Result{}, err
	}
	if err := uploadBlobs(c, missing, func(h string) ([]byte, error) {
		if h == manHash {
			return manBytes, nil
		}
		return readSource(sources[h], h)
	}); err != nil {
		return Result{}, err
	}

	refs := make(map[string]int64, len(sources))
	for h, src := range sources {
		refs[h] = src.Size
	}

	// Declare every distinct chunk the full manifest references so the hub's
	// refcounts stay correct. Local chunks carry their size; chunks already on
	// the hub (outside the subpath) carry 0 — the hub keeps the size it recorded
	// on first upload and just bumps the refcount.
	seen := map[string]bool{}
	var chunks []proto.ChunkRef
	for _, e := range fullM.Entries {
		for _, h := range e.Chunks {
			if seen[h] {
				continue
			}
			seen[h] = true
			chunks = append(chunks, proto.ChunkRef{Hash: h, Size: refs[h]})
		}
	}

	resp, err := c.Push(proto.PushRequest{
		Share:        share,
		Parent:       parent,
		ManifestHash: manHash,
		Chunks:       chunks,
	})
	if err != nil {
		return Result{}, err
	}
	if !resp.Conflict {
		// Seed only accepted, secret-filtered chunks, one bounded read at a time.
		// Existing hub chunks need no reads on an unchanged rescan; the hub
		// remains the fallback for chunks not already cached by LAN peers.
		for _, h := range missing {
			if h == manHash {
				continue
			}
			if b, err := readSource(sources[h], h); err == nil {
				c.SeedChunk(share, resp.Snapshot, h, b)
			}
		}

		_ = hk.Run(hooks.PostPush, paths, resp.Snapshot) // best-effort; never aborts
	}
	return Result{
		Snapshot: resp.Snapshot,
		Head:     resp.Head,
		Blocked:  blocked,
		Uploaded: len(missing),
		Files:    len(localM.Entries),
		Conflict: resp.Conflict,
	}, nil
}

// splice builds the full share manifest from a mount's local manifest: it
// re-prefixes local entries with subpath, keeps the parent snapshot's entries
// outside subpath untouched, and — within subpath — carries forward any parent
// entry hidden by ig or not yet reconciled after a previous ignored pull.
// Withheld hub bytes also take precedence over a stale local copy until Pull
// has reconciled it. A path excluded from view is not a local deletion.
// An entry the guard blocks, or one that's genuinely gone from disk (no ignore rule hides it), is
// NOT carried forward: the guard's whole job is to keep that content out of the
// head, and a real local delete must still delete. For a whole-share mount
// (subpath == "") this same pass runs over the full path space: under and
// strip both treat "" as "everything", so it's the same logic, not a special
// case.
// Entries a symlink hides from this device are carried forward the same way.
func splice(c *transport.Client, root string, localM manifest.Manifest, subpath, parent string, ig *ignore.Matcher, blocked []string, w withheld) (manifest.Manifest, error) {
	if parent == "" {
		entries := make([]manifest.Entry, 0, len(localM.Entries))
		for _, e := range localM.Entries {
			e.Path = prefixPath(e.Path, subpath)
			entries = append(entries, e)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
		return manifest.Manifest{Entries: entries}, nil
	}

	base, err := fetchManifest(c, parent)
	if err != nil {
		return manifest.Manifest{}, err
	}
	blockedSet := make(map[string]bool, len(blocked))
	for _, p := range blocked {
		blockedSet[p] = true
	}
	entries := make([]manifest.Entry, 0, len(base.Entries)+len(localM.Entries))
	retained := map[string]bool{}     // hub paths carried forward
	retainedDirs := map[string]bool{} // their ancestor directories
	present := make(map[string]bool, len(localM.Entries))
	for _, e := range localM.Entries {
		present[e.Path] = true
	}
	stubs := map[string]manifest.Entry{} // parent stubs by share path
	parentEntries := indexEntries(base)
	for _, e := range base.Entries {
		if _, ok := manifest.LinkPath(e.Path); ok {
			stubs[e.Path] = e
		}
		if !under(e.Path, subpath) {
			entries = append(entries, e) // outside the mount: untouched
			continue
		}
		local := strip(e.Path, subpath)
		// An entry no box may write is carried on as it is, never looked up on
		// disk and never read as deleted.
		unsafe := ignore.CheckPath(local) != nil
		var held, behind bool
		if !unsafe {
			held, behind = heldByLink(root, local, present)
		}
		hidden := unsafe || w[local] || Ignored(ig, local) || behind
		// A withheld entry is another box's data even when this box guards the
		// path: it is carried forward, never scrubbed.
		if (!blockedSet[local] || w[local]) && (hidden || held) {
			// Only paths this box cannot see are left pending; a link at the
			// path itself may be removed, which is then a real delete.
			if hidden {
				w[local] = true
			}
			entries = append(entries, e)
			retained[local] = true
			for d := path.Dir(local); d != "." && d != "/"; d = path.Dir(d) {
				retainedDirs[d] = true
			}
			continue
		}
	}
	for _, e := range localM.Entries {
		if (w[e.Path] || manifest.HasLinkParent(root, e.Path)) && !blockedSet[e.Path] {
			continue
		}
		// An entry carried from the parent above is never listed a second time: a
		// stub file is built even when the name of its link is ignored.
		if retained[e.Path] {
			continue
		}
		// A local entry above or below a retained hub path would put a file and
		// a path inside it in one manifest. Keep the local bytes; don't push them.
		// Where the hub already holds both, its entry stays as it is: dropping
		// it would delete it from every box.
		if retainedDirs[e.Path] || hasRetainedAncestor(e.Path, retained) {
			if old, ok := parentEntries[prefixPath(e.Path, subpath)]; ok {
				entries = append(entries, old)
			}
			continue
		}
		e.Path = prefixPath(e.Path, subpath)
		// An unchanged link keeps the mode already on the hub: no churn.
		if old, ok := stubs[e.Path]; ok && manifest.SameContent(e, old) {
			e.Mode = old.Mode
		}
		entries = append(entries, e)
	}
	if err := ig.Err(); err != nil {
		return manifest.Manifest{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return manifest.Manifest{Entries: entries}, nil
}

func hasRetainedAncestor(p string, retained map[string]bool) bool {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if retained[d] {
			return true
		}
	}
	return false
}

// uploadConcurrency bounds parallel blob uploads. WAN round-trip latency, not
// bandwidth, dominates a push of many small chunks; a small pool keeps the pipe
// full while the shared rate limiter still caps total throughput.
const uploadConcurrency = 8

// uploadBlobs PUTs every missing blob, up to uploadConcurrency in flight, and
// returns the first error (cancelling further starts). Order doesn't matter —
// blobs are content-addressed and independent.
func uploadBlobs(c *transport.Client, missing []string, read func(string) ([]byte, error)) error {
	sem := make(chan struct{}, uploadConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, h := range missing {
		mu.Lock()
		stop := firstErr != nil
		mu.Unlock()
		if stop {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			defer func() { <-sem }()
			b, err := read(h)
			if err == nil {
				err = c.PutBlob(h, b)
			}
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(h)
	}
	wg.Wait()
	return firstErr
}

// LoadIgnore loads shared per-directory .devignore rules.
func LoadIgnore(root string) (*ignore.Matcher, error) { return LoadIgnoreWith(root, nil) }

// LoadIgnoreWith layers device-local patterns above every shared ignore file.
// Nested files are loaded lazily during matching, without another tree walk.
func LoadIgnoreWith(root string, extra []string) (*ignore.Matcher, error) {
	return ignore.Load(root, extra)
}

// readSource rejects concurrent local edits rather than uploading bytes under
// the wrong content address. A later sync will rebuild the changed manifest.
func readSource(src manifest.Source, hash string) ([]byte, error) {
	if src.Data != nil {
		if chunk.Hash(src.Data) != hash {
			return nil, fmt.Errorf("link changed while uploading: %s", src.Path)
		}
		return src.Data, nil
	}
	if src.Size < 0 || src.Size > chunk.MaxSize {
		return nil, fmt.Errorf("invalid chunk size %d", src.Size)
	}
	f, err := os.Open(src.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, int(src.Size))
	_, err = io.ReadFull(io.NewSectionReader(f, src.Offset, src.Size), b)
	if err != nil {
		return nil, err
	}
	if chunk.Hash(b) != hash {
		return nil, fmt.Errorf("file changed while uploading: %s", src.Path)
	}
	return b, nil
}
