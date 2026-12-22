//go:build !unix

package backup

// lockDir is a no-op where flock is unavailable; the hub ships for Linux and macOS.
func lockDir(_, _ string) (func(), error) { return func() {}, nil }
