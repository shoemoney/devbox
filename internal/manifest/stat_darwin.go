package manifest

import (
	"syscall"
	"time"
)

func statChangeTime(s *syscall.Stat_t) time.Time {
	return time.Unix(int64(s.Ctimespec.Sec), int64(s.Ctimespec.Nsec))
}
