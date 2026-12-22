package syncer

// One OS file lock per mount keeps the CLI and the daemon from writing the
// tree and the withheld list at once. The kernel drops it when its holder
// dies, so there is no stale lock to break. It is not reentrant, and no hook
// runs while it is held: a hook may call devbox.

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var (
	// MountLockTimeout bounds the wait for another devbox process.
	MountLockTimeout = 5 * time.Minute
	// MountLockWaiting tells the user why nothing is happening yet.
	MountLockWaiting = func(root string) {
		fmt.Fprintf(os.Stderr, "waiting for another devbox process to finish with %s (up to %s)\n", root, MountLockTimeout)
	}
)

// lockMount takes the mount's lock and returns its release. The mount folder
// must exist: a missing one is never created here.
func lockMount(root string) (func(), error) {
	dir := filepath.Join(root, ".devbox")
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	for told := false; ; time.Sleep(50 * time.Millisecond) {
		ok, err := tryLockFile(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() { unlockFile(f); f.Close() }, nil
		}
		waited := time.Since(start)
		if waited >= MountLockTimeout {
			f.Close()
			return nil, fmt.Errorf("another devbox process has held %s for %s, so nothing was changed. "+
				"Recommended: wait for it to finish and retry. Or stop the daemon (devbox stop) and retry", root, MountLockTimeout)
		}
		if !told && waited >= min(time.Second, MountLockTimeout/2) {
			told = true
			MountLockWaiting(root)
		}
	}
}
