//go:build !linux && !darwin && !freebsd && !windows

package alert

// FreeBytes is unknown on this platform.
func FreeBytes(string) (uint64, bool) { return 0, false }
