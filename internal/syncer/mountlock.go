package syncer

// One OS file lock per mount keeps the CLI and the daemon from writing the
// tree and the withheld list at once. The kernel drops it when its holder
// dies, so there is no stale lock to break. It is not reentrant, and no hook
// runs while it is held: a hook may call devbox.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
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

var (
	tryLock = tryLockFile // tests stand in for a filesystem without locks
	noLocks sync.Once
)

// openLocalLock is the lock for a mount on a filesystem that has none, such as
// NFS with nolocks. Only devbox processes of this user on this box compete for a
// mount, so a file on the box's own disk serves as well.
func openLocalLock(root string) (*os.File, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	dir := filepath.Join(cache, "devbox", "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(root)))), os.O_CREATE|os.O_RDWR, 0o600)
}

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
	start, local := time.Now(), false
	for told := false; ; time.Sleep(50 * time.Millisecond) {
		ok, err := tryLock(f)
		if err != nil && lockUnsupported(err) {
			f.Close()
			if local {
				// The home folder cannot lock either: sync as 2.6.3 did rather than never.
				noLocks.Do(func() {
					fmt.Fprintf(os.Stderr, "no file locks for %s, on its drive or in the cache folder: do not run restore or deploy while the daemon syncs it\n", root)
				})
				return func() {}, nil
			}
			if f, err = openLocalLock(root); err != nil {
				return nil, fmt.Errorf("%s is on a drive without file locks, and its lock could not be kept in the cache folder instead: %w", root, err)
			}
			local = true
			continue
		}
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
