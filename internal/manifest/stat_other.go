//go:build !linux && !darwin

package manifest

import (
	"os"
	"time"
)

// Platforms without a reliable change timestamp conservatively hash every file.
func sameIdentity(a, b os.FileInfo) bool {
	return a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime() == b.ModTime()
}
func stableIdentity(a, b os.FileInfo, scanned time.Time) bool { return false }
