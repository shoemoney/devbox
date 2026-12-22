package syncer

// Restore is composed on the hub side: the new head is the current head with the
// snapshot's entries put in, never this box's tree. A box that is behind would
// otherwise push its stale files and undo other boxes' newer changes.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hooks"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

// Restore brings an older snapshot back as a new head (a restore is itself a
// reversible snapshot, never a history rewrite) and applies it locally.
//
// With onlyPath set, only that path changes, on the hub and on disk. Otherwise
// the mounted subtree is made to match the snapshot; head entries this box
// cannot see (ignored, secret, withheld, behind a link) and the snapshot lacks
// are carried forward. base is the snapshot this box last synced ("" if
// unknown): local files equal to it or to the head are already in history, and
// any other bytes the restore replaces are kept as conflict copies.
//
// Nothing else on this box is pushed or pulled. The next sync does that, merging
// from the unchanged base. A bad onlyPath errors without changing anything.
func Restore(c *transport.Client, root, share, subpath, base, snapshot, onlyPath, host string, now int64, ig *ignore.Matcher, guard *secret.Guard, hk *hooks.Runner) (Result, error) {
	// One real folder for the whole call: a mount symlink pointed elsewhere
	// halfway must not have one folder read and another one changed.
	root, err := manifest.RealRoot(root)
	if err != nil {
		return Result{}, err
	}
	for attempt := 0; ; attempt++ {
		res, err := restoreOnce(c, root, share, subpath, base, snapshot, onlyPath, host, now, ig, guard, hk)
		// The head moved past what the pre-push hook saw: ask it again.
		if !errors.Is(err, errHeadMoved) || attempt == MaxConflictRetries {
			return res, err
		}
		time.Sleep(ConflictBackoff(attempt))
	}
}

var errHeadMoved = errors.New("the hub head kept moving past what the pre-push hook approved. Recommended: run the same restore again. Or 'devbox pause' the busy boxes first")

func restoreOnce(c *transport.Client, root, share, subpath, base, snapshot, onlyPath, host string, now int64, ig *ignore.Matcher, guard *secret.Guard, hk *hooks.Runner) (Result, error) {
	full, err := fetchManifest(c, snapshot)
	if err != nil {
		return Result{}, err
	}
	target := indexEntries(filterStrip(full, subpath))
	if onlyPath != "" {
		// A link may be named as it appears on disk.
		if _, ok := target[onlyPath]; !ok {
			if _, ok := target[onlyPath+manifest.LinkSuffix]; ok {
				onlyPath += manifest.LinkSuffix
			}
		}
		e, ok := target[onlyPath]
		if !ok {
			return Result{}, fmt.Errorf("path %q not in snapshot %s", onlyPath, snapshot)
		}
		target = map[string]manifest.Entry{onlyPath: e}
	}
	// Paths come from the hub: check them all before anything moves.
	if err := checkSnapshot(root, indexEntries(filterStrip(full, subpath))); err != nil {
		return Result{}, fmt.Errorf("restore not applied, nothing was changed: %w", err)
	}
	// Hooks run unlocked, before and after: they may call devbox.
	paths := make([]string, 0, len(target))
	for p := range target {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	approved := func(string) bool { return true }
	if hk.Has(hooks.PrePush) {
		parent, err := c.Head(share)
		if err != nil {
			return Result{}, err
		}
		approved = func(head string) bool { return head == parent }
		if err := hk.Run(hooks.PrePush, paths, parent); err != nil {
			return Result{Vetoed: true}, fmt.Errorf("a pre-push hook vetoed the restore, nothing was changed. Recommended: check .devbox/hooks/pre-push and retry: %w", err)
		}
	}
	unlock, err := lockMount(root)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if err := recoverStaging(root, host, now, guard); err != nil {
		return Result{}, err
	}
	// hidden paths change on the hub like any other, but this box's own file
	// there is never touched.
	hidden := func(p string) bool {
		if Ignored(ig, p) {
			return true
		}
		q, _ := manifest.LinkPath(p)
		return guard != nil && (guard.Blocked(p) || (q != "" && guard.Blocked(q)))
	}
	rules := newLinkRules(ig, guard)
	// Decided once, before anything is written: the snapshot may bring other
	// .devignore rules, and those must not change what this restore touches.
	visible := map[string]manifest.Entry{}
	skip := map[string]bool{}
	var kept []string
	for p, e := range target {
		if !hidden(p) {
			visible[p] = e
			continue
		}
		skip[p] = true
		if q, ok := manifest.LinkPath(p); ok {
			if _, err := os.Lstat(diskPath(root, p)); err != nil {
				kept = append(kept, q) // the name it has on disk
				continue
			}
		}
		kept = append(kept, p)
	}
	sort.Strings(kept)
	var tracked []manifest.Entry
	if onlyPath == "" {
		if tracked, err = trackedEntries(root, ig, guard); err != nil {
			return Result{}, fmt.Errorf("restore not applied, nothing was changed: %w", err)
		}
		// A stub file the snapshot lacks stays while it is all that records the
		// link beside it (a mount prepared for downgrade).
		tracked = slices.DeleteFunc(tracked, func(e manifest.Entry) bool {
			_, ok := target[e.Path]
			return !ok && rules.holdsUnsynced(root, e.Path)
		})
	}
	if err := ig.Err(); err != nil {
		return Result{}, err
	}
	// Refuse before committing anything if this box could not apply it.
	if err := rules.preflight(root, visible, onlyPath); err != nil {
		return Result{}, err
	}
	doomed := map[string]bool{}  // tracked files the restore removes first
	touched := map[string]bool{} // everything it may overwrite or remove
	for _, e := range tracked {
		touched[e.Path] = true
		if _, ok := target[e.Path]; !ok {
			doomed[e.Path] = true
		}
	}
	for p := range visible {
		touched[p] = true
	}
	if err := checkPlaceable(root, visible, doomed, nil); err != nil {
		return Result{}, err
	}

	if err := rules.checkLinks(root, visible); err != nil {
		return Result{}, err
	}
	if before, err := currentEntries(root, tracked, onlyPath, guard); err != nil {
		return Result{}, fmt.Errorf("restore not applied, nothing was changed: %w", err)
	} else if err := checkWritable(root, before, visible, doomed); err != nil {
		return Result{}, fmt.Errorf("restore not applied, nothing was changed: %w", err)
	}

	// Marked before the head moves, so no sync overwrites this box's own file.
	unmark, err := markWithheld(root, share, subpath, skip)
	if err != nil {
		return Result{}, err
	}
	res, parent, dropped, err := commitRestore(c, root, share, subpath, target, onlyPath, hidden, rules, approved)
	if errors.Is(err, errUnconfirmed) {
		// It may have landed, or still land: the marks stay.
		return Result{}, fmt.Errorf("%w. This box's files were not changed. "+
			"Recommended: look at 'devbox log %s', then run the same restore again", err, share)
	}
	if err != nil {
		return Result{}, errors.Join(fmt.Errorf("restore not applied, nothing was changed: %w", err), unmark())
	}
	res.Kept = kept

	current, err := currentEntries(root, tracked, onlyPath, guard)
	if err != nil {
		return res, err
	}
	// Every restored path is hub content from here on, also one this box already
	// held: recorded, or a later change on the hub would find an old base and
	// read what is here as the user's edit. The same for what the hub dropped.
	for p := range visible {
		delete(current, p)
	}
	for _, e := range dropped {
		if _, ok := current[e.Path]; !ok && !hidden(e.Path) {
			current[e.Path] = e
		}
	}
	finish, _, err := beginApply(root, share, subpath, base, current, visible)
	if err != nil {
		return res, fmt.Errorf("the hub now has the restored content, but this box could not record it: %w. "+
			"Recommended: fix the cause and run the same restore again", err)
	}
	ApplyStep()
	applied, err := applyKeeping(c, root, share, subpath, snapshot, onlyPath, host, now, ig, guard, tracked, skip,
		func() (map[string]bool, error) {
			return captureUncommitted(c, root, subpath, parent, base, target, touched, guard)
		})
	res.Skipped = applied.Skipped
	if onlyPath == "" {
		res.Skipped = append(res.Skipped, unsafePaths(full, subpath)...)
	}
	if err == nil {
		err = clearRestoredWithheld(c, root, share, subpath, snapshot, onlyPath, ig, guard, skip)
	}
	if err == nil {
		err = finish()
	}
	unlock()
	unlock = nil
	if res.Head != parent {
		_ = hk.Run(hooks.PostPush, paths, res.Snapshot)
	}
	if err != nil {
		return res, fmt.Errorf("the hub now has the restored content, but this box could not finish applying it: %w. "+
			"Recommended: fix the cause and run the same restore again. Or let 'devbox start' pull it", err)
	}
	return res, nil
}

// applyKeeping applies a snapshot without losing the files capture names: they
// are copied aside first and written back as conflict copies, even when the
// apply fails partway. A daemon-less writer may change a file mid-apply: go
// again, keeping every version and the folders already emptied. The caller
// holds the mount lock.
func applyKeeping(c *transport.Client, root, share, subpath, snapshot, onlyPath, host string, now int64, ig *ignore.Matcher, guard *secret.Guard,
	tracked []manifest.Entry, skip map[string]bool, capture func() (map[string]bool, error)) (DeployResult, error) {
	var res DeployResult
	staging, err := newStaging(root)
	if err != nil {
		return res, err
	}
	endangered := map[string][]edit{}
	emptied := map[string]bool{}
	for attempt := 0; ; attempt++ {
		var lost map[string]bool
		lost, err = capture()
		if err == nil {
			err = stashEdits(root, staging, lost, endangered)
		}
		if err == nil {
			err = indexEdits(staging, endangered)
		}
		if err == nil {
			err = beforeApply()
		}
		if err == nil {
			res, err = applySnapshot(c, root, subpath, snapshot, onlyPath, ig, guard, tracked, skip, emptied, staging)
		}
		if errors.Is(err, errRefused) && attempt == 0 {
			endangered = nil // a refusal changed nothing, so it needs no copies
		}
		if errors.Is(err, errRollbackFailed) || !movedUnderfoot(err) || attempt == MaxConflictRetries {
			break
		}
		time.Sleep(ConflictBackoff(attempt))
	}
	// An entry left unwritten stays pending, or the next push would delete it.
	if _, merr := markWithheld(root, share, subpath, asSet(res.Skipped)); merr != nil {
		err = errors.Join(err, merr)
	}
	if kerr := keepEdits(root, endangered, host, now, guard); kerr != nil {
		// The staged copies are now the only ones: leave them.
		return res, errors.Join(err, fmt.Errorf("%w\nyour copies are in %s", kerr, staging))
	}
	if errors.Is(err, errRollbackFailed) {
		// Out of the reach of recoverStaging, which clears staging folders.
		kept := filepath.Join(root, ".devbox", "unrestored-"+strings.TrimPrefix(filepath.Base(staging), "staging-"))
		if rerr := os.Rename(staging, kept); rerr != nil {
			kept = staging
		}
		return res, fmt.Errorf("%w\nthe old files are in %s", err, kept)
	}
	return res, errors.Join(err, os.RemoveAll(staging))
}

func asSet(paths []string) map[string]bool {
	set := map[string]bool{}
	for _, p := range paths {
		set[p] = true
	}
	return set
}

var stashSeq atomic.Uint64

// edit is one saved version of a file the apply replaces.
type edit struct{ file, hash string }

// stashEdits copies each file aside, keeping every distinct version.
func stashEdits(root, staging string, paths map[string]bool, into map[string][]edit) error {
	for p := range paths {
		src, err := safeJoin(root, p)
		if err != nil {
			return err
		}
		// Never a name used before: one may still hold a version.
		dst := filepath.Join(staging, fmt.Sprint("old-", stashSeq.Add(1)))
		var hash string
		if info, serr := os.Lstat(src); serr == nil && info.Mode().IsRegular() {
			if hash, err = copyFile(src, dst, 0o644); err != nil {
				return err
			}
		} else if stub, ok := linkStub(root, p); ok {
			if err := atomicWrite(dst, stub, 0o644); err != nil {
				return err
			}
			hash = chunk.Hash(stub)
		} else {
			continue
		}
		if !slices.ContainsFunc(into[p], func(e edit) bool { return e.hash == hash }) {
			into[p] = append(into[p], edit{dst, hash})
		}
	}
	return nil
}

// ApplyStep is swapped by tests to stop a restore or deploy between two changes.
var ApplyStep = func() {}

// beforeWrite is swapped by tests to fail an apply after its early deletes.
var beforeWrite = func() error { return nil }

// beforeApply is swapped by tests to act between capture and apply.
var beforeApply = func() error { return nil }

// trackedEntries reads what this box syncs, going again if a file moves mid-walk.
func trackedEntries(root string, ig *ignore.Matcher, guard *secret.Guard) ([]manifest.Entry, error) {
	for attempt := 0; ; attempt++ {
		m, _, err := manifest.Build(root, ig, guard)
		if err == nil {
			return append([]manifest.Entry{}, m.Entries...), nil // never nil
		}
		if !movedUnderfoot(err) || attempt == MaxConflictRetries {
			return nil, err
		}
		time.Sleep(ConflictBackoff(attempt))
	}
}

// markWithheld records paths this box must not apply over its own files. The
// returned func takes back the markers it added.
func markWithheld(root, share, subpath string, paths map[string]bool) (func() error, error) {
	var added []string
	edit := func(f func(withheld)) error {
		w, err := loadWithheld(root, share, subpath)
		if err != nil {
			return err
		}
		f(w)
		return w.save(root, share, subpath)
	}
	undo := func() error {
		if len(added) == 0 {
			return nil
		}
		return edit(func(w withheld) {
			for _, p := range added {
				delete(w, p)
			}
		})
	}
	if len(paths) == 0 {
		return undo, nil
	}
	err := edit(func(w withheld) {
		for p := range paths {
			if !w[p] {
				w[p] = true
				added = append(added, p)
			}
		}
	})
	return undo, err
}

// keepEdits writes every captured version, however many of them fail.
func keepEdits(root string, edits map[string][]edit, host string, now int64, guard *secret.Guard) error {
	var errs []error
	for p, versions := range edits {
		for _, v := range versions {
			if stillThere(root, p, v) {
				continue // never replaced, or put back
			}
			if _, err := copyAside(root, p, v.file, host, now, guard); err != nil {
				errs = append(errs, fmt.Errorf("keeping your edit of %q: %w", p, err))
			}
		}
	}
	return errors.Join(errs...)
}

// stillThere reports that rel still holds the saved version.
func stillThere(root, rel string, v edit) bool {
	if stub, ok := linkStub(root, rel); ok && chunk.Hash(stub) == v.hash {
		return true
	}
	return !manifest.HasLinkParent(root, rel) && sameFileBytes(v.file, diskPath(root, rel))
}

// movedUnderfoot reports a local walk that lost a race with another writer.
func movedUnderfoot(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, manifest.ErrChanged)
}

// commitRestore pushes the current head with the restored entries put in, and
// recomputes it if another push lands first. It returns the head it built on.
func commitRestore(c *transport.Client, root, share, subpath string, target map[string]manifest.Entry, onlyPath string, hidden func(string) bool, rules linkRules, approved func(string) bool) (Result, string, []manifest.Entry, error) {
	for attempt := 0; attempt < MaxConflictRetries; attempt++ {
		parent, err := c.Head(share)
		if err != nil {
			return Result{}, "", nil, err
		}
		if !approved(parent) {
			return Result{}, "", nil, errHeadMoved
		}
		var head manifest.Manifest
		if parent != "" {
			if head, err = fetchManifest(c, parent); err != nil {
				return Result{}, "", nil, err
			}
		}
		next, err := composeRestore(root, share, subpath, head, target, onlyPath, hidden, rules)
		if err != nil {
			return Result{}, "", nil, err
		}
		res := Result{Snapshot: next.ID(), Head: next.ID(), Files: len(target)}
		if res.Snapshot == parent {
			return res, parent, droppedBy(head, next, subpath), nil
		}
		body, err := next.Marshal()
		if err != nil {
			return Result{}, "", nil, err
		}
		// Every chunk is already on the hub (from the head or the snapshot), so
		// only the manifest may need uploading.
		missing, err := c.Have([]string{res.Snapshot})
		if err != nil {
			return Result{}, "", nil, err
		}
		if len(missing) > 0 {
			if err := c.PutBlob(res.Snapshot, body); err != nil {
				return Result{}, "", nil, err
			}
		}
		seen := map[string]bool{}
		var chunks []proto.ChunkRef
		for _, e := range next.Entries {
			for _, h := range e.Chunks {
				if !seen[h] {
					seen[h] = true
					chunks = append(chunks, proto.ChunkRef{Hash: h})
				}
			}
		}
		resp, err := c.Push(proto.PushRequest{Share: share, Parent: parent, ManifestHash: res.Snapshot, Chunks: chunks})
		if err != nil {
			var status *transport.StatusError
			if errors.As(err, &status) && status.Code < 500 {
				return Result{}, "", nil, err // refused: nothing happened
			}
			// The answer was lost, which says nothing about the push.
			switch landed, lerr := hubHolds(c, share, res.Snapshot, parent); {
			case lerr != nil:
				return Result{}, "", nil, fmt.Errorf("%w: it is not known whether the restore was applied (%w; then %w)", errUnconfirmed, err, lerr)
			case !landed:
				return Result{}, "", nil, fmt.Errorf("%w: the hub's head does not hold the restore (%w)", errUnconfirmed, err)
			}
			return res, parent, droppedBy(head, next, subpath), nil
		}
		if resp.Conflict {
			time.Sleep(ConflictBackoff(attempt))
			continue
		}
		return res, parent, droppedBy(head, next, subpath), nil
	}
	return Result{}, "", nil, fmt.Errorf("the hub head kept moving (%d tries). Recommended: run the same restore again. Or 'devbox pause' the busy boxes first", MaxConflictRetries)
}

// droppedBy lists the entries under subpath that next no longer holds, with
// mount-relative paths.
func droppedBy(head, next manifest.Manifest, subpath string) (out []manifest.Entry) {
	kept := indexEntries(next)
	for _, e := range filterStrip(head, subpath).Entries {
		if _, ok := kept[prefixPath(e.Path, subpath)]; !ok {
			out = append(out, e)
		}
	}
	return out
}

// errUnconfirmed reports a push whose outcome the hub never told.
var errUnconfirmed = errors.New("the hub did not confirm the restore")

// hubHolds reports whether id, pushed on top of parent, is the head or one of
// the heads it was built on.
func hubHolds(c *transport.Client, share, id, parent string) (bool, error) {
	head, err := c.Head(share)
	if err != nil || head == id {
		return err == nil, err
	}
	snaps, err := c.Log(share)
	if err != nil {
		return false, err
	}
	up := map[string]string{}
	for _, s := range snaps {
		up[s.ID] = s.Parent
	}
	for range snaps {
		switch head {
		case id:
			return true, nil
		case parent, "":
			return false, nil
		}
		head = up[head]
	}
	return false, fmt.Errorf("the history of %s is too long to tell", share)
}

// checkWritable refuses, before the hub moves, a restore this box cannot apply
// for want of permission: every folder that gains, loses or replaces a file has
// to take a new one.
func checkWritable(root string, current, target map[string]manifest.Entry, doomed map[string]bool) error {
	dirs := map[string]string{} // folder -> a path that needs it
	for p, e := range target {
		if cur, ok := current[p]; !ok || !manifest.SameContent(cur, e) {
			dirs[path.Dir(p)] = p
		}
	}
	for p := range doomed {
		dirs[path.Dir(p)] = p
	}
	for dir, p := range dirs {
		if manifest.HasLinkParent(root, p) {
			continue // preflight decides about links
		}
		for dir != "." {
			if info, err := os.Lstat(diskPath(root, dir)); err == nil && info.IsDir() {
				break
			}
			dir = path.Dir(dir)
		}
		probe, err := os.CreateTemp(diskPath(root, dir), ".devbox-tmp-*")
		if err != nil {
			return fmt.Errorf("%q on this box cannot be written (%w), %w. Recommended: fix its permissions and retry", p, err, errRefused)
		}
		probe.Close()
		if err := os.Remove(probe.Name()); err != nil {
			return err
		}
	}
	return nil
}

// composeRestore puts the target entries (mount-relative) into the head manifest.
func composeRestore(root, share, subpath string, head manifest.Manifest, target map[string]manifest.Entry, onlyPath string, hidden func(string) bool, rules linkRules) (manifest.Manifest, error) {
	w, err := loadWithheld(root, share, subpath)
	if err != nil {
		return manifest.Manifest{}, err
	}
	old := indexEntries(filterStrip(head, subpath))
	// A link this box does not sync hides what the hub has there. One it does
	// sync is its own content, and the restore replaces or removes it.
	foreign := func(p string) bool { return manifest.IsLink(root, p) && !rules.ownLink(root, p) }
	var out []manifest.Entry
	for _, e := range head.Entries {
		if !under(e.Path, subpath) {
			out = append(out, e)
			continue
		}
		p := strip(e.Path, subpath)
		if ignore.CheckPath(p) != nil {
			out = append(out, e) // not ours to drop
			continue
		}
		if _, ok := target[p]; ok {
			continue // replaced below
		}
		q, stub := manifest.LinkPath(p)
		if onlyPath != "" || w[p] || hidden(p) || manifest.HasLinkParent(root, p) || foreign(p) || (stub && foreign(q)) {
			out = append(out, e)
		}
	}
	if err := rules.ig.Err(); err != nil {
		return manifest.Manifest{}, err // unknown rules: never drop entries on a guess
	}
	kept := len(out)
	for p, e := range target {
		// An unchanged entry stays as the head has it: no churn.
		if cur, ok := old[p]; ok && manifest.SameContent(e, cur) {
			e = cur
		}
		e.Path = prefixPath(p, subpath)
		out = append(out, e)
	}
	if err := checkClash(out[:kept], out[kept:]); err != nil {
		return manifest.Manifest{}, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return manifest.Manifest{Entries: out}, nil
}

// checkClash refuses a manifest that would hold a file and a path inside it.
func checkClash(kept, restored []manifest.Entry) error {
	files, dirs := map[string]bool{}, map[string]bool{}
	for _, e := range kept {
		files[e.Path] = true
		for d := path.Dir(e.Path); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for _, e := range restored {
		clash := dirs[e.Path]
		for d := path.Dir(e.Path); !clash && d != "." && d != "/"; d = path.Dir(d) {
			clash = files[d]
		}
		if clash {
			return fmt.Errorf("%q would be both a file and a folder next to newer files on the hub. "+
				"Recommended: move the newer path out of the way, let it sync, then restore. Or restore a different path", e.Path)
		}
	}
	return nil
}

// checkSnapshot refuses unsafe paths and a snapshot that contradicts itself: a
// path that is both a file and a folder, also when only case differs, which
// some filesystems cannot hold. A link stub beside a folder of the link's name
// is a state devbox produces itself, so it is allowed.
func checkSnapshot(root string, target map[string]manifest.Entry) error {
	files := map[string]string{}
	for p := range target {
		if _, err := safeJoin(root, p); err != nil {
			return err
		}
		files[strings.ToLower(p)] = p
	}
	for p := range target {
		for d := path.Dir(strings.ToLower(p)); d != "." && d != "/"; d = path.Dir(d) {
			if file, ok := files[d]; ok {
				return fmt.Errorf("the snapshot holds %q as a file and %q inside it. Recommended: restore a different snapshot", file, p)
			}
		}
	}
	return nil
}

// checkLinks refuses links that could not be made here: over an empty folder of
// the user's, or over a link this box does not sync.
func (r linkRules) checkLinks(root string, target map[string]manifest.Entry) error {
	if !manifest.SymlinksEnabled() {
		return nil
	}
	for p := range target {
		q, ok := manifest.LinkPath(p)
		if !ok || manifest.HasLinkParent(root, p) {
			continue
		}
		_, err := os.Lstat(diskPath(root, p))
		foreign := os.IsNotExist(err) && manifest.IsLink(root, q) && !r.ownLink(root, q)
		if foreign || emptyTree(diskPath(root, q)) {
			return fmt.Errorf("%q on this box is in the way of a link, %w. Recommended: move it aside and retry", q, errRefused)
		}
	}
	return nil
}

// checkPlaceable refuses a restore that local disk has no room for. Files in
// doomed are removed before anything is written, so they are not in the way.
// emptied names folders an earlier attempt of this apply already emptied.
func checkPlaceable(root string, target map[string]manifest.Entry, doomed, emptied map[string]bool) error {
	gone := func(p string) bool { return doomed[p] || doomed[p+manifest.LinkSuffix] }
	for rel := range target {
		if manifest.HasLinkParent(root, rel) {
			continue // preflight decides about links
		}
		_, isLink := manifest.LinkPath(rel)
		parts := strings.Split(rel, "/")
		for i := 1; i <= len(parts); i++ {
			at := strings.Join(parts[:i], "/")
			info, err := os.Lstat(diskPath(root, at))
			if err != nil {
				break // nothing there yet
			}
			last := i == len(parts)
			if (!last && info.Mode().IsRegular() && !gone(at)) ||
				(last && !isLink && info.IsDir() && !clearable(root, at, gone, emptied)) {
				return fmt.Errorf("%q on this box is in the way of %q, %w. Recommended: move it aside and retry", at, rel, errRefused)
			}
		}
	}
	return nil
}

// clearable reports a folder that removing the doomed files leaves nothing of.
func clearable(root, rel string, gone func(string) bool, emptied map[string]bool) bool {
	entries, err := os.ReadDir(diskPath(root, rel))
	if err != nil {
		return false
	}
	if len(entries) == 0 {
		return emptied[rel] // any other empty folder is the user's own
	}
	for _, e := range entries {
		p := rel + "/" + e.Name()
		if e.IsDir() && !clearable(root, p, gone, emptied) || !e.IsDir() && !gone(p) {
			return false
		}
	}
	return true
}

// clearRestoredWithheld drops pending markers for paths the restore actually
// wrote, so a later push publishes the restored bytes instead of carrying the
// hub's entry forward. Markers for paths still not matching stay, and so do
// those of skipped paths: matching bytes there were not written by us, and
// without the mark the next push would drop a guarded path for everyone.
func clearRestoredWithheld(c *transport.Client, root, share, subpath, snapshot, onlyPath string, ig *ignore.Matcher, guard *secret.Guard, skip map[string]bool) error {
	w, err := loadWithheld(root, share, subpath)
	if err != nil || len(w) == 0 {
		return err
	}
	full, err := fetchManifest(c, snapshot)
	if err != nil {
		return err
	}
	for _, e := range filterStrip(full, subpath).Entries {
		if skip[e.Path] || !w[e.Path] || (onlyPath != "" && e.Path != onlyPath) {
			continue
		}
		if cur, ok, err := manifest.BuildFile(root, e.Path, ig, guard); err == nil && ok && manifest.SameContent(cur, e) {
			delete(w, e.Path)
		}
	}
	return w.save(root, share, subpath)
}

// captureUncommitted names any local file a restore is about to
// lose among paths: content that differs from the snapshot, from head (the one
// the restore was built on) and from base, so it exists nowhere in history. It
// reads the paths directly, so rules the restore itself brought cannot hide one.
func captureUncommitted(c *transport.Client, root, subpath, head, base string, target map[string]manifest.Entry, paths map[string]bool, guard *secret.Guard) (map[string]bool, error) {
	var committed []map[string]manifest.Entry
	for _, id := range []string{head, base} {
		if id == "" {
			continue
		}
		m, err := fetchManifest(c, id)
		if err != nil {
			if id == base {
				continue // pruned: keep more copies, not fewer
			}
			return nil, err
		}
		committed = append(committed, indexEntries(filterStrip(m, subpath)))
	}
	out := map[string]bool{}
next:
	for p := range paths {
		dst, err := safeJoin(root, p)
		if err != nil || manifest.HasLinkParent(root, p) {
			continue
		}
		var cur manifest.Entry
		data, isLink := linkStub(root, p)
		if info, serr := os.Lstat(dst); serr == nil && info.Mode().IsRegular() {
			var ok bool
			if cur, ok, err = manifest.BuildFile(root, p, nil, guard); err != nil {
				return out, err
			} else if !ok {
				continue
			}
		} else if isLink {
			cur = manifest.Entry{Path: p, Size: int64(len(data)), Chunks: []string{chunk.Hash(data)}, Stub: true}
		} else {
			continue
		}
		if te, ok := target[p]; ok && manifest.SameContent(cur, te) {
			continue // unchanged by the restore
		}
		for _, idx := range committed {
			if e, ok := idx[p]; ok && manifest.SameContent(cur, e) {
				continue next // recoverable from history
			}
		}
		out[p] = true
	}
	return out, nil
}

// currentEntries is what this box holds before an apply: the tracked tree, or
// the one path being restored.
func currentEntries(root string, tracked []manifest.Entry, onlyPath string, guard *secret.Guard) (map[string]manifest.Entry, error) {
	if onlyPath == "" {
		return indexEntries(manifest.Manifest{Entries: tracked}), nil
	}
	out := map[string]manifest.Entry{}
	if stub, ok := linkStub(root, onlyPath); ok {
		out[onlyPath] = manifest.Entry{Path: onlyPath, Size: int64(len(stub)), Chunks: []string{chunk.Hash(stub)}, Stub: true}
		return out, nil
	}
	e, ok, err := manifest.BuildFile(root, onlyPath, nil, guard)
	if ok {
		out[onlyPath] = e
	}
	return out, err
}
