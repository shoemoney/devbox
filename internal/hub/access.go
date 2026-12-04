package hub

import (
	"net/http"
	"sync"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
)

const errNotAssigned = "this box is not assigned to this share; ask for an assignment in the dashboard"
const errForeignContent = "this push claims content that belongs to a share this box cannot read; upload the content itself or ask for an assignment"

// mayRead applies the per-device read gate. A share without assignments keeps
// the legacy open behaviour; one with assignments needs an active one.
func (s *Server) mayRead(w http.ResponseWriter, device, share string) bool {
	if s.refuseDeleted(w, share, http.StatusNotFound) {
		return false
	}
	ok, err := s.db.DeviceMayRead(device, share)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not check access")
		return false
	}
	if !ok {
		writeErr(w, http.StatusForbidden, errNotAssigned)
	}
	return ok
}

// chunkIndex is an inverted index chunk -> shares whose head manifest references
// it. It is maintained per share as heads move, so a lookup never scans every
// share. Older snapshots' chunks are not indexed: their hashes are only
// reachable through the (gated) manifests.
type chunkIndex struct {
	mu     sync.Mutex
	heads  map[string]string   // share -> head manifest the index was built from
	chunks map[string][]string // share -> its chunk hashes (for removal)
	inv    map[string]map[string]struct{}
}

// sync brings the index in line with the protected shares' current heads.
func (c *chunkIndex) sync(heads map[string]string, load func(string) ([]byte, error)) {
	if c.inv == nil {
		c.heads, c.chunks, c.inv = map[string]string{}, map[string][]string{}, map[string]map[string]struct{}{}
	}
	for share := range c.heads {
		if h, ok := heads[share]; !ok || h != c.heads[share] {
			c.drop(share)
		}
	}
	for share, head := range heads {
		if _, ok := c.heads[share]; ok || head == "" {
			continue
		}
		// Record the head only after a successful load, so a transient read
		// failure is retried on the next request instead of leaving it unindexed.
		b, err := load(head)
		if err != nil {
			continue
		}
		mf, err := manifest.Unmarshal(b)
		if err != nil {
			continue
		}
		c.heads[share] = head
		seen := map[string]bool{}
		for _, e := range mf.Entries {
			for _, h := range e.Chunks {
				if seen[h] {
					continue
				}
				seen[h] = true
				if c.inv[h] == nil {
					c.inv[h] = map[string]struct{}{}
				}
				c.inv[h][share] = struct{}{}
				c.chunks[share] = append(c.chunks[share], h)
			}
		}
	}
}
func (c *chunkIndex) drop(share string) {
	for _, h := range c.chunks[share] {
		delete(c.inv[h], share)
		if len(c.inv[h]) == 0 {
			delete(c.inv, h)
		}
	}
	delete(c.chunks, share)
	delete(c.heads, share)
}

// refreshIndex brings the chunk index up to date; call it once per request.
func (s *Server) refreshIndex() error {
	heads, err := s.db.ShareHeads()
	if err != nil {
		return err
	}
	s.chunks.mu.Lock()
	defer s.chunks.mu.Unlock()
	s.chunks.sync(heads, s.store.Get)
	return nil
}

// chunkOwners returns the shares whose head references the chunk.
func (s *Server) chunkOwners(hash string) []string {
	s.chunks.mu.Lock()
	defer s.chunks.mu.Unlock()
	var out []string
	for share := range s.chunks.inv[hash] {
		out = append(out, share)
	}
	return out
}

// foreign reports whether the blob belongs to a protected share (other than
// except) that the box cannot read. A manifest is matched through the snapshot
// table, a chunk through the index.
func (s *Server) foreign(device, hash, except string, isManifest bool) (bool, error) {
	var owners []string
	var err error
	if isManifest {
		owners, err = s.db.ManifestShares(hash)
	} else {
		owners = s.chunkOwners(hash)
	}
	if err != nil {
		return false, err
	}
	blocked := false
	for _, o := range owners {
		if o == except {
			continue
		}
		prot, err := s.db.ShareProtected(o)
		if err != nil {
			return false, err
		}
		ok := !prot
		if prot {
			if ok, err = s.db.DeviceMayRead(device, o); err != nil {
				return false, err
			}
		}
		if ok {
			return false, nil // reachable through a share the box may read
		}
		blocked = true
	}
	return blocked, nil
}

// mayHold answers whether a box may learn that a blob exists, read it, or build
// a snapshot on it. Blobs of shares the box can read, unreferenced blobs and
// blobs the box uploaded itself (it holds the bytes anyway) are fine when
// uploaderOK; downloads never take that exemption, so removal revokes at once.
func (s *Server) mayHold(device, hash, except string, uploaderOK bool) (bool, error) {
	any, err := s.db.AnyProtected()
	if err != nil || !any {
		return true, err
	}
	if err := s.refreshIndex(); err != nil {
		return false, err
	}
	return s.mayHoldIndexed(device, hash, except, uploaderOK)
}

// mayHoldIndexed is mayHold for callers that refreshed the index themselves.
func (s *Server) mayHoldIndexed(device, hash, except string, uploaderOK bool) (bool, error) {
	for _, manifestKind := range []bool{true, false} {
		f, err := s.foreign(device, hash, except, manifestKind)
		if err != nil {
			return false, err
		}
		if f {
			if !uploaderOK {
				return false, nil
			}
			return s.db.Uploaded(device, hash)
		}
	}
	return true, nil
}

// mayReadBlob gates blob downloads. A blob a box can reach through a share it
// may read is always readable; otherwise it is refused when it belongs to a
// protected share the box may not read.
func (s *Server) mayReadBlob(device, hash string) (bool, error) {
	return s.mayHold(device, hash, "", false)
}

// refuseDeleted answers a request naming a share that was deleted from the
// dashboard. The name is never recreated by a box.
func (s *Server) refuseDeleted(w http.ResponseWriter, share string, code int) bool {
	gone, err := s.db.ShareDeleted(share)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not check access")
		return true
	}
	if gone {
		writeErr(w, code, meta.ErrShareDeleted.Error())
	}
	return gone
}
