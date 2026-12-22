//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

// serveLock marks a data directory as in use by a running hub. Shared, so it
// changes nothing for a second `serve`; restore needs it exclusively.
func serveLock(data string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(data, ".serve.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// hubRunning reports whether a hub holds data's serve lock.
func hubRunning(data string) bool {
	f, err := os.Open(filepath.Join(data, ".serve.lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
}
