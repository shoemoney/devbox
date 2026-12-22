//go:build windows

package alert

import "golang.org/x/sys/windows"

// FreeBytes returns the space available to the current user on the volume
// holding path.
func FreeBytes(path string) (uint64, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, nil, nil); err != nil {
		return 0, false
	}
	return free, true
}
