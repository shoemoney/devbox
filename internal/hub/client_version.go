package hub

import (
	"net/http"
	"regexp"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// The header is device-controlled and reaches terminals and the dashboard.
var clientHeaderRE = regexp.MustCompile(`^([0-9A-Za-z][0-9A-Za-z.+_-]{0,39}) ([a-z0-9]{1,16})/([a-z0-9]{1,16})$`)

func parseClientHeader(h string) (version, os, arch string) {
	m := clientHeaderRE.FindStringSubmatch(h)
	if m == nil {
		return "", "", ""
	}
	return m[1], m[2], m[3]
}

// clientCacheTTL is the window in which a device's build is stored at most once:
// it keeps flapping headers from turning into writes, and bounds how long a row
// changed elsewhere can differ from what the box keeps reporting.
var clientCacheTTL = time.Minute

// recordClient stores what a box says it runs. A request without a usable header
// (an old script, a diagnostic sharing the bearer) never erases a known build.
// Best effort: it never fails the request.
func (s *Server) recordClient(device string, r *http.Request) {
	version, os, arch := parseClientHeader(r.Header.Get(proto.ClientHeader))
	if version == "" {
		return
	}
	if at, ok := s.clients.Load(device); ok && time.Since(at.(time.Time)) < clientCacheTTL {
		return
	}
	if s.db.SetDeviceClient(device, version, os, arch) == nil {
		s.clients.Store(device, time.Now())
	}
}
