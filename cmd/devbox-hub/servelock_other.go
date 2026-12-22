//go:build !unix

package main

// Without flock, restore relies on its empty-directory check alone.
func serveLock(_ string) (func(), error) { return func() {}, nil }

func hubRunning(_ string) bool { return false }

func serveLockExclusive(string) (func(), error) { return func() {}, nil }
