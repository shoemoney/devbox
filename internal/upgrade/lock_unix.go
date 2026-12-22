//go:build unix

package upgrade

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive lock without waiting. The kernel releases it if
// the process dies; the file itself stays.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, errBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
