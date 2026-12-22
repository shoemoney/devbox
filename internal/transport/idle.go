package transport

import (
	"io"
	"time"
)

// blobIdle bounds the silence within a download, not its length: a large blob
// on a slow link may take as long as it needs while bytes keep arriving. A hub
// that stalls would otherwise hold its caller, and a mount lock, for ever.
var blobIdle = time.Minute

// idleReader cancels the request if one Read waits longer than blobIdle. Time
// spent between reads (the rate limiter) does not count.
type idleReader struct {
	r io.Reader
	t *time.Timer
}

func (i idleReader) Read(p []byte) (int, error) {
	i.t.Reset(blobIdle)
	defer i.t.Stop()
	return i.r.Read(p)
}
