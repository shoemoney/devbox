package syncer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/shoemoney/devbox/internal/chunk"
)

// withheld records hub paths which this mount has not applied because of ignore
// rules. It lives in private mount metadata and survives both matcher and daemon
// restarts. Until reconciled by Pull, neither absence nor stale local bytes are
// evidence of an intentional deletion/edit of one of these paths.
type withheld map[string]bool

func withheldPath(root, share, subpath string) string {
	return filepath.Join(root, ".devbox", "withheld-"+chunk.Hash([]byte(share+"\x00"+subpath))+".json")
}

// withheldLocks serialises each withheld file's load-modify-save, so a push
// cannot save a stale copy over a marker a concurrent pull just added.
var withheldLocks sync.Map // path -> *sync.Mutex

func lockWithheld(root, share, subpath string) func() {
	m, _ := withheldLocks.LoadOrStore(withheldPath(root, share, subpath), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func loadWithheld(root, share, subpath string) (withheld, error) {
	b, err := os.ReadFile(withheldPath(root, share, subpath))
	if os.IsNotExist(err) {
		return withheld{}, nil
	}
	if err != nil {
		return nil, err
	}
	w := withheld{}
	err = json.Unmarshal(b, &w)
	if w == nil {
		w = withheld{}
	}
	return w, err
}
func (w withheld) save(root, share, subpath string) error {
	name := withheldPath(root, share, subpath)
	if len(w) == 0 {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return atomicWrite(name, b, 0600)
}
