//go:build linux || darwin || freebsd

package alert

import "syscall"

// FreeBytes returns the space available to an unprivileged process on the
// filesystem holding path.
func FreeBytes(path string) (uint64, bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, false
	}
	if int64(s.Bavail) < 0 { // FreeBSD: root has eaten into the reserved blocks
		return 0, true
	}
	return uint64(s.Bavail) * uint64(s.Bsize), true
}
