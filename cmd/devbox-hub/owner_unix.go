//go:build unix

package main

import (
	"os"
	"syscall"
)

// chownLike gives path the owner of ref, so a hub upgrade run as root leaves
// files the service user can still write. Best effort without root. It works on
// the opened file and never through a link: the service account controls the
// directory, and must not be able to point root at another file.
func chownLike(path string, ref os.FileInfo) {
	st, ok := ref.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	var now syscall.Stat_t
	if syscall.Fstat(int(f.Fd()), &now) == nil && now.Mode&syscall.S_IFMT == syscall.S_IFREG && now.Nlink == 1 {
		_ = f.Chown(int(st.Uid), int(st.Gid))
	}
}

func diskFree(path string) (uint64, bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, false
	}
	return uint64(s.Bavail) * uint64(s.Bsize), true
}
