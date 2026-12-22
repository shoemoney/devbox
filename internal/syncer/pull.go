package syncer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
)

// PullResult summarizes applying a remote head to the local tree.
type PullResult struct {
	Base      string   // the snapshot now applied locally (the head we merged to)
	Written   []string // files written/updated from the hub
	Deleted   []string // files deleted to match the hub
	Conflicts []string // conflict copies created (local edits preserved beside canonical)
	Skipped   []string // paths a filesystem error skipped (e.g. file<->dir clash)
	Vetoed    bool     // a pre-pull hook aborted applying inbound changes
	Warnings  []string // non-fatal hook errors (e.g. post-pull timed out)
}

// Pull fetches the hub head manifest for share, three-way merges it against the
// local tree (base = last-applied snapshot, "" if none) and applies the result:
//   - a file changed only on the hub is written/deleted locally;
//   - a file changed only locally is left alone (it will be pushed);
//   - a file changed on BOTH sides keeps the hub version canonical, and the local
//     edit is preserved beside it as path.conflict-<host>-<ts>.ext;
//   - delete-vs-edit never loses the edit (the edit always survives).
//
// Never destroys a byte: every losing local edit becomes a conflict copy.
func Pull(c *transport.Client, root, share, subpath, base, host string, now int64, ig *ignore.Matcher, guard *secret.Guard, hk *hooks.Runner) (result PullResult, retErr error) {
	// One real folder for the whole call: a mount symlink pointed elsewhere
	// halfway must not have one folder read and another one changed.
	root, err := manifest.RealRoot(root)
	if err != nil {
		return PullResult{}, err
	}
	var w withheld
	var unlock func() // set while the mount lock is held
	// finishLock saves the withheld list and gives up the lock, once.
	finishLock := func() {
		if unlock == nil {
			return
		}
		if err := w.save(root, share, subpath); err != nil && retErr == nil {
			result.Base = base
			retErr = err
		}
		unlock()
		unlock = nil
	}
	lock := func() (err error) {
		if unlock, err = lockMount(root); err != nil {
			return err
		}
		if err = recoverStaging(root, host, now, guard); err == nil {
			w, err = loadWithheld(root, share, subpath)
		}
		if err != nil {
			unlock()
			unlock = nil
		}
		return err
	}
	defer finishLock()
	defer c.FlushPeerBytes(share)
	var approved string // the head the pre-pull hook has already seen
restart:
	if err := lock(); err != nil {
		return PullResult{}, err
	}
	if _, ok, err := pinned(root, share, subpath); err != nil {
		return PullResult{}, err
	} else if ok {
		finishLock()
		return PullResult{Base: base, Vetoed: true}, retErr
	}
	head, err := c.Head(share)
	if err != nil {
		return PullResult{}, err
	}
	res := PullResult{Base: base}
	journaled, err := loadJournal(root, share, subpath, base)
	if err != nil {
		return PullResult{}, err
	}
	rules := newLinkRules(ig, guard)
	convKey := root + "\x00" + share + "\x00" + subpath
	if head == "" || (head == base && len(w) == 0 && len(journaled.Changed) == 0) {
		// Nothing to merge, but stubs may still be waiting: all of them after an
		// upgrade, or those whose path was occupied and may now be free.
		if head != "" && manifest.SymlinksEnabled() {
			waiting, checked := converted.Load(convKey)
			if !checked {
				full, err := fetchManifest(c, head)
				if err != nil {
					return PullResult{}, err
				}
				waiting = filterStrip(full, subpath).Entries
			}
			converted.Store(convKey, rules.convertStubs(root, waiting.([]manifest.Entry)))
		}
		if head != "" && KeepsStubs(root) {
			full, err := fetchManifest(c, head)
			if err != nil {
				return PullResult{}, err
			}
			repairStubs(c, root, filterStrip(full, subpath).Entries, rules)
		}
		return res, nil // nothing on the hub, or already up to date
	}

	theirsFull, err := fetchManifest(c, head)
	if err != nil {
		return PullResult{}, err
	}
	theirs := filterStrip(theirsFull, subpath)
	for _, p := range unsafePaths(theirsFull, subpath) {
		res.skip(w, nil, p) // nothing pending: splice carries it whatever we do
	}
	var baseM manifest.Manifest
	if base != "" {
		baseFull, err := fetchManifest(c, base)
		if err != nil {
			return PullResult{}, err
		}
		baseM = filterStrip(baseFull, subpath)
	}
	// pre-pull may veto (e.g. stop a running container before files change). It
	// runs unlocked, then everything is read again.
	if head != approved && hk.Has(hooks.PrePull) {
		incoming := manifest.Diff(baseM, theirs)
		pending := append(append(append([]string{}, incoming.Added...), incoming.Modified...), incoming.Deleted...)
		finishLock()
		if retErr != nil {
			return PullResult{}, retErr
		}
		if err := hk.Run(hooks.PrePull, pending, head); err != nil {
			return PullResult{Base: base, Vetoed: true}, nil
		}
		approved = head
		goto restart
	}

	ours, _, err := manifest.Build(root, ig, guard)
	if err != nil {
		return PullResult{}, err
	}

	bi, oi, ti := indexEntries(baseM), indexEntries(ours), indexEntries(theirs)
	// Record before changing anything, then allow for what an earlier,
	// unfinished pull from this base already applied.
	// A withheld mark stays while the saved base still has the path: this pull
	// may never be recorded, and the push after it must still carry the entry.
	saved := indexEntries(baseM)
	release := func(p string) {
		if _, ok := saved[p]; !ok {
			delete(w, p)
		}
	}
	// What was already applied is folded into the base first, so that this
	// pull records only what it is about to change.
	journaled.rebase(bi, oi, func(p string) bool {
		// Not paths behind a link: an unfinished pull may have put it there.
		return Ignored(ig, p) || (guard != nil && guard.Blocked(p))
	})
	if err := journaled.record(root, share, subpath, bi, ti); err != nil {
		return PullResult{}, err
	}
	paths := make([]string, 0)
	all := unionKeys(bi, oi, ti)
	for p := range w {
		if ignore.CheckPath(p) == nil {
			all[p] = struct{}{}
		}
	}
	for p := range all {
		paths = append(paths, p)
	}
	// Apply rule files before data, parents before children. Rules arriving from
	// another device must protect local data in this very pull, not one scan later.
	// Rule files stay first. Then link removals, before files that may take the
	// link's place; new links go last, once the files they replace are gone.
	rank := func(p string) int {
		if ignore.IsFile(p) {
			return -1
		}
		if _, ok := manifest.LinkPath(p); !ok {
			return 1
		}
		if _, ok := ti[p]; ok {
			return 2
		}
		return 0
	}
	sort.Slice(paths, func(i, j int) bool {
		if a, b := rank(paths[i]), rank(paths[j]); a != b {
			return a < b
		}
		a, b := ignore.IsFile(paths[i]), ignore.IsFile(paths[j])
		if a != b {
			return a
		}
		if a && strings.Count(paths[i], "/") != strings.Count(paths[j], "/") {
			return strings.Count(paths[i], "/") < strings.Count(paths[j], "/")
		}
		return paths[i] < paths[j]
	})
	// Only independent hub additions are parallelized. Rule files and all
	// three-way/conflict decisions stay ordered. Every worker retains the same
	// file+directory fsync durability as serial writes.
	type outcome struct {
		path  string
		fsErr bool
		err   error
	}
	jobs := make(chan manifest.Entry)
	outcomes := make(chan outcome, len(paths))
	var workers sync.WaitGroup
	var failed atomic.Bool
	for i := 0; i < downloadConcurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for e := range jobs {
				if failed.Load() {
					continue
				}
				fsErr, err := writeEntryMode(c, root, e, true, rules)
				if err != nil && !fsErr {
					failed.Store(true)
				}
				outcomes <- outcome{e.Path, fsErr, err}
			}
		}()
	}
	finished := false
	finish := func() {
		if !finished {
			close(jobs)
			workers.Wait()
			close(outcomes)
			finished = true
		}
	}
	defer finish()
	folders := map[string]bool{} // names the hub holds files under
	for p := range ti {
		for d := path.Dir(p); d != "." && d != "/" && !folders[d]; d = path.Dir(d) {
			folders[d] = true
		}
	}
	for _, p := range paths {
		// The hub has p as a file and as a folder (an old share can). Moving the
		// folder here aside for the file would delete what is inside it from the
		// hub, so the file waits.
		if _, ok := ti[p]; ok && folders[p] {
			if info, err := os.Lstat(diskPath(root, p)); err == nil && info.IsDir() {
				res.skip(w, ti, p)
				continue
			}
		}
		if _, isLink := manifest.LinkPath(p); isLink && rank(p) == 2 {
			finish() // never create links while files are still being written
		}
		if Ignored(ig, p) {
			if _, ok := ti[p]; ok {
				w[p] = true
			} else if _, ok := bi[p]; ok {
				w[p] = true
			}
			continue
		}
		if err := ig.Err(); err != nil {
			return PullResult{}, err
		}
		if manifest.HasLinkParent(root, p) {
			// Never write or delete through a link: keep the hub's entry pending.
			if _, ok := ti[p]; ok {
				res.skip(w, ti, p)
			} else {
				release(p)
			}
			continue
		}
		be, bOK := bi[p]
		oe, oOK := oi[p]
		te, tOK := ti[p]

		if w[p] {
			if !tOK {
				// A deletion while invisible is not permission to remove local bytes.
				release(p)
				continue
			}
			// The base includes hub content this mount never applied. Rebase
			// this path as an addition; stale local bytes must not win a push.
			bOK = false
			if cur, ok, err := manifest.BuildFile(root, p, ig, guard); err == nil && ok {
				oe, oOK = cur, true
			}
		}
		oursCh := oOK != bOK || (oOK && bOK && !manifest.SameContent(oe, be))
		theirsCh := tOK != bOK || (tOK && bOK && !manifest.SameContent(te, be))
		if !theirsCh {
			continue // hub didn't touch p; local state (changed or not) stands
		}
		_, isLink := manifest.LinkPath(p)
		if isLink && !oursCh && tOK && !oOK {
			// A link made since the snapshot is a local edit too.
			if cur, ok, serr := manifest.BuildFile(root, p, ig, guard); serr == nil && ok {
				oe, oOK, oursCh = cur, true, true
			}
		}

		// `ours` was snapshotted once by manifest.Build before this loop started
		// (pull.go:60); a local edit landing after that snapshot but before we
		// get here would otherwise look unchanged and get silently clobbered
		// below. Re-check the on-disk file against its snapshotted entry right
		// before we might overwrite it — only when hub is about to write (tOK)
		// and ours already had an entry to compare against (oOK); a pure hub-only
		// add (!oOK) has nothing on disk yet to race with. Folding a detected
		// edit into oursCh routes it through the existing conflict-preserving
		// branch below instead of adding a second write path. This narrows the
		// clobber window; it doesn't close it (a later edit can still land
		// between this check and the writeEntry rename at pull.go:424-451).
		if !oursCh && tOK && oOK {
			if cur, ok, serr := manifest.BuildFile(root, p, ig, guard); serr == nil && ok && !manifest.SameContent(cur, oe) {
				oursCh = true
			}
		}

		// A guarded path is treated like an ignored one: withheld. One already
		// on disk looks absent and must not be overwritten; writing a new one
		// would let the next push scrub it from the hub for every box.
		if tOK && guard != nil && guard.Blocked(p) {
			if rules.guardedOnDisk(root, p) {
				res.skip(w, ti, p)
			} else {
				w[p] = true
			}
			continue
		}

		if oursCh && tOK && rules.holdsUnsynced(root, p) {
			res.skip(w, ti, p) // moving the file aside would let the hub replace the link
			continue
		}

		switch {
		case !oursCh:
			// Hub-only change: apply it verbatim.
			if tOK {
				if !oOK && !w[p] && !isLink && !ignore.IsFile(p) {
					// An existing filtered path must still take the ordinary safety path.
					dst, serr := safeJoin(root, p)
					if serr == nil {
						if _, err := os.Lstat(dst); os.IsNotExist(err) {
							jobs <- te
							continue
						}
					}
				}
				if fsErr, err := writeEntry(c, root, te, rules); err != nil {
					if !fsErr {
						return PullResult{}, err // network error: abort, retry whole sync
					}
					// Keep the hub entry pending; absence is not a delete.
					res.skip(w, ti, p) // e.g. path is now a directory
				} else {
					res.Written = append(res.Written, p)
				}
			} else if err := deleteFile(root, p, rules); err != nil {
				res.skip(w, ti, p)
			} else {
				res.Deleted = append(res.Deleted, p)
			}

		case tOK && oOK && manifest.SameContent(te, oe):
			// Both made the identical change — already in agreement.

		case tOK && oOK:
			// Both edited differently: preserve ours as a conflict copy, hub canonical.
			cp, cerr := rules.preserveAsConflict(root, p, host, now)
			if cerr != nil {
				res.skip(w, ti, p) // couldn't preserve ours; never clobber
				continue
			}
			if fsErr, err := writeEntry(c, root, te, rules); err != nil {
				if !fsErr {
					return PullResult{}, err
				}
				res.skip(w, ti, p) // keep the hub entry pending; absence is not a delete
			} else {
				res.Conflicts = append(res.Conflicts, cp)
				res.Written = append(res.Written, p)
			}

		case tOK && !oOK:
			// p is absent from `ours` — but `ours` is .devignore/secret-guard
			// FILTERED, so this is NOT necessarily a local delete. The file may
			// still be on disk with valuable content (an ignored config, or the
			// very .env/key the guard protects). Overwriting it blindly is data
			// loss — exactly the bytes we promised never to lose. So if the path
			// really exists on disk, preserve it as a conflict copy first; only a
			// genuinely-absent path is a true delete where the hub wins.
			if dst, jerr := safeJoin(root, p); jerr == nil {
				// A link at p is left for writeEntry to keep; it is never followed.
				if info, statErr := os.Lstat(dst); statErr == nil && info.Mode()&os.ModeSymlink == 0 {
					cp, cerr := rules.preserveAsConflict(root, p, host, now)
					if cerr != nil {
						res.skip(w, ti, p) // couldn't preserve; never clobber
						continue
					}
					res.Conflicts = append(res.Conflicts, cp)
				}
			}
			if fsErr, err := writeEntry(c, root, te, rules); err != nil {
				if !fsErr {
					return PullResult{}, err
				}
				res.skip(w, ti, p) // keep the hub entry pending; absence is not a delete
			} else {
				res.Written = append(res.Written, p)
			}

		default:
			// Hub deleted, ours edited (!tOK && oOK): the edit wins — keep ours,
			// it will be re-pushed. Or both deleted — nothing to do.
		}
		if w[p] && tOK {
			if cur, ok, err := manifest.BuildFile(root, p, ig, guard); err == nil && ok && manifest.SameContent(cur, te) {
				delete(w, p)
			}
		}
		if ignore.IsFile(p) {
			ig.Refresh()
		}
	}

	finish()
	for out := range outcomes {
		if out.err != nil {
			if !out.fsErr {
				return PullResult{}, out.err
			}
			// This hub addition was not applied. Preserve it through the next
			// push and retry it serially, even if the hub head has not changed.
			res.skip(w, ti, out.path)
		} else {
			res.Written = append(res.Written, out.path)
		}
	}
	if manifest.SymlinksEnabled() {
		converted.Store(convKey, rules.convertStubs(root, theirs.Entries))
	}
	sort.Strings(res.Written)
	sort.Strings(res.Skipped)
	// Back at the saved base: nothing is left for a new base to acknowledge.
	if head == base {
		if err := removeJournal(root, share, subpath); err != nil {
			return res, err
		}
	} else if err := journaled.reconciled(root, share, subpath); err != nil {
		return res, err
	}
	finishLock() // the remaining hooks run unlocked
	if retErr != nil {
		return res, retErr
	}

	if len(res.Conflicts) > 0 {
		if err := hk.Run(hooks.OnConflict, res.Conflicts, head); err != nil {
			res.Warnings = append(res.Warnings, err.Error())
		}
	}
	if err := hk.Run(hooks.PostPull, append(append([]string{}, res.Written...), res.Deleted...), head); err != nil {
		res.Warnings = append(res.Warnings, err.Error())
	}

	res.Base = head
	return res, nil
}

// skip records a path this pull could not apply. A hub entry there stays
// pending, so the next push carries it instead of reading absence as a delete.
// Nothing else may add to Skipped.
func (res *PullResult) skip(w withheld, theirs map[string]manifest.Entry, p string) {
	if _, ok := theirs[p]; ok {
		w[p] = true
	}
	res.Skipped = append(res.Skipped, p)
}

// DeployResult summarizes pinning a mount to a snapshot.
type DeployResult struct {
	Snapshot  string   // the snapshot now applied (== its manifest blob hash)
	Written   int      // entries written from the snapshot
	Unchanged int      // entries already as the snapshot has them
	Skipped   []string // entries left unwritten because a symlink is kept there
}

// Deploy rewrites the mounted subtree to match a snapshot WITHOUT pushing — it
// pins a (typically read-only) mount to a specific version, e.g. blue/green
// deploys of /var/www. Unlike Restore it creates no new head: the snapshot stays
// exactly as-is on the hub and history is untouched. The caller pins the mount
// (config.Mount.Pinned) so the daemon won't live-advance it back to head.
//
// Bytes that are in neither the snapshot, the share's head nor base (the
// snapshot this mount last had, "" if unknown) are kept as conflict copies.
func Deploy(c *transport.Client, root, share, subpath, base, snapshot, host string, now int64, ig *ignore.Matcher, guard *secret.Guard) (DeployResult, error) {
	// One real folder for the whole call: a mount symlink pointed elsewhere
	// halfway must not have one folder read and another one changed.
	root, err := manifest.RealRoot(root)
	if err != nil {
		return DeployResult{}, err
	}
	full, err := fetchManifest(c, snapshot)
	if err != nil {
		return DeployResult{}, err
	}
	if err := checkSnapshot(root, indexEntries(filterStrip(full, subpath))); err != nil {
		return DeployResult{}, fmt.Errorf("nothing was changed: %w", err)
	}
	unlock, err := lockMount(root)
	if err != nil {
		return DeployResult{}, err
	}
	defer unlock()
	if err := recoverStaging(root, host, now, guard); err != nil {
		return DeployResult{}, err
	}
	head, err := c.Head(share)
	if err != nil {
		return DeployResult{}, err
	}
	tracked, err := trackedEntries(root, ig, guard)
	if err != nil {
		return DeployResult{}, err
	}
	target := indexEntries(filterStrip(full, subpath))
	paths := map[string]bool{}
	for _, e := range tracked {
		paths[e.Path] = true
	}
	// A guarded path is withheld, as Pull does it: never written, or the next
	// push from this box would scrub it from the hub for every box.
	skip := map[string]bool{}
	var guarded []string
	for p := range target {
		q, _ := manifest.LinkPath(p)
		// Nor is the stub of a link this box ignores: as a file it would be
		// built, and published as this box's own.
		if (q != "" && Ignored(ig, p)) || guard != nil && (guard.Blocked(p) || (q != "" && guard.Blocked(q))) {
			skip[p] = true
			guarded = append(guarded, p)
		} else {
			paths[p] = true
		}
	}
	sort.Strings(guarded)
	if _, err := markWithheld(root, share, subpath, skip); err != nil {
		return DeployResult{}, err
	}
	capture := func() (map[string]bool, error) {
		return captureUncommitted(c, root, subpath, head, base, target, paths, guard)
	}
	// An unsynced conflict copy stays put: replacing it with a copy of itself
	// would lengthen its name on every deploy.
	unsynced, err := capture()
	if err != nil {
		return DeployResult{}, err
	}
	tracked = slices.DeleteFunc(tracked, func(e manifest.Entry) bool {
		_, wanted := target[e.Path]
		stays := !wanted && unsynced[e.Path] && IsConflictName(path.Base(e.Path), host)
		if stays {
			delete(paths, e.Path)
		}
		return stays
	})
	// Until the apply finishes the mark holds the old base, and the journal what
	// was being applied: re-mounting after a kill then publishes nothing.
	previous, had, err := pinned(root, share, subpath)
	if err != nil {
		return DeployResult{}, err
	}
	resume := base
	if had {
		resume = previous
	}
	current := indexEntries(manifest.Manifest{Entries: tracked})
	finish, abandon, err := beginApply(root, share, subpath, resume, current, writable(target, skip))
	if err != nil {
		return DeployResult{}, err
	}
	setPin := func(to string) error { return atomicWrite(pinPath(root, share, subpath), []byte(to+"\n"), 0o600) }
	if err := setPin(resume); err != nil {
		return DeployResult{}, err
	}
	ApplyStep()
	res, err := applyKeeping(c, root, share, subpath, snapshot, "", host, now, ig, guard, tracked, skip, capture)
	if err == nil {
		err = errors.Join(setPin(snapshot), finish())
	} else if errors.Is(err, errRollbackFailed) {
		// Half applied: the mark and the journal keep it from being synced.
		err = fmt.Errorf("%w\nThe mount stays pinned so that nothing half applied is synced. "+
			"Recommended: fix the cause, then run devbox mount %s <dir> again, or deploy again", err, share)
	} else if had {
		err = errors.Join(err, abandon())
	} else {
		_, _, uerr := Unpin(root, share, subpath)
		err = errors.Join(err, uerr, abandon())
	}
	res.Skipped = append(append(res.Skipped, guarded...), unsafePaths(full, subpath)...)
	return res, err
}

// applySnapshot rewrites root to match a snapshot's manifest (filtered+stripped
// to subpath): writes every entry and, when onlyPath is empty, deletes any local
// path the snapshot doesn't contain. With onlyPath set, only that one entry is
// written (no deletes). The result counts what was written and names what was
// left unwritten beside a link. A bad onlyPath
// (not in the snapshot) errors without touching the tree.
//
// Paths in skip are neither written nor deleted. tracked lists what was synced
// before the caller changed anything (nil: read it now); only those may be
// deleted, so a .devignore arriving with the snapshot cannot expose more.
func applySnapshot(c *transport.Client, root, subpath, snapshot, onlyPath string, ig *ignore.Matcher, guard *secret.Guard, tracked []manifest.Entry, skip, emptied map[string]bool, staging string) (res DeployResult, retErr error) {
	res = DeployResult{Snapshot: snapshot}
	full, err := fetchManifest(c, snapshot)
	if err != nil {
		return res, err
	}
	target := filterStrip(full, subpath)
	idx := indexEntries(target)
	rules := linkRules{ig: ig, guard: guard, emptied: emptied}
	if _, ok := idx[onlyPath]; onlyPath != "" && !ok {
		return res, fmt.Errorf("path %q not in snapshot %s", onlyPath, snapshot)
	}
	write := map[string]manifest.Entry{}
	for p, e := range idx {
		if !skip[p] {
			write[p] = e
		}
	}
	if err := rules.preflight(root, write, onlyPath); err != nil {
		return res, err
	}

	if onlyPath != "" {
		e, ok := write[onlyPath]
		if !ok {
			return res, nil
		}
		if manifest.HasLinkParent(root, e.Path) {
			return res, fmt.Errorf("a symlinked directory is in the way of %q", e.Path)
		}
		if _, err := writeEntry(c, root, e, rules); err != nil {
			return res, err
		}
		res.Written = 1
		return res, nil
	}

	// Delete what was tracked before and is absent from the snapshot. Ignored
	// files and local secrets were never tracked, so they stay. Only what is in
	// the way of a write goes first; the rest waits until every write is done,
	// so a failed apply does not lose it.
	if tracked == nil {
		m, _, err := manifest.Build(root, ig, guard)
		if err != nil {
			return res, err
		}
		tracked = m.Entries
	}
	blocks := blockers(write)
	// Refuse before anything changes if a write has no room.
	removed := map[string]bool{}
	for _, e := range tracked {
		if _, keep := idx[e.Path]; !keep {
			removed[e.Path] = true
		}
	}
	if err := checkPlaceable(root, write, removed, emptied); err != nil {
		return res, err
	}
	undo := &undoLog{root: root, staging: staging}
	defer func() {
		if retErr == nil {
			return
		}
		if err := undo.rollback(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("and %w: %w", errRollbackFailed, err))
			return
		}
		res.Written = 0
	}()
	// Fetch everything before removing anything. A file that already matches is
	// left alone, unless a removal could take it (names differing only in case).
	gone := map[string]manifest.Entry{}
	for _, e := range tracked {
		if _, keep := idx[e.Path]; !keep {
			gone[e.Path] = e
		}
	}
	replaced := blockers(gone)
	same := map[string]bool{}
	var fetch []manifest.Entry
	for _, e := range target.Entries {
		if _, ok := write[e.Path]; !ok {
			continue
		}
		if _, isLink := manifest.LinkPath(e.Path); !isLink && !replaced(e.Path) {
			if cur, ok, err := manifest.BuildFile(root, e.Path, nil, guard); err == nil && ok && manifest.SameContent(cur, e) {
				same[e.Path] = true
				continue
			}
		}
		fetch = append(fetch, e)
	}
	staged, err := stageEntries(c, staging, fetch)
	if err != nil {
		return res, err
	}
	rules.staged = staged
	remove := func(first bool) error {
		for _, links := range []bool{true, false} { // links first: nothing goes through one
			for _, e := range tracked {
				_, isLink := manifest.LinkPath(e.Path)
				if _, keep := idx[e.Path]; keep || isLink != links || blocks(e.Path) != first {
					continue
				}
				ApplyStep()
				if err := undo.keep(e.Path); err != nil {
					return err
				}
				if err := deleteFile(root, e.Path, rules); err != nil && !errors.Is(err, syscall.ENOTDIR) {
					return err
				}
			}
		}
		return nil
	}
	if err := remove(true); err != nil {
		return res, err
	}
	var links []manifest.Entry
	for _, e := range target.Entries {
		if skip[e.Path] {
			continue
		}
		if _, isLink := manifest.LinkPath(e.Path); isLink {
			links = append(links, e)
			continue
		}
		if manifest.HasLinkParent(root, e.Path) {
			// Only beside a link the snapshot itself has may a file stay
			// unwritten; anything else must not pass for success.
			if !linkedInSnapshot(root, e.Path, idx) {
				return res, fmt.Errorf("a symlinked directory is in the way of %q. Recommended: move the link aside and retry", e.Path)
			}
			res.Skipped = append(res.Skipped, e.Path)
			continue
		}
		ApplyStep()
		if err := beforeWrite(); err != nil {
			return res, err
		}
		if same[e.Path] {
			res.Unchanged++
			continue
		}
		if err := undo.keep(e.Path); err != nil {
			return res, err
		}
		if emptyTree(diskPath(root, e.Path)) {
			rules.pruneEmptied(root, e.Path) // emptied by the deletes above
		}
		if _, err := writeEntry(c, root, e, rules); errors.Is(err, errGuarded) {
			res.Skipped = append(res.Skipped, e.Path)
			continue
		} else if err != nil {
			return res, err
		}
		res.Written++
	}
	for _, e := range links {
		if manifest.HasLinkParent(root, e.Path) {
			res.Skipped = append(res.Skipped, e.Path)
			continue
		}
		if err := undo.keep(e.Path); err != nil {
			return res, err
		}
		if _, err := writeEntry(c, root, e, rules); errors.Is(err, errLinkClash) || errors.Is(err, errGuarded) {
			res.Skipped = append(res.Skipped, e.Path)
			continue
		} else if err != nil {
			return res, err
		}
		res.Written++
	}
	err = remove(false)
	return res, err
}

// blockers reports which paths stand where a write needs a file or a folder.
// Case is folded: on some filesystems "A" and "a" are one file.
func blockers(write map[string]manifest.Entry) func(string) bool {
	name := func(p string) string {
		if q, ok := manifest.LinkPath(p); ok {
			p = q
		}
		return strings.ToLower(p)
	}
	at, above := map[string]bool{}, map[string]bool{}
	for p := range write {
		at[name(p)] = true
		for d := path.Dir(name(p)); d != "."; d = path.Dir(d) {
			above[d] = true
		}
	}
	return func(p string) bool {
		n := name(p)
		if above[n] {
			return true
		}
		for ; n != "."; n = path.Dir(n) {
			if at[n] {
				return true
			}
		}
		return false
	}
}

// linkedInSnapshot reports whether the first link above p is in the snapshot.
func linkedInSnapshot(root, p string, idx map[string]manifest.Entry) bool {
	parts := strings.Split(p, "/")
	for i := 1; i < len(parts); i++ {
		at := strings.Join(parts[:i], "/")
		if manifest.IsLink(root, at) {
			_, ok := idx[at+manifest.LinkSuffix]
			return ok
		}
	}
	return false
}

// MaxConflictRetries bounds how often a sync re-pulls after the hub head moved
// underneath its push. Several boxes pushing at once race benignly, so the bound
// is generous; the backoff below keeps them from re-colliding in lockstep.
const MaxConflictRetries = 20

// ConflictBackoff is the full-jitter sleep before retry number attempt (0-based):
// a random duration up to min(20ms*2^attempt, 500ms). Callers sleep it without
// holding any lock.
func ConflictBackoff(attempt int) time.Duration {
	ceil := 20 * time.Millisecond << uint(min(attempt, 5))
	if ceil > 500*time.Millisecond {
		ceil = 500 * time.Millisecond
	}
	return time.Duration(rand.Int63n(int64(ceil)) + 1)
}

// Sync brings a mount into agreement with the hub: pull+merge to head, then push
// the merged local state; retries if the hub advanced underneath. Returns the new
// base snapshot and the pull result.
func Sync(c *transport.Client, root, share, subpath, base, host string, now int64, ig *ignore.Matcher, guard *secret.Guard, hk *hooks.Runner) (string, PullResult, error) {
	root, err := manifest.RealRoot(root)
	if err != nil {
		return base, PullResult{}, err
	}
	saved := base // Pull needs the base the caller really holds, also on retry
	for attempt := 0; attempt < MaxConflictRetries; attempt++ {
		pr, err := Pull(c, root, share, subpath, saved, host, now, ig, guard, hk)
		if err != nil {
			return base, pr, err
		}
		if pr.Vetoed {
			return base, pr, nil // pre-pull vetoed; wait for the next nudge
		}
		base = pr.Base
		push, err := Push(c, root, share, subpath, ig, guard, base, hk)
		if err != nil {
			return base, pr, err
		}
		if push.Vetoed {
			return base, pr, nil // pre-push vetoed
		}
		if push.Conflict {
			// The remote head has not been applied locally. Keep the last
			// merged base so the next Pull three-way merges the advanced head.
			time.Sleep(ConflictBackoff(attempt))
			continue
		}
		return push.Snapshot, pr, nil
	}
	return base, PullResult{}, fmt.Errorf("sync: too many conflict retries")
}

// --- sub-path helpers: a mount's local root maps to share/subpath/ ---

// under reports whether a share-relative path lives within subpath ("" = whole share).
func under(path, subpath string) bool {
	if subpath == "" {
		return true
	}
	return path == subpath || strings.HasPrefix(path, subpath+"/")
}

// strip removes the subpath prefix, yielding a local-relative path.
func strip(path, subpath string) string {
	if subpath == "" {
		return path
	}
	return strings.TrimPrefix(path, subpath+"/")
}

// prefixPath adds the subpath prefix to a local-relative path.
func prefixPath(path, subpath string) string {
	if subpath == "" {
		return path
	}
	return subpath + "/" + path
}

// filterStrip is what this box may act on: the entries under subpath, with the
// prefix stripped, whose path is safe (see unsafePaths) and with ordinary
// permission bits only.
func filterStrip(m manifest.Manifest, subpath string) manifest.Manifest {
	var out []manifest.Entry
	for _, e := range m.Entries {
		if !under(e.Path, subpath) {
			continue
		}
		e.Path = strip(e.Path, subpath)
		if ignore.CheckPath(e.Path) != nil {
			continue
		}
		e.Mode &= 0o777
		out = append(out, e)
	}
	return manifest.Manifest{Entries: out}
}

// unsafePaths names the entries under subpath that filterStrip leaves out. They
// are reported as skipped, and every new head carries them on unchanged.
func unsafePaths(m manifest.Manifest, subpath string) (out []string) {
	for _, e := range m.Entries {
		if under(e.Path, subpath) && ignore.CheckPath(strip(e.Path, subpath)) != nil {
			out = append(out, strip(e.Path, subpath))
		}
	}
	return out
}

func fetchManifest(c *transport.Client, id string) (manifest.Manifest, error) {
	b, err := c.GetBlob(id)
	if err != nil {
		return manifest.Manifest{}, err
	}
	return manifest.Unmarshal(b)
}

func indexEntries(m manifest.Manifest) map[string]manifest.Entry {
	idx := make(map[string]manifest.Entry, len(m.Entries))
	for _, e := range m.Entries {
		idx[e.Path] = e
	}
	return idx
}

func unionKeys(maps ...map[string]manifest.Entry) map[string]struct{} {
	u := map[string]struct{}{}
	for _, m := range maps {
		for k := range m {
			u[k] = struct{}{}
		}
	}
	return u
}

// downloadConcurrency bounds both cross-file additions and each streaming
// chunk window. At most 64 chunks (4 MiB) are buffered across eight files.
const downloadConcurrency = 8

// Share network slots across files and mounts, matching the LAN peer transport
// limit so concurrent clones do not fall back to the hub merely due to fanout.
var downloadSlots = make(chan struct{}, downloadConcurrency)

// writeEntry streams verified chunks into a private temporary file. Only a
// fully fetched, fsynced file is renamed over the destination. Memory is bounded
// by a small chunk window per worker even for files much larger than RAM.
// Network errors return fsErr=false; local filesystem errors return fsErr=true.
func writeEntry(c *transport.Client, root string, e manifest.Entry, rules linkRules) (fsErr bool, err error) {
	return writeEntryMode(c, root, e, false, rules)
}

func writeEntryMode(c *transport.Client, root string, e manifest.Entry, exclusive bool, rules linkRules) (fsErr bool, err error) {
	dst, err := safeJoin(root, e.Path)
	if err != nil {
		return true, err
	}
	if rules.guardedOnDisk(root, e.Path) {
		if cur, ok, err := manifest.BuildFile(root, e.Path, rules.ig, rules.guard); err == nil && ok && manifest.SameContent(cur, e) {
			return false, nil // already what is wanted
		}
		return true, errGuarded
	}
	if manifest.HasLinkParent(root, e.Path) {
		return true, errLinkClash
	}
	if done, fsErr, err := writeLink(c, root, e, rules); done {
		return fsErr, err
	}
	if err := rules.makeWay(root, e.Path); err != nil {
		return true, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return true, err
	}
	mode := e.FileMode()
	if file, ok := rules.staged[e.Path]; ok {
		if err := os.Chmod(file, mode); err != nil {
			return true, err
		}
		return true, moveFile(file, dst, mode)
	}
	network := false
	err = atomicWriteStreamMode(dst, mode, exclusive, func(w io.Writer) (err error) {
		network, err = streamEntry(c, e, w)
		return err
	})
	return !network, err
}

// streamEntry writes e's verified chunks to w. network reports a failure to
// fetch them, as opposed to one to write them.
func streamEntry(c *transport.Client, e manifest.Entry, w io.Writer) (network bool, err error) {
	var size int64
	for start := 0; start < len(e.Chunks); start += downloadConcurrency {
		end := start + downloadConcurrency
		if end > len(e.Chunks) {
			end = len(e.Chunks)
		}
		parts := make([][]byte, end-start)
		errs := make([]error, len(parts))
		var wg sync.WaitGroup
		for i, h := range e.Chunks[start:end] {
			downloadSlots <- struct{}{}
			wg.Add(1)
			go func(i int, h string) {
				defer wg.Done()
				defer func() { <-downloadSlots }()
				b, err := c.GetChunk(h)
				if err == nil && (len(b) > chunk.MaxSize || chunk.Hash(b) != h) {
					err = fmt.Errorf("invalid chunk %s", h)
				}
				parts[i], errs[i] = b, err
			}(i, h)
		}
		wg.Wait()
		for i, b := range parts {
			if errs[i] != nil {
				return true, errs[i]
			}
			size += int64(len(b))
			if size > e.Size {
				return true, fmt.Errorf("file size exceeds manifest: %s", e.Path)
			}
			if _, err := w.Write(b); err != nil {
				return false, err
			}
		}
	}
	if size != e.Size {
		return true, fmt.Errorf("file size differs from manifest: %s", e.Path)
	}
	return false, nil
}

func deleteFile(root, relPath string, rules linkRules) error {
	p, serr := safeJoin(root, relPath)
	if serr != nil {
		return serr
	}
	if manifest.HasLinkParent(root, relPath) {
		return nil // nothing of ours is there; never delete through a link
	}
	info, lerr := os.Lstat(p)
	q, isStub := manifest.LinkPath(relPath)
	if isStub && rules.ownLink(root, q) {
		have, _ := manifest.ReadLink(root, q)
		same := os.IsNotExist(lerr)
		if lerr == nil && info.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			same = bytes.Equal(b, have)
		}
		if same { // remove the link itself, never its target
			if err := os.Remove(diskPath(root, q)); err != nil && !os.IsNotExist(err) {
				return err
			}
			rules.markEmptied(relPath)
		}
	}
	// A link at a plain entry's own path is not that entry.
	if lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	err := os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		rules.markEmptied(relPath)
	}
	return err
}

func (r linkRules) markEmptied(rel string) {
	for d := path.Dir(rel); r.emptied != nil && d != "." && d != "/"; d = path.Dir(d) {
		r.emptied[d] = true
	}
}

// safeJoin joins a hub-supplied, slash-separated relative path under root,
// refusing anything that would escape the mount (absolute path, "..", empty, or
// a Windows reserved name). Manifest paths come from the hub/peers and are
// applied to the local filesystem, so an unchecked "../../.ssh/authorized_keys"
// would let a malicious or buggy hub write or delete files outside the mount.
func safeJoin(root, relPath string) (string, error) {
	clean := filepath.FromSlash(relPath)
	if !filepath.IsLocal(clean) {
		return "", fmt.Errorf("refusing unsafe manifest path %q", relPath)
	}
	return filepath.Join(root, clean), nil
}

// freeConflictName probes for an unused path.conflict-<host>-<ts>.ext sibling of
// relPath and returns its relative path (ts is nanoseconds, so collisions are
// already rare; the counter is belt-and-suspenders against overwriting a prior
// copy). A dangling link counts as taken.
func freeConflictName(root, relPath, host string, ts int64) (string, error) {
	ext := filepath.Ext(relPath)
	stem := strings.TrimSuffix(relPath, ext)
	for n := 0; ; n++ {
		cp := fmt.Sprintf("%s.conflict-%s-%d%s", stem, host, ts, ext)
		if n > 0 {
			cp = fmt.Sprintf("%s.conflict-%s-%d-%d%s", stem, host, ts, n, ext)
		}
		taken := false
		for _, name := range []string{cp, cp + manifest.LinkSuffix} {
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err == nil {
				taken = true
			} else if !os.IsNotExist(err) && name == cp {
				return "", err
			}
		}
		if !taken {
			return cp, nil
		}
	}
}

// preserveAsConflict renames the current local file at relPath to a sibling named
// path.conflict-<host>-<ts>.ext, returning the conflict copy's relative path. A
// losing link becomes a conflict link (same directory, so its target still holds).
// It refuses (errLinkClash or errGuarded) to move anything devbox does not sync:
// under a conflict name the secret guard might no longer recognise it.
func (r linkRules) preserveAsConflict(root, relPath, host string, ts int64) (string, error) {
	if manifest.HasLinkParent(root, relPath) {
		return "", errLinkClash
	}
	name, suffix := conflictBase(relPath)
	cp, err := freeConflictName(root, name, host, ts)
	if err != nil {
		return "", err
	}
	src := filepath.Join(root, filepath.FromSlash(relPath))
	if _, err := os.Lstat(src); os.IsNotExist(err) && suffix != "" && manifest.IsLink(root, name) {
		src, suffix = diskPath(root, name), ""
	}
	cp += suffix
	if err := r.movable(root, src); err != nil {
		return "", err
	}
	if err := os.Rename(src, filepath.Join(root, filepath.FromSlash(cp))); err != nil {
		return "", err
	}
	return cp, nil
}

// writeConflictCopy writes captured bytes (a file's pre-restore local content) to
// a path.conflict-<host>-<ts> sibling. Restore uses this to drop an uncommitted
// local edit beside the file AFTER the restore has overwritten/deleted the
// original — so the never-lose-a-byte guarantee holds even for a deliberate revert.
func writeConflictCopy(root, relPath string, data []byte, host string, ts int64, guard *secret.Guard) (string, error) {
	return conflictCopy(root, relPath, data, host, ts, guard, func(dst string) error { return atomicWrite(dst, data, 0o644) })
}

// copyAside is writeConflictCopy for a version saved in a staged file.
func copyAside(root, relPath, file, host string, ts int64, guard *secret.Guard) (string, error) {
	var stub []byte // only a small file can be a link stub
	if info, err := os.Lstat(file); err == nil && info.Size() <= manifest.MaxStubSize {
		if stub, err = os.ReadFile(file); err != nil {
			return "", err
		}
	}
	return conflictCopy(root, relPath, stub, host, ts, guard, func(dst string) error { return moveFile(file, dst, 0o644) })
}

func conflictCopy(root, relPath string, stub []byte, host string, ts int64, guard *secret.Guard, put func(string) error) (string, error) {
	name, suffix := conflictBase(relPath)
	if flat := flatName(root, name); flat != name {
		name = flat // a relative link would mean something else here: keep bytes
		cp, err := freeConflictName(root, name, host, ts)
		if err != nil {
			return "", err
		}
		return cp + suffix, put(diskPath(root, cp+suffix))
	}
	cp, err := freeConflictName(root, name, host, ts)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(diskPath(root, cp)), 0o755); err != nil {
		return "", err
	}
	if writeConflictLink(root, cp, suffix, stub, guard) {
		return cp, nil
	}
	cp += suffix
	if err := put(diskPath(root, cp)); err != nil {
		return "", err
	}
	return cp, nil
}

// atomicWrite writes data to path via a temp file + rename (atomic on POSIX and
// Windows; never leaves a half-written file in place).
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	return atomicWriteStream(path, perm, func(w io.Writer) error { _, err := w.Write(data); return err })
}

func atomicWriteStream(path string, perm os.FileMode, write func(io.Writer) error) error {
	return atomicWriteStreamMode(path, perm, false, write)
}

func atomicWriteStreamMode(path string, perm os.FileMode, exclusive bool, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".devbox-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := write(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	// Flush the data to the platter before the rename publishes it: a power loss
	// after the rename but before the bytes land would leave a truncated/empty file.
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if exclusive {
		// Publish additions without replacing a file created locally during download.
		// A hard link is atomic and fails if the destination appeared meanwhile.
		if err := os.Link(tmp, path); err != nil {
			return err
		}
	} else if err := os.Rename(tmp, path); err != nil {
		return err
	}
	// fsync the parent dir so the rename entry itself survives a crash.
	if dir, derr := os.Open(filepath.Dir(path)); derr == nil {
		_ = dir.Sync() // ponytail: dir fsync is best-effort; unsupported on Windows
		dir.Close()
	}
	return nil
}

// writable is target without the paths in skip.
func writable(target map[string]manifest.Entry, skip map[string]bool) map[string]manifest.Entry {
	out := map[string]manifest.Entry{}
	for p, e := range target {
		if !skip[p] {
			out[p] = e
		}
	}
	return out
}
