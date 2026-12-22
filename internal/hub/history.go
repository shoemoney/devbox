package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/history"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// dashboardDevice is the device recorded on snapshots the dashboard creates.
const dashboardDevice = "dashboard"

// restoreAttempts bounds how often a restore is recomputed because boxes kept
// moving the head underneath it.
const restoreAttempts = 10

func (s *Server) historyBackend() dashboard.HistoryBackend {
	r := history.NewReader(func(hash string) ([]byte, error) {
		b, err := s.store.Get(hash)
		if errors.Is(err, blobstore.ErrNotFound) {
			return nil, fmt.Errorf("snapshot %s: %w", history.Short(hash), history.ErrPruned)
		}
		return b, err
	})
	return dashboard.HistoryBackend{Reader: r, Restore: func(share, snapshot, path string, audit dashboard.RestoreAudit) (dashboard.Restored, error) {
		return s.restore(r, share, snapshot, path, audit)
	}}
}

// SetDataLock gives restores the lock that GC and backup hold, so content cannot
// be swept between the check that it exists and the head moving to it. Call it
// before serving.
func (s *Server) SetDataLock(lock func() (func(), error)) *Server {
	s.dataLock = lock
	return s
}

// restore makes a new head for share: the whole of snapshot, or the current
// head with one file taken from snapshot. History is never rewritten. The head
// moves through AcceptSnapshot, so a racing push is never silently dropped: the
// restore is recomputed on top of it.
func (s *Server) restore(r *history.Reader, share, snapshot, path string, audit dashboard.RestoreAudit) (dashboard.Restored, error) {
	var none dashboard.Restored
	for range restoreAttempts {
		if gone, err := s.db.ShareDeleted(share); err != nil {
			return none, err
		} else if gone {
			return none, dashboard.ErrShareGone
		}
		head, _, err := s.db.ShareHead(share)
		if err != nil {
			return none, err
		}
		current, err := r.Manifest(head)
		if err != nil {
			return none, err
		}
		target, err := r.Manifest(snapshot)
		if err != nil {
			return none, err
		}
		id, next := snapshot, target
		if path != "" {
			if next, err = withFile(current, target, path); err != nil {
				return none, err
			}
			id = next.ID()
		}
		if id == head {
			return unchanged(head), nil
		}
		res, retry, err := s.promote(share, snapshot, path != "", head, id, current, next, audit)
		if err != nil || !retry {
			return res, err
		}
	}
	return none, dashboard.ErrHeadBusy
}

func unchanged(head string) dashboard.Restored {
	return dashboard.Restored{Head: head, Previous: head, Changes: []history.Change{}}
}

// promote checks that everything next needs is stored and moves the head from
// head to it, all under the data lock. retry means the head moved meanwhile.
func (s *Server) promote(share, source string, write bool, head, id string, current, next manifest.Manifest, audit dashboard.RestoreAudit) (res dashboard.Restored, retry bool, err error) {
	if s.dataLock != nil {
		release, err := s.dataLock()
		if err != nil {
			return res, false, err
		}
		defer release()
	}
	var chunks []meta.ChunkRef
	seen := map[string]bool{}
	for _, e := range next.Entries {
		for _, h := range e.Chunks {
			if seen[h] {
				continue
			}
			seen[h] = true
			if !validHash(h) {
				return res, false, history.ErrPruned
			}
			if missing, err := s.missingBlob(h); err != nil {
				return res, false, err
			} else if missing {
				return res, false, fmt.Errorf("content of %s: %w", e.Path, history.ErrPruned)
			}
			chunks = append(chunks, meta.ChunkRef{Hash: h}) // size is already recorded
		}
	}
	if write {
		b, err := next.Marshal()
		if err != nil {
			return res, false, err
		}
		if err := s.store.Put(id, b); err != nil {
			return res, false, err
		}
	} else if missing, err := s.missingBlob(id); err != nil {
		return res, false, err
	} else if missing { // next may come from the cache
		return res, false, history.ErrPruned
	}
	res = dashboard.Restored{Changed: true, Head: id, Previous: head, Changes: history.Diff(current, next)}
	entry := audit(res)
	payload, err := json.Marshal(entry)
	if err != nil {
		return res, false, err
	}
	accepted, activity, err := s.db.AcceptRestore(
		meta.Snapshot{ID: id, Share: share, ParentID: head, DeviceID: dashboardDevice, ManifestHash: id, CreatedAt: time.Now().Unix()},
		chunks, source, meta.Activity{TS: entry.TS, Share: share, Type: entry.Type, Payload: payload})
	switch {
	case err != nil:
		return res, false, err
	case accepted.Conflict:
		return res, true, nil
	case !accepted.Advanced: // a box published the same content first
		return unchanged(id), false, nil
	}
	res.ActivityID = activity
	s.dash.RememberManifest(id)
	s.pushes.Add(1)
	s.broker.publish(proto.Event{Share: share, Snapshot: id})
	return res, false, nil
}

// withFile returns current with path replaced by its version in target. It
// never changes current, which is shared with the manifest cache.
func withFile(current, target manifest.Manifest, path string) (manifest.Manifest, error) {
	entry, ok := history.Find(target, path)
	if !ok {
		return manifest.Manifest{}, dashboard.ErrNotInSnapshot
	}
	next := manifest.Manifest{Entries: []manifest.Entry{entry}}
	for _, e := range current.Entries {
		if e.Path == path {
			continue
		}
		if caseClash(e.Path, path) {
			return manifest.Manifest{}, &dashboard.ClashError{With: e.Path}
		}
		next.Entries = append(next.Entries, e)
	}
	slices.SortFunc(next.Entries, func(a, b manifest.Entry) int { return strings.Compare(a.Path, b.Path) })
	return next, nil
}

// caseClash reports whether two different paths cannot both exist on a
// case-insensitive filesystem: a file where the other needs a folder, or names
// that differ only in case.
func caseClash(a, b string) bool {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(x) && i < len(y); i++ {
		if !strings.EqualFold(x[i], y[i]) {
			return false
		}
		if x[i] != y[i] {
			return true
		}
	}
	return true // equal, or one is a parent of the other
}
