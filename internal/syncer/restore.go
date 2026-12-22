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
	"sort"
	"strings"
	"time"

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
	// hidden paths change on the hub like any other, but this box's own file
	// there is never touched.
	hidden := func(p string) bool {
		if ignored(ig, p) {
			return true
		}
		q, _ := manifest.LinkPath(p)
		return guard != nil && (guard.Blocked(p) || (q != "" && guard.Blocked(q)))
	}
	rules := linkRules{ig, guard}
	visible := map[string]manifest.Entry{}
	var keptLocal []string
	for p, e := range target {
		if hidden(p) {
			keptLocal = append(keptLocal, p)
		} else {
			visible[p] = e
		}
	}
	sort.Strings(keptLocal)
	if err := ig.Err(); err != nil {
		return Result{}, err
	}
	// Refuse before committing anything if this box could not apply it.
	if err := rules.preflight(root, visible, onlyPath); err != nil {
		return Result{}, err
	}
	if e, ok := visible[onlyPath]; ok && onlyPath != "" {
		if err := checkPlaceable(root, e.Path); err != nil {
			return Result{}, err
		}
	}

	res, parent, err := commitRestore(c, root, share, subpath, target, onlyPath, hidden, hk)
	if err != nil {
		return Result{}, fmt.Errorf("restore not applied, nothing was changed: %w", err)
	}
	if res.Vetoed {
		return res, nil
	}
	res.Kept = keptLocal

	// Capture as late as possible, so an edit made during the commit is seen.
	// A daemon may be syncing this mount and remove a file mid-walk: go again.
	endangered := map[string][]byte{}
	for attempt := 0; ; attempt++ {
		var got map[string][]byte
		got, err = captureUncommitted(c, root, subpath, parent, base, target, onlyPath, ig, guard)
		for p, data := range got {
			if _, ok := endangered[p]; !ok {
				endangered[p] = data
			}
		}
		if err == nil {
			_, err = applySnapshot(c, root, subpath, snapshot, onlyPath, ig, guard, hidden)
		}
		if !movedUnderfoot(err) || attempt == MaxConflictRetries {
			break
		}
		time.Sleep(ConflictBackoff(attempt))
	}
	if err == nil {
		err = clearRestoredWithheld(c, root, share, subpath, snapshot, onlyPath)
	}
	// Written even when the apply failed partway: captured edits must survive.
	for p, data := range endangered {
		if _, cerr := writeConflictCopy(root, p, data, host, now); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}
	if err != nil {
		return res, fmt.Errorf("the hub now has the restored content, but this box could not finish applying it: %w. "+
			"Recommended: fix the cause and run the same restore again. Or let 'devbox start' pull it", err)
	}
	return res, nil
}

// movedUnderfoot reports a local walk that lost a race with another writer.
func movedUnderfoot(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, manifest.ErrChanged)
}

// commitRestore pushes the current head with the restored entries put in, and
// recomputes it if another push lands first. It returns the head it built on.
func commitRestore(c *transport.Client, root, share, subpath string, target map[string]manifest.Entry, onlyPath string, hidden func(string) bool, hk *hooks.Runner) (Result, string, error) {
	paths := make([]string, 0, len(target))
	for p := range target {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for attempt := 0; attempt < MaxConflictRetries; attempt++ {
		parent, err := c.Head(share)
		if err != nil {
			return Result{}, "", err
		}
		var head manifest.Manifest
		if parent != "" {
			if head, err = fetchManifest(c, parent); err != nil {
				return Result{}, "", err
			}
		}
		next, err := composeRestore(root, share, subpath, head, target, onlyPath, hidden)
		if err != nil {
			return Result{}, "", err
		}
		res := Result{Snapshot: next.ID(), Head: next.ID(), Files: len(paths)}
		if res.Snapshot == parent {
			return res, parent, nil
		}
		if err := hk.Run(hooks.PrePush, paths, parent); err != nil {
			return Result{Vetoed: true}, parent, nil
		}
		body, err := next.Marshal()
		if err != nil {
			return Result{}, "", err
		}
		// Every chunk is already on the hub (from the head or the snapshot), so
		// only the manifest may need uploading.
		missing, err := c.Have([]string{res.Snapshot})
		if err != nil {
			return Result{}, "", err
		}
		if len(missing) > 0 {
			if err := c.PutBlob(res.Snapshot, body); err != nil {
				return Result{}, "", err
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
			return Result{}, "", err
		}
		if resp.Conflict {
			time.Sleep(ConflictBackoff(attempt))
			continue
		}
		_ = hk.Run(hooks.PostPush, paths, res.Snapshot)
		return res, parent, nil
	}
	return Result{}, "", fmt.Errorf("the hub head kept moving (%d tries). Recommended: run the same restore again. Or 'devbox pause' the busy boxes first", MaxConflictRetries)
}

// composeRestore puts the target entries (mount-relative) into the head manifest.
func composeRestore(root, share, subpath string, head manifest.Manifest, target map[string]manifest.Entry, onlyPath string, hidden func(string) bool) (manifest.Manifest, error) {
	unlock := lockWithheld(root, share, subpath)
	w, err := loadWithheld(root, share, subpath)
	unlock()
	if err != nil {
		return manifest.Manifest{}, err
	}
	old := indexEntries(filterStrip(head, subpath))
	var out []manifest.Entry
	for _, e := range head.Entries {
		if !under(e.Path, subpath) {
			out = append(out, e)
			continue
		}
		p := strip(e.Path, subpath)
		if _, ok := target[p]; ok {
			continue // replaced below
		}
		held, behind := heldByLink(root, p, nil)
		if onlyPath != "" || w[p] || hidden(p) || held || behind {
			out = append(out, e)
		}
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

// checkPlaceable refuses a single-file restore that local disk has no room for.
func checkPlaceable(root, rel string) error {
	if manifest.HasLinkParent(root, rel) {
		return fmt.Errorf("a symlinked directory is in the way of %q, %w", rel, errRefused)
	}
	parts := strings.Split(rel, "/")
	for i := 1; i <= len(parts); i++ {
		at := strings.Join(parts[:i], "/")
		info, err := os.Lstat(diskPath(root, at))
		if err != nil {
			return nil // nothing there yet
		}
		last := i == len(parts)
		if _, isLink := manifest.LinkPath(rel); (!last && info.Mode().IsRegular()) || (last && !isLink && info.IsDir()) {
			return fmt.Errorf("%q on this box is in the way of %q, %w. Recommended: move it aside and retry", at, rel, errRefused)
		}
	}
	return nil
}

// clearRestoredWithheld drops pending markers for paths the restore actually
// wrote, so a later push publishes the restored bytes instead of carrying the
// hub's entry forward. Markers for paths still not matching stay.
func clearRestoredWithheld(c *transport.Client, root, share, subpath, snapshot, onlyPath string) error {
	unlock := lockWithheld(root, share, subpath)
	defer unlock()
	w, err := loadWithheld(root, share, subpath)
	if err != nil || len(w) == 0 {
		return err
	}
	full, err := fetchManifest(c, snapshot)
	if err != nil {
		return err
	}
	for _, e := range filterStrip(full, subpath).Entries {
		if !w[e.Path] || (onlyPath != "" && e.Path != onlyPath) {
			continue
		}
		if cur, ok, err := manifest.BuildFile(root, e.Path); err == nil && ok && manifest.SameContent(cur, e) {
			delete(w, e.Path)
		}
	}
	return w.save(root, share, subpath)
}

// captureUncommitted reads the bytes of any local file a restore is about to
// lose: content that differs from the snapshot, from head (the one the restore
// was built on) and from base, so it exists nowhere in history. Honors
// onlyPath, and never touches an ignored or secret file.
func captureUncommitted(c *transport.Client, root, subpath, head, base string, target map[string]manifest.Entry, onlyPath string, ig *ignore.Matcher, guard *secret.Guard) (map[string][]byte, error) {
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
	local, _, err := manifest.Build(root, ig, guard)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
next:
	for _, oe := range local.Entries {
		if onlyPath != "" && oe.Path != onlyPath {
			continue
		}
		if te, ok := target[oe.Path]; ok && manifest.SameContent(oe, te) {
			continue // unchanged by the restore
		}
		for _, idx := range committed {
			if e, ok := idx[oe.Path]; ok && manifest.SameContent(oe, e) {
				continue next // recoverable from history
			}
		}
		dst, err := safeJoin(root, oe.Path)
		if err != nil {
			continue
		}
		data, isLink := linkStub(root, oe.Path)
		if info, serr := os.Lstat(dst); serr == nil && info.Mode().IsRegular() {
			data, err = os.ReadFile(dst)
		} else if !isLink {
			continue
		}
		if err != nil {
			continue // already gone / unreadable; nothing to preserve
		}
		out[oe.Path] = data
	}
	return out, nil
}
