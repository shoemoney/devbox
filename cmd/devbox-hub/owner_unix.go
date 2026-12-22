//go:build unix

package main

import (
	"os"
	"syscall"
)

// chownLike gives path the owner of ref, so a hub upgrade run as root leaves
// files the service user can still write. Best effort without root.
func chownLike(path string, ref os.FileInfo) {
	if st, ok := ref.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(path, int(st.Uid), int(st.Gid))
	}
}

func diskFree(path string) (uint64, bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, false
	}
	return uint64(s.Bavail) * uint64(s.Bsize), true
}
