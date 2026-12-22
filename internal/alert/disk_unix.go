//go:build unix

package alert

import "syscall"

// FreeBytes returns the space available to an unprivileged process on the
// filesystem holding path.
func FreeBytes(path string) (uint64, bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, false
	}
	return uint64(s.Bavail) * uint64(s.Bsize), true
}
