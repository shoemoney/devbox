package proto

// PathHealth is where a daemon posts its HealthReport. A hub older than this
// route answers 404 and the daemon stops asking for an hour.
const PathHealth = "/v1/health"

// Caps on a HealthReport. The daemon applies them and the hub enforces them.
const (
	MaxHealthBytes  = 64 << 10
	MaxHealthMounts = 128
	MaxHealthError  = 300
)

// HealthReport is a daemon's periodic self-report. It never carries
// absolute local paths; an error may name a file relative to its share.
type HealthReport struct {
	Paused    bool          `json:"paused"`
	FreeBytes *uint64       `json:"free_bytes,omitempty"` // lowest free space among the mounts' disks
	Mounts    []MountHealth `json:"mounts"`
}

// MountHealth is one mount in a HealthReport.
type MountHealth struct {
	Share    string `json:"share"`
	Subpath  string `json:"subpath,omitempty"`
	Error    string `json:"error,omitempty"`
	LastSync int64  `json:"last_sync"` // unix seconds; 0 = not synced since the daemon started
}
