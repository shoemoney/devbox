//go:build unix

package main

import (
	"testing"
	"time"
)

// verify --repair reads the hub's blobs, so gc must wait for it.
func TestRepairHoldsTheDataLock(t *testing.T) {
	data, dest := t.TempDir(), t.TempDir()
	h := newTestHub(t)
	h.serve(data)
	backupJSON(t, dest, "--data", data)
	release, err := dataLock(data) // as a gc sweep holds it
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := runCLI(t, backupCmd(), "verify", dest, "--repair", "--data", data)
		done <- err
	}()
	select {
	case <-done:
		release()
		t.Fatal("repair ran alongside gc")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
