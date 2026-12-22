package hub

import (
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
	return dashboard.HistoryBackend{Reader: r, Restore: func(share, snapshot, path string) (dashboard.Restored, error) {
		return s.restore(r, share, snapshot, path)
	}}
}

// restore makes a new head for share: the whole of snapshot, or the current
// head with one file taken from snapshot. History is never rewritten. The head
// moves through AcceptSnapshot, so a racing push is never silently dropped: the
// restore is recomputed on top of it.
func (s *Server) restore(r *history.Reader, share, snapshot, path string) (dashboard.Restored, error) {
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
			return dashboard.Restored{Head: head, Previous: head, Changes: []history.Change{}}, nil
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
					return none, history.ErrPruned
				}
				if missing, err := s.missingBlob(h); err != nil {
					return none, err
				} else if missing {
					return none, fmt.Errorf("content of %s: %w", e.Path, history.ErrPruned)
				}
				chunks = append(chunks, meta.ChunkRef{Hash: h}) // size is already recorded
			}
		}
		if path != "" {
			b, err := next.Marshal()
			if err != nil {
				return none, err
			}
			if err := s.store.Put(id, b); err != nil {
				return none, err
			}
		}
		accepted, err := s.db.AcceptSnapshot(meta.Snapshot{ID: id, Share: share, ParentID: head, DeviceID: dashboardDevice, ManifestHash: id, CreatedAt: time.Now().Unix()}, chunks)
		if err != nil {
			return none, err
		}
		if accepted.Conflict {
			continue
		}
		s.dash.RememberManifest(id)
		s.pushes.Add(1)
		s.broker.publish(proto.Event{Share: share, Snapshot: id})
		return dashboard.Restored{Changed: true, Head: id, Previous: head, Changes: history.Diff(current, next)}, nil
	}
	return none, dashboard.ErrHeadBusy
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
		if strings.EqualFold(e.Path, path) || strings.HasPrefix(e.Path, path+"/") || strings.HasPrefix(path, e.Path+"/") {
			return manifest.Manifest{}, &dashboard.ClashError{With: e.Path}
		}
		next.Entries = append(next.Entries, e)
	}
	slices.SortFunc(next.Entries, func(a, b manifest.Entry) int { return strings.Compare(a.Path, b.Path) })
	return next, nil
}
