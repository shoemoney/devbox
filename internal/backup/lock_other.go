//go:build !unix

package backup

// The locks are no-ops where flock is unavailable; the hub ships for Linux and
// macOS.
func lockDir(_, _ string) (func(), error)  { return func() {}, nil }
func lockRead(_, _ string) (func(), error) { return func() {}, nil }
