//go:build linux || darwin

package manifest

import (
	"os"
	"syscall"
	"time"
)

func changeTime(info os.FileInfo) time.Time {
	s := info.Sys().(*syscall.Stat_t)
	return statChangeTime(s)
}
func sameIdentity(a, b os.FileInfo) bool {
	x, xok := a.Sys().(*syscall.Stat_t)
	y, yok := b.Sys().(*syscall.Stat_t)
	return xok && yok && x.Dev == y.Dev && x.Ino == y.Ino && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime() == b.ModTime() && changeTime(a) == changeTime(b)
}
func stableIdentity(a, b os.FileInfo, scanned time.Time) bool {
	return sameIdentity(a, b) && b.ModTime().Before(scanned.Truncate(time.Second)) && changeTime(b).Before(scanned.Truncate(time.Second))
}
