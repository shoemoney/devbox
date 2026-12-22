//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// serveLock marks a data directory as in use by a running hub. Shared, so it
// changes nothing for a second `serve`; restore holds it exclusively.
func serveLock(data string) (func(), error) {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(data, ".serve.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("a restore is writing %s (%w). Options: 1) start the hub when the restore finishes (recommended); 2) pass another --data", data, err)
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

// serveLockExclusive owns data: no hub that takes the serve lock can be running
// on it, or start, until the release.
func serveLockExclusive(data string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(data, ".serve.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("a hub or a restore is using %s (%w)", data, err)
	}
	return func() { f.Close() }, nil
}
