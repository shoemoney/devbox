package hub

import (
	"net/http"
	"sync"

	"github.com/shoemoney/devbox/internal/manifest"
)

const errNotAssigned = "this box is not assigned to this share; ask for an assignment in the dashboard"

// mayRead applies the per-device read gate. A share without assignments keeps
// the legacy open behaviour; one with assignments needs an active one.
func (s *Server) mayRead(w http.ResponseWriter, device, share string) bool {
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

// chunkSets caches the chunk set of a manifest by its (immutable) hash.
type chunkSets struct {
	mu sync.Mutex
	m  map[string]map[string]bool
}

func (c *chunkSets) get(hash string, load func(string) ([]byte, error)) (map[string]bool, bool) {
	c.mu.Lock()
	set, ok := c.m[hash]
	c.mu.Unlock()
	if ok {
		return set, true
	}
	b, err := load(hash)
	if err != nil {
		return nil, false
	}
	mf, err := manifest.Unmarshal(b)
	if err != nil {
		return nil, false
	}
	set = map[string]bool{}
	for _, e := range mf.Entries {
		for _, h := range e.Chunks {
			set[h] = true
		}
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) >= 128 {
		c.m = map[string]map[string]bool{}
	}
	c.m[hash] = set
	c.mu.Unlock()
	return set, true
}

// mayReadBlob gates blob downloads. A blob is a share's manifest (matched
// exactly through the snapshot table) or a chunk of a share's head manifest. It
// is refused only when it belongs to shares the box has no access to and to no
// share the box can read; unreferenced blobs stay readable (uploads in flight).
func (s *Server) mayReadBlob(device, hash string) (bool, error) {
	any, err := s.db.AnyProtected()
	if err != nil || !any {
		return true, err
	}
	owners, err := s.db.ManifestShares(hash)
	if err != nil {
		return false, err
	}
	if len(owners) == 0 {
		heads, err := s.db.ShareHeads()
		if err != nil {
			return false, err
		}
		for share, head := range heads {
			set, ok := s.chunks.get(head, s.store.Get)
			if ok && set[hash] {
				owners = append(owners, share)
			}
		}
	}
	for _, share := range owners {
		ok, err := s.db.DeviceMayRead(device, share)
		if err != nil || ok {
			return ok, err
		}
	}
	return len(owners) == 0, nil
}
