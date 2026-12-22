package hub

import (
	"net/http"
	"regexp"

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

// recordClient stores what a box says it runs, touching the database only when
// that changes. A request without a usable header (an old script, a diagnostic
// sharing the bearer) never erases a known build. Best effort: it never fails
// the request.
func (s *Server) recordClient(device string, r *http.Request) {
	version, os, arch := parseClientHeader(r.Header.Get(proto.ClientHeader))
	if version == "" {
		return
	}
	build := version + " " + os + "/" + arch
	if last, ok := s.clients.Load(device); ok && last == build {
		return
	}
	if s.db.SetDeviceClient(device, version, os, arch) == nil {
		s.clients.Store(device, build)
	}
}
